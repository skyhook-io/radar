package context

import (
	"fmt"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	agentgatewayGroup = "agentgateway.dev"
	kubeAIGroup       = "kubeai.org"
)

// summarizeAgentgatewayBackend summarizes an agentgateway.dev/v1alpha1
// AgentgatewayBackend without ever surfacing inline auth keys or header values.
func summarizeAgentgatewayBackend(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "AgentgatewayBackend",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	spec, _ := obj.Object["spec"].(map[string]any)
	switch {
	case spec["ai"] != nil:
		s.Type = "AI"
		if providers := extractAgentgatewayAIProviders(spec["ai"]); len(providers) > 0 {
			s.Target = strings.Join(providers, ", ")
		}
	case spec["mcp"] != nil:
		s.Type = "MCP"
		if targets, found, _ := unstructured.NestedSlice(obj.Object, "spec", "mcp", "targets"); found && len(targets) > 0 {
			s.Target = fmt.Sprintf("%d target(s)", len(targets))
		}
	case spec["static"] != nil:
		s.Type = "Static"
		if host, _, _ := unstructured.NestedString(obj.Object, "spec", "static", "host"); host != "" {
			s.Target = host
		}
	case spec["dynamicForwardProxy"] != nil:
		s.Type = "DynamicForwardProxy"
	}

	s.Status, s.Issue = extractConditionStatusAndIssue(obj, "Accepted", "Ready")
	return s
}

