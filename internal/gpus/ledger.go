package gpus

import (
	"fmt"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/pkg/accelerators"
	"github.com/skyhook-io/radar/pkg/health"
)

func isTerminalPod(pod *corev1.Pod) bool {
	return pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed
}

func isDaemonSetPod(pod *corev1.Pod) bool {
	owner := metav1.GetControllerOf(pod)
	if owner == nil || owner.Kind != "DaemonSet" {
		return false
	}
	return schema.FromAPIVersionAndKind(owner.APIVersion, owner.Kind).Group == "apps"
}

func isPendingUnscheduledPod(pod *corev1.Pod) bool {
	if pod == nil || isTerminalPod(pod) {
		return false
	}
	if pod.Spec.NodeName != "" || pod.DeletionTimestamp != nil {
		return false
	}
	if isDaemonSetPod(pod) || len(pod.Spec.SchedulingGates) > 0 {
		return false
	}
	return true
}

func isNodeReady(node *corev1.Node) *bool {
	if node == nil {
		return nil
	}
	for _, cond := range node.Status.Conditions {
		if cond.Type == corev1.NodeReady {
			ready := cond.Status == corev1.ConditionTrue
			return &ready
		}
	}
	return nil
}

func nodePending(node *corev1.Node) *NodePending {
	lifecycle := health.NodeLifecycle(node, time.Now())
	if lifecycle.Pending == "" {
		return nil
	}
	return &NodePending{Label: lifecycle.Label, Level: lifecycle.Level}
}

type workspaceClassAgg struct {
	class                       AcceleratorClass
	nodeNames                   map[string]struct{}
	allocTotal                  int64
	reqTotal                    int64
	unallocatedTotal            int64
	maxNodeUnallocated          int64
	maxNodeAllocatable          int64
	unavailableUnallocatedTotal int64
	excessRequestedTotal        int64
	notAllocTotal               int64
	completeTaintedTotal        int64
	publishingTaintedTotal      int64
	hasCompletePool             bool
	hasIncompletePool           bool
	hasDuplicatePool            bool
	unquantified                bool
	hasObservedNode             bool
	hasMissingNode              bool
	hasPoolScopedSlice          bool
}

type draSliceRecord struct {
	info  DRASliceInfo
	entry accelerators.NodeAcceleratorEntry
}

type draDeviceKey struct {
	driver string
	pool   string
	device string
}

type nodeKeyPair struct {
	node string
	key  string
}

type podPendingMeta struct {
	waitingSince *time.Time
	reqsByKey    map[string]int64
}

type deniedNodeKeyAgg struct {
	nodeName string
	key      string
	classID  string
	req      int64
	pods     int64
}

type workspaceBuilder struct {
	in             WorkspaceInput
	model          WorkspaceModel
	nodesReadable  bool
	podsReadable   bool
	claimsComplete bool
	slicesComplete bool

	hasGPU    bool
	sourceSet map[DiscoverySource]bool

	classesByID       map[string]*workspaceClassAgg
	nodeEntriesByNode map[string][]accelerators.NodeAcceleratorEntry
	nodeByName        map[string]*corev1.Node
	nodeClassSets     map[string]map[string]struct{}

	gpuNodeNames           map[string]bool
	extendedGPUNodeNames   map[string]bool
	provablePhysical       int64
	provableNodes          int
	observedGPUNodes       int
	unprovableNodes        int
	hasPartialNodePhysical bool
	hasUnmappedDRASupply   bool

	draIncomplete      bool
	draRecords         []draSliceRecord
	draDeviceClass     map[draDeviceKey]string
	ambiguousDRADevice map[draDeviceKey]bool

	gpuClaimDrivers       map[string]string
	allocatedNonGPUClaims map[string]bool

	kueueAwaitingCount            int64
	hasUnresolvedKueueDRAAwaiting bool
	hasUnresolvedKueueDRA         bool

	requestedByNodeKey              map[nodeKeyPair]int64
	podsByNodeKey                   map[nodeKeyPair]int64
	gpuPodKeys                      map[string]bool
	gpuPodClasses                   map[string]map[string]struct{}
	gpuPodNode                      map[string]string
	attentionGPUNodeNames           map[string]bool
	gpuPodPending                   map[string]podPendingMeta
	pendingGPUPodCount              int64
	pendingReqsByKey                map[string]int64
	hasUnresolvedPendingDRAClaims   bool
	hasUnresolvedAttentionDRAClaims bool
	deniedDeviceMap                 map[nodeKeyPair]*deniedNodeKeyAgg

	nodeIssues       map[string][]AttentionItem
	classIssueCounts map[string]int
}

func newWorkspaceBuilder(in WorkspaceInput) *workspaceBuilder {
	claimsComplete := in.ResourceClaimsState == "" ||
		in.ResourceClaimsState == SourceFull ||
		in.ResourceClaimsState == SourceNotInstalled
	slicesComplete := in.ResourceSlicesState == "" ||
		in.ResourceSlicesState == SourceFull ||
		in.ResourceSlicesState == SourceNotInstalled
	return &workspaceBuilder{
		in: in,
		model: WorkspaceModel{
			DiscoverySources:                []DiscoverySource{},
			Classes:                         []AcceleratorClass{},
			Devices:                         []DeviceRow{},
			Attention:                       []AttentionItem{},
			WorkloadAttentionKeysByNS:       map[string][]string{},
			NodeClassByKey:                  map[string]string{},
			ClaimClassesByKey:               map[string][]string{},
			PartialClaimKeys:                map[string]bool{},
			UnresolvedDRAPodNamespaces:      map[string]bool{},
			UnresolvedBoundDRAPodNamespaces: map[string]bool{},
		},
		nodesReadable:         in.NodesState == SourceFull || in.NodesState == SourcePartial,
		podsReadable:          in.PodsState == SourceFull || in.PodsState == SourcePartial,
		claimsComplete:        claimsComplete,
		slicesComplete:        slicesComplete,
		sourceSet:             map[DiscoverySource]bool{},
		classesByID:           map[string]*workspaceClassAgg{},
		nodeEntriesByNode:     map[string][]accelerators.NodeAcceleratorEntry{},
		nodeByName:            map[string]*corev1.Node{},
		nodeClassSets:         map[string]map[string]struct{}{},
		gpuNodeNames:          map[string]bool{},
		extendedGPUNodeNames:  map[string]bool{},
		draDeviceClass:        map[draDeviceKey]string{},
		ambiguousDRADevice:    map[draDeviceKey]bool{},
		allocatedNonGPUClaims: map[string]bool{},
		requestedByNodeKey:    map[nodeKeyPair]int64{},
		podsByNodeKey:         map[nodeKeyPair]int64{},
		gpuPodKeys:            map[string]bool{},
		gpuPodClasses:         map[string]map[string]struct{}{},
		gpuPodNode:            map[string]string{},
		attentionGPUNodeNames: map[string]bool{},
		gpuPodPending:         map[string]podPendingMeta{},
		pendingReqsByKey:      map[string]int64{},
		deniedDeviceMap:       map[nodeKeyPair]*deniedNodeKeyAgg{},
		nodeIssues:            map[string][]AttentionItem{},
		classIssueCounts:      map[string]int{},
	}
}

