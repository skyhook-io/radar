package prometheus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/portforward"
	"github.com/skyhook-io/radar/pkg/accelerators"
	"github.com/skyhook-io/radar/pkg/prom"
	corev1 "k8s.io/api/core/v1"
)

func gpuTelemetryStatus(httpStatus int, status GPUTelemetryState, target GPUTarget, reason string) (int, any) {
	resp := GPUTelemetryResponse{
		Status:      status,
		Reason:      reason,
		Target:      target,
		Schema:      GPUSchemaNone,
		EvaluatedAt: time.Now().Unix(),
		Devices:     []GPUDeviceTelemetry{},
	}
	if httpStatus >= 400 {
		resp.Error = reason
	}
	return httpStatus, resp
}

func gpuTelemetryError(httpStatus int, msg string) (int, any) {
	return httpStatus, map[string]string{"error": msg}
}

// writeGPUTelemetry writes nothing for a nil body: the request was canceled.
func writeGPUTelemetry(w http.ResponseWriter, httpStatus int, body any) {
	if body != nil {
		writeJSON(w, httpStatus, body)
	}
}

const gpuQueryTimeout = 25 * time.Second

// gpuHistoryPlanTimeout leaves the rest of gpuQueryTimeout for the readings.
const gpuHistoryPlanTimeout = 10 * time.Second

func gpuRequestOptions(r *http.Request) gpuTelemetryOptions {
	opts := gpuTelemetryOptions{now: time.Now()}
	if rawRange := strings.TrimSpace(r.URL.Query().Get("range")); rawRange != "" {
		rangeName := normalizeTimeRange(rawRange)
		start, end, step := alignSubstrateRange(parseTimeRange(rangeName))
		opts.useRange = true
		opts.rangeName = rangeName
		opts.start = start
		opts.end = end
		opts.step = step
		// Keep opts.now as wall-clock time so Fresh / SampleAgeSeconds reflect
		// actual sample staleness even when end is truncated to a coarse step.
	}
	return opts
}

// handleNodeGPUTelemetry serves GET /api/prometheus/gpu/nodes/{name} (optional
// ?range=10m|30m|1h|3h|6h|12h|24h|48h|7d|14d; omitted/blank is instant,
// unrecognized non-blank normalizes to 1h). Gated on collection-level
// `get nodes` via AuthGate; Pod identities, attributionMismatch,
// distinctPodUids, and coResidentPods are redacted when the caller lacks
// `get pods` in that namespace or the cluster cache is namespace-pinned away
// from it (range `samples` carry only numeric device metrics and stay intact).
//
// HTTP status contract across GPU telemetry routes:
//   - 200: GPUTelemetryResponse for available, prometheus_unavailable,
//     query_failed, no_dcgm_series, no_series_for_target, and withheld
//     clusterScope (scope_unprovable). Callers must check status.
//   - 400: {"error": ...} for unsupported workload kind.
//   - 403: GPUTelemetryResponse (status=access_denied + error)
//     for RBAC or cache namespace-pin denials.
//   - 409: {"error": ...} when the metrics connection changed mid-request.
//   - 502/503: GPUTelemetryResponse (cache readiness/pod-scope failure) or
//     {"error": ...} (connection closed/capture failure).
func (h Routes) handleNodeGPUTelemetry(w http.ResponseWriter, r *http.Request) {
	status, body := h.nodeGPUTelemetry(r, chi.URLParam(r, "name"), false)
	writeGPUTelemetry(w, status, body)
}

func (h Routes) nodeGPUTelemetry(r *http.Request, nodeName string, skipWithoutGPU bool) (int, any) {
	target := GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: nodeName}
	if !canRead(r, "", "nodes", "", "get") {
		return gpuTelemetryStatus(http.StatusForbidden, GPUTelemetryAccessDenied, target, "GPU telemetry for a Node requires permission to get Nodes.")
	}
	opts := gpuRequestOptions(r)
	opts.skipWithoutGPU = skipWithoutGPU
	opts.canReadNode = true
	opts.canReadPod = func(namespace string) bool {
		return canRead(r, "", "pods", namespace, "get")
	}
	return h.serveGPUTelemetry(r, target, opts)
}

