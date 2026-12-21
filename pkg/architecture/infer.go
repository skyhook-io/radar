package architecture

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"sigs.k8s.io/yaml"

	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
)

var (
	// Matches the scheme:// prefix; scanSchemeURLs extracts full authorities safely
	// without backtracking or merging adjacent single-quoted URLs.
	reSchemePrefix = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]{1,15})://`)
	// Strict DNS hostname validator (rejects '@', commas, whitespace, leading/trailing hyphens).
	reStrictDNSName = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)*$`)
	// Matches bare host:port like "redis-cart:6379" or "productcatalogservice:3550".
	reHostPort = regexp.MustCompile(`(?i)(?:^|[\s,;="'])([a-z0-9][a-z0-9.-]*[a-z0-9]):(\d{2,5})(?:$|[\s,;/?"'])`)
	// Matches explicit cluster DNS names without scheme/port in mounted ConfigMaps (e.g. foo.ns.svc or pod-0.svc.ns.svc.cluster.local).
	reClusterSvcDNS = regexp.MustCompile(`(?i)\b([a-z0-9](?:[a-z0-9.-]*[a-z0-9])?\.svc(?:\.cluster\.local)?)\b`)
	// Matches XML <host>...</host> and YAML/INI host:/server:/endpoint:/upstream:/broker: fields in mounted ConfigMaps.
	reConfigHostField = regexp.MustCompile(`(?i)(?:<host>\s*([a-z0-9][a-z0-9.-]*[a-z0-9])\s*</host>|\b(?:host|hostname|server|endpoint|upstream|broker|db_host|redis_host|postgres_host|clickhouse_host)\s*[:=]\s*["']?([a-z0-9][a-z0-9.-]*[a-z0-9])["']?)`)
	// Matches explicit long host flags in container command/args/shell scripts (e.g. --host clickhouse-timeline, --db-host=pg).
	reCLILongHostFlag = regexp.MustCompile(`(?i)(?:^|[\s;|&(])(?:--host|--db-host|--redis-host|--postgres-host|--clickhouse-host|--server)(?:=|\s+)["']?([a-z0-9][a-z0-9.-]*[a-z0-9])["']?`)
	// Matches `-h <host>` only when preceded by a known DB/network client command (never du -h / grep -h).
	reCLIDBShortHostFlag = regexp.MustCompile(`(?i)\b(?:pg_isready|psql|pg_dump|mysql|mysqldump|redis-cli|clickhouse-client|mongo|mongosh)\b[^\n;|&]*?\s-h\s+["']?([a-z0-9][a-z0-9.-]*[a-z0-9])["']?`)
	// Matches StatefulSet pod ordinal suffix (e.g. signoz-zookeeper-0).
	rePodOrdinal = regexp.MustCompile(`-\d+$`)
	// Matches XML comments <!-- ... --> for comment stripping in mounted ConfigMaps.
	reXMLComment = regexp.MustCompile(`(?s)<!--.*?-->`)
)

// isCredentialEnvName returns true if the env/ConfigMap key name likely carries
// a secret, password, token, key, or credential whose literal value must NEVER be
// parsed into External hostnames or edge evidence.
func isCredentialEnvName(name string) bool {
	if name == "" {
		return false
	}
	if aicontext.IsSensitiveEnvName(name) {
		return true
	}
	u := strings.ToUpper(name)
	for _, tok := range []string{"_PASS", "_AUTH", "_JWT", "_BEARER", "_HMAC", "_SIGNATURE", "_CERT", "_KEY"} {
		if strings.HasSuffix(u, tok) || strings.Contains(u, tok+"_") {
			return true
		}
	}
	return false
}

// hasUpperToken reports whether u contains tok as a standalone delimiter-separated token
// (splitting on '_', '.', '-', '/'). Prevents substring collisions like "REPO" matching "REPORTING".
func hasUpperToken(u, tok string) bool {
	for _, part := range strings.FieldsFunc(u, func(r rune) bool {
		return r == '_' || r == '.' || r == '-' || r == '/'
	}) {
		if part == tok {
			return true
		}
	}
	return false
}

// normalizeConfigKeyToEnvName converts dotted, hyphenated, or camelCase config keys
// (e.g. "payments.baseUrl", "spring.datasource.url", "api-endpoint") into UPPER_SNAKE_CASE
// ("PAYMENTS_BASE_URL", "SPRING_DATASOURCE_URL", "API_ENDPOINT") so env var dependency
// and blocklist heuristics apply uniformly to mounted ConfigMap keys.
func normalizeConfigKeyToEnvName(key string) string {
	var b strings.Builder
	b.Grow(len(key) + 8)
	runes := []rune(strings.TrimSpace(key))
	prevSep := true
	for i, r := range runes {
		if r == '.' || r == '-' || r == '/' || r == ':' || r == '_' || unicode.IsSpace(r) {
			if !prevSep {
				b.WriteByte('_')
				prevSep = true
			}
			continue
		}
		if unicode.IsUpper(r) && !prevSep && i > 0 {
			prev := runes[i-1]
			nextIsLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
			if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextIsLower) {
				b.WriteByte('_')
			}
		}
		b.WriteRune(unicode.ToUpper(r))
		prevSep = false
	}
	return strings.Trim(b.String(), "_")
}

// isBlockedDisplayEnvName returns true for display, CORS, redirect, or self-advertising
// variable names that must never emit inferred dependencies (in-cluster or external).
func isBlockedDisplayEnvName(name string) bool {
	u := strings.ToUpper(name)
	if hasUpperToken(u, "REPO") || strings.Contains(u, "REPOSITORY") {
		return true
	}
	blocked := []string{
		"CALLBACK", "REDIRECT", "ORIGIN", "DOCS", "SUPPORT", "FEEDBACK",
		"BRAND", "PUBLIC", "FRONTEND_URL", "WEBSITE", "HOMEPAGE", "LOGO",
		"AVATAR", "HELP", "PRIVACY", "TERMS", "RETURN_URL", "WEBHOOK_URL",
		"SELF_URL", "APP_URL", "SITE_URL", "INGRESS", "CORS", "GIT_",
		"OTEL_", "TRACES_ENDPOINT", "METRICS_ENDPOINT", "LOGS_ENDPOINT",
		"CSP_", "OG_IMAGE", "IMAGE_HOST",
	}
	for _, b := range blocked {
		if strings.Contains(u, b) {
			return true
		}
	}
	return false
}

// envNameSignalsBareHost returns true only for env vars explicitly naming a host,
// server, address, broker, or endpoint — never arbitrary keys that happen to contain
// a datastore brand word (e.g. POSTGRES_PASSWORD or REDIS_ENABLED).
func envNameSignalsBareHost(name string) bool {
	if isCredentialEnvName(name) || isBlockedDisplayEnvName(name) {
		return false
	}
	u := strings.ToUpper(name)
	suffixes := []string{
		"_HOST", "_HOSTNAME", "_SERVER", "_SERVERS", "_ADDR", "_ADDRESS",
		"_BROKER", "_BROKERS", "_ENDPOINT", "_URL", "_URI", "_DSN", "_UPSTREAM",
	}
	for _, s := range suffixes {
		if strings.HasSuffix(u, s) || u == strings.TrimPrefix(s, "_") {
			return true
		}
	}
	return false
}

// envNameSignalsDependency returns true if the env var or config key name looks like
// a runtime backend / upstream / database / OIDC / API target rather than a display URL or credential.
// Accepts both UPPER_SNAKE_CASE env vars and dotted/camelCase config keys (e.g. "payments.baseUrl").
func envNameSignalsDependency(name string) bool {
	norm := normalizeConfigKeyToEnvName(name)
	if isCredentialEnvName(name) || isCredentialEnvName(norm) || isBlockedDisplayEnvName(name) || isBlockedDisplayEnvName(norm) {
		return false
	}
	u := norm
	allowed := []string{
		"_URL", "_URI", "_DSN", "_ENDPOINT", "_HOST", "_HOSTNAME",
		"_ADDR", "_ADDRESS", "_ISSUER", "_UPSTREAM", "_BROKER", "_BROKERS",
		"_SERVERS", "_SERVER", "_API", "_BACKEND", "_TARGET", "_PEER",
		"DATABASE", "POSTGRES", "CLICKHOUSE", "REDIS", "KAFKA", "MONGO",
		"MYSQL", "RABBIT", "NATS", "ELASTIC", "OPENSEARCH", "MINIO", "S3_",
	}
	for _, a := range allowed {
		if strings.Contains(u, a) || u == strings.TrimPrefix(a, "_") {
			return true
		}
	}
	return false
}

