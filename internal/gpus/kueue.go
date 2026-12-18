package gpus

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/accelerators"
	"github.com/skyhook-io/radar/pkg/resourcecontext"
	"github.com/skyhook-io/radar/pkg/schedulinginsight"
)

// kueueWorkloadGPUState classifies workload once and reports whether it is an
// active (non-finished) Kueue Workload requesting GPU count keys, whether it is
// actively awaiting Kueue admission, and whether an active non-GPU workload
// carries unresolved DRA demand whose Pods are not yet ready (either awaiting
// admission, or admitted before PodsReady=True). Once PodsReady=True, Pods and
// their ResourceClaims track DRA resolution directly.
func kueueWorkloadGPUState(workload *unstructured.Unstructured) (requestsGPU bool, activelyAwaiting bool, unresolvedDRA bool) {
	if workload == nil {
		return false, false, false
	}
	classified, ok := schedulinginsight.ClassifyKueueWorkload(workload)
	if (ok && classified.Phase == resourcecontext.KueuePhaseFinished) || (!ok && KueueWorkloadFinished(workload)) {
		return false, false, false
	}
	awaiting := ok && classified.ActivelyAwaitingAdmission()
	statusReqFresh := ok && classified.StatusRequestsFresh
	if workloadSpecOrAdmissionMatches(workload, accelerators.IsGPUCountKey, statusReqFresh) {
		return true, awaiting, false
	}
	if (awaiting || !kueueWorkloadPodsReady(workload)) && (workloadSpecOrAdmissionMatches(workload, isUnresolvedDRADeviceClassKey, statusReqFresh) || workloadPodSetsHaveResourceClaims(workload)) {
		return false, awaiting, true
	}
	return false, false, false
}

func kueueWorkloadPodsReady(workload *unstructured.Unstructured) bool {
	conditions, found, _ := unstructured.NestedSlice(workload.Object, "status", "conditions")
	if !found {
		return false
	}
	for _, raw := range conditions {
		cond, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if cond["type"] == "PodsReady" && cond["status"] == "True" {
			return true
		}
	}
	return false
}

func workloadPodSetsHaveResourceClaims(workload *unstructured.Unstructured) bool {
	podSets, found, _ := unstructured.NestedSlice(workload.Object, "spec", "podSets")
	if !found {
		return false
	}
	for _, rawPS := range podSets {
		ps, ok := rawPS.(map[string]any)
		if !ok || podSetCountZero(ps) {
			continue
		}
		if claims, found, _ := unstructured.NestedSlice(ps, "template", "spec", "resourceClaims"); found && len(claims) > 0 {
			return true
		}
	}
	return false
}

func isUnresolvedDRADeviceClassKey(key string) bool {
	return accelerators.IsDRADeviceClassKey(strings.ToLower(strings.TrimSpace(key)))
}

// KueueWorkloadFinished reports a True Finished condition.
func KueueWorkloadFinished(workload *unstructured.Unstructured) bool {
	conditions, found, _ := unstructured.NestedSlice(workload.Object, "status", "conditions")
	if !found {
		return false
	}
	for _, raw := range conditions {
		cond, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if condType, _ := cond["type"].(string); condType == "Finished" {
			if status, _ := cond["status"].(string); status == "True" {
				return true
			}
		}
	}
	return false
}

// KueueWorkloadRequestsGPU reports whether an active (non-finished) Kueue
// Workload (kueue.x-k8s.io) requests positive GPU count keys in its podSets or
// recorded admission assignments. Finished workloads return false so historical
// completed jobs never keep /gpus open on CPU clusters.
func KueueWorkloadRequestsGPU(workload *unstructured.Unstructured) bool {
	requestsGPU, _, _ := kueueWorkloadGPUState(workload)
	return requestsGPU
}

func workloadSpecOrAdmissionMatches(workload *unstructured.Unstructured, match func(string) bool, includeStatusRequests bool) bool {
	podSets, found, _ := unstructured.NestedSlice(workload.Object, "spec", "podSets")
	if found {
		for _, rawPS := range podSets {
			ps, ok := rawPS.(map[string]any)
			if !ok {
				continue
			}
			if podSetCountZero(ps) {
				continue
			}
			if containerListMatchesKey(ps, []string{"template", "spec", "containers"}, match) ||
				containerListMatchesKey(ps, []string{"template", "spec", "initContainers"}, match) {
				return true
			}
		}
	}
	if includeStatusRequests {
		statusReqs, found, _ := unstructured.NestedSlice(workload.Object, "status", "resourceRequests")
		if found {
			for _, rawReq := range statusReqs {
				reqEntry, ok := rawReq.(map[string]any)
				if !ok {
					continue
				}
				if resMap, ok, _ := unstructured.NestedMap(reqEntry, "resources"); ok && resourceMapMatchesKey(resMap, match) {
					return true
				}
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
			if podSetCountZero(a) {
				continue
			}
			if usage, ok, _ := unstructured.NestedMap(a, "resourceUsage"); ok && resourceMapMatchesKey(usage, match) {
				return true
			}
		}
	}
	return false
}

func podSetCountZero(ps map[string]any) bool {
	rawCount, exists := ps["count"]
	if !exists || rawCount == nil {
		return false
	}
	switch v := rawCount.(type) {
	case int64:
		return v <= 0
	case float64:
		return v <= 0
	case int:
		return v <= 0
	default:
		return false
	}
}

func containerListMatchesKey(root map[string]any, path []string, match func(string) bool) bool {
	containers, found, _ := unstructured.NestedSlice(root, path...)
	if !found {
		return false
	}
	for _, rawC := range containers {
		c, ok := rawC.(map[string]any)
		if !ok {
			continue
		}
		if req, found, _ := unstructured.NestedMap(c, "resources", "requests"); found && resourceMapMatchesKey(req, match) {
			return true
		}
		if lim, found, _ := unstructured.NestedMap(c, "resources", "limits"); found && resourceMapMatchesKey(lim, match) {
			return true
		}
	}
	return false
}

func resourceMapMatchesKey(res map[string]any, match func(string) bool) bool {
	for k, rawVal := range res {
		if match(k) && positiveUnstructuredQuantity(rawVal) {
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
