package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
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
	appsv1listers "k8s.io/client-go/listers/apps/v1"

	"github.com/skyhook-io/radar/internal/connectionruntime"
	"github.com/skyhook-io/radar/internal/integration"
	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/internal/k8s"
	prometheuspkg "github.com/skyhook-io/radar/internal/prometheus"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/pkg/accelerators"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/resourceid"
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
	Context    string `json:"context"`
	Discovered bool   `json:"discovered"`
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
	DiscoverySources         []accelerators.DiscoverySource      `json:"discoverySources"`
	ForcedNamespace          string                              `json:"forcedNamespace,omitempty"`
	Coverage                 map[string]integration.KindCoverage `json:"coverage"`
	PhysicalInventory        accelerators.PhysicalGPUInventory   `json:"physicalInventory"`
	Classes                  []accelerators.AcceleratorClass     `json:"classes"`
	Attention                []accelerators.AttentionItem        `json:"attention"`
	AttentionTotal           int                                 `json:"attentionTotal"`
	AttentionLowerBound      bool                                `json:"attentionLowerBound"`
	DeviceAttentionCount     int                                 `json:"deviceAttentionCount"`
	WorkloadAttentionCount   int                                 `json:"workloadAttentionCount"`
	Waiting                  accelerators.WaitingSummary         `json:"waiting"`
	Prometheus               *GPUPrometheusStatus                `json:"prometheus,omitempty"`
	Stack                    *[]accelerators.StackComponent      `json:"stack,omitempty"`
	WorkloadsInScope         *GPUWorkloadsScopeSummary           `json:"workloadsInScope,omitempty"`
	Holders                  *GPUOverviewHolders                 `json:"holders,omitempty"`
	NodeReadOnly             bool                                `json:"nodeReadOnly,omitempty"`
	CapacityDemandAccessible bool                                `json:"capacityDemandAccessible"`
	UnresolvedDemand         bool                                `json:"unresolvedDemand,omitempty"`
	UnresolvedBoundDemand    bool                                `json:"unresolvedBoundDemand,omitempty"`
}

// GPUDevicesResponse is GET /api/gpus/devices.
type GPUDevicesResponse struct {
	Context          string                              `json:"context"`
	GeneratedAt      time.Time                           `json:"generatedAt"`
	Discovered       bool                                `json:"discovered"`
	Items            []accelerators.DeviceRow            `json:"items"`
	Total            int                                 `json:"total"`
	Limit            int                                 `json:"limit"`
	Offset           int                                 `json:"offset"`
	HasMore          bool                                `json:"hasMore"`
	Classes          []accelerators.AcceleratorClass     `json:"classes"`
	Coverage         map[string]integration.KindCoverage `json:"coverage"`
	UnresolvedDemand bool                                `json:"unresolvedDemand,omitempty"`
	NodeReadOnly     bool                                `json:"nodeReadOnly,omitempty"`
	SliceReadOnly    bool                                `json:"sliceReadOnly,omitempty"`
}

// GPUWorkloadRequestEntry carries one unit-honest accelerator request on a workload.
// ClassID and Product are omitted when no class resolved (e.g. unscheduled Pods).
type GPUWorkloadRequestEntry struct {
	ID              string                   `json:"id,omitempty"`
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
}

// GPUWorkloadStatus summarizes the aggregate health of a GPU workload's Pods.
type GPUWorkloadStatus string

const (
	GPUWorkloadStatusRunning  GPUWorkloadStatus = "running"
	GPUWorkloadStatusPending  GPUWorkloadStatus = "pending"
	GPUWorkloadStatusDegraded GPUWorkloadStatus = "degraded"
)

