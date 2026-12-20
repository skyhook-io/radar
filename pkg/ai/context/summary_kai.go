package context

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const kaiSchedulingGroup = "scheduling.run.ai"

// summarizeKaiQueue summarizes an NVIDIA KAI Scheduler Queue
// (scheduling.run.ai/v2) for AI/MCP list views.
// Condition polarity matches upstream scheduling/v2/status.go and KaiRenderers:
// Orphan=True and OverQuota=True are attention states; False is healthy.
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
	gpuAlloc := nestedResourceValue(obj.Object, "status", "allocated", "nvidia.com/gpu")
	gpuReq := nestedResourceValue(obj.Object, "status", "requested", "nvidia.com/gpu")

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

	// KAI Queue conditions: Orphan=True and OverQuota=True are negative signals.
	s.Status = "Active"
	if conds, found, _ := unstructured.NestedSlice(obj.Object, "status", "conditions"); found {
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
			case "Orphan", "OverQuota":
				if cstatus == "True" {
					s.Status = ctype
					if msg != "" {
						s.Issue = ctype + ": " + msg
					} else if reason != "" {
						s.Issue = ctype + ": " + reason
					} else {
						s.Issue = ctype
					}
					return s
				}
			default:
				if cstatus == "False" {
					if reason != "" {
						s.Status = reason
					} else if ctype != "" {
						s.Status = "Not" + ctype
					}
					if msg != "" {
						s.Issue = msg
					} else if reason != "" {
						s.Issue = reason
					}
					return s
				}
			}
		}
	}

	return s
}

// summarizeKaiPodGroup summarizes an NVIDIA KAI Scheduler PodGroup
// (scheduling.run.ai/v2alpha2) for AI/MCP list views.
// Upstream v2alpha2 PodGroup reports status.schedulingConditions, status.conditions,
// and status.resourcesStatus (never fabricating Pod counts when absent).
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
	allocGPU := nestedResourceValue(obj.Object, "status", "resourcesStatus", "allocated", "nvidia.com/gpu")
	reqGPU := nestedResourceValue(obj.Object, "status", "resourcesStatus", "requested", "nvidia.com/gpu")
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
	} else if phase, _, _ := unstructured.NestedString(obj.Object, "status", "phase"); phase != "" {
		s.Status = phase
	} else {
		s.Status = "Pending"
	}

	return s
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
