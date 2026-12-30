package capacity

import (
	"fmt"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/accelerators"
	"github.com/skyhook-io/radar/pkg/capacityapi"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/scheduling"
	"github.com/skyhook-io/radar/pkg/subject"
)

const maxUndeclaredTaintKeys = 5

// KueueFlavorCapacityInput holds the observed Kueue ClusterQueues,
// ResourceFlavors, and Nodes for building KueueFlavorCapacityOverview.
type KueueFlavorCapacityInput struct {
	GeneratedAt             time.Time
	ClusterQueues           []*unstructured.Unstructured
	ClusterQueuesCoverage   *resourceapi.Coverage
	ClusterQueuesError      *resourceapi.ReadError
	ResourceFlavors         []*unstructured.Unstructured
	ResourceFlavorsCoverage *resourceapi.Coverage
	ResourceFlavorsError    *resourceapi.ReadError
	Nodes                   []*corev1.Node
	NodesCertainty          capacityapi.Certainty
}

type parsedResourceFlavor struct {
	identity     capacityapi.ResourceIdentity
	nodeLabels   map[string]string
	nodeTaints   []corev1.Taint
	tolerations  []corev1.Toleration
	topologyName string
}

type parsedQueueFlavorQuota struct {
	queueIdentity capacityapi.ResourceIdentity
	cohort        string
	stopPolicy    string
	resources     map[string]parsedQuotaResource
}

type parsedQuotaResource struct {
	nominal        resource.Quantity
	borrowingLimit *string
	lendingLimit   *string
}

type flavorNodeMatch struct {
	summary          capacityapi.KueueFlavorNodeSummary
	allocatable      corev1.ResourceList
	readyAllocatable corev1.ResourceList
	advertised       map[string]bool
	nodeNames        map[string]struct{}
}