// handleWorkloadGPUTelemetry serves
// GET /api/prometheus/gpu/workloads/{kind}/{namespace}/{name} (optional ?range=,
// and with it ?previousPods=true for a Deployment, StatefulSet or DaemonSet).
// Accepts case-insensitive singular kinds from prom.SupportedKinds() excluding
// Node (Pod, Deployment, StatefulSet, DaemonSet, ReplicaSet, Job, CronJob) and
// echoes canonical casing in target.kind. Controller kinds resolve current
// owned Pods (capped at 500); Pod requests enforce cache namespace coverage
// and fall back to name-only lookup on a cache miss inside a covered namespace.
func (h Routes) handleWorkloadGPUTelemetry(w http.ResponseWriter, r *http.Request) {
	status, body := h.workloadGPUTelemetry(r, chi.URLParam(r, "kind"), chi.URLParam(r, "namespace"), chi.URLParam(r, "name"), false)
	writeGPUTelemetry(w, status, body)
}

func (h Routes) workloadGPUTelemetry(r *http.Request, rawKind, namespace, name string, skipWithoutGPU bool) (int, any) {
	target, refusalStatus, refusal := gpuWorkloadTarget(r, rawKind, namespace, name)
	if refusal != nil {
		return refusalStatus, refusal
	}
	kind := target.Kind

	client, connectionErr := h.Capture(r.Context())
	if connectionErr != nil {
		if errors.Is(connectionErr, ErrPrometheusUnavailable) {
			return gpuTelemetryStatus(http.StatusOK, GPUTelemetryPrometheusUnavailable, target, connectionErr.Error())
		}
		return gpuTelemetryError(http.StatusServiceUnavailable, connectionErr.Error())
	}

	podScope, failure := resolveGPUWorkloadPodScope(r.Context(), client.cache, kind, namespace, name)
	if failure != nil {
		if failure.status == "" {
			return 0, nil
		}
		return gpuTelemetryStatus(failure.httpStatus, failure.status, target, failure.reason)
	}

	opts := gpuRequestOptions(r)
	opts.skipWithoutGPU = skipWithoutGPU
	opts.podScope = &podScope
	opts.previousPods = opts.useRange && r.URL.Query().Get("previousPods") == "true" &&
		(kind == "Deployment" || kind == "StatefulSet" || kind == "DaemonSet")
	opts.canReadNode = canRead(r, "", "nodes", "", "get")
	opts.canReadPod = func(ns string) bool {
		return canRead(r, "", "pods", ns, "get")
	}
	return h.serveGPUTelemetryWithClient(r, client, target, opts)
}

// handleClusterGPUTelemetry serves GET /api/prometheus/gpu/cluster (optional
// ?range=). Gated on all-namespace `list pods` plus cluster-scoped `list nodes`;
// per-namespace `get pods` and cache namespace coverage additionally redact
// unauthorized Pod identities on returned device rows.
func (h Routes) handleClusterGPUTelemetry(w http.ResponseWriter, r *http.Request) {
	target := GPUTarget{Scope: GPUTargetScopeCluster}
	if !canReadClusterWideMetrics(r) || !canRead(r, "", "nodes", "", "list") {
		status, body := gpuTelemetryStatus(http.StatusForbidden, GPUTelemetryAccessDenied, target, "Cluster-wide GPU telemetry requires permission to list Pods and Nodes across all namespaces.")
		writeJSON(w, status, body)
		return
	}
	opts := gpuRequestOptions(r)
	opts.canReadNode = true
	opts.canReadPod = func(namespace string) bool {
		return canRead(r, "", "pods", namespace, "get")
	}
	status, body := h.serveGPUTelemetry(r, target, opts)
	writeGPUTelemetry(w, status, body)
}

func gpuClusterSummaryStatus(httpStatus int, status GPUTelemetryState, reason string) (int, GPUClusterSummaryResponse) {
	resp := GPUClusterSummaryResponse{
		Status:      status,
		Reason:      reason,
		Schema:      GPUSchemaNone,
		EvaluatedAt: time.Now().Unix(),
		Buckets:     []GPUTelemetryBucket{},
	}
	if httpStatus >= 400 {
		resp.Error = reason
	}
	return httpStatus, resp
}

