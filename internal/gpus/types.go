package gpus

import (
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/accelerators"
	"github.com/skyhook-io/radar/pkg/health"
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

// DiscoverySource names one positive GPU evidence source observed by the caller.
type DiscoverySource string

const (
	DiscoveryNodes          DiscoverySource = "nodes"
	DiscoveryPods           DiscoverySource = "pods"
	DiscoveryKueueWorkloads DiscoverySource = "kueueWorkloads"
	DiscoveryResourceSlices DiscoverySource = "resourceSlices"
	DiscoveryResourceClaims DiscoverySource = "resourceClaims"
)

// GPUPresence is the single Radar-owned GPU discovery presence state shared by
// GET /api/gpus/workspace?view=sidebar and GET /api/gpus/fleet-summary.
type GPUPresence string

const (
	// GPUPresencePositive means at least one positive GPU evidence source
	// (Nodes, Pods, populated DRA ResourceSlices, allocated DRA ResourceClaims,
	// or active Kueue Workloads) was observed within the caller's access scope.
	GPUPresencePositive GPUPresence = "positive"
	// GPUPresenceCheckedEmpty means zero positive GPU evidence was observed AND
	// all 5 evidence kinds were completely checked (Nodes and Pods full; optional
	// DRA ResourceSlices, DRA ResourceClaims, and Kueue Workloads full or
	// notInstalled) with no incomplete DRA pool.
	GPUPresenceCheckedEmpty GPUPresence = "checked_empty"
	// GPUPresenceUnchecked means zero positive GPU evidence was observed, but at
	// least one evidence kind was denied, partial, syncing, uncached, error, or
	// had an incomplete DRA pool publication.
	GPUPresenceUnchecked GPUPresence = "unchecked"
)

// AttentionCategory classifies a GPU attention item by subject scope.
type AttentionCategory string

const (
	AttentionDevice   AttentionCategory = "device"
	AttentionWorkload AttentionCategory = "workload"
)

// PhysicalGPUInventory is the cluster-wide physical GPU summary computed once
// per identified GPU Node independently of class rows, so MIG slices or virtual
// shares are never double-counted as physical cards.
//
// ProvableNodes and ObservedGPUNodes are omitted when Node inventory is
// unreadable (e.g. list nodes denied), preventing unknown node counts from
// serializing as zero.
type PhysicalGPUInventory struct {
	Total            accelerators.CountFact `json:"total"`
	ProvableNodes    *int                   `json:"provableNodes,omitempty"`
	ObservedGPUNodes *int                   `json:"observedGpuNodes,omitempty"`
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
	ID                     string                   `json:"id"`
	Family                 accelerators.Family      `json:"family"`
	Vendor                 string                   `json:"vendor"`
	Product                string                   `json:"product"`
	Sharing                accelerators.SharingMode `json:"sharing"`
	SharingFactor          int                      `json:"sharingFactor,omitempty"`
	MIGProfile             string                   `json:"migProfile,omitempty"`
	ResourceKey            string                   `json:"resourceKey"`
	Unit                   accelerators.Unit        `json:"unit"`
	UnitLabel              string                   `json:"unitLabel"` // plural display noun for Unit
	Nodes                  accelerators.CountFact   `json:"nodes"`
	SingleNodeName         string                   `json:"singleNodeName,omitempty"`
	Allocatable            accelerators.CountFact   `json:"allocatable"`
	Requested              accelerators.CountFact   `json:"requested"`
	Unallocated            accelerators.CountFact   `json:"unallocated"`
	MaxNodeUnallocated     int64                    `json:"maxNodeUnallocated,omitempty"`
	UnavailableUnallocated int64                    `json:"unavailableUnallocated,omitempty"`
	ExcessRequested        *accelerators.CountFact  `json:"excessRequested,omitempty"`
	NotAllocatable         int64                    `json:"notAllocatable,omitempty"`
	TaintedCount           int64                    `json:"taintedCount,omitempty"`
	PoolIncomplete         bool                     `json:"poolIncomplete,omitempty"`
	PoolDuplicate          bool                     `json:"poolDuplicate,omitempty"`
	Unquantified           bool                     `json:"unquantified,omitempty"`
	AttentionCount         int                      `json:"attentionCount"`
}

// AttentionTarget identifies the Kubernetes resource to pass to /issues when
// the displayed controller root differs from the Radar Issue's own subject/owner.
type AttentionTarget struct {
	Kind      string `json:"kind"`
	Group     string `json:"group,omitempty"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
}

// PendingResourceRequest summarizes unscheduled scheduler-resource requests
// grouped by exact Kubernetes resource key (never summing distinct keys like
// nvidia.com/gpu and gpu.intel.com/xe into one count).
type PendingResourceRequest struct {
	ResourceKey string `json:"resourceKey"`
	Quantity    int64  `json:"quantity"`
}

// AttentionItem is a slim projection of a GPU-related Radar Issue.
// The Overview response groups sibling Pod issues sharing a canonical Radar
// Issue ID within the same caller-authorized owner (aggregating affected Pod
// count, requested GPU demand, and earliest PodScheduled=False wait time, and
// promoting the display/inspect subject to the permission-filtered Owner when
// set) before capping at 5 items.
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
	PerPodRequestedGPUs int64                    `json:"perPodRequestedGpus,omitempty"`
	RequestedByKey      []PendingResourceRequest `json:"requestedByKey,omitempty"`
	WaitingSince        *time.Time               `json:"waitingSince,omitempty"`
	IssueTarget         *AttentionTarget         `json:"issueTarget,omitempty"`
	// MoreFaults and AffectedPods are set only on a Node's accelerator fault
	// row: its other accelerator faults, and the caller-visible Pods on the
	// Node whose kubelet reports an unhealthy device. Sharing the Node is all
	// that links them; the device may differ from the faulted one.
	MoreFaults   []AttentionFault       `json:"moreFaults,omitempty"`
	AffectedPods []AttentionAffectedPod `json:"affectedPods,omitempty"`
}

// AttentionFault is a further fault folded into its Node's attention row.
type AttentionFault struct {
	ID       string             `json:"id"`
	Severity issuesapi.Severity `json:"severity"`
	Reason   string             `json:"reason"`
	Title    string             `json:"title"`
}

// AttentionAffectedPod is a Pod whose device issue is folded into its Node's
// attention row. Workload is its caller-authorized controller root, if any.
type AttentionAffectedPod struct {
	Namespace string           `json:"namespace"`
	Name      string           `json:"name"`
	Message   string           `json:"message,omitempty"`
	Workload  *AttentionTarget `json:"workload,omitempty"`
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
	// AcceleratorNodeFault marks a health monitor's accelerator fault on a Node;
	// UnhealthyDevice marks a Pod's kubelet-reported unhealthy device.
	AcceleratorNodeFault bool
	UnhealthyDevice      bool
}

// AttentionDedupKey returns the canonical deduplication key for an
// AttentionItem across workspace overview, class counters, and workload rows.
func AttentionDedupKey(item AttentionItem) string {
	if item.ID != "" {
		return item.ID
	}
	return SubjectKey(item.Group, item.Kind, item.Namespace, item.Name) + "\x00" + item.Reason
}

// NodePending is the Nodes list's status for a node that waits for its repair
// system to replace or reboot it.
type NodePending struct {
	Label string       `json:"label"`
	Level health.Level `json:"level"`
}

// DeviceRow is one node/resource-key or DRA ResourceSlice accelerator entry
// for /gpus/devices. For non-node-local DRA pool slices, NodeName is empty and
// PoolName identifies the DRA pool. NodeReady, Unschedulable and NodePending
// are omitted when Node metadata is unavailable. NodeUID is set only when the
// Node itself was read, so a client can bind an action to the Node it saw.
type DeviceRow struct {
	ID             string                   `json:"id"`
	NodeName       string                   `json:"nodeName"`
	NodeUID        string                   `json:"nodeUid,omitempty"`
	PoolName       string                   `json:"poolName,omitempty"`
	SliceName      string                   `json:"sliceName,omitempty"`
	NodeAccessible bool                     `json:"nodeAccessible"`
	ClassID        string                   `json:"classId"`
	Family         accelerators.Family      `json:"family"`
	Vendor         string                   `json:"vendor"`
	Product        string                   `json:"product"`
	Sharing        accelerators.SharingMode `json:"sharing"`
	SharingFactor  int                      `json:"sharingFactor,omitempty"`
	MIGProfile     string                   `json:"migProfile,omitempty"`
	ResourceKey    string                   `json:"resourceKey"`
	Unit           accelerators.Unit        `json:"unit"`
	UnitLabel      string                   `json:"unitLabel"` // plural display noun for Unit
	Allocatable    accelerators.CountFact   `json:"allocatable"`
	NotAllocatable int64                    `json:"notAllocatable,omitempty"`
	TaintedCount   int64                    `json:"taintedCount,omitempty"`
	PoolIncomplete bool                     `json:"poolIncomplete,omitempty"`
	PoolDuplicate  bool                     `json:"poolDuplicate,omitempty"`
	Unquantified   bool                     `json:"unquantified,omitempty"`
	Requested      accelerators.CountFact   `json:"requested"`
	Pods           accelerators.CountFact   `json:"pods"`
	NodeReady      *bool                    `json:"nodeReady,omitempty"`
	Unschedulable  *bool                    `json:"unschedulable,omitempty"`
	NodePending    *NodePending             `json:"nodePending,omitempty"`
	Issues         []AttentionItem          `json:"issues"`
}

// WaitingSummary carries the plain count of unbound, non-terminal, non-gated,
// non-DaemonSet GPU Pods and their scheduling-effective requests grouped by
// exact Kubernetes resource key within caller-readable namespaces, plus a terse
// count of GPU Kueue Workloads awaiting admission (never summed into Pod demand
// and never duplicating Capacity's Kueue reason tables or Karpenter
// provisioning bars).
type WaitingSummary struct {
	UnscheduledGPUPods       accelerators.CountFact   `json:"unscheduledGpuPods"`
	UnscheduledRequestsByKey []PendingResourceRequest `json:"unscheduledRequestsByKey,omitempty"`
	KueueAwaitingWorkloads   *accelerators.CountFact  `json:"kueueAwaitingWorkloads,omitempty"`
}

// WorkspaceInput holds all caller-authorized observations for BuildWorkspace.
type WorkspaceInput struct {
	Nodes                []*corev1.Node
	NodesState           SourceState
	Pods                 []*corev1.Pod // Cluster-wide readable pods (independent of namespace picker)
	PodsState            SourceState
	KueueWorkloads       []*unstructured.Unstructured
	KueueWorkloadsState  SourceState
	ResourceSlices       []*unstructured.Unstructured
	ResourceSlicesState  SourceState
	ParsedDRA            *DRAInventory // optional pre-parsed DRA inventory from ParseDRASlices(ResourceSlices)
	IncludeIncompleteDRA bool          // only used by HasGPUEvidence: treat incomplete DRA pool publication as positive discovery (for sidebar visibility)
	ResourceClaims       []*unstructured.Unstructured
	ResourceClaimsState  SourceState
	Issues               []AttentionInput // Caller-visible active Radar Issues
	WorkloadSubjects     map[string]bool  // optional SubjectKey set for root workload issues
	SkipDevices          bool             // omit DeviceRow materialization/sorting when caller does not read model.Devices
	SkipAttention        bool             // omit Overview attention folding/sorting when caller does not read model.Attention
	AttentionLimit       int              // max folded Attention items returned (<= 0 defaults to 5)
}

// WorkspaceModel is the pure computed read model shared by /api/gpus/workspace
// and /api/gpus/devices.
type WorkspaceModel struct {
	Discovered             bool
	Presence               GPUPresence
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
	// HasUnresolvedKueueDRADemand is true when any readable active (non-finished)
	// Kueue Workload carries an unresolved DRA DeviceClass key or PodSet
	// resourceClaims reference whose GPU backing cannot yet be proven or excluded.
	HasUnresolvedKueueDRADemand bool
}

// PodGPURequestUnit is the unit-honest classification of one non-DRA GPU
// extended-resource request on a Pod, shared across /gpus/workloads and
// Overview holders so both surfaces agree on whole-GPU vs neutral attribution.
type PodGPURequestUnit struct {
	Unit               accelerators.Unit
	UnitLabel          string
	Product            string
	Sharing            accelerators.SharingMode
	SharingFactor      int
	MIGProfile         string
	ConfirmedExclusive bool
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
			if accelerators.IsGPUCountKey(string(name)) && qty.Value() > 0 {
				return true
			}
		}
		for name, qty := range node.Status.Capacity {
			if accelerators.IsGPUCountKey(string(name)) && qty.Value() > 0 {
				return true
			}
		}
	}
	for _, pod := range in.Pods {
		if pod == nil || isTerminalPod(pod) {
			continue
		}
		for k := range accelerators.EffectivePodAcceleratorRequests(pod) {
			if accelerators.IsGPUCountKey(k) {
				return true
			}
		}
		if accelerators.HasFractionalGPURequest(pod) {
			return true
		}
	}
	for _, wl := range in.KueueWorkloads {
		if KueueWorkloadRequestsGPU(wl) {
			return true
		}
	}
	if in.ParsedDRA != nil {
		if in.ParsedDRA.HasSlices() || (in.IncludeIncompleteDRA && in.ParsedDRA.Incomplete) {
			return true
		}
	} else if len(in.ResourceSlices) > 0 {
		parsed := ParseDRASlices(in.ResourceSlices)
		if parsed.HasSlices() || (in.IncludeIncompleteDRA && parsed.Incomplete) {
			return true
		}
	}
	for _, claim := range in.ResourceClaims {
		if IsGPUResourceClaim(claim) {
			return true
		}
	}
	return false
}

// ComputePresence returns the single Radar-owned GPUPresence state for in:
//   - "positive" when strict GPU evidence exists across Nodes, Pods, populated
//     DRA ResourceSlices, allocated DRA ResourceClaims, or active Kueue Workloads
//     (never promoting an incomplete-only DRA pool with zero devices to positive).
//   - "checked_empty" when no positive GPU evidence exists AND all 5 evidence
//     kinds were completely checked (Nodes/Pods full; optional DRA ResourceSlices,
//     DRA ResourceClaims, and Kueue Workloads full or notInstalled) with no
//     incomplete DRA pool and no unresolved DRA Pod or Kueue Workload demand.
//   - "unchecked" otherwise.
func ComputePresence(in WorkspaceInput) GPUPresence {
	strictIn := in
	strictIn.IncludeIncompleteDRA = false
	if HasGPUEvidence(strictIn) {
		return GPUPresencePositive
	}
	draIncomplete := false
	if in.ParsedDRA != nil {
		draIncomplete = in.ParsedDRA.Incomplete
	} else if len(in.ResourceSlices) > 0 {
		draIncomplete = ParseDRASlices(in.ResourceSlices).Incomplete
	}
	return presenceFromCoverage(
		false,
		in.NodesState,
		in.PodsState,
		in.ResourceSlicesState,
		in.ResourceClaimsState,
		in.KueueWorkloadsState,
		draIncomplete || hasUnresolvedDRADemand(in),
	)
}

func hasUnresolvedDRADemand(in WorkspaceInput) bool {
	// Invoked only when HasGPUEvidence is false, so no allocated GPU claims or
	// GPU-requesting Kueue Workloads are present.
	allocatedNonGPU := make(map[string]bool, len(in.ResourceClaims))
	for _, claim := range in.ResourceClaims {
		if claim != nil && draClaimAllocatedNonGPU(claim) {
			allocatedNonGPU[claim.GetNamespace()+"/"+claim.GetName()] = true
		}
	}
	for _, pod := range in.Pods {
		if pod == nil || isTerminalPod(pod) {
			continue
		}
		if podHasUnresolvedDRAClaim(pod, allocatedNonGPU, nil) ||
			podHasUnresolvedDeviceClassKey(pod, allocatedNonGPU, nil) {
			return true
		}
	}
	for _, wl := range in.KueueWorkloads {
		if _, _, unresolvedDRA := kueueWorkloadGPUState(wl); unresolvedDRA {
			return true
		}
	}
	return false
}

func presenceFromCoverage(discovered bool, nodesState, podsState, slicesState, claimsState, kueueState SourceState, draUnresolved bool) GPUPresence {
	if discovered {
		return GPUPresencePositive
	}
	if nodesState != SourceFull || podsState != SourceFull {
		return GPUPresenceUnchecked
	}
	if !optionalSourceChecked(slicesState) ||
		!optionalSourceChecked(claimsState) ||
		!optionalSourceChecked(kueueState) {
		return GPUPresenceUnchecked
	}
	if draUnresolved {
		return GPUPresenceUnchecked
	}
	return GPUPresenceCheckedEmpty
}

func optionalSourceChecked(state SourceState) bool {
	return state == SourceFull || state == SourceNotInstalled
}