// inferEnvDataTech maps an env var name (even when backed by a Secret!) to an
// implied datastore technology.
func inferEnvDataTech(envName string) (tech string, genericDB bool) {
	u := strings.ToUpper(envName)
	switch {
	case strings.Contains(u, "POSTGRES") || strings.Contains(u, "PGHOST") || strings.Contains(u, "PG_HOST") || strings.Contains(u, "PGDSN") || strings.Contains(u, "PG_URL"):
		return "postgres", false
	case strings.Contains(u, "CLICKHOUSE"):
		return "clickhouse", false
	case strings.Contains(u, "REDIS") || strings.Contains(u, "VALKEY"):
		return "redis", false
	case strings.Contains(u, "KAFKA") || strings.Contains(u, "REDPANDA"):
		return "kafka", false
	case strings.Contains(u, "MONGO"):
		return "mongodb", false
	case strings.Contains(u, "MYSQL") || strings.Contains(u, "MARIADB"):
		return "mysql", false
	case strings.Contains(u, "RABBIT") || strings.Contains(u, "AMQP"):
		return "rabbitmq", false
	case strings.Contains(u, "NATS"):
		return "nats", false
	case strings.Contains(u, "ELASTIC") || strings.Contains(u, "OPENSEARCH"):
		return "elasticsearch", false
	case strings.Contains(u, "MINIO"):
		return "minio", false
	case strings.Contains(u, "MEMCACHED"):
		return "memcached", false
	case strings.Contains(u, "DB_DSN") || strings.Contains(u, "DATABASE_URL") || strings.Contains(u, "DATABASE_URI") || strings.Contains(u, "DB_URL") || strings.Contains(u, "DB_HOST"):
		return "", true
	}
	return "", false
}

type hostCandidate struct {
	host      string
	port      int
	scheme    string
	envName   string
	configKey string // Structured config key inside a mounted ConfigMap (e.g. "payments.baseUrl")
	rawValue  string
}

const (
	maxConfigValueBytes          = 65536
	maxHostCandidatesPerWorkload = 32
)

type schemeURLMatch struct {
	scheme string
	auth   string
	raw    string
}

// scanSchemeURLs finds every scheme://authority span in text and returns both the
// authority matches and text with all matched spans replaced by spaces so secondary
// host:port / host= / *.svc scanners never inspect credentials inside URLs.
// It stops an authority at whitespace, '"', '<', '>', '/', '?', '#', or a closing
// single quote (followed by EOF, whitespace, ',', ']', ')', ';', or '}'), allowing
// apostrophes and commas inside URL userinfo without merging adjacent quoted URLs.
func scanSchemeURLs(text string) ([]schemeURLMatch, string) {
	locs := reSchemePrefix.FindAllStringSubmatchIndex(text, -1)
	if len(locs) == 0 {
		return nil, text
	}
	var matches []schemeURLMatch
	var stripped strings.Builder
	stripped.Grow(len(text))
	cursor := 0
	for _, loc := range locs {
		start, authStart := loc[0], loc[1]
		if start < cursor {
			continue
		}
		singleQuoted := start > 0 && text[start-1] == '\''
		doubleQuoted := start > 0 && text[start-1] == '"'
		end := authStart
		for end < len(text) {
			c := text[end]
			if c == ' ' || c == '\t' || c == '\n' || c == '\r' ||
				c == '<' || c == '>' || c == '/' || c == '?' || c == '#' {
				break
			}
			if c == '"' {
				break
			}
			if doubleQuoted && c == '\\' && end+1 < len(text) && (text[end+1] == '"' || text[end+1] == '\\') {
				end += 2
				continue
			}
			if singleQuoted && c == '\'' {
				if end+1 < len(text) && text[end+1] == '\'' {
					// YAML escaped apostrophe ('') inside a single-quoted scalar.
					end += 2
					continue
				}
				break
			}
			end++
		}
		if end > authStart {
			matches = append(matches, schemeURLMatch{
				scheme: text[loc[2]:loc[3]],
				auth:   text[authStart:end],
				raw:    text[start:end],
			})
		}
		stripped.WriteString(text[cursor:start])
		stripped.WriteByte(' ')
		cursor = end
	}
	stripped.WriteString(text[cursor:])
	return matches, stripped.String()
}

// parseSchemeAuthority extracts a validated DNS host and optional port from a URL authority
// (the substring between "://" and the first '/', '?', '#', or delimiter). It strips userinfo
// through the LAST '@' without regex backtracking so passwords containing '@' never leak into
// external hostnames, and rejects IPv6 literals, template expressions ($(VAR)), or invalid DNS names.
func parseSchemeAuthority(auth string) (string, int, bool) {
	auth = strings.TrimRight(auth, ",;.)]}'")
	if idx := strings.LastIndexByte(auth, '@'); idx >= 0 {
		auth = auth[idx+1:]
	}
	if auth == "" || strings.HasPrefix(auth, "[") {
		return "", 0, false
	}
	host := auth
	port := 0
	if colon := strings.LastIndexByte(auth, ':'); colon >= 0 {
		// Multiple colons without brackets (e.g. unbracketed IPv6) -> reject.
		if strings.IndexByte(auth, ':') != colon {
			return "", 0, false
		}
		pStr := auth[colon+1:]
		if pStr != "" {
			p, err := strconv.Atoi(pStr)
			if err != nil || p <= 0 || p > 65535 {
				return "", 0, false
			}
			port = p
		}
		host = auth[:colon]
	}
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if len(host) < 2 || !reStrictDNSName.MatchString(host) {
		return "", 0, false
	}
	return host, port, true
}

