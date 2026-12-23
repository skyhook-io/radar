package server

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/internal/gpus"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/accelerators"
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// resolveGPUPodRoots walks each active GPU Pod through ownership.View.ControllerChain
// with exact per-hop `get` authorization (agentOwnershipAccess), admitting the
// already-listed Pods so a caller denied ReplicaSets or Deployments stops at
// the last readable controller and never learns hidden controller names.
func (s *Server) resolveGPUPodRoots(r *http.Request, snap *gpuClusterSnapshot) (map[string]GPUWorkloadRef, bool) {
	session, err := k8s.BeginOwnershipReadFor(snap.conn, snap.cache)
	if err != nil {
		return nil, false
	}
	podNS := make(map[string]bool)
	for _, pod := range snap.pods {
		if pod != nil && pod.Namespace != "" {
			podNS[pod.Namespace] = true
		}
	}
	access := seededPodOwnershipAccess{
		Access:          s.agentOwnershipAccess(r, session.Catalog()),
		authorizedPodNS: podNS,
	}
	ownerView := ownership.NewView(session, access)
	roots := map[string]GPUWorkloadRef{}
	for _, pod := range snap.pods {
		if pod == nil || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		if accelerators.IsKAIReservationPod(pod) {
			continue
		}
		if len(accelerators.EffectivePodAcceleratorRequests(pod)) == 0 && len(gpus.PodGPUClaimKeys(pod, snap.gpuClaimDrivers)) == 0 && !accelerators.HasFractionalGPURequest(pod) {
			continue
		}
		podRef := resourceid.Ref{Kind: "Pod", Namespace: pod.Namespace, Name: pod.Name}
		rootRef := podRef
		rootUID := pod.UID
		// loft-sh/vcluster attaches host ownerReferences pointing to the vCluster's
		// own host Service (preserving controller=true). Only bypass ControllerChain
		// when the Pod's direct controller is a core Service so synced workloads do
		// not collapse into one Service row, while preserving ordinary controller
		// aggregation (e.g. mixed Deployments).
		hasVClusterServiceController := false
		if accelerators.PodVClusterTenant(pod) != nil {
			for _, or := range pod.OwnerReferences {
				if or.Controller != nil && *or.Controller && or.Kind == "Service" && (or.APIVersion == "v1" || or.APIVersion == "") {
					hasVClusterServiceController = true
					break
				}
			}
		}
		if !hasVClusterServiceController {
			ownerView.Seed(ownership.Observe(podRef, pod))
			chain := ownerView.ControllerChain(podRef)
			if len(chain.Chain) > 1 {
				rootRef = chain.Chain[len(chain.Chain)-1]
				rootUID = ""
				if root, _ := ownerView.References(rootRef); root.Present() {
					rootUID = root.Read.Object.UID
				}
			}
		}
		roots[pod.Namespace+"/"+pod.Name] = GPUWorkloadRef{
			Kind:      rootRef.Kind,
			Group:     rootRef.Group,
			Namespace: rootRef.Namespace,
			Name:      rootRef.Name,
			uid:       rootUID,
		}
	}
	if session.ValidateCaches() != nil {
		return nil, false
	}
	return roots, true
}

// podAcceleratorEntry is one unit-classified extended-resource entry on a Pod,
// shared between aggregateGPUWorkloads and computeGPUOverviewHolders so both
// surfaces always classify DRA-backed keys, observed nodes, and neutral units
// through one single path.
type podAcceleratorEntry struct {
	ResourceKey  string
	ClassID      string
	Quantity     int64
	ResolvedNode bool
	Classified   gpus.PodGPURequestUnit
}

func observedNodeSet(snap *gpuClusterSnapshot) (nodesReadable bool, observed map[string]bool) {
	nodesReadable = snap.nodesState == gpus.SourceFull || snap.nodesState == gpus.SourcePartial
	observed = make(map[string]bool, len(snap.nodes))
	for _, n := range snap.nodes {
		if n != nil && n.Name != "" {
			observed[n.Name] = true
		}
	}
	return nodesReadable, observed
}

func classifyPodAcceleratorEntries(
	pod *corev1.Pod,
	reqs map[string]int64,
	draClaimKeys map[string]string,
	snap *gpuClusterSnapshot,
	classByID map[string]gpus.AcceleratorClass,
	nodesReadable bool,
	observedNodes map[string]bool,
	gpuOnly bool,
) (entries []podAcceleratorEntry, hasMatchedKey bool) {
	if len(reqs) == 0 {
		return nil, false
	}
	draBacked := gpus.DRABackedExtendedKeys(pod)
	draExtVisible := draExtendedClaimVisible(pod, draClaimKeys)
	for k, qty := range reqs {
		if gpuOnly && !accelerators.IsGPUCountKey(k) {
			continue
		}
		hasMatchedKey = true
		if draBacked[k] {
			if draExtVisible {
				continue
			}
			entries = append(entries, podAcceleratorEntry{
				ResourceKey: k,
				Quantity:    qty,
				Classified: gpus.PodGPURequestUnit{
					Unit:      accelerators.UnitUnknown,
					UnitLabel: k + " (DRA)",
					Sharing:   accelerators.SharingDRA,
				},
			})
			continue
		}
		cid := ""
		var resolvedClass *gpus.AcceleratorClass
		if pod.Spec.NodeName != "" {
			cid = snap.model.NodeClassByKey[pod.Spec.NodeName+"\x00"+k]
			if nodesReadable && observedNodes[pod.Spec.NodeName] && cid != "" {
				if c, ok := classByID[cid]; ok {
					resolvedClass = &c
				}
			}
		}
		entries = append(entries, podAcceleratorEntry{
			ResourceKey:  k,
			ClassID:      cid,
			Quantity:     qty,
			ResolvedNode: resolvedClass != nil,
			Classified:   gpus.ClassifyPodGPURequest(k, resolvedClass),
		})
	}
	return entries, hasMatchedKey
}

