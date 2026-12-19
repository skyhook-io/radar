package context

import (
	"regexp"
	"strings"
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
	// keyValue marks keyValueSecretPattern: a value that names where the
	// credential comes from (an env var name, a file path) stays.
	keyValue bool
	// value, when set, must match the whole value or the match is left
	// as it is.
	value *regexp.Regexp
	// allow: a value one of these matches stays.
	allow []*regexp.Regexp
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
var highConfidenceSecretPatterns = []secretPattern{
	// PEM private keys through their END line, or, when truncated, through
	// the base64 lines that follow. First, so no token rule marks up a key
	// body before it is matched whole. The body class excludes quotes so a
	// key inside a JSON string never swallows the next field, and a
	// truncated body continues only on a new line, so prose naming the
	// header survives. Certificates are public and stay.
	newSecretPattern(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----(?:[A-Za-z0-9+/=\s\\:,-]*?-----END [A-Z0-9 ]*PRIVATE KEY-----|(?:(?:[ \t]*(?:\r?\n|\\[nr]))+[ \t]*[A-Za-z0-9+/=]{16,})*)`, "PRIVATE KEY-----"),
	newSecretPattern(tokenStartAfterBackslash+`(sk-ant-[A-Za-z0-9_-]{20,})`, "sk-ant-"),                // Anthropic API keys
	newSecretPattern(tokenStartAfterBackslash+`(sk-(?:proj|svcacct|admin)-[A-Za-z0-9_-]{20,})`, "sk-"), // OpenAI project/service/admin keys
	newSecretPattern(`sk-[A-Za-z0-9]{20,}`, "sk-"),                                                     // OpenAI API keys
	newSecretPattern(`ghp_[A-Za-z0-9]{36,}`, "ghp_"),                                                   // GitHub personal access tokens
	newSecretPattern(`gho_[A-Za-z0-9]{36,}`, "gho_"),                                                   // GitHub OAuth tokens
	newSecretPattern(`ghs_[A-Za-z0-9]{36,}`, "ghs_"),                                                   // GitHub App installation tokens
	newSecretPattern(`ghu_[A-Za-z0-9]{36,}`, "ghu_"),                                                   // GitHub user-to-server tokens
	newSecretPattern(`ghr_[A-Za-z0-9]{36,}`, "ghr_"),                                                   // GitHub refresh tokens
	newSecretPattern(`github_pat_[A-Za-z0-9_]{22,}`, "github_pat_"),                                    // GitHub fine-grained PATs
	gitlabTokenPattern, // GitLab personal, deploy, runner and pipeline-trigger tokens, with a routable suffix
	newSecretPattern(tokenStartAfterBackslash+`(AIza[0-9A-Za-z_-]{35})`, "AIza"),                   // Google API keys
	newSecretPattern(tokenStartAfterBackslash+`(SG\.[A-Za-z0-9_-]{22}\.[A-Za-z0-9_-]{43})`, "SG."), // SendGrid API keys
	newSecretPattern(tokenStart+`(npm_[A-Za-z0-9]{36})`, "npm_"),                                   // npm access tokens
	azureAccountKeyPattern, // Azure connection-string keys
	newSecretPattern(`(?:AKIA|ASIA)[A-Z0-9]{16}`, "AKIA", "ASIA"), // AWS access key IDs
	newFoldSecretPattern(`(?i)bearer\s+(?:[A-Za-z0-9\-._~+/]*\[REDACTED\](?:\[REDACTED\]|[A-Za-z0-9\-._~+/=])*|[A-Za-z0-9\-._~+/]{20,}[A-Za-z0-9\-._~+/=]*)`, "bearer"), // Bearer tokens
	newSecretPattern(tokenStartAfterBackslash+`(xox[abposr]-[A-Za-z0-9-]{10,})`, "xox"),                                                                                 // Slack tokens
	newSecretPattern(tokenStartAfterBackslash+`(xapp-[A-Za-z0-9-]{10,})`, "xapp-"),                                                                                      // Slack app-level tokens
	newSecretPattern(`(hooks\.slack\.com/services/)([A-Za-z0-9/_-]+)`, "hooks.slack.com/services/"),                                                                     // Slack incoming webhooks
	newSecretPattern(tokenStartAfterBackslash+`(sk_(?:live|test)_[A-Za-z0-9]{16,})`, "sk_live_", "sk_test_"),                                                            // Stripe secret/restricted keys
	newSecretPattern(tokenStart+`(rk_(?:live|test)_[A-Za-z0-9]{16,})`, "rk_live_", "rk_test_"),
	newSecretPattern(tokenStartAfterBackslash+`(whsec_[A-Za-z0-9+/=]{20,})`, "whsec_"),                                          // Stripe webhook secrets
	newSecretPattern(tokenStartAfterBackslash+`(eyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,})`, "eyJ"),         // JWTs
	newFoldSecretPattern(`(?i)(aws_?secret_?access_?key["']?[ \t]*[=:][ \t]*["']?)([A-Za-z0-9/+]{40,}=*)`, "secret"),            // AWS secret access keys
	newFoldSecretPattern(`(?i)((?:password|passwd|passphrase)[=:][ \t]*)("(?:[^"\\\n]|\\.)*"|'(?:[^'\\\n]|\\.)*'|\S+)`, "pass"), // password= values on the same line, any length
	newFoldSecretPattern(`(?i)((?:password|passwd|passphrase)[=:][ \t]*\r?\n\s*)(\S{8,})`, "pass"),                              // password: then a value on a later line
	newSecretPattern(`\$(?:apr1|2[aby]|5|6)\$[./A-Za-z0-9$]{8,}`, "$"),                                                          // htpasswd/crypt hashes (basicAuth users)
}

// envSecretAssignmentPattern matches env-style assignments (DB_PASS=…,
// STRIPE_API_KEY: …). Upper-case only, and only in free text: lower-case
// `secret:` / `token:` in specs usually name a Secret the reader needs.
// Bare PASS and PWD need a prefix: test runners print "PASS:" and shells
// set PWD.
var envSecretAssignmentPattern = newSecretPattern(`\b((?:(?:[A-Z0-9]+_)+(?:PASS|PWD)|(?:[A-Z0-9]+_)*(?:PASSWORD|PASSWD|SECRET|TOKEN|API_?KEY|PRIVATE_?KEY))[ \t]*[=:][ \t]*)("(?:[^"\\\n]|\\.)*"|'(?:[^'\\\n]|\\.)*'|\S+)`,
	"PASS", "PWD", "SECRET", "TOKEN", "KEY")

// GitLab tokens, with the routing suffix of routable ones
// (glpat-….01.0j0abc). Lower case and digits in three or more
// '-'-separated parts, perhaps with DNS labels after, are a Kubernetes name
// (glrt-runner-manager-production.default.svc.cluster.local); a random
// 20-character token is that by about 1 in 170,000, a longer one less.
var gitlabTokenPattern = func() secretPattern {
	p := newSecretPattern(tokenStartAfterBackslash+`(gl(?:pat|dt|rt|ptt)-[A-Za-z0-9_-]{20,}(?:\.[A-Za-z0-9_-]+)*)`, "glpat-", "gldt-", "glrt-", "glptt-")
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
// or map), except where an earlier rule redacted only the start of the
// value (api_key=sk-…_rest), whose rest is redacted with it. Go's JSON encoding writes & as \u0026 and a line break as \n,
// so a name may follow either.
var keyValueSecretPattern = secretPattern{
	re: regexp.MustCompile(`(?i)(` +
		`(?:^|[^\w\\]|\w\b|(?-i:\\u00(?:26|3[ceCE])|\\[nrt]|(?:\x1b|\\u001[bB])\[[0-9;:]*m))(?:[a-z0-9]+[_.-])*(?:secret[_-]key|secret[_-]?access[_-]?key|api[_-]?key|private[_-]?key|access[_-]?key|client[_-]?secret|(?:access|session|auth|api|bearer|refresh|id|csrf|xsrf|security)[_-]?token)=` +
		`|(?:^|[^a-z0-9_.\-\\]|(?-i:\\u00(?:26|3[ceCE])|\\[nrt]|(?:\x1b|\\u001[bB])\[[0-9;:]*m))(?:--?)?token=` +
		`|(?:[?&]|(?-i:\\u0026))(?:[a-z0-9]+[_.-])*(?:signature|sig)=` +
		`)((?-i:\[REDACTED\])[^\s\v\x{85}\p{Z}&|:"',;}\[\]\\\x60\x1b<]+|[^\s\v\x{85}\p{Z}&|:"',;}\[\]\\\x60\x1b<={$][^\s\v\x{85}\p{Z}&|:"',;}\[\]\\\x60\x1b<]{7,})`),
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
var bearerSchemePrefix = regexp.MustCompile(`(?i)^bearer\s+`)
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

func applyPatterns(text string, patterns []secretPattern) string {
	return applyPatternsChecked(text, patterns, true)
}

// applyPatternsChecked applies credentialURLPattern, basicAuthHeaderPattern
// and patterns in order. With skipAbsent, a pattern whose literals the text
// lacks is not run; the output is the same either way (tests compare both).
// Literals are checked against the original text: a replacement inserts
// only "[REDACTED]", which holds no literal and, being bracketed, cannot
// join its neighbours into one.
func applyPatternsChecked(text string, patterns []secretPattern, skipAbsent bool) string {
	var lower string
	lowered := false
	// Go's case folding maps a few non-ASCII runes to ASCII letters (the
	// Kelvin sign to k, the long s to s), which strings.ToLower does not
	// always do, so case-insensitive literals are checked on ASCII text only.
	ascii := isASCII(text)
	present := func(p secretPattern) bool {
		if !skipAbsent {
			return true
		}
		for _, l := range p.literals {
			if strings.Contains(text, l) {
				return true
			}
		}
		if len(p.foldLiterals) == 0 {
			return false
		}
		if !ascii {
			return true
		}
		if !lowered {
			lower = strings.ToLower(text)
			lowered = true
		}
		for _, l := range p.foldLiterals {
			if strings.Contains(lower, l) {
				return true
			}
		}
		return false
	}

	result := text
	if present(credentialURLPattern) {
		re := credentialURLPattern.re
		result = replaceAllSubmatchFunc(re, result, func(match string, loc []int, _ string) string {
			parts := make([]string, 4)
			for i := range parts {
				parts[i] = match[loc[2*i]:loc[2*i+1]]
			}
			scheme := strings.ToLower(parts[1])
			if (scheme == "docker" || scheme == "docker-pullable" || scheme == "oci") && sha256DigestPattern.MatchString(parts[3]) {
				return match
			}
			return parts[1] + "://" + parts[2] + "[REDACTED]@" + parts[3]
		})
	}
	if present(basicAuthHeaderPattern) {
		result = basicAuthHeaderPattern.re.ReplaceAllString(result, "${1}[REDACTED]")
	}
	for _, p := range patterns {
		if !present(p) {
			continue
		}
		pattern := p.re
		result = replaceAllSubmatchFunc(pattern, result, func(match string, loc []int, after string) string {
			if loc := bearerSchemePrefix.FindStringIndex(match); loc != nil {
				return match[:loc[1]] + "[REDACTED]"
			}
			if n := pattern.NumSubexp(); n > 0 {
				// Booleans are settings (allowEmptyPassword=false), not values.
				v := match[loc[2*n]:loc[2*n+1]]
				end := loc[2*n+1]
				if p.value != nil {
					// A sentence may end right after the value.
					v = strings.TrimRight(v, ".?!")
					end = loc[2*n] + len(v)
					// A mount path (AccountKey=/var/run/secrets/azure/key)
					// is base64's alphabet too.
					if !p.value.MatchString(v) || isSourceName(v) {
						return match
					}
				}
				if p.keyValue {
					// The value ends where a secret another rule already
					// redacted starts (token=abcd1234/[REDACTED]).
					if strings.HasPrefix(after, "[REDACTED") {
						v = strings.TrimRight(v, "/")
					}
					// Before '&', the next query or form parameter, a value
					// ends no sentence or bracket: its marks are its own.
					if !strings.HasPrefix(after, "&") && !strings.HasPrefix(after, `\u0026`) {
						v = trimClosingPunctuation(v)
					}
					// Punctuation alone (api_key=????????) is no value.
					if v == "" {
						return match
					}
					end = loc[2*n] + len(v)
				}
				for _, a := range p.allow {
					if a.MatchString(v) {
						return match
					}
				}
				if strings.EqualFold(v, "true") || strings.EqualFold(v, "false") ||
					p.keyValue && (isSourceName(v) || isTemplate(v) || statusWords[strings.ToLower(v)]) {
					return match
				}
				return match[:loc[2*n]] + "[REDACTED]" + match[end:]
			}
			return "[REDACTED]"
		})
	}
	return result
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

// replaceAllSubmatchFunc is regexp's ReplaceAllStringFunc, passing fn each
// match's submatch offsets (relative to the match). Matching the match
// again on its own can fail: a \b before it saw the character it now
// lacks.
func replaceAllSubmatchFunc(re *regexp.Regexp, s string, fn func(match string, loc []int, after string) string) string {
	// Most text matches nothing, and finding no match is cheaper without
	// submatches to track.
	if !re.MatchString(s) {
		return s
	}
	locs := re.FindAllStringSubmatchIndex(s, -1)
	var b strings.Builder
	b.Grow(len(s))
	last := 0
	for _, l := range locs {
		start := l[0]
		for i := range l {
			if l[i] >= 0 {
				l[i] -= start
			}
		}
		b.WriteString(s[last:start])
		b.WriteString(fn(s[start:start+l[1]], l, s[start+l[1]:]))
		last = start + l[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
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
	return redactBase64Secrets(RedactKnownSecrets(text), nil)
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
	text = applyPatterns(text, freeTextSecretPatterns)
	return redactBase64Secrets(text, evidenceRefPattern.FindAllStringIndex(text, -1))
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
