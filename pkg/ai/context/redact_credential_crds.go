package context

import (
	"github.com/skyhook-io/radar/pkg/kagent"
	"github.com/skyhook-io/radar/pkg/resourceid"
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
//     ({value, valueFrom, mountFrom}).
//
// Keys, header names and Secret references stay, so the model still sees
// what is configured and where a credential comes from. kubectl's
// last-applied copy of the object goes, since it repeats every value.
func redactCredentialCRDs(obj map[string]any) {
	apiVersion, _ := obj["apiVersion"].(string)
	kind, _ := obj["kind"].(string)
	spec, _ := obj["spec"].(map[string]any)
	switch resourceid.GroupFromAPIVersion(apiVersion) {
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
	case "agentgateway.dev":
		if kind != "AgentgatewayBackend" && kind != "AgentgatewayPolicy" {
			return
		}
		redactAgentgatewaySpec(spec)
	case "nvidia.com":
		if kind != "DynamoGraphDeployment" && kind != "DynamoComponentDeployment" {
			return
		}
		redactInlineEnvTrees(spec)
	case "kubeai.org":
		if kind != "Model" {
			return
		}
		redactInlineEnvTrees(spec)
	default:
		return
	}
	dropAppliedCopies(obj)
}

// redactAgentgatewaySpec structurally redacts inline credentials, auth keys,
// literal header mutations, and transformation expressions across
// AgentgatewayBackend and AgentgatewayPolicy while preserving secretRef names,
// header names, provider types, and target selectors/refs.
func redactAgentgatewaySpec(node any) {
	switch v := node.(type) {
	case map[string]any:
		for k, val := range v {
			switch k {
			case "key", "apiKey", "token", "password", "clientSecret", "inline", "jwks":
				if s, ok := val.(string); ok && s != "" {
					v[k] = kagent.Redacted
					continue
				}
			case "auth":
				redactAgentgatewayAuth(val)
				continue
			case "requestHeaderModifier", "responseHeaderModifier":
				redactHeaderModifier(val)
				continue
			case "headers", "defaultHeaders", "add", "set":
				redactHeaderValues(val)
				continue
			case "transformations", "transformation":
				redactAllStrings(val)
				continue
			case "basicAuth", "apiKeyAuth", "jwtAuth", "extAuth", "authorization":
				redactAgentgatewaySpec(val)
				continue
			}
			redactAgentgatewaySpec(val)
		}
	case []any:
		for _, item := range v {
			redactAgentgatewaySpec(item)
		}
	}
}

func redactAgentgatewayAuth(node any) {
	m, ok := node.(map[string]any)
	if !ok || m == nil {
		return
	}
	for k, val := range m {
		// Keep secretRef / passthrough / aws / gcp metadata names; redact inline keys/tokens/credentials.
		switch k {
		case "secretRef", "passthrough", "backend":
			continue
		case "key", "token", "apiKey", "password", "inline", "credentials":
			if s, ok := val.(string); ok && s != "" {
				m[k] = kagent.Redacted
			} else {
				redactAllStrings(val)
			}
		default:
			redactAgentgatewaySpec(val)
		}
	}
}

func redactHeaderModifier(node any) {
	m, ok := node.(map[string]any)
	if !ok || m == nil {
		return
	}
	for _, field := range []string{"add", "set"} {
		if list, ok := m[field]; ok {
			redactHeaderValues(list)
		}
	}
}

func redactHeaderValues(node any) {
	switch v := node.(type) {
	case map[string]any:
		for k, val := range v {
			if s, ok := val.(string); ok && s != "" {
				v[k] = kagent.Redacted
			}
		}
	case []any:
		for _, item := range v {
			if m, ok := item.(map[string]any); ok {
				if s, ok := m["value"].(string); ok && s != "" {
					m["value"] = kagent.Redacted
				}
			}
		}
	}
}

// redactInlineEnvTrees blanks literal env/envs values anywhere in Dynamo and
// KubeAI specs while keeping env var names and valueFrom (SecretKeyRef) intact.
func redactInlineEnvTrees(node any) {
	switch v := node.(type) {
	case map[string]any:
		for k, val := range v {
			if k == "env" || k == "envs" {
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
			}
			redactInlineEnvTrees(val)
		}
	case []any:
		for _, item := range v {
			redactInlineEnvTrees(item)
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
