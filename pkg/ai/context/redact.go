package context

import (
	"regexp"
	"strings"
)

// highConfidenceSecretPatterns match strongly-typed secret shapes (prefixed
// tokens, AWS key IDs, bearer headers, keyed password values). They have a low
// false-positive rate, so they're safe to run over arbitrary CRD string values.
// A pattern with capture groups redacts only its last group (the value),
// keeping the key and any quotes so serialized JSON stays valid.
var highConfidenceSecretPatterns = []*regexp.Regexp{
	// PEM private keys through their END line, or, when truncated, through
	// the base64 lines that follow. First, so no token rule marks up a key
	// body before it is matched whole. The body class excludes quotes so a
	// key inside a JSON string never swallows the next field, and a
	// truncated body continues only on a new line, so prose naming the
	// header survives. Certificates are public and stay.
	regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----(?:[A-Za-z0-9+/=\s\\:,-]*?-----END [A-Z0-9 ]*PRIVATE KEY-----|(?:(?:[ \t]*(?:\r?\n|\\[nr]))+[ \t]*[A-Za-z0-9+/=]{16,})*)`),
	regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_-]{20,}`),                                                 // Anthropic API keys
	regexp.MustCompile(`\bsk-(?:proj|svcacct|admin)-[A-Za-z0-9_-]{20,}`),                              // OpenAI project/service/admin keys
	regexp.MustCompile(`sk-[A-Za-z0-9]{20,}`),                                                         // OpenAI API keys
	regexp.MustCompile(`ghp_[A-Za-z0-9]{36}`),                                                         // GitHub personal access tokens
	regexp.MustCompile(`gho_[A-Za-z0-9]{36}`),                                                         // GitHub OAuth tokens
	regexp.MustCompile(`ghs_[A-Za-z0-9]{36}`),                                                         // GitHub App installation tokens
	regexp.MustCompile(`github_pat_[A-Za-z0-9_]{22,}`),                                                // GitHub fine-grained PATs
	regexp.MustCompile(`(?:AKIA|ASIA)[A-Z0-9]{16}`),                                                   // AWS access key IDs
	regexp.MustCompile(`(?i)bearer\s+[A-Za-z0-9\-._~+/]{20,}=*`),                                      // Bearer tokens
	regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}`),                                             // Slack tokens
	regexp.MustCompile(`\bxapp-[A-Za-z0-9-]{10,}`),                                                    // Slack app-level tokens
	regexp.MustCompile(`(hooks\.slack\.com/services/)([A-Za-z0-9/_-]+)`),                              // Slack incoming webhooks
	regexp.MustCompile(`\b(?:sk|rk)_(?:live|test)_[A-Za-z0-9]{16,}`),                                  // Stripe secret/restricted keys
	regexp.MustCompile(`\bwhsec_[A-Za-z0-9+/=]{20,}`),                                                 // Stripe webhook secrets
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`),             // JWTs
	regexp.MustCompile(`(?i)(aws_?secret_?access_?key["']?[ \t]*[=:][ \t]*["']?)([A-Za-z0-9/+]{40})`), // AWS secret access keys
	regexp.MustCompile(`(?i)((?:password|passwd|passphrase)\\?["']?[ \t]*[=:]\s*)` + keyedValue),      // password=, password: values
	regexp.MustCompile(`\$(?:apr1|2[aby]|5|6)\$[./A-Za-z0-9$]{8,}`),                                   // htpasswd/crypt hashes (basicAuth users)
}

// envSecretAssignmentPattern matches env-style assignments (DB_PASS=…,
// STRIPE_API_KEY: …). Upper-case only, and only in free text: lower-case
// `secret:` / `token:` in specs usually name a Secret the reader needs.
// Bare PASS and PWD need a prefix: test runners print "PASS:" and shells
// set PWD.
var envSecretAssignmentPattern = regexp.MustCompile(`\b((?:(?:[A-Z0-9]+_)+(?:PASS|PWD)|(?:[A-Z0-9]+_)*(?:PASSWORD|PASSWD|SECRET|TOKEN|API_?KEY|PRIVATE_?KEY))\\?["']?[ \t]*[=:][ \t]*)` + keyedValue)