// extractHostCandidates parses URLs, host:port pairs, and bare service hostnames
// from a workload's non-secret environment variables, referenced ConfigMaps, and args.
func extractHostCandidates(w WorkloadInput, configMaps map[string]map[string]string) []hostCandidate {
	var out []hostCandidate
	seenIdx := map[string]int{}
	addWithKey := func(host string, port int, scheme, envName, configKey, raw string) {
		h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
		if h == "" || len(h) < 2 {
			return
		}
		if h == "localhost" || h == "0.0.0.0" || strings.HasPrefix(h, "127.") || h == "::1" {
			return
		}
		key := fmt.Sprintf("%s|%d|%s", h, port, envName)
		if idx, exists := seenIdx[key]; exists {
			// Upgrade configKey in place if a later structured entry signals a dependency
			// while the previously recorded one did not, without consuming another cap slot.
			if configKey != "" && (out[idx].configKey == "" || (!envNameSignalsDependency(out[idx].configKey) && envNameSignalsDependency(configKey))) {
				out[idx].configKey = configKey
			}
			if out[idx].scheme == "" && scheme != "" {
				out[idx].scheme = strings.ToLower(scheme)
			}
			return
		}
		if len(out) >= maxHostCandidatesPerWorkload {
			return
		}
		seenIdx[key] = len(out)
		out = append(out, hostCandidate{
			host:      h,
			port:      port,
			scheme:    strings.ToLower(scheme),
			envName:   envName,
			configKey: configKey,
			rawValue:  raw,
		})
	}
	add := func(host string, port int, scheme, envName, raw string) {
		addWithKey(host, port, scheme, envName, "", raw)
	}

	scanValue := func(envName, val string) {
		if len(out) >= maxHostCandidatesPerWorkload || len(val) == 0 || len(val) > maxConfigValueBytes {
			return
		}
		if envName != "" && !strings.HasPrefix(envName, "Annotation ") {
			if isCredentialEnvName(envName) || isBlockedDisplayEnvName(envName) {
				return
			}
		}
		v := strings.TrimSpace(val)
		if v == "" {
			return
		}
		matchedAny := false
		if schemeMatches, _ := scanSchemeURLs(v); len(schemeMatches) > 0 {
			// Any scheme:// authority disables the bare host:port fallback so unresolved
			// URLs like amqp://u:p@ss.net@$(HOST):5672 never get re-scanned into credentials.
			matchedAny = true
			for _, m := range schemeMatches {
				if host, port, ok := parseSchemeAuthority(m.auth); ok {
					add(host, port, m.scheme, envName, v)
				}
			}
		}
		if !matchedAny {
			for _, m := range reHostPort.FindAllStringSubmatch(v, -1) {
				port, _ := strconv.Atoi(m[2])
				add(m[1], port, "", envName, v)
				matchedAny = true
			}
		}
		// Bare hostname only in explicit host/server/endpoint env vars (e.g. REDIS_HOST=redis-cart).
		if !matchedAny && envName != "" && !strings.ContainsAny(v, " /\t\n") && envNameSignalsBareHost(envName) {
			if !strings.Contains(v, ":") {
				add(v, 0, "", envName, v)
			}
		}
	}

	for _, c := range w.Containers {
		if isInfraProxySidecar(c) {
			continue
		}
		for _, e := range c.Env {
			if e.Value != "" {
				scanValue(e.Name, e.Value)
			} else if e.ConfigMapRef != "" && e.ConfigMapKey != "" {
				if cm := configMaps[w.Namespace+"/"+e.ConfigMapRef]; cm != nil {
					if val, ok := cm[e.ConfigMapKey]; ok {
						scanValue(e.Name, val)
					}
				}
			}
		}
		for _, entry := range c.EnvFromConfigMaps {
			if cm := configMaps[w.Namespace+"/"+entry.Name]; cm != nil {
				keys := make([]string, 0, len(cm))
				for k := range cm {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for _, k := range keys {
					scanValue(entry.Prefix+k, cm[k])
				}
			}
		}
		// Scan command + args as one continuous argv sequence so a bind flag at the
		// end of command (e.g. command: ["app", "--bind"], args: ["redis:6379"]) skips
		// the bound listen address in args, while explicit --host/-h flags and URLs
		// inside shell scripts (e.g. CronJob backups, wait-for-db initContainers) are preserved.
		prevBindFlag := false
		prevHostFlag := false
		scanTokens := func(tokens []string, label string) {
			for _, tok := range tokens {
				trimmed := strings.TrimSpace(tok)
				lower := strings.ToLower(trimmed)
				if lower == "" {
					prevBindFlag = false
					prevHostFlag = false
					continue
				}
				if lower == "--listen" || lower == "--bind" || lower == "--bind-address" ||
					lower == "--addr" || lower == "--allowed-hosts" || lower == "-l" || lower == "-b" {
					prevBindFlag = true
					prevHostFlag = false
					continue
				}
				if prevBindFlag ||
					strings.HasPrefix(lower, "--listen=") ||
					strings.HasPrefix(lower, "--bind=") ||
					strings.HasPrefix(lower, "--bind-address=") ||
					strings.HasPrefix(lower, "--addr=") ||
					strings.HasPrefix(lower, "--allowed-hosts=") {
					prevBindFlag = false
					prevHostFlag = false
					continue
				}
				if prevHostFlag {
					prevHostFlag = false
					if !strings.HasPrefix(trimmed, "-") && !strings.ContainsAny(trimmed, "$`/ \t\n") {
						if !strings.Contains(trimmed, ":") {
							add(trimmed, 0, "", label, trimmed)
						}
					}
				}
				if lower == "--host" || lower == "--db-host" || lower == "--redis-host" ||
					lower == "--postgres-host" || lower == "--clickhouse-host" || lower == "--server" {
					prevHostFlag = true
					continue
				}
				prevBindFlag = false
				schemeMatches, tokNoScheme := scanSchemeURLs(tok)
				for _, m := range schemeMatches {
					if host, port, ok := parseSchemeAuthority(m.auth); ok {
						add(host, port, m.scheme, label, m.raw)
					}
				}
				for _, m := range reHostPort.FindAllStringSubmatch(tokNoScheme, -1) {
					port, _ := strconv.Atoi(m[2])
					add(m[1], port, "", label, m[0])
				}
				for _, m := range reCLILongHostFlag.FindAllStringSubmatch(tokNoScheme, -1) {
					add(m[1], 0, "", label, m[0])
				}
				for _, m := range reCLIDBShortHostFlag.FindAllStringSubmatch(tokNoScheme, -1) {
					add(m[1], 0, "", label, m[0])
				}
			}
		}
		scanTokens(c.Command, "command")
		scanTokens(c.Args, "arg")
	}

	// Scan known dependency-URI workload annotations (e.g. KServe storage-initializer-sourceuri
	// pointing at an in-cluster model store Service or external object bucket).
	if srcURI := strings.TrimSpace(w.Annotations["internal.serving.kserve.io/storage-initializer-sourceuri"]); srcURI != "" {
		scanValue("Annotation storage-initializer-sourceuri", srcURI)
	}

	// Scan volume-mounted ConfigMaps (e.g. application.yaml, config.json, .properties, nginx.conf, XML).
	// Strip comment lines first, then parse structured key-value entries so custom non-brand external
	// domains under dependency-signaling keys (e.g. payments.baseUrl, datasource.url) are extracted
	// cleanly while comment/schema/docs URLs are excluded.
	for _, cmName := range w.MountedConfigMaps {
		cm := configMaps[w.Namespace+"/"+cmName]
		if len(cm) == 0 {
			continue
		}
		var fileKeys []string
		if allowedKeys := w.MountedConfigMapKeys[cmName]; len(allowedKeys) > 0 {
			seenFK := make(map[string]bool, len(allowedKeys))
			for _, fk := range allowedKeys {
				if _, exists := cm[fk]; exists && !seenFK[fk] {
					seenFK[fk] = true
					fileKeys = append(fileKeys, fk)
				}
			}
		} else {
			fileKeys = make([]string, 0, len(cm))
			for fk := range cm {
				fileKeys = append(fileKeys, fk)
			}
		}
		sort.Strings(fileKeys)
		for _, fileKey := range fileKeys {
			body := cm[fileKey]
			lowerKey := strings.ToLower(fileKey)
			if len(body) == 0 || len(body) > maxConfigValueBytes ||
				strings.HasSuffix(lowerKey, ".crt") ||
				strings.HasSuffix(lowerKey, ".pem") ||
				strings.HasSuffix(lowerKey, ".key") ||
				strings.HasSuffix(lowerKey, ".pub") {
				continue
			}
			srcLabel := "ConfigMap " + cmName + "/" + fileKey
			cleanedBody := stripConfigComments(body)
			if strings.TrimSpace(cleanedBody) == "" {
				continue
			}
			if entries, ok := parseStructuredConfigEntries(fileKey, cleanedBody); ok {
				for _, entry := range entries {
					normKey := normalizeConfigKeyToEnvName(entry.key)
					if isCredentialEnvName(normKey) || isBlockedDisplayEnvName(normKey) {
						continue
					}
					v := strings.TrimSpace(entry.value)
					if v == "" {
						continue
					}
					matchedAny := false
					if schemeMatches, _ := scanSchemeURLs(v); len(schemeMatches) > 0 {
						matchedAny = true
						for _, m := range schemeMatches {
							if host, port, ok := parseSchemeAuthority(m.auth); ok {
								addWithKey(host, port, m.scheme, srcLabel, entry.key, m.raw)
							}
						}
					}
					if !matchedAny {
						for _, m := range reHostPort.FindAllStringSubmatch(v, -1) {
							port, _ := strconv.Atoi(m[2])
							addWithKey(m[1], port, "", srcLabel, entry.key, m[0])
							matchedAny = true
						}
					}
					if !matchedAny {
						for _, m := range reClusterSvcDNS.FindAllStringSubmatch(v, -1) {
							addWithKey(m[1], 0, "", srcLabel, entry.key, m[0])
							matchedAny = true
						}
					}
					if !matchedAny && !strings.ContainsAny(v, " /\t\n:") && envNameSignalsBareHost(normKey) {
						addWithKey(v, 0, "", srcLabel, entry.key, v)
					}
				}
				continue
			}
			schemeMatches, bodyNoScheme := scanSchemeURLs(cleanedBody)
			for _, m := range schemeMatches {
				if host, port, ok := parseSchemeAuthority(m.auth); ok {
					add(host, port, m.scheme, srcLabel, m.raw)
				}
			}
			for _, m := range reHostPort.FindAllStringSubmatch(bodyNoScheme, -1) {
				port, _ := strconv.Atoi(m[2])
				add(m[1], port, "", srcLabel, m[0])
			}
			for _, m := range reClusterSvcDNS.FindAllStringSubmatch(bodyNoScheme, -1) {
				add(m[1], 0, "", srcLabel, m[0])
			}
			for _, m := range reConfigHostField.FindAllStringSubmatch(bodyNoScheme, -1) {
				host := m[1]
				if host == "" {
					host = m[2]
				}
				if host != "" {
					add(host, 0, "", srcLabel, m[0])
				}
			}
		}
	}
	return out
}

type configKVEntry struct {
	key   string
	value string
}

// stripConfigComments removes XML <!-- ... --> comments, full-line '#' and '//' comments,
// and unquoted whitespace-preceded trailing '#' / '//' comments while preserving URLs
// (scheme:// and #fragment).
func stripConfigComments(body string) string {
	cleaned := reXMLComment.ReplaceAllString(body, "")
	lines := strings.Split(cleaned, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "//") {
			continue
		}
		inSingle := false
		inDouble := false
		cut := len(line)
		for i := 0; i < len(line); i++ {
			c := line[i]
			if c == '\\' && inDouble && i+1 < len(line) {
				i++
				continue
			}
			if c == '\'' && !inDouble {
				inSingle = !inSingle
				continue
			}
			if c == '"' && !inSingle {
				inDouble = !inDouble
				continue
			}
			if inSingle || inDouble {
				continue
			}
			if c == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t') {
				cut = i
				break
			}
			if c == '/' && i+1 < len(line) && line[i+1] == '/' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t') {
				cut = i
				break
			}
		}
		res := strings.TrimRight(line[:cut], " \t\r")
		if strings.TrimSpace(res) != "" {
			out = append(out, res)
		}
	}
	return strings.Join(out, "\n")
}

