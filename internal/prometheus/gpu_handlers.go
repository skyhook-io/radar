package prometheus

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/portforward"
	"github.com/skyhook-io/radar/pkg/prom"
	corev1 "k8s.io/api/core/v1"
)

func writeGPUTelemetryStatus(w http.ResponseWriter, httpStatus int, status GPUTelemetryState, target GPUTarget, reason string) {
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
	writeJSON(w, httpStatus, resp)
}

const gpuQueryTimeout = 25 * time.Second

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
// `get nodes` via AuthGate; Pod identities, samples, distinctPodUids, and
// coResidentPods are redacted when the caller lacks `get pods` in that
// namespace or the cluster cache is namespace-pinned away from it.
//
// HTTP status contract across GPU telemetry routes:
//   - 200: GPUTelemetryResponse for available, prometheus_unavailable,
//     query_failed, exporter_absent, no_series_for_target, and withheld
//     clusterScope (scope_unprovable). Callers must check status.
//   - 400: {"error": ...} for unsupported workload kind.
//   - 403: GPUTelemetryResponse (status=access_denied + error)
//     for RBAC or cache namespace-pin denials.
//   - 409: {"error": ...} when the metrics connection changed mid-request.
//   - 502/503: GPUTelemetryResponse (cache readiness/pod-scope failure) or
//     {"error": ...} (connection closed/capture failure).
func (h Routes) handleNodeGPUTelemetry(w http.ResponseWriter, r *http.Request) {
	nodeName := chi.URLParam(r, "name")
	target := GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: nodeName}
	if !canRead(r, "", "nodes", "", "get") {
		writeGPUTelemetryStatus(w, http.StatusForbidden, GPUTelemetryAccessDenied, target, "GPU telemetry for a Node requires permission to get Nodes.")
		return
	}
	opts := gpuRequestOptions(r)
	opts.canReadNode = true
	opts.canReadPod = func(namespace string) bool {
		return canRead(r, "", "pods", namespace, "get")
	}
	h.serveGPUTelemetry(w, r, target, opts)
}

// handleWorkloadGPUTelemetry serves
// GET /api/prometheus/gpu/workloads/{kind}/{namespace}/{name} (optional ?range=).
// Accepts case-insensitive singular kinds from prom.SupportedKinds() excluding
// Node (Pod, Deployment, StatefulSet, DaemonSet, ReplicaSet, Job, CronJob) and
// echoes canonical casing in target.kind. Controller kinds resolve current
// owned Pods (capped at 500); Pod requests enforce cache namespace coverage
// and fall back to name-only lookup on a cache miss inside a covered namespace.
func (h Routes) handleWorkloadGPUTelemetry(w http.ResponseWriter, r *http.Request) {
	rawKind := chi.URLParam(r, "kind")
	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")

	kind := ""
	for _, k := range prom.SupportedKinds() {
		if strings.EqualFold(k, rawKind) && !strings.EqualFold(k, "Node") {
			kind = k
			break
		}
	}
	if kind == "" {
		writeError(w, http.StatusBadRequest, "unsupported resource kind for GPU telemetry: "+rawKind)
		return
	}
	target := GPUTarget{Scope: GPUTargetScopeWorkload, Kind: kind, Namespace: namespace, Name: name}

	if strings.EqualFold(kind, "Pod") {
		if !canReadMetricsResource(r, kind, namespace) {
			writeGPUTelemetryStatus(w, http.StatusForbidden, GPUTelemetryAccessDenied, target, "GPU telemetry for a Pod requires permission to get Pods in its namespace.")
			return
		}
	} else {
		if !canReadMetricsResource(r, kind, namespace) || !canRead(r, "", "pods", namespace, "list") {
			writeGPUTelemetryStatus(w, http.StatusForbidden, GPUTelemetryAccessDenied, target, "GPU telemetry for a workload requires permission to get the workload and list Pods in its namespace.")
			return
		}
	}

	client, connectionErr := h.Capture(r.Context())
	if connectionErr != nil {
		if errors.Is(connectionErr, ErrPrometheusUnavailable) {
			writeGPUTelemetryStatus(w, http.StatusOK, GPUTelemetryPrometheusUnavailable, target, connectionErr.Error())
			return
		}
		writeError(w, http.StatusServiceUnavailable, connectionErr.Error())
		return
	}

	cache := client.cache
	if cache == nil {
		writeGPUTelemetryStatus(w, http.StatusServiceUnavailable, GPUTelemetryQueryFailed, target, "Cluster cache is not ready.")
		return
	}

	var podScope PodScope
	if strings.EqualFold(kind, "Pod") {
		if !cache.KindCoversNamespace("pods", namespace) {
			writeGPUTelemetryStatus(w, http.StatusForbidden, GPUTelemetryAccessDenied, target, "Cluster cache is not scoped to namespace "+namespace+".")
			return
		}
		if cache.Pods() != nil {
			if p, err := cache.Pods().Pods(namespace).Get(name); err == nil && p != nil {
				podScope = PodScopeFromPods("Pod", namespace, name, []*corev1.Pod{p}, 1)
			}
		}
		if len(podScope.CurrentPods) == 0 {
			podScope = PodScope{
				Kind:         "Pod",
				Namespace:    namespace,
				Name:         name,
				CurrentPods:  []string{name},
				CurrentTotal: 1,
				Selection:    prom.SelectPods(namespace, []string{name}),
			}
		}
	} else {
		resolved, err := ResolvePodScope(r.Context(), cache, kind, namespace, name, restMaxScopePods)
		if err != nil {
			switch {
			case errors.Is(err, k8s.ErrWorkloadAccessDenied):
				writeGPUTelemetryStatus(w, http.StatusForbidden, GPUTelemetryAccessDenied, target, "Cluster cache cannot establish the workload's Pod membership: "+err.Error())
			case errors.Is(err, k8s.ErrWorkloadCacheWarming):
				writeGPUTelemetryStatus(w, http.StatusServiceUnavailable, GPUTelemetryQueryFailed, target, "Cluster cache is still loading the workload's Pods: "+err.Error())
			case errors.Is(err, context.Canceled):
				return
			default:
				writeGPUTelemetryStatus(w, http.StatusBadGateway, GPUTelemetryQueryFailed, target, "Could not resolve the workload's Pods: "+err.Error())
			}
			return
		}
		podScope = resolved
	}

	opts := gpuRequestOptions(r)
	opts.podScope = &podScope
	opts.canReadNode = canRead(r, "", "nodes", "", "get")
	opts.canReadPod = func(ns string) bool {
		return canRead(r, "", "pods", ns, "get")
	}
	h.serveGPUTelemetryWithClient(w, r, client, target, opts)
}