// BuildKueueFlavorCapacityOverview builds a strictly descriptive comparison of
// configured ClusterQueue nominal quotas per ResourceFlavor against observed
// allocatable capacity on label-matched nodes.
func BuildKueueFlavorCapacityOverview(in KueueFlavorCapacityInput) capacityapi.KueueFlavorCapacityOverview {
	nodesCertainty := in.NodesCertainty
	if nodesCertainty == "" {
		nodesCertainty = capacityapi.CertaintyUnknown
	}
	out := capacityapi.KueueFlavorCapacityOverview{
		ClusterQueuesCoverage:   in.ClusterQueuesCoverage,
		ClusterQueuesError:      in.ClusterQueuesError,
		ResourceFlavorsCoverage: in.ResourceFlavorsCoverage,
		ResourceFlavorsError:    in.ResourceFlavorsError,
		NodesCertainty:          nodesCertainty,
	}
	if in.ClusterQueuesError != nil {
		return out
	}

	now := in.GeneratedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}

	// Parse observed ResourceFlavors by name.
	flavorsByName := make(map[string]parsedResourceFlavor, len(in.ResourceFlavors))
	for _, obj := range in.ResourceFlavors {
		if obj == nil || obj.GetName() == "" {
			continue
		}
		flavorsByName[obj.GetName()] = parseResourceFlavor(obj)
	}

	// Collect ClusterQueue nominal quotas grouped by flavor name.
	queuesByFlavor := map[string][]parsedQueueFlavorQuota{}
	for _, cq := range in.ClusterQueues {
		if cq == nil || cq.GetName() == "" {
			continue
		}
		cqID := capacityapi.ResourceIdentity{
			Ref: subject.Ref{
				Group: kueueGroup,
				Kind:  "ClusterQueue",
				Name:  cq.GetName(),
			},
			APIVersion: cq.GetAPIVersion(),
			UID:        string(cq.GetUID()),
		}
		cohort := kueueCohortName(cq)
		stopPolicy, _, _ := unstructured.NestedString(cq.Object, "spec", "stopPolicy")
		if stopPolicy == "None" {
			stopPolicy = ""
		}
		rawGroups, _, _ := unstructured.NestedSlice(cq.Object, "spec", "resourceGroups")
		perFlavor := map[string]map[string]parsedQuotaResource{}
		for _, rawRG := range rawGroups {
			rg, ok := rawRG.(map[string]any)
			if !ok {
				continue
			}
			rawFlavors, _, _ := unstructured.NestedSlice(rg, "flavors")
			for _, rawF := range rawFlavors {
				fMap, ok := rawF.(map[string]any)
				if !ok {
					continue
				}
				fName, _, _ := unstructured.NestedString(fMap, "name")
				if fName == "" {
					continue
				}
				if perFlavor[fName] == nil {
					perFlavor[fName] = map[string]parsedQuotaResource{}
				}
				rawRes, _, _ := unstructured.NestedSlice(fMap, "resources")
				for _, rawR := range rawRes {
					rMap, ok := rawR.(map[string]any)
					if !ok {
						continue
					}
					rName, _, _ := unstructured.NestedString(rMap, "name")
					if rName == "" {
						continue
					}
					nomQty, ok := parseQuantityField(rMap["nominalQuota"])
					if !ok {
						continue
					}
					entry := perFlavor[fName][rName]
					entry.nominal.Add(nomQty)
					if bStr, ok := parseOptionalQuantityString(rMap, "borrowingLimit"); ok {
						entry.borrowingLimit = &bStr
					}
					if lStr, ok := parseOptionalQuantityString(rMap, "lendingLimit"); ok {
						entry.lendingLimit = &lStr
					}
					perFlavor[fName][rName] = entry
				}
			}
		}
		for fName, resMap := range perFlavor {
			queuesByFlavor[fName] = append(queuesByFlavor[fName], parsedQueueFlavorQuota{
				queueIdentity: cqID,
				cohort:        cohort,
				stopPolicy:    stopPolicy,
				resources:     resMap,
			})
		}
	}

	nodesObserved := nodesCertainty != capacityapi.CertaintyUnknown

	// Emit every observed ResourceFlavor plus every flavor name referenced by a
	// ClusterQueue (keeping configured quotas and queue links actionable even
	// when the ResourceFlavor is confirmed missing or unreadable).
	flavorsComplete := in.ResourceFlavorsError == nil &&
		in.ResourceFlavorsCoverage != nil &&
		in.ResourceFlavorsCoverage.Status == resourceapi.CoverageComplete

	flavorNamesSet := map[string]struct{}{}
	for name := range flavorsByName {
		flavorNamesSet[name] = struct{}{}
	}
	for name := range queuesByFlavor {
		flavorNamesSet[name] = struct{}{}
	}

	sortedNames := make([]string, 0, len(flavorNamesSet))
	for name := range flavorNamesSet {
		sortedNames = append(sortedNames, name)
	}
	sort.Strings(sortedNames)

	// Precompute matched node sets per observed flavor so we can detect overlaps.
	matchesByFlavor := make(map[string]flavorNodeMatch, len(sortedNames))
	canMatchNodes := nodesObserved && in.ResourceFlavorsError == nil
	if canMatchNodes {
		for _, name := range sortedNames {
			pf, ok := flavorsByName[name]
			if !ok {
				continue
			}
			matchesByFlavor[name] = matchFlavorNodes(pf, in.Nodes, now)
		}
	}

	// Compute pairwise overlaps between flavors sharing >= 1 label-matched node.
	overlapsByFlavor := map[string][]string{}
	if canMatchNodes {
		for i, nameA := range sortedNames {
			mA, okA := matchesByFlavor[nameA]
			if !okA || len(mA.nodeNames) == 0 {
				continue
			}
			for j := i + 1; j < len(sortedNames); j++ {
				nameB := sortedNames[j]
				mB, okB := matchesByFlavor[nameB]
				if !okB || len(mB.nodeNames) == 0 {
					continue
				}
				if mapsIntersect(mA.nodeNames, mB.nodeNames) {
					overlapsByFlavor[nameA] = append(overlapsByFlavor[nameA], nameB)
					overlapsByFlavor[nameB] = append(overlapsByFlavor[nameB], nameA)
				}
			}
		}
	}

	flavorsOut := make([]capacityapi.KueueFlavorComparison, 0, len(sortedNames))
	for _, name := range sortedNames {
		pf, hasFlavor := flavorsByName[name]
		qs := queuesByFlavor[name]
		sort.Slice(qs, func(i, j int) bool { return qs[i].queueIdentity.Ref.Name < qs[j].queueIdentity.Ref.Name })

		status := capacityapi.KueueFlavorUnreadable
		if hasFlavor {
			status = capacityapi.KueueFlavorObserved
		} else if flavorsComplete {
			status = capacityapi.KueueFlavorMissing
		}

		row := capacityapi.KueueFlavorComparison{
			Name:   name,
			Status: status,
		}
		if hasFlavor {
			idCopy := pf.identity
			row.Flavor = &idCopy
			if len(pf.nodeLabels) > 0 {
				row.NodeLabels = pf.nodeLabels
			}
			row.TopologyName = pf.topologyName
		}

		// Sum nominal quotas across ClusterQueues for this flavor.
		nominalByRes := map[string]resource.Quantity{}
		queueEntries := make([]capacityapi.KueueFlavorQueueEntry, 0, len(qs))
		for _, q := range qs {
			resKeys := make([]string, 0, len(q.resources))
			for rk := range q.resources {
				resKeys = append(resKeys, rk)
			}
			sortCapacityResourceKeys(resKeys)
			qRes := make([]capacityapi.KueueFlavorQueueResource, 0, len(resKeys))
			for _, rk := range resKeys {
				pr := q.resources[rk]
				sum := nominalByRes[rk]
				sum.Add(pr.nominal)
				nominalByRes[rk] = sum
				qRes = append(qRes, capacityapi.KueueFlavorQueueResource{
					Resource:       rk,
					NominalQuota:   pr.nominal.String(),
					BorrowingLimit: pr.borrowingLimit,
					LendingLimit:   pr.lendingLimit,
				})
			}
			queueEntries = append(queueEntries, capacityapi.KueueFlavorQueueEntry{
				ClusterQueue: q.queueIdentity,
				Cohort:       q.cohort,
				StopPolicy:   q.stopPolicy,
				Resources:    qRes,
			})
		}
		row.ClusterQueues = queueEntries

		var matched flavorNodeMatch
		if canMatchNodes && hasFlavor {
			matched = matchesByFlavor[name]
			summaryCopy := matched.summary
			row.Nodes = &summaryCopy
			if overlaps := overlapsByFlavor[name]; len(overlaps) > 0 {
				sort.Strings(overlaps)
				row.OverlapsWith = overlaps
			}
		}

		// Build per-resource comparisons.
		resKeys := make([]string, 0, len(nominalByRes))
		for rk := range nominalByRes {
			resKeys = append(resKeys, rk)
		}
		sortCapacityResourceKeys(resKeys)
		resOut := make([]capacityapi.KueueFlavorResourceComparison, 0, len(resKeys))
		for _, rk := range resKeys {
			nom := nominalByRes[rk]
			comp := capacityapi.KueueFlavorResourceComparison{
				Resource:          rk,
				NominalQuotaTotal: nom.String(),
				AllocatableState:  capacityapi.KueueAllocatableUnavailable,
			}
			if canMatchNodes && hasFlavor {
				if matched.advertised[rk] {
					totalQty := matched.allocatable[corev1.ResourceName(rk)]
					readyQty := matched.readyAllocatable[corev1.ResourceName(rk)]
					comp.AllocatableState = capacityapi.KueueAllocatableObserved
					comp.Allocatable = totalQty.String()
					comp.ReadyAllocatable = readyQty.String()
				} else {
					comp.AllocatableState = capacityapi.KueueAllocatableNotAdvertised
				}
			}
			resOut = append(resOut, comp)
		}
		row.Resources = resOut
		flavorsOut = append(flavorsOut, row)
	}
	out.Flavors = flavorsOut
	return out
}