// parseStructuredConfigEntries extracts (keyPath, stringValue) entries from YAML, JSON,
// and properties/INI/env/TOML mounted ConfigMap files. Returns (nil, false) for unstructured
// files (XML, nginx.conf, shell scripts) so callers fall back to raw host scanners.
func parseStructuredConfigEntries(fileKey, body string) ([]configKVEntry, bool) {
	lower := strings.ToLower(strings.TrimSpace(fileKey))
	switch {
	case strings.HasSuffix(lower, ".json"):
		var doc any
		if err := json.Unmarshal([]byte(body), &doc); err != nil {
			return nil, false
		}
		var entries []configKVEntry
		flattenStructuredConfig("", doc, &entries)
		return entries, len(entries) > 0
	case strings.HasSuffix(lower, ".yaml") || strings.HasSuffix(lower, ".yml"):
		var entries []configKVEntry
		parsedDoc := false
		for _, part := range splitYAMLDocuments(body) {
			var doc any
			if err := yaml.Unmarshal([]byte(part), &doc); err == nil {
				if _, isMap := doc.(map[string]any); isMap {
					parsedDoc = true
					flattenStructuredConfig("", doc, &entries)
				}
			}
		}
		if parsedDoc {
			return entries, true
		}
		if entries := parsePropertiesLines(body); len(entries) > 0 {
			return entries, true
		}
		return nil, false
	case strings.HasSuffix(lower, ".properties") ||
		strings.HasSuffix(lower, ".ini") ||
		strings.HasSuffix(lower, ".env") ||
		strings.HasSuffix(lower, ".toml") ||
		strings.HasSuffix(lower, ".cfg"):
		entries := parsePropertiesLines(body)
		return entries, len(entries) > 0
	default:
		// Detect raw JSON objects even when fileKey lacks a .json extension.
		trimmed := strings.TrimSpace(body)
		if strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}") {
			var doc map[string]any
			if err := json.Unmarshal([]byte(trimmed), &doc); err == nil && len(doc) > 0 {
				var entries []configKVEntry
				flattenStructuredConfig("", doc, &entries)
				return entries, len(entries) > 0
			}
		}
		return nil, false
	}
}

func splitYAMLDocuments(body string) []string {
	lines := strings.Split(body, "\n")
	var docs []string
	var cur []string
	for _, line := range lines {
		if strings.TrimSpace(line) == "---" {
			if len(cur) > 0 {
				docs = append(docs, strings.Join(cur, "\n"))
				cur = nil
			}
			continue
		}
		cur = append(cur, line)
	}
	if len(cur) > 0 {
		docs = append(docs, strings.Join(cur, "\n"))
	}
	return docs
}

func flattenStructuredConfig(prefix string, v any, out *[]configKVEntry) {
	switch val := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			next := k
			if prefix != "" {
				next = prefix + "." + k
			}
			flattenStructuredConfig(next, val[k], out)
		}
	case []any:
		for _, item := range val {
			flattenStructuredConfig(prefix, item, out)
		}
	case string:
		if prefix != "" && strings.TrimSpace(val) != "" {
			*out = append(*out, configKVEntry{key: prefix, value: val})
		}
	}
}

func parsePropertiesLines(body string) []configKVEntry {
	var out []configKVEntry
	section := ""
	for _, rawLine := range strings.Split(body, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") && !strings.Contains(line, "=") {
			section = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		sepIdx := -1
		for i := 0; i < len(line); i++ {
			c := line[i]
			if c == '=' {
				sepIdx = i
				break
			}
			if c == ':' {
				if i+2 < len(line) && line[i:i+3] == "://" {
					break
				}
				sepIdx = i
				break
			}
		}
		if sepIdx <= 0 {
			continue
		}
		k := strings.TrimSpace(line[:sepIdx])
		k = strings.TrimPrefix(k, "export ")
		k = strings.Trim(strings.TrimSpace(k), `"'`)
		if k == "" || strings.ContainsAny(k, " \t<>{}") {
			continue
		}
		v := strings.TrimSpace(line[sepIdx+1:])
		if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
			v = v[1 : len(v)-1]
		}
		if v == "" {
			continue
		}
		if section != "" {
			k = section + "." + k
		}
		out = append(out, configKVEntry{key: k, value: v})
	}
	return out
}

// resolveClusterServiceHost checks whether a host refers to a Kubernetes Service
// in the cluster (same-ns short name, svc.ns, svc.ns.svc, svc.ns.svc.cluster.local,
// or StatefulSet pod DNS pod-0.headless-svc[.ns][.svc[.cluster.local]]).
func resolveClusterServiceHost(host, sourceNS string, svcIndex map[string]ServiceInput) (ServiceInput, bool) {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if h == "" {
		return ServiceInput{}, false
	}
	// Strip cluster DNS suffixes.
	for _, suf := range []string{".svc.cluster.local", ".svc"} {
		if strings.HasSuffix(h, suf) {
			h = strings.TrimSuffix(h, suf)
			break
		}
	}
	parts := strings.Split(h, ".")
	switch len(parts) {
	case 1:
		// Same-namespace short name
		if svc, ok := svcIndex[sourceNS+"/"+parts[0]]; ok {
			return svc, true
		}
	case 2:
		// Try <svc>.<ns> first
		if svc, ok := svcIndex[parts[1]+"/"+parts[0]]; ok {
			return svc, true
		}
		// Try same-namespace StatefulSet pod DNS: <pod>-<ordinal>.<headless-svc>
		if rePodOrdinal.MatchString(parts[0]) {
			if svc, ok := svcIndex[sourceNS+"/"+parts[1]]; ok {
				return svc, true
			}
		}
	case 3:
		// Cross-namespace StatefulSet pod DNS: <pod>-<ordinal>.<headless-svc>.<ns>
		if rePodOrdinal.MatchString(parts[0]) {
			if svc, ok := svcIndex[parts[2]+"/"+parts[1]]; ok {
				return svc, true
			}
		}
	}
	return ServiceInput{}, false
}