func aggregateGPUWorkloads(snap *gpuClusterSnapshot, podRoots map[string]GPUWorkloadRef, selectedNamespaces []string) []GPUWorkloadRow {
	classByID := make(map[string]gpus.AcceleratorClass, len(snap.model.Classes))
	for _, c := range snap.model.Classes {
		classByID[c.ID] = c
	}
	nodesReadable, observedNodes := observedNodeSet(snap)

	issuesBySubject := map[string][]gpus.AttentionInput{}
	for _, inp := range snap.issues {
		iss := inp.Item
		key := gpus.SubjectKey(iss.Group, iss.Kind, iss.Namespace, iss.Name)
		issuesBySubject[key] = append(issuesBySubject[key], inp)
	}

	type reqKey struct {
		classID     string
		resourceKey string
		sharing     accelerators.SharingMode
	}
	type draClaimInfo struct {
		driver   string
		classIDs []string
		partial  bool
	}
	type fracKey struct {
		provider accelerators.FractionalGPUProvider
		label    string
	}
	type agg struct {
		ref         GPUWorkloadRef
		pods        int
		running     int
		pending     int
		unknown     int
		reqs        map[reqKey]*GPUWorkloadRequestEntry
		fracs       map[fracKey]int
		kaiQueues   map[string]struct{}
		draClaims   map[string]draClaimInfo
		nodes       map[string]struct{}
		issueSeen   map[string]struct{}
		issues      []gpus.AttentionItem
		vclusters   map[string]accelerators.VClusterRef
		nonVCluster bool
		tenantNS    map[string]struct{}
		tenantNames map[string]struct{}
	}
	byRoot := map[string]*agg{}

	for _, pod := range snap.pods {
		if pod == nil || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		if accelerators.IsKAIReservationPod(pod) {
			continue
		}
		if len(selectedNamespaces) > 0 && !slices.Contains(selectedNamespaces, pod.Namespace) {
			continue
		}
		reqs := accelerators.EffectivePodAcceleratorRequests(pod)
		draClaimKeys := gpus.PodGPUClaimKeys(pod, snap.gpuClaimDrivers)
		fracReqs := accelerators.PodFractionalGPURequests(pod)
		if len(reqs) == 0 && len(draClaimKeys) == 0 && len(fracReqs) == 0 {
			continue
		}
		root, ok := podRoots[pod.Namespace+"/"+pod.Name]
		if !ok {
			root = GPUWorkloadRef{Kind: "Pod", Namespace: pod.Namespace, Name: pod.Name, uid: pod.UID}
		}
		rootKey := gpus.SubjectKey(root.Group, root.Kind, root.Namespace, root.Name)
		a, exists := byRoot[rootKey]
		if !exists {
			a = &agg{
				ref:         root,
				reqs:        map[reqKey]*GPUWorkloadRequestEntry{},
				fracs:       map[fracKey]int{},
				kaiQueues:   map[string]struct{}{},
				draClaims:   map[string]draClaimInfo{},
				nodes:       map[string]struct{}{},
				issueSeen:   map[string]struct{}{},
				issues:      []gpus.AttentionItem{},
				vclusters:   map[string]accelerators.VClusterRef{},
				tenantNS:    map[string]struct{}{},
				tenantNames: map[string]struct{}{},
			}
			byRoot[rootKey] = a
			for _, inp := range issuesBySubject[rootKey] {
				dk := gpus.AttentionDedupKey(inp.Item)
				if _, dup := a.issueSeen[dk]; !dup {
					a.issueSeen[dk] = struct{}{}
					iss := inp.Item
					iss.Category = gpus.AttentionWorkload
					a.issues = append(a.issues, iss)
				}
			}
		}

		a.pods++
		switch pod.Status.Phase {
		case corev1.PodRunning:
			a.running++
		case corev1.PodPending:
			a.pending++
		default:
			a.unknown++
		}
		if pod.Spec.NodeName != "" {
			a.nodes[pod.Spec.NodeName] = struct{}{}
		}
		if vc := accelerators.PodVClusterTenant(pod); vc != nil {
			a.vclusters[vc.ID] = accelerators.VClusterRef{
				ID:            vc.ID,
				Name:          vc.Name,
				HostNamespace: vc.HostNamespace,
			}
			if vc.TenantNamespace != "" {
				a.tenantNS[vc.TenantNamespace] = struct{}{}
			}
			if vc.TenantName != "" {
				a.tenantNames[vc.TenantName] = struct{}{}
			}
		} else {
			a.nonVCluster = true
		}
		for _, inp := range issuesBySubject[gpus.SubjectKey("", "Pod", pod.Namespace, pod.Name)] {
			dk := gpus.AttentionDedupKey(inp.Item)
			if _, dup := a.issueSeen[dk]; !dup {
				a.issueSeen[dk] = struct{}{}
				iss := inp.Item
				iss.Category = gpus.AttentionWorkload
				a.issues = append(a.issues, iss)
			}
		}

		entries, _ := classifyPodAcceleratorEntries(pod, reqs, draClaimKeys, snap, classByID, nodesReadable, observedNodes, false)
		for _, item := range entries {
			rk := reqKey{classID: item.ClassID, resourceKey: item.ResourceKey, sharing: item.Classified.Sharing}
			entry, found := a.reqs[rk]
			if !found {
				entry = &GPUWorkloadRequestEntry{
					ID:          workloadRequestEntryID(rk.sharing, rk.resourceKey, rk.classID),
					ClassID:     item.ClassID,
					Product:     item.Classified.Product,
					Sharing:     item.Classified.Sharing,
					ResourceKey: item.ResourceKey,
					Unit:        item.Classified.Unit,
					UnitLabel:   item.Classified.UnitLabel,
				}
				a.reqs[rk] = entry
			}
			if pod.Spec.NodeName == "" {
				entry.pending = true
			}
			entry.Quantity += item.Quantity
		}

		// Record grouped fractional GPU request shapes (one count per distinct
		// shape per Pod so heterogeneous containers stay visible without double-
		// counting a Pod for identical entries).
		if len(fracReqs) > 0 {
			podFracSeen := map[fracKey]bool{}
			for _, fr := range fracReqs {
				label := fr.Label
				if fr.Container != "" && len(fracReqs) > 1 {
					label = fr.Container + ": " + label
				}
				fk := fracKey{provider: fr.Provider, label: label}
				if !podFracSeen[fk] {
					podFracSeen[fk] = true
					a.fracs[fk]++
				}
			}
		}
		if q := accelerators.PodKAIQueue(pod); q != "" {
			a.kaiQueues[q] = struct{}{}
		}

		// Collect distinct DRA GPU ResourceClaims per workload root, resolving
		// all proven classIDs strictly via the model's exact (driver, pool, device)
		// join so pool-scoped claims never inherit a different node-local slice's
		// product and multi-class claims match every class they hold.
		for claimKey, driver := range draClaimKeys {
			a.draClaims[claimKey] = draClaimInfo{
				driver:   driver,
				classIDs: snap.model.ClaimClassesByKey[claimKey],
				partial:  snap.model.PartialClaimKeys[claimKey],
			}
		}
	}

	kueueByOwner := kueueWorkloadsByController(snap.kueueWorkloads)
	rows := make([]GPUWorkloadRow, 0, len(byRoot))
	for rootKey, a := range byRoot {
		for _, info := range a.draClaims {
			resKey := "dra:" + info.driver
			singleClassID := ""
			groupKey := ""
			if len(info.classIDs) == 1 && !info.partial {
				singleClassID = info.classIDs[0]
				groupKey = singleClassID
			} else if len(info.classIDs) > 0 {
				groupKey = strings.Join(info.classIDs, "\x00")
				if info.partial {
					groupKey += "\x00partial"
				}
			}
			rk := reqKey{classID: groupKey, resourceKey: resKey, sharing: accelerators.SharingDRA}
			entry, found := a.reqs[rk]
			if !found {
				product := ""
				if singleClassID != "" {
					if cls, ok := classByID[singleClassID]; ok {
						product = cls.Product
					}
				}
				entry = &GPUWorkloadRequestEntry{
					ID:              workloadRequestEntryID(accelerators.SharingDRA, resKey, groupKey),
					ClassID:         singleClassID,
					Product:         product,
					Sharing:         accelerators.SharingDRA,
					ResourceKey:     resKey,
					Unit:            accelerators.UnitDRAClaim,
					UnitLabel:       accelerators.UnitPlural(accelerators.UnitDRAClaim),
					matchedClassIDs: info.classIDs,
				}
				a.reqs[rk] = entry
			}
			entry.Quantity++
		}
		reqList := make([]GPUWorkloadRequestEntry, 0, len(a.reqs))
		for _, e := range a.reqs {
			reqList = append(reqList, *e)
		}
		sort.Slice(reqList, func(i, j int) bool {
			if reqList[i].Quantity != reqList[j].Quantity {
				return reqList[i].Quantity > reqList[j].Quantity
			}
			if reqList[i].ResourceKey != reqList[j].ResourceKey {
				return reqList[i].ResourceKey < reqList[j].ResourceKey
			}
			if reqList[i].Sharing != reqList[j].Sharing {
				return reqList[i].Sharing < reqList[j].Sharing
			}
			if reqList[i].ClassID != reqList[j].ClassID {
				return reqList[i].ClassID < reqList[j].ClassID
			}
			return reqList[i].ID < reqList[j].ID
		})
		allNodes := make([]string, 0, len(a.nodes))
		for n := range a.nodes {
			allNodes = append(allNodes, n)
		}
		sort.Strings(allNodes)
		nodeCount := len(allNodes)
		nodePreview := allNodes
		if len(nodePreview) > 5 {
			nodePreview = nodePreview[:5]
		}
		status := GPUWorkloadStatusRunning
		switch {
		case a.pending > 0 && a.running == 0 && a.unknown == 0:
			status = GPUWorkloadStatusPending
		case a.pending > 0 || a.unknown > 0 || len(a.issues) > 0:
			status = GPUWorkloadStatusDegraded
		}
		var fracList []GPUFractionalRequestEntry
		for fk, podCount := range a.fracs {
			fracList = append(fracList, GPUFractionalRequestEntry{
				Provider: fk.provider,
				Label:    fk.label,
				Pods:     podCount,
			})
		}
		sort.Slice(fracList, func(i, j int) bool {
			if fracList[i].Pods != fracList[j].Pods {
				return fracList[i].Pods > fracList[j].Pods
			}
			if fracList[i].Provider != fracList[j].Provider {
				return fracList[i].Provider < fracList[j].Provider
			}
			return fracList[i].Label < fracList[j].Label
		})
		kaiQueue := ""
		if len(a.kaiQueues) == 1 {
			for q := range a.kaiQueues {
				kaiQueue = q
			}
		}
		kueueWL := kueueByOwner[kueueOwnerKey(rootKey, a.ref.uid)]
		var vclusterAttr *GPUVClusterAttribution
		var allVClusters []accelerators.VClusterRef
		if len(a.vclusters) > 0 {
			allVClusters = make([]accelerators.VClusterRef, 0, len(a.vclusters))
			for _, ref := range a.vclusters {
				allVClusters = append(allVClusters, ref)
			}
			sortVClusterRefs(allVClusters)
			if len(allVClusters) == 1 && !a.nonVCluster {
				only := allVClusters[0]
				vclusterAttr = &GPUVClusterAttribution{
					ID:            only.ID,
					Name:          only.Name,
					HostNamespace: only.HostNamespace,
				}
				if len(a.tenantNS) == 1 {
					for ns := range a.tenantNS {
						vclusterAttr.TenantNamespace = ns
					}
				}
				if len(a.tenantNames) == 1 {
					for name := range a.tenantNames {
						vclusterAttr.TenantName = name
					}
				}
			} else {
				vclusterAttr = &GPUVClusterAttribution{
					Mixed:               true,
					IncludesNonVCluster: a.nonVCluster,
				}
			}
		}
		var allTenantNS, allTenantNames []string
		for ns := range a.tenantNS {
			allTenantNS = append(allTenantNS, ns)
		}
		for name := range a.tenantNames {
			allTenantNames = append(allTenantNames, name)
		}
		rows = append(rows, GPUWorkloadRow{
			ID:                 rootKey,
			Ref:                a.ref,
			PodCount:           a.pods,
			RunningPods:        a.running,
			PendingPods:        a.pending,
			UnknownPods:        a.unknown,
			Status:             status,
			Requests:           reqList,
			FractionalRequests: fracList,
			Nodes:              nodePreview,
			NodeCount:          nodeCount,
			Issues:             a.issues,
			UID:                a.ref.uid,
			KueueWorkload:      kueueWL.name,
			KueueWorkloadUID:   kueueWL.uid,
			KAIQueue:           kaiQueue,
			VCluster:           vclusterAttr,
			allNodes:           allNodes,
			allVClusters:       allVClusters,
			allTenantNS:        allTenantNS,
			allTenantNames:     allTenantNames,
		})
	}

	sort.Slice(rows, func(i, j int) bool {
		ai, aj := len(rows[i].Issues) > 0, len(rows[j].Issues) > 0
		if ai != aj {
			return ai
		}
		if rows[i].PendingPods != rows[j].PendingPods {
			return rows[i].PendingPods > rows[j].PendingPods
		}
		qi, qj := workloadLeadQuantity(rows[i]), workloadLeadQuantity(rows[j])
		if qi != qj {
			return qi > qj
		}
		if rows[i].Ref.Namespace != rows[j].Ref.Namespace {
			return rows[i].Ref.Namespace < rows[j].Ref.Namespace
		}
		if rows[i].Ref.Name != rows[j].Ref.Name {
			return rows[i].Ref.Name < rows[j].Ref.Name
		}
		return rows[i].ID < rows[j].ID
	})
	return rows
}

