package context

import (
	"fmt"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/kagent"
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

	s.Status, s.Issue = extractAgentgatewayConditionStatusAndIssue(obj, "Accepted", "Ready")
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
// AgentgatewayPolicy, reusing Gateway API PolicyStatus (status.ancestors) and
// disclosing both targetRefs and structured targetSelectors (including port/sectionName).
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
				section, _ := rm["sectionName"].(string)
				port := nestedPortValue(rm["port"])
				if name != "" {
					label := name
					if kind != "" {
						label = kind + "/" + name
					}
					if section != "" {
						label += " (" + section + ")"
					}
					if port != "" {
						label += ":" + port
					}
					targets = append(targets, label)
				}
			}
		}
	}
	if sels, found, _ := unstructured.NestedSlice(obj.Object, "spec", "targetSelectors"); found {
		for _, raw := range sels {
			if formatted := formatAgentgatewayTargetSelector(raw); formatted != "" {
				targets = append(targets, formatted)
			}
		}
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

	if st, ok := gatewayPolicyStatus(obj); ok {
		s.Status = st
		if st != "Accepted" && st != "Attached" && st != "Programmed" {
			s.Issue = matchingAncestorProblemMessage(obj, st)
		}
	} else {
		s.Status, s.Issue = extractAgentgatewayConditionStatusAndIssue(obj, "Accepted", "Ready")
	}
	return s
}

func formatAgentgatewayTargetSelector(raw any) string {
	sm, ok := raw.(map[string]any)
	if !ok || sm == nil {
		return ""
	}
	group, _ := sm["group"].(string)
	kind, _ := sm["kind"].(string)
	section, _ := sm["sectionName"].(string)
	port := nestedPortValue(sm["port"])

	var head string
	switch {
	case kind != "" && group != "":
		head = kind + "." + group
	case kind != "":
		head = kind
	case group != "":
		head = group
	default:
		head = "selector"
	}

	var pairs []string
	if labels, ok := sm["matchLabels"].(map[string]any); ok && len(labels) > 0 {
		keys := make([]string, 0, len(labels))
		for k := range labels {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if val, ok := labels[k].(string); ok {
				pairs = append(pairs, k+"="+val)
			}
		}
	}
	label := head
	if len(pairs) > 0 {
		label += "[" + strings.Join(pairs, ",") + "]"
	}
	if section != "" {
		label += ":" + section
	}
	if port != "" {
		label += ":" + port
	}
	return label
}

func nestedPortValue(val any) string {
	switch p := val.(type) {
	case int64:
		if p > 0 {
			return fmt.Sprintf("%d", p)
		}
	case float64:
		if p > 0 {
			return fmt.Sprintf("%d", int64(p))
		}
	case int:
		if p > 0 {
			return fmt.Sprintf("%d", p)
		}
	}
	return ""
}

// matchingAncestorProblemMessage finds the condition message corresponding to
// the winning verdict returned by gatewayPolicyStatus (failures before
// warnings, matching the exact reason token when possible) so it never pairs
// one condition's verdict with another condition's message.
func matchingAncestorProblemMessage(obj *unstructured.Unstructured, verdict string) string {
	raw, found, err := unstructured.NestedFieldNoCopy(obj.Object, "status", "ancestors")
	if !found || err != nil {
		return verdict
	}
	ancestors, ok := raw.([]any)
	if !ok {
		return verdict
	}
	// Strip optional " (m/n)" suffix when matching the condition's reason token.
	verdictHead := verdict
	if idx := strings.Index(verdictHead, " ("); idx > 0 {
		verdictHead = verdictHead[:idx]
	}

	var failureMsg, warningMsg string
	for _, a := range ancestors {
		am, ok := a.(map[string]any)
		if !ok {
			continue
		}
		conds, _ := am["conditions"].([]any)
		for _, c := range conds {
			cm, ok := c.(map[string]any)
			if !ok {
				continue
			}
			ct, _ := cm["type"].(string)
			cs, _ := cm["status"].(string)
			reason, _ := cm["reason"].(string)
			msg, _ := cm["message"].(string)
			if msg == "" {
				continue
			}
			switch {
			case isPolicyEffectCondition(ct) && cs == "False" && !policyTransientReasons[reason]:
				prob := policyProblem(cm, ct, false)
				if prob == verdictHead {
					return verdict + ": " + msg
				}
				if failureMsg == "" {
					failureMsg = msg
				}
			case (ct == "Degraded" || ct == "Warning") && cs == "True":
				prob := policyProblem(cm, ct, true)
				if prob == verdictHead {
					return verdict + ": " + msg
				}
				if warningMsg == "" {
					warningMsg = msg
				}
			case isPolicyEffectCondition(ct) && cs == "True" && policyQualifiedReasons[reason]:
				if reason == verdictHead {
					return verdict + ": " + msg
				}
				if warningMsg == "" {
					warningMsg = msg
				}
			case isPolicyEffectCondition(ct) && cs == "False" && policyTransientReasons[reason]:
				if reason == verdictHead {
					return verdict + ": " + msg
				}
				if warningMsg == "" {
					warningMsg = msg
				}
			}
		}
	}
	if failureMsg != "" {
		return verdict + ": " + failureMsg
	}
	if warningMsg != "" {
		return verdict + ": " + warningMsg
	}
	return verdict
}