// handleClusterGPUTelemetrySummary serves GET /api/prometheus/gpu/cluster-summary:
// an instant-only, bounded O(buckets) cluster summary reusing the exact same
// RBAC gate as handleClusterGPUTelemetry (all-namespace `list pods` plus
// cluster-scoped `list nodes`). Range parameters (`range`, `start`, `end`) are
// rejected with HTTP 400 so summary calls never fan out historical range queries.
func (h Routes) handleClusterGPUTelemetrySummary(w http.ResponseWriter, r *http.Request) {
	target := GPUTarget{Scope: GPUTargetScopeCluster}
	if !canReadClusterWideMetrics(r) || !canRead(r, "", "nodes", "", "list") {
		status, body := gpuClusterSummaryStatus(http.StatusForbidden, GPUTelemetryAccessDenied, "Cluster-wide GPU telemetry requires permission to list Pods and Nodes across all namespaces.")
		writeJSON(w, status, body)
		return
	}
	q := r.URL.Query()
	if q.Has("range") || q.Has("start") || q.Has("end") {
		status, body := gpuTelemetryError(http.StatusBadRequest, "cluster GPU telemetry summary is instant-only and does not accept range, start, or end parameters")
		writeGPUTelemetry(w, status, body)
		return
	}
	opts := gpuTelemetryOptions{
		now:         time.Now(),
		canReadNode: true,
		canReadPod: func(namespace string) bool {
			return canRead(r, "", "pods", namespace, "get")
		},
	}
	status, body := h.serveGPUTelemetry(r, target, opts)
	if resp, ok := body.(GPUTelemetryResponse); ok {
		body = SummarizeClusterGPUTelemetry(resp)
	}
	writeGPUTelemetry(w, status, body)
}

// GPUTelemetryFor answers the Node route (namespace ignored) or the workload
// route for one target as an instant read, through the same handler and gate,
// for the caller on ctx, and returns the route's JSON body.
func (h Routes) GPUTelemetryFor(ctx context.Context, kind, namespace, name string) []byte {
	// AuthGate reads the caller from a request; a bare GET carries no ?range.
	r := (&http.Request{Method: http.MethodGet, URL: &url.URL{Path: "/"}}).WithContext(ctx)
	var body any
	if kind == "Node" {
		_, body = h.nodeGPUTelemetry(r, name, true)
	} else {
		_, body = h.workloadGPUTelemetry(r, kind, namespace, name, true)
	}
	if body == nil {
		return nil
	}
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(body); err != nil {
		return nil
	}
	return buf.Bytes()
}

// gpuNotInUse names why target cannot be using a GPU, or returns "" when it
// may be or Radar cannot tell. A Node needs no GPU signals (the ones
// gpuNodeAnchors uses, plus maybeGPUNode's) on a cluster that discovery shows
// serves no DRA ResourceSlices. A Pod
// or workload is decided from the Pods the read would query, never from a
// template, so a workload and its Pods cannot disagree: it must have current
// Pods, and every one of them must be cached, request no GPU and hold no
// resource claim.
func gpuNotInUse(ctx context.Context, cache *k8s.ResourceCache, target GPUTarget, scope *PodScope) string {
	if cache == nil {
		return ""
	}
	if target.Scope == GPUTargetScopeNode {
		if cache.Nodes() == nil {
			return ""
		}
		node, err := cache.Nodes().Get(target.Name)
		if err != nil || nodeHasGPUSignals(node) || maybeGPUNode(node) {
			return ""
		}
		// A missing group proves nothing when discovery failed for it.
		discovery := k8s.BoundOrCurrent(ctx).Discovery()
		if discovery == nil || discovery.LastRefreshFailed() || discovery.GroupHadPartialDiscovery("resource.k8s.io") {
			return ""
		}
		if _, served := discovery.GetGVRWithGroup("ResourceSlice", "resource.k8s.io"); served {
			return ""
		}
		return "This Node shows no NVIDIA GPU capacity or labels, so Radar did not read GPU telemetry."
	}
	if scope == nil || cache.Pods() == nil || scope.Partial() {
		return ""
	}
	if len(scope.CurrentPods) == 0 {
		return ""
	}
	for _, name := range scope.CurrentPods {
		pod, err := cache.Pods().Pods(target.Namespace).Get(name)
		if err != nil || len(pod.Spec.ResourceClaims) > 0 || podRequestsAnyGPU(pod) || podHasHAMi(pod) {
			return ""
		}
		for key := range accelerators.EffectivePodAcceleratorRequests(pod) {
			if accelerators.IsGPUCountKey(key) {
				return ""
			}
		}
	}
	if target.Kind == "Pod" {
		return "This Pod requests no GPU, so Radar did not read GPU telemetry."
	}
	return fmt.Sprintf("None of this workload's %d current Pods requests a GPU, so Radar did not read GPU telemetry.", len(scope.CurrentPods))
}

