package mcp

import (
	"context"
	"errors"

	"github.com/skyhook-io/radar/internal/connectionruntime"
	"github.com/skyhook-io/radar/internal/k8s"
	prometheuspkg "github.com/skyhook-io/radar/internal/prometheus"
)

// attachGPUAdvisory answers include=gpu-advisory with the same response as the
// REST advisory routes, behind the same toggle and the same per-kind gate
// (`get nodes` for a Node; GPUWorkloadGate for a workload), on top of
// get_resource's own read check. Like include=gpu, a target that cannot be
// using a GPU answers no_gpu_requested without a Prometheus query.
func attachGPUAdvisory(ctx context.Context, result map[string]any, kind, group, namespace, name string) {
	if !prometheuspkg.GPUAdvisoryEnabled() {
		result["gpuAdvisoryError"] = "the GPU efficiency advisory is not enabled on this Radar"
		return
	}
	var read func(*prometheuspkg.Client) (prometheuspkg.GPUAdvisoryResponse, error)
	var target prometheuspkg.GPUTarget
	wantGroup, _, builtin := k8s.NamespacedBuiltinGVR(kind)
	can := func(g, resource, ns, verb string) bool { return canReadInNamespace(ctx, g, resource, ns, verb) }
	switch {
	case normalizeDisplayKind(kind) == "Node" && group == "":
		// The node GPU telemetry route's gate: `get nodes`, then `get pods` per
		// namespace for the Pods it names.
		if !can("", "nodes", "", "get") {
			result["gpuAdvisoryError"] = "forbidden: the GPU advisory for a Node needs permission to get Nodes"
			return
		}
		target = prometheuspkg.GPUTarget{Scope: prometheuspkg.GPUTargetScopeNode, Kind: "Node", Name: name}
		// Like the REST gate, RBAC alone is not enough: Radar's own namespace
		// limits (allow-list, --namespace pin) also bound the Pods named.
		canInNamespace := func(g, resource, ns string) bool {
			return can(g, resource, ns, "get") && !pinExcludesVisible(ctx, []string{ns}) && checkNamespaceAccess(ctx, ns)
		}
		access := prometheuspkg.GPUAdvisoryNodeAccess{
			CanReadPod: func(ns string) bool { return canInNamespace("", "pods", ns) },
			CanGet:     canInNamespace,
		}
		read = func(c *prometheuspkg.Client) (prometheuspkg.GPUAdvisoryResponse, error) {
			return c.GPUAdvisoryForNode(ctx, name, access, true)
		}
	case prometheuspkg.CanonicalGPUWorkloadKind(kind) != "" && builtin && group == wantGroup:
		if pinExcludesVisible(ctx, []string{namespace}) || !checkNamespaceAccess(ctx, namespace) {
			result["gpuAdvisoryError"] = "forbidden: the GPU advisory needs access to the workload's namespace"
			return
		}
		var refusal string
		if target, refusal = prometheuspkg.GPUWorkloadGate(kind, namespace, name, can); refusal != "" {
			result["gpuAdvisoryError"] = "forbidden: " + refusal
			return
		}
		read = func(c *prometheuspkg.Client) (prometheuspkg.GPUAdvisoryResponse, error) {
			return c.GPUAdvisoryForWorkload(ctx, kind, namespace, name, true)
		}
	default:
		result["gpuAdvisoryError"] = "gpu-advisory is available for Nodes, Pods, Deployments, StatefulSets, DaemonSets, ReplicaSets, Jobs and CronJobs"
		return
	}
	client, err := connectionruntime.CaptureMetrics(ctx)
	if errors.Is(err, prometheuspkg.ErrPrometheusUnavailable) {
		result["gpuAdvisory"] = prometheuspkg.GPUAdvisoryStatusResponse(target, prometheuspkg.GPUTelemetryPrometheusUnavailable, err.Error())
		return
	}
	if err != nil {
		result["gpuAdvisoryError"] = err.Error()
		return
	}
	resp, err := read(client)
	if err != nil {
		result["gpuAdvisoryError"] = err.Error()
		return
	}
	result["gpuAdvisory"] = resp
}