// kueueWorkloadsByController maps a controller (subject key and UID, so a
// recreated controller doesn't inherit its predecessor's Workload) to the
// unfinished, undeleted Kueue Workload it controls, or none when it controls several.
func kueueWorkloadsByController(workloads []*unstructured.Unstructured) map[string]kueueWorkloadID {
	out := map[string]kueueWorkloadID{}
	for _, wl := range workloads {
		if wl == nil || wl.GetDeletionTimestamp() != nil || gpus.KueueWorkloadFinished(wl) {
			continue
		}
		owner := metav1.GetControllerOfNoCopy(wl)
		if owner == nil || owner.UID == "" {
			continue
		}
		key := kueueOwnerKey(gpus.SubjectKey(resourceid.GroupFromAPIVersion(owner.APIVersion), owner.Kind, wl.GetNamespace(), owner.Name), owner.UID)
		if _, seen := out[key]; seen {
			out[key] = kueueWorkloadID{}
			continue
		}
		out[key] = kueueWorkloadID{name: wl.GetName(), uid: wl.GetUID()}
	}
	return out
}

type kueueWorkloadID struct {
	name string
	uid  types.UID
}

func kueueOwnerKey(subjectKey string, uid types.UID) string {
	if uid == "" {
		return ""
	}
	return subjectKey + "\x00" + string(uid)
}