// handleClusterGPUTelemetry serves GET /api/prometheus/gpu/cluster (optional
// ?range=). Gated on all-namespace `list pods` plus cluster-scoped `list nodes`;
// per-namespace `get pods` and cache namespace coverage additionally redact
// unauthorized Pod identities on returned device rows.
func (h Routes) handleClusterGPUTelemetry(w http.ResponseWriter, r *http.Request) {
	target := GPUTarget{Scope: GPUTargetScopeCluster}
	if !canReadClusterWideMetrics(r) || !canRead(r, "", "nodes", "", "list") {
		writeGPUTelemetryStatus(w, http.StatusForbidden, GPUTelemetryAccessDenied, target, "Cluster-wide GPU telemetry requires permission to list Pods and Nodes across all namespaces.")
		return
	}
	opts := gpuRequestOptions(r)
	opts.canReadNode = true
	opts.canReadPod = func(namespace string) bool {
		return canRead(r, "", "pods", namespace, "get")
	}
	h.serveGPUTelemetry(w, r, target, opts)
}

// GPUTelemetryFor answers the Node route (namespace ignored) or the workload
// route for one target as an instant read, through the same handler and gate,
// for the caller on ctx, and returns the route's JSON body.
func (h Routes) GPUTelemetryFor(ctx context.Context, kind, namespace, name string) []byte {
	rctx := chi.NewRouteContext()
	handler := h.handleNodeGPUTelemetry
	if kind != "Node" {
		rctx.URLParams.Add("kind", kind)
		rctx.URLParams.Add("namespace", namespace)
		handler = h.handleWorkloadGPUTelemetry
	}
	rctx.URLParams.Add("name", name)
	rec := httptest.NewRecorder()
	handler(rec, httptest.NewRequestWithContext(context.WithValue(ctx, chi.RouteCtxKey, rctx), http.MethodGet, "/", nil))
	return rec.Body.Bytes()
}

func (h Routes) serveGPUTelemetry(w http.ResponseWriter, r *http.Request, target GPUTarget, opts gpuTelemetryOptions) {
	client, connectionErr := h.Capture(r.Context())
	if connectionErr != nil {
		if errors.Is(connectionErr, ErrPrometheusUnavailable) {
			writeGPUTelemetryStatus(w, http.StatusOK, GPUTelemetryPrometheusUnavailable, target, connectionErr.Error())
			return
		}
		writeError(w, http.StatusServiceUnavailable, connectionErr.Error())
		return
	}
	h.serveGPUTelemetryWithClient(w, r, client, target, opts)
}

func (h Routes) serveGPUTelemetryWithClient(w http.ResponseWriter, r *http.Request, client *Client, target GPUTarget, opts gpuTelemetryOptions) {
	generation, epoch := client.DiscoveryGeneration(), client.BackendEpoch()
	if client.cache != nil {
		baseCanReadPod := opts.canReadPod
		cache := client.cache
		opts.canReadPod = func(ns string) bool {
			if !cache.KindCoversNamespace("pods", ns) {
				return false
			}
			if baseCanReadPod != nil {
				return baseCanReadPod(ns)
			}
			return true
		}
	}
	queryCtx, cancel := context.WithTimeout(r.Context(), gpuQueryTimeout)
	defer cancel()
	deps := productionGPUDeps(queryCtx, client)
	resp, err := collectGPUTelemetry(queryCtx, deps, target, opts)
	if client.Closed() || portforward.IsMemberClosed(r.Context(), err) {
		writeError(w, http.StatusServiceUnavailable, ConnectionClosedMessage)
		return
	}
	if errors.Is(err, errDiscoverySuperseded) || generation != client.DiscoveryGeneration() || epoch != client.BackendEpoch() {
		writeError(w, http.StatusConflict, "metrics connection changed; retry the request")
		return
	}
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		writeGPUTelemetryStatus(w, http.StatusOK, GPUTelemetryQueryFailed, target, sanitizeGPUQueryError("request", err))
		return
	}
	writeJSON(w, http.StatusOK, resp)
}
