package server

import (
	"context"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/internal/gpus"
	"github.com/skyhook-io/radar/internal/integration"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/pkg/accelerators"
	"github.com/skyhook-io/radar/pkg/k8score"
)

const (
	gpusDefaultPageLimit  = 50
	gpusMaxPageLimit      = 200
	gpusOverviewTopHolder = 8
)

var (
	gpusKueueWorkloadKind = integration.WorkspaceKind{Key: "kueueWorkloads", Group: "kueue.x-k8s.io", Kind: "Workload", Resource: "workloads"}
	gpusDRAResourceSlice  = integration.WorkspaceKind{Key: "resourceSlices", Group: "resource.k8s.io", Kind: "ResourceSlice", Resource: "resourceslices", ClusterScoped: true}
	gpusDRAResourceClaim  = integration.WorkspaceKind{Key: "resourceClaims", Group: "resource.k8s.io", Kind: "ResourceClaim", Resource: "resourceclaims"}
)

// GPUWorkloadsScopeSummary summarizes GPU workload visibility in the selected
// Namespace Picker view within caller-readable namespaces.
type GPUWorkloadsScopeSummary struct {
	Total              int      `json:"total"`
	AttentionCount     int      `json:"attentionCount"`
	LowerBound         bool     `json:"lowerBound"`
	SelectedNamespaces []string `json:"selectedNamespaces"`
}

// GPUWorkspaceSidebarResponse is GET /api/gpus/workspace?view=sidebar:
// a minimal discovery-only check for PrimaryNavRail visibility with early
// positive exit and without issue composition, ownership walks, or telemetry.
type GPUWorkspaceSidebarResponse struct {
	Context    string           `json:"context"`
	Discovered bool             `json:"discovered"`
	Presence   gpus.GPUPresence `json:"presence"`
}

// GPUPrometheusStatus carries the coarse Prometheus backend connectivity check
// surfaced on /gpus Overview ("connected", "configured_failed", "absent", or
// "unknown" when discovery is still in progress or timed out). Distinct from
// curated /api/prometheus/gpu/* DCGM telemetry status.
type GPUPrometheusStatus struct {
	State  string `json:"state"`
	Detail string `json:"detail"`
}

// GPUHolderUnit is one non-whole-GPU accelerator holding quantity (MIG slices,
// virtual shares, vGPUs, DRA claims, or neutral units when Node metadata is
// unavailable). Structured on the wire so UI, Hub, and MCP format cleanly.
type GPUHolderUnit struct {
	Unit      accelerators.Unit `json:"unit"`
	UnitLabel string            `json:"unitLabel"`
	Quantity  int64             `json:"quantity"`
}

// GPUHolderRow is one bound GPU consumer ranked for the /gpus Overview
// "Who holds GPUs" panel. Only bound, non-terminal Pods contribute — pending
// unscheduled demand is never mixed into current holders. GPUs counts ONLY
// node-resolved confirmed-exclusive whole GPUs; unconfirmed GPU units, MIG
// slices, virtual shares, DRA claims, and node-denied requests stay in
// OtherUnits so incompatible units never share a bar scale or rank against
// exclusive physical cards. Product is set only when every bound exclusive GPU
// holding in the row resolves to the same known product; otherwise omitted.
type GPUHolderRow struct {
	Ref          GPUWorkloadRef  `json:"ref"`
	Pods         int             `json:"pods"`
	GPUs         int64           `json:"gpus"`
	Product      string          `json:"product,omitempty"`
	OtherUnits   []GPUHolderUnit `json:"otherUnits,omitempty"`
	RunningSince *time.Time      `json:"runningSince,omitempty"`
}

// GPUNamespaceHolderRow aggregates bound GPU consumers by namespace for the
// /gpus Overview "Who holds GPUs" Namespace toggle.
type GPUNamespaceHolderRow struct {
	Namespace    string          `json:"namespace"`
	Workloads    int             `json:"workloads"`
	Pods         int             `json:"pods"`
	GPUs         int64           `json:"gpus"`
	Product      string          `json:"product,omitempty"`
	OtherUnits   []GPUHolderUnit `json:"otherUnits,omitempty"`
	RunningSince *time.Time      `json:"runningSince,omitempty"`
}

// GPUOverviewHolders carries bounded top-8 server-side holder rankings for the
// /gpus Overview. Omitted when Discovered is false.
type GPUOverviewHolders struct {
	ByWorkload                    []GPUHolderRow          `json:"byWorkload"`
	TotalWorkloads                int                     `json:"totalWorkloads"`
	ByNamespace                   []GPUNamespaceHolderRow `json:"byNamespace"`
	TotalNamespaces               int                     `json:"totalNamespaces"`
	LowerBound                    bool                    `json:"lowerBound"`
	WorkloadMixedUnitFallback     bool                    `json:"workloadMixedUnitFallback,omitempty"`
	NamespaceMixedUnitFallback    bool                    `json:"namespaceMixedUnitFallback,omitempty"`
	OmittedNonExclusiveWorkloads  int                     `json:"omittedNonExclusiveWorkloads,omitempty"`
	OmittedNonExclusiveNamespaces int                     `json:"omittedNonExclusiveNamespaces,omitempty"`
}

// GPUWorkspaceResponse is GET /api/gpus/workspace.
// Discovery, physical inventory, and accelerator classes are ALWAYS computed
// cluster-wide within the caller's RBAC and Radar's --namespace-scope pin,
// independent of the Namespace Picker (?namespaces=).
// Prometheus, WorkloadsInScope, and Holders are omitted when Discovered is false.
type GPUWorkspaceResponse struct {
	Context                  string                              `json:"context"`
	GeneratedAt              time.Time                           `json:"generatedAt"`
	Discovered               bool                                `json:"discovered"`
	DiscoverySources         []gpus.DiscoverySource              `json:"discoverySources"`
	ForcedNamespace          string                              `json:"forcedNamespace,omitempty"`
	Coverage                 map[string]integration.KindCoverage `json:"coverage"`
	PhysicalInventory        gpus.PhysicalGPUInventory           `json:"physicalInventory"`
	Classes                  []gpus.AcceleratorClass             `json:"classes"`
	Attention                []gpus.AttentionItem                `json:"attention"`
	AttentionTotal           int                                 `json:"attentionTotal"`
	AttentionLowerBound      bool                                `json:"attentionLowerBound"`
	DeviceAttentionCount     int                                 `json:"deviceAttentionCount"`
	WorkloadAttentionCount   int                                 `json:"workloadAttentionCount"`
	Waiting                  gpus.WaitingSummary                 `json:"waiting"`
	Prometheus               *GPUPrometheusStatus                `json:"prometheus,omitempty"`
	Stack                    *[]gpus.StackComponent              `json:"stack,omitempty"`
	WorkloadsInScope         *GPUWorkloadsScopeSummary           `json:"workloadsInScope,omitempty"`
	Holders                  *GPUOverviewHolders                 `json:"holders,omitempty"`
	NodeReadOnly             bool                                `json:"nodeReadOnly,omitempty"`
	CapacityDemandAccessible bool                                `json:"capacityDemandAccessible"`
	UnresolvedDemand         bool                                `json:"unresolvedDemand,omitempty"`
}