func countResolvedWorkloadsInNamespaces(podRoots map[string]GPUWorkloadRef, namespaces []string) int {
	roots := map[string]struct{}{}
	for podKey, ref := range podRoots {
		if len(namespaces) > 0 {
			podNS, _, _ := strings.Cut(podKey, "/")
			if !slices.Contains(namespaces, podNS) {
				continue
			}
		}
		roots[gpus.SubjectKey(ref.Group, ref.Kind, ref.Namespace, ref.Name)] = struct{}{}
	}
	return len(roots)
}

func workloadLeadQuantity(row GPUWorkloadRow) int64 {
	var best int64
	for _, r := range row.Requests {
		if r.Quantity > best {
			best = r.Quantity
		}
	}
	return best
}

func deviceMatchesSearch(dev gpus.DeviceRow, q string) bool {
	return strings.Contains(strings.ToLower(dev.NodeName), q) ||
		strings.Contains(strings.ToLower(dev.PoolName), q) ||
		strings.Contains(strings.ToLower(dev.SliceName), q) ||
		strings.Contains(strings.ToLower(dev.Product), q) ||
		strings.Contains(strings.ToLower(dev.ResourceKey), q) ||
		strings.Contains(strings.ToLower(string(dev.Sharing)), q) ||
		strings.Contains(strings.ToLower(dev.MIGProfile), q)
}

