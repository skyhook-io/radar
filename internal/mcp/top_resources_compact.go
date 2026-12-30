package mcp

import (
	"fmt"
	"strings"

	"github.com/skyhook-io/radar/internal/k8s"
)

// topResourcesAnswer is top_resources for pods and workloads: the REST
// /api/metrics/top/resources body with each figure once, in millicores and
// MiB. The nanocore and byte copies stay on the REST route.
type topResourcesAnswer struct {
	Kind             string `json:"kind"`
	Sort             string `json:"sort"`
	Namespace        string `json:"namespace,omitempty"`
	MetricsAvailable bool   `json:"metricsAvailable"`

	UsageFreshness *k8s.UsageFreshness `json:"usageFreshness,omitempty"`

	Reason           string            `json:"reason,omitempty"`
	Items            []topResourceItem `json:"items,omitempty"`
	Workloads        []topWorkloadItem `json:"workloads,omitempty"`
	WorkloadCoverage string            `json:"workloadCoverage,omitempty"`
	SkippedNoMetrics int               `json:"skippedNoMetrics,omitempty"`
	NarrowHint       string            `json:"narrowHint,omitempty"`
	Workload         string            `json:"workload,omitempty"`
	VisiblePods      *int              `json:"visiblePods,omitempty"`
}

func compactWorkloadPods(resp k8s.TopMetricsResponse, scope *k8s.TopPodScope, limit int) topResourcesAnswer {
	visible := len(scope.Pods)
	var hints []string
	if omitted := visible - resp.SkippedNoMetrics - len(resp.Items); resp.MetricsAvailable && omitted > 0 {
		hints = append(hints, fmt.Sprintf("lowest-ranked measured Pods omitted by limit: %d", omitted))
		if limit < k8s.MaxTopMetricsLimit {
			hints = append(hints, fmt.Sprintf("raise limit up to %d", k8s.MaxTopMetricsLimit))
		}
	}
	answer := compactTopResources(resp, strings.Join(hints, ". "))
	answer.Workload = scope.Owner.Kind + "/" + scope.Owner.Name
	answer.VisiblePods = &visible
	return answer
}

type topResourceItem struct {
	Kind            string            `json:"kind"`
	Namespace       string            `json:"namespace,omitempty"`
	Name            string            `json:"name"`
	CPUMilli        int64             `json:"cpuMilli"`
	MemoryMi        int64             `json:"memoryMi"`
	CPURequestMilli int64             `json:"cpuRequestMilli,omitempty"`
	CPULimitMilli   int64             `json:"cpuLimitMilli,omitempty"`
	MemoryRequestMi int64             `json:"memoryRequestMi,omitempty"`
	MemoryLimitMi   int64             `json:"memoryLimitMi,omitempty"`
	Ready           string            `json:"ready,omitempty"`
	Status          string            `json:"status,omitempty"`
	Restarts        int32             `json:"restarts,omitempty"`
	Node            string            `json:"node,omitempty"`
	Owner           *k8s.TopOwnerInfo `json:"owner,omitempty"`
}

type topWorkloadItem struct {
	Group           string `json:"group,omitempty"`
	Kind            string `json:"kind"`
	Namespace       string `json:"namespace"`
	Name            string `json:"name"`
	Pods            int    `json:"pods"`
	VisiblePods     int    `json:"visiblePods,omitempty"`
	ReadyPods       int    `json:"readyPods"`
	CPUMilli        int64  `json:"cpuMilli"`
	MemoryMi        int64  `json:"memoryMi"`
	CPURequestMilli int64  `json:"cpuRequestMilli,omitempty"`
	CPULimitMilli   int64  `json:"cpuLimitMilli,omitempty"`
	MemoryRequestMi int64  `json:"memoryRequestMi,omitempty"`
	MemoryLimitMi   int64  `json:"memoryLimitMi,omitempty"`
	Restarts        int32  `json:"restarts,omitempty"`
}

func compactTopResources(resp k8s.TopMetricsResponse, narrowHint string) topResourcesAnswer {
	answer := topResourcesAnswer{
		UsageFreshness: resp.UsageFreshness,
		Kind:           resp.Kind, Sort: resp.Sort, Namespace: resp.Namespace, MetricsAvailable: resp.MetricsAvailable,
		WorkloadCoverage: resp.WorkloadCoverage, Reason: resp.Reason, SkippedNoMetrics: resp.SkippedNoMetrics, NarrowHint: narrowHint,
	}
	for _, item := range resp.Items {
		answer.Items = append(answer.Items, topResourceItem{
			Kind: item.Kind, Namespace: item.Namespace, Name: item.Name, CPUMilli: item.CPUMilli, MemoryMi: item.MemoryMi,
			CPURequestMilli: item.CPURequestMilli, CPULimitMilli: item.CPULimitMilli, MemoryRequestMi: item.MemoryRequestMi,
			MemoryLimitMi: item.MemoryLimitMi, Ready: item.Ready, Status: item.Status, Restarts: item.Restarts, Node: item.Node, Owner: item.Owner,
		})
	}
	for _, w := range resp.Workloads {
		answer.Workloads = append(answer.Workloads, topWorkloadItem{
			Group: w.Group, VisiblePods: w.VisiblePods, Kind: w.Kind, Namespace: w.Namespace, Name: w.Name, Pods: w.Pods, ReadyPods: w.ReadyPods, CPUMilli: w.CPUMilli, MemoryMi: w.MemoryMi,
			CPURequestMilli: w.CPURequestMilli, CPULimitMilli: w.CPULimitMilli, MemoryRequestMi: w.MemoryRequestMi, MemoryLimitMi: w.MemoryLimitMi, Restarts: w.Restarts,
		})
	}
	return answer
}
