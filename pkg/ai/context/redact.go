package context

import (
	"regexp"
	"slices"
	"strings"
	"sync"
)

// secretPattern is a redaction regex plus the literal strings it cannot
// match without. applyPatterns skips a pattern when the text holds none of
// them, which is most text: running every regex over every line dominated
// the cost of redacting logs, as a leading \b or (?i) stops Go's regexp
// from searching for the literal itself.
type secretPattern struct {
	re *regexp.Regexp
	// literals: the pattern matches only text containing one of these.
	literals []string
	// foldLiterals: the same for a case-insensitive pattern, compared with
	// the lower-cased text. Lower case only.
	foldLiterals []string
	// bare, when set, matches any text re matches, and starts with a literal
	// Go searches for directly. It is tried first: most lines hold "pat"
	// (path, pattern), none an Airtable token, and re is slow to say so.
	bare *regexp.Regexp
	// keyValue marks keyValueSecretPattern: a value that names where the
	// credential comes from (an env var name, a file path) stays, unless
	// another pattern finds a secret in it.
	keyValue bool
	// value, when set, must match the whole value or the match is left
	// as it is.
	value *regexp.Regexp
	// allow: a value one of these matches stays.
	allow []*regexp.Regexp
	// wholeToken: a match followed by a letter, digit, '_' or '-' is part
	// of a longer string, not a token, and stays. It is checked after the
	// match, not matched, so the next token's boundary is still there.
	wholeToken bool
}

func newSecretPattern(expr string, literals ...string) secretPattern {
	return secretPattern{re: regexp.MustCompile(expr), literals: literals}
}

func newFoldSecretPattern(expr string, foldLiterals ...string) secretPattern {
	return secretPattern{re: regexp.MustCompile(expr), foldLiterals: foldLiterals}
}

// tokenStart is where a prefixed token may start: at the text's start; after
// a character that is not a letter, digit, '_' or '\' (never inside a JSON
// escape: "\npm_…" is a line break and "pm_…"); or right after a
// JSON-escaped \n, \r, \t, \u0026, \u003c or \u003e, or a terminal
// color code, raw or JSON-escaped (\u001b[31m).
const tokenStart = `(?:^|[^\w\\]|\\[nrt]|\\u00(?:26|3[ceCE])|(?:\x1b|\\u001[bB])\[[0-9;:]*m)`

// tokenStartAfterBackslash is tokenStart and after a '\', for a token whose
// first letter is not b, f, n, r, t or u: a '\' before it starts no JSON
// escape, so it is a literal backslash (C:\\cache\\sk-ant-… in JSON).
const tokenStartAfterBackslash = `(?:^|\W|\\[nrt]|\\u00(?:26|3[ceCE])|(?:\x1b|\\u001[bB])\[[0-9;:]*m)`