func workloadRequestEntryID(sharing accelerators.SharingMode, resourceKey, groupKey string) string {
	sum := sha256.Sum256([]byte(string(sharing) + "\x00" + resourceKey + "\x00" + groupKey))
	return hex.EncodeToString(sum[:6])
}

func workloadMatchesClass(row GPUWorkloadRow, classID, classResourceKey string) bool {
	for _, req := range row.Requests {
		if req.ClassID == classID || slices.Contains(req.matchedClassIDs, classID) {
			return true
		}
		// Unscheduled pending extended-resource pods have no node-resolved classID;
		// match only non-DRA pending demand against classes sharing the requested
		// resource key so already-allocated DRA claims with missing slices never
		// falsely match unrelated classes of the same driver.
		if req.ClassID == "" && len(req.matchedClassIDs) == 0 && req.pending && req.Sharing != accelerators.SharingDRA && classResourceKey != "" && req.ResourceKey == classResourceKey {
			return true
		}
	}
	return false
}

func workloadMatchesSearch(row GPUWorkloadRow, q string) bool {
	if strings.Contains(strings.ToLower(row.Ref.Name), q) ||
		strings.Contains(strings.ToLower(row.Ref.Namespace), q) ||
		strings.Contains(strings.ToLower(row.Ref.Kind), q) {
		return true
	}
	for _, n := range row.allNodes {
		if strings.Contains(strings.ToLower(n), q) {
			return true
		}
	}
	for _, req := range row.Requests {
		if strings.Contains(strings.ToLower(req.Product), q) ||
			strings.Contains(strings.ToLower(req.ResourceKey), q) {
			return true
		}
	}
	if row.KAIQueue != "" && strings.Contains(strings.ToLower(row.KAIQueue), q) {
		return true
	}
	for _, frac := range row.FractionalRequests {
		if strings.Contains(strings.ToLower(frac.Label), q) ||
			strings.Contains(strings.ToLower(string(frac.Provider)), q) {
			return true
		}
	}
	if row.VCluster != nil {
		if strings.Contains(strings.ToLower(row.VCluster.Name), q) ||
			strings.Contains(strings.ToLower(row.VCluster.HostNamespace), q) ||
			strings.Contains(strings.ToLower(row.VCluster.TenantNamespace), q) ||
			strings.Contains(strings.ToLower(row.VCluster.TenantName), q) ||
			strings.Contains(strings.ToLower(row.VCluster.ID), q) {
			return true
		}
	}
	for _, vc := range row.allVClusters {
		if strings.Contains(strings.ToLower(vc.Name), q) ||
			strings.Contains(strings.ToLower(vc.HostNamespace), q) ||
			strings.Contains(strings.ToLower(vc.ID), q) {
			return true
		}
	}
	for _, ns := range row.allTenantNS {
		if strings.Contains(strings.ToLower(ns), q) {
			return true
		}
	}
	for _, name := range row.allTenantNames {
		if strings.Contains(strings.ToLower(name), q) {
			return true
		}
	}
	return false
}

func sortVClusterRefs(refs []accelerators.VClusterRef) {
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].Name != refs[j].Name {
			return refs[i].Name < refs[j].Name
		}
		if refs[i].HostNamespace != refs[j].HostNamespace {
			return refs[i].HostNamespace < refs[j].HostNamespace
		}
		return refs[i].ID < refs[j].ID
	})
}

