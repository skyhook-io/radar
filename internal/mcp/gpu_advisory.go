package mcp

import (
	"context"
	"errors"

	"github.com/skyhook-io/radar/internal/connectionruntime"
	"github.com/skyhook-io/radar/internal/k8s"
	prometheuspkg "github.com/skyhook-io/radar/internal/prometheus"
)

// attachGPUAdvisory answers include=gpu-advisory with the same response as the
// REST advisory routes, behind the same toggle and the same gate: get_resource
// already read the object as the caller; this adds the matching route's checks.
func attachGPUAdvisory(ctx context.Context, result map[string]any, kind, group, namespace, name string) {
	if !prometheuspkg.GPUAdvisoryEnabled() {
		result["gpuAdvisoryError"] = "the GPU efficiency advisory is not enabled on this Radar"
		return
	}
	var read func(*prometheuspkg.Client) (prometheuspkg.GPUAdvisoryResponse, error)
	var target prometheuspkg.GPUTarget
	wantGroup, _, builtin := k8s.NamespacedBuiltinGVR(kind)
	switch {
	case normalizeDisplayKind(kind) == "Node" && group == "":
		// The node GPU telemetry route's gate: `get nodes`, then `get pods` per
		// namespace for the Pods it names.
		if !canReadInNamespace(ctx, "", "nodes", "", "get") {
			result["gpuAdvisoryError"] = "forbidden: the GPU advisory for a Node needs permission to get Nodes"
			return
		}
		target = prometheuspkg.GPUTarget{Scope: prometheuspkg.GPUTargetScopeNode, Kind: "Node", Name: name}
		access := prometheuspkg.GPUAdvisoryNodeAccess{
			CanReadPod: func(ns string) bool { return canReadInNamespace(ctx, "", "pods", ns, "get") },
			CanGet:     func(g, resource, ns string) bool { return canReadInNamespace(ctx, g, resource, ns, "get") },
		}
		read = func(c *prometheuspkg.Client) (prometheuspkg.GPUAdvisoryResponse, error) {
			return c.GPUAdvisoryForNode(ctx, name, access)
		}
	case prometheuspkg.CanonicalGPUWorkloadKind(kind) != "" && builtin && group == wantGroup:
		if pinExcludesVisible(ctx, []string{namespace}) || !checkNamespaceAccess(ctx, namespace) ||
			(normalizeDisplayKind(kind) != "Pod" && !canReadInNamespace(ctx, "", "pods", namespace, "list")) {
			result["gpuAdvisoryError"] = "forbidden: the GPU advisory needs access to the workload's namespace and permission to list its Pods"
			return
		}
		target = prometheuspkg.GPUTarget{Scope: prometheuspkg.GPUTargetScopeWorkload, Kind: prometheuspkg.CanonicalGPUWorkloadKind(kind), Namespace: namespace, Name: name}
		read = func(c *prometheuspkg.Client) (prometheuspkg.GPUAdvisoryResponse, error) {
			return c.GPUAdvisoryForWorkload(ctx, kind, namespace, name)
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