// keyedValue is the value after a secret-named key: a flat array of quoted
// strings, a bracketed value with no quotes or nested brackets inside (the
// redaction marker, a number array), a quoted string, a JSON-escaped quoted
// string with its doubled escapes, or a bare token. A quoted value must hold
// more than separators: `DB_PASS=","next"` is a key at the end of one JSON
// string, not a value. A bare token ends at , ; } ] or a quote only when one
// is followed by whitespace, a quote, a backslash, another of them or the
// end, so it stops at the end of a JSON or flow-YAML value but keeps
// punctuation inside a password, and an unclosed quote still redacts.
// Escapes other than \n, \r and \t stay inside a bare token so an escaped
// quote can't end it early.
const keyedValue = `(` +
	`\[(?:\s*"(?:[^"\\\n]|\\.)*"\s*,?)+\s*\]` +
	`|\[[^\[\]\n"]*\][^\s"'\\,;}\]]*` +
	`|"(?:[^"\\\n]|\\.)*(?:[^"\\\n\s,}\]]|\\.)(?:[^"\\\n]|\\.)*"` +
	`|'(?:[^'\\\n]|\\.)*(?:[^'\\\n\s,}\]]|\\.)(?:[^'\\\n]|\\.)*'` +
	`|\\"(?:[^"\\\n]|\\\\(?:\\"|\\\\|[^\\"\n]))*(?:[^"\\\n\s,}\]]|\\\\(?:\\"|\\\\|[^\\"\n]))(?:[^"\\\n]|\\\\(?:\\"|\\\\|[^\\"\n]))*\\"` +
	`|(?:[^\s"'\\,;{}\[\]]|\\[^nrt\s]|[,;}\]"'](?:[^\s"'\\,;}\]]|\\[^nrt\s"]))` +
	`(?:[^\s"'\\,;}\]]|\\[^nrt\s]|[,;}\]"'](?:[^\s"'\\,;}\]]|\\[^nrt\s"]))*` +
	`)`

var evidenceRefPattern = regexp.MustCompile(`ev_[a-z2-7]{26,128}_[a-z2-7]{26,128}`)

var basicAuthHeaderPattern = regexp.MustCompile(`(?i)(\b(?:proxy-)?authorization["'\]]?[ \t]*[:=][ \t]*\[?[ \t]*["']?[ \t]*basic[ \t]+)[A-Za-z0-9+/_-]+={0,2}`)
var bearerSchemePrefix = regexp.MustCompile(`(?i)^bearer\s+`)
var credentialURLPattern = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*)://([^:/@\s]*:)[^/\s?#]+@([A-Za-z0-9._~:%\[\]-]*)`)
var sha256DigestPattern = regexp.MustCompile(`(?i)^sha256:[a-f0-9]{64}$`)
var sha256DigestPrefixPattern = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])sha256:$`)
var containerIDSchemePrefixPattern = regexp.MustCompile(`(?i)\b(?:docker|containerd|cri-o):$`)

// base64SecretPattern is a broad catch-all for base64 blobs. It earns its keep
// in free-text (logs, env values) but over-redacts when applied to arbitrary
// CRD fields (it eats SHA-like IDs, config hashes, generated names), so the
// spec walker deliberately does NOT use it — see RedactInlineSecrets.
var base64SecretPattern = regexp.MustCompile(`[A-Za-z0-9+/=]{50,}`)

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

func applyPatterns(text string, patterns []*regexp.Regexp) string {
	result := credentialURLPattern.ReplaceAllStringFunc(text, func(match string) string {
		parts := credentialURLPattern.FindStringSubmatch(match)
		if len(parts) != 4 {
			return match
		}
		scheme := strings.ToLower(parts[1])
		if (scheme == "docker" || scheme == "docker-pullable" || scheme == "oci") && sha256DigestPattern.MatchString(parts[3]) {
			return match
		}
		return parts[1] + "://" + parts[2] + "[REDACTED]@" + parts[3]
	})
	result = basicAuthHeaderPattern.ReplaceAllString(result, "${1}[REDACTED]")
	for _, pattern := range patterns {
		result = pattern.ReplaceAllStringFunc(result, func(match string) string {
			if loc := bearerSchemePrefix.FindStringIndex(match); loc != nil {
				return match[:loc[1]] + "[REDACTED]"
			}
			if n := pattern.NumSubexp(); n > 0 {
				loc := pattern.FindStringSubmatchIndex(match)
				prefix := match[:loc[2*n]]
				return prefix + redactValue(prefix, match[loc[2*n]:loc[2*n+1]]) + match[loc[2*n+1]:]
			}
			return "[REDACTED]"
		})
	}
	return result
}

// redactValue redacts a keyed value, keeping its quotes so serialized JSON
// stays valid. A bare JSON value (a number) gets quoted for the same reason.
// Booleans are left alone: they are settings like allowEmptyPassword=false.
func redactValue(prefix, value string) string {
	quote := ""
	for _, q := range []string{`\"`, `"`, `'`} {
		if len(value) >= 2*len(q) && strings.HasPrefix(value, q) && strings.HasSuffix(value, q) {
			quote, value = q, value[len(q):len(value)-len(q)]
			break
		}
	}
	if value == "[REDACTED]" || strings.EqualFold(value, "true") || strings.EqualFold(value, "false") {
		return quote + value + quote
	}
	if quote == "" {
		if key, ok := strings.CutSuffix(strings.TrimRight(prefix, " \t\r\n"), ":"); ok {
			key = strings.TrimRight(key, " \t")
			if strings.HasSuffix(key, `\"`) {
				quote = `\"`
			} else if strings.HasSuffix(key, `"`) {
				quote = `"`
			}
		}
	}
	return quote + "[REDACTED]" + quote
}