// GPUFleetSummaryResponse is GET /api/gpus/fleet-summary:
// a compact, K8s-only cluster GPU summary for multi-cluster fleet aggregation
// without Prometheus probes, stack DaemonSets, DeviceRows, Holders, or the
// per-item attention[] wire body.
type GPUFleetSummaryResponse struct {
	Context                  string                              `json:"context"`
	GeneratedAt              time.Time                           `json:"generatedAt"`
	Discovered               bool                                `json:"discovered"`
	Presence                 gpus.GPUPresence                    `json:"presence"`
	DiscoverySources         []gpus.DiscoverySource              `json:"discoverySources"`
	ForcedNamespace          string                              `json:"forcedNamespace,omitempty"`
	Coverage                 map[string]integration.KindCoverage `json:"coverage"`
	PhysicalInventory        gpus.PhysicalGPUInventory           `json:"physicalInventory"`
	Classes                  []gpus.AcceleratorClass             `json:"classes"`
	AttentionTotal           int                                 `json:"attentionTotal"`
	AttentionLowerBound      bool                                `json:"attentionLowerBound"`
	DeviceAttentionCount     int                                 `json:"deviceAttentionCount"`
	WorkloadAttentionCount   int                                 `json:"workloadAttentionCount"`
	Waiting                  gpus.WaitingSummary                 `json:"waiting"`
	CapacityDemandAccessible bool                                `json:"capacityDemandAccessible"`
	UnresolvedDemand         bool                                `json:"unresolvedDemand,omitempty"`
}

// GPUDevicesResponse is GET /api/gpus/devices.
type GPUDevicesResponse struct {
	Context          string                              `json:"context"`
	GeneratedAt      time.Time                           `json:"generatedAt"`
	Discovered       bool                                `json:"discovered"`
	Items            []gpus.DeviceRow                    `json:"items"`
	Total            int                                 `json:"total"`
	Limit            int                                 `json:"limit"`
	Offset           int                                 `json:"offset"`
	HasMore          bool                                `json:"hasMore"`
	Classes          []gpus.AcceleratorClass             `json:"classes"`
	Coverage         map[string]integration.KindCoverage `json:"coverage"`
	UnresolvedDemand bool                                `json:"unresolvedDemand,omitempty"`
	NodeReadOnly     bool                                `json:"nodeReadOnly,omitempty"`
	SliceReadOnly    bool                                `json:"sliceReadOnly,omitempty"`
}

// GPUWorkloadRequestEntry carries one unit-honest accelerator request on a workload.
// ClassID and Product are omitted when no class resolved (e.g. unscheduled Pods).
type GPUWorkloadRequestEntry struct {
	ID              string                   `json:"id"`
	ClassID         string                   `json:"classId,omitempty"`
	Product         string                   `json:"product,omitempty"`
	Sharing         accelerators.SharingMode `json:"sharing"`
	ResourceKey     string                   `json:"resourceKey"`
	Unit            accelerators.Unit        `json:"unit"`
	UnitLabel       string                   `json:"unitLabel"` // plural display noun for Unit
	Quantity        int64                    `json:"quantity"`
	pending         bool                     // unexported: true only when an unscheduled extended-resource Pod contributed
	matchedClassIDs []string                 // unexported: all proven class IDs for multi-class DRA claims
}

