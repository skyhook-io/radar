package mcp

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/skyhook-io/radar/internal/connectionruntime"
	"github.com/skyhook-io/radar/internal/k8s"
	prometheuspkg "github.com/skyhook-io/radar/internal/prometheus"
	"github.com/skyhook-io/radar/pkg/gpuadvisory"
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
	result["gpuAdvisory"] = gpuAdvisoryForModel(resp)
}

type gpuAdvisoryModelSummary struct {
	Devices    int                        `json:"devices"`
	Firing     int                        `json:"firing"`
	Suppressed map[gpuadvisory.Reason]int `json:"suppressed,omitempty"`
}

// gpuAdvisoryModelAnswer's Devices shadows the embedded response's.
type gpuAdvisoryModelAnswer struct {
	prometheuspkg.GPUAdvisoryResponse
	Devices          []prometheuspkg.GPUAdvisoryDevice `json:"devices"`
	Summary          gpuAdvisoryModelSummary           `json:"summary"`
	DevicesShown     int                               `json:"devicesShown"`
	DevicesTruncated bool                              `json:"devicesTruncated"`
	Note             string                            `json:"note"`
}

// gpuAdvisoryForModel returns the route's response as is up to gpuDeviceLimit
// devices; past it, keeps that many, firing ones first, with a summary of
// every device. reviewed_actions stays as judged over every device.
func gpuAdvisoryForModel(resp prometheuspkg.GPUAdvisoryResponse) any {
	all := resp.Devices
	if len(all) <= gpuDeviceLimit {
		return resp
	}
	summary := gpuAdvisoryModelSummary{Devices: len(all), Suppressed: map[gpuadvisory.Reason]int{}}
	for _, d := range all {
		if d.Fire {
			summary.Firing++
		} else {
			summary.Suppressed[d.Reason]++
		}
	}
	ordered := slices.Clone(all)
	slices.SortStableFunc(ordered, func(a, b prometheuspkg.GPUAdvisoryDevice) int {
		switch {
		case a.Fire == b.Fire:
			return 0
		case a.Fire:
			return -1
		default:
			return 1
		}
	})
	out := gpuAdvisoryModelAnswer{GPUAdvisoryResponse: resp, Devices: ordered[:gpuDeviceLimit], Summary: summary, DevicesShown: gpuDeviceLimit, DevicesTruncated: true}
	out.GPUAdvisoryResponse.Devices = nil
	out.Note = fmt.Sprintf("Showing %d of %d GPUs, firing ones first; summary covers all %d. For the others, call get_resource include=gpu-advisory on one Pod or Node.", gpuDeviceLimit, len(all), len(all))
	return out
}
