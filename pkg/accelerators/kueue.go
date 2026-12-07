package accelerators

import (
	"fmt"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// KueueWorkloadAcceleratorDemand reports whether a Kueue Workload
// (kueue.x-k8s.io) requests GPUs or other hardware accelerators in its podSets
// or recorded admission assignments.
type KueueWorkloadAcceleratorDemand struct {
	HasGPU              bool
	HasOtherAccelerator bool
}

// InspectKueueWorkload inspects an active (non-finished) Kueue Workload object
// for positive GPU or other accelerator requests. Finished workloads are
// skipped so historical completed jobs never keep /gpus open on CPU clusters.
func InspectKueueWorkload(workload *unstructured.Unstructured) KueueWorkloadAcceleratorDemand {
	var out KueueWorkloadAcceleratorDemand
	if workload == nil || isKueueWorkloadFinished(workload) {
		return out
	}
	podSets, found, _ := unstructured.NestedSlice(workload.Object, "spec", "podSets")
	if found {
		for _, rawPS := range podSets {
			ps, ok := rawPS.(map[string]any)
			if !ok {
				continue
			}
			inspectContainerList(ps, []string{"template", "spec", "containers"}, &out)
			inspectContainerList(ps, []string{"template", "spec", "initContainers"}, &out)
		}
	}
	assignments, found, _ := unstructured.NestedSlice(workload.Object, "status", "admission", "podSetAssignments")
	if found {
		for _, rawA := range assignments {
			a, ok := rawA.(map[string]any)
			if !ok {
				continue
			}
			usage, ok, _ := unstructured.NestedMap(a, "resourceUsage")
			if ok {
				inspectResourceMap(usage, &out)
			}
		}
	}
	return out
}

func isKueueWorkloadFinished(workload *unstructured.Unstructured) bool {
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

func inspectContainerList(root map[string]any, path []string, out *KueueWorkloadAcceleratorDemand) {
	containers, found, _ := unstructured.NestedSlice(root, path...)
	if !found {
		return
	}
	for _, rawC := range containers {
		c, ok := rawC.(map[string]any)
		if !ok {
			continue
		}
		if req, found, _ := unstructured.NestedMap(c, "resources", "requests"); found {
			inspectResourceMap(req, out)
		}
		if lim, found, _ := unstructured.NestedMap(c, "resources", "limits"); found {
			inspectResourceMap(lim, out)
		}
	}
}

func inspectResourceMap(res map[string]any, out *KueueWorkloadAcceleratorDemand) {
	for k, rawVal := range res {
		if !IsAcceleratorCountKey(k) {
			continue
		}
		if !positiveUnstructuredQuantity(rawVal) {
			continue
		}
		if IsGPUCountKey(k) {
			out.HasGPU = true
		} else if IsOtherAcceleratorKey(k) {
			out.HasOtherAccelerator = true
		}
	}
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