// GPUWorkloadRef identifies the highest readable controller root of a GPU workload.
type GPUWorkloadRef struct {
	Kind      string `json:"kind"`
	Group     string `json:"group,omitempty"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	uid       types.UID
}

// GPUWorkloadStatus summarizes the aggregate health of a GPU workload's Pods.
type GPUWorkloadStatus string

const (
	GPUWorkloadStatusRunning  GPUWorkloadStatus = "running"
	GPUWorkloadStatusPending  GPUWorkloadStatus = "pending"
	GPUWorkloadStatusDegraded GPUWorkloadStatus = "degraded"
)

// GPUFractionalRequestEntry summarizes one distinct fractional GPU request
// shape (KAI Scheduler annotations or HAMi memory/core slices) grouped across
// a workload's Pods. Kept strictly separate from integer whole-GPU Requests.
type GPUFractionalRequestEntry struct {
	Provider accelerators.FractionalGPUProvider `json:"provider"`
	Label    string                             `json:"label"`
	Pods     int                                `json:"pods"`
}

// GPUVClusterAttribution carries host-side vCluster sync metadata for a
// workload row. Populated only when contributing Pods carry vcluster.loft.sh
// sync labels; Mixed is true when Pods under one host root span multiple
// vClusters or mix vCluster and non-vCluster Pods.
type GPUVClusterAttribution struct {
	ID                  string `json:"id,omitempty"`
	Name                string `json:"name,omitempty"`
	HostNamespace       string `json:"hostNamespace,omitempty"`
	TenantNamespace     string `json:"tenantNamespace,omitempty"`
	TenantName          string `json:"tenantName,omitempty"`
	Mixed               bool   `json:"mixed,omitempty"`
	IncludesNonVCluster bool   `json:"includesNonVCluster,omitempty"`
}

// GPUWorkloadRow is one aggregated root workload in /gpus/workloads.
// Nodes carries a sorted preview of up to 5 bound node names while NodeCount
// reports all distinct bound nodes (and ?q= searches the full node set).
type GPUWorkloadRow struct {
	ID                 string                      `json:"id"`
	Ref                GPUWorkloadRef              `json:"ref"`
	PodCount           int                         `json:"podCount"`
	RunningPods        int                         `json:"runningPods"`
	PendingPods        int                         `json:"pendingPods"`
	UnknownPods        int                         `json:"unknownPods"`
	Status             GPUWorkloadStatus           `json:"status"`
	Requests           []GPUWorkloadRequestEntry   `json:"requests"`
	FractionalRequests []GPUFractionalRequestEntry `json:"fractionalRequests,omitempty"`
	Nodes              []string                    `json:"nodes"`
	NodeCount          int                         `json:"nodeCount"`
	Issues             []gpus.AttentionItem        `json:"issues"`
	// UID is the root's, so an action can refuse a same-name replacement.
	UID types.UID `json:"uid,omitempty"`
	// KueueWorkload names the one unfinished Kueue Workload the root controls,
	// in the root's namespace; omitted when there is none or more than one.
	KueueWorkload    string    `json:"kueueWorkload,omitempty"`
	KueueWorkloadUID types.UID `json:"kueueWorkloadUid,omitempty"`
	// KAIQueue names the single kai.scheduler/queue label shared by the root's
	// Pods; omitted when none or when Pods disagree on queue.
	KAIQueue       string                     `json:"kaiQueue,omitempty"`
	VCluster       *GPUVClusterAttribution    `json:"vcluster,omitempty"`
	allNodes       []string
	allVClusters   []accelerators.VClusterRef
	allTenantNS    []string
	allTenantNames []string
}

// GPUWorkloadsResponse is GET /api/gpus/workloads.
type GPUWorkloadsResponse struct {
	Context            string                              `json:"context"`
	GeneratedAt        time.Time                           `json:"generatedAt"`
	Discovered         bool                                `json:"discovered"`
	Items              []GPUWorkloadRow                    `json:"items"`
	Total              int                                 `json:"total"`
	VisibleTotal       int                                 `json:"visibleTotal"`
	Limit              int                                 `json:"limit"`
	Offset             int                                 `json:"offset"`
	HasMore            bool                                `json:"hasMore"`
	Classes            []gpus.AcceleratorClass             `json:"classes"`
	VClusters          []accelerators.VClusterRef          `json:"vclusters"`
	SelectedNamespaces []string                            `json:"selectedNamespaces"`
	ForcedNamespace    string                              `json:"forcedNamespace,omitempty"`
	UnresolvedDemand   bool                                `json:"unresolvedDemand,omitempty"`
	Coverage           map[string]integration.KindCoverage `json:"coverage"`
}

type gpuClusterSnapshot struct {
	conn                *k8s.Connection
	operation           context.Context
	cache               *k8s.ResourceCache
	discovery           *k8s.ResourceDiscovery
	dynamicCache        *k8s.DynamicResourceCache
	clusterContext      string
	forcedNamespace     string
	clusterScope        []string
	coverage            map[string]integration.KindCoverage
	nodes               []*corev1.Node
	nodesState          gpus.SourceState
	pods                []*corev1.Pod
	podsState           gpus.SourceState
	kueueWorkloads      []*unstructured.Unstructured
	kueueWorkloadsState gpus.SourceState
	resourceSlices      []*unstructured.Unstructured
	resourceSlicesState gpus.SourceState
	parsedDRA           *gpus.DRAInventory
	resourceClaims      []*unstructured.Unstructured
	resourceClaimsState gpus.SourceState
	gpuClaimDrivers     map[string]string
	issues              []gpus.AttentionInput
	prometheus          *GPUPrometheusStatus
	stack               *[]gpus.StackComponent
	model               gpus.WorkspaceModel
	resolvedRoots       map[string]GPUWorkloadRef
}

func (snap *gpuClusterSnapshot) stillCurrent(ctx context.Context) bool {
	if snap == nil || !k8s.StillBound(ctx) {
		return false
	}
	if snap.operation != nil && snap.operation.Err() != nil {
		return false
	}
	return snap.conn.ResourceCache() == snap.cache &&
		snap.conn.DynamicResourceCache() == snap.dynamicCache &&
		snap.conn.Discovery() == snap.discovery
}

type gpuSnapshotOptions struct {
	includeTelemetry    bool
	includeStack        bool
	resolveRoots        bool
	nodesOnlyIssues     bool
	workloadsOnlyIssues bool
	issueNamespaces     []string
	skipAttention       bool
	includeDevices      bool
	attentionLimit      int
	skipIssues          bool
}

// captureGPUClusterSnapshot pins the bound connection's caches and namespace
// scope once so discovery-only probes and full workspace snapshots share one
// coherent snapshot setup.
func captureGPUClusterSnapshot(r *http.Request) (*gpuClusterSnapshot, bool) {
	conn := k8s.BoundOrCurrent(r.Context())
	var operation context.Context
	var cache *k8s.ResourceCache
	var discovery *k8s.ResourceDiscovery
	var dynamicCache *k8s.DynamicResourceCache
	var clusterContext, target string
	var forceScope bool
	captured := k8s.CaptureClusterReads(func() {
		operation = k8s.OperationContext()
		cache, discovery, dynamicCache = conn.ResourceCache(), conn.Discovery(), conn.DynamicResourceCache()
		clusterContext = k8s.TimelineClusterContext(conn.ContextName())
		forceScope, target = k8s.ForceNamespaceScope, conn.NamespaceScopeTarget()
	})
	if !captured || cache == nil {
		return nil, false
	}
	var clusterScope []string
	forcedNamespace := ""
	if forceScope {
		forcedNamespace = target
		if target == "" {
			clusterScope = []string{}
		} else {
			clusterScope = []string{target}
		}
	}
	return &gpuClusterSnapshot{
		conn:            conn,
		operation:       operation,
		cache:           cache,
		discovery:       discovery,
		dynamicCache:    dynamicCache,
		clusterContext:  clusterContext,
		forcedNamespace: forcedNamespace,
		clusterScope:    clusterScope,
		coverage:        map[string]integration.KindCoverage{},
	}, true
}

// loadGPUDiscoveryOnly runs a lightweight, early-exit discovery probe for
// GET /api/gpus/workspace?view=sidebar so PrimaryNavRail visibility never
// composes issues, walks ownership chains, or probes Prometheus on any cluster.
func (s *Server) loadGPUDiscoveryOnly(r *http.Request) (*GPUWorkspaceSidebarResponse, bool, bool) {
	snap, ok := captureGPUClusterSnapshot(r)
	if !ok {
		return nil, false, false
	}
	resp := func(discovered bool, presence gpus.GPUPresence) (*GPUWorkspaceSidebarResponse, bool, bool) {
		return &GPUWorkspaceSidebarResponse{
			Context:    snap.clusterContext,
			Discovered: discovered,
			Presence:   presence,
		}, snap.stillCurrent(r.Context()), true
	}

	// 1. Nodes (cheapest check; early exit on first positive GPU allocatable or capacity).
	nodes, nodesState, _ := s.readGPUNodes(r, snap.cache)
	if gpus.HasGPUEvidence(gpus.WorkspaceInput{Nodes: nodes}) {
		return resp(true, gpus.GPUPresencePositive)
	}

	// 2. Active Pods requesting GPUs.
	pods, podsState, _ := s.readGPUPods(r, snap.cache, snap.clusterScope)
	if gpus.HasGPUEvidence(gpus.WorkspaceInput{Pods: pods}) {
		return resp(true, gpus.GPUPresencePositive)
	}

	// 3. Optional DRA ResourceSlices (current pool generation), allocated DRA
	// ResourceClaims, and active Kueue Workloads.
	budget := newSyncBudget(r.Context())
	budget.bound, budget.discovery, budget.dynamicCache, budget.readOnly = true, snap.discovery, snap.dynamicCache, true

	slicesList, slicesState, _ := s.readOptionalGPUKind(r, snap.cache, snap.discovery, gpusDRAResourceSlice, nil, budget)
	parsedDRA := gpus.ParseDRASlices(slicesList)
	if parsedDRA.HasSlices() {
		return resp(true, gpus.GPUPresencePositive)
	}

	claims, claimsState, _ := s.readOptionalGPUKind(r, snap.cache, snap.discovery, gpusDRAResourceClaim, snap.clusterScope, budget)
	if gpus.HasGPUEvidence(gpus.WorkspaceInput{ResourceClaims: claims}) {
		return resp(true, gpus.GPUPresencePositive)
	}

	kueueWorkloads, kueueState, _ := s.readOptionalGPUKind(r, snap.cache, snap.discovery, gpusKueueWorkloadKind, snap.clusterScope, budget)
	if gpus.HasGPUEvidence(gpus.WorkspaceInput{KueueWorkloads: kueueWorkloads}) {
		return resp(true, gpus.GPUPresencePositive)
	}

	// Keep the sidebar rail open while a GPU DRA pool is still publishing slices
	// (discovered=true), while reporting presence="unchecked" until devices
	// finish publishing, unresolved DRA demand clears, or all 5 evidence kinds
	// are verified empty.
	presence := gpus.ComputePresence(gpus.WorkspaceInput{
		NodesState:          nodesState,
		Pods:                pods,
		PodsState:           podsState,
		ResourceSlicesState: slicesState,
		ParsedDRA:           parsedDRA,
		ResourceClaims:      claims,
		ResourceClaimsState: claimsState,
		KueueWorkloads:      kueueWorkloads,
		KueueWorkloadsState: kueueState,
	})
	return resp(parsedDRA.Incomplete, presence)
}

// loadGPUClusterSnapshot captures cluster sources once and builds the model.
// Returns (snap, coherent, ok): ok=false when no cache exists, coherent=false
// when caches swapped mid-read so the caller returns a retryable 503.
func (s *Server) loadGPUClusterSnapshot(r *http.Request, opts gpuSnapshotOptions) (*gpuClusterSnapshot, bool, bool) {
	snap, ok := captureGPUClusterSnapshot(r)
	if !ok {
		return nil, false, false
	}

	// 1. Nodes (never returns whole-page 403 when list nodes is denied).
	snap.nodes, snap.nodesState, snap.coverage["nodes"] = s.readGPUNodes(r, snap.cache)

	// 2. Pods across caller's readable namespaces (independent of Namespace Picker).
	snap.pods, snap.podsState, snap.coverage["pods"] = s.readGPUPods(r, snap.cache, snap.clusterScope)

	// 3. Optional Kueue Workloads and DRA kinds (only read when served by discovery).
	budget := newSyncBudget(r.Context())
	budget.bound, budget.discovery, budget.dynamicCache, budget.readOnly = true, snap.discovery, snap.dynamicCache, true

	snap.kueueWorkloads, snap.kueueWorkloadsState, snap.coverage["kueueWorkloads"] = s.readOptionalGPUKind(r, snap.cache, snap.discovery, gpusKueueWorkloadKind, snap.clusterScope, budget)
	snap.resourceSlices, snap.resourceSlicesState, snap.coverage["resourceSlices"] = s.readOptionalGPUKind(r, snap.cache, snap.discovery, gpusDRAResourceSlice, nil, budget)
	snap.parsedDRA = gpus.ParseDRASlices(snap.resourceSlices)
	if snap.resourceSlicesState == gpus.SourceFull && snap.parsedDRA.Incomplete {
		snap.resourceSlicesState = gpus.SourceSyncing
		snap.coverage["resourceSlices"] = integration.KindCoverage{State: integration.KindCoverageSyncing}
	}
	snap.resourceClaims, snap.resourceClaimsState, snap.coverage["resourceClaims"] = s.readOptionalGPUKind(r, snap.cache, snap.discovery, gpusDRAResourceClaim, snap.clusterScope, budget)
	snap.gpuClaimDrivers = gpus.GPUClaimDrivers(snap.resourceClaims)

	baseInput := gpus.WorkspaceInput{
		Nodes:               snap.nodes,
		NodesState:          snap.nodesState,
		Pods:                snap.pods,
		PodsState:           snap.podsState,
		KueueWorkloads:      snap.kueueWorkloads,
		KueueWorkloadsState: snap.kueueWorkloadsState,
		ResourceSlices:      snap.resourceSlices,
		ResourceSlicesState: snap.resourceSlicesState,
		ParsedDRA:           snap.parsedDRA,
		ResourceClaims:      snap.resourceClaims,
		ResourceClaimsState: snap.resourceClaimsState,
		SkipDevices:         !opts.includeDevices,
		SkipAttention:       opts.skipAttention,
		AttentionLimit:      opts.attentionLimit,
	}

	// Fast discovery gate: CPU-only clusters skip issue composition, telemetry
	// probes, and ownership walks completely.
	if !gpus.HasGPUEvidence(baseInput) {
		snap.model = gpus.BuildWorkspace(baseInput)
		return snap, snap.stillCurrent(r.Context()), true
	}

	// Resolve GPU pod roots once when requested so root-workload issues and
	// workload counts/rows share one consistent ownership walk.
	var workloadSubjects map[string]bool
	if opts.resolveRoots {
		var resolvedOK bool
		snap.resolvedRoots, resolvedOK = s.resolveGPUPodRoots(r, snap)
		if !resolvedOK {
			return snap, false, true
		}
		workloadSubjects = make(map[string]bool, len(snap.resolvedRoots))
		for _, ref := range snap.resolvedRoots {
			if ref.Group != "" || ref.Kind != "Pod" {
				workloadSubjects[gpus.SubjectKey(ref.Group, ref.Kind, ref.Namespace, ref.Name)] = true
			}
		}
	}

	// Surface caller-visible Radar Issues (memoized per cache identity, filtered
	// down to GPU subjects before per-user authorization).
	if !opts.skipIssues {
		issuesList, issuesCoherent := s.loadGPUAttentionIssues(r, snap, workloadSubjects, opts.nodesOnlyIssues, opts.workloadsOnlyIssues, opts.issueNamespaces)
		if !issuesCoherent {
			return snap, false, true
		}
		snap.issues = issuesList
	}

	if opts.includeTelemetry {
		p := gpuPrometheusStatus(r.Context())
		snap.prometheus = &p
	}
	if opts.includeStack {
		daemonSets, dsState, dsCov := s.readGPUDaemonSets(r, snap.cache, snap.clusterScope)
		snap.coverage["daemonSets"] = dsCov
		if dsState == gpus.SourceFull || dsState == gpus.SourcePartial {
			stack := gpus.SummarizeGPUStack(daemonSets)
			canGetAll := len(stack) > 0 && s.canRead(r, "apps", "daemonsets", "", "get")
			canInspectByNS := make(map[string]bool)
			for i := range stack {
				for j := range stack[i].DaemonSets {
					ns := stack[i].DaemonSets[j].Namespace
					inspectable, checked := canInspectByNS[ns]
					if !checked {
						sel, code := s.requestNamespaceSelection(r, snap.cache, []string{ns})
						nsVisible := code == "" && len(sel.Gaps) == 0
						inspectable = nsVisible && (canGetAll || s.canRead(r, "apps", "daemonsets", ns, "get"))
						canInspectByNS[ns] = inspectable
					}
					if !inspectable {
						stack[i].DaemonSets[j].ReadOnly = true
					}
				}
			}
			snap.stack = &stack
		}
	}
	baseInput.Issues = snap.issues
	baseInput.WorkloadSubjects = workloadSubjects
	snap.model = gpus.BuildWorkspace(baseInput)

	return snap, snap.stillCurrent(r.Context()), true
}

func (s *Server) readGPUNodes(r *http.Request, cache *k8s.ResourceCache) ([]*corev1.Node, gpus.SourceState, integration.KindCoverage) {
	if !s.canRead(r, "", "nodes", "", "list") {
		return nil, gpus.SourceDenied, integration.KindCoverage{State: integration.KindCoverageDenied}
	}
	if cache == nil || cache.Nodes() == nil {
		return nil, gpus.SourceUncached, integration.KindCoverage{State: integration.KindCoverageUncached}
	}
	switch cache.AssessKindRead("nodes", nil).Readiness {
	case k8s.KindPending:
		return nil, gpus.SourceSyncing, integration.KindCoverage{State: integration.KindCoverageSyncing}
	case k8s.KindFailed:
		return nil, gpus.SourceError, integration.KindCoverage{State: integration.KindCoverageError}
	case k8s.KindUnavailable:
		return nil, gpus.SourceUncached, integration.KindCoverage{State: integration.KindCoverageUncached}
	}
	nodes, err := cache.Nodes().List(labels.Everything())
	if err != nil {
		return nil, gpus.SourceError, integration.KindCoverage{State: integration.KindCoverageError}
	}
	return nodes, gpus.SourceFull, integration.KindCoverage{State: integration.KindCoverageFull}
}

// gpuKnownNamespacesFor unions namespaces cached by the Namespace informer with
// any namespaces watched by a namespace-scoped informer for resource, so
// installs where Radar's identity cannot list Namespaces still evaluate
// per-namespace SAR.
func gpuKnownNamespacesFor(cache *k8s.ResourceCache, resource string) func() []string {
	return func() []string {
		if cache == nil {
			return nil
		}
		seen := map[string]struct{}{}
		for _, ns := range namespaceNamesInCache(cache) {
			if ns != "" {
				seen[ns] = struct{}{}
			}
		}
		assessment := cache.AssessKindRead(resource, nil)
		for _, list := range [][]string{assessment.Read, assessment.Loading, assessment.Failed} {
			for _, ns := range list {
				if ns != "" {
					seen[ns] = struct{}{}
				}
			}
		}
		if len(seen) == 0 && resource == "daemonsets" && assessment.AllNamespaces && assessment.Readiness == k8s.KindReady && cache.DaemonSets() != nil {
			if items, err := cache.DaemonSets().List(labels.Everything()); err == nil {
				for _, ds := range items {
					if ds != nil && ds.Namespace != "" {
						seen[ds.Namespace] = struct{}{}
					}
				}
			}
		}
		if len(seen) == 0 {
			return nil
		}
		out := make([]string, 0, len(seen))
		for ns := range seen {
			out = append(out, ns)
		}
		sort.Strings(out)
		return out
	}
}

func gpuKnownNamespaces(cache *k8s.ResourceCache) func() []string {
	return gpuKnownNamespacesFor(cache, "pods")
}

func readGPUCoreKind[T any](
	s *Server,
	r *http.Request,
	cache *k8s.ResourceCache,
	scope []string,
	group, resource string,
	hasLister func(*k8s.ResourceCache) bool,
	listScoped func(*k8s.ResourceCache, []string) []T,
) ([]T, gpus.SourceState, integration.KindCoverage) {
	allowed, denied, partial, ok := s.listScopeWithCandidates(r, scope, group, resource, gpuKnownNamespacesFor(cache, resource))
	if !ok {
		return nil, gpus.SourceDenied, integration.KindCoverage{State: integration.KindCoverageDenied, DeniedNamespaces: denied}
	}
	if cache == nil || !hasLister(cache) {
		return nil, gpus.SourceUncached, integration.KindCoverage{State: integration.KindCoverageUncached}
	}
	assessment := cache.AssessKindRead(resource, allowed)
	if len(assessment.Uncovered) > 0 && allowed != nil && len(assessment.Uncovered) == len(allowed) {
		return nil, gpus.SourceUncached, integration.KindCoverage{
			State:              integration.KindCoverageUncached,
			DeniedNamespaces:   denied,
			UncachedNamespaces: sortedCopy(assessment.Uncovered),
		}
	}
	// Preserve individually synced namespaces when another namespace informer is
	// still loading or failed; for unpartitioned cluster-wide reads
	// (AllNamespaces), require KindReady so a cold-start syncing informer never
	// falls through as partial.
	hasUsable := (assessment.AllNamespaces && assessment.TargetReadiness() == k8s.KindReady) || len(assessment.Read) > 0
	if !hasUsable {
		switch assessment.TargetReadiness() {
		case k8s.KindPending:
			return nil, gpus.SourceSyncing, integration.KindCoverage{State: integration.KindCoverageSyncing}
		case k8s.KindFailed:
			return nil, gpus.SourceError, integration.KindCoverage{State: integration.KindCoverageError}
		case k8s.KindUnavailable:
			return nil, gpus.SourceUncached, integration.KindCoverage{State: integration.KindCoverageUncached}
		}
	}
	items := listScoped(cache, assessment.Read)
	if allowed == nil && !partial && assessment.Complete && assessment.AllNamespaces {
		return items, gpus.SourceFull, integration.KindCoverage{State: integration.KindCoverageFull}
	}
	cov := integration.KindCoverage{
		State:             integration.KindCoveragePartial,
		DeniedNamespaces:  denied,
		AllowedNamespaces: sortedCopy(assessment.Read),
	}
	if scope != nil && len(assessment.Uncovered) > 0 {
		cov.UncachedNamespaces = sortedCopy(assessment.Uncovered)
	}
	return items, gpus.SourcePartial, cov
}

func (s *Server) readGPUDaemonSets(r *http.Request, cache *k8s.ResourceCache, scope []string) ([]*appsv1.DaemonSet, gpus.SourceState, integration.KindCoverage) {
	return readGPUCoreKind(s, r, cache, scope, "apps", "daemonsets",
		func(c *k8s.ResourceCache) bool { return c.DaemonSets() != nil },
		func(c *k8s.ResourceCache, namespaces []string) []*appsv1.DaemonSet {
			// nil = all namespaces; non-nil empty = no namespace access (never cluster-wide).
			if namespaces == nil {
				items, _ := c.DaemonSets().List(labels.Everything())
				return items
			}
			var out []*appsv1.DaemonSet
			for _, ns := range namespaces {
				items, _ := c.DaemonSets().DaemonSets(ns).List(labels.Everything())
				out = append(out, items...)
			}
			return out
		},
	)
}

func (s *Server) readGPUPods(r *http.Request, cache *k8s.ResourceCache, scope []string) ([]*corev1.Pod, gpus.SourceState, integration.KindCoverage) {
	return readGPUCoreKind(s, r, cache, scope, "", "pods",
		func(c *k8s.ResourceCache) bool { return c.Pods() != nil },
		func(c *k8s.ResourceCache, namespaces []string) []*corev1.Pod {
			return readscope.ListPodsScoped(c.Pods(), namespaces)
		},
	)
}

func (s *Server) readOptionalGPUKind(
	r *http.Request,
	cache *k8s.ResourceCache,
	discovery *k8s.ResourceDiscovery,
	kind integration.WorkspaceKind,
	scope []string,
	budget *syncBudget,
) ([]*unstructured.Unstructured, gpus.SourceState, integration.KindCoverage) {
	if discovery == nil {
		return nil, gpus.SourceSyncing, integration.KindCoverage{State: integration.KindCoverageSyncing}
	}
	if _, ok := discovery.GetGVRWithGroup(kind.Kind, kind.Group); !ok {
		if !discovery.AllKindsConfirmedAbsent(schema.GroupKind{Group: kind.Group, Kind: kind.Kind}) {
			return nil, gpus.SourceSyncing, integration.KindCoverage{State: integration.KindCoverageSyncing}
		}
		return nil, gpus.SourceNotInstalled, integration.KindCoverage{State: integration.KindCoverageNotInstalled}
	}
	access, items := s.readWorkspaceKindAmong(r, cache, kind, scope, []string{kind.Group}, budget, gpuKnownNamespaces(cache), !kind.ClusterScoped)
	cov := access.Coverage()
	return items, sourceStateFromCoverage(cov.State), cov
}

func sourceStateFromCoverage(state string) gpus.SourceState {
	switch state {
	case integration.KindCoverageFull:
		return gpus.SourceFull
	case integration.KindCoveragePartial:
		return gpus.SourcePartial
	case integration.KindCoverageDenied:
		return gpus.SourceDenied
	case integration.KindCoverageSyncing:
		return gpus.SourceSyncing
	case integration.KindCoverageUncached:
		return gpus.SourceUncached
	case integration.KindCoverageError:
		return gpus.SourceError
	default:
		return gpus.SourceNotInstalled
	}
}

// handleGPUsWorkspace serves GET /api/gpus/workspace?namespaces=&view=:
// the Overview ledger, discovery status, physical inventory, bounded attention
// items (cap 50), holders, Prometheus connectivity status, and namespace-scoped
// workload counts. Pass `?view=sidebar` for the dedicated GPUWorkspaceSidebarResponse DTO.
func (s *Server) handleGPUsWorkspace(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	if r.URL.Query().Get("view") == "sidebar" {
		resp, coherent, ok := s.loadGPUDiscoveryOnly(r)
		if !ok {
			s.writeError(w, http.StatusServiceUnavailable, "Resource cache not available")
			return
		}
		if !coherent {
			s.writeError(w, http.StatusServiceUnavailable, "Cluster context changed while building GPU response; retry")
			return
		}
		s.writeJSON(w, resp)
		return
	}
	// Return up to 50 folded GPU attention items in a single consistent snapshot
	// so Overview can expand from 5 to 50 locally without a second poll or
	// cross-snapshot mismatch.
	snap, coherent, ok := s.loadGPUClusterSnapshot(r, gpuSnapshotOptions{
		includeTelemetry: true,
		includeStack:     true,
		resolveRoots:     true,
		attentionLimit:   50,
	})
	if !ok {
		s.writeError(w, http.StatusServiceUnavailable, "Resource cache not available")
		return
	}
	if !coherent {
		s.writeError(w, http.StatusServiceUnavailable, "Cluster context changed while building GPU response; retry")
		return
	}

	selectedNamespaces, refused := clampViewNamespaces(parseNamespaces(r.URL.Query()), snap.forcedNamespace)
	if refused {
		s.writeError(w, http.StatusForbidden, "namespace is outside Radar's namespace scope")
		return
	}

	var scopeSummary *GPUWorkloadsScopeSummary
	var holders *GPUOverviewHolders
	if snap.model.Discovered {
		podsCompleteForScope := scopedSourceComplete(snap.podsState, snap.coverage["pods"], selectedNamespaces, false)
		claimsCompleteForScope := scopedSourceComplete(snap.resourceClaimsState, snap.coverage["resourceClaims"], selectedNamespaces, true)
		unresolvedDRA := hasUnresolvedDRAInScope(snap.model.UnresolvedDRAPodNamespaces, selectedNamespaces)
		unresolvedBoundDRA := hasUnresolvedDRAInScope(snap.model.UnresolvedBoundDRAPodNamespaces, selectedNamespaces)
		scopeLowerBound := !podsCompleteForScope || !claimsCompleteForScope || unresolvedDRA || unresolvedBoundDRA
		// Bound holders only count scheduled (bound) Pods, so unbound pending
		// DRA Pods never make a fully readable bound-holders ranking partial,
		// whereas a bound Pod whose DRA claim hasn't synced/allocated yet DOES
		// make bound holders a lower bound until the claim resolves.
		holdersLowerBound := !podsCompleteForScope || !claimsCompleteForScope || unresolvedBoundDRA
		scopeAttention := snap.model.WorkloadAttentionCount
		if len(selectedNamespaces) == 1 {
			scopeAttention = len(snap.model.WorkloadAttentionKeysByNS[selectedNamespaces[0]])
		} else if len(selectedNamespaces) > 1 {
			seen := make(map[string]struct{})
			for _, ns := range selectedNamespaces {
				for _, key := range snap.model.WorkloadAttentionKeysByNS[ns] {
					seen[key] = struct{}{}
				}
			}
			scopeAttention = len(seen)
		}
		scopeSummary = &GPUWorkloadsScopeSummary{
			Total:              countResolvedWorkloadsInNamespaces(snap.resolvedRoots, selectedNamespaces),
			AttentionCount:     scopeAttention,
			LowerBound:         scopeLowerBound,
			SelectedNamespaces: nonNilStrings(selectedNamespaces),
		}
		holders = computeGPUOverviewHolders(snap, snap.resolvedRoots, selectedNamespaces, holdersLowerBound)
	}

	classes, nodeReadOnly := s.projectGPUClassesForCaller(r, snap)
	capacityDemandAccessible := s.gpuCapacityDemandAccessible(r, snap)
	unresolvedDemand := snap.hasClusterUnresolvedDRADemand()

	resp := GPUWorkspaceResponse{
		Context:                  snap.clusterContext,
		GeneratedAt:              time.Now().UTC(),
		Discovered:               snap.model.Discovered,
		DiscoverySources:         snap.model.DiscoverySources,
		ForcedNamespace:          snap.forcedNamespace,
		Coverage:                 snap.coverage,
		PhysicalInventory:        snap.model.PhysicalInventory,
		Classes:                  classes,
		Attention:                snap.model.Attention,
		AttentionTotal:           snap.model.AttentionTotal,
		AttentionLowerBound:      snap.model.AttentionLowerBound,
		DeviceAttentionCount:     snap.model.DeviceAttentionCount,
		WorkloadAttentionCount:   snap.model.WorkloadAttentionCount,
		Waiting:                  snap.model.Waiting,
		Prometheus:               snap.prometheus,
		Stack:                    snap.stack,
		WorkloadsInScope:         scopeSummary,
		Holders:                  holders,
		NodeReadOnly:             nodeReadOnly,
		CapacityDemandAccessible: capacityDemandAccessible,
		UnresolvedDemand:         unresolvedDemand,
	}
	if !snap.stillCurrent(r.Context()) {
		s.writeError(w, http.StatusServiceUnavailable, "Cluster context changed while building GPU response; retry")
		return
	}
	s.writeJSON(w, resp)
}

// projectGPUClassesForCaller returns classes with SingleNodeName redacted when
// the caller can list Nodes (nodesReadable) but lacks get Nodes (nodeReadOnly),
// so Overview and fleet-summary enforce identical Node-get redaction.
func (s *Server) projectGPUClassesForCaller(r *http.Request, snap *gpuClusterSnapshot) ([]gpus.AcceleratorClass, bool) {
	nodesReadable := snap.nodesState == gpus.SourceFull || snap.nodesState == gpus.SourcePartial
	nodeReadOnly := nodesReadable && !s.canRead(r, "", "nodes", "", "get")
	classes := snap.model.Classes
	if nodeReadOnly && len(classes) > 0 {
		trimmed := make([]gpus.AcceleratorClass, len(classes))
		copy(trimmed, classes)
		for i := range trimmed {
			trimmed[i].SingleNodeName = ""
		}
		classes = trimmed
	}
	return classes, nodeReadOnly
}

// gpuCapacityDemandAccessible reports whether /capacity/demand renders
// actionable Karpenter demand for this caller (Karpenter NodePools discovered,
// caller can list Nodes and NodePools, and watch is not denied). Never starts
// a Karpenter watch from the GPU read path.
func (s *Server) gpuCapacityDemandAccessible(r *http.Request, snap *gpuClusterSnapshot) bool {
	if !snap.model.Discovered || snap.discovery == nil || !s.canRead(r, "", "nodes", "", "list") {
		return false
	}
	gvr, found := snap.discovery.GetGVRWithGroup(karpenterNodePoolKind, karpenterGroup)
	if !found || !s.canListNodePools(r) {
		return false
	}
	watchDenied := snap.dynamicCache != nil && snap.dynamicCache.Observation(gvr).State == k8score.DynamicObservationDenied
	return !watchDenied
}

// handleGPUsFleetSummary serves GET /api/gpus/fleet-summary:
// a compact, K8s-only cluster GPU summary for multi-cluster fleet aggregation
// without Prometheus probes, stack DaemonSets, DeviceRows, Holders, or the
// per-item attention[] wire body.
func (s *Server) handleGPUsFleetSummary(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	snap, coherent, ok := s.loadGPUClusterSnapshot(r, gpuSnapshotOptions{
		includeTelemetry: false,
		includeStack:     false,
		resolveRoots:     true,
		includeDevices:   false,
		skipAttention:    false,
	})
	if !ok {
		s.writeError(w, http.StatusServiceUnavailable, "Resource cache not available")
		return
	}
	if !coherent {
		s.writeError(w, http.StatusServiceUnavailable, "Cluster context changed while building GPU response; retry")
		return
	}

	classes, _ := s.projectGPUClassesForCaller(r, snap)
	resp := GPUFleetSummaryResponse{
		Context:                  snap.clusterContext,
		GeneratedAt:              time.Now().UTC(),
		Discovered:               snap.model.Discovered,
		Presence:                 snap.model.Presence,
		DiscoverySources:         snap.model.DiscoverySources,
		ForcedNamespace:          snap.forcedNamespace,
		Coverage:                 compactGPUCoverage(snap.coverage),
		PhysicalInventory:        snap.model.PhysicalInventory,
		Classes:                  classes,
		AttentionTotal:           snap.model.AttentionTotal,
		AttentionLowerBound:      snap.model.AttentionLowerBound,
		DeviceAttentionCount:     snap.model.DeviceAttentionCount,
		WorkloadAttentionCount:   snap.model.WorkloadAttentionCount,
		Waiting:                  snap.model.Waiting,
		CapacityDemandAccessible: s.gpuCapacityDemandAccessible(r, snap),
		UnresolvedDemand:         snap.hasClusterUnresolvedDRADemand(),
	}
	if !snap.stillCurrent(r.Context()) {
		s.writeError(w, http.StatusServiceUnavailable, "Cluster context changed while building GPU response; retry")
		return
	}
	s.writeJSON(w, resp)
}

// compactGPUCoverage strips per-namespace allow/deny/uncached lists so
// GET /api/gpus/fleet-summary stays O(1) in namespace count on large clusters.
func compactGPUCoverage(src map[string]integration.KindCoverage) map[string]integration.KindCoverage {
	out := make(map[string]integration.KindCoverage, len(src))
	for k, v := range src {
		out[k] = integration.KindCoverage{State: v.State}
	}
	return out
}

// handleGPUsDevices serves GET /api/gpus/devices?class=&q=&limit=&offset=:
// bounded searchable/paginated node/device rows grouped by class on the UI,
// ordered problems first.
func (s *Server) handleGPUsDevices(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	// Devices only renders Node-level issues on DeviceRows and uses Classes solely
	// as its filter-dropdown catalog, so skip Pod issues and the fleet-wide owner
	// walk to avoid duplicate work and guarantee zero cross-owner Pod correlation.
	snap, coherent, ok := s.loadGPUClusterSnapshot(r, gpuSnapshotOptions{nodesOnlyIssues: true, includeDevices: true})
	if !ok {
		s.writeError(w, http.StatusServiceUnavailable, "Resource cache not available")
		return
	}
	if !coherent {
		s.writeError(w, http.StatusServiceUnavailable, "Cluster context changed while building GPU response; retry")
		return
	}
	q := r.URL.Query()
	classFilter := strings.TrimSpace(q.Get("class"))
	search := strings.ToLower(strings.TrimSpace(q.Get("q")))
	limit, offset := parseGPUPagination(q.Get("limit"), q.Get("offset"))

	unresolvedDemand := snap.hasClusterUnresolvedDRADemand()
	if !snap.model.Discovered {
		if !snap.stillCurrent(r.Context()) {
			s.writeError(w, http.StatusServiceUnavailable, "Cluster context changed while building GPU response; retry")
			return
		}
		s.writeJSON(w, GPUDevicesResponse{
			Context:          snap.clusterContext,
			GeneratedAt:      time.Now().UTC(),
			Discovered:       false,
			Items:            []gpus.DeviceRow{},
			Total:            0,
			Limit:            limit,
			Offset:           offset,
			HasMore:          false,
			Classes:          []gpus.AcceleratorClass{},
			Coverage:         snap.coverage,
			UnresolvedDemand: unresolvedDemand,
		})
		return
	}

	filtered := make([]gpus.DeviceRow, 0, len(snap.model.Devices))
	for _, dev := range snap.model.Devices {
		if classFilter != "" && dev.ClassID != classFilter {
			continue
		}
		if search != "" && !deviceMatchesSearch(dev, search) {
			continue
		}
		filtered = append(filtered, dev)
	}

	total := len(filtered)
	page, hasMore := slicePage(filtered, offset, limit)
	classesCatalog := make([]gpus.AcceleratorClass, len(snap.model.Classes))
	for i, c := range snap.model.Classes {
		c.AttentionCount = 0
		classesCatalog[i] = c
	}
	nodesReadable := snap.nodesState == gpus.SourceFull || snap.nodesState == gpus.SourcePartial
	nodeReadOnly := nodesReadable && !s.canRead(r, "", "nodes", "", "get")
	slicesReadable := snap.resourceSlicesState == gpus.SourceFull || snap.resourceSlicesState == gpus.SourcePartial || snap.resourceSlicesState == gpus.SourceSyncing
	sliceReadOnly := slicesReadable && !s.canRead(r, gpusDRAResourceSlice.Group, gpusDRAResourceSlice.Resource, "", "get")
	if !snap.stillCurrent(r.Context()) {
		s.writeError(w, http.StatusServiceUnavailable, "Cluster context changed while building GPU response; retry")
		return
	}
	s.writeJSON(w, GPUDevicesResponse{
		Context:          snap.clusterContext,
		GeneratedAt:      time.Now().UTC(),
		Discovered:       true,
		Items:            page,
		Total:            total,
		Limit:            limit,
		Offset:           offset,
		HasMore:          hasMore,
		Classes:          classesCatalog,
		Coverage:         snap.coverage,
		UnresolvedDemand: unresolvedDemand,
		NodeReadOnly:     nodeReadOnly,
		SliceReadOnly:    sliceReadOnly,
	})
}

// handleGPUsWorkloads serves GET /api/gpus/workloads?namespaces=&class=&q=&limit=&offset=:
// bounded searchable/paginated root GPU workloads, applying the Namespace
// Picker and resolving Pod owners via exact per-hop access-aware
// ControllerChain resolution so each Pod is counted once and unreadable
// controllers are never disclosed.
func (s *Server) handleGPUsWorkloads(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	q := r.URL.Query()
	requestedNamespaces := parseNamespaces(q)
	// Workloads only renders workload rows and uses Classes as a filter catalog;
	// skip Overview attention folding, DeviceRow materialization, and Node/out-of-scope
	// issue projection so search and pagination avoid unnecessary cluster-wide work.
	snap, coherent, ok := s.loadGPUClusterSnapshot(r, gpuSnapshotOptions{
		resolveRoots:        true,
		workloadsOnlyIssues: true,
		issueNamespaces:     requestedNamespaces,
		skipAttention:       true,
	})
	if !ok {
		s.writeError(w, http.StatusServiceUnavailable, "Resource cache not available")
		return
	}
	if !coherent {
		s.writeError(w, http.StatusServiceUnavailable, "Cluster context changed while building GPU response; retry")
		return
	}
	selectedNamespaces, refused := clampViewNamespaces(requestedNamespaces, snap.forcedNamespace)
	if refused {
		s.writeError(w, http.StatusForbidden, "namespace is outside Radar's namespace scope")
		return
	}
	classFilter := strings.TrimSpace(q.Get("class"))
	vclusterFilter := strings.TrimSpace(q.Get("vcluster"))
	search := strings.ToLower(strings.TrimSpace(q.Get("q")))
	limit, offset := parseGPUPagination(q.Get("limit"), q.Get("offset"))

	scopedPodUnresolved := hasUnresolvedDRAInScope(snap.model.UnresolvedDRAPodNamespaces, selectedNamespaces) ||
		hasUnresolvedDRAInScope(snap.model.UnresolvedBoundDRAPodNamespaces, selectedNamespaces)
	if !snap.model.Discovered {
		undiscoveredUnresolved := scopedPodUnresolved
		if len(selectedNamespaces) == 0 {
			undiscoveredUnresolved = snap.hasClusterUnresolvedDRADemand()
		}
		if !snap.stillCurrent(r.Context()) {
			s.writeError(w, http.StatusServiceUnavailable, "Cluster context changed while building GPU response; retry")
			return
		}
		s.writeJSON(w, GPUWorkloadsResponse{
			Context:            snap.clusterContext,
			GeneratedAt:        time.Now().UTC(),
			Discovered:         false,
			Items:              []GPUWorkloadRow{},
			Total:              0,
			VisibleTotal:       0,
			Limit:              limit,
			Offset:             offset,
			HasMore:            false,
			Classes:            []gpus.AcceleratorClass{},
			VClusters:          []accelerators.VClusterRef{},
			SelectedNamespaces: nonNilStrings(selectedNamespaces),
			ForcedNamespace:    snap.forcedNamespace,
			UnresolvedDemand:   undiscoveredUnresolved,
			Coverage:           snap.coverage,
		})
		return
	}

	classResourceKey := ""
	if classFilter != "" {
		for _, c := range snap.model.Classes {
			if c.ID == classFilter {
				classResourceKey = c.ResourceKey
				break
			}
		}
	}

	// Scope Pod aggregation to selectedNamespaces BEFORE rolling up into
	// controller roots so cluster-scoped controllers never leak Pod counts,
	// requests, or nodes from unselected namespaces.
	visibleTotal := countResolvedWorkloadsInNamespaces(snap.resolvedRoots, nil)
	scopedRows := aggregateGPUWorkloads(snap, snap.resolvedRoots, selectedNamespaces)
	// Compute the vCluster filter catalog AFTER namespace/RBAC restriction and
	// BEFORE ?vcluster= / ?class= / ?q= filtering and pagination so the filter
	// menu reflects every vCluster in the caller's visible scope.
	vclusters := collectVisibleVClusters(scopedRows)
	filtered := make([]GPUWorkloadRow, 0, len(scopedRows))
	for _, row := range scopedRows {
		if classFilter != "" && !workloadMatchesClass(row, classFilter, classResourceKey) {
			continue
		}
		if vclusterFilter != "" && !workloadMatchesVCluster(row, vclusterFilter) {
			continue
		}
		if search != "" && !workloadMatchesSearch(row, search) {
			continue
		}
		filtered = append(filtered, row)
	}

	total := len(filtered)
	page, hasMore := slicePage(filtered, offset, limit)
	if !snap.stillCurrent(r.Context()) {
		s.writeError(w, http.StatusServiceUnavailable, "Cluster context changed while building GPU response; retry")
		return
	}
	s.writeJSON(w, GPUWorkloadsResponse{
		Context:            snap.clusterContext,
		GeneratedAt:        time.Now().UTC(),
		Discovered:         true,
		Items:              page,
		Total:              total,
		VisibleTotal:       visibleTotal,
		Limit:              limit,
		Offset:             offset,
		HasMore:            hasMore,
		Classes:            snap.model.Classes,
		VClusters:          vclusters,
		SelectedNamespaces: nonNilStrings(selectedNamespaces),
		ForcedNamespace:    snap.forcedNamespace,
		UnresolvedDemand:   scopedPodUnresolved,
		Coverage:           snap.coverage,
	})
}

func (snap *gpuClusterSnapshot) hasClusterUnresolvedDRADemand() bool {
	return snap.model.HasUnresolvedKueueDRADemand ||
		len(snap.model.UnresolvedDRAPodNamespaces) > 0 ||
		len(snap.model.UnresolvedBoundDRAPodNamespaces) > 0
}

func hasUnresolvedDRAInScope(unresolvedNS map[string]bool, selectedNamespaces []string) bool {
	if len(unresolvedNS) == 0 {
		return false
	}
	if len(selectedNamespaces) == 0 {
		return true
	}
	for _, ns := range selectedNamespaces {
		if unresolvedNS[ns] {
			return true
		}
	}
	return false
}

func parseGPUPagination(limitStr, offsetStr string) (limit, offset int) {
	limit = gpusDefaultPageLimit
	if v, err := strconv.Atoi(strings.TrimSpace(limitStr)); err == nil && v > 0 {
		limit = min(v, gpusMaxPageLimit)
	}
	if v, err := strconv.Atoi(strings.TrimSpace(offsetStr)); err == nil && v > 0 {
		offset = v
	}
	return limit, offset
}

func slicePage[T any](items []T, offset, limit int) ([]T, bool) {
	if offset >= len(items) {
		return []T{}, false
	}
	end := min(offset+limit, len(items))
	return items[offset:end], end < len(items)
}

func clampViewNamespaces(namespaces []string, forced string) ([]string, bool) {
	if forced == "" {
		return namespaces, false
	}
	if len(namespaces) == 0 {
		return []string{forced}, false
	}
	if slices.Contains(namespaces, forced) {
		return []string{forced}, false
	}
	return nil, true
}

func nonNilStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	return append([]string{}, in...)
}

func sortedCopy(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := append([]string{}, in...)
	sort.Strings(out)
	return out
}

func scopedSourceComplete(state gpus.SourceState, cov integration.KindCoverage, selectedNamespaces []string, optional bool) bool {
	if optional && (state == "" || state == gpus.SourceNotInstalled) {
		return true
	}
	if state == gpus.SourceFull {
		return true
	}
	if state != gpus.SourcePartial || len(selectedNamespaces) == 0 {
		return false
	}
	for _, ns := range selectedNamespaces {
		if !slices.Contains(cov.AllowedNamespaces, ns) ||
			slices.Contains(cov.DeniedNamespaces, ns) ||
			slices.Contains(cov.UncachedNamespaces, ns) {
			return false
		}
	}
	return true
}
