package context

import (
	"fmt"
	"sort"
	"strings"

	"github.com/skyhook-io/radar/pkg/configrefs"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const leaderWorkerSetGroup = "leaderworkerset.x-k8s.io"

// summarizeInferencePool summarizes a Gateway API Inference Extension
// InferencePool (both inference.networking.k8s.io/v1 and
// inference.networking.x-k8s.io/v1alpha2) for AI/MCP list views.
func summarizeInferencePool(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "InferencePool",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	// Extension / Endpoint Picker service reference
	for _, field := range []string{"endpointPickerRef", "extensionRef"} {
		if name, _, _ := unstructured.NestedString(obj.Object, "spec", field, "name"); name != "" {
			s.Target = name
			break
		}
	}

	// Target ports (v1 targetPorts[] or v1alpha2 targetPortNumber)
	if ports, found, _ := unstructured.NestedSlice(obj.Object, "spec", "targetPorts"); found && len(ports) > 0 {
		var nums []string
		for _, p := range ports {
			if pm, ok := p.(map[string]any); ok {
				if n := nestedPortString(pm["number"]); n != "" {
					nums = append(nums, n)
				}
			}
		}
		if len(nums) > 0 {
			s.Ports = strings.Join(nums, ",")
		}
	} else if portVal, found, _ := unstructured.NestedFieldNoCopy(obj.Object, "spec", "targetPortNumber"); found {
		if n := nestedPortString(portVal); n != "" {
			s.Ports = n
		}
	}

	// Selector (spec.selector.matchLabels or spec.selector flat map)
	if sel, found, _ := unstructured.NestedMap(obj.Object, "spec", "selector"); found && len(sel) > 0 {
		labelMap := sel
		if ml, ok := sel["matchLabels"].(map[string]any); ok {
			labelMap = ml
		}
		keys := make([]string, 0, len(labelMap))
		for k, v := range labelMap {
			if _, ok := v.(string); ok {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%s=%s", k, labelMap[k]))
		}
		s.Selector = strings.Join(parts, ",")
	}

	// Parent gateway conditions (v1 status.parents[], v1alpha2 status.parent[])
	parents, found, _ := unstructured.NestedSlice(obj.Object, "status", "parents")
	if !found {
		parents, _, _ = unstructured.NestedSlice(obj.Object, "status", "parent")
	}
	var realParents []map[string]any
	for _, p := range parents {
		pm, ok := p.(map[string]any)
		if !ok {
			continue
		}
		ref, _ := pm["parentRef"].(map[string]any)
		refName, _ := ref["name"].(string)
		refKind, _ := ref["kind"].(string)
		if refName == "" || (refKind == "Status" && refName == "default") {
			continue
		}
		realParents = append(realParents, pm)
	}

	if len(realParents) == 0 {
		s.Status = "Not referenced"
		return s
	}

	acceptedCount := 0
	acceptedTotal := 0
	var firstNotAcceptedReason, firstNotAcceptedMsg string
	var firstResolvedRefsReason, firstResolvedRefsMsg string

	for _, pm := range realParents {
		conds, _ := pm["conditions"].([]any)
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
			case "ResolvedRefs":
				if cstatus == "False" && firstResolvedRefsReason == "" {
					if reason != "" {
						firstResolvedRefsReason = reason
					} else {
						firstResolvedRefsReason = "RefsNotResolved"
					}
					firstResolvedRefsMsg = msg
				}
			case "Accepted":
				acceptedTotal++
				if cstatus == "True" {
					acceptedCount++
				} else if cstatus == "False" && firstNotAcceptedReason == "" {
					if reason != "" {
						firstNotAcceptedReason = reason
					} else {
						firstNotAcceptedReason = "NotAccepted"
					}
					firstNotAcceptedMsg = msg
				}
			}
		}
	}

	switch {
	case firstResolvedRefsReason != "":
		s.Status = firstResolvedRefsReason
		s.Issue = firstResolvedRefsReason
		if firstResolvedRefsMsg != "" {
			s.Issue = firstResolvedRefsReason + ": " + firstResolvedRefsMsg
		}
	case acceptedTotal > 0 && acceptedCount == acceptedTotal:
		s.Status = "Accepted"
	case acceptedCount > 0:
		s.Status = "Partially accepted"
		if firstNotAcceptedReason != "" {
			s.Issue = firstNotAcceptedReason
			if firstNotAcceptedMsg != "" {
				s.Issue = firstNotAcceptedReason + ": " + firstNotAcceptedMsg
			}
		}
	case firstNotAcceptedReason != "":
		s.Status = firstNotAcceptedReason
		s.Issue = firstNotAcceptedReason
		if firstNotAcceptedMsg != "" {
			s.Issue = firstNotAcceptedReason + ": " + firstNotAcceptedMsg
		}
	default:
		s.Status = "Unknown"
	}

	s.Ready = fmt.Sprintf("%d/%d gateways", acceptedCount, len(realParents))
	return s
}