// externalServiceRule classifies external hostnames into clean architecture labels + tech.
type externalServiceRule struct {
	match    string // substring matched on lowercased host
	label    string
	tech     string
	category string
}

var externalServiceRules = []externalServiceRule{
	// Databases / Managed Cloud Data
	{match: ".rds.amazonaws.com", label: "AWS RDS", tech: "postgres", category: "database"},
	{match: ".redshift.amazonaws.com", label: "AWS Redshift", tech: "database", category: "database"},
	{match: ".cache.amazonaws.com", label: "AWS ElastiCache", tech: "redis", category: "cache"},
	{match: ".es.amazonaws.com", label: "AWS OpenSearch", tech: "elasticsearch", category: "search"},
	{match: ".dynamodb.", label: "AWS DynamoDB", tech: "database", category: "database"},
	{match: "dynamodb.amazonaws.com", label: "AWS DynamoDB", tech: "database", category: "database"},
	{match: ".mongodb.net", label: "MongoDB Atlas", tech: "mongodb", category: "database"},
	{match: ".neon.tech", label: "Neon Postgres", tech: "postgres", category: "database"},
	{match: ".supabase.co", label: "Supabase", tech: "postgres", category: "database"},
	{match: ".snowflakecomputing.com", label: "Snowflake", tech: "database", category: "database"},
	{match: ".clickhouse.cloud", label: "ClickHouse Cloud", tech: "clickhouse", category: "database"},
	{match: ".upstash.io", label: "Upstash Redis", tech: "redis", category: "cache"},
	{match: ".confluent.cloud", label: "Confluent Kafka", tech: "kafka", category: "queue"},
	// Cloud Storage & Infra
	{match: ".s3.", label: "AWS S3", tech: "storage", category: "storage"},
	{match: "s3.amazonaws.com", label: "AWS S3", tech: "storage", category: "storage"},
	{match: ".kafka.", label: "AWS MSK", tech: "kafka", category: "queue"},
	{match: "email-smtp.", label: "AWS SES", tech: "email", category: "email"},
	{match: "sqs.", label: "AWS SQS", tech: "queue", category: "queue"},
	{match: "sns.", label: "AWS SNS", tech: "queue", category: "queue"},
	{match: "kinesis.", label: "AWS Kinesis", tech: "queue", category: "queue"},
	{match: ".amazonaws.com", label: "AWS API", tech: "cloud", category: "cloud"},
	{match: "storage.googleapis.com", label: "Google Cloud Storage", tech: "storage", category: "storage"},
	{match: "pubsub.googleapis.com", label: "GCP Pub/Sub", tech: "queue", category: "queue"},
	{match: "bigquery.googleapis.com", label: "Google BigQuery", tech: "database", category: "database"},
	{match: "sqladmin.googleapis.com", label: "Google Cloud SQL", tech: "postgres", category: "database"},
	{match: "generativelanguage.googleapis.com", label: "Google Gemini", tech: "ai", category: "ai"},
	{match: ".googleapis.com", label: "Google Cloud API", tech: "cloud", category: "cloud"},
	{match: ".blob.core.windows.net", label: "Azure Blob Storage", tech: "storage", category: "storage"},
	{match: ".queue.core.windows.net", label: "Azure Queue Storage", tech: "queue", category: "queue"},
	{match: ".servicebus.windows.net", label: "Azure Service Bus", tech: "queue", category: "queue"},
	{match: ".azure.com", label: "Azure API", tech: "cloud", category: "cloud"},
	// Auth / Identity
	{match: ".auth0.com", label: "Auth0", tech: "auth", category: "auth"},
	{match: ".okta.com", label: "Okta", tech: "auth", category: "auth"},
	{match: ".clerk.accounts.dev", label: "Clerk", tech: "auth", category: "auth"},
	{match: ".clerk.com", label: "Clerk", tech: "auth", category: "auth"},
	{match: "accounts.google.com", label: "Google Auth", tech: "auth", category: "auth"},
	{match: "login.microsoftonline.com", label: "Microsoft Entra ID", tech: "auth", category: "auth"},
	// Payments / Comms / Analytics / AI
	{match: "stripe.com", label: "Stripe", tech: "payment", category: "payment"},
	{match: "twilio.com", label: "Twilio", tech: "messaging", category: "messaging"},
	{match: "sendgrid.net", label: "SendGrid", tech: "email", category: "email"},
	{match: "postmarkapp.com", label: "Postmark", tech: "email", category: "email"},
	{match: "posthog.com", label: "PostHog", tech: "analytics", category: "analytics"},
	{match: "segment.io", label: "Segment", tech: "analytics", category: "analytics"},
	{match: "mixpanel.com", label: "Mixpanel", tech: "analytics", category: "analytics"},
	{match: "slack.com", label: "Slack", tech: "messaging", category: "messaging"},
	{match: "api.openai.com", label: "OpenAI", tech: "ai", category: "ai"},
	{match: "api.anthropic.com", label: "Anthropic", tech: "ai", category: "ai"},
	{match: "api.github.com", label: "GitHub API", tech: "git", category: "scm"},
	{match: "datadoghq.com", label: "Datadog", tech: "monitoring", category: "monitoring"},
	{match: "sentry.io", label: "Sentry", tech: "monitoring", category: "monitoring"},
	{match: "pagerduty.com", label: "PagerDuty", tech: "monitoring", category: "monitoring"},
}

func isKnownExternalServiceHost(host string) bool {
	return externalServiceProvider(host) != ""
}

// externalServiceProvider returns the human-readable cloud/SaaS provider tag for a
// recognized external hostname (e.g. "AWS RDS", "Stripe"), or "" if unrecognized.
// Strictly separate from hostname identity — never collapses hosts.
func externalServiceProvider(host string) string {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	for _, rule := range externalServiceRules {
		if strings.Contains(h, rule.match) {
			return rule.label
		}
	}
	return ""
}

// isSchemaOrDocsHost returns true for XML/JSON schema, documentation, license, or
// source-code hosting domains that must never be treated as runtime dependencies.
// Keeps real API subdomains like api.github.com allowed.
func isSchemaOrDocsHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if h == "" {
		return false
	}
	if h == "github.com" || h == "www.github.com" || h == "docs.github.com" ||
		h == "raw.githubusercontent.com" || strings.HasSuffix(h, ".github.io") {
		return true
	}
	for _, domain := range []string{
		"w3.org",
		"json-schema.org",
		"kubernetes.io",
		"k8s.io",
		"apache.org",
		"example.com",
		"example.org",
		"example.net",
		"springframework.org",
		"xmlsoap.org",
		"xmlns.com",
		"ietf.org",
		"rfc-editor.org",
		"spdx.org",
		"creativecommons.org",
		"opensource.org",
	} {
		if h == domain || strings.HasSuffix(h, "."+domain) {
			return true
		}
	}
	return false
}

// isPrivateDNSHost reports whether host uses a private/internal DNS suffix
// (excluding Kubernetes cluster DNS *.svc / *.cluster.local).
func isPrivateDNSHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if strings.HasSuffix(h, ".svc") || strings.HasSuffix(h, ".cluster.local") {
		return false
	}
	for _, suf := range []string{".internal", ".corp", ".local", ".lan", ".home", ".intranet", ".private"} {
		if strings.HasSuffix(h, suf) {
			return true
		}
	}
	return false
}

