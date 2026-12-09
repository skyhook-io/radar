package mcp

import (
	"context"
	"errors"

	"github.com/skyhook-io/radar/internal/connectionruntime"
	"github.com/skyhook-io/radar/internal/k8s"
	prometheuspkg "github.com/skyhook-io/radar/internal/prometheus"
)

// attachGPUAdvisory answers include=gpu-advisory with the same decision and
// reason codes as the REST advisory route, behind the same toggle and the same
// gate: get_resource already read the workload as the caller; this adds the
// route's namespace access and, for controller kinds, `list pods` there.
func attachGPUAdvisory(ctx context.Context, result map[string]any, kind, group, namespace, name string) {
	if !prometheuspkg.GPUAdvisoryEnabled() {
		result["gpuAdvisoryError"] = "the GPU efficiency advisory is not enabled on this Radar"
		return
	}
	wantGroup, _, builtin := k8s.NamespacedBuiltinGVR(kind)
	if !prometheuspkg.IsGPUWorkloadKind(kind) || !builtin || group != wantGroup {
		result["gpuAdvisoryError"] = "gpu-advisory is available for Pods, Deployments, StatefulSets, DaemonSets, ReplicaSets, Jobs and CronJobs"
		return
	}
	if pinExcludesVisible(ctx, []string{namespace}) || !checkNamespaceAccess(ctx, namespace) ||
		(normalizeDisplayKind(kind) != "Pod" && !canReadInNamespace(ctx, "", "pods", namespace, "list")) {
		result["gpuAdvisoryError"] = "forbidden: the GPU advisory needs access to the workload's namespace and permission to list its Pods"
		return
	}
	client, err := connectionruntime.CaptureMetrics(ctx)
	if errors.Is(err, prometheuspkg.ErrPrometheusUnavailable) {
		result["gpuAdvisory"] = map[string]any{"status": prometheuspkg.GPUTelemetryPrometheusUnavailable, "reason": err.Error()}
		return
	}
	if err != nil {
		result["gpuAdvisoryError"] = err.Error()
		return
	}
	resp, err := client.GPUAdvisoryForWorkload(ctx, kind, namespace, name)
	if err != nil {
		result["gpuAdvisoryError"] = err.Error()
		return
	}
	result["gpuAdvisory"] = resp
}
