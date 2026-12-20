package context

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const kaiSchedulingGroup = "scheduling.run.ai"

// summarizeKaiQueue summarizes an NVIDIA KAI Scheduler Queue
// (scheduling.run.ai/v2) for AI/MCP list views.
func summarizeKaiQueue(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "Queue",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	if parent, _, _ := unstructured.NestedString(obj.Object, "spec", "parentQueue"); parent != "" {
		s.Owner = parent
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

	if childQueues, _, _ := unstructured.NestedStringSlice(obj.Object, "status", "childQueues"); len(childQueues) > 0 {
		s.Active = len(childQueues)
	}

	// Derive status from conditions when present; default to Active.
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
				break
			}
		}
	}

	return s
}

// summarizeKaiPodGroup summarizes an NVIDIA KAI Scheduler PodGroup
// (scheduling.run.ai/v2alpha2) for AI/MCP list views.
func summarizeKaiPodGroup(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "PodGroup",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	phase, _, _ := unstructured.NestedString(obj.Object, "status", "phase")
	s.Status = phase
	if queue, _, _ := unstructured.NestedString(obj.Object, "spec", "queue"); queue != "" {
		s.Target = queue
	}

	minMember, hasMin, _ := unstructured.NestedInt64(obj.Object, "spec", "minMember")
	if hasMin && minMember > 0 {
		s.Desired = int32(minMember)
		running, _, _ := unstructured.NestedInt64(obj.Object, "status", "running")
		s.Current = int32(running)
		s.Ready = fmt.Sprintf("%d/%d minMember", running, minMember)
	}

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
			if ctype == "Scheduled" && cstatus == "False" {
				if reason != "" && msg != "" {
					s.Issue = reason + ": " + msg
				} else if msg != "" {
					s.Issue = msg
				} else if reason != "" {
					s.Issue = reason
				}
				break
			}
		}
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