// hostMatchesEntryHosts reports whether host matches any declared cluster entry host
// in selfHosts by exact match or single-label wildcard (*.suffix). Bare "*" entries are
// never treated as matching arbitrary hosts.
func hostMatchesEntryHosts(host string, selfHosts map[string]bool) bool {
	if len(selfHosts) == 0 {
		return false
	}
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if h == "" || h == "*" {
		return false
	}
	if selfHosts[h] {
		return true
	}
	if dot := strings.IndexByte(h, '.'); dot > 0 && dot < len(h)-1 {
		if selfHosts["*"+h[dot:]] {
			return true
		}
	}
	return false
}

// lookupSelfHostTargets returns the in-cluster target component IDs backing a declared
// entry host, matching exact hostnames first and then single-label *.suffix wildcards.
func lookupSelfHostTargets(host string, selfHostTargets map[string][]string) []string {
	if len(selfHostTargets) == 0 {
		return nil
	}
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if h == "" || h == "*" {
		return nil
	}
	if targets := selfHostTargets[h]; len(targets) > 0 {
		return targets
	}
	if dot := strings.IndexByte(h, '.'); dot > 0 && dot < len(h)-1 {
		if targets := selfHostTargets["*"+h[dot:]]; len(targets) > 0 {
			return targets
		}
	}
	return nil
}

// classifyOutboundHost validates an outbound host for /api/architecture/endpoints and
// returns its hostScope ("public" or "private"). Tagged private DNS (.internal, .corp,
// .ec2.internal, .local) is permitted ONLY when allowPrivateDNS is true (explicit
// ExternalName Services or dependency-named env vars). Always rejects localhost,
// *.svc, *.cluster.local, raw private/loopback IPs, self Ingress hosts, and schema/docs hosts.
func classifyOutboundHost(host string, allowPrivateDNS bool, selfHosts map[string]bool, clusterNS map[string]bool) (string, bool) {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if h == "" || !strings.Contains(h, ".") || h == "localhost" {
		return "", false
	}
	if hostMatchesEntryHosts(h, selfHosts) || isSchemaOrDocsHost(h) {
		return "", false
	}
	if ip := net.ParseIP(h); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
			return "", false
		}
		return "public", true
	}
	if len(h) > 253 || !reStrictDNSName.MatchString(h) {
		return "", false
	}
	if strings.HasSuffix(h, ".svc") ||
		strings.HasSuffix(h, ".cluster.local") ||
		strings.HasSuffix(h, ".example") ||
		strings.HasSuffix(h, ".invalid") ||
		strings.HasSuffix(h, ".test") {
		return "", false
	}
	parts := strings.Split(h, ".")
	if len(parts) == 2 && (clusterNS[parts[1]] || isPlatformNamespace(parts[1])) {
		return "", false
	}
	if isPrivateDNSHost(h) {
		if !allowPrivateDNS {
			return "", false
		}
		return "private", true
	}
	tld := parts[len(parts)-1]
	if len(tld) < 2 {
		return "", false
	}
	for _, r := range tld {
		if r < 'a' || r > 'z' {
			return "", false
		}
	}
	return "public", true
}

// isValidExplicitExternalName validates an explicit Kubernetes ExternalName Service target.
// Unlike heuristic env/ConfigMap extraction, ExternalName is an operator-declared DNS alias
// so valid private/internal DNS names (e.g. db.corp.internal, *.ec2.internal) are preserved.
func isValidExplicitExternalName(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if h == "" || strings.ContainsAny(h, " \t\n/\\:@") {
		return false
	}
	if h == "localhost" {
		return false
	}
	if ip := net.ParseIP(h); ip != nil {
		return !ip.IsLoopback() && !ip.IsUnspecified()
	}
	return len(h) <= 253
}

func isValidExternalHost(host string, selfHosts map[string]bool, clusterNS map[string]bool) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if h == "" || !strings.Contains(h, ".") {
		return false
	}
	if hostMatchesEntryHosts(h, selfHosts) {
		return false
	}
	if ip := net.ParseIP(h); ip != nil {
		// Ignore private / loopback IPs from static env parsing (live traffic handles IPs separately).
		return !ip.IsLoopback() && !ip.IsPrivate() && !ip.IsLinkLocalUnicast()
	}
	if len(h) > 253 || !reStrictDNSName.MatchString(h) {
		return false
	}
	if strings.HasSuffix(h, ".local") ||
		strings.HasSuffix(h, ".internal") ||
		strings.HasSuffix(h, ".svc") ||
		strings.HasSuffix(h, ".cluster.local") ||
		strings.HasSuffix(h, ".example") ||
		strings.HasSuffix(h, ".example.com") ||
		strings.HasSuffix(h, ".example.org") ||
		strings.HasSuffix(h, ".invalid") ||
		strings.HasSuffix(h, ".test") ||
		h == "example.com" || h == "example.org" {
		return false
	}
	// Reject 2-label in-cluster DNS shortcuts like "opentelemetry-collector.observability"
	// where the second label is an existing cluster namespace or platform namespace.
	parts := strings.Split(h, ".")
	if len(parts) == 2 && (clusterNS[parts[1]] || isPlatformNamespace(parts[1])) {
		return false
	}
	// Must have a plausible TLD (letters only, >=2 chars).
	tld := parts[len(parts)-1]
	if len(tld) < 2 {
		return false
	}
	for _, r := range tld {
		if r < 'a' || r > 'z' {
			return false
		}
	}
	return true
}

func classifyExternalEndpoint(host string, port int) (id, displayName, tech string) {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	// Strip scheme if accidentally passed
	if strings.Contains(h, "://") {
		if u, err := url.Parse(h); err == nil && u.Hostname() != "" {
			h = strings.ToLower(u.Hostname())
		}
	}
	for _, rule := range externalServiceRules {
		if strings.Contains(h, rule.match) {
			return "external/" + strings.ToLower(strings.ReplaceAll(rule.label, " ", "-")), rule.label, rule.tech
		}
	}
	if h == "" || h == "world" || h == "internet" || h == "external" {
		if dt, ok := matchDataPort(port); ok {
			return fmt.Sprintf("external/%s-%d", dt, port), fmt.Sprintf("External %s (:%d)", strings.ToUpper(dt[:1])+dt[1:], port), dt
		}
		return "external/internet", "External Internet", "external"
	}
	// Raw IP fallback
	if ip := net.ParseIP(h); ip != nil {
		if dt, ok := matchDataPort(port); ok {
			return fmt.Sprintf("external/%s-%s", dt, h), fmt.Sprintf("%s (%s)", strings.ToUpper(dt[:1])+dt[1:], h), dt
		}
		if ip.IsPrivate() {
			return "external/private-" + h, "Private Endpoint (" + h + ")", "network"
		}
		return "external/ip-" + h, h, "external"
	}
	// Registrable domain (e.g. api.foo.com -> foo.com) for clean public grouping.
	// Keep full private/internal hostnames distinct so db.corp.internal and
	// auth.corp.internal do not collapse into a single "corp.internal" node.
	parts := strings.Split(h, ".")
	domain := h
	isPrivateDomain := strings.HasSuffix(h, ".internal") ||
		strings.HasSuffix(h, ".local") ||
		strings.HasSuffix(h, ".corp") ||
		strings.HasSuffix(h, ".lan") ||
		strings.HasSuffix(h, ".home")
	if !isPrivateDomain && len(parts) >= 3 {
		// Keep last 2 labels unless co.uk / com.au style
		last2 := parts[len(parts)-2] + "." + parts[len(parts)-1]
		if len(parts[len(parts)-2]) <= 3 && len(parts[len(parts)-1]) == 2 && len(parts) >= 3 {
			domain = strings.Join(parts[len(parts)-3:], ".")
		} else {
			domain = last2
		}
	}
	tech = "external"
	if dt, ok := matchDataPort(port); ok {
		tech = dt
	} else if port == 443 {
		tech = "https"
	}
	return "external/" + domain, domain, tech
}

