package accelerators

import (
	"fmt"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	resourcehelper "k8s.io/component-helpers/resource"

	"github.com/skyhook-io/radar/pkg/issuesapi"
)

// SourceState summarizes how completely one underlying kind was read.
type SourceState string

const (
	SourceFull         SourceState = "full"
	SourcePartial      SourceState = "partial"
	SourceDenied       SourceState = "denied"
	SourceNotInstalled SourceState = "notInstalled"
	SourceSyncing      SourceState = "syncing"
	SourceUncached     SourceState = "uncached"
	SourceError        SourceState = "error"
)

// PhysicalGPUInventory is the cluster-wide physical GPU summary computed once
// per identified GPU Node independently of class rows, so MIG slices or virtual
// shares are never double-counted as physical cards.
//
// ProvableNodes and ObservedGPUNodes are omitted when Node inventory is
// unreadable (e.g. list nodes denied), preventing unknown node counts from
// serializing as zero.
type PhysicalGPUInventory struct {
	Total            CountFact `json:"total"`
	ProvableNodes    *int      `json:"provableNodes,omitempty"`
	ObservedGPUNodes *int      `json:"observedGpuNodes,omitempty"`
}

// AcceleratorClass is one unit-honest row in the Accelerator-Class Ledger.
// It carries plain per-unit Allocatable and Requested figures — never mixed
// across units, no scheduling bars, and no placement claims.
//
// For Kubernetes DRA classes, ResourceKey uses the synthetic "dra:<driver>"
// identifier and Requested is CertaintyUnknown (DRA claim demand is not summed
// into class rows yet). SingleNodeName is populated only when Nodes has
// CertaintyExact and equals 1.
type AcceleratorClass struct {
	ID                     string      `json:"id"`
	Family                 Family      `json:"family"`
	Vendor                 string      `json:"vendor"`
	Product                string      `json:"product"`
	Sharing                SharingMode `json:"sharing"`
	SharingFactor          int         `json:"sharingFactor,omitempty"`
	MIGProfile             string      `json:"migProfile,omitempty"`
	ResourceKey            string      `json:"resourceKey"`
	Unit                   Unit        `json:"unit"`
	UnitLabel              string      `json:"unitLabel"` // plural display noun for Unit
	Nodes                  CountFact   `json:"nodes"`
	SingleNodeName         string      `json:"singleNodeName,omitempty"`
	Allocatable            CountFact   `json:"allocatable"`
	Requested              CountFact   `json:"requested"`
	Unallocated            CountFact   `json:"unallocated"`
	UnavailableUnallocated int64       `json:"unavailableUnallocated,omitempty"`
	ExcessRequested        *CountFact  `json:"excessRequested,omitempty"`
	NotAllocatable         int64       `json:"notAllocatable,omitempty"`
	PoolIncomplete         bool        `json:"poolIncomplete,omitempty"`
	Unquantified           bool        `json:"unquantified,omitempty"`
	AttentionCount         int         `json:"attentionCount"`
}

