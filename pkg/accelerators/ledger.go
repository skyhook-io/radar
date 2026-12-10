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
	MaxNodeUnallocated     int64       `json:"maxNodeUnallocated,omitempty"`
	UnavailableUnallocated int64       `json:"unavailableUnallocated,omitempty"`
	ExcessRequested        *CountFact  `json:"excessRequested,omitempty"`
	NotAllocatable         int64       `json:"notAllocatable,omitempty"`
	TaintedCount           int64       `json:"taintedCount,omitempty"`
	PoolIncomplete         bool        `json:"poolIncomplete,omitempty"`
	PoolDuplicate          bool        `json:"poolDuplicate,omitempty"`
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
// PendingResourceRequest summarizes unscheduled scheduler-resource requests
// grouped by exact Kubernetes resource key (never summing distinct keys like
// nvidia.com/gpu and gpu.intel.com/xe into one count).
type PendingResourceRequest struct {
	ResourceKey string `json:"resourceKey"`
	Quantity    int64  `json:"quantity"`
}

type AttentionItem struct {
	ID                  string                   `json:"id"`
	Severity            issuesapi.Severity       `json:"severity"`
	Reason              string                   `json:"reason"`
	Title               string                   `json:"title"`
	Message             string                   `json:"message,omitempty"`
	Kind                string                   `json:"kind"`
	Group               string                   `json:"group,omitempty"`
	Namespace           string                   `json:"namespace,omitempty"`
	Name                string                   `json:"name"`
	Category            AttentionCategory        `json:"category"`
	AffectedCount       int                      `json:"affectedCount,omitempty"`
	RequestedGPUs       int64                    `json:"requestedGpus,omitempty"`
	PerPodRequestedGPUs int64                    `json:"perPodRequestedGpus,omitempty"`
	RequestedByKey      []PendingResourceRequest `json:"requestedByKey,omitempty"`
	WaitingSince        *time.Time               `json:"waitingSince,omitempty"`
	IssueTarget         *AttentionTarget         `json:"issueTarget,omitempty"`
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
	SliceName      string          `json:"sliceName,omitempty"`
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
	TaintedCount   int64           `json:"taintedCount,omitempty"`
	PoolIncomplete bool            `json:"poolIncomplete,omitempty"`
	PoolDuplicate  bool            `json:"poolDuplicate,omitempty"`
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
	UnscheduledGPUPods       CountFact                `json:"unscheduledGpuPods"`
	UnscheduledGPURequests   CountFact                `json:"unscheduledGpuRequests"`
	UnscheduledRequestsByKey []PendingResourceRequest `json:"unscheduledRequestsByKey,omitempty"`
	KueueAwaitingWorkloads   *CountFact               `json:"kueueAwaitingWorkloads,omitempty"`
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
	SkipAttention       bool             // omit Overview attention folding/sorting when caller does not read model.Attention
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
	// UnresolvedBoundDRAPodNamespaces marks namespaces containing a bound
	// non-terminal Pod whose referenced DRA claim is missing from the cache or
	// lacks status.allocation (excluding positively allocated non-GPU claims),
	// so bound holder rankings report lowerBound instead of claiming exactness.
	UnresolvedBoundDRAPodNamespaces map[string]bool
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
	info         DRASliceInfo
	entry        NodeAcceleratorEntry
	unquantified bool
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
	nodeEntriesByNode map[string][]NodeAcceleratorEntry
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

	requestedByNodeKey              map[nodeKeyPair]int64
	podsByNodeKey                   map[nodeKeyPair]int64
	gpuPodKeys                      map[string]bool
	gpuPodClasses                   map[string]map[string]struct{}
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
		nodeEntriesByNode:     map[string][]NodeAcceleratorEntry{},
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
		entries := ClassifyNode(node)
		if len(entries) == 0 {
			continue
		}
		nodeHasGPU := false
		for _, e := range entries {
			if e.Family == FamilyGPU {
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
						UnitLabel:     UnitPlural(e.Unit),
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
			if phys, exact, provable := NodePhysicalGPUCount(node); provable {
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
	registerDRASlice := func(info DRASliceInfo, unit Unit, unitLabel string, unquantified bool) {
		b.hasGPU = true
		b.addSource(DiscoveryResourceSlices)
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
		poolDuplicate := parsedDRA.DuplicatePools[info.Driver+"\x00"+info.PoolName]
		for _, devName := range info.DeviceNames {
			dk := draDeviceKey{driver: info.Driver, pool: info.PoolName, device: devName}
			if poolDuplicate {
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
		agg.unquantified = agg.unquantified || unquantified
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
			if !unquantified {
				agg.allocTotal += info.DeviceCount
			}
			agg.completeTaintedTotal += info.TaintedCount
		}
		if !b.in.SkipDevices {
			b.draRecords = append(b.draRecords, draSliceRecord{info: info, entry: entry, unquantified: unquantified})
		}
	}
	for _, info := range draSlices {
		registerDRASlice(info, UnitDRADevice, UnitPlural(UnitDRADevice), info.Unquantified)
	}
	for _, info := range draMIGSlices {
		registerDRASlice(info, UnitMIGSlice, "DRA MIG slices", info.Unquantified)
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
		requestsGPU, awaiting, unresolvedDRAAwaiting := kueueWorkloadGPUState(wl)
		if requestsGPU {
			b.hasGPU = true
			b.addSource(DiscoveryKueueWorkloads)
			if awaiting {
				b.kueueAwaitingCount++
			}
		} else if unresolvedDRAAwaiting {
			b.hasUnresolvedKueueDRAAwaiting = true
		}
	}
}

func buildPodInferredEntry(k, product string) (NodeAcceleratorEntry, string) {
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
		reqs := EffectivePodAcceleratorRequests(pod)
		draClaimKeys := PodGPUClaimKeys(pod, b.gpuClaimDrivers)
		if len(reqs) == 0 && len(draClaimKeys) == 0 {
			continue
		}
		podHasGPU := false
		for k := range reqs {
			if IsGPUCountKey(k) {
				b.hasGPU = true
				podHasGPU = true
				b.addSource(DiscoveryPods)
			}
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
				if !IsGPUCountKey(k) || qty <= 0 {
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
				if IsGPUCountKey(k) && b.nodesReadable && !b.gpuNodeNames[pod.Spec.NodeName] {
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
					b.model.NodeClassByKey[pod.Spec.NodeName+"\x00"+k] = cid
					b.addNodeClass(pod.Spec.NodeName, cid)
					b.nodeEntriesByNode[pod.Spec.NodeName] = append(b.nodeEntriesByNode[pod.Spec.NodeName], entry)
					if entry.Family == FamilyGPU && !b.gpuNodeNames[pod.Spec.NodeName] {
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
		b.model.PhysicalInventory.Total = UnknownCount()
	case b.observedGPUNodes == 0 && !b.hasUnmappedDRASupply:
		if b.in.NodesState == SourceFull && draSupplyComplete {
			b.model.PhysicalInventory.Total = ExactCount(0)
		} else {
			b.model.PhysicalInventory.Total = LowerBoundCount(0)
		}
	case b.provableNodes == 0 && !b.hasPartialNodePhysical:
		b.model.PhysicalInventory.Total = UnknownCount()
	case b.unprovableNodes == 0 && !b.hasPartialNodePhysical && !b.hasUnmappedDRASupply && b.in.NodesState == SourceFull && draSupplyComplete:
		b.model.PhysicalInventory.Total = ExactCount(b.provablePhysical)
	default:
		b.model.PhysicalInventory.Total = LowerBoundCount(b.provablePhysical)
	}
}

// 6. Match active Radar Issues to GPU nodes, GPU pods, and resolved root
// GPU workloads using group-qualified subject keys, deduplicating by canonical
// issue ID so multi-pod failures fold 1:1 with /issues.
func (b *workspaceBuilder) foldAttention() {
	nodeIssueSeen := map[string]map[string]struct{}{}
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
		b.classIssueCounts[cid]++
	}
	type attentionGroupMeta struct {
		repPod           string
		titleAgreed      bool
		msgAgreed        bool
		reasonAgreed     bool
		perPodGPUAgreed  bool
		perPodGPUKey     string
		perPodGPUQty     int64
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
					prev.RequestedByKey = mergePendingRequests(prev.RequestedByKey, iss.RequestedByKey)
					prev.RequestedGPUs = singleUnitGPURequestTotal(prev.RequestedByKey)
					if meta.perPodGPUAgreed {
						if iss.WaitingSince == nil || len(iss.RequestedByKey) != 1 ||
							iss.RequestedByKey[0].ResourceKey != meta.perPodGPUKey ||
							iss.RequestedByKey[0].Quantity != meta.perPodGPUQty {
							meta.perPodGPUAgreed = false
						}
					}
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
		perPodAgreed := isPod && iss.WaitingSince != nil && len(iss.RequestedByKey) == 1 && iss.RequestedByKey[0].Quantity > 0
		perPodKey := ""
		var perPodQty int64
		if perPodAgreed {
			perPodKey = iss.RequestedByKey[0].ResourceKey
			perPodQty = iss.RequestedByKey[0].Quantity
		}
		matchedByID[key] = iss
		matchedMetaByID[key] = &attentionGroupMeta{
			repPod:           repPod,
			titleAgreed:      true,
			msgAgreed:        true,
			reasonAgreed:     true,
			perPodGPUAgreed:  perPodAgreed,
			perPodGPUKey:     perPodKey,
			perPodGPUQty:     perPodQty,
			sourceNamespaces: sourceNamespaces,
		}
		matchedPodsByID[key] = seenPods
		matchedOrder = append(matchedOrder, key)
	}
	for _, inp := range b.in.Issues {
		iss := inp.Item
		dedupKey := AttentionDedupKey(iss)
		rowKey := attentionRowKey(inp)
		subKey := SubjectKey(iss.Group, iss.Kind, iss.Namespace, iss.Name)
		if iss.Group == "" && iss.Kind == "Node" && iss.Namespace == "" && (b.gpuNodeNames[iss.Name] || b.attentionGPUNodeNames[iss.Name]) {
			iss.Category = AttentionDevice
			inp.Item = iss
			for cid := range b.nodeClassSets[iss.Name] {
				countClassIssue(cid, rowKey)
			}
			if nodeIssueSeen[iss.Name] == nil {
				nodeIssueSeen[iss.Name] = map[string]struct{}{}
			}
			if _, dup := nodeIssueSeen[iss.Name][dedupKey]; !dup {
				nodeIssueSeen[iss.Name][dedupKey] = struct{}{}
				b.nodeIssues[iss.Name] = append(b.nodeIssues[iss.Name], iss)
			}
			recordMatched(inp)
		} else if iss.Group == "" && iss.Kind == "Pod" && b.gpuPodKeys[subKey] {
			iss.Category = AttentionWorkload
			for cid := range b.gpuPodClasses[subKey] {
				countClassIssue(cid, rowKey)
			}
			if meta, ok := b.gpuPodPending[subKey]; ok {
				iss.WaitingSince = meta.waitingSince
				iss.RequestedByKey = sortedPendingRequests(meta.reqsByKey)
				iss.RequestedGPUs = singleUnitGPURequestTotal(iss.RequestedByKey)
			}
			inp.Item = iss
			recordMatched(inp)
		} else if b.in.WorkloadSubjects[subKey] {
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
			if meta.perPodGPUAgreed && meta.perPodGPUQty > 0 {
				iss.PerPodRequestedGPUs = meta.perPodGPUQty
			}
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
			b.model.DeviceAttentionCount++
		} else {
			b.model.WorkloadAttentionCount++
			if meta != nil && len(meta.sourceNamespaces) > 0 {
				for ns := range meta.sourceNamespaces {
					b.model.WorkloadAttentionKeysByNS[ns] = append(b.model.WorkloadAttentionKeysByNS[ns], key)
				}
			} else if iss.Namespace != "" {
				b.model.WorkloadAttentionKeysByNS[iss.Namespace] = append(b.model.WorkloadAttentionKeysByNS[iss.Namespace], key)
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
	b.model.AttentionTotal = len(matchedAttention)
	attentionCap := b.in.AttentionLimit
	if attentionCap <= 0 {
		attentionCap = 5
	}
	if len(matchedAttention) > attentionCap {
		b.model.Attention = matchedAttention[:attentionCap]
	} else {
		b.model.Attention = matchedAttention
	}
	b.model.AttentionLowerBound = b.in.NodesState != SourceFull || b.in.PodsState != SourceFull || !b.claimsComplete || !b.slicesComplete || b.draIncomplete || b.hasUnresolvedAttentionDRAClaims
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

func (b *workspaceBuilder) reqCertainty() Certainty {
	switch b.in.PodsState {
	case SourceFull:
		if b.in.NodesState == SourceFull {
			return CertaintyExact
		}
		return CertaintyLowerBound
	case SourcePartial:
		return CertaintyLowerBound
	default:
		return CertaintyUnknown
	}
}

func (b *workspaceBuilder) nodeCertainty() Certainty {
	if b.in.NodesState == SourceFull {
		return CertaintyExact
	}
	if b.in.NodesState == SourcePartial {
		return CertaintyLowerBound
	}
	return CertaintyUnknown
}

func (b *workspaceBuilder) draCertainty(incomplete bool) Certainty {
	if b.in.ResourceSlicesState == SourceFull && !incomplete {
		return CertaintyExact
	}
	if b.in.ResourceSlicesState == SourceFull || b.in.ResourceSlicesState == SourcePartial || b.in.ResourceSlicesState == SourceSyncing {
		return CertaintyLowerBound
	}
	return CertaintyUnknown
}

// 7. Finalize AcceleratorClass ledger rows with honest per-source certainty.
func (b *workspaceBuilder) finalizeClasses() {
	for _, agg := range b.classesByID {
		c := agg.class
		nCount := int64(len(agg.nodeNames))
		if c.Sharing == SharingDRA {
			poolWithheld := agg.hasIncompletePool || agg.hasDuplicatePool
			dc := b.draCertainty(poolWithheld)
			c.PoolIncomplete = agg.hasIncompletePool
			c.PoolDuplicate = agg.hasDuplicatePool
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
					if nodeCertainty == CertaintyExact && nCount == 1 && b.nodesReadable {
						for name := range agg.nodeNames {
							if b.nodeByName[name] != nil {
								c.SingleNodeName = name
							}
						}
					}
				} else {
					c.Nodes = UnknownCount()
				}
				if agg.unquantified || (poolWithheld && !agg.hasCompletePool) {
					c.Allocatable = UnknownCount()
				} else {
					alloc := agg.allocTotal
					c.Allocatable = CountFact{Value: &alloc, Certainty: dc}
				}
			}
			c.Requested = UnknownCount()
			c.Unallocated = UnknownCount()
			if agg.hasCompletePool {
				if agg.completeTaintedTotal > 0 {
					c.TaintedCount = agg.completeTaintedTotal
				}
			} else if agg.publishingTaintedTotal > 0 {
				c.TaintedCount = agg.publishingTaintedTotal
			}
		} else if b.nodesReadable {
			nc := b.nodeCertainty()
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
					if b.nodeByName[name] != nil {
						c.SingleNodeName = name
					}
				}
			}
			if b.podsReadable {
				req := agg.reqTotal
				rc := b.reqCertainty()
				c.Requested = CountFact{Value: &req, Certainty: rc}
				if agg.hasObservedNode && nc == CertaintyExact && rc == CertaintyExact {
					unalloc := agg.unallocatedTotal
					c.Unallocated = ExactCount(unalloc)
					if agg.unavailableUnallocatedTotal > 0 {
						c.UnavailableUnallocated = agg.unavailableUnallocatedTotal
					}
					// Report MaxNodeUnallocated only when unallocated capacity is
					// genuinely fragmented across multiple nodes (more free total
					// than fits on any single node AND no schedulable node has a
					// full node free, avoiding noise on idle multi-node classes).
					if c.Unit == UnitGPU && nCount > 1 && agg.maxNodeUnallocated > 0 &&
						agg.maxNodeUnallocated < unalloc && agg.maxNodeUnallocated < agg.maxNodeAllocatable {
						c.MaxNodeUnallocated = agg.maxNodeUnallocated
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
			if agg.notAllocTotal > 0 {
				c.NotAllocatable = agg.notAllocTotal
			}
		} else {
			if nCount > 0 {
				c.Nodes = LowerBoundCount(nCount)
			} else {
				c.Nodes = UnknownCount()
			}
			c.Allocatable = UnknownCount()
			c.Unallocated = UnknownCount()
			if b.podsReadable && nCount > 0 {
				req := agg.reqTotal
				c.Requested = CountFact{Value: &req, Certainty: CertaintyLowerBound}
			} else {
				c.Requested = UnknownCount()
			}
		}
		c.AttentionCount = b.classIssueCounts[c.ID]
		b.model.Classes = append(b.model.Classes, c)
	}

	sort.Slice(b.model.Classes, func(i, j int) bool {
		a, bClass := b.model.Classes[i], b.model.Classes[j]
		if a.Family != bClass.Family {
			return a.Family == FamilyGPU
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
			if node != nil {
				ready = isNodeReady(node)
				u := node.Spec.Unschedulable
				unsched = &u
			}
			issues := b.nodeIssues[nodeName]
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
				if b.podsReadable {
					rc := b.reqCertainty()
					rv := b.requestedByNodeKey[pair]
					pv := b.podsByNodeKey[pair]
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
				b.model.Devices = append(b.model.Devices, DeviceRow{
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
				Allocatable:    UnknownCount(),
				Requested:      LowerBoundCount(dAgg.req),
				Pods:           LowerBoundCount(dAgg.pods),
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
		if node != nil {
			ready = isNodeReady(node)
			u := node.Spec.Unschedulable
			unsched = &u
		}
		issues := b.nodeIssues[nodeName]
		if issues == nil {
			issues = []AttentionItem{}
		}
		alloc := ExactCount(rec.entry.Allocatable)
		if rec.info.PoolIncomplete || rec.info.PoolDuplicate || rec.unquantified {
			// Incomplete or duplicate DRA pool, or overlapping dynamic
			// partition placements: Kubernetes withholds or cannot fix
			// allocatable device totals.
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
			Unquantified:   rec.unquantified,
			Requested:      UnknownCount(),
			Pods:           UnknownCount(),
			NodeReady:      ready,
			Unschedulable:  unsched,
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

// 9. Waiting summary: plain count of unbound, non-terminal, non-gated,
// non-DaemonSet GPU Pods and their neutral */gpu request sum within
// caller-readable namespaces.
func (b *workspaceBuilder) buildWaitingSummary() {
	var pendingFact CountFact
	var pendingReqFact CountFact
	pendingReqs := sortedPendingRequests(b.pendingReqsByKey)
	scalarPendingReqs, multiUnitGPUKeys := unitGPURequestSummary(pendingReqs)
	switch b.in.PodsState {
	case SourceFull:
		if b.claimsComplete && !b.hasUnresolvedPendingDRAClaims {
			pendingFact = ExactCount(b.pendingGPUPodCount)
			if multiUnitGPUKeys {
				pendingReqFact = UnknownCount()
			} else {
				pendingReqFact = ExactCount(scalarPendingReqs)
			}
		} else {
			pendingFact = LowerBoundCount(b.pendingGPUPodCount)
			if multiUnitGPUKeys {
				pendingReqFact = UnknownCount()
			} else {
				pendingReqFact = LowerBoundCount(scalarPendingReqs)
			}
		}
	case SourcePartial:
		pendingFact = LowerBoundCount(b.pendingGPUPodCount)
		if multiUnitGPUKeys {
			pendingReqFact = UnknownCount()
		} else {
			pendingReqFact = LowerBoundCount(scalarPendingReqs)
		}
	default:
		pendingFact = UnknownCount()
		pendingReqFact = UnknownCount()
	}
	var kueueFact *CountFact
	if b.in.KueueWorkloadsState != "" && b.in.KueueWorkloadsState != SourceNotInstalled {
		var f CountFact
		switch b.in.KueueWorkloadsState {
		case SourceFull:
			if b.hasUnresolvedKueueDRAAwaiting {
				f = LowerBoundCount(b.kueueAwaitingCount)
			} else {
				f = ExactCount(b.kueueAwaitingCount)
			}
		case SourcePartial:
			f = LowerBoundCount(b.kueueAwaitingCount)
		default:
			f = UnknownCount()
		}
		kueueFact = &f
	}
	b.model.Waiting = WaitingSummary{
		UnscheduledGPUPods:       pendingFact,
		UnscheduledGPURequests:   pendingReqFact,
		UnscheduledRequestsByKey: pendingReqs,
		KueueAwaitingWorkloads:   kueueFact,
	}
}

func sortedPendingRequests(byKey map[string]int64) []PendingResourceRequest {
	if len(byKey) == 0 {
		return nil
	}
	out := make([]PendingResourceRequest, 0, len(byKey))
	for k, qty := range byKey {
		if qty > 0 {
			out = append(out, PendingResourceRequest{ResourceKey: k, Quantity: qty})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Quantity != out[j].Quantity {
			return out[i].Quantity > out[j].Quantity
		}
		return out[i].ResourceKey < out[j].ResourceKey
	})
	return out
}

func mergePendingRequests(a, b []PendingResourceRequest) []PendingResourceRequest {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	byKey := make(map[string]int64, len(a)+len(b))
	for _, r := range a {
		byKey[r.ResourceKey] += r.Quantity
	}
	for _, r := range b {
		byKey[r.ResourceKey] += r.Quantity
	}
	return sortedPendingRequests(byKey)
}

// unitGPURequestSummary returns (total, multipleDistinctUnitGPUKeys). When more
// than one distinct UnitGPU scheduler resource key is present (e.g. nvidia.com/gpu
// and gpu.intel.com/xe), total is 0 and multi is true so callers never combine
// incompatible scheduler keys into one scalar.
func unitGPURequestSummary(reqs []PendingResourceRequest) (total int64, multi bool) {
	unitGPUKeys := 0
	for _, r := range reqs {
		if DefaultUnitForKey(r.ResourceKey) == UnitGPU && r.Quantity > 0 {
			total += r.Quantity
			unitGPUKeys++
		}
	}
	if unitGPUKeys > 1 {
		return 0, true
	}
	return total, false
}

func singleUnitGPURequestTotal(reqs []PendingResourceRequest) int64 {
	total, _ := unitGPURequestSummary(reqs)
	return total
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
	case sharing == SharingTimeSliced && factor > 1:
		return fmt.Sprintf("time-sliced %d× shares", factor)
	case factor > 1:
		return fmt.Sprintf("%d× shares", factor)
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