// GPUWorkloadRow is one aggregated root workload in /gpus/workloads.
// Nodes carries a sorted preview of up to 5 bound node names while NodeCount
// reports all distinct bound nodes (and ?q= searches the full node set).
type GPUWorkloadRow struct {
	ID          string                       `json:"id"`
	Ref         GPUWorkloadRef               `json:"ref"`
	PodCount    int                          `json:"podCount"`
	RunningPods int                          `json:"runningPods"`
	PendingPods int                          `json:"pendingPods"`
	UnknownPods int                          `json:"unknownPods"`
	Status      GPUWorkloadStatus            `json:"status"`
	Requests    []GPUWorkloadRequestEntry    `json:"requests"`
	Nodes       []string                     `json:"nodes"`
	NodeCount   int                          `json:"nodeCount"`
	Issues      []accelerators.AttentionItem `json:"issues"`
	allNodes    []string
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
	Classes            []accelerators.AcceleratorClass     `json:"classes"`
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
	nodesState          accelerators.SourceState
	pods                []*corev1.Pod
	podsState           accelerators.SourceState
	kueueWorkloads      []*unstructured.Unstructured
	kueueWorkloadsState accelerators.SourceState
	resourceSlices      []*unstructured.Unstructured
	resourceSlicesState accelerators.SourceState
	parsedDRA           *accelerators.DRAInventory
	resourceClaims      []*unstructured.Unstructured
	resourceClaimsState accelerators.SourceState
	gpuClaimDrivers     map[string]string
	issues              []accelerators.AttentionInput
	prometheus          *GPUPrometheusStatus
	stack               *[]accelerators.StackComponent
	model               accelerators.WorkspaceModel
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
	resp := func(discovered bool) (*GPUWorkspaceSidebarResponse, bool, bool) {
		return &GPUWorkspaceSidebarResponse{
			Context:    snap.clusterContext,
			Discovered: discovered,
		}, snap.stillCurrent(r.Context()), true
	}

	// 1. Nodes (cheapest check; early exit on first positive GPU allocatable or capacity).
	nodes, _, _ := s.readGPUNodes(r, snap.cache)
	for _, node := range nodes {
		if node == nil {
			continue
		}
		for name, qty := range node.Status.Allocatable {
			if accelerators.IsGPUCountKey(string(name)) && qty.Value() > 0 {
				return resp(true)
			}
		}
		for name, qty := range node.Status.Capacity {
			if accelerators.IsGPUCountKey(string(name)) && qty.Value() > 0 {
				return resp(true)
			}
		}
	}

	// 2. Active Pods requesting GPUs.
	pods, _, _ := s.readGPUPods(r, snap.cache, snap.clusterScope)
	for _, pod := range pods {
		if pod == nil || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		for k := range accelerators.EffectivePodAcceleratorRequests(pod) {
			if accelerators.IsGPUCountKey(k) {
				return resp(true)
			}
		}
	}

	// 3. Optional DRA ResourceSlices (current pool generation), allocated DRA
	// ResourceClaims, and active Kueue Workloads.
	budget := newSyncBudget(r.Context())
	budget.bound, budget.discovery, budget.dynamicCache, budget.readOnly = true, snap.discovery, snap.dynamicCache, true

	slicesList, _, _ := s.readOptionalGPUKind(r, snap.cache, snap.discovery, gpusDRAResourceSlice, nil, budget)
	parsedDRA := accelerators.ParseDRASlices(slicesList)
	if parsedDRA.HasSlices() || parsedDRA.Incomplete {
		return resp(true)
	}

	claims, _, _ := s.readOptionalGPUKind(r, snap.cache, snap.discovery, gpusDRAResourceClaim, snap.clusterScope, budget)
	for _, claim := range claims {
		if accelerators.IsGPUResourceClaim(claim) {
			return resp(true)
		}
	}

	kueueWorkloads, _, _ := s.readOptionalGPUKind(r, snap.cache, snap.discovery, gpusKueueWorkloadKind, snap.clusterScope, budget)
	for _, wl := range kueueWorkloads {
		if accelerators.KueueWorkloadRequestsGPU(wl) {
			return resp(true)
		}
	}

	return resp(false)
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
	snap.parsedDRA = accelerators.ParseDRASlices(snap.resourceSlices)
	if snap.resourceSlicesState == accelerators.SourceFull && snap.parsedDRA.Incomplete {
		snap.resourceSlicesState = accelerators.SourceSyncing
		snap.coverage["resourceSlices"] = integration.KindCoverage{State: integration.KindCoverageSyncing}
	}
	snap.resourceClaims, snap.resourceClaimsState, snap.coverage["resourceClaims"] = s.readOptionalGPUKind(r, snap.cache, snap.discovery, gpusDRAResourceClaim, snap.clusterScope, budget)
	snap.gpuClaimDrivers = accelerators.GPUClaimDrivers(snap.resourceClaims)

	baseInput := accelerators.WorkspaceInput{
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
	if !accelerators.HasGPUEvidence(baseInput) {
		snap.model = accelerators.BuildWorkspace(baseInput)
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
				workloadSubjects[accelerators.SubjectKey(ref.Group, ref.Kind, ref.Namespace, ref.Name)] = true
			}
		}
	}

	// Surface caller-visible Radar Issues (memoized per cache identity, filtered
	// down to GPU subjects before per-user authorization).
	issuesList, issuesCoherent := s.loadGPUAttentionIssues(r, snap, workloadSubjects, opts.nodesOnlyIssues, opts.workloadsOnlyIssues, opts.issueNamespaces)
	if !issuesCoherent {
		return snap, false, true
	}
	snap.issues = issuesList

	if opts.includeTelemetry {
		p := gpuPrometheusStatus(r.Context())
		snap.prometheus = &p
	}
	if opts.includeStack {
		daemonSets, dsState, dsCov := s.readGPUDaemonSets(r, snap.cache, snap.clusterScope)
		snap.coverage["daemonSets"] = dsCov
		if dsState == accelerators.SourceFull || dsState == accelerators.SourcePartial {
			stack := accelerators.SummarizeGPUStack(daemonSets)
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
	snap.model = accelerators.BuildWorkspace(baseInput)

	return snap, snap.stillCurrent(r.Context()), true
}

func (s *Server) readGPUNodes(r *http.Request, cache *k8s.ResourceCache) ([]*corev1.Node, accelerators.SourceState, integration.KindCoverage) {
	if !s.canRead(r, "", "nodes", "", "list") {
		return nil, accelerators.SourceDenied, integration.KindCoverage{State: integration.KindCoverageDenied}
	}
	if cache == nil || cache.Nodes() == nil {
		return nil, accelerators.SourceUncached, integration.KindCoverage{State: integration.KindCoverageUncached}
	}
	switch cache.AssessKindRead("nodes", nil).Readiness {
	case k8s.KindPending:
		return nil, accelerators.SourceSyncing, integration.KindCoverage{State: integration.KindCoverageSyncing}
	case k8s.KindFailed:
		return nil, accelerators.SourceError, integration.KindCoverage{State: integration.KindCoverageError}
	case k8s.KindUnavailable:
		return nil, accelerators.SourceUncached, integration.KindCoverage{State: integration.KindCoverageUncached}
	}
	nodes, err := cache.Nodes().List(labels.Everything())
	if err != nil {
		return nil, accelerators.SourceError, integration.KindCoverage{State: integration.KindCoverageError}
	}
	return nodes, accelerators.SourceFull, integration.KindCoverage{State: integration.KindCoverageFull}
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

func listDaemonSetsScoped(lister appsv1listers.DaemonSetLister, namespaces []string) []*appsv1.DaemonSet {
	if lister == nil {
		return nil
	}
	// nil = all namespaces; non-nil empty = no namespace access (never cluster-wide).
	if namespaces == nil {
		items, _ := lister.List(labels.Everything())
		return items
	}
	var out []*appsv1.DaemonSet
	for _, ns := range namespaces {
		items, _ := lister.DaemonSets(ns).List(labels.Everything())
		out = append(out, items...)
	}
	return out
}

func (s *Server) readGPUDaemonSets(r *http.Request, cache *k8s.ResourceCache, scope []string) ([]*appsv1.DaemonSet, accelerators.SourceState, integration.KindCoverage) {
	allowed, denied, partial, ok := s.listScopeWithCandidates(r, scope, "apps", "daemonsets", gpuKnownNamespacesFor(cache, "daemonsets"))
	if !ok {
		return nil, accelerators.SourceDenied, integration.KindCoverage{State: integration.KindCoverageDenied, DeniedNamespaces: denied}
	}
	if cache == nil || cache.DaemonSets() == nil {
		return nil, accelerators.SourceUncached, integration.KindCoverage{State: integration.KindCoverageUncached}
	}
	assessment := cache.AssessKindRead("daemonsets", allowed)
	if len(assessment.Uncovered) > 0 && allowed != nil && len(assessment.Uncovered) == len(allowed) {
		return nil, accelerators.SourceUncached, integration.KindCoverage{
			State:              integration.KindCoverageUncached,
			DeniedNamespaces:   denied,
			UncachedNamespaces: sortedCopy(assessment.Uncovered),
		}
	}
	hasUsable := (assessment.AllNamespaces && assessment.TargetReadiness() == k8s.KindReady) || len(assessment.Read) > 0
	if !hasUsable {
		switch assessment.TargetReadiness() {
		case k8s.KindPending:
			return nil, accelerators.SourceSyncing, integration.KindCoverage{State: integration.KindCoverageSyncing}
		case k8s.KindFailed:
			return nil, accelerators.SourceError, integration.KindCoverage{State: integration.KindCoverageError}
		case k8s.KindUnavailable:
			return nil, accelerators.SourceUncached, integration.KindCoverage{State: integration.KindCoverageUncached}
		}
	}
	items := listDaemonSetsScoped(cache.DaemonSets(), assessment.Read)
	if allowed == nil && !partial && assessment.Complete && assessment.AllNamespaces {
		return items, accelerators.SourceFull, integration.KindCoverage{State: integration.KindCoverageFull}
	}
	cov := integration.KindCoverage{
		State:             integration.KindCoveragePartial,
		DeniedNamespaces:  denied,
		AllowedNamespaces: sortedCopy(assessment.Read),
	}
	if scope != nil && len(assessment.Uncovered) > 0 {
		cov.UncachedNamespaces = sortedCopy(assessment.Uncovered)
	}
	return items, accelerators.SourcePartial, cov
}

func (s *Server) readGPUPods(r *http.Request, cache *k8s.ResourceCache, scope []string) ([]*corev1.Pod, accelerators.SourceState, integration.KindCoverage) {
	allowed, denied, partial, ok := s.listScopeWithCandidates(r, scope, "", "pods", gpuKnownNamespaces(cache))
	if !ok {
		return nil, accelerators.SourceDenied, integration.KindCoverage{State: integration.KindCoverageDenied, DeniedNamespaces: denied}
	}
	if cache == nil || cache.Pods() == nil {
		return nil, accelerators.SourceUncached, integration.KindCoverage{State: integration.KindCoverageUncached}
	}
	assessment := cache.AssessKindRead("pods", allowed)
	if len(assessment.Uncovered) > 0 && allowed != nil && len(assessment.Uncovered) == len(allowed) {
		return nil, accelerators.SourceUncached, integration.KindCoverage{
			State:              integration.KindCoverageUncached,
			DeniedNamespaces:   denied,
			UncachedNamespaces: sortedCopy(assessment.Uncovered),
		}
	}
	// Preserve individually synced namespaces when another namespace informer is
	// still loading or failed; for unpartitioned cluster-wide reads
	// (AllNamespaces), require KindReady so a cold-start syncing informer never
	// falls through as partial.
	hasUsablePods := (assessment.AllNamespaces && assessment.TargetReadiness() == k8s.KindReady) || len(assessment.Read) > 0
	if !hasUsablePods {
		switch assessment.TargetReadiness() {
		case k8s.KindPending:
			return nil, accelerators.SourceSyncing, integration.KindCoverage{State: integration.KindCoverageSyncing}
		case k8s.KindFailed:
			return nil, accelerators.SourceError, integration.KindCoverage{State: integration.KindCoverageError}
		case k8s.KindUnavailable:
			return nil, accelerators.SourceUncached, integration.KindCoverage{State: integration.KindCoverageUncached}
		}
	}
	pods := readscope.ListPodsScoped(cache.Pods(), assessment.Read)
	if allowed == nil && !partial && assessment.Complete && assessment.AllNamespaces {
		return pods, accelerators.SourceFull, integration.KindCoverage{State: integration.KindCoverageFull}
	}
	cov := integration.KindCoverage{
		State:             integration.KindCoveragePartial,
		DeniedNamespaces:  denied,
		AllowedNamespaces: sortedCopy(assessment.Read),
	}
	if scope != nil && len(assessment.Uncovered) > 0 {
		cov.UncachedNamespaces = sortedCopy(assessment.Uncovered)
	}
	return pods, accelerators.SourcePartial, cov
}

func (s *Server) readOptionalGPUKind(
	r *http.Request,
	cache *k8s.ResourceCache,
	discovery *k8s.ResourceDiscovery,
	kind integration.WorkspaceKind,
	scope []string,
	budget *syncBudget,
) ([]*unstructured.Unstructured, accelerators.SourceState, integration.KindCoverage) {
	if discovery == nil {
		return nil, accelerators.SourceSyncing, integration.KindCoverage{State: integration.KindCoverageSyncing}
	}
	if _, ok := discovery.GetGVRWithGroup(kind.Kind, kind.Group); !ok {
		if discovery.LastRefreshFailed() || discovery.GroupHadPartialDiscovery(kind.Group) {
			return nil, accelerators.SourceSyncing, integration.KindCoverage{State: integration.KindCoverageSyncing}
		}
		return nil, accelerators.SourceNotInstalled, integration.KindCoverage{State: integration.KindCoverageNotInstalled}
	}
	access, items := s.readWorkspaceKindAmong(r, cache, kind, scope, []string{kind.Group}, budget, gpuKnownNamespaces(cache), !kind.ClusterScoped)
	cov := access.Coverage()
	return items, sourceStateFromCoverage(cov.State), cov
}

func sourceStateFromCoverage(state string) accelerators.SourceState {
	switch state {
	case integration.KindCoverageFull:
		return accelerators.SourceFull
	case integration.KindCoveragePartial:
		return accelerators.SourcePartial
	case integration.KindCoverageDenied:
		return accelerators.SourceDenied
	case integration.KindCoverageSyncing:
		return accelerators.SourceSyncing
	case integration.KindCoverageUncached:
		return accelerators.SourceUncached
	case integration.KindCoverageError:
		return accelerators.SourceError
	default:
		return accelerators.SourceNotInstalled
	}
}

func (s *Server) loadGPUAttentionIssues(
	r *http.Request,
	snap *gpuClusterSnapshot,
	workloadSubjects map[string]bool,
	nodesOnly bool,
	workloadsOnly bool,
	issueNamespaces []string,
) ([]accelerators.AttentionInput, bool) {
	// Pre-filter to GPU-relevant subjects BEFORE running per-user SAR checks so
	// unrelated cluster issues never burn authorization checks. Include both
	// extended-resource GPU nodes and DRA-only GPU nodes.
	relevantSubjects := map[string]bool{}
	if !workloadsOnly {
		for _, node := range snap.nodes {
			if node != nil && len(accelerators.ClassifyNode(node)) > 0 {
				relevantSubjects[accelerators.SubjectKey("", "Node", "", node.Name)] = true
			}
		}
		if snap.parsedDRA != nil {
			for _, nodeName := range snap.parsedDRA.NodeNames {
				relevantSubjects[accelerators.SubjectKey("", "Node", "", nodeName)] = true
			}
		}
	}
	for _, pod := range snap.pods {
		if pod == nil || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		if workloadsOnly && len(issueNamespaces) > 0 && !slices.Contains(issueNamespaces, pod.Namespace) {
			continue
		}
		hasGPU := len(accelerators.PodGPUClaimKeys(pod, snap.gpuClaimDrivers)) > 0
		if !hasGPU {
			for k := range accelerators.EffectivePodAcceleratorRequests(pod) {
				if accelerators.IsGPUCountKey(k) {
					hasGPU = true
					break
				}
			}
		}
		if hasGPU {
			if !nodesOnly {
				relevantSubjects[accelerators.SubjectKey("", "Pod", pod.Namespace, pod.Name)] = true
			}
			// Include the bound Node even when its device plugin stopped advertising
			// extended GPU keys so NotReady/hardware findings on faulted GPU nodes
			// never disappear from Needs attention or Devices.
			if !workloadsOnly && pod.Spec.NodeName != "" && (snap.nodesState == accelerators.SourceFull || snap.nodesState == accelerators.SourcePartial) {
				relevantSubjects[accelerators.SubjectKey("", "Node", "", pod.Spec.NodeName)] = true
			}
		}
	}
	if !nodesOnly {
		if workloadsOnly && len(issueNamespaces) > 0 {
			for podKey, ref := range snap.resolvedRoots {
				ns, _, _ := strings.Cut(podKey, "/")
				if slices.Contains(issueNamespaces, ns) && (ref.Group != "" || ref.Kind != "Pod") {
					relevantSubjects[accelerators.SubjectKey(ref.Group, ref.Kind, ref.Namespace, ref.Name)] = true
				}
			}
		} else {
			for key := range workloadSubjects {
				relevantSubjects[key] = true
			}
		}
	}
	if len(relevantSubjects) == 0 {
		return nil, true
	}

	// Evaluate attention across the caller's cluster-wide readable namespaces
	// (respecting any --namespace-scope pin) independently of the Namespace
	// Picker so Overview and Devices always agree.
	allowedNamespaces := s.getUserNamespaces(r, snap.clusterScope)
	visible, ok := s.memoizedVisibleIssuesForSubjects(
		r,
		snap.conn,
		snap.clusterContext,
		snap.cache,
		snap.dynamicCache,
		snap.discovery,
		accelerators.SubjectKey,
		relevantSubjects,
		allowedNamespaces,
		func() bool { return snap.stillCurrent(r.Context()) },
	)
	if !ok {
		return nil, false
	}
	out := make([]accelerators.AttentionInput, 0, len(visible))
	for _, iss := range visible {
		title := strings.TrimSpace(iss.Cause)
		if title == "" {
			title = strings.TrimSpace(iss.Message)
		}
		if title == "" {
			title = iss.Reason
		}
		category := accelerators.AttentionWorkload
		if iss.Group == "" && iss.Kind == "Node" && iss.Namespace == "" {
			category = accelerators.AttentionDevice
		}
		itemID := iss.ID
		var groupKey, ownerKind, ownerGroup, ownerNamespace, ownerName string
		var issueTarget *accelerators.AttentionTarget
		if iss.Group == "" && iss.Kind == "Pod" {
			// Use the per-hop get-authorized controller root from resolvedRoots
			// rather than iss.Owner so Overview never exposes or folds across a
			// controller boundary that /gpus/workloads withholds from this caller.
			if root, ok := snap.resolvedRoots[iss.Namespace+"/"+iss.Name]; ok && !(root.Group == "" && root.Kind == "Pod") {
				ownerKind = root.Kind
				ownerGroup = root.Group
				ownerNamespace = root.Namespace
				ownerName = root.Name
				if iss.Owner.Kind != root.Kind || iss.Owner.Group != root.Group || iss.Owner.Namespace != root.Namespace || iss.Owner.Name != root.Name {
					// When the authorized root diverges from the Issue's own owner
					// (e.g. Deployment denied → ReplicaSet, or deeper CRD root),
					// rebind the identity onto the authorized root via the shared
					// Issues discriminator so equivalent single-cause reasons still
					// fold together without correlating across the hidden parent,
					// and route /issues through the readable Pod.
					rebound := iss
					rebound.Owner = issues.Ref{
						Group:     root.Group,
						Kind:      root.Kind,
						Namespace: root.Namespace,
						Name:      root.Name,
					}
					issues.RebindIdentity(&rebound)
					itemID = "redacted:" + rebound.ID
					issueTarget = &accelerators.AttentionTarget{
						Kind:      "Pod",
						Namespace: iss.Namespace,
						Name:      iss.Name,
					}
				}
				// Only supply an explicit GroupKey when no canonical or rebound
				// ID exists; otherwise let Radar's canonical ID (including
				// JobSeries folding) or rebound ID govern grouping 1:1 with /issues.
				if itemID == "" {
					groupKey = accelerators.SubjectKey(root.Group, root.Kind, root.Namespace, root.Name)
				}
			} else if snap.resolvedRoots != nil {
				if iss.Owner.Kind != "" {
					// Authorized chain stopped at Pod while the Issue carried an
					// unwalked owner: rebind identity onto the Pod itself so rows
					// never share a hidden-owner correlation ID.
					rebound := iss
					rebound.Owner = issues.Ref{}
					issues.RebindIdentity(&rebound)
					itemID = "redacted:" + rebound.ID
				}
				if itemID == "" {
					groupKey = accelerators.SubjectKey("", "Pod", iss.Namespace, iss.Name)
				}
			}
		} else if itemID == "" {
			groupKey = accelerators.SubjectKey(iss.Group, iss.Kind, iss.Namespace, iss.Name)
		}
		out = append(out, accelerators.AttentionInput{
			Item: accelerators.AttentionItem{
				ID:        itemID,
				Severity:  iss.Severity,
				Reason:    iss.Reason,
				Title:     title,
				Message:   iss.Message,
				Kind:      iss.Kind,
				Group:     iss.Group,
				Namespace: iss.Namespace,
				Name:      iss.Name,
				Category:  category,
			},
			GroupKey:       groupKey,
			OwnerKind:      ownerKind,
			OwnerGroup:     ownerGroup,
			OwnerNamespace: ownerNamespace,
			OwnerName:      ownerName,
			IssueTarget:    issueTarget,
		})
	}
	return out, true
}

func gpuPrometheusStatus(ctx context.Context) GPUPrometheusStatus {
	client, err := connectionruntime.Capture(ctx).MetricsClient()
	if err != nil {
		if errors.Is(err, prometheuspkg.ErrPrometheusUnavailable) {
			return GPUPrometheusStatus{
				State:  string(prometheuspkg.AvailabilityAbsent),
				Detail: "Prometheus is not connected. Live DCGM Exporter GPU utilization is not shown in this view yet.",
			}
		}
		return GPUPrometheusStatus{
			State:  string(prometheuspkg.AvailabilityConfiguredFailed),
			Detail: "Prometheus is configured but currently unreachable; live GPU activity is unavailable.",
		}
	}
	return gpuPrometheusStatusForClient(ctx, client)
}

const gpuPrometheusStateUnknown = "unknown"

func gpuPrometheusStatusForClient(ctx context.Context, client *prometheuspkg.Client) GPUPrometheusStatus {
	probeCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()

	// Hub metrics relay: use the client's actual relay flag (never informational
	// local source notes such as OpenObserve) and run the bounded, rate-limited
	// CheckStatus health check so an idle relay doesn't stay green on stale state.
	if client.HasRelay() {
		status := client.CheckStatus(probeCtx)
		if probeCtx.Err() != nil {
			return GPUPrometheusStatus{
				State:  gpuPrometheusStateUnknown,
				Detail: "Prometheus metrics relay health check did not finish within the overview budget; status is currently unverified.",
			}
		}
		if !status.Connected || (status.Source != nil && status.Source.Unavailable) {
			return GPUPrometheusStatus{
				State:  string(prometheuspkg.AvailabilityConfiguredFailed),
				Detail: "Prometheus metrics relay is configured but currently unavailable; live GPU activity is unavailable.",
			}
		}
		return GPUPrometheusStatus{
			State:  string(prometheuspkg.AvailabilityConnected),
			Detail: "Prometheus is connected; live DCGM Exporter GPU utilization is not queried in this view yet.",
		}
	}

	if client.GetStatus().Discovering {
		return GPUPrometheusStatus{
			State:  gpuPrometheusStateUnknown,
			Detail: "Prometheus discovery is still in progress; live GPU utilization status is not yet verified.",
		}
	}

	state := client.Availability(probeCtx)
	switch state.State {
	case prometheuspkg.AvailabilityConnected:
		return GPUPrometheusStatus{
			State:  string(prometheuspkg.AvailabilityConnected),
			Detail: "Prometheus is connected; live DCGM Exporter GPU utilization is not queried in this view yet.",
		}
	case prometheuspkg.AvailabilityConfiguredFailed:
		if errors.Is(state.Err, context.DeadlineExceeded) || errors.Is(state.Err, context.Canceled) {
			return GPUPrometheusStatus{
				State:  gpuPrometheusStateUnknown,
				Detail: "Prometheus connectivity check did not finish within the overview budget; live GPU utilization status is currently unverified.",
			}
		}
		return GPUPrometheusStatus{
			State:  string(prometheuspkg.AvailabilityConfiguredFailed),
			Detail: "Prometheus is configured but currently unreachable; live GPU activity is unavailable.",
		}
	default:
		if errors.Is(state.Err, context.DeadlineExceeded) || errors.Is(state.Err, context.Canceled) || probeCtx.Err() != nil {
			return GPUPrometheusStatus{
				State:  gpuPrometheusStateUnknown,
				Detail: "Prometheus connectivity check did not finish within the overview budget; live GPU utilization status is currently unverified.",
			}
		}
		return GPUPrometheusStatus{
			State:  string(prometheuspkg.AvailabilityAbsent),
			Detail: "Prometheus is not connected. Live DCGM Exporter GPU utilization is not shown in this view yet.",
		}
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

	nodesReadable := snap.nodesState == accelerators.SourceFull || snap.nodesState == accelerators.SourcePartial
	nodeReadOnly := nodesReadable && !s.canRead(r, "", "nodes", "", "get")
	// /capacity/demand only renders actionable Karpenter demand when Karpenter
	// NodePools are discovered AND readable by the caller (and not watch-denied
	// in the cache). Read discovery + existing cache observation only — never
	// start a Karpenter watch from the GPU read path. On Karpenter-less or
	// denied clusters, the UI falls back to /capacity Overview instead of
	// landing on a "Karpenter not detected" or 403 screen.
	capacityDemandAccessible := false
	if snap.model.Discovered && snap.discovery != nil && s.canRead(r, "", "nodes", "", "list") {
		if gvr, found := snap.discovery.GetGVRWithGroup(karpenterNodePoolKind, karpenterGroup); found && s.canListNodePools(r) {
			watchDenied := snap.dynamicCache != nil && snap.dynamicCache.Observation(gvr).State == k8score.DynamicObservationDenied
			capacityDemandAccessible = !watchDenied
		}
	}
	kueueUnresolvedDRA := snap.kueueWorkloadsState == accelerators.SourceFull &&
		snap.model.Waiting.KueueAwaitingWorkloads != nil &&
		snap.model.Waiting.KueueAwaitingWorkloads.Certainty == accelerators.CertaintyLowerBound
	unresolvedDemand := kueueUnresolvedDRA ||
		len(snap.model.UnresolvedDRAPodNamespaces) > 0 ||
		len(snap.model.UnresolvedBoundDRAPodNamespaces) > 0
	classes := snap.model.Classes
	if nodeReadOnly && len(classes) > 0 {
		trimmed := make([]accelerators.AcceleratorClass, len(classes))
		copy(trimmed, classes)
		for i := range trimmed {
			trimmed[i].SingleNodeName = ""
		}
		classes = trimmed
	}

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
		UnresolvedBoundDemand:    len(snap.model.UnresolvedBoundDRAPodNamespaces) > 0,
	}
	if !snap.stillCurrent(r.Context()) {
		s.writeError(w, http.StatusServiceUnavailable, "Cluster context changed while building GPU response; retry")
		return
	}
	s.writeJSON(w, resp)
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

	kueueUnresolvedDRA := snap.kueueWorkloadsState == accelerators.SourceFull &&
		snap.model.Waiting.KueueAwaitingWorkloads != nil &&
		snap.model.Waiting.KueueAwaitingWorkloads.Certainty == accelerators.CertaintyLowerBound
	unresolvedDemand := kueueUnresolvedDRA ||
		len(snap.model.UnresolvedDRAPodNamespaces) > 0 ||
		len(snap.model.UnresolvedBoundDRAPodNamespaces) > 0
	if !snap.model.Discovered {
		if !snap.stillCurrent(r.Context()) {
			s.writeError(w, http.StatusServiceUnavailable, "Cluster context changed while building GPU response; retry")
			return
		}
		s.writeJSON(w, GPUDevicesResponse{
			Context:          snap.clusterContext,
			GeneratedAt:      time.Now().UTC(),
			Discovered:       false,
			Items:            []accelerators.DeviceRow{},
			Total:            0,
			Limit:            limit,
			Offset:           offset,
			HasMore:          false,
			Classes:          []accelerators.AcceleratorClass{},
			Coverage:         snap.coverage,
			UnresolvedDemand: unresolvedDemand,
		})
		return
	}

	filtered := make([]accelerators.DeviceRow, 0, len(snap.model.Devices))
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
	classesCatalog := make([]accelerators.AcceleratorClass, len(snap.model.Classes))
	for i, c := range snap.model.Classes {
		c.AttentionCount = 0
		classesCatalog[i] = c
	}
	nodesReadable := snap.nodesState == accelerators.SourceFull || snap.nodesState == accelerators.SourcePartial
	nodeReadOnly := nodesReadable && !s.canRead(r, "", "nodes", "", "get")
	slicesReadable := snap.resourceSlicesState == accelerators.SourceFull || snap.resourceSlicesState == accelerators.SourcePartial || snap.resourceSlicesState == accelerators.SourceSyncing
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
	search := strings.ToLower(strings.TrimSpace(q.Get("q")))
	limit, offset := parseGPUPagination(q.Get("limit"), q.Get("offset"))

	scopedPodUnresolved := hasUnresolvedDRAInScope(snap.model.UnresolvedDRAPodNamespaces, selectedNamespaces) ||
		hasUnresolvedDRAInScope(snap.model.UnresolvedBoundDRAPodNamespaces, selectedNamespaces)
	if !snap.model.Discovered {
		undiscoveredUnresolved := scopedPodUnresolved
		if len(selectedNamespaces) == 0 {
			kueueUnresolvedDRA := snap.kueueWorkloadsState == accelerators.SourceFull &&
				snap.model.Waiting.KueueAwaitingWorkloads != nil &&
				snap.model.Waiting.KueueAwaitingWorkloads.Certainty == accelerators.CertaintyLowerBound
			undiscoveredUnresolved = kueueUnresolvedDRA ||
				len(snap.model.UnresolvedDRAPodNamespaces) > 0 ||
				len(snap.model.UnresolvedBoundDRAPodNamespaces) > 0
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
			Classes:            []accelerators.AcceleratorClass{},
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
	filtered := make([]GPUWorkloadRow, 0, len(scopedRows))
	for _, row := range scopedRows {
		if classFilter != "" && !workloadMatchesClass(row, classFilter, classResourceKey) {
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
		SelectedNamespaces: nonNilStrings(selectedNamespaces),
		ForcedNamespace:    snap.forcedNamespace,
		UnresolvedDemand:   scopedPodUnresolved,
		Coverage:           snap.coverage,
	})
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

// seededPodOwnershipAccess admits the exact Pod namespaces already authorized
// by readGPUPods (list pods) so list-only Pod readers can still follow owner
// chains onto controllers they hold `get` on, while every controller hop stays
// gated by exact per-hop `get` SAR via agentOwnershipAccess.
type seededPodOwnershipAccess struct {
	ownership.Access
	authorizedPodNS map[string]bool
}

func (a seededPodOwnershipAccess) CanRead(kind resourceid.GroupKind, namespace string) ownership.Decision {
	if kind.Group == "" && kind.Kind == "Pod" && a.authorizedPodNS[namespace] {
		return ownership.Allowed
	}
	return a.Access.CanRead(kind, namespace)
}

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
		if len(accelerators.EffectivePodAcceleratorRequests(pod)) == 0 && len(accelerators.PodGPUClaimKeys(pod, snap.gpuClaimDrivers)) == 0 {
			continue
		}
		podRef := resourceid.Ref{Kind: "Pod", Namespace: pod.Namespace, Name: pod.Name}
		ownerView.Seed(ownership.Observe(podRef, pod))
		chain := ownerView.ControllerChain(podRef)
		rootRef := podRef
		if len(chain.Chain) > 0 {
			rootRef = chain.Chain[len(chain.Chain)-1]
		}
		roots[pod.Namespace+"/"+pod.Name] = GPUWorkloadRef{
			Kind:      rootRef.Kind,
			Group:     rootRef.Group,
			Namespace: rootRef.Namespace,
			Name:      rootRef.Name,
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
	Classified   accelerators.PodGPURequestUnit
}

func observedNodeSet(snap *gpuClusterSnapshot) (nodesReadable bool, observed map[string]bool) {
	nodesReadable = snap.nodesState == accelerators.SourceFull || snap.nodesState == accelerators.SourcePartial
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
	classByID map[string]accelerators.AcceleratorClass,
	nodesReadable bool,
	observedNodes map[string]bool,
	gpuOnly bool,
) (entries []podAcceleratorEntry, hasMatchedKey bool) {
	if len(reqs) == 0 {
		return nil, false
	}
	draBacked := accelerators.DRABackedExtendedKeys(pod)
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
				Classified: accelerators.PodGPURequestUnit{
					Unit:      accelerators.UnitUnknown,
					UnitLabel: k + " (DRA)",
					Sharing:   accelerators.SharingDRA,
				},
			})
			continue
		}
		cid := ""
		var resolvedClass *accelerators.AcceleratorClass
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
			Classified:   accelerators.ClassifyPodGPURequest(k, resolvedClass),
		})
	}
	return entries, hasMatchedKey
}