// RedactSecrets replaces common secret patterns in text with [REDACTED].
// This is defense-in-depth — it catches obvious patterns but won't catch everything.
func RedactSecrets(text string) string {
	if text == "" {
		return text
	}
	return redactBase64Secrets(applyPatterns(text, freeTextSecretPatterns), nil)
}

// RedactProse is RedactSecrets for model-written text. Evidence refs
// (ev_<id>_<id>) are long enough to look like base64 secrets, and the
// model cites them, so the base64 rule skips them; nothing else is exempt.
func RedactProse(text string) string {
	if text == "" {
		return text
	}
	text = applyPatterns(text, freeTextSecretPatterns)
	return redactBase64Secrets(text, evidenceRefPattern.FindAllStringIndex(text, -1))
}

var freeTextSecretPatterns = append(append([]*regexp.Regexp{}, highConfidenceSecretPatterns...), envSecretAssignmentPattern)

// redactBase64Secrets redacts base64-looking runs, except those inside a
// keep span.
func redactBase64Secrets(text string, keep [][]int) string {
	matches := base64SecretPattern.FindAllStringIndex(text, -1)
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
// place, redacting inline secret-shaped values. Key-aware: string values under
// a sensitive key name are fully redacted; every other string value gets only
// the high-confidence patterns (NOT the broad base64 rule), so legitimate
// config — hashes, IDs, match expressions — survives. Closes the CRD-spec gap:
// no value-level redaction reached unstructured specs before.
func RedactInlineSecrets(node any) {
	redactNode(node, false, isSensitiveKey)
}

// RedactHelmValues walks Helm values in place, redacting scalars whose own key
// holds credentials and strings inheriting credential sensitivity. Secret
// references reset inherited sensitivity; high-confidence patterns still apply.
// Helm keys are free-form (dbPassword, auth.postgresPassword), while CRD specs
// need exact-key matching to preserve diagnostic references.
func RedactHelmValues(node any) {
	redactHelmNode(node, false, false)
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

func redactHelmNode(node any, keySensitive, ownKeySensitive bool) any {
	switch v := node.(type) {
	case map[string]any:
		for k, val := range v {
			sensitive, reference := helmKeySensitivity(k)
			v[k] = redactHelmNode(val, sensitive || (keySensitive && !reference), sensitive)
		}
		return v
	case []any:
		for i, item := range v {
			v[i] = redactHelmNode(item, keySensitive, ownKeySensitive)
		}
		return v
	case string:
		return redactNode(v, keySensitive, isSensitiveKey)
	default:
		if ownKeySensitive && node != nil {
			return "[REDACTED]"
		}
		return node
	}
}

func redactNode(node any, keySensitive bool, sensitiveKey func(string) bool) any {
	switch v := node.(type) {
	case map[string]any:
		for k, val := range v {
			v[k] = redactNode(val, keySensitive || sensitiveKey(k), sensitiveKey)
		}
		return v
	case []any:
		for i, item := range v {
			v[i] = redactNode(item, keySensitive, sensitiveKey)
		}
		return v
	case string:
		if v == "" {
			return v
		}
		if keySensitive {
			return "[REDACTED]"
		}
		return applyPatterns(v, highConfidenceSecretPatterns)
	default:
		return node
	}
}