// summarizeDynamoGraphDeployment summarizes an nvidia.com DynamoGraphDeployment
// across both v1beta1 (spec.components[], status.components) and v1alpha1
// (spec.services, status.services).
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

	declared := dynamoGraphDeclaredComponents(obj)
	observed, observedReady := dynamoGraphObservedReadiness(obj)
	switch {
	case len(observed) > 0:
		total := len(observed)
		for name := range declared {
			if _, ok := observed[name]; !ok {
				total++
			}
		}
		s.Ready = fmt.Sprintf("%d/%d ready", observedReady, total)
	case len(declared) > 0:
		s.Ready = fmt.Sprintf("%d declared", len(declared))
	}

	stale := isStaleGeneration(obj)
	condStatus, condIssue := extractConditionStatusAndIssue(obj, "Ready", "Available")
	state, _, _ := unstructured.NestedString(obj.Object, "status", "state")

	switch {
	case stale:
		s.Status = "Updating"
		if condIssue != "" {
			s.Issue = condIssue
		}
	case condIssue != "":
		// Ready=False / Available=False takes precedence over status.state="successful".
		s.Status = condStatus
		s.Issue = condIssue
	case state != "":
		s.Status = state
	case condStatus != "":
		s.Status = condStatus
	}
	return s
}

func dynamoGraphDeclaredComponents(obj *unstructured.Unstructured) map[string]struct{} {
	out := map[string]struct{}{}
	// v1beta1: spec.components is a list of component objects.
	if comps, found, _ := unstructured.NestedSlice(obj.Object, "spec", "components"); found {
		for i, c := range comps {
			cm, ok := c.(map[string]any)
			if !ok {
				continue
			}
			name, _ := cm["name"].(string)
			if name == "" {
				name, _ = cm["type"].(string)
			}
			if name == "" {
				name = fmt.Sprintf("component-%d", i)
			}
			out[name] = struct{}{}
		}
	}
	// v1alpha1: spec.services is a map keyed by service name.
	if svcs, found, _ := unstructured.NestedMap(obj.Object, "spec", "services"); found {
		for name := range svcs {
			out[name] = struct{}{}
		}
	}
	return out
}

// dynamoGraphObservedReadiness inspects upstream ComponentReplicaStatus entries
// across Deployment/LWS (readyReplicas), Grove PodCliqueScalingGroup
// (availableReplicas without readyReplicas), and legacy state/ready shapes.
func dynamoGraphObservedReadiness(obj *unstructured.Unstructured) (map[string]bool, int) {
	raw, found, _ := unstructured.NestedMap(obj.Object, "status", "components")
	if !found || len(raw) == 0 {
		raw, found, _ = unstructured.NestedMap(obj.Object, "status", "services")
	}
	if !found || len(raw) == 0 {
		return nil, 0
	}
	out := make(map[string]bool, len(raw))
	readyCount := 0
	for name, val := range raw {
		isReady := false
		if m, ok := val.(map[string]any); ok {
			rep, hasRep, _ := unstructured.NestedInt64(m, "replicas")
			if r, ok := m["ready"].(bool); ok {
				isReady = r
			} else if rr, hasRR, _ := unstructured.NestedInt64(m, "readyReplicas"); hasRR {
				isReady = (!hasRep && rr > 0) || (hasRep && rr >= rep)
			} else if ar, hasAR, _ := unstructured.NestedInt64(m, "availableReplicas"); hasAR {
				// Grove PodCliqueScalingGroup reports availableReplicas instead of readyReplicas.
				isReady = (!hasRep && ar > 0) || (hasRep && ar >= rep)
			} else if st, _ := m["state"].(string); strings.EqualFold(st, "ready") || strings.EqualFold(st, "successful") || strings.EqualFold(st, "running") {
				isReady = true
			}
		}
		out[name] = isReady
		if isReady {
			readyCount++
		}
	}
	return out, readyCount
}