// maybeGPUNode reports signals that a Node may carry GPUs which
// nodeHasGPUSignals does not count: GKE's accelerator label, set before the
// device plugin advertises capacity, and HAMi's node annotations. Skipping a
// read wrongly hides telemetry, so the skip errs wider than the engine's rule.
func maybeGPUNode(node *corev1.Node) bool {
	if node.Labels["cloud.google.com/gke-accelerator"] != "" {
		return true
	}
	for k := range node.Annotations {
		if strings.HasPrefix(k, "hami.io/") {
			return true
		}
	}
	return false
}

func (h Routes) serveGPUTelemetry(r *http.Request, target GPUTarget, opts gpuTelemetryOptions) (int, any) {
	client, connectionErr := h.Capture(r.Context())
	if connectionErr != nil {
		if errors.Is(connectionErr, ErrPrometheusUnavailable) {
			return gpuTelemetryStatus(http.StatusOK, GPUTelemetryPrometheusUnavailable, target, connectionErr.Error())
		}
		return gpuTelemetryError(http.StatusServiceUnavailable, connectionErr.Error())
	}
	return h.serveGPUTelemetryWithClient(r, client, target, opts)
}

func (h Routes) serveGPUTelemetryWithClient(r *http.Request, client *Client, target GPUTarget, opts gpuTelemetryOptions) (int, any) {
	generation, epoch := client.DiscoveryGeneration(), client.BackendEpoch()
	opts.canReadPod = podReadableInCache(client.cache, opts.canReadPod)
	if opts.skipWithoutGPU {
		if reason := gpuNotInUse(r.Context(), client.cache, target, opts.podScope); reason != "" {
			return gpuTelemetryStatus(http.StatusOK, GPUTelemetryNoGPURequested, target, reason)
		}
	}
	queryCtx, cancel := context.WithTimeout(r.Context(), gpuQueryTimeout)
	defer cancel()
	deps := productionGPUDeps(queryCtx, client)
	var resp GPUTelemetryResponse
	var err error
	if opts.previousPods {
		resp, err = collectGPUWorkloadHistory(queryCtx, deps, target, opts, client.planGPUWorkloadHistory(queryCtx, opts))
	} else {
		resp, err = collectGPUTelemetry(queryCtx, deps, target, opts)
	}
	if client.Closed() || portforward.IsMemberClosed(r.Context(), err) {
		return gpuTelemetryError(http.StatusServiceUnavailable, ConnectionClosedMessage)
	}
	if errors.Is(err, errDiscoverySuperseded) || generation != client.DiscoveryGeneration() || epoch != client.BackendEpoch() {
		return gpuTelemetryError(http.StatusConflict, "metrics connection changed; retry the request")
	}
	if err != nil {
		if r.Context().Err() != nil {
			return 0, nil
		}
		return gpuTelemetryStatus(http.StatusOK, GPUTelemetryQueryFailed, target, sanitizeGPUQueryError("request", err))
	}
	return http.StatusOK, resp
}

func (c *Client) planGPUWorkloadHistory(ctx context.Context, opts gpuTelemetryOptions) workloadHistoryPlan {
	ctx, cancel := context.WithTimeout(ctx, gpuHistoryPlanTimeout)
	defer cancel()
	scope := *opts.podScope
	// The cluster proof is bounded to the anchors the other workload charts use.
	scope.Identities = scope.Identities[:min(len(scope.Identities), workloadMetricsMaxPods)]
	return c.planWorkloadHistory(ctx, scope, opts.start, opts.end, opts.step)
}

// podReadableInCache narrows canReadPod (nil allows every namespace) to the
// namespaces the cache's Pod informer covers. The node telemetry route and the
// node advisory both use it, so they agree on which Pods a caller may see.
func podReadableInCache(cache *k8s.ResourceCache, canReadPod func(namespace string) bool) func(namespace string) bool {
	if cache == nil {
		return canReadPod
	}
	return func(ns string) bool {
		return cache.KindCoversNamespace("pods", ns) && (canReadPod == nil || canReadPod(ns))
	}
}

// gpuScopeFailure is why a workload's Pods could not be established. An empty
// status means the request was cancelled and nothing should be written.
type gpuScopeFailure struct {
	httpStatus int
	status     GPUTelemetryState
	reason     string
}