func protocolForPort(port int, scheme string) string {
	switch strings.ToLower(scheme) {
	case "https":
		return "HTTPS"
	case "http":
		return "HTTP"
	case "grpc", "grpcs":
		return "gRPC"
	case "postgres", "postgresql":
		return "PostgreSQL"
	case "redis", "rediss":
		return "Redis"
	case "mysql":
		return "MySQL"
	case "mongodb", "mongodb+srv":
		return "MongoDB"
	case "amqp", "amqps":
		return "AMQP"
	case "kafka":
		return "Kafka"
	}
	switch port {
	case 80, 8080, 8000, 3000, 5000:
		return "HTTP"
	case 443, 8443:
		return "HTTPS"
	case 50051, 9090:
		return "gRPC"
	case 5432:
		return "PostgreSQL"
	case 6379:
		return "Redis"
	case 3306:
		return "MySQL"
	case 27017:
		return "MongoDB"
	case 9092:
		return "Kafka"
	case 5672:
		return "AMQP"
	case 4222:
		return "NATS"
	case 8123:
		return "ClickHouse"
	case 9200:
		return "Elasticsearch"
	case 53:
		return "DNS"
	}
	return ""
}

type cloudResourceEnvMatch struct {
	canonicalHost string
	provider      string
	envName       string
}

// extractExternalEnvHints inspects container env var NAMES (never reading Secret
// values or copying raw values/secret keys into evidence) and ExternalSecret declared
// key names mounted via envFrom secretRef to produce:
//   - cloudLinks: unambiguous managed cloud resource env vars (SQS, SNS, Pub/Sub,
//     BigQuery, DynamoDB, GCS, and S3 only when no custom endpoint/emulator is set)
//   - hints: Inspector-only SaaS/SDK credential hints (Stripe, OpenAI, Sentry, etc.)
func extractExternalEnvHints(w WorkloadInput, configMaps map[string]map[string]string, externalSecretKeys map[string][]string) (cloudLinks []cloudResourceEnvMatch, hints []ExternalHint) {
	var (
		hasCustomAWSEndpoint    bool
		hasCustomS3Endpoint     bool
		hasCustomSQSEndpoint    bool
		hasCustomSNSEndpoint    bool
		hasCustomDynamoEndpoint bool
		hasCustomKinesisEndpt   bool
		hasGCSEmulator          bool
		hasPubSubEmulator       bool
		hasBigQueryEmulator     bool
	)
	checkOverrideName := func(rawName string) {
		u := strings.ToUpper(strings.TrimSpace(rawName))
		switch {
		case u == "AWS_ENDPOINT_URL":
			hasCustomAWSEndpoint = true
		case u == "S3_ENDPOINT" || u == "S3_ENDPOINT_URL" || u == "AWS_ENDPOINT_URL_S3" || u == "AWS_S3_ENDPOINT" || strings.HasPrefix(u, "MINIO_"):
			hasCustomS3Endpoint = true
		case u == "SQS_ENDPOINT" || u == "SQS_ENDPOINT_URL" || u == "AWS_ENDPOINT_URL_SQS":
			hasCustomSQSEndpoint = true
		case u == "SNS_ENDPOINT" || u == "SNS_ENDPOINT_URL" || u == "AWS_ENDPOINT_URL_SNS":
			hasCustomSNSEndpoint = true
		case u == "DYNAMODB_ENDPOINT" || u == "DYNAMODB_ENDPOINT_URL" || u == "AWS_ENDPOINT_URL_DYNAMODB":
			hasCustomDynamoEndpoint = true
		case u == "KINESIS_ENDPOINT" || u == "KINESIS_ENDPOINT_URL" || u == "AWS_ENDPOINT_URL_KINESIS":
			hasCustomKinesisEndpt = true
		case u == "STORAGE_EMULATOR_HOST" || u == "GCS_EMULATOR_HOST":
			hasGCSEmulator = true
		case u == "PUBSUB_EMULATOR_HOST":
			hasPubSubEmulator = true
		case u == "BIGQUERY_EMULATOR_HOST":
			hasBigQueryEmulator = true
		}
	}
	for _, c := range w.Containers {
		if isInfraProxySidecar(c) {
			continue
		}
		for _, e := range c.Env {
			checkOverrideName(e.Name)
		}
		for _, entry := range c.EnvFromConfigMaps {
			if cm := configMaps[w.Namespace+"/"+entry.Name]; cm != nil {
				for k := range cm {
					checkOverrideName(entry.Prefix + k)
				}
			}
		}
		for _, entry := range c.EnvFromSecrets {
			for _, k := range externalSecretKeys[w.Namespace+"/"+entry.Name] {
				checkOverrideName(entry.Prefix + k)
			}
		}
	}

	// If an explicit literal or ConfigMap URL value points to a non-matching/local host
	// (e.g. SQS_QUEUE_URL=http://localstack:4566/...), the explicit host wins over the env name.
	explicitNonCloudURL := func(e EnvInput, expectedSuffix string) bool {
		val := strings.TrimSpace(e.Value)
		if val == "" && e.ConfigMapRef != "" && e.ConfigMapKey != "" {
			if cm := configMaps[w.Namespace+"/"+e.ConfigMapRef]; cm != nil {
				val = strings.TrimSpace(cm[e.ConfigMapKey])
			}
		}
		if val == "" || !strings.Contains(val, "://") {
			return false
		}
		if u, err := url.Parse(val); err == nil && u.Hostname() != "" {
			h := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
			return !strings.HasSuffix(h, expectedSuffix)
		}
		return false
	}

	seenCloud := map[string]bool{}
	seenHint := map[string]bool{}
	addCloud := func(host, provider, envName string) {
		if seenCloud[host] {
			return
		}
		seenCloud[host] = true
		cloudLinks = append(cloudLinks, cloudResourceEnvMatch{
			canonicalHost: host,
			provider:      provider,
			envName:       envName,
		})
	}
	addHint := func(provider, _category, envName string) {
		if seenHint[provider] {
			return
		}
		seenHint[provider] = true
		hints = append(hints, ExternalHint{
			Provider: provider,
			EnvName:  envName,
		})
	}

	classifyName := func(rawName string, env *EnvInput) {
		u := strings.ToUpper(strings.TrimSpace(rawName))
		if u == "" {
			return
		}
		isNonCloud := func(suffix string) bool {
			return env != nil && explicitNonCloudURL(*env, suffix)
		}
		// High-precision managed cloud resource env vars (never secret values)
		switch {
		case !hasCustomAWSEndpoint && !hasCustomSQSEndpoint && (u == "SQS_QUEUE_URL" || u == "SQS_QUEUE_NAME" || u == "AWS_SQS_QUEUE_URL" || u == "AWS_SQS_QUEUE_NAME"):
			if !isNonCloud(".amazonaws.com") {
				addCloud("sqs.amazonaws.com", "AWS SQS", rawName)
			}
		case !hasCustomAWSEndpoint && !hasCustomSNSEndpoint && (u == "SNS_TOPIC_ARN" || u == "AWS_SNS_TOPIC_ARN"):
			if !isNonCloud(".amazonaws.com") {
				addCloud("sns.amazonaws.com", "AWS SNS", rawName)
			}
		case !hasCustomAWSEndpoint && !hasCustomDynamoEndpoint && (u == "DYNAMODB_TABLE" || u == "DYNAMODB_TABLE_NAME" || u == "AWS_DYNAMODB_TABLE"):
			addCloud("dynamodb.amazonaws.com", "AWS DynamoDB", rawName)
		case !hasCustomAWSEndpoint && !hasCustomKinesisEndpt && (u == "KINESIS_STREAM_NAME" || u == "AWS_KINESIS_STREAM"):
			addCloud("kinesis.amazonaws.com", "AWS Kinesis", rawName)
		case !hasCustomAWSEndpoint && !hasCustomS3Endpoint && (u == "S3_BUCKET" || u == "S3_BUCKET_NAME" || u == "AWS_S3_BUCKET" || u == "AWS_S3_BUCKET_NAME"):
			addCloud("s3.amazonaws.com", "AWS S3", rawName)
		case !hasGCSEmulator && (u == "GCS_BUCKET" || u == "GCS_BUCKET_NAME" || u == "GOOGLE_CLOUD_STORAGE_BUCKET"):
			addCloud("storage.googleapis.com", "Google Cloud Storage", rawName)
		case !hasPubSubEmulator && (u == "PUBSUB_TOPIC" || u == "PUBSUB_SUBSCRIPTION" || u == "GCP_PUBSUB_TOPIC" || u == "GOOGLE_PUBSUB_TOPIC"):
			addCloud("pubsub.googleapis.com", "GCP Pub/Sub", rawName)
		case !hasBigQueryEmulator && (u == "BIGQUERY_DATASET" || u == "BQ_DATASET" || u == "GOOGLE_BIGQUERY_DATASET"):
			addCloud("bigquery.googleapis.com", "Google BigQuery", rawName)
		// Inspector-only SaaS credential/SDK hints (exact names, no Structure canvas clutter)
		case u == "STRIPE_API_KEY" || u == "STRIPE_SECRET_KEY" || u == "STRIPE_WEBHOOK_SECRET" || u == "STRIPE_PUBLISHABLE_KEY" || strings.HasPrefix(u, "STRIPE_PRICE_"):
			addHint("Stripe", "payment", rawName)
		case u == "OPENAI_API_KEY":
			addHint("OpenAI", "ai", rawName)
		case u == "ANTHROPIC_API_KEY":
			addHint("Anthropic", "ai", rawName)
		case u == "GEMINI_API_KEY" || u == "GOOGLE_GENAI_API_KEY":
			addHint("Google Gemini", "ai", rawName)
		case u == "SENTRY_DSN":
			addHint("Sentry", "monitoring", rawName)
		case u == "SENDGRID_API_KEY":
			addHint("SendGrid", "email", rawName)
		case u == "RESEND_API_KEY":
			addHint("Resend", "email", rawName)
		case u == "TWILIO_ACCOUNT_SID" || u == "TWILIO_AUTH_TOKEN":
			addHint("Twilio", "messaging", rawName)
		case u == "AUTH0_DOMAIN" || u == "AUTH0_CLIENT_ID":
			addHint("Auth0", "auth", rawName)
		case u == "WORKOS_API_KEY" || u == "WORKOS_CLIENT_ID" || u == "WORKOS_AUTHKIT_DOMAIN":
			addHint("WorkOS", "auth", rawName)
		case u == "CLERK_SECRET_KEY" || u == "CLERK_PUBLISHABLE_KEY" || u == "NEXT_PUBLIC_CLERK_PUBLISHABLE_KEY":
			addHint("Clerk", "auth", rawName)
		case u == "DATADOG_API_KEY" || u == "DD_API_KEY":
			addHint("Datadog", "monitoring", rawName)
		case u == "SLACK_WEBHOOK_URL" || u == "SLACK_BOT_TOKEN" || u == "SLACK_CLIENT_ID" || u == "SLACK_SIGNING_SECRET":
			addHint("Slack", "messaging", rawName)
		case u == "POSTHOG_API_KEY" || u == "POSTHOG_KEY":
			addHint("PostHog", "analytics", rawName)
		case u == "PAGERDUTY_ROUTING_KEY" || u == "PAGERDUTY_API_KEY":
			addHint("PagerDuty", "monitoring", rawName)
		case u == "LINEAR_API_KEY":
			addHint("Linear", "pm", rawName)
		case u == "HUBSPOT_API_KEY" || u == "HUBSPOT_ACCESS_TOKEN":
			addHint("HubSpot", "crm", rawName)
		case u == "CLOUDFLARE_API_TOKEN" || u == "CF_API_TOKEN":
			addHint("Cloudflare", "cdn", rawName)
		}
	}

	for _, c := range w.Containers {
		if isInfraProxySidecar(c) {
			continue
		}
		// Detect Google Cloud SQL Auth Proxy sidecar -> direct Cloud SQL link.
		imgLower := strings.ToLower(c.Image)
		if strings.Contains(imgLower, "cloud-sql-proxy") || strings.Contains(imgLower, "cloudsql-proxy") {
			addCloud("sqladmin.googleapis.com", "Google Cloud SQL", "sidecar "+c.Name)
		}
		explicitEnv := make(map[string]bool, len(c.Env))
		for i := range c.Env {
			e := &c.Env[i]
			explicitEnv[e.Name] = true
			classifyName(e.Name, e)
		}
		// Per Kubernetes Pod env precedence, explicit container.env overrides envFrom.
		for _, entry := range c.EnvFromConfigMaps {
			if cm := configMaps[w.Namespace+"/"+entry.Name]; cm != nil {
				for k := range cm {
					effName := entry.Prefix + k
					if explicitEnv[effName] {
						continue
					}
					classifyName(effName, nil)
				}
			}
		}
		for _, entry := range c.EnvFromSecrets {
			for _, k := range externalSecretKeys[w.Namespace+"/"+entry.Name] {
				effName := entry.Prefix + k
				if explicitEnv[effName] {
					continue
				}
				classifyName(effName, nil)
			}
		}
	}
	return cloudLinks, hints
}