func (b *workspaceBuilder) addSource(src DiscoverySource) {
	if !b.sourceSet[src] {
		b.sourceSet[src] = true
		b.model.DiscoverySources = append(b.model.DiscoverySources, src)
	}
}

func (b *workspaceBuilder) addNodeClass(nodeName, classID string) {
	if nodeName == "" || classID == "" {
		return
	}
	set := b.nodeClassSets[nodeName]
	if set == nil {
		set = map[string]struct{}{}
		b.nodeClassSets[nodeName] = set
	}
	set[classID] = struct{}{}
}

func (b *workspaceBuilder) addPodClass(podSubject, cid string) {
	if cid == "" {
		return
	}
	if b.gpuPodClasses[podSubject] == nil {
		b.gpuPodClasses[podSubject] = map[string]struct{}{}
	}
	b.gpuPodClasses[podSubject][cid] = struct{}{}
}

// BuildWorkspace builds the pure GPU/accelerator workspace model.
func BuildWorkspace(in WorkspaceInput) WorkspaceModel {
	b := newWorkspaceBuilder(in)
	b.ingestNodes()
	b.ingestDRASlices()
	b.ingestResourceClaims()
	b.ingestKueueWorkloads()
	b.ingestPods()
	b.finalizeDiscoveryAndPhysicalInventory()
	if !in.SkipAttention {
		b.foldAttention()
	}
	b.computePerNodeOccupancy()
	b.finalizeClasses()
	if !in.SkipDevices {
		b.buildDevices()
	}
	b.buildWaitingSummary()
	return b.model
}

// 1. Classify readable Nodes + compute physical GPU inventory once per node.
func (b *workspaceBuilder) ingestNodes() {
	for _, node := range b.in.Nodes {
		if node == nil {
			continue
		}
		b.nodeByName[node.Name] = node
		entries := accelerators.ClassifyNode(node)
		if len(entries) == 0 {
			continue
		}
		nodeHasGPU := false
		for _, e := range entries {
			if e.Family == accelerators.FamilyGPU {
				b.hasGPU = true
				nodeHasGPU = true
				b.addSource(DiscoveryNodes)
			}
			cid := e.ClassID()
			b.model.NodeClassByKey[node.Name+"\x00"+e.ResourceKey] = cid
			b.addNodeClass(node.Name, cid)

			agg, ok := b.classesByID[cid]
			if !ok {
				agg = &workspaceClassAgg{
					class: AcceleratorClass{
						ID:            cid,
						Family:        e.Family,
						Vendor:        e.Vendor,
						Product:       e.Product,
						Sharing:       e.Sharing,
						SharingFactor: e.SharingFactor,
						MIGProfile:    e.MIGProfile,
						ResourceKey:   e.ResourceKey,
						Unit:          e.Unit,
						UnitLabel:     accelerators.UnitPlural(e.Unit),
					},
					nodeNames: map[string]struct{}{},
				}
				b.classesByID[cid] = agg
			}
			agg.nodeNames[node.Name] = struct{}{}
			agg.hasObservedNode = true
			agg.allocTotal += e.Allocatable
			if e.Capacity > e.Allocatable {
				agg.notAllocTotal += e.Capacity - e.Allocatable
			}
		}
		b.nodeEntriesByNode[node.Name] = entries
		if nodeHasGPU {
			b.gpuNodeNames[node.Name] = true
			b.extendedGPUNodeNames[node.Name] = true
			b.observedGPUNodes++
			if phys, exact, provable := accelerators.NodePhysicalGPUCount(node); provable {
				b.provablePhysical += phys
				if exact {
					b.provableNodes++
				} else {
					b.unprovableNodes++
					b.hasPartialNodePhysical = true
				}
			} else {
				b.unprovableNodes++
			}
		}
	}
}