func collectVisibleVClusters(rows []GPUWorkloadRow) []accelerators.VClusterRef {
	seen := map[string]accelerators.VClusterRef{}
	for _, r := range rows {
		if r.VCluster != nil && !r.VCluster.Mixed && r.VCluster.ID != "" {
			seen[r.VCluster.ID] = accelerators.VClusterRef{
				ID:            r.VCluster.ID,
				Name:          r.VCluster.Name,
				HostNamespace: r.VCluster.HostNamespace,
			}
		}
	}
	out := make([]accelerators.VClusterRef, 0, len(seen))
	for _, vc := range seen {
		out = append(out, vc)
	}
	sortVClusterRefs(out)
	return out
}

func workloadMatchesVCluster(row GPUWorkloadRow, vclusterID string) bool {
	// Only match pure single-vCluster rows so filtering by a tenant never
	// returns a mixed host workload's combined requests or telemetry.
	return row.VCluster != nil && !row.VCluster.Mixed && row.VCluster.ID == vclusterID
}

// draExtendedClaimVisible reports whether the exact implicit ResourceClaim
// backing pod's DRA-satisfied extended resource requests is present in
// draClaimKeys. Checking the exact claim name ensures an unrelated explicit DRA
// claim on the same Pod never suppresses a DRA-backed extended request whose
// implicit claim is absent or unreadable.
func draExtendedClaimVisible(pod *corev1.Pod, draClaimKeys map[string]string) bool {
	if pod == nil || pod.Status.ExtendedResourceClaimStatus == nil || pod.Status.ExtendedResourceClaimStatus.ResourceClaimName == "" {
		return false
	}
	_, ok := draClaimKeys[pod.Namespace+"/"+pod.Status.ExtendedResourceClaimStatus.ResourceClaimName]
	return ok
}

