package mcp

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/skyhook-io/radar/internal/connectionruntime"
	"github.com/skyhook-io/radar/internal/k8s"
	prometheuspkg "github.com/skyhook-io/radar/internal/prometheus"
	"github.com/skyhook-io/radar/pkg/prom"
)

// attachGPUTelemetry answers include=gpu with the body the REST Node or
// workload GPU route returns for the same target, served by that route's
// handler so its gate, scope checks and states apply unchanged. Group must
// match the builtin so a look-alike CRD kind is refused.
func attachGPUTelemetry(ctx context.Context, result map[string]any, kind, group, namespace, name string) {
	wantGroup, _, builtin := k8s.NamespacedBuiltinGVR(kind)
	if kind == "Node" {
		wantGroup, _, builtin = k8s.ClusterOnlyKindGVR(kind)
	}
	if !builtin || group != wantGroup || !slices.Contains(prom.SupportedKinds(), kind) {
		result["gpuError"] = "gpu is available for Nodes, Pods, Deployments, StatefulSets, DaemonSets, ReplicaSets, Jobs and CronJobs"
		return
	}
	body := prometheuspkg.Routes{Capture: connectionruntime.CaptureMetrics}.GPUTelemetryFor(ctx, kind, namespace, name)
	var parsed struct {
		Status string `json:"status"`
		Error  string `json:"error"`
	}
	switch {
	case json.Unmarshal(body, &parsed) != nil:
		result["gpuError"] = "GPU telemetry read did not complete"
	case parsed.Status != "":
		result["gpu"] = json.RawMessage(body)
	default:
		result["gpuError"] = parsed.Error
	}
}