// summarizeInferenceObjective summarizes an InferenceObjective
// (inference.networking.x-k8s.io or llm-d.ai) for AI/MCP list views.
func summarizeInferenceObjective(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "InferenceObjective",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	if poolName, _, _ := unstructured.NestedString(obj.Object, "spec", "poolRef", "name"); poolName != "" {
		s.Target = poolName
	}
	if prioVal, found, _ := unstructured.NestedFieldNoCopy(obj.Object, "spec", "priority"); found {
		if p := nestedPortString(prioVal); p != "" {
			s.Strategy = "priority " + p
		}
	}

	if conds, found, _ := unstructured.NestedSlice(obj.Object, "status", "conditions"); found {
		for _, wantType := range []string{"Accepted", "Ready"} {
			for _, c := range conds {
				cm, ok := c.(map[string]any)
				if !ok {
					continue
				}
				if ct, _ := cm["type"].(string); ct != wantType {
					continue
				}
				cstatus, _ := cm["status"].(string)
				reason, _ := cm["reason"].(string)
				msg, _ := cm["message"].(string)
				if cstatus == "True" {
					s.Status = "Accepted"
				} else if cstatus == "False" {
					if reason != "" {
						s.Status = reason
					} else {
						s.Status = "NotAccepted"
					}
					if msg != "" {
						s.Issue = s.Status + ": " + msg
					} else {
						s.Issue = s.Status
					}
				}
				return s
			}
		}
	}
	return s
}

// summarizeLeaderWorkerSet summarizes a LeaderWorkerSet
// (leaderworkerset.x-k8s.io/v1) for AI/MCP list views.
func summarizeLeaderWorkerSet(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "LeaderWorkerSet",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	desired := int64(1)
	if r, found, _ := unstructured.NestedInt64(obj.Object, "spec", "replicas"); found {
		desired = r
	}
	ready, _, _ := unstructured.NestedInt64(obj.Object, "status", "readyReplicas")
	s.Desired = int32(desired)
	s.Current = int32(ready)
	s.Ready = formatInt64Pair(ready, desired)

	var strategyParts []string
	if size, found, _ := unstructured.NestedInt64(obj.Object, "spec", "leaderWorkerTemplate", "size"); found && size > 0 {
		strategyParts = append(strategyParts, fmt.Sprintf("size=%d", size))
	}
	if startup, _, _ := unstructured.NestedString(obj.Object, "spec", "startupPolicy"); startup != "" {
		strategyParts = append(strategyParts, startup)
	}
	if len(strategyParts) > 0 {
		s.Strategy = strings.Join(strategyParts, ", ")
	}

	conds, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	var availableStatus, availableReason, availableMsg string
	var updating, progressing bool
	for _, c := range conds {
		cm, ok := c.(map[string]any)
		if !ok {
			continue
		}
		ct, _ := cm["type"].(string)
		cs, _ := cm["status"].(string)
		switch ct {
		case "Available":
			availableStatus = cs
			availableReason, _ = cm["reason"].(string)
			availableMsg, _ = cm["message"].(string)
		case "UpdateInProgress":
			if cs == "True" {
				updating = true
			}
		case "Progressing":
			if cs == "True" {
				progressing = true
			}
		}
	}

	switch {
	case availableStatus == "True":
		s.Status = "Available"
	case updating:
		s.Status = "Updating"
	case progressing:
		s.Status = "Progressing"
	case availableStatus == "False":
		if availableReason != "" {
			s.Status = availableReason
		} else {
			s.Status = "Unavailable"
		}
		if availableMsg != "" {
			s.Issue = s.Status + ": " + availableMsg
		} else {
			s.Issue = s.Status
		}
	default:
		s.Status = "Unknown"
	}

	return s
}

func isInferencePoolGroup(group string) bool {
	return group == configrefs.InferenceExtensionGroup || group == configrefs.InferenceExtensionAlphaGroup
}

func isInferenceObjectiveGroup(group string) bool {
	return group == configrefs.InferenceExtensionAlphaGroup || group == configrefs.LLMDGroup
}

func nestedPortString(val any) string {
	switch v := val.(type) {
	case int64:
		return fmt.Sprintf("%d", v)
	case float64:
		return fmt.Sprintf("%d", int64(v))
	case int:
		return fmt.Sprintf("%d", v)
	case string:
		return strings.TrimSpace(v)
	default:
		return ""
	}
}
