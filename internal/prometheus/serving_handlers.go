package prometheus

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/portforward"
)

func servingStatusResponse(httpStatus int, status ServingMetricsState, target ServingTarget, reason string) (int, ServingMetricsResponse) {
	resp := ServingMetricsResponse{
		Status: status,
		Engine: ServingEngineNone,
		Reason: reason,
		Target: target,
	}
	if httpStatus >= 400 {
		resp.Error = reason
	}
	return httpStatus, resp
}

// handleWorkloadServingMetrics serves
// GET /api/prometheus/serving/workloads/{kind}/{namespace}/{name}?range=10m|30m|1h|3h|6h|12h|24h|48h|7d|14d
//
// Reuses the exact same workload kind validation, RBAC gate (get workload +
// list pods for controllers; get pods for Pod), and pod-scope resolution as
// handleWorkloadGPUTelemetry.
func (h Routes) handleWorkloadServingMetrics(w http.ResponseWriter, r *http.Request) {
	rawKind := chi.URLParam(r, "kind")
	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")

	gpuTarget, refusal := GPUWorkloadGate(rawKind, namespace, name, func(group, resource, ns, verb string) bool {
		return canRead(r, group, resource, ns, verb)
	})
	if gpuTarget.Kind == "" {
		writeError(w, http.StatusBadRequest, "unsupported resource kind for serving metrics: "+rawKind)
		return
	}
	target := ServingTarget{Kind: gpuTarget.Kind, Namespace: namespace, Name: name}
	if refusal != "" {
		msg := strings.Replace(refusal, "GPU telemetry", "Serving metrics", 1)
		status, body := servingStatusResponse(http.StatusForbidden, ServingMetricsAccessDenied, target, msg)
		writeJSON(w, status, body)
		return
	}

	client, connectionErr := h.Capture(r.Context())
	if connectionErr != nil {
		if errors.Is(connectionErr, ErrPrometheusUnavailable) {
			status, body := servingStatusResponse(http.StatusOK, ServingMetricsPrometheusUnavailable, target, sanitizeGPUConnectError(connectionErr))
			writeJSON(w, status, body)
			return
		}
		writeError(w, http.StatusServiceUnavailable, "Metrics client is unavailable.")
		return
	}

	podScope, failure := resolveServingWorkloadPodScope(r.Context(), client.cache, target.Kind, namespace, name)
	if failure != nil {
		if failure.status == "" {
			return
		}
		mappedStatus := ServingMetricsQueryFailed
		if failure.status == GPUTelemetryAccessDenied {
			mappedStatus = ServingMetricsAccessDenied
		}
		status, body := servingStatusResponse(failure.httpStatus, mappedStatus, target, failure.reason)
		writeJSON(w, status, body)
		return
	}

	rangeName := normalizeTimeRange(strings.TrimSpace(r.URL.Query().Get("range")))
	start, end, step := alignSubstrateRange(parseTimeRange(rangeName))

	generation, epoch := client.DiscoveryGeneration(), client.BackendEpoch()
	queryCtx, cancel := context.WithTimeout(r.Context(), gpuQueryTimeout)
	defer cancel()

	deps := productionGPUDeps(queryCtx, client)
	resp, err := collectServingMetrics(queryCtx, deps, target, servingOptions{
		rangeName: rangeName,
		start:     start,
		end:       end,
		step:      step,
		podScope:  podScope,
	})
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
		status, body := servingStatusResponse(http.StatusOK, ServingMetricsQueryFailed, target, sanitizeServingQueryError("request", err))
		writeJSON(w, status, body)
		return
	}

	writeJSON(w, http.StatusOK, resp)
}

func resolveServingWorkloadPodScope(ctx context.Context, cache *k8s.ResourceCache, kind, namespace, name string) (PodScope, *gpuScopeFailure) {
	if cache == nil {
		return PodScope{}, &gpuScopeFailure{http.StatusServiceUnavailable, GPUTelemetryQueryFailed, "Cluster cache is not ready."}
	}
	if strings.EqualFold(kind, "Pod") {
		return resolveGPUWorkloadPodScope(ctx, cache, kind, namespace, name)
	}
	resolved, err := ResolvePodScope(ctx, cache, kind, namespace, name, servingMaxScopePods)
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