// highConfidenceSecretPatterns match strongly-typed secret shapes (prefixed
// tokens, AWS key IDs, bearer headers, keyed password values). They have a low
// false-positive rate, so they're safe to run over arbitrary CRD string values.
// A pattern with capture groups redacts only its last group (the value),
// keeping the key.
var highConfidenceSecretPatterns = append([]secretPattern{
	// PEM private keys through their END line, or, when truncated, through
	// the base64 lines that follow. The body class excludes quotes so a
	// key inside a JSON string never swallows the next field, and a
	// truncated body starts right after the header (its line breaks
	// stripped) or on a new line, so prose naming the header survives.
	// Certificates are public and stay.
	newSecretPattern(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----(?:[A-Za-z0-9+/=\s\\:,-]*?-----END [A-Z0-9 ]*PRIVATE KEY-----|(?:[A-Za-z0-9+/=]{16,})?(?:(?:[ \t]*(?:\r?\n|\\[nr]))+[ \t]*[A-Za-z0-9+/=]{16,})*)`, "PRIVATE KEY-----"),
	newSecretPattern(tokenStartAfterBackslash+`(sk-ant-[A-Za-z0-9_-]{20,})`, "sk-ant-"),                // Anthropic API keys
	newSecretPattern(tokenStartAfterBackslash+`(sk-(?:proj|svcacct|admin)-[A-Za-z0-9_-]{20,})`, "sk-"), // OpenAI project/service/admin keys
	newSecretPattern(`sk-[A-Za-z0-9]{20,}`, "sk-"),                                                     // OpenAI API keys
	newSecretPattern(`ghp_[A-Za-z0-9]{36,}`, "ghp_"),                                                   // GitHub personal access tokens
	newSecretPattern(`gho_[A-Za-z0-9]{36,}`, "gho_"),                                                   // GitHub OAuth tokens
	newSecretPattern(`ghs_[A-Za-z0-9]{36,}`, "ghs_"),                                                   // GitHub App installation tokens
	newSecretPattern(`ghu_[A-Za-z0-9]{36,}`, "ghu_"),                                                   // GitHub user-to-server tokens
	newSecretPattern(`ghr_[A-Za-z0-9]{36,}`, "ghr_"),                                                   // GitHub refresh tokens
	newSecretPattern(`github_pat_[A-Za-z0-9_]{22,}`, "github_pat_"),                                    // GitHub fine-grained PATs
	gitlabTokenPattern, // GitLab tokens of every type
	newSecretPattern(tokenStartAfterBackslash+`(AIza[0-9A-Za-z_-]{35})`, "AIza"),                   // Google API keys
	newSecretPattern(tokenStartAfterBackslash+`(SG\.[A-Za-z0-9_-]{22}\.[A-Za-z0-9_-]{43})`, "SG."), // SendGrid API keys
	newSecretPattern(tokenStart+`(npm_[A-Za-z0-9]{36})`, "npm_"),                                   // npm access tokens
	azureAccountKeyPattern, // Azure connection-string keys
	newSecretPattern(`(?:AKIA|ASIA)[A-Z0-9]{16}`, "AKIA", "ASIA"), // AWS access key IDs
	newFoldSecretPattern(`(?i)bearer\s+([A-Za-z0-9\-._~+/]*\[REDACTED\](?:\[REDACTED\]|[A-Za-z0-9\-._~+/=])*|[A-Za-z0-9\-._~+/]{20,}[A-Za-z0-9\-._~+/=]*)`, "bearer"), // Bearer tokens
	newSecretPattern(tokenStartAfterBackslash+`(xox[abposr]-[A-Za-z0-9-]{10,})`, "xox"),                                                                               // Slack tokens
	newSecretPattern(tokenStartAfterBackslash+`(xapp-[A-Za-z0-9-]{10,})`, "xapp-"),                                                                                    // Slack app-level tokens
	newSecretPattern(`(hooks\.slack\.com/services/)([A-Za-z0-9/_-]+)`, "hooks.slack.com/services/"),                                                                   // Slack incoming webhooks
	newSecretPattern(tokenStartAfterBackslash+`(sk_(?:live|test)_[A-Za-z0-9]{16,})`, "sk_live_", "sk_test_"),                                                          // Stripe secret/restricted keys
	newSecretPattern(tokenStart+`(rk_(?:live|test)_[A-Za-z0-9]{16,})`, "rk_live_", "rk_test_"),
	newSecretPattern(tokenStartAfterBackslash+`(whsec_[A-Za-z0-9+/=]{20,})`, "whsec_"),                                          // Stripe webhook secrets
	newSecretPattern(tokenStartAfterBackslash+`(eyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,})`, "eyJ"),         // JWTs
	newFoldSecretPattern(`(?i)(aws_?secret_?access_?key["']?[ \t]*[=:][ \t]*["']?)([A-Za-z0-9/+]{40,}=*)`, "secret"),            // AWS secret access keys
	newFoldSecretPattern(`(?i)((?:password|passwd|passphrase)[=:][ \t]*)("(?:[^"\\\n]|\\.)*"|'(?:[^'\\\n]|\\.)*'|\S+)`, "pass"), // password= values on the same line, any length
	newFoldSecretPattern(`(?i)((?:password|passwd|passphrase)[=:][ \t]*\r?\n\s*)(\S{8,})`, "pass"),                              // password: then a value on a later line
	newSecretPattern(`\$(?:apr1|2[aby]|5|6)\$[./A-Za-z0-9$]{8,}`, "$"),                                                          // htpasswd/crypt hashes (basicAuth users)
}, providerTokenPatterns...)

// envSecretAssignmentPattern matches env-style assignments (DB_PASS=…,
// STRIPE_API_KEY: …). Upper-case only, and only in free text: lower-case
// `secret:` / `token:` in specs usually name a Secret the reader needs.
// Bare PASS and PWD need a prefix: test runners print "PASS:" and shells
// set PWD.
var envSecretAssignmentPattern = newSecretPattern(`\b((?:(?:[A-Z0-9]+_)+(?:PASS|PWD)|(?:[A-Z0-9]+_)*(?:PASSWORD|PASSWD|SECRET|TOKEN|API_?KEY|PRIVATE_?KEY))[ \t]*[=:][ \t]*)("(?:[^"\\\n]|\\.)*"|'(?:[^'\\\n]|\\.)*'|\S+)`,
	"PASS", "PWD", "SECRET", "TOKEN", "KEY")

// GitLab tokens (personal, deploy, runner, pipeline trigger, CI job, feed,
// feature flag, incoming mail, SCIM, OAuth application, Kubernetes agent),
// with the routing suffix of routable ones (glpat-….01.0j0abc).
// Lower case and digits in three or more
// '-'-separated parts, perhaps with DNS labels after, are a Kubernetes name
// (glrt-runner-manager-production.default.svc.cluster.local); a random
// 20-character token is that by about 1 in 170,000, a longer one less.
var gitlabTokenPattern = func() secretPattern {
	p := newSecretPattern(tokenStartAfterBackslash+`(gl(?:(?:pat|dt|rt|ptt|cbt|ft|ffct|imt|soat)-[A-Za-z0-9_-]{20,}|agent-[A-Za-z0-9_-]{50,}|oas-[A-Za-z0-9_-]{64,})(?:\.[A-Za-z0-9_-]+)*)`,
		"glpat-", "gldt-", "glrt-", "glptt-", "glcbt-", "glft-", "glffct-", "glimt-", "glsoat-", "gloas-", "glagent-")
	p.allow = []*regexp.Regexp{regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+){2,}(?:\.[a-z0-9]+(?:-[a-z0-9]+)*)*$`)}
	return p
}()

// azureAccountKeyPattern matches Azure connection-string keys
// (AccountKey=…;, SharedAccessKey=…;). The value runs to the next
// delimiter and must be base64 as a whole, so the front of a file path
// (AccountKey=/var/run/secrets/azure/storage.key) is not taken for a key.
var azureAccountKeyPattern = secretPattern{
	re:           regexp.MustCompile(`(?i)(?:^|[^\w\\]|\w\b|(?-i:\\[nrt]|\\u00(?:26|3[ceCE])|(?:\x1b|\\u001[bB])\[[0-9;:]*m))((?:AccountKey|SharedAccessKey)=)([^\s\v\x{85}\p{Z};&|:*,"'}\[\]()><\\\x60\x1b]{20,})`),
	foldLiterals: []string{"accountkey=", "sharedaccesskey="},
	value:        regexp.MustCompile(`^[A-Za-z0-9+/]{20,}={0,2}$`),
}

// keyValueSecretPattern matches key=value credentials in any case, for a
// fixed list of credential names: SECRET_KEY=, secret_access_key=,
// ?api_key=, client_secret=, session_token=, accessToken=, --token=, and
// sig= or X-Amz-Signature= in a query string. Not any name ending in token
// or secret: those also name Secret references (tls.secret=app-tls), error
// codes and pagination cursors (next-page-token=, sa.token=).
//
// Only key=value with the value right after '=': key: value and JSON keys
// are prose-prone and are left to the other rules. The value is at least 8
// characters (token=none is a setting) and ends at whitespace, a quote or
// backtick, &, |, :, a comma, a semicolon, a closing bracket, a backslash or
// a terminal escape, so a JSON string, a query string, the fields of a
// delimited line, a Markdown code span or a log color around it survives.
// It cannot start with '$', '{' or '[' (a variable reference, a JSON array
// or map), except in text that arrives with part of a value masked
// (api_key=v1.[REDACTED]_rest): the rest goes too. Go's JSON encoding writes &
// as \u0026 and a line break as \n, so a name may follow either.
var keyValueSecretPattern = secretPattern{
	re: regexp.MustCompile(`(?i)(` +
		`(?:^|[^\w\\]|\w\b|(?-i:\\u00(?:26|3[ceCE])|\\[nrt]|(?:\x1b|\\u001[bB])\[[0-9;:]*m))(?:[a-z0-9]+[_.-])*(?:secret[_-]key|secret[_-]?access[_-]?key|api[_-]?key|private[_-]?key|access[_-]?key|client[_-]?secret|(?:access|session|auth|api|bearer|refresh|id|csrf|xsrf|security)[_-]?token)=` +
		`|(?:^|[^a-z0-9_.\-\\]|(?-i:\\u00(?:26|3[ceCE])|\\[nrt]|(?:\x1b|\\u001[bB])\[[0-9;:]*m))(?:--?)?token=` +
		`|(?:[?&]|(?-i:\\u0026))(?:[a-z0-9]+[_.-])*(?:signature|sig)=` +
		`)([^\s\v\x{85}\p{Z}&|:"',;}\[\]\\\x60\x1b<]*(?-i:\[REDACTED\])(?:(?-i:\[REDACTED\])|[^\s\v\x{85}\p{Z}&|:"',;}\[\]\\\x60\x1b<])*|[^\s\v\x{85}\p{Z}&|:"',;}\[\]\\\x60\x1b<={$][^\s\v\x{85}\p{Z}&|:"',;}\[\]\\\x60\x1b<]{7,})`),
	// Every name ends in one of these.
	foldLiterals: []string{"key=", "secret=", "token=", "sig=", "signature="},
	keyValue:     true,
}

// sourceNamePattern matches a value that names where a credential comes
// from instead of holding it: an env var name (STRIPE_API_KEY_VAR; the
// underscore tells it from an upper-case hex key) or a file path
// (--from-file=private_key=/etc/tls/tls.key, ~/.ssh/id_rsa, /etc/tls/,
// ~deploy/.ssh/id_rsa, /etc/letsencrypt/live/$DOMAIN/privkey.pem).
// isSourceName tells a path from a key with slashes in it: a path is in
// lower case, rooted and holding a '.', '_' or '-', or ends in a file
// extension (certs/Client.key); base64 mixes cases and holds no '.', '_'
// or '-'.
var sourceNamePattern = regexp.MustCompile(`^(?:[A-Z][A-Z0-9]*(?:_+[A-Z0-9]+)+|(?:(?:\.{0,2}|~[a-z0-9_.-]*)/+)?(?:[\p{L}\p{M}\p{N}._+@$-]+/+)+[\p{L}\p{M}\p{N}._+@$-]*|(?:\.{0,2}|~[a-z0-9_.-]*)?/+[\p{L}\p{M}\p{N}._+@$-]+/*)$`)

func isSourceName(v string) bool {
	if !sourceNamePattern.MatchString(v) {
		return false
	}
	// An env var name, or a path: one in lower case (base64 mixes in upper
	// case), or a rooted one holding a character base64 never does.
	return !strings.Contains(v, "/") || strings.ToLower(v) == v ||
		strings.ContainsAny(v[:1], "./~") && strings.ContainsAny(v, "._-") ||
		fileExtensionPattern.MatchString(v)
}

var fileExtensionPattern = regexp.MustCompile(`/[^/]*[^/.]\.[a-z0-9]{1,5}$`)

var evidenceRefPattern = regexp.MustCompile(`ev_[a-z2-7]{26,128}_[a-z2-7]{26,128}`)

var basicAuthHeaderPattern = newFoldSecretPattern(`(?i)(\b(?:proxy-)?authorization["'\]]?[ \t]*[:=][ \t]*\[?[ \t]*["']?[ \t]*basic[ \t]+)[A-Za-z0-9+/_-]+={0,2}`, "authorization")
var credentialURLPattern = newSecretPattern(`(?i)\b([a-z][a-z0-9+.-]*)://([^:/@\s]*:)[^/\s?#]+@([A-Za-z0-9._~:%\[\]-]*)`, "://")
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

// span is the [start, end) part of a text a pattern redacts. keyed: text
// the reader needs (a key name, a URL) comes right before it, so a base64
// run reaching across its start is cut there.
type span struct {
	start, end int
	keyed      bool
}

// redactSpans replaces spans of text with [REDACTED], overlapping and
// touching ones with a single marker.
func redactSpans(text string, spans []span) string {
	if len(spans) == 0 {
		return text
	}
	slices.SortFunc(spans, func(a, b span) int { return a.start - b.start })
	var b strings.Builder
	b.Grow(len(text))
	last := 0
	for i := 0; i < len(spans); {
		start, end := spans[i].start, spans[i].end
		for i++; i < len(spans) && spans[i].start <= end; i++ {
			end = max(end, spans[i].end)
		}
		b.WriteString(text[last:start])
		b.WriteString("[REDACTED]")
		last = end
	}
	b.WriteString(text[last:])
	return b.String()
}

func applyPatterns(text string, patterns []secretPattern) string {
	return redactSpans(text, secretSpans(text, patterns, true))
}

// secretSpans returns what credentialURLPattern, basicAuthHeaderPattern and
// patterns redact in text. Every pattern matches the text as it came, never
// another's output, so their order does not matter and one that takes part
// of a secret (a provider's token shape inside a longer key) cannot hide
// the rest of it from another. With skipAbsent, it skips patterns the
// text cannot match, by their literals and bare, which changes nothing but
// the cost.
func secretSpans(text string, patterns []secretPattern, skipAbsent bool) []span {
	set := literalSetFor(patterns)
	var found literalBits
	if skipAbsent {
		found = set.find(text)
	}
	// Go's case folding maps two non-ASCII runes to ASCII letters, the
	// Kelvin sign to k and the long s to s; text holding either runs every
	// case-insensitive pattern.
	foldAll := strings.Contains(text, "\u212a") || strings.Contains(text, "\u017f")
	// present(i) reports whether the text holds a literal of pattern i of
	// credentialURLPattern, basicAuthHeaderPattern, patterns...
	present := func(i int) bool {
		if !skipAbsent {
			return true
		}
		m := &set.masks[i]
		if found.any(m.exact) || found.any(m.fold) || m.fold != (literalBits{}) && foldAll {
			return true
		}
		for _, l := range m.short {
			if strings.Contains(text, l) {
				return true
			}
		}
		return false
	}

	var spans []span
	// Values of key=value credentials that read as a path or a name.
	var names []span
	if present(0) {
		for _, l := range findAllSubmatches(credentialURLPattern.re, text) {
			scheme, host := strings.ToLower(text[l[2]:l[3]]), text[l[6]:l[7]]
			if (scheme == "docker" || scheme == "docker-pullable" || scheme == "oci") && sha256DigestPattern.MatchString(host) {
				continue
			}
			// The password, between "user:" and "@host".
			spans = append(spans, span{l[5], l[6] - 1, true})
		}
	}
	if present(1) {
		for _, l := range findAllSubmatches(basicAuthHeaderPattern.re, text) {
			spans = append(spans, span{l[3], l[1], true})
		}
	}
	for i := range patterns {
		if !present(i + 2) {
			continue
		}
		p := &patterns[i]
		if skipAbsent && p.bare != nil && !p.bare.MatchString(text) {
			continue
		}
		for _, l := range findAllSubmatches(p.re, text) {
			s, ok := p.secret(text, l)
			switch {
			case !ok:
			case p.keyValue && isSourceName(text[s.start:s.end]):
				names = append(names, s)
			default:
				spans = append(spans, s)
			}
		}
	}
	if len(names) == 0 || len(spans) == 0 {
		return spans
	}
	// One with a secret in it is no path (access_token=ab12/sk-…).
	starts := make([]int, len(spans))
	for i, s := range spans {
		starts[i] = s.start
	}
	slices.Sort(starts)
	for _, n := range names {
		if i, _ := slices.BinarySearch(starts, n.start); i < len(starts) && starts[i] < n.end {
			spans = append(spans, n)
		}
	}
	return spans
}

// secret returns the part of a match to redact, its last group or, without
// groups, all of it; not ok when the match holds no credential. loc is the
// match's submatch offsets in text.
func (p *secretPattern) secret(text string, loc []int) (span, bool) {
	n := p.re.NumSubexp()
	start, end := loc[2*n], loc[2*n+1]
	s := span{start, end, n > 1}
	if n == 0 {
		return s, true
	}
	v, after := text[start:end], text[end:]
	if p.value != nil {
		// A sentence may end right after the value.
		v = strings.TrimRight(v, ".?!")
		// A mount path (AccountKey=/var/run/secrets/azure/key) is base64's
		// alphabet too.
		if !p.value.MatchString(v) || isSourceName(v) {
			return s, false
		}
	}
	if p.keyValue {
		// Before '&', the next query or form parameter, a value ends no
		// sentence or bracket: its marks are its own.
		if !strings.HasPrefix(after, "&") && !strings.HasPrefix(after, `\u0026`) {
			v = trimClosingPunctuation(v)
		}
		// Punctuation alone (api_key=????????) is no value.
		if v == "" || isTemplate(v) || statusWords[strings.ToLower(v)] {
			return s, false
		}
	}
	if p.wholeToken && after != "" && isTokenByte(after[0]) {
		return s, false
	}
	for _, a := range p.allow {
		if a.MatchString(v) {
			return s, false
		}
	}
	// Booleans are settings (allowEmptyPassword=false), not values.
	if strings.EqualFold(v, "true") || strings.EqualFold(v, "false") {
		return s, false
	}
	s.end = start + len(v)
	return s, true
}

// isTokenByte reports whether c is an ASCII letter or digit, '_' or '-'.
func isTokenByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-'
}

// isTemplate reports whether a value holds a substitution still to be
// made, which a credential never does: /etc/live/${DOMAIN}/privkey.pem.
func isTemplate(v string) bool {
	return strings.Contains(v, "${") || strings.Contains(v, "$(") || strings.Contains(v, "{{")
}

// statusWords are what a key=value credential setting says about the
// credential rather than holds: auth failed (token=expired).
var statusWords = map[string]bool{
	"expired": true, "invalid": true, "missing": true, "empty": true, "none": true,
	"null": true, "nil": true, "unset": true, "revoked": true, "disabled": true,
	"enabled": true, "required": true, "redacted": true, "unknown": true,
	"undefined": true, "denied": true, "rejected": true, "malformed": true,
}

// trimClosingPunctuation drops the marks that may end a sentence, a
// bracket or Markdown emphasis after a key=value value, so they stay
// outside the redaction: "(token=…).", "[logs](https://h/?sig=…)",
// "<https://h/?api_key=…>", "**token=…**". A ')' stays when it closes a
// '(' in the value. A value's own last character among them stays visible too.
func trimClosingPunctuation(v string) string {
	// A ')' closes one the value opened while there are as many '('.
	excess := strings.Count(v, ")") - strings.Count(v, "(")
	for v != "" {
		switch c := v[len(v)-1]; {
		case c == ')' && excess <= 0:
			return v
		case c == ')':
			excess--
			v = v[:len(v)-1]
		case strings.IndexByte(".?!*>", c) >= 0:
			v = v[:len(v)-1]
		default:
			return v
		}
	}
	return v
}

// findAllSubmatches is re.FindAllStringSubmatchIndex. Most text matches
// nothing, and finding no match is cheaper without submatches to track.
func findAllSubmatches(re *regexp.Regexp, s string) [][]int {
	if !re.MatchString(s) {
		return nil
	}
	return re.FindAllStringSubmatchIndex(s, -1)
}

// literalSet finds, in one pass over a text, which literals of a list of
// patterns it holds. Checking each literal with strings.Contains took a
// pass per literal, which with every provider's cost more than the
// patterns that then ran.
type literalSet struct {
	lits  []string // lower case when fold
	fold  []bool
	byKey map[uint16][]int // first two bytes, ASCII lower case: literal ids
	keys  [1 << 10]uint64  // bit k set: byKey has k
	masks []literalMasks   // per pattern
}

// literalBits is a set of literal ids.
type literalBits [4]uint64

func (b *literalBits) add(id int)            { b[id>>6] |= 1 << (id & 63) }
func (b literalBits) any(m literalBits) bool { return b[0]&m[0]|b[1]&m[1]|b[2]&m[2]|b[3]&m[3] != 0 }

type literalMasks struct {
	exact, fold literalBits
	// short holds one-byte literals, checked with strings.Contains.
	short []string
}

type literalSetKey struct {
	first *secretPattern
	n     int
}

var literalSets sync.Map // literalSetKey: *literalSet

// literalSetFor is the literalSet of credentialURLPattern,
// basicAuthHeaderPattern and patterns, built once per list.
func literalSetFor(patterns []secretPattern) *literalSet {
	key := literalSetKey{n: len(patterns)}
	if len(patterns) > 0 {
		key.first = &patterns[0]
	}
	if s, ok := literalSets.Load(key); ok {
		return s.(*literalSet)
	}
	all := append([]secretPattern{credentialURLPattern, basicAuthHeaderPattern}, patterns...)
	s := &literalSet{byKey: map[uint16][]int{}}
	ids := map[string]int{}
	id := func(lit string, fold bool) int {
		k := lit
		if fold {
			k = "\x00" + lit
		}
		if i, ok := ids[k]; ok {
			return i
		}
		i := len(s.lits)
		if i >= len(literalBits{})*64 {
			panic("redact: too many pattern literals")
		}
		for j := 0; j < len(lit); j++ {
			if lit[j] >= 0x80 || fold && lit[j] != lowerASCII(lit[j]) {
				panic("redact: literal " + lit + " is not ASCII, or a fold literal not lower case")
			}
		}
		ids[k] = i
		s.lits = append(s.lits, lit)
		s.fold = append(s.fold, fold)
		key := uint16(lowerASCII(lit[0]))<<8 | uint16(lowerASCII(lit[1]))
		s.byKey[key] = append(s.byKey[key], i)
		s.keys[key>>6] |= 1 << (key & 63)
		return i
	}
	for _, p := range all {
		var m literalMasks
		for _, l := range p.literals {
			if len(l) < 2 {
				m.short = append(m.short, l)
			} else {
				m.exact.add(id(l, false))
			}
		}
		for _, l := range p.foldLiterals {
			if len(l) < 2 {
				panic("redact: fold literal " + l + " is shorter than two bytes")
			}
			m.fold.add(id(l, true))
		}
		s.masks = append(s.masks, m)
	}
	actual, _ := literalSets.LoadOrStore(key, s)
	return actual.(*literalSet)
}

// find returns the ids of the literals text holds: case-sensitive ones
// as they are, the others in any ASCII case.
func (s *literalSet) find(text string) literalBits {
	var found literalBits
	for i := 0; i+1 < len(text); i++ {
		key := uint16(lowerASCII(text[i]))<<8 | uint16(lowerASCII(text[i+1]))
		if s.keys[key>>6]&(1<<(key&63)) == 0 {
			continue
		}
		for _, id := range s.byKey[key] {
			lit := s.lits[id]
			if len(text)-i < len(lit) {
				continue
			}
			w := text[i : i+len(lit)]
			if s.fold[id] && equalFoldASCII(w, lit) || !s.fold[id] && w == lit {
				found.add(id)
			}
		}
	}
	return found
}

func lowerASCII(c byte) byte {
	if 'A' <= c && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

// equalFoldASCII reports whether w is lower, a lower-case ASCII string,
// in any ASCII case.
func equalFoldASCII(w, lower string) bool {
	for i := 0; i < len(w); i++ {
		if lowerASCII(w[i]) != lower[i] {
			return false
		}
	}
	return true
}

// RedactSecrets replaces common secret patterns in text with [REDACTED].
// This is defense-in-depth — it catches obvious patterns but won't catch everything.
func RedactSecrets(text string) string {
	if text == "" {
		return text
	}
	spans := secretSpans(text, freeTextSecretPatterns, true)
	return redactSpans(text, append(spans, base64Spans(text, spans, nil)...))
}

// RedactKnownSecrets is RedactSecrets without the base64 catch-all, for
// text people read, such as a log viewer. It redacts secrets with a known
// shape (provider tokens, JWTs, private keys, credentials in URLs,
// password= and env-style assignments) and leaves other long runs of
// base64 characters (letters, digits, '+', '/' and '='): in logs those are
// mostly URL and file paths, hashes and IDs, which the catch-all would
// hide. A secret with no known shape stays.
//
// Shapes that span lines, a private key's body and a password printed on
// the line after its label, are caught only when those lines are passed
// together. Of such a password, only the first word is taken, and only
// when it has 8 or more characters. Called one line at a time, it redacts a private key's BEGIN
// line but not its body lines. Neither does RedactSecrets reliably: its
// catch-all only takes body lines of 50 or more characters.
func RedactKnownSecrets(text string) string {
	if text == "" {
		return text
	}
	return applyPatterns(text, freeTextSecretPatterns)
}

// RedactProse is RedactSecrets for model-written text. Evidence refs
// (ev_<id>_<id>) are long enough to look like base64 secrets, and the
// model cites them, so the base64 rule skips them; nothing else is exempt.
func RedactProse(text string) string {
	if text == "" {
		return text
	}
	spans := secretSpans(text, freeTextSecretPatterns, true)
	return redactSpans(text, append(spans, base64Spans(text, spans, evidenceRefPattern.FindAllStringIndex(text, -1))...))
}

var freeTextSecretPatterns = append(append([]secretPattern{}, highConfidenceSecretPatterns...), envSecretAssignmentPattern, keyValueSecretPattern)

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

// base64Spans returns the base64-looking runs of text to redact: not those
// inside a keep span, nor digests. A run that reaches across the start of a
// keyed span of found holds the key's name or URL too
// (hooks.slack.com/services/…), so it is cut there and each part must be
// long enough on its own. One that starts inside a JSON escape (the n of
// \n) leaves it, as its '\' stays.
func base64Spans(text string, found []span, keep [][]int) []span {
	runs := base64Runs(text)
	if len(runs) == 0 {
		return nil
	}
	var keyed []int
	for _, f := range found {
		if f.keyed {
			keyed = append(keyed, f.start)
		}
	}
	slices.Sort(keyed)
	var spans []span
	for _, run := range runs {
		value := text[run[0]:run[1]]
		prefix := text[max(0, run[0]-12):run[0]]
		preserve := sha256DigestPattern.MatchString("sha256:"+value) &&
			sha256DigestPrefixPattern.MatchString(prefix)
		if strings.HasPrefix(value, "//") && sha256DigestPattern.MatchString("sha256:"+value[2:]) &&
			containerIDSchemePrefixPattern.MatchString(prefix) {
			preserve = true
		}
		for _, k := range keep {
			if run[0] >= k[0] && run[1] <= k[1] {
				preserve = true
			}
		}
		if preserve {
			continue
		}
		start, escaped := run[0], jsonEscapeLen(text, run[0])
		for len(keyed) > 0 && keyed[0] < run[1] {
			if keyed[0] > start {
				if keyed[0]-start >= minBase64SecretLen {
					spans = append(spans, span{start: start + escaped, end: keyed[0]})
				}
				start, escaped = keyed[0], 0
			}
			keyed = keyed[1:]
		}
		if run[1]-start >= minBase64SecretLen {
			spans = append(spans, span{start: start + escaped, end: run[1]})
		}
	}
	return spans
}

var jsonUnicodeEscape = regexp.MustCompile(`^u[0-9a-fA-F]{4}$`)

// jsonEscapeLen returns how many bytes at i complete a JSON escape begun by
// the '\' before it: 1 for \n, 5 for \u0026. An even number of '\' is
// escaped backslashes.
func jsonEscapeLen(text string, i int) int {
	slashes := 0
	for slashes < i && text[i-1-slashes] == '\\' {
		slashes++
	}
	switch {
	case slashes%2 == 0:
		return 0
	case jsonUnicodeEscape.MatchString(text[i:min(len(text), i+5)]):
		return 5
	case strings.IndexByte("bfnrt/", text[i]) >= 0:
		return 1
	}
	return 0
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