func aggregateGPUWorkloads(snap *gpuClusterSnapshot, podRoots map[string]GPUWorkloadRef, selectedNamespaces []string) []GPUWorkloadRow {
	classByID := make(map[string]accelerators.AcceleratorClass, len(snap.model.Classes))
	for _, c := range snap.model.Classes {
		classByID[c.ID] = c
	}
	nodesReadable, observedNodes := observedNodeSet(snap)

	issuesBySubject := map[string][]accelerators.AttentionInput{}
	for _, inp := range snap.issues {
		iss := inp.Item
		key := accelerators.SubjectKey(iss.Group, iss.Kind, iss.Namespace, iss.Name)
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
	type agg struct {
		ref       GPUWorkloadRef
		pods      int
		running   int
		pending   int
		unknown   int
		reqs      map[reqKey]*GPUWorkloadRequestEntry
		draClaims map[string]draClaimInfo
		nodes     map[string]struct{}
		issueSeen map[string]struct{}
		issues    []accelerators.AttentionItem
	}
	byRoot := map[string]*agg{}

	for _, pod := range snap.pods {
		if pod == nil || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		if len(selectedNamespaces) > 0 && !slices.Contains(selectedNamespaces, pod.Namespace) {
			continue
		}
		reqs := accelerators.EffectivePodAcceleratorRequests(pod)
		draClaimKeys := accelerators.PodGPUClaimKeys(pod, snap.gpuClaimDrivers)
		if len(reqs) == 0 && len(draClaimKeys) == 0 {
			continue
		}
		root, ok := podRoots[pod.Namespace+"/"+pod.Name]
		if !ok {
			root = GPUWorkloadRef{Kind: "Pod", Namespace: pod.Namespace, Name: pod.Name}
		}
		rootKey := accelerators.SubjectKey(root.Group, root.Kind, root.Namespace, root.Name)
		a, exists := byRoot[rootKey]
		if !exists {
			a = &agg{
				ref:       root,
				reqs:      map[reqKey]*GPUWorkloadRequestEntry{},
				draClaims: map[string]draClaimInfo{},
				nodes:     map[string]struct{}{},
				issueSeen: map[string]struct{}{},
				issues:    []accelerators.AttentionItem{},
			}
			byRoot[rootKey] = a
			for _, inp := range issuesBySubject[rootKey] {
				dk := accelerators.AttentionDedupKey(inp.Item)
				if _, dup := a.issueSeen[dk]; !dup {
					a.issueSeen[dk] = struct{}{}
					iss := inp.Item
					iss.Category = accelerators.AttentionWorkload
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
		for _, inp := range issuesBySubject[accelerators.SubjectKey("", "Pod", pod.Namespace, pod.Name)] {
			dk := accelerators.AttentionDedupKey(inp.Item)
			if _, dup := a.issueSeen[dk]; !dup {
				a.issueSeen[dk] = struct{}{}
				iss := inp.Item
				iss.Category = accelerators.AttentionWorkload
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
		rows = append(rows, GPUWorkloadRow{
			ID:          rootKey,
			Ref:         a.ref,
			PodCount:    a.pods,
			RunningPods: a.running,
			PendingPods: a.pending,
			UnknownPods: a.unknown,
			Status:      status,
			Requests:    reqList,
			Nodes:       nodePreview,
			NodeCount:   nodeCount,
			Issues:      a.issues,
			allNodes:    allNodes,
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

func countResolvedWorkloadsInNamespaces(podRoots map[string]GPUWorkloadRef, namespaces []string) int {
	roots := map[string]struct{}{}
	for podKey, ref := range podRoots {
		if len(namespaces) > 0 {
			podNS, _, _ := strings.Cut(podKey, "/")
			if !slices.Contains(namespaces, podNS) {
				continue
			}
		}
		roots[accelerators.SubjectKey(ref.Group, ref.Kind, ref.Namespace, ref.Name)] = struct{}{}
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

func deviceMatchesSearch(dev accelerators.DeviceRow, q string) bool {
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

func scopedSourceComplete(state accelerators.SourceState, cov integration.KindCoverage, selectedNamespaces []string, optional bool) bool {
	if optional && (state == "" || state == accelerators.SourceNotInstalled) {
		return true
	}
	if state == accelerators.SourceFull {
		return true
	}
	if state != accelerators.SourcePartial || len(selectedNamespaces) == 0 {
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
	classByID := make(map[string]accelerators.AcceleratorClass, len(snap.model.Classes))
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
	addToBucket := func(b *holderBucket, rootKey string, gpus int64, podProduct string, podProductMixed bool, other map[holderUnitKey]int64, claimKeys map[string]string, runningSince *time.Time) {
		if rootKey != "" && b.workloads != nil {
			b.workloads[rootKey] = struct{}{}
		}
		b.pods++
		b.gpus += gpus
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
		if len(selectedNamespaces) > 0 && !slices.Contains(selectedNamespaces, pod.Namespace) {
			continue
		}
		reqs := accelerators.EffectivePodAcceleratorRequests(pod)
		draClaimKeys := accelerators.PodGPUClaimKeys(pod, snap.gpuClaimDrivers)
		var gpus int64
		podProduct := ""
		podProductMixed := false
		podOther := map[holderUnitKey]int64{}

		entries, hasGPUHolding := classifyPodAcceleratorEntries(pod, reqs, draClaimKeys, snap, classByID, nodesReadable, observedNodes, true)
		for _, item := range entries {
			classified := item.Classified
			if classified.ConfirmedExclusive {
				gpus += item.Quantity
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
		rootKey := accelerators.SubjectKey(root.Group, root.Kind, root.Namespace, root.Name)
		wb, exists := byWorkload[rootKey]
		if !exists {
			wb = newBucket(root, pod.Namespace, false)
			byWorkload[rootKey] = wb
		}
		addToBucket(wb, "", gpus, podProduct, podProductMixed, podOther, draClaimKeys, podRunningSince)

		nb, exists := byNamespace[pod.Namespace]
		if !exists {
			nb = newBucket(GPUWorkloadRef{}, pod.Namespace, true)
			byNamespace[pod.Namespace] = nb
		}
		addToBucket(nb, rootKey, gpus, podProduct, podProductMixed, podOther, draClaimKeys, podRunningSince)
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