// summarizeDynamoComponentDeployment summarizes an nvidia.com DynamoComponentDeployment
// across both v1beta1 (spec.type, status.component.readyReplicas, status.observedGeneration)
// and v1alpha1 (spec.componentType, status.service.readyReplicas).
func summarizeDynamoComponentDeployment(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "DynamoComponentDeployment",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	if compType, _, _ := unstructured.NestedString(obj.Object, "spec", "type"); compType != "" {
		s.Type = compType
	} else if compType, _, _ := unstructured.NestedString(obj.Object, "spec", "componentType"); compType != "" {
		s.Type = compType
	}

	desired, hasDesired, _ := unstructured.NestedInt64(obj.Object, "spec", "replicas")
	ready, hasReady, _ := unstructured.NestedInt64(obj.Object, "status", "component", "readyReplicas")
	if !hasReady {
		ready, hasReady, _ = unstructured.NestedInt64(obj.Object, "status", "service", "readyReplicas")
	}
	if !hasReady {
		ready, hasReady, _ = unstructured.NestedInt64(obj.Object, "status", "readyReplicas")
	}
	if hasDesired {
		s.Desired = int32(desired)
	}
	if hasReady {
		s.Current = int32(ready)
		if hasDesired {
			s.Ready = formatInt64Pair(ready, desired)
		}
	}

	stale := isStaleGeneration(obj)
	condStatus, condIssue := extractConditionStatusAndIssue(obj, "Ready", "Available")

	switch {
	case stale:
		s.Status = "Updating"
		if condIssue != "" {
			s.Issue = condIssue
		}
	case condStatus != "":
		s.Status = condStatus
		s.Issue = condIssue
	case hasDesired && hasReady:
		switch {
		case desired == 0 && ready == 0:
			s.Status = "Scaled to zero"
		case ready >= desired:
			s.Status = "Ready"
		default:
			s.Status = "Scaling"
		}
	}
	return s
}

func isStaleGeneration(obj *unstructured.Unstructured) bool {
	gen := obj.GetGeneration()
	if gen <= 0 {
		return false
	}
	obs, found, _ := unstructured.NestedInt64(obj.Object, "status", "observedGeneration")
	return found && obs > 0 && obs < gen
}

// summarizeKubeAIModel summarizes a kubeai.org/v1 Model.
// Desired replicas are derived from spec (spec.replicas, else spec.minReplicas
// when autoscaling is enabled), never inflated by observed status.replicas.all,
// so draining/scale-down reads as Scaling down, missing capacity reads as
// Awaiting replicas, and intended zero reads as Scaled to zero.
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
		s.Target = kagent.StripURLCredentials(url)
	}
	if profile, _, _ := unstructured.NestedString(obj.Object, "spec", "resourceProfile"); profile != "" {
		s.Strategy = profile
	}

	autoscalingDisabled, _, _ := unstructured.NestedBool(obj.Object, "spec", "autoscalingDisabled")
	specRep, hasSpecRep, _ := unstructured.NestedInt64(obj.Object, "spec", "replicas")
	minRep, hasMinRep, _ := unstructured.NestedInt64(obj.Object, "spec", "minReplicas")

	hasSpecDesired := false
	desired := int64(0)
	if hasSpecRep {
		hasSpecDesired = true
		if specRep > 0 {
			desired = specRep
		}
	}
	if !autoscalingDisabled && hasMinRep {
		if !hasSpecDesired || minRep > desired {
			desired = max(minRep, 0)
		}
		hasSpecDesired = true
	}

	allReplicas, hasAll, _ := unstructured.NestedInt64(obj.Object, "status", "replicas", "all")
	readyReplicas, hasReady, _ := unstructured.NestedInt64(obj.Object, "status", "replicas", "ready")
	if !hasAll && !hasReady {
		if hasSpecDesired {
			s.Desired = int32(desired)
		}
		s.Status = "Unknown"
		return s
	}

	if !hasSpecDesired {
		desired = allReplicas
	}
	s.Desired = int32(desired)
	s.Current = int32(readyReplicas)
	s.Ready = formatInt64Pair(readyReplicas, desired)

	switch {
	case desired == 0 && allReplicas == 0 && readyReplicas == 0:
		s.Status = "Scaled to zero"
	case desired == 0 && allReplicas > 0:
		s.Status = "Scaling down"
	case allReplicas == 0 && desired > 0:
		s.Status = "Awaiting replicas"
		s.Issue = fmt.Sprintf("0/%d replicas ready", desired)
	case allReplicas > desired && readyReplicas >= desired:
		s.Status = "Scaling down"
	case readyReplicas >= desired && desired > 0:
		s.Status = "Ready"
	default:
		s.Status = "Scaling"
	}
	return s
}

func extractAgentgatewayConditionStatusAndIssue(obj *unstructured.Unstructured, types ...string) (string, string) {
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
				if reason == "PartiallyValid" || reason == "PartiallyProgrammed" {
					if msg != "" {
						return reason, reason + ": " + msg
					}
					return reason, reason
				}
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