// 2. Populated GPU DRA ResourceSlices (latest generation per pool), plus
// static & dynamic MIG DRA slices preserved with Node association and claim joins.
func (b *workspaceBuilder) ingestDRASlices() {
	parsedDRA := b.in.ParsedDRA
	if parsedDRA == nil {
		parsedDRA = ParseDRASlices(b.in.ResourceSlices)
	}
	draSlices, draMIGSlices := parsedDRA.WholeGPUSlices, parsedDRA.MIGSlices
	b.draIncomplete = parsedDRA.Incomplete
	if !b.in.SkipDevices {
		b.draRecords = make([]draSliceRecord, 0, len(draSlices)+len(draMIGSlices))
	}
	registerDRASlice := func(info DRASliceInfo, unit accelerators.Unit, unitLabel string) {
		b.hasGPU = true
		b.addSource(DiscoveryResourceSlices)
		entry := accelerators.NodeAcceleratorEntry{
			NodeName:    info.NodeName,
			Family:      accelerators.FamilyGPU,
			Vendor:      accelerators.VendorForKey(info.Driver),
			Product:     info.Product,
			Sharing:     accelerators.SharingDRA,
			MIGProfile:  info.MIGProfile,
			ResourceKey: "dra:" + info.Driver,
			Unit:        unit,
			Allocatable: info.DeviceCount,
		}
		cid := entry.ClassID()
		for _, devName := range info.DeviceNames {
			dk := draDeviceKey{driver: info.Driver, pool: info.PoolName, device: devName}
			if info.PoolDuplicate {
				b.ambiguousDRADevice[dk] = true
				delete(b.draDeviceClass, dk)
				continue
			}
			if !b.ambiguousDRADevice[dk] {
				if prev, exists := b.draDeviceClass[dk]; exists && prev != cid {
					b.ambiguousDRADevice[dk] = true
					delete(b.draDeviceClass, dk)
				} else {
					b.draDeviceClass[dk] = cid
				}
			}
		}
		if info.NodeName != "" {
			b.addNodeClass(info.NodeName, cid)
			if !b.gpuNodeNames[info.NodeName] {
				// DRA-only GPU node: physical card count is not proven from
				// extended-resource labels, so count it as unprovable rather
				// than letting PhysicalInventory report an exact 0.
				b.gpuNodeNames[info.NodeName] = true
				b.observedGPUNodes++
				b.unprovableNodes++
			} else if b.extendedGPUNodeNames[info.NodeName] {
				// Hybrid node advertising both extended-resource GPUs and DRA
				// slices: extended labels alone cannot prove the full physical
				// card total across both supply surfaces, so downgrade to lower bound.
				b.hasPartialNodePhysical = true
			}
		} else {
			// Pool-scoped DRA slice without spec.nodeName still represents
			// unmapped physical GPU supply, so physical inventory cannot claim
			// exact 0.
			b.hasUnmappedDRASupply = true
		}
		agg, exists := b.classesByID[cid]
		if !exists {
			agg = &workspaceClassAgg{
				class: AcceleratorClass{
					ID:          cid,
					Family:      entry.Family,
					Vendor:      entry.Vendor,
					Product:     entry.Product,
					Sharing:     entry.Sharing,
					MIGProfile:  entry.MIGProfile,
					ResourceKey: entry.ResourceKey,
					Unit:        entry.Unit,
					UnitLabel:   unitLabel,
				},
				nodeNames: map[string]struct{}{},
			}
			b.classesByID[cid] = agg
		}
		agg.unquantified = agg.unquantified || info.Unquantified
		if info.NodeName != "" {
			agg.nodeNames[info.NodeName] = struct{}{}
		} else {
			agg.hasPoolScopedSlice = true
		}
		if info.PoolIncomplete || info.PoolDuplicate {
			// Kubernetes DRA withholds allocation from an incomplete pool
			// generation (until every slice publishes) or a duplicate-device
			// pool. Retain the class and DeviceRow as advertised inventory,
			// but exclude its devices from allocatable supply totals and keep
			// its taints separate from complete-pool taint totals so the taint
			// badge never exceeds the advertised count beside it.
			if info.PoolIncomplete {
				agg.hasIncompletePool = true
			}
			if info.PoolDuplicate {
				agg.hasDuplicatePool = true
			}
			agg.publishingTaintedTotal += info.TaintedCount
		} else {
			agg.hasCompletePool = true
			if !info.Unquantified {
				agg.allocTotal += info.DeviceCount
			}
			agg.completeTaintedTotal += info.TaintedCount
		}
		if !b.in.SkipDevices {
			b.draRecords = append(b.draRecords, draSliceRecord{info: info, entry: entry})
		}
	}
	for _, info := range draSlices {
		registerDRASlice(info, accelerators.UnitDRADevice, accelerators.UnitPlural(accelerators.UnitDRADevice))
	}
	for _, info := range draMIGSlices {
		registerDRASlice(info, accelerators.UnitMIGSlice, "DRA MIG slices")
	}
}

// 3. GPU DRA ResourceClaims (demand evidence + exact (driver, pool, device)
// slice attribution, preserving all proven classes on multi-class claims).
func (b *workspaceBuilder) ingestResourceClaims() {
	b.gpuClaimDrivers = GPUClaimDrivers(b.in.ResourceClaims)
	if len(b.gpuClaimDrivers) > 0 {
		b.hasGPU = true
		b.addSource(DiscoveryResourceClaims)
	}
	for _, claim := range b.in.ResourceClaims {
		if claim == nil {
			continue
		}
		claimKey := claim.GetNamespace() + "/" + claim.GetName()
		if draClaimAllocatedNonGPU(claim) {
			b.allocatedNonGPUClaims[claimKey] = true
			continue
		}
		refs := draClaimDeviceRefs(claim)
		if len(refs) == 0 {
			continue
		}
		resolvedSet := map[string]struct{}{}
		hasUnresolvedRef := false
		for _, ref := range refs {
			if ref.pool == "" || ref.device == "" {
				hasUnresolvedRef = true
				continue
			}
			dk := draDeviceKey{driver: ref.driver, pool: ref.pool, device: ref.device}
			if cid := b.draDeviceClass[dk]; cid != "" {
				resolvedSet[cid] = struct{}{}
			} else {
				hasUnresolvedRef = true
			}
		}
		if len(resolvedSet) > 0 {
			resolvedList := make([]string, 0, len(resolvedSet))
			for cid := range resolvedSet {
				resolvedList = append(resolvedList, cid)
			}
			sort.Strings(resolvedList)
			b.model.ClaimClassesByKey[claimKey] = resolvedList
			if hasUnresolvedRef {
				b.model.PartialClaimKeys[claimKey] = true
			}
		}
	}
}

// 4. Active Kueue Workloads requesting GPU keys (pre-Pod demand evidence
// and terse awaiting count linking to Capacity).
func (b *workspaceBuilder) ingestKueueWorkloads() {
	for _, wl := range b.in.KueueWorkloads {
		requestsGPU, awaiting, unresolvedDRA := kueueWorkloadGPUState(wl)
		if requestsGPU {
			b.hasGPU = true
			b.addSource(DiscoveryKueueWorkloads)
			if awaiting {
				b.kueueAwaitingCount++
			}
		} else if unresolvedDRA {
			b.hasUnresolvedKueueDRA = true
			if awaiting {
				b.hasUnresolvedKueueDRAAwaiting = true
			}
		}
	}
}