// resolveGPUWorkloadPodScope establishes the Pods a workload GPU read names.
// Pod requests enforce cache namespace coverage and fall back to name-only
// lookup on a cache miss inside a covered namespace; controller kinds resolve
// current owned Pods (capped at 500). Callers own the per-user gate.
func resolveGPUWorkloadPodScope(ctx context.Context, cache *k8s.ResourceCache, kind, namespace, name string) (PodScope, *gpuScopeFailure) {
	if cache == nil {
		return PodScope{}, &gpuScopeFailure{http.StatusServiceUnavailable, GPUTelemetryQueryFailed, "Cluster cache is not ready."}
	}
	if strings.EqualFold(kind, "Pod") {
		if !cache.KindCoversNamespace("pods", namespace) {
			return PodScope{}, &gpuScopeFailure{http.StatusForbidden, GPUTelemetryAccessDenied, "Cluster cache is not scoped to namespace " + namespace + "."}
		}
		if cache.Pods() != nil {
			if p, err := cache.Pods().Pods(namespace).Get(name); err == nil && p != nil {
				return PodScopeFromPods("Pod", namespace, name, []*corev1.Pod{p}, 1), nil
			}
		}
		return PodScope{
			Kind:         "Pod",
			Namespace:    namespace,
			Name:         name,
			CurrentPods:  []string{name},
			CurrentTotal: 1,
			Selection:    prom.SelectPods(namespace, []string{name}),
		}, nil
	}
	resolved, err := ResolvePodScope(ctx, cache, kind, namespace, name, restMaxScopePods)
	switch {
	case err == nil:
		return resolved, nil
	case errors.Is(err, k8s.ErrWorkloadAccessDenied):
		return PodScope{}, &gpuScopeFailure{http.StatusForbidden, GPUTelemetryAccessDenied, "Cluster cache cannot establish the workload's Pod membership: " + err.Error()}
	case errors.Is(err, k8s.ErrWorkloadCacheWarming):
		return PodScope{}, &gpuScopeFailure{http.StatusServiceUnavailable, GPUTelemetryQueryFailed, "Cluster cache is still loading the workload's Pods: " + err.Error()}
	case errors.Is(err, context.Canceled):
		return PodScope{}, &gpuScopeFailure{}
	default:
		return PodScope{}, &gpuScopeFailure{http.StatusBadGateway, GPUTelemetryQueryFailed, "Could not resolve the workload's Pods: " + err.Error()}
	}
}

// gpuWorkloadTarget canonicalizes the workload GPU route's kind and applies
// its per-user gate (GPUWorkloadGate) for the request's caller. A non-nil
// body is the refusal to write.
func gpuWorkloadTarget(r *http.Request, rawKind, namespace, name string) (GPUTarget, int, any) {
	target, refusal := GPUWorkloadGate(rawKind, namespace, name, func(group, resource, namespace, verb string) bool {
		return canRead(r, group, resource, namespace, verb)
	})
	switch {
	case target.Kind == "":
		status, body := gpuTelemetryError(http.StatusBadRequest, refusal)
		return GPUTarget{}, status, body
	case refusal != "":
		status, body := gpuTelemetryStatus(http.StatusForbidden, GPUTelemetryAccessDenied, target, refusal)
		return target, status, body
	}
	return target, 0, nil
}

// GPUWorkloadGate is the workload GPU routes' per-user gate, with can
// answering for the caller: `get` on the kind in its namespace, plus
// `list pods` there for controller kinds. It returns the canonical target and
// "" when allowed, the reason otherwise; an unsupported kind returns an empty
// target Kind.
func GPUWorkloadGate(rawKind, namespace, name string, can func(group, resource, namespace, verb string) bool) (GPUTarget, string) {
	kind := CanonicalGPUWorkloadKind(rawKind)
	if kind == "" {
		return GPUTarget{}, "unsupported resource kind for GPU telemetry: " + rawKind
	}
	target := GPUTarget{Scope: GPUTargetScopeWorkload, Kind: kind, Namespace: namespace, Name: name}
	group, resource, _, ok := metricsKindResource(kind)
	canGet := ok && can(group, resource, namespace, "get")
	if strings.EqualFold(kind, "Pod") {
		if !canGet {
			return target, "GPU telemetry for a Pod requires permission to get Pods in its namespace."
		}
	} else if !canGet || !can("", "pods", namespace, "list") {
		return target, "GPU telemetry for a workload requires permission to get the workload and list Pods in its namespace."
	}
	return target, ""
}

// CanonicalGPUWorkloadKind returns the canonical casing of a workload kind the
// GPU routes accept, or "" when unsupported.
func CanonicalGPUWorkloadKind(raw string) string {
	for _, k := range prom.SupportedKinds() {
		if strings.EqualFold(k, raw) && !strings.EqualFold(k, "Node") {
			return k
		}
	}
	return ""
}