// matchServiceEntry checks whether a raw external host (and port, when declared)
// matches an Istio ServiceEntry visible to srcNS (respecting spec.exportTo).
// portConfirmed is true when the ServiceEntry has no port filter or the candidate's
// known port explicitly matched one of se.Ports.
func matchServiceEntry(rawHost string, port int, srcNS string, entries []ServiceEntryInput) (se ServiceEntryInput, matched bool, portConfirmed bool) {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(rawHost), "."))
	if h == "" || len(entries) == 0 {
		return ServiceEntryInput{}, false, false
	}
	for _, se := range entries {
		if !serviceEntryVisibleTo(se, srcNS) {
			continue
		}
		if port > 0 && len(se.Ports) > 0 && !slices.Contains(se.Ports, port) {
			continue
		}
		for _, pattern := range se.Hosts {
			p := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(pattern), "."))
			if p == "" {
				continue
			}
			hostHit := p == h
			if !hostHit && strings.HasPrefix(p, "*.") {
				suf := p[1:] // ".example.com"
				hostHit = strings.HasSuffix(h, suf) && len(h) > len(suf)
			}
			if hostHit {
				return se, true, len(se.Ports) == 0 || port > 0
			}
		}
	}
	return ServiceEntryInput{}, false, false
}

// IsAllowedKEDAConsumerTrigger returns true only for KEDA scaler types where the
// scaled workload actually consumes from the trigger target (queues, brokers, caches,
// datastores) — never metrics/observability scalers like prometheus/loki/datadog.
func IsAllowedKEDAConsumerTrigger(triggerType string) bool {
	switch strings.ToLower(strings.TrimSpace(triggerType)) {
	case "kafka", "rabbitmq",
		"redis", "redis-cluster", "redis-sentinel", "redis-streams",
		"aws-sqs-queue", "aws-kinesis-stream",
		"gcp-pubsub", "azure-queue", "azure-servicebus",
		"nats-jetstream", "stan",
		"postgresql", "mysql", "mongodb":
		return true
	default:
		return false
	}
}

func serviceEntryVisibleTo(se ServiceEntryInput, srcNS string) bool {
	if len(se.ExportTo) == 0 {
		return true
	}
	for _, exp := range se.ExportTo {
		switch exp {
		case "*":
			return true
		case ".":
			if se.Namespace == srcNS {
				return true
			}
		default:
			if exp == srcNS {
				return true
			}
		}
	}
	return false
}

func cloudQueueTriggerTarget(triggerType string) (host, proto string, ok bool) {
	switch strings.ToLower(strings.TrimSpace(triggerType)) {
	case "aws-sqs-queue":
		return "sqs.amazonaws.com", "HTTPS", true
	case "aws-kinesis-stream":
		return "kinesis.amazonaws.com", "HTTPS", true
	case "gcp-pubsub":
		return "pubsub.googleapis.com", "gRPC", true
	case "azure-queue":
		return "queue.core.windows.net", "HTTPS", true
	case "azure-servicebus":
		return "servicebus.windows.net", "AMQP", true
	default:
		return "", "", false
	}
}