func buildPodInferredEntry(k, product string) (accelerators.NodeAcceleratorEntry, string) {
	family, _ := accelerators.FamilyForKey(k)
	vendor := accelerators.VendorForKey(k)
	unit := accelerators.DefaultUnitForKey(k)
	unitLabel := accelerators.UnitPlural(unit)
	sharing := accelerators.SharingUnknown
	migProfile := ""
	if p, ok := accelerators.ParseMIGProfile(k); ok {
		migProfile = p
		if strings.HasSuffix(k, ".shared") {
			sharing = accelerators.SharingTimeSliced
		} else {
			// Without an observed Node, an unsuffixed MIG key may still be
			// time-sliced/MPS shared; keep unit and sharing neutral.
			unit = accelerators.UnitUnknown
			unitLabel = k
		}
	} else if k == "nvidia.com/gpu.shared" {
		sharing = accelerators.SharingTimeSliced
	} else if k == "nvidia.com/vgpu" {
		sharing = accelerators.SharingHAMi
	} else if unit == accelerators.UnitGPU {
		// Without an observed Node, */gpu may be time-sliced, MPS, or
		// single-mode MIG; keep unit and sharing neutral using the key.
		unit = accelerators.UnitUnknown
		unitLabel = k
	}
	return accelerators.NodeAcceleratorEntry{
		Family:      family,
		Vendor:      vendor,
		Product:     product,
		Sharing:     sharing,
		MIGProfile:  migProfile,
		ResourceKey: k,
		Unit:        unit,
	}, unitLabel
}

func (b *workspaceBuilder) ensureDeniedClass(k string) (*workspaceClassAgg, string) {
	entry, unitLabel := buildPodInferredEntry(k, "Unknown (no Node access)")
	cid := entry.ClassID()
	agg, exists := b.classesByID[cid]
	if !exists {
		agg = &workspaceClassAgg{
			class: AcceleratorClass{
				ID:          cid,
				Family:      entry.Family,
				Vendor:      entry.Vendor,
				Product:     entry.Product,
				Sharing:     entry.Sharing,
				MIGProfile:  entry.MIGProfile,
				ResourceKey: k,
				Unit:        entry.Unit,
				UnitLabel:   unitLabel,
			},
			nodeNames: map[string]struct{}{},
		}
		b.classesByID[cid] = agg
	}
	return agg, cid
}

func (b *workspaceBuilder) recordUnresolvedDRAPod(pod *corev1.Pod) {
	if !(podHasUnresolvedDRAClaim(pod, b.allocatedNonGPUClaims, b.gpuClaimDrivers) ||
		podHasUnresolvedDeviceClassKey(pod, b.allocatedNonGPUClaims, b.gpuClaimDrivers)) {
		return
	}
	b.hasUnresolvedAttentionDRAClaims = true
	if pod.Spec.NodeName == "" {
		b.model.UnresolvedDRAPodNamespaces[pod.Namespace] = true
		if isPendingUnscheduledPod(pod) {
			b.hasUnresolvedPendingDRAClaims = true
		}
	} else {
		b.model.UnresolvedBoundDRAPodNamespaces[pod.Namespace] = true
	}
}

