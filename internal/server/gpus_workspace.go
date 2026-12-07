package server

import (
	"context"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/skyhook-io/radar/internal/connectionruntime"
	"github.com/skyhook-io/radar/internal/integration"
	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/internal/k8s"
	prometheuspkg "github.com/skyhook-io/radar/internal/prometheus"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/pkg/accelerators"
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

const (
	gpusDefaultPageLimit = 50
	gpusMaxPageLimit     = 200
)

var (
	gpusKueueWorkloadKind = integration.WorkspaceKind{Key: "kueueWorkloads", Group: "kueue.x-k8s.io", Kind: "Workload", Resource: "workloads"}
	gpusDRADeviceClass    = integration.WorkspaceKind{Key: "deviceClasses", Group: "resource.k8s.io", Kind: "DeviceClass", Resource: "deviceclasses", ClusterScoped: true}
	gpusDRAResourceSlice  = integration.WorkspaceKind{Key: "resourceSlices", Group: "resource.k8s.io", Kind: "ResourceSlice", Resource: "resourceslices", ClusterScoped: true}
	gpusDRAResourceClaim  = integration.WorkspaceKind{Key: "resourceClaims", Group: "resource.k8s.io", Kind: "ResourceClaim", Resource: "resourceclaims"}
)

// GPUWorkloadsScopeSummary summarizes GPU workload visibility in the selected
// Namespace Picker view vs the whole readable cluster.
type GPUWorkloadsScopeSummary struct {
	Total              int      `json:"total"`
	ClusterTotal       int      `json:"clusterTotal"`
	LowerBound         bool     `json:"lowerBound"`
	SelectedNamespaces []string `json:"selectedNamespaces"`
}

// GPUWorkspaceResponse is GET /api/gpus/workspace.
// Discovery, physical inventory, and accelerator classes are ALWAYS computed
// cluster-wide within the caller's RBAC and Radar's --namespace-scope pin,
// independent of the Namespace Picker (?namespaces=).
type GPUWorkspaceResponse struct {
	Context                string                              `json:"context"`
	GeneratedAt            time.Time                           `json:"generatedAt"`
	Discovered             bool                                `json:"discovered"`
	DiscoverySources       []string                            `json:"discoverySources"`
	OnlyOtherAccelerators  bool                                `json:"onlyOtherAccelerators"`
	CapacityAccessible     bool                                `json:"capacityAccessible"`
	ForcedNamespace        string                              `json:"forcedNamespace,omitempty"`
	Coverage               map[string]integration.KindCoverage `json:"coverage"`
	PhysicalInventory      accelerators.PhysicalGPUInventory   `json:"physicalInventory"`
	Classes                []accelerators.AcceleratorClass     `json:"classes"`
	Attention              []accelerators.AttentionItem        `json:"attention"`
	AttentionTotal         int                                 `json:"attentionTotal"`
	AttentionLowerBound    bool                                `json:"attentionLowerBound"`
	DeviceAttentionCount   int                                 `json:"deviceAttentionCount"`
	WorkloadAttentionCount int                                 `json:"workloadAttentionCount"`
	Waiting                accelerators.WaitingSummary         `json:"waiting"`
	Telemetry              accelerators.TelemetryStatus        `json:"telemetry"`
	WorkloadsInScope       GPUWorkloadsScopeSummary            `json:"workloadsInScope"`
}

// GPUDevicesResponse is GET /api/gpus/devices.
type GPUDevicesResponse struct {
	Context            string                              `json:"context"`
	GeneratedAt        time.Time                           `json:"generatedAt"`
	Items              []accelerators.DeviceRow            `json:"items"`
	Total              int                                 `json:"total"`
	Limit              int                                 `json:"limit"`
	Offset             int                                 `json:"offset"`
	HasMore            bool                                `json:"hasMore"`
	Classes            []accelerators.AcceleratorClass     `json:"classes"`
	Coverage           map[string]integration.KindCoverage `json:"coverage"`
	CapacityAccessible bool                                `json:"capacityAccessible"`
}

// GPUWorkloadRequestEntry carries one unit-honest accelerator request on a workload.
type GPUWorkloadRequestEntry struct {
	ClassID     string                   `json:"classId,omitempty"`
	Product     string                   `json:"product"`
	Sharing     accelerators.SharingMode `json:"sharing"`
	ResourceKey string                   `json:"resourceKey"`
	Unit        accelerators.Unit        `json:"unit"`
	UnitLabel   string                   `json:"unitLabel"`
	Quantity    int64                    `json:"quantity"`
}

// GPUWorkloadRef identifies the highest readable controller root of a GPU workload.
type GPUWorkloadRef struct {
	Kind      string `json:"kind"`
	Group     string `json:"group,omitempty"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
}

// GPUWorkloadRow is one aggregated root workload in /gpus/workloads.
type GPUWorkloadRow struct {
	ID          string                       `json:"id"`
	Ref         GPUWorkloadRef               `json:"ref"`
	PodCount    int                          `json:"podCount"`
	RunningPods int                          `json:"runningPods"`
	PendingPods int                          `json:"pendingPods"`
	FailedPods  int                          `json:"failedPods"`
	UnknownPods int                          `json:"unknownPods,omitempty"`
	Status      string                       `json:"status"` // "running" | "pending" | "degraded" | "failed"
	Requests    []GPUWorkloadRequestEntry    `json:"requests"`
	Nodes       []string                     `json:"nodes"`
	NodeCount   int                          `json:"nodeCount"`
	Issues      []accelerators.AttentionItem `json:"issues"`
}

// GPUWorkloadsResponse is GET /api/gpus/workloads.
type GPUWorkloadsResponse struct {
	Context            string                              `json:"context"`
	GeneratedAt        time.Time                           `json:"generatedAt"`
	Items              []GPUWorkloadRow                    `json:"items"`
	Total              int                                 `json:"total"`
	ClusterTotal       int                                 `json:"clusterTotal"`
	Limit              int                                 `json:"limit"`
	Offset             int                                 `json:"offset"`
	HasMore            bool                                `json:"hasMore"`
	Classes            []accelerators.AcceleratorClass     `json:"classes"`
	Namespaces         []string                            `json:"namespaces"`
	ForcedNamespace    string                              `json:"forcedNamespace,omitempty"`
	Coverage           map[string]integration.KindCoverage `json:"coverage"`
	CapacityAccessible bool                                `json:"capacityAccessible"`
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
	capacityAccessible  bool
	coverage            map[string]integration.KindCoverage
	nodes               []*corev1.Node
	nodesState          accelerators.SourceState
	pods                []*corev1.Pod
	podsState           accelerators.SourceState
	kueueWorkloads      []*unstructured.Unstructured
	kueueState          accelerators.SourceState
	deviceClasses       []*unstructured.Unstructured
	resourceSlices      []*unstructured.Unstructured
	resourceSlicesState accelerators.SourceState
	resourceClaims      []*unstructured.Unstructured
	resourceClaimsState accelerators.SourceState
	issues              []accelerators.AttentionItem
	model               accelerators.WorkspaceModel
	workloads           []GPUWorkloadRow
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
	includeTelemetry bool
	includeWorkloads bool
}

// loadGPUClusterSnapshot captures cluster sources once and builds the model.
// Returns (snap, coherent, ok): ok=false when no cache exists, coherent=false
// when caches swapped mid-read so the caller returns a retryable 503.
func (s *Server) loadGPUClusterSnapshot(r *http.Request, opts gpuSnapshotOptions) (*gpuClusterSnapshot, bool, bool) {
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
		return nil, false, false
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

	snap := &gpuClusterSnapshot{
		conn:            conn,
		operation:       operation,
		cache:           cache,
		discovery:       discovery,
		dynamicCache:    dynamicCache,
		clusterContext:  clusterContext,
		forcedNamespace: forcedNamespace,
		clusterScope:    clusterScope,
		coverage:        map[string]integration.KindCoverage{},
	}

	// 1. Nodes (never returns whole-page 403 when list nodes is denied).
	snap.nodes, snap.nodesState, snap.coverage["nodes"] = s.readGPUNodes(r, cache)
	snap.capacityAccessible = s.canRead(r, "", "nodes", "", "list")

	// 2. Pods across caller's readable namespaces (independent of Namespace Picker).
	snap.pods, snap.podsState, snap.coverage["pods"] = s.readGPUPods(r, cache, clusterScope)

	// 3. Optional Kueue Workloads and DRA kinds (only read when served by discovery).
	budget := newSyncBudget(r.Context())
	budget.bound, budget.discovery, budget.dynamicCache, budget.readOnly = true, discovery, dynamicCache, true

	snap.kueueWorkloads, snap.kueueState, snap.coverage["kueueWorkloads"] = s.readOptionalGPUKind(r, cache, discovery, gpusKueueWorkloadKind, clusterScope, budget)
	snap.deviceClasses, _, snap.coverage["deviceClasses"] = s.readOptionalGPUKind(r, cache, discovery, gpusDRADeviceClass, nil, budget)
	snap.resourceSlices, snap.resourceSlicesState, snap.coverage["resourceSlices"] = s.readOptionalGPUKind(r, cache, discovery, gpusDRAResourceSlice, nil, budget)
	snap.resourceClaims, snap.resourceClaimsState, snap.coverage["resourceClaims"] = s.readOptionalGPUKind(r, cache, discovery, gpusDRAResourceClaim, clusterScope, budget)

	baseInput := accelerators.WorkspaceInput{
		Nodes:               snap.nodes,
		NodesState:          snap.nodesState,
		Pods:                snap.pods,
		PodsState:           snap.podsState,
		KueueWorkloads:      snap.kueueWorkloads,
		KueueState:          snap.kueueState,
		DeviceClasses:       snap.deviceClasses,
		ResourceSlices:      snap.resourceSlices,
		ResourceSlicesState: snap.resourceSlicesState,
		ResourceClaims:      snap.resourceClaims,
		ResourceClaimsState: snap.resourceClaimsState,
		CapacityAccessible:  snap.capacityAccessible,
	}

	// Fast discovery gate: CPU-only clusters skip issue composition, telemetry
	// probes, and ownership walks completely.
	if !accelerators.HasGPUEvidence(baseInput) {
		snap.model = accelerators.BuildWorkspace(baseInput)
		return snap, snap.stillCurrent(r.Context()), true
	}

	// Resolve GPU pod roots once when requested (also gives root workload refs
	// for group-qualified workload Issue matching in Needs attention!).
	var workloadRefs map[string]string
	var resolvedRoots map[string]GPUWorkloadRef
	if opts.includeWorkloads {
		var ok bool
		resolvedRoots, ok = s.resolveGPUPodRoots(r, snap)
		if !ok {
			return snap, false, true
		}
		workloadRefs = make(map[string]string, len(resolvedRoots))
		for _, ref := range resolvedRoots {
			if ref.Group != "" || ref.Kind != "Pod" {
				workloadRefs[accelerators.SubjectKey(ref.Group, ref.Kind, ref.Namespace, ref.Name)] = ""
			}
		}
	}

	// Surface caller-visible Radar Issues (memoized per cache identity, filtered
	// down to GPU subjects before per-user authorization).
	issuesList, issuesCoherent := s.loadGPUAttentionIssues(r, snap, workloadRefs)
	if !issuesCoherent {
		return snap, false, true
	}
	snap.issues = issuesList

	if opts.includeTelemetry {
		baseInput.Telemetry = gpuTelemetryStatus(r.Context())
	}
	baseInput.Issues = snap.issues
	baseInput.WorkloadRefs = workloadRefs
	snap.model = accelerators.BuildWorkspace(baseInput)

	if opts.includeWorkloads {
		snap.workloads = aggregateGPUWorkloads(snap, resolvedRoots)
	}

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

func (s *Server) readGPUPods(r *http.Request, cache *k8s.ResourceCache, scope []string) ([]*corev1.Pod, accelerators.SourceState, integration.KindCoverage) {
	allowed, denied, partial, ok := s.listScope(r, scope, "", "pods")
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
	switch assessment.TargetReadiness() {
	case k8s.KindPending:
		return nil, accelerators.SourceSyncing, integration.KindCoverage{State: integration.KindCoverageSyncing}
	case k8s.KindFailed:
		return nil, accelerators.SourceError, integration.KindCoverage{State: integration.KindCoverageError}
	case k8s.KindUnavailable:
		return nil, accelerators.SourceUncached, integration.KindCoverage{State: integration.KindCoverageUncached}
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
		return nil, accelerators.SourceNotInstalled, integration.KindCoverage{State: integration.KindCoverageNotInstalled}
	}
	if _, ok := discovery.GetGVRWithGroup(kind.Kind, kind.Group); !ok {
		return nil, accelerators.SourceNotInstalled, integration.KindCoverage{State: integration.KindCoverageNotInstalled}
	}
	access, items := s.readWorkspaceKind(r, cache, kind, scope, []string{kind.Group}, budget)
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
	workloadRefs map[string]string,
) ([]accelerators.AttentionItem, bool) {
	provider := issues.NewCacheProviderFor(snap.conn)
	if provider == nil {
		return nil, true
	}
	resource, dynamic, discovery := provider.CacheIdentity()
	if resource != snap.cache || dynamic != snap.dynamicCache || discovery != snap.discovery {
		return nil, false
	}
	flat, available := s.gpuIssueMemo.load(
		snap.clusterContext,
		resource,
		dynamic,
		discovery,
		func() []issues.Issue {
			return issues.Compose(provider, issues.Filters{
				SkipPodTemplateContext:  true,
				Limit:                   issues.NoLimit,
				AllowUnfilteredEvidence: true,
			})
		},
		func() bool { return snap.stillCurrent(r.Context()) },
	)
	if !available {
		return nil, false
	}

	// Pre-filter to GPU-relevant subjects BEFORE running per-user SAR checks so
	// unrelated cluster issues never burn authorization checks.
	relevantSubjects := map[string]bool{}
	for _, node := range snap.nodes {
		if node != nil && len(accelerators.ClassifyNode(node)) > 0 {
			relevantSubjects[accelerators.SubjectKey("", "Node", "", node.Name)] = true
		}
	}
	for _, pod := range snap.pods {
		if pod != nil && pod.Status.Phase != corev1.PodSucceeded && pod.Status.Phase != corev1.PodFailed {
			if len(accelerators.EffectivePodAcceleratorRequests(pod)) > 0 {
				relevantSubjects[accelerators.SubjectKey("", "Pod", pod.Namespace, pod.Name)] = true
			}
		}
	}
	for key := range workloadRefs {
		relevantSubjects[key] = true
	}
	if len(relevantSubjects) == 0 {
		return nil, true
	}

	candidates := make([]issues.Issue, 0, len(relevantSubjects))
	for _, iss := range flat {
		if relevantSubjects[accelerators.SubjectKey(iss.Group, iss.Kind, iss.Namespace, iss.Name)] {
			candidates = append(candidates, iss)
		}
	}
	if len(candidates) == 0 {
		return nil, true
	}

	allowedNamespaces := snap.clusterScope
	if allowedNamespaces == nil {
		allowedNamespaces = s.capacityNamespacesForUser(r)
	}
	visible := capacityVisibleIssues(
		candidates,
		allowedNamespaces,
		s.issueClusterScopedAccess(r),
		s.issueSubjectAccess(r),
		s.issueRelatedResourceAccess(r),
		s.issueEvidenceAccess(r),
	)
	out := make([]accelerators.AttentionItem, 0, len(visible))
	for _, iss := range visible {
		title := strings.TrimSpace(iss.Cause)
		if title == "" {
			title = strings.TrimSpace(iss.Message)
		}
		if title == "" {
			title = iss.Reason
		}
		out = append(out, accelerators.AttentionItem{
			ID:        iss.ID,
			Severity:  string(iss.Severity),
			Reason:    iss.Reason,
			Title:     title,
			Message:   iss.Message,
			Kind:      iss.Kind,
			Group:     iss.Group,
			Namespace: iss.Namespace,
			Name:      iss.Name,
		})
	}
	return out, true
}

func gpuTelemetryStatus(ctx context.Context) accelerators.TelemetryStatus {
	probeCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	state := connectionruntime.Capture(ctx).MetricsAvailability(probeCtx)
	switch state.State {
	case prometheuspkg.AvailabilityConnected:
		return accelerators.TelemetryStatus{
			State:  "not_wired",
			Detail: "Prometheus is connected; live DCGM Exporter GPU utilization is not queried in this view yet.",
		}
	case prometheuspkg.AvailabilityConfiguredFailed:
		return accelerators.TelemetryStatus{
			State:  "configured_failed",
			Detail: "Prometheus is configured but currently unreachable; live GPU activity is unavailable.",
		}
	default:
		return accelerators.TelemetryStatus{
			State:  "prometheus_unavailable",
			Detail: "Prometheus is not connected. Radar reads live GPU utilization from NVIDIA DCGM Exporter through Prometheus.",
		}
	}
}

// handleGPUsWorkspace serves GET /api/gpus/workspace?namespaces=&view=:
// the Overview ledger, discovery status, physical inventory, bounded attention
// items (cap 5), telemetry status, and namespace-scoped workload counts.
// Pass `?view=sidebar` for the lightweight sidebar discovery/count read.
func (s *Server) handleGPUsWorkspace(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	sidebarOnly := r.URL.Query().Get("view") == "sidebar"
	snap, coherent, ok := s.loadGPUClusterSnapshot(r, gpuSnapshotOptions{
		includeTelemetry: !sidebarOnly,
		includeWorkloads: !sidebarOnly,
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

	var scopeSummary GPUWorkloadsScopeSummary
	scopeSummary.SelectedNamespaces = nonNilStrings(selectedNamespaces)
	if snap.model.Discovered && !sidebarOnly {
		scopeSummary.ClusterTotal = len(snap.workloads)
		scopeSummary.Total = countWorkloadsInNamespaces(snap.workloads, selectedNamespaces)
		scopeSummary.LowerBound = snap.podsState != accelerators.SourceFull
	}

	classes := snap.model.Classes
	attention := snap.model.Attention
	if sidebarOnly {
		classes = nil
		attention = nil
	}

	resp := GPUWorkspaceResponse{
		Context:                snap.clusterContext,
		GeneratedAt:            time.Now().UTC(),
		Discovered:             snap.model.Discovered,
		DiscoverySources:       snap.model.DiscoverySources,
		OnlyOtherAccelerators:  snap.model.OnlyOtherAccelerators,
		CapacityAccessible:     snap.capacityAccessible,
		ForcedNamespace:        snap.forcedNamespace,
		Coverage:               snap.coverage,
		PhysicalInventory:      snap.model.PhysicalInventory,
		Classes:                classes,
		Attention:              attention,
		AttentionTotal:         snap.model.AttentionTotal,
		AttentionLowerBound:    snap.model.AttentionLowerBound,
		DeviceAttentionCount:   snap.model.DeviceAttentionCount,
		WorkloadAttentionCount: snap.model.WorkloadAttentionCount,
		Waiting:                snap.model.Waiting,
		Telemetry:              snap.model.Telemetry,
		WorkloadsInScope:       scopeSummary,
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
	snap, coherent, ok := s.loadGPUClusterSnapshot(r, gpuSnapshotOptions{})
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
	if !snap.stillCurrent(r.Context()) {
		s.writeError(w, http.StatusServiceUnavailable, "Cluster context changed while building GPU response; retry")
		return
	}
	s.writeJSON(w, GPUDevicesResponse{
		Context:            snap.clusterContext,
		GeneratedAt:        time.Now().UTC(),
		Items:              page,
		Total:              total,
		Limit:              limit,
		Offset:             offset,
		HasMore:            hasMore,
		Classes:            snap.model.Classes,
		Coverage:           snap.coverage,
		CapacityAccessible: snap.capacityAccessible,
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
	snap, coherent, ok := s.loadGPUClusterSnapshot(r, gpuSnapshotOptions{includeWorkloads: true})
	if !ok {
		s.writeError(w, http.StatusServiceUnavailable, "Resource cache not available")
		return
	}
	if !coherent {
		s.writeError(w, http.StatusServiceUnavailable, "Cluster context changed while building GPU response; retry")
		return
	}
	q := r.URL.Query()
	selectedNamespaces, refused := clampViewNamespaces(parseNamespaces(q), snap.forcedNamespace)
	if refused {
		s.writeError(w, http.StatusForbidden, "namespace is outside Radar's namespace scope")
		return
	}
	classFilter := strings.TrimSpace(q.Get("class"))
	search := strings.ToLower(strings.TrimSpace(q.Get("q")))
	limit, offset := parseGPUPagination(q.Get("limit"), q.Get("offset"))

	classResourceKey := ""
	if classFilter != "" {
		for _, c := range snap.model.Classes {
			if c.ID == classFilter {
				classResourceKey = c.ResourceKey
				break
			}
		}
	}

	filtered := make([]GPUWorkloadRow, 0, len(snap.workloads))
	for _, row := range snap.workloads {
		if len(selectedNamespaces) > 0 && !slices.Contains(selectedNamespaces, row.Ref.Namespace) {
			continue
		}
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
		Items:              page,
		Total:              total,
		ClusterTotal:       len(snap.workloads),
		Limit:              limit,
		Offset:             offset,
		HasMore:            hasMore,
		Classes:            snap.model.Classes,
		Namespaces:         nonNilStrings(selectedNamespaces),
		ForcedNamespace:    snap.forcedNamespace,
		Coverage:           snap.coverage,
		CapacityAccessible: snap.capacityAccessible,
	})
}

// resolveGPUPodRoots walks each active GPU Pod through ownership.View.ControllerChain
// with exact per-hop `get` authorization (agentOwnershipAccess), seeding the
// already-authorized Pod so a caller denied ReplicaSets or Deployments stops at
// the last readable controller and never learns hidden controller names.
func (s *Server) resolveGPUPodRoots(r *http.Request, snap *gpuClusterSnapshot) (map[string]GPUWorkloadRef, bool) {
	session, err := k8s.BeginOwnershipReadFor(snap.conn, snap.cache)
	if err != nil {
		return nil, false
	}
	ownerView := ownership.NewView(session, s.agentOwnershipAccess(r, session.Catalog()))
	roots := map[string]GPUWorkloadRef{}
	for _, pod := range snap.pods {
		if pod == nil || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		if len(accelerators.EffectivePodAcceleratorRequests(pod)) == 0 {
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

func aggregateGPUWorkloads(snap *gpuClusterSnapshot, podRoots map[string]GPUWorkloadRef) []GPUWorkloadRow {
	classByID := make(map[string]accelerators.AcceleratorClass, len(snap.model.Classes))
	for _, c := range snap.model.Classes {
		classByID[c.ID] = c
	}

	issuesBySubject := map[string][]accelerators.AttentionItem{}
	for _, iss := range snap.issues {
		key := accelerators.SubjectKey(iss.Group, iss.Kind, iss.Namespace, iss.Name)
		issuesBySubject[key] = append(issuesBySubject[key], iss)
	}

	type reqKey struct {
		classID     string
		resourceKey string
	}
	type agg struct {
		ref       GPUWorkloadRef
		pods      int
		running   int
		pending   int
		failed    int
		unknown   int
		reqs      map[reqKey]*GPUWorkloadRequestEntry
		nodes     map[string]struct{}
		issueSeen map[string]struct{}
		issues    []accelerators.AttentionItem
	}
	byRoot := map[string]*agg{}

	for _, pod := range snap.pods {
		if pod == nil || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		reqs := accelerators.EffectivePodAcceleratorRequests(pod)
		if len(reqs) == 0 {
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
				nodes:     map[string]struct{}{},
				issueSeen: map[string]struct{}{},
				issues:    []accelerators.AttentionItem{},
			}
			byRoot[rootKey] = a
			for _, iss := range issuesBySubject[rootKey] {
				if _, dup := a.issueSeen[iss.ID]; !dup {
					a.issueSeen[iss.ID] = struct{}{}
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
		case corev1.PodUnknown:
			a.unknown++
		default:
			a.failed++
		}
		if pod.Spec.NodeName != "" {
			a.nodes[pod.Spec.NodeName] = struct{}{}
		}
		for _, iss := range issuesBySubject[accelerators.SubjectKey("", "Pod", pod.Namespace, pod.Name)] {
			if _, dup := a.issueSeen[iss.ID]; !dup {
				a.issueSeen[iss.ID] = struct{}{}
				a.issues = append(a.issues, iss)
			}
		}

		for k, qty := range reqs {
			cid := ""
			if pod.Spec.NodeName != "" {
				cid = snap.model.NodeClassByKey[pod.Spec.NodeName+"\x00"+k]
			}
			rk := reqKey{classID: cid, resourceKey: k}
			entry, found := a.reqs[rk]
			if !found {
				unit := accelerators.DefaultUnitForKey(k)
				product := k
				sharing := accelerators.SharingUnknown
				if cls, ok := classByID[cid]; ok {
					unit = cls.Unit
					product = cls.Product
					sharing = cls.Sharing
				}
				entry = &GPUWorkloadRequestEntry{
					ClassID:     cid,
					Product:     product,
					Sharing:     sharing,
					ResourceKey: k,
					Unit:        unit,
					UnitLabel:   accelerators.UnitPlural(unit),
				}
				a.reqs[rk] = entry
			}
			entry.Quantity += qty
		}
	}

	rows := make([]GPUWorkloadRow, 0, len(byRoot))
	for rootKey, a := range byRoot {
		reqList := make([]GPUWorkloadRequestEntry, 0, len(a.reqs))
		for _, e := range a.reqs {
			reqList = append(reqList, *e)
		}
		sort.Slice(reqList, func(i, j int) bool {
			if reqList[i].Quantity != reqList[j].Quantity {
				return reqList[i].Quantity > reqList[j].Quantity
			}
			return reqList[i].ResourceKey < reqList[j].ResourceKey
		})
		nodeList := make([]string, 0, len(a.nodes))
		for n := range a.nodes {
			nodeList = append(nodeList, n)
		}
		sort.Strings(nodeList)
		nodeCount := len(nodeList)
		if len(nodeList) > 5 {
			nodeList = nodeList[:5]
		}
		status := "running"
		switch {
		case a.failed > 0:
			status = "failed"
		case a.pending > 0 && a.running == 0 && a.unknown == 0:
			status = "pending"
		case a.pending > 0 || a.unknown > 0 || len(a.issues) > 0:
			status = "degraded"
		}
		rows = append(rows, GPUWorkloadRow{
			ID:          rootKey,
			Ref:         a.ref,
			PodCount:    a.pods,
			RunningPods: a.running,
			PendingPods: a.pending,
			FailedPods:  a.failed,
			UnknownPods: a.unknown,
			Status:      status,
			Requests:    reqList,
			Nodes:       nodeList,
			NodeCount:   nodeCount,
			Issues:      a.issues,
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

func countWorkloadsInNamespaces(rows []GPUWorkloadRow, namespaces []string) int {
	if len(namespaces) == 0 {
		return len(rows)
	}
	n := 0
	for _, r := range rows {
		if slices.Contains(namespaces, r.Ref.Namespace) {
			n++
		}
	}
	return n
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
		strings.Contains(strings.ToLower(dev.Product), q) ||
		strings.Contains(strings.ToLower(dev.ResourceKey), q) ||
		strings.Contains(strings.ToLower(string(dev.Sharing)), q) ||
		strings.Contains(strings.ToLower(dev.MIGProfile), q)
}

func workloadMatchesClass(row GPUWorkloadRow, classID, classResourceKey string) bool {
	for _, req := range row.Requests {
		if req.ClassID == classID {
			return true
		}
		// Unscheduled pending pods have no node-resolved classID; match them
		// against classes sharing their requested resource key so pending
		// demand is never hidden by a class filter.
		if req.ClassID == "" && classResourceKey != "" && req.ResourceKey == classResourceKey {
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
	for _, n := range row.Nodes {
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