func matchFlavorNodes(pf parsedResourceFlavor, nodes []*corev1.Node, now time.Time) flavorNodeMatch {
	out := flavorNodeMatch{
		allocatable:      corev1.ResourceList{},
		readyAllocatable: corev1.ResourceList{},
		advertised:       map[string]bool{},
		nodeNames:        map[string]struct{}{},
	}
	undeclaredKeys := map[string]struct{}{}
	// Control-plane exclusion checks spec.tolerations only (spec.nodeTaints are
	// admission taints, not explicit control-plane tolerations).
	declaredTolerations := flavorDeclaredTolerations(pf)

	for _, n := range nodes {
		if n == nil || !nodeMatchesLabels(n, pf.nodeLabels) {
			continue
		}
		if isControlPlaneExcluded(n, pf.tolerations) {
			out.summary.ControlPlaneExcluded++
			continue
		}
		out.summary.Total++
		out.nodeNames[n.Name] = struct{}{}
		for resName := range n.Status.Allocatable {
			out.advertised[string(resName)] = true
		}
		addResources(out.allocatable, n.Status.Allocatable)

		switch health.NodeFleetBucketOf(n, now).Bucket {
		case health.NodeBucketReady:
			out.summary.Ready++
			addResources(out.readyAllocatable, n.Status.Allocatable)
		case health.NodeBucketNotReady:
			out.summary.NotReady++
		case health.NodeBucketCordoned:
			out.summary.Cordoned++
		case health.NodeBucketRemoving:
			out.summary.Removing++
		}

		nodeUndeclared := undeclaredPermanentTaints(n.Spec.Taints, declaredTolerations)
		if len(nodeUndeclared) > 0 {
			out.summary.NodesWithUndeclaredTaints++
			for _, k := range nodeUndeclared {
				undeclaredKeys[k] = struct{}{}
			}
		}
	}

	if len(undeclaredKeys) > 0 {
		keys := make([]string, 0, len(undeclaredKeys))
		for k := range undeclaredKeys {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if len(keys) > maxUndeclaredTaintKeys {
			keys = keys[:maxUndeclaredTaintKeys]
			out.summary.UndeclaredTaintKeysTruncated = true
		}
		out.summary.UndeclaredTaintKeys = keys
	}
	return out
}

func nodeMatchesLabels(n *corev1.Node, required map[string]string) bool {
	for k, v := range required {
		got, ok := n.Labels[k]
		if !ok || got != v {
			return false
		}
	}
	return true
}

func flavorDeclaredTolerations(pf parsedResourceFlavor) []corev1.Toleration {
	out := make([]corev1.Toleration, 0, len(pf.tolerations)+len(pf.nodeTaints))
	out = append(out, pf.tolerations...)
	for _, t := range pf.nodeTaints {
		op := corev1.TolerationOpEqual
		if t.Value == "" {
			op = corev1.TolerationOpExists
		}
		out = append(out, corev1.Toleration{
			Key:      t.Key,
			Operator: op,
			Value:    t.Value,
			Effect:   t.Effect,
		})
	}
	return out
}

func isControlPlaneTaintKey(key string) bool {
	return key == "node-role.kubernetes.io/control-plane" || key == "node-role.kubernetes.io/master"
}

func isTransientRemovalTaintKey(key string) bool {
	switch key {
	case "ToBeDeletedByClusterAutoscaler",
		"DeletionCandidateOfClusterAutoscaler",
		"karpenter.sh/disrupted":
		return true
	default:
		return false
	}
}

func isControlPlaneExcluded(n *corev1.Node, tolerations []corev1.Toleration) bool {
	for _, t := range n.Spec.Taints {
		if t.Effect != corev1.TaintEffectNoSchedule && t.Effect != corev1.TaintEffectNoExecute {
			continue
		}
		if isControlPlaneTaintKey(t.Key) && !tolerationsTolerateTaint(tolerations, t) {
			return true
		}
	}
	return false
}

// undeclaredPermanentTaints returns distinct permanent taint keys on a node
// that are neither node lifecycle / removal taints nor covered by the flavor's
// nodeTaints/tolerations.
func undeclaredPermanentTaints(taints []corev1.Taint, declared []corev1.Toleration) []string {
	var keys []string
	seen := map[string]bool{}
	for _, t := range taints {
		if t.Effect != corev1.TaintEffectNoSchedule && t.Effect != corev1.TaintEffectNoExecute {
			continue
		}
		if isControlPlaneTaintKey(t.Key) || isTransientRemovalTaintKey(t.Key) {
			continue
		}
		if scheduling.IsNodeLifecycleTaint(t.Key) && !strings.HasPrefix(t.Key, "node-role.kubernetes.io/") {
			continue
		}
		if tolerationsTolerateTaint(declared, t) {
			continue
		}
		if !seen[t.Key] {
			seen[t.Key] = true
			keys = append(keys, t.Key)
		}
	}
	return keys
}

func parseResourceFlavor(u *unstructured.Unstructured) parsedResourceFlavor {
	pf := parsedResourceFlavor{
		identity: capacityapi.ResourceIdentity{
			Ref: subject.Ref{
				Group: kueueGroup,
				Kind:  "ResourceFlavor",
				Name:  u.GetName(),
			},
			APIVersion: u.GetAPIVersion(),
			UID:        string(u.GetUID()),
		},
	}
	if labelsMap, found, _ := unstructured.NestedStringMap(u.Object, "spec", "nodeLabels"); found && len(labelsMap) > 0 {
		pf.nodeLabels = labelsMap
	}
	pf.topologyName, _, _ = unstructured.NestedString(u.Object, "spec", "topologyName")
	if rawTaints, found, _ := unstructured.NestedSlice(u.Object, "spec", "nodeTaints"); found {
		for _, item := range rawTaints {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			key, _, _ := unstructured.NestedString(m, "key")
			val, _, _ := unstructured.NestedString(m, "value")
			eff, _, _ := unstructured.NestedString(m, "effect")
			if key != "" {
				pf.nodeTaints = append(pf.nodeTaints, corev1.Taint{
					Key:    key,
					Value:  val,
					Effect: corev1.TaintEffect(eff),
				})
			}
		}
	}
	if rawTols, found, _ := unstructured.NestedSlice(u.Object, "spec", "tolerations"); found {
		for _, item := range rawTols {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			key, _, _ := unstructured.NestedString(m, "key")
			op, _, _ := unstructured.NestedString(m, "operator")
			val, _, _ := unstructured.NestedString(m, "value")
			eff, _, _ := unstructured.NestedString(m, "effect")
			pf.tolerations = append(pf.tolerations, corev1.Toleration{
				Key:      key,
				Operator: corev1.TolerationOperator(op),
				Value:    val,
				Effect:   corev1.TaintEffect(eff),
			})
		}
	}
	return pf
}

func kueueCohortName(cq *unstructured.Unstructured) string {
	// v1beta2 uses spec.cohortName; v1beta1 uses spec.cohort.
	if name, _, _ := unstructured.NestedString(cq.Object, "spec", "cohortName"); name != "" {
		return name
	}
	name, _, _ := unstructured.NestedString(cq.Object, "spec", "cohort")
	return name
}

func parseQuantityField(raw any) (resource.Quantity, bool) {
	if raw == nil {
		return resource.Quantity{}, false
	}
	s := strings.TrimSpace(fmt.Sprint(raw))
	if s == "" {
		return resource.Quantity{}, false
	}
	q, err := resource.ParseQuantity(s)
	if err != nil {
		return resource.Quantity{}, false
	}
	return q, true
}

func parseOptionalQuantityString(m map[string]any, field string) (string, bool) {
	raw, exists := m[field]
	if !exists || raw == nil {
		return "", false
	}
	q, ok := parseQuantityField(raw)
	if !ok {
		return "", false
	}
	return q.String(), true
}

func sortCapacityResourceKeys(keys []string) {
	rank := func(k string) int {
		if accelerators.IsGPUCountKey(k) {
			return 0
		}
		if accelerators.IsOtherAcceleratorKey(k) {
			return 1
		}
		switch k {
		case string(corev1.ResourceCPU):
			return 2
		case string(corev1.ResourceMemory):
			return 3
		default:
			return 4
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		ri, rj := rank(keys[i]), rank(keys[j])
		if ri != rj {
			return ri < rj
		}
		return keys[i] < keys[j]
	})
}

func mapsIntersect(a, b map[string]struct{}) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	for k := range a {
		if _, ok := b[k]; ok {
			return true
		}
	}
	return false
}
