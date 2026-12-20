package context

import (
	"fmt"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const kaiSchedulingGroup = "scheduling.run.ai"

// summarizeKaiQueue summarizes an NVIDIA KAI Scheduler Queue
// (scheduling.run.ai/v2) for AI/MCP list views.
// Condition polarity matches upstream scheduling/v2/status.go and KaiRenderers:
// Orphan=True is a blocking issue; OverQuota=True is informational borrowing
// (status only, no Issue); False is healthy.
func summarizeKaiQueue(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "Queue",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	if parent, _, _ := unstructured.NestedString(obj.Object, "spec", "parentQueue"); parent != "" {
		s.Target = "parentQueue=" + parent
	}

	// GPU quota / limit / allocated / requested
	gpuQuota := nestedNumberString(obj.Object, "spec", "resources", "gpu", "quota")
	gpuLimit := nestedNumberString(obj.Object, "spec", "resources", "gpu", "limit")
	gpuAlloc := formatKAIQuantity(nestedResourceValue(obj.Object, "status", "allocated", "nvidia.com/gpu"))
	gpuReq := formatKAIQuantity(nestedResourceValue(obj.Object, "status", "requested", "nvidia.com/gpu"))

	var capParts []string
	if gpuQuota != "" && gpuQuota != "-1" {
		capParts = append(capParts, "quota "+gpuQuota+" GPU")
	}
	if gpuLimit != "" && gpuLimit != "-1" {
		capParts = append(capParts, "limit "+gpuLimit+" GPU")
	}
	if len(capParts) > 0 {
		s.Capacity = strings.Join(capParts, ", ")
	}
	if gpuAlloc != "" || gpuReq != "" {
		allocStr := gpuAlloc
		if allocStr == "" {
			allocStr = "0"
		}
		if gpuReq != "" && gpuReq != "0" {
			s.Ready = fmt.Sprintf("%s allocated / %s requested GPU", allocStr, gpuReq)
		} else {
			s.Ready = fmt.Sprintf("%s allocated GPU", allocStr)
		}
	}

	// KAI Queue conditions: check Orphan first (highest severity), then negative
	// False conditions, then informational OverQuota (status without Issue),
	// then Unknown if Orphan/OverQuota status is Unknown.
	s.Status = "Active"
	if conds, found, _ := unstructured.NestedSlice(obj.Object, "status", "conditions"); found {
		var negativeStatus, negativeIssue string
		overQuota := false
		hasUnknown := false
		for _, c := range conds {
			cm, ok := c.(map[string]any)
			if !ok {
				continue
			}
			ctype, _ := cm["type"].(string)
			cstatus, _ := cm["status"].(string)
			reason, _ := cm["reason"].(string)
			msg, _ := cm["message"].(string)
			switch ctype {
			case "Orphan":
				if cstatus == "True" {
					s.Status = "Orphan"
					if msg != "" {
						s.Issue = "Orphan: " + msg
					} else if reason != "" {
						s.Issue = "Orphan: " + reason
					} else {
						s.Issue = "Orphan"
					}
					return s
				}
				if cstatus == "Unknown" {
					hasUnknown = true
				}
			case "OverQuota":
				if cstatus == "True" {
					overQuota = true
				} else if cstatus == "Unknown" {
					hasUnknown = true
				}
			default:
				if cstatus == "False" && negativeStatus == "" {
					if reason != "" {
						negativeStatus = reason
					} else if ctype != "" {
						negativeStatus = "Not" + ctype
					}
					if msg != "" {
						negativeIssue = msg
					} else if reason != "" {
						negativeIssue = reason
					}
				}
			}
		}
		if negativeStatus != "" {
			s.Status = negativeStatus
			s.Issue = negativeIssue
		} else if overQuota {
			s.Status = "OverQuota"
		} else if hasUnknown {
			s.Status = "Unknown"
		}
	}

	return s
}

// summarizeKaiPodGroup summarizes an NVIDIA KAI Scheduler PodGroup
// (scheduling.run.ai/v2alpha2) for AI/MCP list views.
// Upstream KAI v0.17.0 clears schedulingConditions after successful binding and
// v2alpha2 has no status.phase field, so never fall back to Pending when
// resourcesStatus shows allocation or when scheduling state is unproven.
func summarizeKaiPodGroup(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "PodGroup",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	if queue, _, _ := unstructured.NestedString(obj.Object, "spec", "queue"); queue != "" {
		s.Target = queue
	}

	if minMember, hasMin, _ := unstructured.NestedInt64(obj.Object, "spec", "minMember"); hasMin && minMember > 0 {
		s.Desired = int32(minMember)
		s.Capacity = fmt.Sprintf("minMember=%d", minMember)
	}

	// Upstream resourcesStatus (allocated / requested nvidia.com/gpu)
	rawAllocGPU := nestedResourceValue(obj.Object, "status", "resourcesStatus", "allocated", "nvidia.com/gpu")
	rawReqGPU := nestedResourceValue(obj.Object, "status", "resourcesStatus", "requested", "nvidia.com/gpu")
	allocGPU := formatKAIQuantity(rawAllocGPU)
	reqGPU := formatKAIQuantity(rawReqGPU)
	if allocGPU != "" || reqGPU != "" {
		if allocGPU == "" {
			allocGPU = "0"
		}
		if reqGPU != "" {
			s.Ready = fmt.Sprintf("%s/%s GPU allocated", allocGPU, reqGPU)
		} else {
			s.Ready = allocGPU + " GPU allocated"
		}
	}

	// Check both status.schedulingConditions and status.conditions using the
	// same unschedulable model as KaiPodGroupRenderer.
	var allConds []any
	if sc, found, _ := unstructured.NestedSlice(obj.Object, "status", "schedulingConditions"); found {
		allConds = append(allConds, sc...)
	}
	if cs, found, _ := unstructured.NestedSlice(obj.Object, "status", "conditions"); found {
		allConds = append(allConds, cs...)
	}

	scheduledTrue := false
	for _, c := range allConds {
		cm, ok := c.(map[string]any)
		if !ok {
			continue
		}
		ctype, _ := cm["type"].(string)
		cstatus, _ := cm["status"].(string)
		reason, _ := cm["reason"].(string)
		msg, _ := cm["message"].(string)
		if (ctype == "Unschedulable" || ctype == "UnschedulableOnNodePool") && cstatus == "True" {
			if reason != "" {
				s.Status = reason
			} else {
				s.Status = ctype
			}
			if msg != "" {
				s.Issue = s.Status + ": " + msg
			} else {
				s.Issue = s.Status
			}
			return s
		}
		if ctype == "Scheduled" && cstatus == "False" {
			if reason != "" {
				s.Status = reason
			} else {
				s.Status = "Unschedulable"
			}
			if msg != "" {
				s.Issue = s.Status + ": " + msg
			} else {
				s.Issue = s.Status
			}
			return s
		}
		if ctype == "Scheduled" && cstatus == "True" {
			scheduledTrue = true
		}
	}

	if scheduledTrue {
		s.Status = "Scheduled"
		return s
	}
	if phase, _, _ := unstructured.NestedString(obj.Object, "status", "phase"); phase != "" {
		s.Status = phase
		return s
	}

	// KAI v0.17.0 clears schedulingConditions after binding; derive allocation
	// status from resourcesStatus when present, otherwise report Unknown.
	allocQty, hasAllocQty := parseKAIQuantityMilli(rawAllocGPU)
	reqQty, hasReqQty := parseKAIQuantityMilli(rawReqGPU)
	switch {
	case hasAllocQty && allocQty > 0 && (!hasReqQty || allocQty >= reqQty):
		s.Status = "Allocated"
	case hasAllocQty && allocQty > 0 && hasReqQty && allocQty < reqQty:
		s.Status = "PartiallyAllocated"
	case hasReqQty && reqQty > 0 && (!hasAllocQty || allocQty == 0):
		s.Status = "Pending"
	default:
		s.Status = "Unknown"
	}

	return s
}

func parseKAIQuantityMilli(raw string) (int64, bool) {
	if raw == "" {
		return 0, false
	}
	q, err := resource.ParseQuantity(raw)
	if err != nil {
		return 0, false
	}
	return q.MilliValue(), true
}

func formatKAIQuantity(raw string) string {
	if raw == "" {
		return ""
	}
	q, err := resource.ParseQuantity(raw)
	if err != nil {
		return raw
	}
	milli := q.MilliValue()
	if milli%1000 == 0 {
		return strconv.FormatInt(milli/1000, 10)
	}
	return strconv.FormatFloat(float64(milli)/1000.0, 'f', -1, 64)
}

func nestedNumberString(obj map[string]any, fields ...string) string {
	val, found, err := unstructured.NestedFieldNoCopy(obj, fields...)
	if err != nil || !found || val == nil {
		return ""
	}
	switch v := val.(type) {
	case int64:
		return fmt.Sprintf("%d", v)
	case float64:
		if v == float64(int64(v)) {
			return fmt.Sprintf("%d", int64(v))
		}
		return fmt.Sprintf("%g", v)
	case string:
		return strings.TrimSpace(v)
	default:
		return ""
	}
}

func nestedResourceValue(obj map[string]any, fields ...string) string {
	val, found, err := unstructured.NestedFieldNoCopy(obj, fields...)
	if err != nil || !found || val == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(val))
}