// 5. Non-terminal Pods requesting GPU/accelerator keys: discovery, scheduled
// requests per (node, resourceKey), pending GPU pod count, unresolved bound and
// unbound DRA claim tracking, and denied-nodes fallback.
func (b *workspaceBuilder) ingestPods() {
	for _, pod := range b.in.Pods {
		if pod == nil || isTerminalPod(pod) {
			continue
		}
		// Track unresolved DRA claims independently of whether the Pod also
		// carries a recognized extended GPU request so a hybrid Pod with one
		// known GPU request and a second unresolved DRA claim still marks
		// holder/demand certainty as a lower bound.
		b.recordUnresolvedDRAPod(pod)
		reqs := accelerators.EffectivePodAcceleratorRequests(pod)
		draClaimKeys := PodGPUClaimKeys(pod, b.gpuClaimDrivers)
		hasFractional := accelerators.HasFractionalGPURequest(pod)
		if len(reqs) == 0 && len(draClaimKeys) == 0 && !hasFractional {
			continue
		}
		podHasGPU := false
		for k := range reqs {
			if accelerators.IsGPUCountKey(k) {
				b.hasGPU = true
				podHasGPU = true
				b.addSource(DiscoveryPods)
			}
		}
		if hasFractional {
			b.hasGPU = true
			podHasGPU = true
			b.addSource(DiscoveryPods)
		}
		if len(draClaimKeys) > 0 {
			b.hasGPU = true
			podHasGPU = true
		}
		podSubject := SubjectKey("", "Pod", pod.Namespace, pod.Name)
		if podHasGPU {
			b.gpuPodKeys[podSubject] = true
			if pod.Spec.NodeName != "" {
				b.attentionGPUNodeNames[pod.Spec.NodeName] = true
				b.gpuPodNode[podSubject] = pod.Spec.NodeName
			}
			for claimKey := range draClaimKeys {
				for _, cid := range b.model.ClaimClassesByKey[claimKey] {
					b.addPodClass(podSubject, cid)
				}
			}
		}

		if podHasGPU && pod.Spec.NodeName == "" {
			podReqsByKey := map[string]int64{}
			for k, qty := range reqs {
				if !accelerators.IsGPUCountKey(k) || qty <= 0 {
					continue
				}
				podReqsByKey[k] += qty
			}
			waitSince := podSchedulingWaitSince(pod)
			b.gpuPodPending[podSubject] = podPendingMeta{
				waitingSince: waitSince,
				reqsByKey:    podReqsByKey,
			}
			if isPendingUnscheduledPod(pod) {
				b.pendingGPUPodCount++
				for k, qty := range podReqsByKey {
					b.pendingReqsByKey[k] += qty
				}
			}
		}
		if pod.Spec.NodeName == "" {
			if !b.nodesReadable {
				// Pending-only caller with denied nodes still gets a fallback
				// resource-key class row so the Overview ledger reflects demand.
				for k := range reqs {
					_, cid := b.ensureDeniedClass(k)
					b.addPodClass(podSubject, cid)
				}
			}
			continue
		}

		// Extended resource requests satisfied via DRA (status.extendedResourceClaimStatus)
		// do not consume Node extended-resource allocatable counters and must not
		// trigger synthetic 0-allocatable classes or overflow warnings.
		draBacked := DRABackedExtendedKeys(pod)
		for k, qty := range reqs {
			if draBacked[k] {
				if accelerators.IsGPUCountKey(k) && b.nodesReadable && !b.gpuNodeNames[pod.Spec.NodeName] {
					b.gpuNodeNames[pod.Spec.NodeName] = true
					b.observedGPUNodes++
					b.unprovableNodes++
				}
				continue
			}
			pair := nodeKeyPair{node: pod.Spec.NodeName, key: k}
			b.requestedByNodeKey[pair] += qty
			if !b.in.SkipDevices {
				b.podsByNodeKey[pair]++
			}

			if b.nodesReadable {
				cid := b.model.NodeClassByKey[pod.Spec.NodeName+"\x00"+k]
				if cid == "" {
					// Preserve bound Pod requests even when a node's device
					// plugin stopped advertising the resource (allocatable: 0)
					// or when the named Node object is absent from the snapshot.
					nodeObj := b.nodeByName[pod.Spec.NodeName]
					var entry accelerators.NodeAcceleratorEntry
					var unitLabel string
					if nodeObj != nil {
						entry = accelerators.ClassifyNodeKey(nodeObj, k)
						unitLabel = accelerators.UnitPlural(entry.Unit)
					} else {
						// Missing/deleted Node: keep unit neutral using the
						// resource key and keep Pod placement evidence distinct
						// from observed Node supply.
						entry, unitLabel = buildPodInferredEntry(k, "Unknown (Node not found)")
					}
					entry.NodeName = pod.Spec.NodeName
					cid = entry.ClassID()
					b.model.NodeClassByKey[pod.Spec.NodeName+"\x00"+k] = cid
					b.addNodeClass(pod.Spec.NodeName, cid)
					b.nodeEntriesByNode[pod.Spec.NodeName] = append(b.nodeEntriesByNode[pod.Spec.NodeName], entry)
					if entry.Family == accelerators.FamilyGPU && !b.gpuNodeNames[pod.Spec.NodeName] {
						b.gpuNodeNames[pod.Spec.NodeName] = true
						b.observedGPUNodes++
						b.unprovableNodes++
					}
					if _, exists := b.classesByID[cid]; !exists {
						b.classesByID[cid] = &workspaceClassAgg{
							class: AcceleratorClass{
								ID:            cid,
								Family:        entry.Family,
								Vendor:        entry.Vendor,
								Product:       entry.Product,
								Sharing:       entry.Sharing,
								SharingFactor: entry.SharingFactor,
								MIGProfile:    entry.MIGProfile,
								ResourceKey:   entry.ResourceKey,
								Unit:          entry.Unit,
								UnitLabel:     unitLabel,
							},
							nodeNames: map[string]struct{}{},
						}
					}
					b.classesByID[cid].nodeNames[pod.Spec.NodeName] = struct{}{}
					if nodeObj != nil {
						b.classesByID[cid].hasObservedNode = true
					} else {
						b.classesByID[cid].hasMissingNode = true
					}
				}
				b.addPodClass(podSubject, cid)
				if agg, ok := b.classesByID[cid]; ok {
					agg.reqTotal += qty
				}
			} else {
				// Always accumulate both class totals and denied-device rows on
				// every bound pod so multi-pod nodes never undercount.
				agg, cid := b.ensureDeniedClass(k)
				b.model.NodeClassByKey[pod.Spec.NodeName+"\x00"+k] = cid
				b.addPodClass(podSubject, cid)
				agg.nodeNames[pod.Spec.NodeName] = struct{}{}
				agg.reqTotal += qty

				if !b.in.SkipDevices {
					dAgg, ok := b.deniedDeviceMap[pair]
					if !ok {
						dAgg = &deniedNodeKeyAgg{nodeName: pod.Spec.NodeName, key: k, classID: cid}
						b.deniedDeviceMap[pair] = dAgg
					}
					dAgg.req += qty
					dAgg.pods++
				}
			}
		}
	}
}

func (b *workspaceBuilder) finalizeDiscoveryAndPhysicalInventory() {
	// Strict GPU discovery gate: Neuron/TPU/Gaudi appear alongside GPUs once
	// real GPU evidence opens the workspace.
	sort.Slice(b.model.DiscoverySources, func(i, j int) bool {
		return b.model.DiscoverySources[i] < b.model.DiscoverySources[j]
	})
	b.model.Discovered = b.hasGPU
	b.model.HasUnresolvedKueueDRADemand = b.hasUnresolvedKueueDRAAwaiting
	unresolvedDRADemand := b.hasUnresolvedKueueDRA ||
		len(b.model.UnresolvedDRAPodNamespaces) > 0 ||
		len(b.model.UnresolvedBoundDRAPodNamespaces) > 0
	b.model.Presence = presenceFromCoverage(
		b.hasGPU,
		b.in.NodesState,
		b.in.PodsState,
		b.in.ResourceSlicesState,
		b.in.ResourceClaimsState,
		b.in.KueueWorkloadsState,
		b.draIncomplete || unresolvedDRADemand,
	)

	// Physical GPU inventory certainty. Omit node tallies when Nodes are
	// unreadable so denied clusters never serialize zero GPU nodes. Never claim
	// exact zero or exact totals when ResourceSlices are unreadable/syncing or
	// when any GPU node has uncounted/partial vendor cards.
	draSupplyComplete := !b.draIncomplete && (b.in.ResourceSlicesState == "" ||
		b.in.ResourceSlicesState == SourceFull ||
		b.in.ResourceSlicesState == SourceNotInstalled)
	if b.nodesReadable {
		p := b.provableNodes
		o := b.observedGPUNodes
		b.model.PhysicalInventory.ProvableNodes = &p
		b.model.PhysicalInventory.ObservedGPUNodes = &o
	}
	switch {
	case !b.nodesReadable:
		b.model.PhysicalInventory.Total = accelerators.UnknownCount()
	case b.observedGPUNodes == 0 && !b.hasUnmappedDRASupply:
		if b.in.NodesState == SourceFull && draSupplyComplete {
			b.model.PhysicalInventory.Total = accelerators.ExactCount(0)
		} else {
			b.model.PhysicalInventory.Total = accelerators.LowerBoundCount(0)
		}
	case b.provableNodes == 0 && !b.hasPartialNodePhysical:
		b.model.PhysicalInventory.Total = accelerators.UnknownCount()
	case b.unprovableNodes == 0 && !b.hasPartialNodePhysical && !b.hasUnmappedDRASupply && b.in.NodesState == SourceFull && draSupplyComplete:
		b.model.PhysicalInventory.Total = accelerators.ExactCount(b.provablePhysical)
	default:
		b.model.PhysicalInventory.Total = accelerators.LowerBoundCount(b.provablePhysical)
	}
}