// AttentionTarget identifies the Kubernetes resource to pass to /issues when
// the displayed controller root differs from the Radar Issue's own subject/owner.
type AttentionTarget struct {
	Kind      string `json:"kind"`
	Group     string `json:"group,omitempty"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
}

// AttentionItem is a slim projection of a GPU-related Radar Issue.
// The Overview response groups sibling Pod issues sharing a canonical Radar
// Issue ID within the same caller-authorized owner (aggregating affected Pod
// count, requested GPU demand, and earliest PodScheduled=False wait time, and
// promoting the display/inspect subject to the permission-filtered Owner when
// set) before capping at 5 items.
type AttentionItem struct {
	ID            string             `json:"id"`
	Severity      issuesapi.Severity `json:"severity"`
	Reason        string             `json:"reason"`
	Title         string             `json:"title"`
	Message       string             `json:"message,omitempty"`
	Kind          string             `json:"kind"`
	Group         string             `json:"group,omitempty"`
	Namespace     string             `json:"namespace,omitempty"`
	Name          string             `json:"name"`
	Category      AttentionCategory  `json:"category"`
	AffectedCount int                `json:"affectedCount,omitempty"`
	RequestedGPUs int64              `json:"requestedGpus,omitempty"`
	WaitingSince  *time.Time         `json:"waitingSince,omitempty"`
	IssueTarget   *AttentionTarget   `json:"issueTarget,omitempty"`
}

// AttentionInput wraps an AttentionItem with optional permission-filtered
// controller owner metadata so BuildWorkspace can promote and fold grouped Pod
// issues within the caller's authorized ownership boundary without leaking
// internal owner fields onto the wire.
type AttentionInput struct {
	Item           AttentionItem
	GroupKey       string
	OwnerKind      string
	OwnerGroup     string
	OwnerNamespace string
	OwnerName      string
	IssueTarget    *AttentionTarget
}

// AttentionDedupKey returns the canonical deduplication key for an
// AttentionItem across workspace overview, class counters, and workload rows.
func AttentionDedupKey(item AttentionItem) string {
	if item.ID != "" {
		return item.ID
	}
	return SubjectKey(item.Group, item.Kind, item.Namespace, item.Name) + "\x00" + item.Reason
}

// DeviceRow is one node/resource-key or DRA ResourceSlice accelerator entry
// for /gpus/devices. For non-node-local DRA pool slices, NodeName is empty and
// PoolName identifies the DRA pool. NodeReady and Unschedulable are omitted
// when Node metadata is unavailable.
type DeviceRow struct {
	ID             string          `json:"id"`
	NodeName       string          `json:"nodeName"`
	PoolName       string          `json:"poolName,omitempty"`
	NodeAccessible bool            `json:"nodeAccessible"`
	ClassID        string          `json:"classId"`
	Family         Family          `json:"family"`
	Vendor         string          `json:"vendor"`
	Product        string          `json:"product"`
	Sharing        SharingMode     `json:"sharing"`
	SharingFactor  int             `json:"sharingFactor,omitempty"`
	MIGProfile     string          `json:"migProfile,omitempty"`
	ResourceKey    string          `json:"resourceKey"`
	Unit           Unit            `json:"unit"`
	UnitLabel      string          `json:"unitLabel"` // plural display noun for Unit
	Allocatable    CountFact       `json:"allocatable"`
	NotAllocatable int64           `json:"notAllocatable,omitempty"`
	PoolIncomplete bool            `json:"poolIncomplete,omitempty"`
	Unquantified   bool            `json:"unquantified,omitempty"`
	Requested      CountFact       `json:"requested"`
	Pods           CountFact       `json:"pods"`
	NodeReady      *bool           `json:"nodeReady,omitempty"`
	Unschedulable  *bool           `json:"unschedulable,omitempty"`
	Issues         []AttentionItem `json:"issues"`
}

// WaitingSummary carries the plain count of unbound, non-terminal, non-gated,
// non-DaemonSet GPU Pods and their scheduling-effective */gpu request totals
// (neutral units until scheduled onto a specific node/sharing mode) within
// caller-readable namespaces, plus a terse count of GPU Kueue Workloads
// awaiting admission (never summed into Pod demand and never duplicating
// Capacity's Kueue reason tables or Karpenter provisioning bars).
type WaitingSummary struct {
	UnscheduledGPUPods     CountFact  `json:"unscheduledGpuPods"`
	UnscheduledGPURequests CountFact  `json:"unscheduledGpuRequests"`
	KueueAwaitingWorkloads *CountFact `json:"kueueAwaitingWorkloads,omitempty"`
}

// WorkspaceInput holds all caller-authorized observations for BuildWorkspace.
type WorkspaceInput struct {
	Nodes               []*corev1.Node
	NodesState          SourceState
	Pods                []*corev1.Pod // Cluster-wide readable pods (independent of namespace picker)
	PodsState           SourceState
	KueueWorkloads      []*unstructured.Unstructured
	KueueWorkloadsState SourceState
	ResourceSlices      []*unstructured.Unstructured
	ResourceSlicesState SourceState
	ParsedDRA           *DRAInventory // optional pre-parsed DRA inventory from ParseDRASlices(ResourceSlices)
	ResourceClaims      []*unstructured.Unstructured
	ResourceClaimsState SourceState
	Issues              []AttentionInput // Caller-visible active Radar Issues
	WorkloadSubjects    map[string]bool  // optional SubjectKey set for root workload issues
	SkipDevices         bool             // omit DeviceRow materialization/sorting when caller does not read model.Devices
	AttentionLimit      int              // max folded Attention items returned (<= 0 defaults to 5)
}

// WorkspaceModel is the pure computed read model shared by /api/gpus/workspace
// and /api/gpus/devices.
type WorkspaceModel struct {
	Discovered             bool
	DiscoverySources       []DiscoverySource
	PhysicalInventory      PhysicalGPUInventory
	Classes                []AcceleratorClass
	Devices                []DeviceRow
	Attention              []AttentionItem
	AttentionTotal         int
	AttentionLowerBound    bool
	DeviceAttentionCount   int
	WorkloadAttentionCount int
	// WorkloadAttentionKeysByNS maps each namespace to the distinct folded
	// workload attention keys touching that namespace (including items whose
	// displayed owner is cluster-scoped, attributed via their source Pod
	// namespaces) so both single- and multi-namespace tab badges stay exact.
	WorkloadAttentionKeysByNS map[string][]string
	Waiting                   WaitingSummary
	// NodeClassByKey maps (nodeName + "\x00" + resourceKey) -> classID from
	// readable Node classification (or Pod-inferred fallback when Nodes are
	// unreadable) so workload aggregation can tag pod requests with their class.
	NodeClassByKey map[string]string
	// ClaimClassesByKey maps ("namespace/claimName") -> sorted unique classIDs
	// for allocated GPU DRA ResourceClaims whose allocated (driver, pool, device)
	// entries match current winning ResourceSlices.
	ClaimClassesByKey map[string][]string
	// PartialClaimKeys marks allocated GPU DRA ResourceClaims where at least one
	// allocated GPU device result did not uniquely resolve to a winning slice
	// class (missing slice or ambiguous device), so callers retain confirmed
	// class membership for filtering without labeling the whole claim with one product.
	PartialClaimKeys map[string]bool
	// UnresolvedDRAPodNamespaces marks namespaces containing an unbound
	// non-terminal Pod with an unresolved DRA claim or DeviceClass key whose
	// GPU demand cannot yet be proven or excluded.
	UnresolvedDRAPodNamespaces map[string]bool
}

// SubjectKey returns a group-qualified key for matching Radar Issues against
// Nodes, Pods, and resolved root workloads without cross-group collisions.
func SubjectKey(group, kind, namespace, name string) string {
	return group + "/" + kind + "/" + namespace + "/" + name
}

// HasGPUEvidence performs a fast discovery-only pass so CPU-only clusters skip
// issue composition, telemetry probes, and full ledger assembly.
func HasGPUEvidence(in WorkspaceInput) bool {
	for _, node := range in.Nodes {
		if node == nil {
			continue
		}
		for name, qty := range node.Status.Allocatable {
			if IsGPUCountKey(string(name)) && qty.Value() > 0 {
				return true
			}
		}
		for name, qty := range node.Status.Capacity {
			if IsGPUCountKey(string(name)) && qty.Value() > 0 {
				return true
			}
		}
	}
	for _, pod := range in.Pods {
		if pod == nil || isTerminalPod(pod) {
			continue
		}
		for k := range EffectivePodAcceleratorRequests(pod) {
			if IsGPUCountKey(k) {
				return true
			}
		}
	}
	for _, wl := range in.KueueWorkloads {
		if KueueWorkloadRequestsGPU(wl) {
			return true
		}
	}
	if in.ParsedDRA != nil {
		if in.ParsedDRA.HasSlices() {
			return true
		}
	} else if HasCurrentDRAGPUSlices(in.ResourceSlices) {
		return true
	}
	for _, claim := range in.ResourceClaims {
		if IsGPUResourceClaim(claim) {
			return true
		}
	}
	return false
}

// EffectivePodAcceleratorRequests computes effective accelerator requests per
// recognized count key for a Pod via Kubernetes' resourcehelper.PodRequests
// (including status resources, in-place resize, and DRA node-allocatable claim
// status). Returns nil when pod has no positive recognized requests.
func EffectivePodAcceleratorRequests(pod *corev1.Pod) map[string]int64 {
	if pod == nil {
		return nil
	}
	k8sReqs := resourcehelper.PodRequests(pod, resourcehelper.PodResourcesOptions{
		UseStatusResources: true,
		InPlacePodLevelResourcesVerticalScalingEnabled: true,
		UseDRANodeAllocatableResourceClaimStatus:       true,
	})
	out := map[string]int64{}
	for name, qty := range k8sReqs {
		k := string(name)
		if IsAcceleratorCountKey(k) && qty.Value() > 0 {
			out[k] = qty.Value()
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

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

// BuildWorkspace builds the pure GPU/accelerator workspace model.
func BuildWorkspace(in WorkspaceInput) WorkspaceModel {
	model := WorkspaceModel{
		DiscoverySources:           []DiscoverySource{},
		Classes:                    []AcceleratorClass{},
		Devices:                    []DeviceRow{},
		Attention:                  []AttentionItem{},
		WorkloadAttentionKeysByNS:  map[string][]string{},
		NodeClassByKey:             map[string]string{},
		ClaimClassesByKey:          map[string][]string{},
		PartialClaimKeys:           map[string]bool{},
		UnresolvedDRAPodNamespaces: map[string]bool{},
	}

	hasGPU := false
	sourceSet := map[DiscoverySource]bool{}
	addSource := func(src DiscoverySource) {
		if !sourceSet[src] {
			sourceSet[src] = true
			model.DiscoverySources = append(model.DiscoverySources, src)
		}
	}

	nodesReadable := in.NodesState == SourceFull || in.NodesState == SourcePartial
	podsReadable := in.PodsState == SourceFull || in.PodsState == SourcePartial

	type classAgg struct {
		class                       AcceleratorClass
		nodeNames                   map[string]struct{}
		allocTotal                  int64
		reqTotal                    int64
		unallocatedTotal            int64
		unavailableUnallocatedTotal int64
		excessRequestedTotal        int64
		notAllocTotal               int64
		hasCompletePool             bool
		hasIncompletePool           bool
		unquantified                bool
		hasObservedNode             bool
		hasMissingNode              bool
		hasPoolScopedSlice          bool
	}
	classesByID := map[string]*classAgg{}
	nodeEntriesByNode := map[string][]NodeAcceleratorEntry{}
	nodeByName := map[string]*corev1.Node{}
	nodeClassSets := map[string]map[string]struct{}{}
	addNodeClass := func(nodeName, classID string) {
		if nodeName == "" || classID == "" {
			return
		}
		set := nodeClassSets[nodeName]
		if set == nil {
			set = map[string]struct{}{}
			nodeClassSets[nodeName] = set
		}
		set[classID] = struct{}{}
	}
	gpuNodeNames := map[string]bool{}
	extendedGPUNodeNames := map[string]bool{}

	var provablePhysical int64
	provableNodes := 0
	observedGPUNodes := 0
	unprovableNodes := 0
	hasPartialNodePhysical := false
	hasUnmappedDRASupply := false

	// 1. Classify readable Nodes + compute physical GPU inventory once per node.
	for _, node := range in.Nodes {
		if node == nil {
			continue
		}
		nodeByName[node.Name] = node
		entries := ClassifyNode(node)
		if len(entries) == 0 {
			continue
		}
		nodeHasGPU := false
		for _, e := range entries {
			if e.Family == FamilyGPU {
				hasGPU = true
				nodeHasGPU = true
				addSource(DiscoveryNodes)
			}
			cid := e.ClassID()
			model.NodeClassByKey[node.Name+"\x00"+e.ResourceKey] = cid
			addNodeClass(node.Name, cid)

			agg, ok := classesByID[cid]
			if !ok {
				agg = &classAgg{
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
						UnitLabel:     UnitPlural(e.Unit),
					},
					nodeNames: map[string]struct{}{},
				}
				classesByID[cid] = agg
			}
			agg.nodeNames[node.Name] = struct{}{}
			agg.hasObservedNode = true
			agg.allocTotal += e.Allocatable
			if e.Capacity > e.Allocatable {
				agg.notAllocTotal += e.Capacity - e.Allocatable
			}
		}
		nodeEntriesByNode[node.Name] = entries
		if nodeHasGPU {
			gpuNodeNames[node.Name] = true
			extendedGPUNodeNames[node.Name] = true
			observedGPUNodes++
			if phys, exact, provable := nodePhysicalGPUs(node); provable {
				provablePhysical += phys
				if exact {
					provableNodes++
				} else {
					unprovableNodes++
					hasPartialNodePhysical = true
				}
			} else {
				unprovableNodes++
			}
		}
	}

	// 2. Populated GPU DRA ResourceSlices (latest generation per pool), plus
	// static & dynamic MIG DRA slices preserved with Node association and claim joins.
	type draSliceRecord struct {
		info         DRASliceInfo
		entry        NodeAcceleratorEntry
		unquantified bool
	}
	parsedDRA := in.ParsedDRA
	if parsedDRA == nil {
		parsedDRA = ParseDRASlices(in.ResourceSlices)
	}
	draSlices, draMIGSlices, draIncomplete := parsedDRA.WholeGPUSlices, parsedDRA.MIGSlices, parsedDRA.Incomplete
	var draRecords []draSliceRecord
	if !in.SkipDevices {
		draRecords = make([]draSliceRecord, 0, len(draSlices)+len(draMIGSlices))
	}
	type draDeviceKey struct {
		driver string
		pool   string
		device string
	}
	draDeviceClass := map[draDeviceKey]string{}
	ambiguousDRADevice := map[draDeviceKey]bool{}
	registerDRASlice := func(info DRASliceInfo, unit Unit, unitLabel string, unquantified bool) {
		hasGPU = true
		addSource(DiscoveryResourceSlices)
		entry := NodeAcceleratorEntry{
			NodeName:    info.NodeName,
			Family:      FamilyGPU,
			Vendor:      VendorForKey(info.Driver),
			Product:     info.Product,
			Sharing:     SharingDRA,
			MIGProfile:  info.MIGProfile,
			ResourceKey: "dra:" + info.Driver,
			Unit:        unit,
			Allocatable: info.DeviceCount,
		}
		cid := entry.ClassID()
		for _, devName := range info.DeviceNames {
			dk := draDeviceKey{driver: info.Driver, pool: info.PoolName, device: devName}
			if !ambiguousDRADevice[dk] {
				if prev, exists := draDeviceClass[dk]; exists && prev != cid {
					ambiguousDRADevice[dk] = true
					delete(draDeviceClass, dk)
				} else {
					draDeviceClass[dk] = cid
				}
			}
		}
		if info.NodeName != "" {
			addNodeClass(info.NodeName, cid)
			if !gpuNodeNames[info.NodeName] {
				// DRA-only GPU node: physical card count is not proven from
				// extended-resource labels, so count it as unprovable rather
				// than letting PhysicalInventory report an exact 0.
				gpuNodeNames[info.NodeName] = true
				observedGPUNodes++
				unprovableNodes++
			} else if extendedGPUNodeNames[info.NodeName] {
				// Hybrid node advertising both extended-resource GPUs and DRA
				// slices: extended labels alone cannot prove the full physical
				// card total across both supply surfaces, so downgrade to lower bound.
				hasPartialNodePhysical = true
			}
		} else {
			// Pool-scoped DRA slice without spec.nodeName still represents
			// unmapped physical GPU supply, so physical inventory cannot claim
			// exact 0.
			hasUnmappedDRASupply = true
		}
		agg, exists := classesByID[cid]
		if !exists {
			agg = &classAgg{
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
			classesByID[cid] = agg
		}
		agg.unquantified = agg.unquantified || unquantified
		if info.NodeName != "" {
			agg.nodeNames[info.NodeName] = struct{}{}
		} else {
			agg.hasPoolScopedSlice = true
		}
		if info.PoolIncomplete {
			// Kubernetes DRA withholds allocation from an incomplete pool
			// generation until every slice in the pool publishes. Retain the
			// class and DeviceRow as advertised inventory, but exclude its
			// devices from allocatable supply totals.
			agg.hasIncompletePool = true
		} else {
			agg.hasCompletePool = true
			if !unquantified {
				agg.allocTotal += info.DeviceCount
			}
		}
		agg.notAllocTotal += info.TaintedCount
		if !in.SkipDevices {
			draRecords = append(draRecords, draSliceRecord{info: info, entry: entry, unquantified: unquantified})
		}
	}
	for _, info := range draSlices {
		registerDRASlice(info, UnitDRADevice, UnitPlural(UnitDRADevice), false)
	}
	for _, info := range draMIGSlices {
		registerDRASlice(info, UnitMIGSlice, "DRA MIG slices", info.Unquantified)
	}

	// 3. GPU DRA ResourceClaims (demand evidence + exact (driver, pool, device)
	// slice attribution, preserving all proven classes on multi-class claims).
	gpuClaimDrivers := GPUClaimDrivers(in.ResourceClaims)
	if len(gpuClaimDrivers) > 0 {
		hasGPU = true
		addSource(DiscoveryResourceClaims)
	}
	allocatedNonGPUClaims := map[string]bool{}
	for _, claim := range in.ResourceClaims {
		if claim == nil {
			continue
		}
		claimKey := claim.GetNamespace() + "/" + claim.GetName()
		if draClaimAllocatedNonGPU(claim) {
			allocatedNonGPUClaims[claimKey] = true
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
			if cid := draDeviceClass[dk]; cid != "" {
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
			model.ClaimClassesByKey[claimKey] = resolvedList
			if hasUnresolvedRef {
				model.PartialClaimKeys[claimKey] = true
			}
		}
	}

	// 4. Active Kueue Workloads requesting GPU keys (pre-Pod demand evidence
	// and terse awaiting count linking to Capacity).
	var kueueAwaitingCount int64
	hasUnresolvedKueueDRAAwaiting := false
	for _, wl := range in.KueueWorkloads {
		requestsGPU, awaiting, unresolvedDRAAwaiting := kueueWorkloadGPUState(wl)
		if requestsGPU {
			hasGPU = true
			addSource(DiscoveryKueueWorkloads)
			if awaiting {
				kueueAwaitingCount++
			}
		} else if unresolvedDRAAwaiting {
			hasUnresolvedKueueDRAAwaiting = true
		}
	}

	// 5. Non-terminal Pods requesting GPU/accelerator keys: discovery, scheduled
	// requests per (node, resourceKey), pending GPU pod count, and denied-nodes
	// fallback. Terminal (Succeeded/Failed) pods are skipped so stale completed
	// jobs never keep /gpus open on CPU-only clusters.
	type nodeKeyPair struct {
		node string
		key  string
	}
	type podPendingMeta struct {
		waitingSince *time.Time
		wholeGPUReq  int64
	}
	requestedByNodeKey := map[nodeKeyPair]int64{}
	podsByNodeKey := map[nodeKeyPair]int64{}
	gpuPodKeys := map[string]bool{}                   // group/kind/ns/name
	gpuPodClasses := map[string]map[string]struct{}{} // group/kind/ns/name -> related classIDs
	attentionGPUNodeNames := map[string]bool{}        // nodes hosting any bound GPU pod (including pool-scoped DRA)
	addPodClass := func(podSubject, cid string) {
		if cid == "" {
			return
		}
		if gpuPodClasses[podSubject] == nil {
			gpuPodClasses[podSubject] = map[string]struct{}{}
		}
		gpuPodClasses[podSubject][cid] = struct{}{}
	}
	gpuPodPending := map[string]podPendingMeta{}
	var pendingGPUPodCount int64
	var pendingWholeGPUCount int64
	hasUnresolvedPendingDRAClaims := false
	hasUnresolvedAttentionDRAClaims := false

	type deniedNodeKeyAgg struct {
		nodeName string
		key      string
		classID  string
		req      int64
		pods     int64
	}
	deniedDeviceMap := map[nodeKeyPair]*deniedNodeKeyAgg{}

	buildPodInferredEntry := func(k, product string) (NodeAcceleratorEntry, string) {
		family, _ := FamilyForKey(k)
		vendor := VendorForKey(k)
		unit := DefaultUnitForKey(k)
		unitLabel := UnitPlural(unit)
		sharing := SharingUnknown
		migProfile := ""
		if p, ok := ParseMIGProfile(k); ok {
			migProfile = p
			if strings.HasSuffix(k, ".shared") {
				sharing = SharingTimeSliced
			} else {
				// Without an observed Node, an unsuffixed MIG key may still be
				// time-sliced/MPS shared; keep unit and sharing neutral.
				unit = UnitUnknown
				unitLabel = k
			}
		} else if k == "nvidia.com/gpu.shared" {
			sharing = SharingTimeSliced
		} else if k == "nvidia.com/vgpu" {
			sharing = SharingHAMi
		} else if unit == UnitGPU {
			// Without an observed Node, */gpu may be time-sliced, MPS, or
			// single-mode MIG; keep unit and sharing neutral using the key.
			unit = UnitUnknown
			unitLabel = k
		}
		return NodeAcceleratorEntry{
			Family:      family,
			Vendor:      vendor,
			Product:     product,
			Sharing:     sharing,
			MIGProfile:  migProfile,
			ResourceKey: k,
			Unit:        unit,
		}, unitLabel
	}

	ensureDeniedClass := func(k string) (*classAgg, string) {
		entry, unitLabel := buildPodInferredEntry(k, "Unknown (no Node access)")
		cid := entry.ClassID()
		agg, exists := classesByID[cid]
		if !exists {
			agg = &classAgg{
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
			classesByID[cid] = agg
		}
		return agg, cid
	}

	for _, pod := range in.Pods {
		if pod == nil || isTerminalPod(pod) {
			continue
		}
		reqs := EffectivePodAcceleratorRequests(pod)
		draClaimKeys := PodGPUClaimKeys(pod, gpuClaimDrivers)
		if len(reqs) == 0 && len(draClaimKeys) == 0 {
			if pod.Spec.NodeName == "" &&
				(podHasUnresolvedPendingDRAClaim(pod, allocatedNonGPUClaims, gpuClaimDrivers) || podHasUnresolvedDeviceClassKey(pod)) {
				hasUnresolvedAttentionDRAClaims = true
				model.UnresolvedDRAPodNamespaces[pod.Namespace] = true
				if isPendingUnscheduledPod(pod) {
					hasUnresolvedPendingDRAClaims = true
				}
			}
			continue
		}
		podHasGPU := false
		for k := range reqs {
			if IsGPUCountKey(k) {
				hasGPU = true
				podHasGPU = true
				addSource(DiscoveryPods)
			}
		}
		if len(draClaimKeys) > 0 {
			hasGPU = true
			podHasGPU = true
		}
		podSubject := SubjectKey("", "Pod", pod.Namespace, pod.Name)
		if podHasGPU {
			gpuPodKeys[podSubject] = true
			if pod.Spec.NodeName != "" {
				attentionGPUNodeNames[pod.Spec.NodeName] = true
			}
			for claimKey := range draClaimKeys {
				for _, cid := range model.ClaimClassesByKey[claimKey] {
					addPodClass(podSubject, cid)
				}
			}
		} else if pod.Spec.NodeName == "" &&
			(podHasUnresolvedPendingDRAClaim(pod, allocatedNonGPUClaims, gpuClaimDrivers) || podHasUnresolvedDeviceClassKey(pod)) {
			hasUnresolvedAttentionDRAClaims = true
			model.UnresolvedDRAPodNamespaces[pod.Namespace] = true
			if isPendingUnscheduledPod(pod) {
				hasUnresolvedPendingDRAClaims = true
			}
		}

		if podHasGPU && pod.Spec.NodeName == "" {
			var wholeReq int64
			for k, qty := range reqs {
				if DefaultUnitForKey(k) == UnitGPU {
					wholeReq += qty
				}
			}
			waitSince := podSchedulingWaitSince(pod)
			gpuPodPending[podSubject] = podPendingMeta{
				waitingSince: waitSince,
				wholeGPUReq:  wholeReq,
			}
			if isPendingUnscheduledPod(pod) {
				pendingGPUPodCount++
				pendingWholeGPUCount += wholeReq
			}
		}
		if pod.Spec.NodeName == "" {
			if !nodesReadable {
				// Pending-only caller with denied nodes still gets a fallback
				// resource-key class row so the Overview ledger reflects demand.
				for k := range reqs {
					_, cid := ensureDeniedClass(k)
					addPodClass(podSubject, cid)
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
				if IsGPUCountKey(k) && nodesReadable && !gpuNodeNames[pod.Spec.NodeName] {
					gpuNodeNames[pod.Spec.NodeName] = true
					observedGPUNodes++
					unprovableNodes++
				}
				continue
			}
			pair := nodeKeyPair{node: pod.Spec.NodeName, key: k}
			requestedByNodeKey[pair] += qty
			if !in.SkipDevices {
				podsByNodeKey[pair]++
			}

			if nodesReadable {
				cid := model.NodeClassByKey[pod.Spec.NodeName+"\x00"+k]
				if cid == "" {
					// Preserve bound Pod requests even when a node's device
					// plugin stopped advertising the resource (allocatable: 0)
					// or when the named Node object is absent from the snapshot.
					nodeObj := nodeByName[pod.Spec.NodeName]
					var entry NodeAcceleratorEntry
					var unitLabel string
					if nodeObj != nil {
						entry = classifyNodeKey(nodeObj, k)
						unitLabel = UnitPlural(entry.Unit)
					} else {
						// Missing/deleted Node: keep unit neutral using the
						// resource key and keep Pod placement evidence distinct
						// from observed Node supply.
						entry, unitLabel = buildPodInferredEntry(k, "Unknown (Node not found)")
					}
					entry.NodeName = pod.Spec.NodeName
					cid = entry.ClassID()
					model.NodeClassByKey[pod.Spec.NodeName+"\x00"+k] = cid
					addNodeClass(pod.Spec.NodeName, cid)
					nodeEntriesByNode[pod.Spec.NodeName] = append(nodeEntriesByNode[pod.Spec.NodeName], entry)
					if entry.Family == FamilyGPU && !gpuNodeNames[pod.Spec.NodeName] {
						gpuNodeNames[pod.Spec.NodeName] = true
						observedGPUNodes++
						unprovableNodes++
					}
					if _, exists := classesByID[cid]; !exists {
						classesByID[cid] = &classAgg{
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
					classesByID[cid].nodeNames[pod.Spec.NodeName] = struct{}{}
					if nodeObj != nil {
						classesByID[cid].hasObservedNode = true
					} else {
						classesByID[cid].hasMissingNode = true
					}
				}
				addPodClass(podSubject, cid)
				if agg, ok := classesByID[cid]; ok {
					agg.reqTotal += qty
				}
			} else {
				// Always accumulate both class totals and denied-device rows on
				// every bound pod so multi-pod nodes never undercount.
				agg, cid := ensureDeniedClass(k)
				model.NodeClassByKey[pod.Spec.NodeName+"\x00"+k] = cid
				addPodClass(podSubject, cid)
				agg.nodeNames[pod.Spec.NodeName] = struct{}{}
				agg.reqTotal += qty

				if !in.SkipDevices {
					dAgg, ok := deniedDeviceMap[pair]
					if !ok {
						dAgg = &deniedNodeKeyAgg{nodeName: pod.Spec.NodeName, key: k, classID: cid}
						deniedDeviceMap[pair] = dAgg
					}
					dAgg.req += qty
					dAgg.pods++
				}
			}
		}
	}

	// Strict GPU discovery gate: Neuron/TPU/Gaudi appear alongside GPUs once
	// real GPU evidence opens the workspace.
	sort.Slice(model.DiscoverySources, func(i, j int) bool {
		return model.DiscoverySources[i] < model.DiscoverySources[j]
	})
	model.Discovered = hasGPU

	// Physical GPU inventory certainty. Omit node tallies when Nodes are
	// unreadable so denied clusters never serialize zero GPU nodes. Never claim
	// exact zero or exact totals when ResourceSlices are unreadable/syncing or
	// when any GPU node has uncounted/partial vendor cards.
	draSupplyComplete := !draIncomplete && (in.ResourceSlicesState == "" ||
		in.ResourceSlicesState == SourceFull ||
		in.ResourceSlicesState == SourceNotInstalled)
	if nodesReadable {
		p := provableNodes
		o := observedGPUNodes
		model.PhysicalInventory.ProvableNodes = &p
		model.PhysicalInventory.ObservedGPUNodes = &o
	}
	switch {
	case !nodesReadable:
		model.PhysicalInventory.Total = UnknownCount()
	case observedGPUNodes == 0 && !hasUnmappedDRASupply:
		if in.NodesState == SourceFull && draSupplyComplete {
			model.PhysicalInventory.Total = ExactCount(0)
		} else {
			model.PhysicalInventory.Total = LowerBoundCount(0)
		}
	case provableNodes == 0 && !hasPartialNodePhysical:
		model.PhysicalInventory.Total = UnknownCount()
	case unprovableNodes == 0 && !hasPartialNodePhysical && !hasUnmappedDRASupply && in.NodesState == SourceFull && draSupplyComplete:
		model.PhysicalInventory.Total = ExactCount(provablePhysical)
	default:
		model.PhysicalInventory.Total = LowerBoundCount(provablePhysical)
	}

	// 6. Match active Radar Issues to GPU nodes, GPU pods, and resolved root
	// GPU workloads using group-qualified subject keys, deduplicating by
	// canonical issue ID so multi-pod failures never consume all 5 preview slots
	// or produce duplicate React keys.
	nodeIssues := map[string][]AttentionItem{}
	nodeIssueSeen := map[string]map[string]struct{}{}
	classIssueCounts := map[string]int{}
	seenClassIssue := map[string]struct{}{}
	countClassIssue := func(cid, issID string) {
		if cid == "" {
			return
		}
		k := cid + "\x00" + issID
		if _, dup := seenClassIssue[k]; dup {
			return
		}
		seenClassIssue[k] = struct{}{}
		classIssueCounts[cid]++
	}
	// Group matched issues by canonical or rebound Radar Issue ID scoped by
	// GroupKey so sibling Pods sharing one Radar Issue fold into a single row
	// matching /issues 1:1 before capping at 5. Preserve a member's diagnosis
	// only when every folded Pod agrees (mirroring internal/issues/grouping.go),
	// and pick a deterministic representative Pod so output never depends on
	// input ordering.
	type attentionGroupMeta struct {
		repPod           string
		titleAgreed      bool
		msgAgreed        bool
		reasonAgreed     bool
		sourceNamespaces map[string]struct{}
	}
	matchedByID := map[string]AttentionItem{}
	matchedMetaByID := map[string]*attentionGroupMeta{}
	matchedPodsByID := map[string]map[string]struct{}{}
	matchedOrder := make([]string, 0)
	attentionRowKey := func(inp AttentionInput) string {
		key := AttentionDedupKey(inp.Item)
		if inp.GroupKey != "" {
			key = key + "\x00" + inp.GroupKey
		}
		return key
	}
	recordMatched := func(inp AttentionInput) {
		iss := inp.Item
		sourceNS := iss.Namespace
		isPod := iss.Group == "" && iss.Kind == "Pod"
		sub := SubjectKey(iss.Group, iss.Kind, iss.Namespace, iss.Name)
		key := attentionRowKey(inp)
		if prev, exists := matchedByID[key]; exists {
			meta := matchedMetaByID[key]
			if sourceNS != "" {
				meta.sourceNamespaces[sourceNS] = struct{}{}
			}
			if isPod {
				seenPods := matchedPodsByID[key]
				if _, dupPod := seenPods[sub]; !dupPod {
					seenPods[sub] = struct{}{}
					prev.AffectedCount = len(seenPods)
					prev.RequestedGPUs += iss.RequestedGPUs
					if iss.WaitingSince != nil && (prev.WaitingSince == nil || iss.WaitingSince.Before(*prev.WaitingSince)) {
						prev.WaitingSince = iss.WaitingSince
					}
					if strings.TrimSpace(iss.Title) != strings.TrimSpace(prev.Title) {
						meta.titleAgreed = false
					}
					if strings.TrimSpace(iss.Message) != strings.TrimSpace(prev.Message) {
						meta.msgAgreed = false
					}
					if iss.Reason != prev.Reason {
						meta.reasonAgreed = false
						if iss.Reason != "" && (prev.Reason == "" || iss.Reason < prev.Reason) {
							prev.Reason = iss.Reason
						}
					}
					if meta.repPod == "" || sub < meta.repPod {
						meta.repPod = sub
						if inp.OwnerKind != "" && inp.OwnerName != "" {
							prev.Kind = inp.OwnerKind
							prev.Group = inp.OwnerGroup
							prev.Namespace = inp.OwnerNamespace
							prev.Name = inp.OwnerName
						} else if isPod {
							prev.Name = iss.Name
						}
						if inp.IssueTarget != nil {
							target := *inp.IssueTarget
							prev.IssueTarget = &target
						}
					}
				}
			}
			// Keep higher-severity or device-categorized representative.
			if severityRank(iss.Severity) < severityRank(prev.Severity) ||
				(severityRank(iss.Severity) == severityRank(prev.Severity) && iss.Category == AttentionDevice && prev.Category != AttentionDevice) {
				prev.Severity = iss.Severity
				prev.Category = iss.Category
			}
			matchedByID[key] = prev
			return
		}
		if inp.OwnerKind != "" && inp.OwnerName != "" && isPod {
			iss.Kind = inp.OwnerKind
			iss.Group = inp.OwnerGroup
			iss.Namespace = inp.OwnerNamespace
			iss.Name = inp.OwnerName
			if inp.IssueTarget != nil {
				target := *inp.IssueTarget
				iss.IssueTarget = &target
			}
		}
		seenPods := map[string]struct{}{}
		repPod := ""
		if isPod {
			seenPods[sub] = struct{}{}
			iss.AffectedCount = 1
			repPod = sub
		}
		sourceNamespaces := map[string]struct{}{}
		if sourceNS != "" {
			sourceNamespaces[sourceNS] = struct{}{}
		}
		if iss.Namespace != "" {
			sourceNamespaces[iss.Namespace] = struct{}{}
		}
		matchedByID[key] = iss
		matchedMetaByID[key] = &attentionGroupMeta{
			repPod:           repPod,
			titleAgreed:      true,
			msgAgreed:        true,
			reasonAgreed:     true,
			sourceNamespaces: sourceNamespaces,
		}
		matchedPodsByID[key] = seenPods
		matchedOrder = append(matchedOrder, key)
	}
	for _, inp := range in.Issues {
		iss := inp.Item
		dedupKey := AttentionDedupKey(iss)
		rowKey := attentionRowKey(inp)
		subKey := SubjectKey(iss.Group, iss.Kind, iss.Namespace, iss.Name)
		if iss.Group == "" && iss.Kind == "Node" && iss.Namespace == "" && (gpuNodeNames[iss.Name] || attentionGPUNodeNames[iss.Name]) {
			iss.Category = AttentionDevice
			inp.Item = iss
			for cid := range nodeClassSets[iss.Name] {
				countClassIssue(cid, rowKey)
			}
			if nodeIssueSeen[iss.Name] == nil {
				nodeIssueSeen[iss.Name] = map[string]struct{}{}
			}
			if _, dup := nodeIssueSeen[iss.Name][dedupKey]; !dup {
				nodeIssueSeen[iss.Name][dedupKey] = struct{}{}
				nodeIssues[iss.Name] = append(nodeIssues[iss.Name], iss)
			}
			recordMatched(inp)
		} else if iss.Group == "" && iss.Kind == "Pod" && gpuPodKeys[subKey] {
			iss.Category = AttentionWorkload
			for cid := range gpuPodClasses[subKey] {
				countClassIssue(cid, rowKey)
			}
			if meta, ok := gpuPodPending[subKey]; ok {
				iss.WaitingSince = meta.waitingSince
				iss.RequestedGPUs = meta.wholeGPUReq
			}
			inp.Item = iss
			recordMatched(inp)
		} else if in.WorkloadSubjects[subKey] {
			iss.Category = AttentionWorkload
			inp.Item = iss
			recordMatched(inp)
		}
	}
	matchedAttention := make([]AttentionItem, 0, len(matchedOrder))
	for _, key := range matchedOrder {
		iss := matchedByID[key]
		meta := matchedMetaByID[key]
		if meta != nil && iss.AffectedCount > 1 {
			if !meta.titleAgreed {
				if meta.reasonAgreed && iss.Reason != "" {
					iss.Title = fmt.Sprintf("%s across %d pods — inspect individual pods for details", iss.Reason, iss.AffectedCount)
				} else {
					iss.Title = fmt.Sprintf("Multiple issues across %d pods — inspect individual pods for details", iss.AffectedCount)
				}
				iss.Message = ""
			} else if !meta.msgAgreed {
				iss.Message = ""
			}
		}
		if iss.Category == AttentionDevice {
			model.DeviceAttentionCount++
		} else {
			model.WorkloadAttentionCount++
			if meta != nil && len(meta.sourceNamespaces) > 0 {
				for ns := range meta.sourceNamespaces {
					model.WorkloadAttentionKeysByNS[ns] = append(model.WorkloadAttentionKeysByNS[ns], key)
				}
			} else if iss.Namespace != "" {
				model.WorkloadAttentionKeysByNS[iss.Namespace] = append(model.WorkloadAttentionKeysByNS[iss.Namespace], key)
			}
		}
		matchedAttention = append(matchedAttention, iss)
	}
	sort.Slice(matchedAttention, func(i, j int) bool {
		si, sj := severityRank(matchedAttention[i].Severity), severityRank(matchedAttention[j].Severity)
		if si != sj {
			return si < sj
		}
		if matchedAttention[i].Category != matchedAttention[j].Category {
			return matchedAttention[i].Category == AttentionDevice
		}
		if matchedAttention[i].AffectedCount != matchedAttention[j].AffectedCount {
			return matchedAttention[i].AffectedCount > matchedAttention[j].AffectedCount
		}
		if matchedAttention[i].Namespace != matchedAttention[j].Namespace {
			return matchedAttention[i].Namespace < matchedAttention[j].Namespace
		}
		if matchedAttention[i].Name != matchedAttention[j].Name {
			return matchedAttention[i].Name < matchedAttention[j].Name
		}
		if matchedAttention[i].Kind != matchedAttention[j].Kind {
			return matchedAttention[i].Kind < matchedAttention[j].Kind
		}
		if matchedAttention[i].Group != matchedAttention[j].Group {
			return matchedAttention[i].Group < matchedAttention[j].Group
		}
		if matchedAttention[i].Reason != matchedAttention[j].Reason {
			return matchedAttention[i].Reason < matchedAttention[j].Reason
		}
		if matchedAttention[i].ID != matchedAttention[j].ID {
			return matchedAttention[i].ID < matchedAttention[j].ID
		}
		return matchedAttention[i].Title < matchedAttention[j].Title
	})
	model.AttentionTotal = len(matchedAttention)
	attentionCap := in.AttentionLimit
	if attentionCap <= 0 {
		attentionCap = 5
	}
	if len(matchedAttention) > attentionCap {
		model.Attention = matchedAttention[:attentionCap]
	} else {
		model.Attention = matchedAttention
	}
	claimsComplete := in.ResourceClaimsState == "" ||
		in.ResourceClaimsState == SourceFull ||
		in.ResourceClaimsState == SourceNotInstalled
	slicesComplete := in.ResourceSlicesState == "" ||
		in.ResourceSlicesState == SourceFull ||
		in.ResourceSlicesState == SourceNotInstalled
	model.AttentionLowerBound = in.NodesState != SourceFull || in.PodsState != SourceFull || !claimsComplete || !slicesComplete || draIncomplete || hasUnresolvedAttentionDRAClaims

	// Compute node-level unallocated and excess-requested counts per class so an
	// over-requested faulted node (allocatable=0, requested>0) never cancels
	// genuinely unallocated GPUs on healthy nodes, cordoned/NotReady nodes never
	// inflate schedulable unallocated headroom, and provable per-node overflow
	// remains visible as a lower bound even under partial Pod visibility.
	if nodesReadable && podsReadable {
		for nodeName, entries := range nodeEntriesByNode {
			node := nodeByName[nodeName]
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
				req := requestedByNodeKey[pair]
				if agg := classesByID[e.ClassID()]; agg != nil {
					if rem := e.Allocatable - req; rem > 0 {
						if nodeSchedulable {
							agg.unallocatedTotal += rem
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

	// 7. Finalize AcceleratorClass ledger rows with honest per-source certainty.
	reqCertainty := func() Certainty {
		switch in.PodsState {
		case SourceFull:
			if in.NodesState == SourceFull {
				return CertaintyExact
			}
			return CertaintyLowerBound
		case SourcePartial:
			return CertaintyLowerBound
		default:
			return CertaintyUnknown
		}
	}
	nodeCertainty := func() Certainty {
		if in.NodesState == SourceFull {
			return CertaintyExact
		}
		if in.NodesState == SourcePartial {
			return CertaintyLowerBound
		}
		return CertaintyUnknown
	}
	draCertainty := func(incomplete bool) Certainty {
		if in.ResourceSlicesState == SourceFull && !incomplete {
			return CertaintyExact
		}
		if in.ResourceSlicesState == SourceFull || in.ResourceSlicesState == SourcePartial || in.ResourceSlicesState == SourceSyncing {
			return CertaintyLowerBound
		}
		return CertaintyUnknown
	}

	for _, agg := range classesByID {
		c := agg.class
		nCount := int64(len(agg.nodeNames))
		if c.Sharing == SharingDRA {
			dc := draCertainty(agg.hasIncompletePool)
			c.PoolIncomplete = agg.hasIncompletePool
			c.Unquantified = agg.unquantified
			if dc == CertaintyUnknown {
				c.Nodes = UnknownCount()
				c.Allocatable = UnknownCount()
			} else {
				if nCount > 0 {
					nodeCertainty := dc
					if agg.hasPoolScopedSlice && nodeCertainty == CertaintyExact {
						nodeCertainty = CertaintyLowerBound
					}
					c.Nodes = CountFact{Value: &nCount, Certainty: nodeCertainty}
					if nodeCertainty == CertaintyExact && nCount == 1 && nodesReadable {
						for name := range agg.nodeNames {
							if nodeByName[name] != nil {
								c.SingleNodeName = name
							}
						}
					}
				} else {
					c.Nodes = UnknownCount()
				}
				if agg.unquantified || (agg.hasIncompletePool && !agg.hasCompletePool) {
					c.Allocatable = UnknownCount()
				} else {
					alloc := agg.allocTotal
					c.Allocatable = CountFact{Value: &alloc, Certainty: dc}
				}
			}
			c.Requested = UnknownCount()
			c.Unallocated = UnknownCount()
		} else if nodesReadable {
			nc := nodeCertainty()
			if agg.hasMissingNode && nc == CertaintyExact {
				nc = CertaintyLowerBound
			}
			c.Nodes = CountFact{Value: &nCount, Certainty: nc}
			if agg.hasObservedNode {
				alloc := agg.allocTotal
				c.Allocatable = CountFact{Value: &alloc, Certainty: nc}
			} else {
				// Purely Pod-inferred class from missing/unobserved Node(s):
				// keep Node supply unknown rather than asserting 0 allocatable.
				c.Allocatable = UnknownCount()
			}
			if agg.hasObservedNode && nc == CertaintyExact && nCount == 1 {
				for name := range agg.nodeNames {
					if nodeByName[name] != nil {
						c.SingleNodeName = name
					}
				}
			}
			if podsReadable {
				req := agg.reqTotal
				rc := reqCertainty()
				c.Requested = CountFact{Value: &req, Certainty: rc}
				if agg.hasObservedNode && nc == CertaintyExact && rc == CertaintyExact {
					unalloc := agg.unallocatedTotal
					c.Unallocated = ExactCount(unalloc)
					if agg.unavailableUnallocatedTotal > 0 {
						c.UnavailableUnallocated = agg.unavailableUnallocatedTotal
					}
				} else {
					c.Unallocated = UnknownCount()
				}
				if agg.excessRequestedTotal > 0 {
					var cf CountFact
					if nc == CertaintyExact && rc == CertaintyExact {
						cf = ExactCount(agg.excessRequestedTotal)
					} else {
						cf = LowerBoundCount(agg.excessRequestedTotal)
					}
					c.ExcessRequested = &cf
				}
			} else {
				c.Requested = UnknownCount()
				c.Unallocated = UnknownCount()
			}
		} else {
			if nCount > 0 {
				c.Nodes = LowerBoundCount(nCount)
			} else {
				c.Nodes = UnknownCount()
			}
			c.Allocatable = UnknownCount()
			c.Unallocated = UnknownCount()
			if podsReadable && nCount > 0 {
				req := agg.reqTotal
				c.Requested = CountFact{Value: &req, Certainty: CertaintyLowerBound}
			} else {
				c.Requested = UnknownCount()
			}
		}
		if ((nodesReadable && c.Sharing != SharingDRA) || c.Sharing == SharingDRA) && agg.notAllocTotal > 0 {
			c.NotAllocatable = agg.notAllocTotal
		}
		c.AttentionCount = classIssueCounts[c.ID]
		model.Classes = append(model.Classes, c)
	}

	sort.Slice(model.Classes, func(i, j int) bool {
		a, b := model.Classes[i], model.Classes[j]
		if a.Family != b.Family {
			return a.Family == FamilyGPU
		}
		av, bv := factSortValue(a.Allocatable), factSortValue(b.Allocatable)
		if av != bv {
			return av > bv
		}
		ar, br := factSortValue(a.Requested), factSortValue(b.Requested)
		if ar != br {
			return ar > br
		}
		if a.Product != b.Product {
			return a.Product < b.Product
		}
		return a.ID < b.ID
	})

	// 8. Build Devices rows (problems first, then most requested, then node/pool name).
	// Callers that do not consume model.Devices (Overview, Workloads) set
	// SkipDevices to avoid fleet-sized allocations and sorting on every poll.
	if !in.SkipDevices {
		if nodesReadable {
			for nodeName, entries := range nodeEntriesByNode {
				node := nodeByName[nodeName]
				var ready *bool
				var unsched *bool
				if node != nil {
					ready = isNodeReady(node)
					u := node.Spec.Unschedulable
					unsched = &u
				}
				issues := nodeIssues[nodeName]
				if issues == nil {
					issues = []AttentionItem{}
				}
				for _, e := range entries {
					cid := e.ClassID()
					pair := nodeKeyPair{node: nodeName, key: e.ResourceKey}
					alloc := ExactCount(e.Allocatable)
					if node == nil {
						alloc = UnknownCount()
					}
					var req CountFact
					var pCount CountFact
					if podsReadable {
						rc := reqCertainty()
						rv := requestedByNodeKey[pair]
						pv := podsByNodeKey[pair]
						req = CountFact{Value: &rv, Certainty: rc}
						pCount = CountFact{Value: &pv, Certainty: rc}
					} else {
						req = UnknownCount()
						pCount = UnknownCount()
					}
					unitLabel := UnitPlural(e.Unit)
					if e.Unit == UnitGPU && e.Sharing != SharingExclusive {
						unitLabel = "GPU units"
					} else if e.Unit == UnitUnknown && e.ResourceKey != "" {
						unitLabel = e.ResourceKey
					}
					var notAlloc int64
					if node != nil && e.Capacity > e.Allocatable {
						notAlloc = e.Capacity - e.Allocatable
					}
					model.Devices = append(model.Devices, DeviceRow{
						ID:             fmt.Sprintf("%s/%s", nodeName, e.ResourceKey),
						NodeName:       nodeName,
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
						Issues:         issues,
					})
				}
			}
		} else {
			for _, dAgg := range deniedDeviceMap {
				agg := classesByID[dAgg.classID]
				if agg == nil {
					continue
				}
				model.Devices = append(model.Devices, DeviceRow{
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
					Allocatable:    UnknownCount(),
					Requested:      LowerBoundCount(dAgg.req),
					Pods:           LowerBoundCount(dAgg.pods),
					Issues:         []AttentionItem{},
				})
			}
		}

		// Add DRA slice rows (including non-node-local pool slices and per-device
		// node splits) keyed uniquely so multiple slices or per-device node groups
		// never collide. Non-node-local slices leave NodeName empty and populate
		// PoolName instead of synthesizing a fake Node name.
		draSliceNodeCounts := map[string]int{}
		for _, rec := range draRecords {
			k := fmt.Sprintf("%s\x00%s\x00%s", rec.info.Name, rec.entry.Unit, rec.entry.MIGProfile)
			draSliceNodeCounts[k]++
		}
		for _, rec := range draRecords {
			nodeName := rec.info.NodeName
			node := nodeByName[nodeName]
			poolName := ""
			if nodeName == "" {
				poolName = rec.info.PoolName
			}
			var ready *bool
			var unsched *bool
			if node != nil {
				ready = isNodeReady(node)
				u := node.Spec.Unschedulable
				unsched = &u
			}
			issues := nodeIssues[nodeName]
			if issues == nil {
				issues = []AttentionItem{}
			}
			alloc := ExactCount(rec.entry.Allocatable)
			if rec.info.PoolIncomplete {
				// Incomplete DRA pool publication: Kubernetes withholds
				// allocation until every slice in the pool is published.
				alloc = UnknownCount()
			}
			unitLabel := UnitPlural(rec.entry.Unit)
			rowID := fmt.Sprintf("dra/%s", rec.info.Name)
			if rec.entry.Unit == UnitMIGSlice {
				unitLabel = "DRA MIG slices"
				if rec.entry.MIGProfile != "" {
					rowID = fmt.Sprintf("dra-mig/%s/%s", rec.info.Name, rec.entry.MIGProfile)
				} else {
					rowID = fmt.Sprintf("dra-mig/%s", rec.info.Name)
				}
				if rec.unquantified {
					alloc = UnknownCount()
				}
			}
			sliceGroupKey := fmt.Sprintf("%s\x00%s\x00%s", rec.info.Name, rec.entry.Unit, rec.entry.MIGProfile)
			if draSliceNodeCounts[sliceGroupKey] > 1 {
				suffix := nodeName
				if suffix == "" {
					suffix = "pool"
				}
				rowID = fmt.Sprintf("%s/%s", rowID, suffix)
			}
			model.Devices = append(model.Devices, DeviceRow{
				ID:             rowID,
				NodeName:       nodeName,
				PoolName:       poolName,
				NodeAccessible: nodesReadable && node != nil,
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
				NotAllocatable: rec.info.TaintedCount,
				PoolIncomplete: rec.info.PoolIncomplete,
				Unquantified:   rec.unquantified,
				Requested:      UnknownCount(),
				Pods:           UnknownCount(),
				NodeReady:      ready,
				Unschedulable:  unsched,
				Issues:         issues,
			})
		}

		sort.Slice(model.Devices, func(i, j int) bool {
			a, b := model.Devices[i], model.Devices[j]
			aProb := deviceProblemRank(a)
			bProb := deviceProblemRank(b)
			if aProb != bProb {
				return aProb < bProb
			}
			ar, br := factSortValue(a.Requested), factSortValue(b.Requested)
			if ar != br {
				return ar > br
			}
			an, bn := a.NodeName, b.NodeName
			if an == "" {
				an = a.PoolName
			}
			if bn == "" {
				bn = b.PoolName
			}
			if an != bn {
				return an < bn
			}
			if a.ResourceKey != b.ResourceKey {
				return a.ResourceKey < b.ResourceKey
			}
			return a.ID < b.ID
		})
	}

	// 9. Waiting summary: plain count of unbound, non-terminal, non-gated,
	// non-DaemonSet GPU Pods and their neutral */gpu request sum within
	// caller-readable namespaces.
	var pendingFact CountFact
	var pendingReqFact CountFact
	switch in.PodsState {
	case SourceFull:
		if claimsComplete && !hasUnresolvedPendingDRAClaims {
			pendingFact = ExactCount(pendingGPUPodCount)
			pendingReqFact = ExactCount(pendingWholeGPUCount)
		} else {
			pendingFact = LowerBoundCount(pendingGPUPodCount)
			pendingReqFact = LowerBoundCount(pendingWholeGPUCount)
		}
	case SourcePartial:
		pendingFact = LowerBoundCount(pendingGPUPodCount)
		pendingReqFact = LowerBoundCount(pendingWholeGPUCount)
	default:
		pendingFact = UnknownCount()
		pendingReqFact = UnknownCount()
	}
	var kueueFact *CountFact
	if in.KueueWorkloadsState != "" && in.KueueWorkloadsState != SourceNotInstalled {
		var f CountFact
		switch in.KueueWorkloadsState {
		case SourceFull:
			if hasUnresolvedKueueDRAAwaiting {
				f = LowerBoundCount(kueueAwaitingCount)
			} else {
				f = ExactCount(kueueAwaitingCount)
			}
		case SourcePartial:
			f = LowerBoundCount(kueueAwaitingCount)
		default:
			f = UnknownCount()
		}
		kueueFact = &f
	}
	model.Waiting = WaitingSummary{
		UnscheduledGPUPods:     pendingFact,
		UnscheduledGPURequests: pendingReqFact,
		KueueAwaitingWorkloads: kueueFact,
	}

	return model
}

func podSchedulingWaitSince(pod *corev1.Pod) *time.Time {
	if pod == nil || pod.Spec.NodeName != "" {
		return nil
	}
	for _, cond := range pod.Status.Conditions {
		if cond.Type == corev1.PodScheduled && cond.Status == corev1.ConditionFalse && !cond.LastTransitionTime.IsZero() {
			t := cond.LastTransitionTime.Time.UTC()
			return &t
		}
	}
	return nil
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
	if d.NotAllocatable > 0 {
		return 18
	}
	if d.PoolIncomplete {
		return 19
	}
	if d.Unschedulable != nil && *d.Unschedulable {
		return 20
	}
	return 100
}

func severityRank(sev issuesapi.Severity) int {
	switch sev {
	case issuesapi.SeverityCritical:
		return 0
	case issuesapi.SeverityWarning:
		return 1
	default:
		return 2
	}
}

func factSortValue(f CountFact) int64 {
	if f.Value == nil {
		return -1
	}
	return *f.Value
}

// PodGPURequestUnit is the unit-honest classification of one non-DRA GPU
// extended-resource request on a Pod, shared across /gpus/workloads and
// Overview holders so both surfaces agree on whole-GPU vs neutral attribution.
type PodGPURequestUnit struct {
	Unit               Unit
	UnitLabel          string
	Product            string
	Sharing            SharingMode
	SharingFactor      int
	MIGProfile         string
	ConfirmedExclusive bool
}

// FormatShareUnitLabel formats a disambiguated plural label for virtual GPU or
// MIG share units (e.g. "1g.5gb MPS 4× shares", "time-sliced 4× shares").
func FormatShareUnitLabel(migProfile string, sharing SharingMode, factor int) string {
	switch {
	case migProfile != "" && sharing == SharingMPS && factor > 1:
		return fmt.Sprintf("%s MPS %d× shares", migProfile, factor)
	case migProfile != "" && sharing == SharingMPS:
		return migProfile + " MPS shares"
	case migProfile != "" && factor > 1:
		return fmt.Sprintf("%s %d× shares", migProfile, factor)
	case migProfile != "":
		return migProfile + " shares"
	case sharing == SharingMPS && factor > 1:
		return fmt.Sprintf("MPS %d× shares", factor)
	case sharing == SharingMPS:
		return "MPS shares"
	case factor > 1:
		return fmt.Sprintf("time-sliced %d× shares", factor)
	default:
		return "shares"
	}
}

// ClassifyPodGPURequest classifies a single non-DRA extended-resource request
// key on a Pod using the resolved Node AcceleratorClass when available.
// Without a resolved class (unbound Pod or unreadable/missing Node), */gpu and
// unsuffixed MIG keys remain neutral (UnitUnknown with the resource key as
// UnitLabel) because they may map to time-sliced, MPS, or single-mode MIG
// units on the scheduling target.
func ClassifyPodGPURequest(resourceKey string, cls *AcceleratorClass) PodGPURequestUnit {
	if cls != nil {
		res := PodGPURequestUnit{
			Unit:          cls.Unit,
			Product:       cls.Product,
			Sharing:       cls.Sharing,
			SharingFactor: cls.SharingFactor,
			MIGProfile:    cls.MIGProfile,
		}
		switch {
		case cls.Unit == UnitGPU && cls.Sharing == SharingExclusive:
			res.ConfirmedExclusive = true
			if cls.UnitLabel != "" {
				res.UnitLabel = cls.UnitLabel
			} else {
				res.UnitLabel = UnitPlural(UnitGPU)
			}
		case cls.Unit == UnitGPU:
			// Unconfirmed sharing on an observed GPU node (e.g. SharingUnknown)
			// may represent time-sliced or MPS shares rather than exclusive
			// physical cards; keep Unit neutral so it never plots or sums with
			// confirmed exclusive GPUs.
			res.Unit = UnitUnknown
			res.UnitLabel = "GPU units"
		case cls.Unit == UnitMIGSlice:
			if res.MIGProfile == "" {
				res.MIGProfile, _ = ParseMIGProfile(resourceKey)
			}
			if res.MIGProfile != "" {
				res.UnitLabel = res.MIGProfile + " slices"
			} else if cls.UnitLabel != "" {
				res.UnitLabel = cls.UnitLabel
			} else {
				res.UnitLabel = UnitPlural(UnitMIGSlice)
			}
		case cls.Unit == UnitShare:
			if res.MIGProfile == "" {
				res.MIGProfile, _ = ParseMIGProfile(resourceKey)
			}
			res.UnitLabel = FormatShareUnitLabel(res.MIGProfile, res.Sharing, res.SharingFactor)
		default:
			if cls.UnitLabel != "" {
				res.UnitLabel = cls.UnitLabel
			} else {
				res.UnitLabel = UnitPlural(cls.Unit)
			}
		}
		return res
	}

	unit := DefaultUnitForKey(resourceKey)
	if unit == UnitGPU || unit == UnitMIGSlice {
		return PodGPURequestUnit{
			Unit:      UnitUnknown,
			UnitLabel: resourceKey,
			Sharing:   SharingUnknown,
		}
	}
	res := PodGPURequestUnit{
		Unit:      unit,
		UnitLabel: UnitPlural(unit),
		Sharing:   SharingUnknown,
	}
	if unit == UnitShare {
		res.MIGProfile, _ = ParseMIGProfile(resourceKey)
		res.UnitLabel = FormatShareUnitLabel(res.MIGProfile, SharingUnknown, 0)
	}
	return res
}