// computeGPUOverviewHolders rolls up bound, non-terminal GPU Pods by readable
// controller root and by namespace for the Overview "Who holds GPUs" panel.
// Unscheduled pending Pods are never counted as current holders, and
// non-whole-GPU units (MIG slices, virtual shares, DRA claims, or node-denied
// requests) stay structured in OtherUnits and never sum into GPUs.
func computeGPUOverviewHolders(
	snap *gpuClusterSnapshot,
	podRoots map[string]GPUWorkloadRef,
	selectedNamespaces []string,
	lowerBound bool,
) *GPUOverviewHolders {
	classByID := make(map[string]gpus.AcceleratorClass, len(snap.model.Classes))
	for _, c := range snap.model.Classes {
		classByID[c.ID] = c
	}

	// holderUnitKey preserves full unit/sharing identity so incompatible share
	// configurations (e.g. whole-GPU shares vs MIG shares, or 2× vs 4×) are
	// never summed together or ranked against each other.
	type holderUnitKey struct {
		unit          accelerators.Unit
		resourceKey   string
		migProfile    string
		sharing       accelerators.SharingMode
		sharingFactor int
		unitLabel     string
	}
	type holderBucket struct {
		ref            GPUWorkloadRef
		namespace      string
		workloads      map[string]struct{}
		pods           int
		gpus           int64
		product        string
		productMixed   bool
		otherByUnit    map[holderUnitKey]int64
		draClaims      map[string]struct{}
		runningSince   *time.Time
		singleOtherKey *holderUnitKey
		singleOtherQty int64
	}
	newBucket := func(ref GPUWorkloadRef, ns string, trackWorkloads bool) *holderBucket {
		var wls map[string]struct{}
		if trackWorkloads {
			wls = map[string]struct{}{}
		}
		return &holderBucket{
			ref:         ref,
			namespace:   ns,
			workloads:   wls,
			otherByUnit: map[holderUnitKey]int64{},
			draClaims:   map[string]struct{}{},
		}
	}
	mergeProduct := func(cur string, curMixed bool, next string, nextMixed bool) (string, bool) {
		if curMixed || nextMixed {
			return "", true
		}
		if next == "" {
			return cur, false
		}
		if cur == "" || cur == next {
			return next, false
		}
		return "", true
	}
	addToBucket := func(b *holderBucket, rootKey string, gpuQty int64, podProduct string, podProductMixed bool, other map[holderUnitKey]int64, claimKeys map[string]string, runningSince *time.Time) {
		if rootKey != "" && b.workloads != nil {
			b.workloads[rootKey] = struct{}{}
		}
		b.pods++
		b.gpus += gpuQty
		b.product, b.productMixed = mergeProduct(b.product, b.productMixed, podProduct, podProductMixed)
		for uk, q := range other {
			b.otherByUnit[uk] += q
		}
		for cn := range claimKeys {
			b.draClaims[cn] = struct{}{}
		}
		if runningSince != nil && (b.runningSince == nil || runningSince.Before(*b.runningSince)) {
			t := *runningSince
			b.runningSince = &t
		}
	}

	byWorkload := map[string]*holderBucket{}
	byNamespace := map[string]*holderBucket{}
	nodesReadable, observedNodes := observedNodeSet(snap)

	for _, pod := range snap.pods {
		if pod == nil || pod.Spec.NodeName == "" || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		if accelerators.IsKAIReservationPod(pod) {
			continue
		}
		if len(selectedNamespaces) > 0 && !slices.Contains(selectedNamespaces, pod.Namespace) {
			continue
		}
		reqs := accelerators.EffectivePodAcceleratorRequests(pod)
		draClaimKeys := gpus.PodGPUClaimKeys(pod, snap.gpuClaimDrivers)
		var gpuQty int64
		podProduct := ""
		podProductMixed := false
		podOther := map[holderUnitKey]int64{}

		entries, hasGPUHolding := classifyPodAcceleratorEntries(pod, reqs, draClaimKeys, snap, classByID, nodesReadable, observedNodes, true)
		for _, item := range entries {
			classified := item.Classified
			if classified.ConfirmedExclusive {
				gpuQty += item.Quantity
				if accelerators.IsIdentifiedProduct(classified.Product) {
					podProduct, podProductMixed = mergeProduct(podProduct, podProductMixed, classified.Product, false)
				} else {
					podProduct, podProductMixed = "", true
				}
			} else {
				uk := holderUnitKey{
					unit:          classified.Unit,
					resourceKey:   item.ResourceKey,
					migProfile:    classified.MIGProfile,
					sharing:       classified.Sharing,
					sharingFactor: classified.SharingFactor,
					unitLabel:     classified.UnitLabel,
				}
				podOther[uk] += item.Quantity
				if item.ResolvedNode && classified.Unit != accelerators.UnitUnknown && accelerators.IsIdentifiedProduct(classified.Product) {
					podProduct, podProductMixed = mergeProduct(podProduct, podProductMixed, classified.Product, false)
				} else {
					podProduct, podProductMixed = "", true
				}
			}
		}
		if len(draClaimKeys) > 0 {
			hasGPUHolding = true
			// DRA ResourceClaims do not bind to a single NodeClass model without
			// per-device slice matching, so leave holder Product omitted.
			podProduct, podProductMixed = "", true
		}
		if !hasGPUHolding {
			continue
		}

		var podRunningSince *time.Time
		if pod.Status.Phase == corev1.PodRunning && pod.Status.StartTime != nil && !pod.Status.StartTime.Time.IsZero() {
			t := pod.Status.StartTime.Time.UTC()
			podRunningSince = &t
		}

		root, ok := podRoots[pod.Namespace+"/"+pod.Name]
		if !ok {
			root = GPUWorkloadRef{Kind: "Pod", Namespace: pod.Namespace, Name: pod.Name}
		}
		rootKey := gpus.SubjectKey(root.Group, root.Kind, root.Namespace, root.Name)
		wb, exists := byWorkload[rootKey]
		if !exists {
			wb = newBucket(root, pod.Namespace, false)
			byWorkload[rootKey] = wb
		}
		addToBucket(wb, "", gpuQty, podProduct, podProductMixed, podOther, draClaimKeys, podRunningSince)

		nb, exists := byNamespace[pod.Namespace]
		if !exists {
			nb = newBucket(GPUWorkloadRef{}, pod.Namespace, true)
			byNamespace[pod.Namespace] = nb
		}
		addToBucket(nb, rootKey, gpuQty, podProduct, podProductMixed, podOther, draClaimKeys, podRunningSince)
	}

	draUnitKey := holderUnitKey{
		unit:        accelerators.UnitDRAClaim,
		resourceKey: "dra:claim",
		unitLabel:   accelerators.UnitPlural(accelerators.UnitDRAClaim),
	}
	prepareRankKey := func(b *holderBucket) {
		if b.productMixed {
			b.product = ""
		}
		totalKinds := len(b.otherByUnit)
		hasDRA := len(b.draClaims) > 0
		if hasDRA {
			totalKinds++
		}
		if totalKinds != 1 {
			return
		}
		if hasDRA {
			k := draUnitKey
			b.singleOtherKey = &k
			b.singleOtherQty = int64(len(b.draClaims))
			return
		}
		for uk, q := range b.otherByUnit {
			k := uk
			b.singleOtherKey = &k
			b.singleOtherQty = q
			return
		}
	}
	buildOtherUnits := func(b *holderBucket) []GPUHolderUnit {
		totalKinds := len(b.otherByUnit)
		hasDRA := len(b.draClaims) > 0
		if hasDRA {
			totalKinds++
		}
		if totalKinds == 0 {
			return nil
		}
		keys := make([]holderUnitKey, 0, totalKinds)
		for uk := range b.otherByUnit {
			keys = append(keys, uk)
		}
		if hasDRA {
			keys = append(keys, draUnitKey)
		}
		sort.Slice(keys, func(i, j int) bool {
			if keys[i].unit != keys[j].unit {
				return keys[i].unit < keys[j].unit
			}
			if keys[i].unitLabel != keys[j].unitLabel {
				return keys[i].unitLabel < keys[j].unitLabel
			}
			if keys[i].resourceKey != keys[j].resourceKey {
				return keys[i].resourceKey < keys[j].resourceKey
			}
			if keys[i].migProfile != keys[j].migProfile {
				return keys[i].migProfile < keys[j].migProfile
			}
			if keys[i].sharing != keys[j].sharing {
				return keys[i].sharing < keys[j].sharing
			}
			return keys[i].sharingFactor < keys[j].sharingFactor
		})
		labelCounts := make(map[string]int, len(keys))
		for _, uk := range keys {
			labelCounts[uk.unitLabel]++
		}
		out := make([]GPUHolderUnit, 0, len(keys))
		for _, uk := range keys {
			qty := b.otherByUnit[uk]
			if uk == draUnitKey {
				qty = int64(len(b.draClaims))
			}
			label := uk.unitLabel
			if labelCounts[label] > 1 && uk.resourceKey != "" {
				label = fmt.Sprintf("%s (%s)", label, uk.resourceKey)
			}
			out = append(out, GPUHolderUnit{
				Unit:      uk.unit,
				UnitLabel: label,
				Quantity:  qty,
			})
		}
		return out
	}
	rankBuckets := func(m map[string]*holderBucket, lessTie func(a, b *holderBucket) bool) ([]*holderBucket, bool, int) {
		list := make([]*holderBucket, 0, len(m))
		for _, b := range m {
			prepareRankKey(b)
			list = append(list, b)
		}
		// Only compare non-GPU quantities when every zero-GPU bucket in the list
		// shares the exact same single unit+sharing identity — preserving strict
		// weak ordering without ever comparing incompatible units or share factors.
		var sharedOtherKey *holderUnitKey
		uniformOther := true
		zeroGPUBuckets := 0
		for _, b := range list {
			if b.gpus > 0 {
				continue
			}
			zeroGPUBuckets++
			if !uniformOther {
				continue
			}
			if b.singleOtherKey == nil {
				uniformOther = false
				continue
			}
			if sharedOtherKey == nil {
				sharedOtherKey = b.singleOtherKey
			} else if *b.singleOtherKey != *sharedOtherKey {
				uniformOther = false
			}
		}
		sort.Slice(list, func(i, j int) bool {
			a, b := list[i], list[j]
			if a.gpus != b.gpus {
				return a.gpus > b.gpus
			}
			if a.gpus == 0 && uniformOther && sharedOtherKey != nil && a.singleOtherQty != b.singleOtherQty {
				return a.singleOtherQty > b.singleOtherQty
			}
			if a.pods != b.pods {
				return a.pods > b.pods
			}
			return lessTie(a, b)
		})
		mixedFallback := !uniformOther && zeroGPUBuckets > 1
		if len(list) > gpusOverviewTopHolder {
			omittedNonExclusive := 0
			for _, b := range list[gpusOverviewTopHolder:] {
				if b.gpus == 0 && (len(b.otherByUnit) > 0 || len(b.draClaims) > 0) {
					omittedNonExclusive++
				}
			}
			return list[:gpusOverviewTopHolder], mixedFallback, omittedNonExclusive
		}
		return list, mixedFallback, 0
	}

	rankedWL, wlMixedFallback, omittedNonExclWL := rankBuckets(byWorkload, func(a, b *holderBucket) bool {
		if a.ref.Namespace != b.ref.Namespace {
			return a.ref.Namespace < b.ref.Namespace
		}
		if a.ref.Name != b.ref.Name {
			return a.ref.Name < b.ref.Name
		}
		if a.ref.Kind != b.ref.Kind {
			return a.ref.Kind < b.ref.Kind
		}
		return a.ref.Group < b.ref.Group
	})
	topWorkloads := make([]GPUHolderRow, 0, len(rankedWL))
	for _, b := range rankedWL {
		topWorkloads = append(topWorkloads, GPUHolderRow{
			Ref:          b.ref,
			Pods:         b.pods,
			GPUs:         b.gpus,
			Product:      b.product,
			OtherUnits:   buildOtherUnits(b),
			RunningSince: b.runningSince,
		})
	}

	rankedNS, nsMixedFallback, omittedNonExclNS := rankBuckets(byNamespace, func(a, b *holderBucket) bool {
		if len(a.workloads) != len(b.workloads) {
			return len(a.workloads) > len(b.workloads)
		}
		return a.namespace < b.namespace
	})
	topNamespaces := make([]GPUNamespaceHolderRow, 0, len(rankedNS))
	for _, b := range rankedNS {
		topNamespaces = append(topNamespaces, GPUNamespaceHolderRow{
			Namespace:    b.namespace,
			Workloads:    len(b.workloads),
			Pods:         b.pods,
			GPUs:         b.gpus,
			Product:      b.product,
			OtherUnits:   buildOtherUnits(b),
			RunningSince: b.runningSince,
		})
	}

	return &GPUOverviewHolders{
		ByWorkload:                    topWorkloads,
		TotalWorkloads:                len(byWorkload),
		ByNamespace:                   topNamespaces,
		TotalNamespaces:               len(byNamespace),
		LowerBound:                    lowerBound,
		WorkloadMixedUnitFallback:     wlMixedFallback,
		NamespaceMixedUnitFallback:    nsMixedFallback,
		OmittedNonExclusiveWorkloads:  omittedNonExclWL,
		OmittedNonExclusiveNamespaces: omittedNonExclNS,
	}
}