// Compute node-level unallocated and excess-requested counts per class so an
// over-requested faulted node never cancels unallocated GPUs on healthy nodes
// and cordoned/NotReady nodes never inflate schedulable headroom.
func (b *workspaceBuilder) computePerNodeOccupancy() {
	if !b.nodesReadable || !b.podsReadable {
		return
	}
	for nodeName, entries := range b.nodeEntriesByNode {
		node := b.nodeByName[nodeName]
		nodePresent := node != nil
		nodeSchedulable := false
		if nodePresent && !node.Spec.Unschedulable {
			ready := isNodeReady(node)
			// Require proven Ready=True for schedulable unallocated headroom;
			// nodes missing a Ready condition stay in unavailableUnallocated so
			// bound occupancy remains exact without fabricating free capacity.
			nodeSchedulable = ready != nil && *ready
		}
		for _, e := range entries {
			pair := nodeKeyPair{node: nodeName, key: e.ResourceKey}
			req := b.requestedByNodeKey[pair]
			if agg := b.classesByID[e.ClassID()]; agg != nil {
				if nodeSchedulable && e.Allocatable > agg.maxNodeAllocatable {
					agg.maxNodeAllocatable = e.Allocatable
				}
				if rem := e.Allocatable - req; rem > 0 {
					if nodeSchedulable {
						agg.unallocatedTotal += rem
						if rem > agg.maxNodeUnallocated {
							agg.maxNodeUnallocated = rem
						}
					} else {
						agg.unavailableUnallocatedTotal += rem
					}
				}
				if nodePresent {
					if excess := req - e.Allocatable; excess > 0 {
						agg.excessRequestedTotal += excess
					}
				}
			}
		}
	}
}

func (b *workspaceBuilder) reqCertainty() accelerators.Certainty {
	switch b.in.PodsState {
	case SourceFull:
		if b.in.NodesState == SourceFull {
			return accelerators.CertaintyExact
		}
		return accelerators.CertaintyLowerBound
	case SourcePartial:
		return accelerators.CertaintyLowerBound
	default:
		return accelerators.CertaintyUnknown
	}
}

func (b *workspaceBuilder) nodeCertainty() accelerators.Certainty {
	if b.in.NodesState == SourceFull {
		return accelerators.CertaintyExact
	}
	if b.in.NodesState == SourcePartial {
		return accelerators.CertaintyLowerBound
	}
	return accelerators.CertaintyUnknown
}

func (b *workspaceBuilder) draCertainty(incomplete bool) accelerators.Certainty {
	if b.in.ResourceSlicesState == SourceFull && !incomplete {
		return accelerators.CertaintyExact
	}
	if b.in.ResourceSlicesState == SourceFull || b.in.ResourceSlicesState == SourcePartial || b.in.ResourceSlicesState == SourceSyncing {
		return accelerators.CertaintyLowerBound
	}
	return accelerators.CertaintyUnknown
}