func extractAgentgatewayAIProviders(raw any) []string {
	ai, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	seen := map[string]struct{}{}
	collect := func(p map[string]any) {
		for _, k := range []string{"openai", "anthropic", "vertexai", "gemini", "bedrock", "azureopenai"} {
			if p[k] != nil {
				seen[k] = struct{}{}
			}
		}
	}
	if prov, ok := ai["provider"].(map[string]any); ok {
		collect(prov)
	}
	if groups, ok := ai["groups"].([]any); ok {
		for _, g := range groups {
			gm, _ := g.(map[string]any)
			providers, _ := gm["providers"].([]any)
			for _, p := range providers {
				if pm, ok := p.(map[string]any); ok {
					collect(pm)
				}
			}
		}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// summarizeAgentgatewayPolicy summarizes an agentgateway.dev/v1alpha1
// AgentgatewayPolicy, disclosing both targetRefs and targetSelectors cleanly.
func summarizeAgentgatewayPolicy(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "AgentgatewayPolicy",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	var targets []string
	if refs, found, _ := unstructured.NestedSlice(obj.Object, "spec", "targetRefs"); found {
		for _, r := range refs {
			if rm, ok := r.(map[string]any); ok {
				kind, _ := rm["kind"].(string)
				name, _ := rm["name"].(string)
				if name != "" {
					if kind != "" {
						targets = append(targets, kind+"/"+name)
					} else {
						targets = append(targets, name)
					}
				}
			}
		}
	}
	if sels, found, _ := unstructured.NestedSlice(obj.Object, "spec", "targetSelectors"); found && len(sels) > 0 {
		targets = append(targets, fmt.Sprintf("%d targetSelector(s)", len(sels)))
	}
	if len(targets) > 0 {
		s.Target = strings.Join(targets, ", ")
	}

	spec, _ := obj.Object["spec"].(map[string]any)
	var features []string
	for _, section := range []struct {
		key, label string
	}{
		{"frontend", "frontend"},
		{"traffic", "traffic"},
		{"backend", "backend"},
	} {
		if spec[section.key] != nil {
			features = append(features, section.label)
		}
	}
	if len(features) > 0 {
		s.Strategy = strings.Join(features, ", ")
	}

	s.Status, s.Issue = extractConditionStatusAndIssue(obj, "Accepted", "Ready")
	return s
}

// summarizeDynamoGraphDeployment summarizes an nvidia.com DynamoGraphDeployment
// across both v1beta1 (status.components) and v1alpha1 (status.services).
func summarizeDynamoGraphDeployment(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "DynamoGraphDeployment",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	if backend, _, _ := unstructured.NestedString(obj.Object, "spec", "backendFramework"); backend != "" {
		s.Type = backend
	}

	// Count components (v1beta1 status.components or v1alpha1 status.services / spec.services)
	if comps, found, _ := unstructured.NestedMap(obj.Object, "status", "components"); found && len(comps) > 0 {
		s.Ready = fmt.Sprintf("%d component(s)", len(comps))
	} else if svcs, found, _ := unstructured.NestedMap(obj.Object, "status", "services"); found && len(svcs) > 0 {
		s.Ready = fmt.Sprintf("%d service(s)", len(svcs))
	} else if svcs, found, _ := unstructured.NestedMap(obj.Object, "spec", "services"); found && len(svcs) > 0 {
		s.Ready = fmt.Sprintf("%d service(s) declared", len(svcs))
	}

	if state, _, _ := unstructured.NestedString(obj.Object, "status", "state"); state != "" {
		s.Status = state
	}
	condStatus, condIssue := extractConditionStatusAndIssue(obj, "Ready", "Available")
	if s.Status == "" {
		s.Status = condStatus
	}
	if condIssue != "" {
		s.Issue = condIssue
	}
	return s
}

// summarizeDynamoComponentDeployment summarizes an nvidia.com DynamoComponentDeployment.
func summarizeDynamoComponentDeployment(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "DynamoComponentDeployment",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	if compType, _, _ := unstructured.NestedString(obj.Object, "spec", "componentType"); compType != "" {
		s.Type = compType
	}
	if desired, found, _ := unstructured.NestedInt64(obj.Object, "spec", "replicas"); found {
		ready, _, _ := unstructured.NestedInt64(obj.Object, "status", "readyReplicas")
		s.Desired = int32(desired)
		s.Current = int32(ready)
		s.Ready = formatInt64Pair(ready, desired)
	}
	s.Status, s.Issue = extractConditionStatusAndIssue(obj, "Ready", "Available")
	return s
}

// summarizeKubeAIModel summarizes a kubeai.org/v1 Model.
// Upstream KubeAI Model carries status.replicas.{all, ready} and status.cache.loaded
// (no status.conditions). Scale-to-zero (all==0 && ready==0) is healthy/idle.
func summarizeKubeAIModel(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "Model",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	if engine, _, _ := unstructured.NestedString(obj.Object, "spec", "engine"); engine != "" {
		s.Type = engine
	}
	if url, _, _ := unstructured.NestedString(obj.Object, "spec", "url"); url != "" {
		s.Target = url
	}
	if profile, _, _ := unstructured.NestedString(obj.Object, "spec", "resourceProfile"); profile != "" {
		s.Strategy = profile
	}

	allReplicas, hasAll, _ := unstructured.NestedInt64(obj.Object, "status", "replicas", "all")
	readyReplicas, _, _ := unstructured.NestedInt64(obj.Object, "status", "replicas", "ready")
	if hasAll {
		s.Desired = int32(allReplicas)
		s.Current = int32(readyReplicas)
		s.Ready = formatInt64Pair(readyReplicas, allReplicas)
		switch {
		case allReplicas == 0 && readyReplicas == 0:
			s.Status = "Scaled to zero"
		case readyReplicas >= allReplicas && allReplicas > 0:
			s.Status = "Ready"
		default:
			s.Status = "Scaling"
		}
	} else {
		s.Status = "Unknown"
	}
	return s
}

func extractConditionStatusAndIssue(obj *unstructured.Unstructured, types ...string) (string, string) {
	conds, found, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	if !found || len(conds) == 0 {
		return "", ""
	}
	for _, want := range types {
		for _, c := range conds {
			cm, ok := c.(map[string]any)
			if !ok {
				continue
			}
			if ct, _ := cm["type"].(string); ct != want {
				continue
			}
			cs, _ := cm["status"].(string)
			reason, _ := cm["reason"].(string)
			msg, _ := cm["message"].(string)
			if cs == "True" {
				return want, ""
			}
			if cs == "False" {
				st := reason
				if st == "" {
					st = "Not" + want
				}
				if msg != "" {
					return st, st + ": " + msg
				}
				return st, st
			}
		}
	}
	return "", ""
}
