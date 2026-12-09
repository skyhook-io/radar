package accelerators

import (
	"fmt"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/resourcecontext"
	"github.com/skyhook-io/radar/pkg/schedulinginsight"
)

// isKueueWorkloadAwaitingAdmission reports whether workload is actively
// awaiting Kueue admission using Radar's shared schedulinginsight classifier.
func isKueueWorkloadAwaitingAdmission(workload *unstructured.Unstructured) bool {
	if workload == nil {
		return false
	}
	classified, ok := schedulinginsight.ClassifyKueueWorkload(workload)
	return ok && classified.ActivelyAwaitingAdmission()
}

// KueueWorkloadRequestsGPU reports whether an active (non-finished) Kueue
// Workload (kueue.x-k8s.io) requests positive GPU count keys in its podSets or
// recorded admission assignments. Finished workloads return false so historical
// completed jobs never keep /gpus open on CPU clusters.
func KueueWorkloadRequestsGPU(workload *unstructured.Unstructured) bool {
	if workload == nil || isKueueWorkloadFinished(workload) {
		return false
	}
	podSets, found, _ := unstructured.NestedSlice(workload.Object, "spec", "podSets")
	if found {
		for _, rawPS := range podSets {
			ps, ok := rawPS.(map[string]any)
			if !ok {
				continue
			}
			if containerListRequestsGPU(ps, []string{"template", "spec", "containers"}) ||
				containerListRequestsGPU(ps, []string{"template", "spec", "initContainers"}) {
				return true
			}
		}
	}
	assignments, found, _ := unstructured.NestedSlice(workload.Object, "status", "admission", "podSetAssignments")
	if found {
		for _, rawA := range assignments {
			a, ok := rawA.(map[string]any)
			if !ok {
				continue
			}
			if usage, ok, _ := unstructured.NestedMap(a, "resourceUsage"); ok && resourceMapRequestsGPU(usage) {
				return true
			}
		}
	}
	return false
}

func isKueueWorkloadFinished(workload *unstructured.Unstructured) bool {
	if classified, ok := schedulinginsight.ClassifyKueueWorkload(workload); ok {
		return classified.Phase == resourcecontext.KueuePhaseFinished
	}
	// Fallback for test/partial unstructured fixtures missing apiVersion/kind.
	conds, found, _ := unstructured.NestedSlice(workload.Object, "status", "conditions")
	if !found {
		return false
	}
	for _, raw := range conds {
		c, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		typ, _, _ := unstructured.NestedString(c, "type")
		status, _, _ := unstructured.NestedString(c, "status")
		if typ == "Finished" && status == "True" {
			return true
		}
	}
	return false
}

func containerListRequestsGPU(root map[string]any, path []string) bool {
	containers, found, _ := unstructured.NestedSlice(root, path...)
	if !found {
		return false
	}
	for _, rawC := range containers {
		c, ok := rawC.(map[string]any)
		if !ok {
			continue
		}
		if req, found, _ := unstructured.NestedMap(c, "resources", "requests"); found && resourceMapRequestsGPU(req) {
			return true
		}
		if lim, found, _ := unstructured.NestedMap(c, "resources", "limits"); found && resourceMapRequestsGPU(lim) {
			return true
		}
	}
	return false
}

func resourceMapRequestsGPU(res map[string]any) bool {
	for k, rawVal := range res {
		if IsGPUCountKey(k) && positiveUnstructuredQuantity(rawVal) {
			return true
		}
	}
	return false
}

func positiveUnstructuredQuantity(v any) bool {
	switch x := v.(type) {
	case int64:
		return x > 0
	case float64:
		return x > 0
	case string:
		q, err := resource.ParseQuantity(x)
		return err == nil && q.Sign() > 0
	default:
		q, err := resource.ParseQuantity(fmt.Sprint(v))
		return err == nil && q.Sign() > 0
	}
}
