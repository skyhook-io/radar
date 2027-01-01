package redaction

import (
	"regexp"
	"strings"

	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/redact"
)

// HiddenValue stands in the place of a secret.
const HiddenValue = "[REDACTED]"

var evidenceRefPattern = regexp.MustCompile(`ev_[a-z2-7]{26,128}_[a-z2-7]{26,128}`)
var commitHashPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

var sha256DigestPattern = regexp.MustCompile(`(?i)^sha256:[a-f0-9]{64}$`)
var sha256DigestPrefixPattern = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])sha256:$`)
var containerIDSchemePrefixPattern = regexp.MustCompile(`(?i)\b(?:docker|containerd|cri-o):$`)

// minBase64SecretLen is the shortest run of base64 characters (padding
// included) that the base64 catch-all redacts. The catch-all earns its keep
// in free-text (logs, env values) but over-redacts when applied to arbitrary
// CRD fields (it eats SHA-like IDs, config hashes, generated names), so the
// spec walker deliberately does NOT use it — see RedactInlineSecrets.
const minBase64SecretLen = 50

// sensitiveValueKeys are exact key names (normalized: lowercased, '-'/'_'
// stripped) whose string value is inline secret MATERIAL. Deliberately matched
// exactly and scoped to value-bearing names — NOT substrings — so reference
// keys like secretName, secretRef, rootCAsSecrets, and secretKeyRef survive:
// those hold the *name* of a Secret, which the operator/LLM needs to diagnose a
// missing or wrong reference. (A bare `secret` is also a reference in Traefik
// basicAuth, so it is intentionally absent here.)
// Keep in sync with SECRET_VALUE_KEYS in TraefikMiddlewareRenderer.tsx (the
// frontend mirror; no shared source across the language boundary). `users`
// covers htpasswd-style basicAuth entries; the broad base64 catch-all is
// deliberately NOT applied to arbitrary CRD values here (it would redact
// SHA/IDs/config hashes) — see redactNode.
var sensitiveValueKeys = map[string]bool{
	"password": true, "passwd": true, "passphrase": true, "token": true,
	"clientsecret": true, "privatekey": true, "apikey": true, "apitoken": true,
	"accesstoken": true, "sessiontoken": true, "secretaccesskey": true,
	"secretkey": true, "authtoken": true, "bearertoken": true, "users": true,
	"akeylessaccesskey": true,
}

func isSensitiveKey(key string) bool {
	norm := strings.ReplaceAll(strings.ReplaceAll(strings.ToLower(key), "-", ""), "_", "")
	return sensitiveValueKeys[norm]
}

func IsSensitiveEnvName(name string) bool {
	lower := strings.ToLower(name)
	compact := strings.NewReplacer("-", "", "_", "", ".", "", "/", "").Replace(lower)
	return strings.Contains(lower, "password") || strings.Contains(lower, "passwd") ||
		lower == "pass" || strings.HasSuffix(lower, "_pass") || strings.HasSuffix(lower, "_pwd") ||
		strings.Contains(lower, "passphrase") ||
		strings.Contains(lower, "token") || strings.Contains(lower, "secret") ||
		strings.Contains(lower, "credential") ||
		strings.Contains(lower, "api_key") || strings.Contains(lower, "apikey") ||
		strings.Contains(lower, "accesskey") || strings.Contains(lower, "privatekey") ||
		strings.Contains(lower, "private_key") ||
		strings.Contains(compact, "apikey") || strings.Contains(compact, "accesskey") ||
		strings.Contains(compact, "privatekey") || strings.Contains(compact, "clientsecret")
}

// RedactSecrets hides the secrets in text that goes to a model. It also hides
// long runs of base64 characters, which may be a secret of no known shape: a
// model can do without a hash or an ID more easily than a person can.
func RedactSecrets(text string) string {
	if text == "" {
		return text
	}
	return redactBase64Secrets(redact.Text(text), nil)
}

// RedactKnownSecrets hides the secrets in text that people read, such as a log
// viewer. It leaves long runs of base64 characters that nothing says are a
// secret: in logs those are mostly paths, hashes and IDs.
//
// A private key is only found whole when all its lines are passed together.
func RedactKnownSecrets(text string) string { return redact.Text(text) }

// RedactProse is RedactSecrets for model-written text. Evidence refs
// (ev_<id>_<id>) are long enough to look like base64 secrets, and the
// model cites them, so the base64 rule skips them; nothing else is exempt.
func RedactProse(text string) string {
	if text == "" {
		return text
	}
	text = redact.Text(text)
	return redactBase64Secrets(text, evidenceRefPattern.FindAllStringIndex(text, -1))
}

func isBase64Char(c byte) bool {
	return 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '+' || c == '/' || c == '='
}

// base64Runs returns the [start, end) spans of the maximal runs of at least
// minBase64SecretLen base64 characters. A byte scan: a regexp would scan
// every line at regexp speed for a rule that rarely fires.
func base64Runs(text string) [][]int {
	var runs [][]int
	for i := 0; i < len(text); {
		if !isBase64Char(text[i]) {
			i++
			continue
		}
		start := i
		for i < len(text) && isBase64Char(text[i]) {
			i++
		}
		if i-start >= minBase64SecretLen {
			runs = append(runs, []int{start, i})
		}
	}
	return runs
}

// redactBase64Secrets redacts base64-looking runs, except those inside a
// keep span.
func redactBase64Secrets(text string, keep [][]int) string {
	matches := base64Runs(text)
	if len(matches) == 0 {
		return text
	}

	var result strings.Builder
	last := 0
	for _, match := range matches {
		result.WriteString(text[last:match[0]])
		value := text[match[0]:match[1]]
		prefixStart := max(0, match[0]-12)
		prefix := text[prefixStart:match[0]]
		preserve := sha256DigestPattern.MatchString("sha256:"+value) &&
			sha256DigestPrefixPattern.MatchString(prefix)
		if strings.HasPrefix(value, "//") && sha256DigestPattern.MatchString("sha256:"+value[2:]) &&
			containerIDSchemePrefixPattern.MatchString(prefix) {
			preserve = true
		}
		if strings.Contains(value, "/") && !(strings.ContainsAny(value, "0123456789") && strings.ToLower(value) != value && strings.ToUpper(value) != value) {
			preserve = true // a path, such as /api/v1/namespaces/production/deployments
		}
		if _, commit, ok := strings.Cut(value, "="); ok && commitHashPattern.MatchString(commit) {
			preserve = true // gitCommit=…
		}
		for _, k := range keep {
			if match[0] >= k[0] && match[1] <= k[1] {
				preserve = true
			}
		}
		if preserve {
			result.WriteString(value)
		} else {
			result.WriteString("[REDACTED]")
		}
		last = match[1]
	}
	result.WriteString(text[last:])
	return result.String()
}

// RedactInlineSecrets walks an unstructured subtree (a CRD's spec/status) in
// place, redacting inline secrets: every string under one of sensitiveValueKeys,
// and what RedactObject finds. Not the broad base64 rule, so that hashes, IDs
// and match expressions survive.
func RedactInlineSecrets(node any) {
	redactNode(node, false)
	RedactObject(node)
}

// RedactHelmValues walks Helm values in place, redacting scalars whose own key
// holds credentials and strings inheriting credential sensitivity. Secret
// references reset inherited sensitivity; high-confidence patterns still apply.
// Helm keys are free-form (dbPassword, auth.postgresPassword).
func RedactHelmValues(node any) {
	redactObjectsIn(node)
	redactHelmNode(node, false, false)
	RedactCloudInit(node)
	RedactObject(node)
}

func helmKeySensitivity(key string) (sensitive, reference bool) {
	norm := strings.NewReplacer("-", "", "_", "", ".", "").Replace(strings.ToLower(key))
	if sensitiveValueKeys[norm] {
		return true, false
	}
	if strings.HasSuffix(norm, "secretname") || strings.HasSuffix(norm, "ref") ||
		strings.HasSuffix(norm, "existingsecret") || strings.HasPrefix(norm, "existingsecret") {
		return false, true
	}
	for _, suffix := range []string{
		"password", "passwd", "passphrase", "token", "apikey", "apitoken",
		"accesskey", "secretkey", "privatekey", "clientsecret", "credentials",
	} {
		if strings.HasSuffix(norm, suffix) {
			return true, false
		}
	}
	return false, false
}

// cloudInitValueKey matches the names charts give to cloud-init: userData, vm_network_data.
var cloudInitValueKey = regexp.MustCompile(`(?i)(?:user|network)[-_.]?data(?:[-_.]?base64)?$`)

func redactHelmNode(node any, keySensitive, ownKeySensitive bool) any {
	switch v := node.(type) {
	case map[string]any:
		for k, val := range v {
			sensitive, reference := helmKeySensitivity(k)
			if _, flag := val.(bool); !flag && cloudInitValueKey.MatchString(k) { // collectUserData: true is a setting
				sensitive = true
			}
			v[k] = redactHelmNode(val, sensitive || (keySensitive && !reference), sensitive)
		}
		return v
	case []any:
		for i, item := range v {
			v[i] = redactHelmNode(item, keySensitive, ownKeySensitive)
		}
		return v
	case string:
		return redactNode(v, keySensitive)
	default:
		if ownKeySensitive && node != nil {
			return "[REDACTED]"
		}
		return node
	}
}

// isFieldSchema reports whether v describes a field, as a
// CustomResourceDefinition does for one called password.
func isFieldSchema(v any) bool {
	m, _ := v.(map[string]any)
	switch m["type"] {
	case "string", "object", "array", "integer", "number", "boolean":
		_, hasValue := m["value"]
		return !hasValue
	}
	return false
}

func redactNode(node any, keySensitive bool) any {
	switch v := node.(type) {
	case map[string]any:
		for k, val := range v {
			_, reference := v["remoteRef"].(map[string]any)
			reference = reference && k == "secretKey" // the name of a key, in an ExternalSecret
			v[k] = redactNode(val, keySensitive || isSensitiveKey(k) && !reference && !isFieldSchema(val))
		}
		return v
	case []any:
		for i, item := range v {
			v[i] = redactNode(item, keySensitive)
		}
		return v
	case string:
		if v == "" {
			return v
		}
		if keySensitive {
			return HiddenValue
		}
		return v
	default:
		return node
	}
}

// RedactField hides the secrets in the value of a field, such as an annotation.
// Use it for a value that leaves its object: without its name, nothing tells
// that hunter2 is a password.
func RedactField(name, value string) string {
	if out, err := redact.Object(map[string]string{name: value}); err == nil {
		return out.(map[string]string)[name]
	}
	return HiddenValue
}

// RedactObject hides the secrets in node, a decoded JSON document, in place. A
// path leads to the same field as before, or to none.
func RedactObject(node any) {
	if obj, ok := node.(map[string]any); ok {
		redactCredentialFields(obj)
	}
	out, err := redact.Object(node)
	switch v := node.(type) {
	case map[string]any:
		clean, _ := out.(map[string]any)
		for k := range v {
			if err != nil {
				v[k] = HiddenValue // never show what could not be read
			} else {
				v[k] = clean[k]
			}
		}
	case []any:
		clean, _ := out.([]any)
		for i := range v {
			if err != nil {
				v[i] = HiddenValue
			} else {
				v[i] = clean[i]
			}
		}
	}
}

// redactObjectsIn is redactCredentialFields for the Kubernetes objects anywhere
// in Helm values, such as those under extraObjects.
func redactObjectsIn(node any) {
	switch node := node.(type) {
	case map[string]any:
		_, hasVersion := node["apiVersion"].(string)
		_, hasKind := node["kind"].(string)
		if hasVersion && hasKind {
			redactOwnCredentialFields(node)
		}
		for _, value := range node {
			redactObjectsIn(value)
		}
	case []any:
		for _, value := range node {
			redactObjectsIn(value)
		}
	}
}

// redactCredentialFields hides the fields of custom resources that hold
// credentials though nothing in their name or value tells: the spec.data of an
// External Secrets Fake, the header values of a kagent RemoteMCPServer.
func redactCredentialFields(obj map[string]any) {
	redactListedCredentialFields(obj)
	RedactCloudInit(obj) // any kind can embed a VM: Helm values, kro graphs, Crossplane objects
}

func redactListedCredentialFields(obj map[string]any) {
	if items, ok := obj["items"].([]any); ok { // a List
		for _, item := range items {
			if item, ok := item.(map[string]any); ok {
				redactListedCredentialFields(item)
			}
		}
	}
	redactOwnCredentialFields(obj)
}

// redactOwnCredentialFields is redactCredentialFields without the items of a List.
func redactOwnCredentialFields(obj map[string]any) {
	redactSecretFindings(obj)
	spec, _ := obj["spec"].(map[string]any)
	for _, auth := range []string{"basicAuth", "digestAuth"} { // of a Traefik Middleware
		if auth, ok := spec[auth].(map[string]any); ok {
			redactAllStringsAt(auth, "users")
			dropAppliedCopies(obj)
		}
	}
	redactUpgradePlanEnvs(obj)
	redactCredentialCRDs(obj)
	apiVersion, _ := obj["apiVersion"].(string)
	switch resourceid.GroupFromAPIVersion(apiVersion) {
	case kagentGroup:
		kind, _ := obj["kind"].(string)
		RedactKagentLiterals(obj, kind)
	case "helm.cattle.io":
		stripK3sHelmValues(obj)
	case "kubevirt.io":
		dropAppliedCopies(obj) // may keep the cloud-init the live object has moved to a Secret
	}
}

// BeforeCut returns the text that a cut to limit bytes or characters should
// start from. What is left of a secret that was cut in two is not known for
// one, such as postgres://app:hunter2 without the @db after it.
func BeforeCut(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return RedactKnownSecrets(text)
}