// 7. Finalize AcceleratorClass ledger rows with honest per-source certainty.
func (b *workspaceBuilder) finalizeClasses() {
	for _, agg := range b.classesByID {
		c := agg.class
		nCount := int64(len(agg.nodeNames))
		if c.Sharing == accelerators.SharingDRA {
			poolWithheld := agg.hasIncompletePool || agg.hasDuplicatePool
			dc := b.draCertainty(poolWithheld)
			c.PoolIncomplete = agg.hasIncompletePool
			c.PoolDuplicate = agg.hasDuplicatePool
			c.Unquantified = agg.unquantified
			if dc == accelerators.CertaintyUnknown {
				c.Nodes = accelerators.UnknownCount()
				c.Allocatable = accelerators.UnknownCount()
			} else {
				if nCount > 0 {
					nodeCertainty := dc
					if agg.hasPoolScopedSlice && nodeCertainty == accelerators.CertaintyExact {
						nodeCertainty = accelerators.CertaintyLowerBound
					}
					c.Nodes = accelerators.CountFact{Value: &nCount, Certainty: nodeCertainty}
					if nodeCertainty == accelerators.CertaintyExact && nCount == 1 && b.nodesReadable {
						for name := range agg.nodeNames {
							if b.nodeByName[name] != nil {
								c.SingleNodeName = name
							}
						}
					}
				} else {
					c.Nodes = accelerators.UnknownCount()
				}
				if agg.unquantified || (poolWithheld && !agg.hasCompletePool) {
					c.Allocatable = accelerators.UnknownCount()
				} else {
					alloc := agg.allocTotal
					c.Allocatable = accelerators.CountFact{Value: &alloc, Certainty: dc}
				}
			}
			c.Requested = accelerators.UnknownCount()
			c.Unallocated = accelerators.UnknownCount()
			if agg.hasCompletePool {
				if agg.completeTaintedTotal > 0 {
					c.TaintedCount = agg.completeTaintedTotal
				}
			} else if agg.publishingTaintedTotal > 0 {
				c.TaintedCount = agg.publishingTaintedTotal
			}
		} else if b.nodesReadable {
			nc := b.nodeCertainty()
			if agg.hasMissingNode && nc == accelerators.CertaintyExact {
				nc = accelerators.CertaintyLowerBound
			}
			c.Nodes = accelerators.CountFact{Value: &nCount, Certainty: nc}
			if agg.hasObservedNode {
				alloc := agg.allocTotal
				c.Allocatable = accelerators.CountFact{Value: &alloc, Certainty: nc}
			} else {
				// Purely Pod-inferred class from missing/unobserved Node(s):
				// keep Node supply unknown rather than asserting 0 allocatable.
				c.Allocatable = accelerators.UnknownCount()
			}
			if agg.hasObservedNode && nc == accelerators.CertaintyExact && nCount == 1 {
				for name := range agg.nodeNames {
					if b.nodeByName[name] != nil {
						c.SingleNodeName = name
					}
				}
			}
			if b.podsReadable {
				req := agg.reqTotal
				rc := b.reqCertainty()
				c.Requested = accelerators.CountFact{Value: &req, Certainty: rc}
				if agg.hasObservedNode && nc == accelerators.CertaintyExact && rc == accelerators.CertaintyExact {
					unalloc := agg.unallocatedTotal
					c.Unallocated = accelerators.ExactCount(unalloc)
					if agg.unavailableUnallocatedTotal > 0 {
						c.UnavailableUnallocated = agg.unavailableUnallocatedTotal
					}
					// Report MaxNodeUnallocated only when unallocated capacity is
					// genuinely fragmented across multiple nodes (more free total
					// than fits on any single node AND no schedulable node has a
					// full node free, avoiding noise on idle multi-node classes).
					if c.Unit == accelerators.UnitGPU && nCount > 1 && agg.maxNodeUnallocated > 0 &&
						agg.maxNodeUnallocated < unalloc && agg.maxNodeUnallocated < agg.maxNodeAllocatable {
						c.MaxNodeUnallocated = agg.maxNodeUnallocated
					}
				} else {
					c.Unallocated = accelerators.UnknownCount()
				}
				if agg.excessRequestedTotal > 0 {
					var cf accelerators.CountFact
					if nc == accelerators.CertaintyExact && rc == accelerators.CertaintyExact {
						cf = accelerators.ExactCount(agg.excessRequestedTotal)
					} else {
						cf = accelerators.LowerBoundCount(agg.excessRequestedTotal)
					}
					c.ExcessRequested = &cf
				}
			} else {
				c.Requested = accelerators.UnknownCount()
				c.Unallocated = accelerators.UnknownCount()
			}
			if agg.notAllocTotal > 0 {
				c.NotAllocatable = agg.notAllocTotal
			}
		} else {
			if nCount > 0 {
				c.Nodes = accelerators.LowerBoundCount(nCount)
			} else {
				c.Nodes = accelerators.UnknownCount()
			}
			c.Allocatable = accelerators.UnknownCount()
			c.Unallocated = accelerators.UnknownCount()
			if b.podsReadable && nCount > 0 {
				req := agg.reqTotal
				c.Requested = accelerators.CountFact{Value: &req, Certainty: accelerators.CertaintyLowerBound}
			} else {
				c.Requested = accelerators.UnknownCount()
			}
		}
		c.AttentionCount = b.classIssueCounts[c.ID]
		b.model.Classes = append(b.model.Classes, c)
	}

	sort.Slice(b.model.Classes, func(i, j int) bool {
		a, bClass := b.model.Classes[i], b.model.Classes[j]
		if a.Family != bClass.Family {
			return a.Family == accelerators.FamilyGPU
		}
		av, bv := factSortValue(a.Allocatable), factSortValue(bClass.Allocatable)
		if av != bv {
			return av > bv
		}
		ar, br := factSortValue(a.Requested), factSortValue(bClass.Requested)
		if ar != br {
			return ar > br
		}
		if a.Product != bClass.Product {
			return a.Product < bClass.Product
		}
		return a.ID < bClass.ID
	})
}

