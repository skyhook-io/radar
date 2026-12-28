package redaction

import (
	"github.com/skyhook-io/radar/pkg/kagent"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

var loggingOutputKinds = map[string]bool{
	"Output": true, "ClusterOutput": true, "SyslogNGOutput": true, "SyslogNGClusterOutput": true,
}

// redactCredentialCRDs blanks values that External Secrets generators and
// Logging operator outputs hold under names of the user's choosing, which
// key-name redaction cannot recognize:
//   - a Fake's spec.data values;
//   - a Webhook's header values and body, and the user info and query of its URL;
//   - a ClusterGenerator's embedded Fake and Webhook specs, by the same rules;
//   - every value of a GeneratorState's spec.state, and its spec.resource by
//     the rule for the generator it records;
//   - the literal value of a Logging operator output's credential fields
//     ({value, valueFrom, mountFrom});
//   - the URL and path of each webhook receiver in a Kargo ProjectConfig's or
//     ClusterConfig's status, which work as that receiver's shared secret.
//
// Keys, header names and Secret references stay, so the model still sees
// what is configured and where a credential comes from. kubectl's
// last-applied copy of the object goes, since it repeats every value.
func redactCredentialCRDs(obj map[string]any) {
	apiVersion, _ := obj["apiVersion"].(string)
	kind, _ := obj["kind"].(string)
	spec, _ := obj["spec"].(map[string]any)
	switch resourceid.GroupFromAPIVersion(apiVersion) {
	case sveltos.ConfigGroup:
		switch kind {
		case "ClusterReport":
			status, _ := obj["status"].(map[string]any)
			for _, field := range []string{"releaseReports", "resourceReports", "kustomizeResourceReports", "helmResourceReports"} {
				rows, _ := status[field].([]any)
				for _, row := range rows {
					entry, _ := row.(map[string]any)
					resource, _ := entry["resource"].(map[string]any)
					group, _ := resource["group"].(string)
					if entry["action"] == "Update Values" || (resource["kind"] == "Secret" && group == "") {
						delete(entry, "message")
					}
				}
			}
			dropAppliedCopies(obj)
			return
		case "ClusterSummary":
			spec, _ = spec["clusterProfileSpec"].(map[string]any)
		case "ClusterProfile", "Profile":
		default:
			return
		}
		for field, key := range map[string]string{"helmCharts": "values", "kustomizationRefs": "values", "patches": "patch"} {
			entries, _ := spec[field].([]any)
			for _, entry := range entries {
				m, _ := entry.(map[string]any)
				delete(m, key)
			}
		}
		status, _ := obj["status"].(map[string]any)
		hideControllerInput(status, "failureMessage")
		for key, field := range map[string]string{"featureSummaries": "failureMessage", "helmReleaseSummaries": "failureMessage", "pendingFeatures": "message"} {
			rows, _ := status[key].([]any)
			for _, row := range rows {
				fields, _ := row.(map[string]any)
				hideControllerInput(fields, field)
			}
		}
	case sveltos.ClusterGroup:
		if kind != "SveltosCluster" {
			return
		}
		delete(spec, "data")
	case "generators.external-secrets.io":
		switch kind {
		case "Fake":
			redactFakeSpec(spec)
		case "Webhook":
			redactWebhookSpec(spec)
		case "ClusterGenerator":
			generator, _ := spec["generator"].(map[string]any)
			redactFakeSpec(generator["fakeSpec"])
			redactWebhookSpec(generator["webhookSpec"])
		case "GeneratorState":
			if spec != nil {
				redactAllStringsAt(spec, "state")
				if resource, ok := spec["resource"].(map[string]any); ok {
					redactCredentialCRDs(resource)
				}
			}
		default:
			return
		}
	case "logging.banzaicloud.io":
		if !loggingOutputKinds[kind] {
			return
		}
		redactSecretFieldValues(spec)
	case "kargo.akuity.io":
		if kind != "ProjectConfig" && kind != "ClusterConfig" {
			return
		}
		status, _ := obj["status"].(map[string]any)
		receivers, _ := status["webhookReceivers"].([]any)
		for _, receiver := range receivers {
			fields, _ := receiver.(map[string]any)
			redactAllStringsAt(fields, "url")
			redactAllStringsAt(fields, "path")
		}
	case "agentgateway.dev":
		switch kind {
		case "AgentgatewayBackend", "AgentgatewayPolicy":
			redactAgentgatewaySpec(spec)
		case "AgentgatewayParameters":
			redactInlineEnvAndArgsTrees(spec)
			redactAllStringsAt(spec, "rawConfig")
			redactAgentgatewaySpec(spec)
		default:
			return
		}
	case "nvidia.com":
		switch kind {
		case "DynamoGraphDeployment", "DynamoComponentDeployment", "DynamoGraphDeploymentRequest":
			redactInlineEnvAndArgsTrees(spec)
		default:
			return
		}
	case "kubeai.org":
		if kind != "Model" {
			return
		}
		redactInlineEnvAndArgsTrees(spec)
		redactKubeAIFiles(spec)
		if url, ok := spec["url"].(string); ok && url != "" {
			spec["url"] = kagent.StripURLCredentials(url)
		}
		if adapters, ok := spec["adapters"].([]any); ok {
			for _, item := range adapters {
				if am, ok := item.(map[string]any); ok {
					if u, ok := am["url"].(string); ok && u != "" {
						am["url"] = kagent.StripURLCredentials(u)
					}
				}
			}
		}
	default:
		return
	}
	dropAppliedCopies(obj)
}

func hideControllerInput(fields map[string]any, key string) {
	if msg, ok := fields[key].(string); ok {
		fields[key] = sveltos.SafeControllerMessage(msg)
	}
}

var agentgatewaySensitiveContainers = map[string]bool{
	"auth":                   true,
	"basicAuth":              true,
	"basicAuthentication":    true,
	"apiKeyAuth":             true,
	"apiKeyAuthentication":   true,
	"apiKey":                 true,
	"jwtAuth":                true,
	"jwtAuthentication":      true,
	"extAuth":                true,
	"authorization":          true,
	"requestHeaderModifier":  true,
	"responseHeaderModifier": true,
	"transformations":        true,
	"transformation":         true,
	"directResponse":         true,
	"csrf":                   true,
}

var agentgatewayHeaderContainers = map[string]bool{
	"headers":            true,
	"defaultHeaders":     true,
	"addRequestHeaders":  true,
	"addResponseHeaders": true,
	"add":                true,
	"set":                true,
}

var agentgatewaySensitiveLeafKeys = map[string]bool{
	"key":          true,
	"apiKey":       true,
	"token":        true,
	"password":     true,
	"clientSecret": true,
	"inline":       true,
	"jwks":         true,
	"secret":       true,
	"credentials":  true,
	"rawConfig":    true,
}

// agentgatewaySafeMetadataKeys are structural non-secret fields preserved when
// redacting sensitive auth/header/transformation subtrees fail-closed.
var agentgatewaySafeMetadataKeys = map[string]bool{
	"name":        true,
	"headerName":  true,
	"mode":        true,
	"type":        true,
	"kind":        true,
	"group":       true,
	"namespace":   true,
	"port":        true,
	"host":        true,
	"region":      true,
	"service":     true,
	"provider":    true,
	"match":       true,
	"prefix":      true,
	"exact":       true,
	"method":      true,
	"path":        true,
	"issuer":      true,
	"audience":    true,
	"jwksPath":    true,
	"scheme":      true,
	"realm":       true,
	"failureMode": true,
	"statPrefix":  true,
	"projectId":   true,
	"location":    true,
}

var agentgatewayRefKeys = map[string]bool{
	"secretRef":        true,
	"secretKeyRef":     true,
	"backendRef":       true,
	"backendObjectRef": true,
}

var agentgatewayRefSafeFields = map[string]bool{
	"name":        true,
	"namespace":   true,
	"kind":        true,
	"group":       true,
	"key":         true,
	"port":        true,
	"sectionName": true,
}

// redactAgentgatewaySpec structurally redacts inline credentials, auth keys,
// literal header mutations, and transformation expressions across
// AgentgatewayBackend, AgentgatewayPolicy, and AgentgatewayParameters while
// preserving secretRef names, header names, provider types, and target refs.
func redactAgentgatewaySpec(node any) {
	switch v := node.(type) {
	case map[string]any:
		for k, val := range v {
			switch {
			case agentgatewayHeaderContainers[k]:
				v[k] = redactHeaderValues(val)
			case agentgatewaySensitiveContainers[k]:
				v[k] = redactAgentgatewaySensitiveSubtree(val)
			case agentgatewaySensitiveLeafKeys[k]:
				v[k] = redactAllStrings(val)
			default:
				redactAgentgatewaySpec(val)
			}
		}
	case []any:
		for _, item := range v {
			redactAgentgatewaySpec(item)
		}
	}
}

// redactAgentgatewaySensitiveSubtree fails closed: inside auth, header, and
// transformation subtrees every non-empty string (including []string entries
// such as basicAuthentication.users and unknown keys like clientSecret or jwks)
// is replaced with kagent.Redacted unless it sits under an allowlisted
// structural metadata or reference key.
func redactAgentgatewaySensitiveSubtree(node any) any {
	switch v := node.(type) {
	case map[string]any:
		for k, val := range v {
			switch {
			case agentgatewayRefKeys[k]:
				v[k] = redactRefPreservingIdentity(val)
			case agentgatewayHeaderContainers[k]:
				v[k] = redactHeaderValues(val)
			case agentgatewaySafeMetadataKeys[k]:
				if _, isStr := val.(string); !isStr {
					v[k] = redactAgentgatewaySensitiveSubtree(val)
				}
			default:
				v[k] = redactAgentgatewaySensitiveSubtree(val)
			}
		}
		return v
	case []any:
		for i, item := range v {
			v[i] = redactAgentgatewaySensitiveSubtree(item)
		}
		return v
	case string:
		if v != "" {
			return kagent.Redacted
		}
		return v
	default:
		return node
	}
}

func redactRefPreservingIdentity(node any) any {
	m, ok := node.(map[string]any)
	if !ok || m == nil {
		return redactAllStrings(node)
	}
	for k, val := range m {
		if agentgatewayRefSafeFields[k] {
			if _, isStr := val.(string); isStr {
				continue
			}
		}
		m[k] = redactAllStrings(val)
	}
	return m
}

func redactHeaderValues(node any) any {
	switch v := node.(type) {
	case map[string]any:
		for k, val := range v {
			v[k] = redactAllStrings(val)
		}
		return v
	case []any:
		for i, item := range v {
			switch it := item.(type) {
			case map[string]any:
				for k, val := range it {
					if k == "name" {
						if _, isStr := val.(string); isStr {
							continue
						}
					}
					it[k] = redactAllStrings(val)
				}
			case string:
				if it != "" {
					v[i] = kagent.Redacted
				}
			default:
				v[i] = redactAllStrings(item)
			}
		}
		return v
	case string:
		if v != "" {
			return kagent.Redacted
		}
		return v
	default:
		return node
	}
}

// redactKubeAIFiles blanks spec.files[].content on KubeAI Models while
// preserving each entry's file path.
func redactKubeAIFiles(spec map[string]any) {
	if spec == nil {
		return
	}
	files, ok := spec["files"].([]any)
	if !ok {
		return
	}
	for _, item := range files {
		fm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if s, ok := fm["content"].(string); ok && s != "" {
			fm["content"] = kagent.Redacted
		}
	}
}

// redactInlineEnvAndArgsTrees blanks literal env/envs values and sensitive
// CLI flags in args/command lists anywhere in Dynamo and KubeAI specs while
// keeping env var names, valueFrom (SecretKeyRef), and non-secret flags intact.
func redactInlineEnvAndArgsTrees(node any) {
	switch v := node.(type) {
	case map[string]any:
		for k, val := range v {
			switch k {
			case "env", "envs":
				switch ev := val.(type) {
				case map[string]any:
					for ek, eval := range ev {
						if s, ok := eval.(string); ok && s != "" {
							ev[ek] = kagent.Redacted
						}
					}
				case []any:
					for _, item := range ev {
						if em, ok := item.(map[string]any); ok {
							if s, ok := em["value"].(string); ok && s != "" {
								em["value"] = kagent.Redacted
							}
						}
					}
				}
				continue
			case "args", "command":
				if list, ok := val.([]any); ok {
					v[k] = redactArgList(list)
					continue
				}
			}
			redactInlineEnvAndArgsTrees(val)
		}
	case []any:
		for _, item := range v {
			redactInlineEnvAndArgsTrees(item)
		}
	}
}

func redactFakeSpec(node any) {
	if spec, ok := node.(map[string]any); ok && spec != nil {
		redactAllStringsAt(spec, "data")
	}
}

func redactWebhookSpec(node any) {
	spec, ok := node.(map[string]any)
	if !ok || spec == nil {
		return
	}
	redactAllStringsAt(spec, "headers")
	redactAllStringsAt(spec, "body")
	if url, ok := spec["url"].(string); ok {
		spec["url"] = kagent.StripURLCredentials(url)
	}
}

func redactAllStringsAt(m map[string]any, key string) {
	if v, ok := m[key]; ok {
		m[key] = redactAllStrings(v)
	}
}

func redactAllStrings(node any) any {
	switch v := node.(type) {
	case map[string]any:
		for k, val := range v {
			v[k] = redactAllStrings(val)
		}
	case []any:
		for i, item := range v {
			v[i] = redactAllStrings(item)
		}
	case string:
		if v != "" {
			return kagent.Redacted
		}
	}
	return node
}

// redactSecretFieldValues blanks the value of every operator-tools secret
// field: a map whose keys are only value, valueFrom and mountFrom. Other value
// keys, such as GCS object metadata, are configuration.
func redactSecretFieldValues(node any) {
	switch v := node.(type) {
	case map[string]any:
		if s, ok := v["value"].(string); ok && s != "" && isSecretField(v) {
			v["value"] = kagent.Redacted
			return
		}
		for _, val := range v {
			redactSecretFieldValues(val)
		}
	case []any:
		for _, item := range v {
			redactSecretFieldValues(item)
		}
	}
}

func isSecretField(m map[string]any) bool {
	for k := range m {
		if k != "value" && k != "valueFrom" && k != "mountFrom" {
			return false
		}
	}
	return true
}