// 8. Build Devices rows (problems first, then most requested, then node/pool name).
func (b *workspaceBuilder) buildDevices() {
	if b.nodesReadable {
		for nodeName, entries := range b.nodeEntriesByNode {
			node := b.nodeByName[nodeName]
			var ready *bool
			var unsched *bool
			var nodeUID string
			var pending *NodePending
			if node != nil {
				ready = isNodeReady(node)
				u := node.Spec.Unschedulable
				unsched = &u
				nodeUID = string(node.UID)
				pending = nodePending(node)
			}
			issues := b.nodeIssues[nodeName]
			if issues == nil {
				issues = []AttentionItem{}
			}
			for _, e := range entries {
				cid := e.ClassID()
				pair := nodeKeyPair{node: nodeName, key: e.ResourceKey}
				alloc := accelerators.ExactCount(e.Allocatable)
				if node == nil {
					alloc = accelerators.UnknownCount()
				}
				var req accelerators.CountFact
				var pCount accelerators.CountFact
				if b.podsReadable {
					rc := b.reqCertainty()
					rv := b.requestedByNodeKey[pair]
					pv := b.podsByNodeKey[pair]
					req = accelerators.CountFact{Value: &rv, Certainty: rc}
					pCount = accelerators.CountFact{Value: &pv, Certainty: rc}
				} else {
					req = accelerators.UnknownCount()
					pCount = accelerators.UnknownCount()
				}
				unitLabel := accelerators.UnitPlural(e.Unit)
				if e.Unit == accelerators.UnitGPU && e.Sharing != accelerators.SharingExclusive {
					unitLabel = "GPU units"
				} else if e.Unit == accelerators.UnitUnknown && e.ResourceKey != "" {
					unitLabel = e.ResourceKey
				}
				var notAlloc int64
				if node != nil && e.Capacity > e.Allocatable {
					notAlloc = e.Capacity - e.Allocatable
				}
				b.model.Devices = append(b.model.Devices, DeviceRow{
					ID:             fmt.Sprintf("%s/%s", nodeName, e.ResourceKey),
					NodeName:       nodeName,
					NodeUID:        nodeUID,
					NodeAccessible: node != nil,
					ClassID:        cid,
					Family:         e.Family,
					Vendor:         e.Vendor,
					Product:        e.Product,
					Sharing:        e.Sharing,
					SharingFactor:  e.SharingFactor,
					MIGProfile:     e.MIGProfile,
					ResourceKey:    e.ResourceKey,
					Unit:           e.Unit,
					UnitLabel:      unitLabel,
					Allocatable:    alloc,
					NotAllocatable: notAlloc,
					Requested:      req,
					Pods:           pCount,
					NodeReady:      ready,
					Unschedulable:  unsched,
					NodePending:    pending,
					Issues:         issues,
				})
			}
		}
	} else {
		for _, dAgg := range b.deniedDeviceMap {
			agg := b.classesByID[dAgg.classID]
			if agg == nil {
				continue
			}
			b.model.Devices = append(b.model.Devices, DeviceRow{
				ID:             fmt.Sprintf("%s/%s", dAgg.nodeName, dAgg.key),
				NodeName:       dAgg.nodeName,
				NodeAccessible: false,
				ClassID:        dAgg.classID,
				Family:         agg.class.Family,
				Vendor:         agg.class.Vendor,
				Product:        agg.class.Product,
				Sharing:        agg.class.Sharing,
				MIGProfile:     agg.class.MIGProfile,
				ResourceKey:    dAgg.key,
				Unit:           agg.class.Unit,
				UnitLabel:      agg.class.UnitLabel,
				Allocatable:    accelerators.UnknownCount(),
				Requested:      accelerators.LowerBoundCount(dAgg.req),
				Pods:           accelerators.LowerBoundCount(dAgg.pods),
				Issues:         []AttentionItem{},
			})
		}
	}

	// Add DRA slice rows (including non-node-local pool slices and per-device
	// node splits) keyed uniquely so multiple slices or per-device node groups
	// never collide. Preserve SliceName so operators can distinguish sibling
	// slices on the same node/pool and open the ResourceSlice directly.
	draSliceNodeCounts := map[string]int{}
	for _, rec := range b.draRecords {
		k := fmt.Sprintf("%s\x00%s\x00%s", rec.info.Name, rec.entry.Unit, rec.entry.MIGProfile)
		draSliceNodeCounts[k]++
	}
	for _, rec := range b.draRecords {
		nodeName := rec.info.NodeName
		node := b.nodeByName[nodeName]
		poolName := ""
		if nodeName == "" {
			poolName = rec.info.PoolName
		}
		var ready *bool
		var unsched *bool
		var nodeUID string
		var pending *NodePending
		if node != nil {
			ready = isNodeReady(node)
			u := node.Spec.Unschedulable
			unsched = &u
			if b.nodesReadable {
				nodeUID = string(node.UID)
				pending = nodePending(node)
			}
		}
		issues := b.nodeIssues[nodeName]
		if issues == nil {
			issues = []AttentionItem{}
		}
		alloc := accelerators.ExactCount(rec.entry.Allocatable)
		if rec.info.PoolIncomplete || rec.info.PoolDuplicate || rec.info.Unquantified {
			// Incomplete or duplicate DRA pool, or overlapping dynamic
			// partition placements: Kubernetes withholds or cannot fix
			// allocatable device totals.
			alloc = accelerators.UnknownCount()
		}
		unitLabel := accelerators.UnitPlural(rec.entry.Unit)
		rowID := fmt.Sprintf("dra/%s", rec.info.Name)
		if rec.entry.Unit == accelerators.UnitMIGSlice {
			unitLabel = "DRA MIG slices"
			if rec.entry.MIGProfile != "" {
				rowID = fmt.Sprintf("dra-mig/%s/%s", rec.info.Name, rec.entry.MIGProfile)
			} else {
				rowID = fmt.Sprintf("dra-mig/%s", rec.info.Name)
			}
		}
		sliceGroupKey := fmt.Sprintf("%s\x00%s\x00%s", rec.info.Name, rec.entry.Unit, rec.entry.MIGProfile)
		if draSliceNodeCounts[sliceGroupKey] > 1 {
			suffix := nodeName
			if suffix == "" {
				suffix = "pool"
			}
			rowID = fmt.Sprintf("%s/%s/%s", rowID, suffix, rec.entry.ClassID())
		}
		b.model.Devices = append(b.model.Devices, DeviceRow{
			ID:             rowID,
			NodeName:       nodeName,
			NodeUID:        nodeUID,
			PoolName:       poolName,
			SliceName:      rec.info.Name,
			NodeAccessible: b.nodesReadable && node != nil,
			ClassID:        rec.entry.ClassID(),
			Family:         rec.entry.Family,
			Vendor:         rec.entry.Vendor,
			Product:        rec.entry.Product,
			Sharing:        rec.entry.Sharing,
			MIGProfile:     rec.entry.MIGProfile,
			ResourceKey:    rec.entry.ResourceKey,
			Unit:           rec.entry.Unit,
			UnitLabel:      unitLabel,
			Allocatable:    alloc,
			TaintedCount:   rec.info.TaintedCount,
			PoolIncomplete: rec.info.PoolIncomplete,
			PoolDuplicate:  rec.info.PoolDuplicate,
			Unquantified:   rec.info.Unquantified,
			Requested:      accelerators.UnknownCount(),
			Pods:           accelerators.UnknownCount(),
			NodeReady:      ready,
			Unschedulable:  unsched,
			NodePending:    pending,
			Issues:         issues,
		})
	}

	sort.Slice(b.model.Devices, func(i, j int) bool {
		a, bDev := b.model.Devices[i], b.model.Devices[j]
		aProb := deviceProblemRank(a)
		bProb := deviceProblemRank(bDev)
		if aProb != bProb {
			return aProb < bProb
		}
		ar, br := factSortValue(a.Requested), factSortValue(bDev.Requested)
		if ar != br {
			return ar > br
		}
		an, bn := a.NodeName, bDev.NodeName
		if an == "" {
			an = a.PoolName
		}
		if bn == "" {
			bn = bDev.PoolName
		}
		if an != bn {
			return an < bn
		}
		if a.ResourceKey != bDev.ResourceKey {
			return a.ResourceKey < bDev.ResourceKey
		}
		return a.ID < bDev.ID
	})
}

func deviceProblemRank(d DeviceRow) int {
	if len(d.Issues) > 0 {
		best := 10
		for _, iss := range d.Issues {
			if r := severityRank(iss.Severity); r < best {
				best = r
			}
		}
		return best
	}
	if d.NodeReady != nil && !*d.NodeReady {
		return 15
	}
	if d.NotAllocatable > 0 || d.TaintedCount > 0 {
		return 18
	}
	if d.PoolIncomplete || d.PoolDuplicate {
		return 19
	}
	if d.Unschedulable != nil && *d.Unschedulable {
		return 20
	}
	return 100
}

func factSortValue(f accelerators.CountFact) int64 {
	if f.Value == nil {
		return -1
	}
	return *f.Value
}
