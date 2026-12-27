package context

import (
	"encoding/json"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// logLevel is the normalized severity bucket shared with packages/k8s-ui's
// log viewer (packages/k8s-ui/src/utils/log-level.ts).
type logLevel string

const (
	logLevelError   logLevel = "error"
	logLevelWarn    logLevel = "warn"
	logLevelInfo    logLevel = "info"
	logLevelDebug   logLevel = "debug"
	logLevelUnknown logLevel = "unknown"
)

// logLevelSource records which layer of detectLogLevel produced the level.
type logLevelSource string

const (
	logLevelSourceStructured logLevelSource = "structured"
	logLevelSourceHeader     logLevelSource = "header"
	logLevelSourceKeyword    logLevelSource = "keyword"
	logLevelSourceNone       logLevelSource = "none"
)

// detectedLogLevel is the severity classification of a single log line.
// Fatal distinguishes crash-class/fatal severities (panic, FATAL, CRITICAL,
// SIG*, klog F, Pino >= 60, CNPG FATAL/PANIC, concrete exception classes)
// within logLevelError so diagnostic selection can rank them above generic errors.
type detectedLogLevel struct {
	Level         logLevel
	Source        logLevelSource
	Fatal         bool
	CNPGPostgres  bool   // true when parsed from a validated CloudNativePG postgres record
	StructuredMsg string // primary message field (msg/message) for structured INFO records
}

const logHeaderWindow = 100

var (
	// Matches packages/k8s-ui/src/utils/log-format.ts stripAnsi.
	ansiEscapePattern = regexp.MustCompile("\x1b\\[[0-9;]*[a-zA-Z]")

	// Level name tables shared with packages/k8s-ui/src/utils/log-level.ts.
	fatalLevelNames = map[string]bool{
		"fatal": true, "ftl": true, "panic": true, "pnc": true, "dpanic": true,
		"critical": true, "crit": true, "alert": true, "emerg": true, "emergency": true,
	}
	errorLevelNames = map[string]bool{
		"error": true, "err": true, "eror": true, "severe": true,
	}
	warnLevelNames = map[string]bool{
		"warn": true, "warning": true, "wrn": true,
	}
	infoLevelNames = map[string]bool{
		"info": true, "inf": true, "information": true, "notice": true, "log": true,
	}
	debugLevelNames = map[string]bool{
		"debug": true, "dbg": true, "debg": true, "trace": true, "trc": true,
		"verbose": true, "fine": true, "finer": true, "finest": true,
	}
	zapVerbosityLevelPattern = regexp.MustCompile(`^level\(-\d+\)$`)
	allDigitsPattern         = regexp.MustCompile(`^\d+$`)

	postgresSeverities = map[string]struct {
		level logLevel
		fatal bool
	}{
		"DEBUG":   {logLevelDebug, false},
		"LOG":     {logLevelInfo, false},
		"INFO":    {logLevelInfo, false},
		"NOTICE":  {logLevelInfo, false},
		"WARNING": {logLevelWarn, false},
		"ERROR":   {logLevelError, false},
		"FATAL":   {logLevelError, true},
		"PANIC":   {logLevelError, true},
	}

	// Same tokenization as TS log-level.ts: quoted values (including hyphenated
	// keys like `request-id="..."`) are consumed whole so `level=` inside a
	// quoted message is never read as the line's own level.
	logfmtPairPattern      = regexp.MustCompile(`(?:^|\s)([a-zA-Z_][\w.-]*)=((?:"(?:[^"\\]|\\.)*")|(?:'(?:[^'\\]|\\.)*')|(?:[^\s]*))`)
	logfmtLevelHintPattern = regexp.MustCompile(`(?:^|\s)(?:level|level_name|lvl|severity|levelname|severityText|log\.level)=`)
	logfmtLevelKeys        = map[string]bool{
		"level": true, "level_name": true, "lvl": true, "severity": true, "levelname": true, "severityText": true, "log.level": true,
	}

	// klog: Lmmdd hh:mm:ss.uuuuuu threadid file:line]
	klogHeaderPattern = regexp.MustCompile(`^([IWEF])\d{4} \d{2}:\d{2}:\d{2}\.\d+\s`)
	// Telegraf and CloudWatch agent: `<timestamp> E! message` or `E! message` (post-timestamp strip).
	bangPrefixPattern = regexp.MustCompile(`^(?:\S+\s)?([DIWE])!\s`)
	// npm CLI error prefix at start of line (after optional timestamp): `npm ERR! ...`
	npmErrHeaderPattern = regexp.MustCompile(`^npm ERR!(?:\s|$)`)

	// Standalone uppercase level tokens (excluding bare `LOG` mid-sentence so
	// prose like "cannot open LOG file" is not treated as an INFO header;
	// Postgres `LOG:` and NestJS `LOG` are matched by logHeaderPattern).
	headerTokenPattern    = regexp.MustCompile(`(?:^|[\s\[<|(])(TRACE|TRC|DEBUG|DBG|DEBG|VERBOSE|INFO|INF|NOTICE|WARN|WARNING|WRN|ERROR|ERR|FATAL|FTL|PANIC|PNC|DPANIC|CRITICAL|CRIT|SEVERE|LEVEL\(-\d+\))(?:$|[\s\]>|:)])`)
	logHeaderPattern      = regexp.MustCompile(`(?:^LOG(?:$|\s|:)|\sLOG:\s{2}|\]\s+LOG:\s|\]\s+LOG\s|\s{2,}LOG\s|\[Nest\]\s+\d+\s+-\s+[^A-Za-z\n]*?(?:[AP]M\s+)?LOG\s)`)
	bracketedTokenPattern = regexp.MustCompile(`(?i)(?:\[(trace|debug|information|info|log|notice|warning|warn|error|critical|crit|alert|emerg|fatal)\]|<(trace|debug|information|info|log|notice|warning|warn|error|critical|crit|alert|emerg|fatal)>)`)
	// Tab-delimited lowercase level columns (e.g. Istio/Envoy `<ts>\tinfo\t...`).
	tabLowerHeaderPattern = regexp.MustCompile(`\t(trace|debug|info|warn|warning|error|fatal|critical)\t`)

	// Concrete panic/exception/severity head preceding a spurious uppercase
	// prose token or trailing logfmt pair (e.g. "panic: failed to open LOG file",
	// "Error: invalid log level: INFO", "panic: invalid configuration level=info").
	leadingCrashHeadPattern = regexp.MustCompile(`(?i:\bpanic:|\bpanicked at\b|\berror:|\bfatal(?:\s+error)?:|\bwarn(?:ing)?:)|(?-i:\bException(?:\s+in\b|:)|\bError\s*\[[A-Z0-9_-]+\]:|\b[A-Z][A-Za-z0-9_]*(?:Error|Exception)(?:\s*\[[\w-]+\])?:)`)

	// Keyword-level sanitization (RE2-safe; mirrors TS log-level.ts).
	jsonEmptyLevelFieldPattern  = regexp.MustCompile(`(?i)"(?:error|fatal|panic|critical|crit|exception|warn|warning|debug|info)"\s*:\s*(?:null|false|0|""|\[\]|\{\})\s*[,}]`)
	jsonPanicBoolTruePattern    = regexp.MustCompile(`(?i)"panic"\s*:\s*true\s*[,}]`)
	prometheusZeroMetricPattern = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*\{[^\n}]*\}\s+0(?:\.0+)?(?:\s|$)`)
	queryParamLevelPattern      = regexp.MustCompile(`(?i)[?&](?:error|fatal|panic|critical|crit|exception|warn|warning|debug|info)=[^\s"'&;)\]}]*`)
	kvBareEmptyKeyPattern       = regexp.MustCompile(`(?i)(?:^|[\s,;(\[{])(?:error|fatal|panic|critical|crit|exception|warn|warning|debug|info)=`)
	kvEmptyValPattern           = regexp.MustCompile(`(?i)\b(?:error|fatal|panic|critical|crit|exception|warn|warning|debug|info)\s*=\s*(?:""|''|"(?:0(?:\.0+)?%?|false|null|nil|none|<nil>|-|\[\]|\{\}|ok|n/a)"|'(?:0(?:\.0+)?%?|false|null|nil|none|<nil>|-|\[\]|\{\}|ok|n/a)'|0(?:\.0+)?%?|false|null|nil|none|<nil>|-|\[\]|\{\}|ok|n/a)(?:$|\s|[,;)\]}])`)
	kvFlagOrThresholdPattern    = regexp.MustCompile(`(?i)(?:\b(?:panic|debug|info)\s*=\s*(?:true|1)|\b(?:critical|crit|warn|warning)\s*=\s*\d+(?:\.\d+)?%?|\berror\s*=\s*0(?:\.\d+)?%)(?:$|\s|[,;)\]}])`)
	benignNonFatalPattern       = regexp.MustCompile(`(?i)\bnon-fatal\b|\bfatal:\s*0(?:$|[\s,;)\]}])`)
	benignZeroCriticalPattern   = regexp.MustCompile(`\b0\s+critical\b|\b0\s+(?:fatal|FATAL)(?:$|[,;)\]}])`)

	// Signal-death forms (excludes incidental signal mentions like
	// "Installing signal handlers: SIGSEGV, SIGABRT" or "GET /docs/SIGSEGV").
	signalDeathPattern          = regexp.MustCompile(`(?i)(?:\bSIG(?:SEGV|ABRT|BUS|ILL|FPE):|\b(?:terminated|killed|exited|died|crashed|aborted|caught|received|fatal|signal)\s+(?:by\s+|with\s+|on\s+|signal\s+)?SIG(?:SEGV|ABRT|BUS|ILL|FPE)\b|\bsignal\s*[:=]\s*SIG(?:SEGV|ABRT|BUS|ILL|FPE)\b)`)
	signalHandlerRegistrationRe = regexp.MustCompile(`(?i)\b(?:signal\s+handler|crash\s+signal|handlers?\b|register(?:ed|ing)?|install(?:ed|ing)?|altstack|ignori?ng|mask(?:ed|ing)?)\b`)

	// Keyword-level crash/error/warn/debug/info patterns.
	keywordFatalCaseInsensitivePattern = regexp.MustCompile(`(?i)\bpanic:|\bpanicked at\b|\bsegmentation fault\b|\b(?:fatal|critical)\b`)
	keywordFatalExceptionPattern       = regexp.MustCompile(`\bException(?:\s+in\b|:)|\bError\s*\[[A-Z0-9_-]+\]:|\b[A-Z][A-Za-z0-9_]*(?:Error|Exception)(?:\s*\[[\w-]+\])?[:)]|\bCaused by:\s*\S`)
	standaloneExceptionClassPattern    = regexp.MustCompile(`^(?:[\w$]+\.)*[A-Z][A-Za-z0-9_$]*(?:Error|Exception)(?:\s*\[[\w-]+\])?$`)
	keywordErrorPattern                = regexp.MustCompile(`(?i)\b(?:error|crit|exception)\b|\bpanic(?:\s*$|[^\w.=\s(]|\s+[^\s=])|\bTraceback\b|\bnpm ERR!|\b(?:address already in use|no space left on device|cannot allocate memory|read-only file system|command not found|executable file not found|out of memory)\b|(?:^|[\s:(\[])oom-kill(?:ed)?(?:$|[\s:)\],;.])`)
	keywordWarnPattern                 = regexp.MustCompile(`(?i)\b(?:warn|warning)\b`)
	keywordDebugPattern                = regexp.MustCompile(`(?i)\bdebug\b`)
	keywordInfoPattern                 = regexp.MustCompile(`(?i)\binfo\b`)

	tzOffsetPattern = regexp.MustCompile(`([+-])(\d{2}):(\d{2})$`)
)

func stripANSI(line string) string {
	if !strings.ContainsRune(line, '\x1b') {
		return line
	}
	return ansiEscapePattern.ReplaceAllString(line, "")
}

func isJSSpaceRune(r rune) bool {
	// Matches JavaScript RegExp `\s` (ECMA-262 WhiteSpace + LineTerminator),
	// excluding U+0085 (which Go's unicode.IsSpace treats as space but JS `\s`
	// does not) and including U+000B (VT) and U+FEFF (BOM) which JS `\s` matches.
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ',
		0x00A0, 0x1680, 0x2028, 0x2029, 0x202F, 0x205F, 0x3000, 0xFEFF:
		return true
	}
	return r >= 0x2000 && r <= 0x200A
}

func normalizeJSSpaces(s string) string {
	// Fast path: pure ASCII without VT ('\v') already matches JS `\s`.
	needsNorm := false
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 || s[i] == '\v' {
			needsNorm = true
			break
		}
	}
	if !needsNorm {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	changed := false
	for _, r := range s {
		if (r >= 0x80 || r == '\v') && isJSSpaceRune(r) {
			b.WriteByte(' ')
			changed = true
		} else {
			b.WriteRune(r)
		}
	}
	if !changed {
		return s
	}
	return b.String()
}

func trimLogSpace(s string) string {
	return strings.TrimFunc(s, isJSSpaceRune)
}

func asciiLower(s string) string {
	hasUpper := false
	for i := 0; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' {
			hasUpper = true
			break
		}
	}
	if !hasUpper {
		return s
	}
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

func levelFromNumber(n float64) (logLevel, bool) {
	if math.IsNaN(n) || math.IsInf(n, 0) || n < 10 || n >= 100 {
		// Ignore syslog/GELF 0..7 (inverted scale), Monolog 100..600 (which
		// ships level_name alongside level), and non-finite values.
		// Pino/bunyan: 10 trace, 20 debug, 30 info, 40 warn, 50 error, 60 fatal.
		return "", false
	}
	if n >= 60 {
		return logLevelError, true
	}
	if n >= 50 {
		return logLevelError, false
	}
	if n >= 40 {
		return logLevelWarn, false
	}
	if n >= 30 {
		return logLevelInfo, false
	}
	return logLevelDebug, false
}

func normalizeLogLevelValue(raw any) (level logLevel, fatal bool, numeric bool, ok bool) {
	switch v := raw.(type) {
	case float64:
		lvl, isFatal := levelFromNumber(v)
		if lvl == "" {
			return "", false, true, false
		}
		return lvl, isFatal, true, true
	case json.Number:
		f, err := v.Float64()
		if err != nil {
			return "", false, true, false
		}
		lvl, isFatal := levelFromNumber(f)
		if lvl == "" {
			return "", false, true, false
		}
		return lvl, isFatal, true, true
	case string:
		s := asciiLower(trimLogSpace(v))
		if s == "" {
			return "", false, false, false
		}
		if allDigitsPattern.MatchString(s) {
			f, err := strconv.ParseFloat(s, 64)
			if err != nil {
				// Overflowing digit strings (e.g. >308 digits) evaluate to
				// Infinity in JS and are rejected as unusable numbers.
				return "", false, true, false
			}
			lvl, isFatal := levelFromNumber(f)
			if lvl != "" {
				return lvl, isFatal, true, true
			}
			return "", false, true, false
		}
		if fatalLevelNames[s] {
			return logLevelError, true, false, true
		}
		if errorLevelNames[s] {
			return logLevelError, false, false, true
		}
		if warnLevelNames[s] {
			return logLevelWarn, false, false, true
		}
		if infoLevelNames[s] {
			return logLevelInfo, false, false, true
		}
		if debugLevelNames[s] || zapVerbosityLevelPattern.MatchString(s) {
			return logLevelDebug, false, false, true
		}
		return logLevelUnknown, false, false, true
	default:
		return "", false, false, false
	}
}

var jsonLevelFieldKeys = []string{"level", "level_name", "lvl", "severity", "levelname", "severityText", "log.level"}

func decodeJSONScalar(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var val any
	if err := dec.Decode(&val); err != nil {
		return nil
	}
	return val
}

func decodeJSONString(raw json.RawMessage) (string, bool) {
	if len(raw) < 2 || raw[0] != '"' {
		return "", false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false
	}
	return s, true
}

func detectJSONLevel(trimmed string) (detectedLogLevel, bool) {
	if len(trimmed) < 2 || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		return detectedLogLevel{}, false
	}
	// Decode top-level object into map[string]json.RawMessage: avoids nested
	// map/slice allocations for large payload fields while preserving exact
	// case-sensitive key lookups matching JS JSON.parse.
	dec := json.NewDecoder(strings.NewReader(trimmed))
	var obj map[string]json.RawMessage
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return detectedLogLevel{}, false
	}
	// Reject concatenated JSON objects (e.g. `{"level":"info"}{"level":"error"}`)
	// to match JSON.parse in TypeScript.
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return detectedLogLevel{}, false
	}
	// CloudNativePG wraps each PostgreSQL line in an instance-manager record
	// whose outer level is usually info; the database's severity is nested.
	if logger, ok := decodeJSONString(obj["logger"]); ok && logger == "postgres" {
		if msg, ok := decodeJSONString(obj["msg"]); ok && msg == "record" {
			if recRaw := obj["record"]; len(recRaw) > 0 && recRaw[0] == '{' {
				var pgRec map[string]json.RawMessage
				if err := json.Unmarshal(recRaw, &pgRec); err == nil {
					if rawSev, ok := decodeJSONString(pgRec["error_severity"]); ok {
						if mapped, exists := postgresSeverities[strings.ToUpper(trimLogSpace(rawSev))]; exists {
							pgMsg, _ := decodeJSONString(pgRec["message"])
							return detectedLogLevel{
								Level:         mapped.level,
								Source:        logLevelSourceStructured,
								Fatal:         mapped.fatal,
								CNPGPostgres:  true,
								StructuredMsg: pgMsg,
							}, true
						}
					}
				}
			}
		}
	}

	var nestedLevel json.RawMessage
	if logRaw := obj["log"]; len(logRaw) > 0 && logRaw[0] == '{' {
		var nested map[string]json.RawMessage
		if err := json.Unmarshal(logRaw, &nested); err == nil {
			nestedLevel = nested["level"]
		}
	}

	// Prefer an explicit recognized textual severity name over a numeric level
	// when both exist (e.g. Python `{"level":40,"levelname":"ERROR"}` or
	// `{"severity":17,"severityText":"ERROR"}`) so Pino's numeric scale never
	// overrides another logger's explicit textual severity.
	var fallback detectedLogLevel
	hasFallback := false
	var chosen detectedLogLevel
	hasChosen := false
	considerRaw := func(rawVal json.RawMessage) {
		if hasChosen || len(rawVal) == 0 {
			return
		}
		lvl, fatal, numeric, ok := normalizeLogLevelValue(decodeJSONScalar(rawVal))
		if !ok {
			return
		}
		if !numeric && lvl != logLevelUnknown {
			chosen = detectedLogLevel{Level: lvl, Source: logLevelSourceStructured, Fatal: fatal}
			hasChosen = true
			return
		}
		if !hasFallback {
			fallback = detectedLogLevel{Level: lvl, Source: logLevelSourceStructured, Fatal: fatal}
			hasFallback = true
		}
	}
	for _, key := range jsonLevelFieldKeys {
		considerRaw(obj[key])
	}
	considerRaw(nestedLevel)
	if !hasChosen {
		if !hasFallback {
			return detectedLogLevel{}, false
		}
		chosen = fallback
	}
	if chosen.Level == logLevelInfo || chosen.Level == logLevelWarn {
		if msg, ok := decodeJSONString(obj["msg"]); ok && msg != "" {
			chosen.StructuredMsg = msg
		} else if msg, ok := decodeJSONString(obj["message"]); ok && msg != "" {
			chosen.StructuredMsg = msg
		}
	}
	return chosen, true
}

type placedLogLevel struct {
	level logLevel
	fatal bool
	at    int
}

// maskQuotedSpans replaces characters inside balanced double-quoted strings and
// `='...'` single-quoted logfmt values with spaces of the same byte length in a
// single O(n) pass so header and crash-head scans ignore tokens inside quoted
// values (e.g. `msg="received INFO" level=error` or `msg='received INFO' level=error`)
// without shifting byte offsets outside quotes or disturbing prose apostrophes.
func maskQuotedSpans(s string) string {
	if !strings.ContainsAny(s, `"'`) {
		return s
	}
	b := []byte(s)
	for i := 0; i < len(b); i++ {
		quote := b[i]
		if quote != '"' && !(quote == '\'' && i > 0 && b[i-1] == '=') {
			continue
		}
		j := i + 1
		for j < len(b) {
			if b[j] == '\\' && j+1 < len(b) {
				j += 2
				continue
			}
			if b[j] == quote {
				break
			}
			j++
		}
		if j >= len(b) {
			// Unterminated quote: stop scanning immediately so truncated JSON
			// containing escaped quotes cannot go quadratic.
			break
		}
		for k := i + 1; k < j; k++ {
			b[k] = ' '
		}
		i = j
	}
	return string(b)
}

func truncateUTF16(s string, maxUnits int) string {
	units := 0
	for i, r := range s {
		w := 1
		if r > 0xFFFF {
			w = 2
		}
		if units+w > maxUnits {
			return s[:i]
		}
		units += w
	}
	return s
}

func hasValidTimestampOffset(tsPrefix string) bool {
	m := tzOffsetPattern.FindStringSubmatch(tsPrefix)
	if m == nil {
		return true
	}
	tzH, _ := strconv.Atoi(m[2])
	tzM, _ := strconv.Atoi(m[3])
	return tzH <= 23 && tzM <= 59
}

func isTimestampSepRune(r rune) bool {
	// Exact Unicode space-separator set accepted after outer timestamps in TS
	// LEADING_TIMESTAMP_RE (excludes BOM U+FEFF, line/paragraph separators, and tabs).
	switch r {
	case ' ', 0x00A0, 0x1680, 0x202F, 0x205F, 0x3000:
		return true
	}
	return r >= 0x2000 && r <= 0x200A
}

func normalizeTimestampSeparator(cur string) string {
	// Support both 1-token timestamps (`2026-12-27T10:00:00Z<sep>...`,
	// `[2026-12-27T10:00:00Z]<sep>...`) and 2-token `YYYY/MM/DD HH:MM:SS<sep>...`.
	sepIdx := -1
	if len(cur) > 19 && cur[4] == '/' && cur[7] == '/' && cur[10] == ' ' && cur[13] == ':' && cur[16] == ':' {
		sepIdx = 19
	} else {
		sepIdx = strings.IndexFunc(cur, isTimestampSepRune)
	}
	if sepIdx <= 0 || sepIdx >= len(cur) || cur[sepIdx] < 0x80 {
		return cur
	}
	var r rune
	var size int
	for _, rr := range cur[sepIdx:] {
		r = rr
		size = len(string(rr))
		break
	}
	if !isTimestampSepRune(r) {
		return cur
	}
	return cur[:sepIdx] + " " + cur[sepIdx+size:]
}

func stripUpToTwoTimestamps(rawTrimmed string) string {
	// Kubelet `--timestamps` can prepend an outer transport timestamp to a line
	// that already carries an application timestamp (e.g. before JSON, klog, or
	// CloudWatch `E!`). Strip up to two valid outer timestamps without mutating
	// JSON payloads or Istio tab-delimited columns (`<ts>\tinfo\t...`).
	cur := rawTrimmed
	for range 2 {
		candidate := normalizeTimestampSeparator(cur)
		norm := normalizeLogLine(candidate)
		if !norm.hasTimestamp {
			break
		}
		// Match JS offset validation: reject RFC3339 offsets >= 24h or >= 60m
		// that Go's time.Parse accepts (e.g. +24:00, +00:60).
		prefix := trimLogSpace(candidate[:len(candidate)-len(norm.key)])
		prefix = strings.Trim(prefix, "[]")
		if !hasValidTimestampOffset(prefix) {
			break
		}
		next := trimLogSpace(norm.key)
		if next == "" {
			break
		}
		cur = next
	}
	return cur
}

// detectLogfmtLevel scans a logfmt line once, collecting the winning level
// using the exact same field priority and textual-over-numeric preference as
// detectJSONLevel / TS selectLevelField (last duplicate key wins, matching
// parseLogfmt) and extracting msg/message for downstream diagnostic rescue.
func detectLogfmtLevel(line, maskedLine string) (placedLogLevel, string, bool) {
	if !logfmtLevelHintPattern.MatchString(maskedLine) {
		return placedLogLevel{}, "", false
	}
	type rawField struct {
		val string
		at  int
	}
	var fields map[string]rawField
	var msg string
	for offset := 0; offset < len(line); {
		m := logfmtPairPattern.FindStringSubmatchIndex(line[offset:])
		if m == nil {
			break
		}
		matchStart := offset + m[0]
		keyStart := offset + m[2]
		keyEnd := offset + m[3]
		valStart := offset + m[4]
		valEnd := offset + m[5]
		midLineAnchor := offset > 0 && m[0] == m[2]
		nextOffset := offset + m[1]
		if nextOffset <= offset {
			nextOffset = offset + 1
		}
		offset = nextOffset

		// Reject `^` matching mid-line after a previous token without whitespace
		// (e.g. `msg="a"level=error`) and pairs inside a masked quoted span.
		if midLineAnchor || maskedLine[keyStart] != line[keyStart] {
			continue
		}
		key := line[keyStart:keyEnd]
		if logfmtLevelKeys[key] {
			val := line[valStart:valEnd]
			if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
				val = val[1 : len(val)-1]
			} else {
				val = strings.TrimRight(val, ",;")
			}
			if fields == nil {
				fields = make(map[string]rawField, 2)
			}
			fields[key] = rawField{val: val, at: matchStart}
		} else if msg == "" && (key == "msg" || key == "message") {
			val := line[valStart:valEnd]
			if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
				if val[0] == '"' {
					if unq, err := strconv.Unquote(val); err == nil {
						msg = unq
						continue
					}
				}
				msg = val[1 : len(val)-1]
			} else {
				msg = val
			}
		}
	}
	if len(fields) == 0 {
		return placedLogLevel{}, "", false
	}
	var fallback placedLogLevel
	hasFallback := false
	for _, key := range jsonLevelFieldKeys {
		f, exists := fields[key]
		if !exists {
			continue
		}
		lvl, fatal, numeric, ok := normalizeLogLevelValue(f.val)
		if !ok {
			continue
		}
		if !numeric && lvl != logLevelUnknown {
			return placedLogLevel{level: lvl, fatal: fatal, at: f.at}, msg, true
		}
		if !hasFallback {
			fallback = placedLogLevel{level: lvl, fatal: fatal, at: f.at}
			hasFallback = true
		}
	}
	if hasFallback {
		return fallback, msg, true
	}
	return placedLogLevel{}, "", false
}

func detectBangLevel(ch byte) (placedLogLevel, bool) {
	switch ch {
	case 'D':
		return placedLogLevel{level: logLevelDebug, at: 0}, true
	case 'I':
		return placedLogLevel{level: logLevelInfo, at: 0}, true
	case 'W':
		return placedLogLevel{level: logLevelWarn, at: 0}, true
	case 'E':
		return placedLogLevel{level: logLevelError, at: 0}, true
	default:
		return placedLogLevel{}, false
	}
}

func detectHeaderLevel(body, head string, crashHeadStart int) (placedLogLevel, bool) {
	if m := klogHeaderPattern.FindStringSubmatch(body); m != nil {
		switch m[1] {
		case "I":
			return placedLogLevel{level: logLevelInfo, at: 0}, true
		case "W":
			return placedLogLevel{level: logLevelWarn, at: 0}, true
		case "E":
			return placedLogLevel{level: logLevelError, at: 0}, true
		case "F":
			return placedLogLevel{level: logLevelError, fatal: true, at: 0}, true
		}
	}
	if m := bangPrefixPattern.FindStringSubmatch(body); m != nil {
		return detectBangLevel(m[1][0])
	}
	if npmErrHeaderPattern.MatchString(body) {
		return placedLogLevel{level: logLevelError, at: 0}, true
	}

	var best placedLogLevel
	found := false
	consider := func(token string, at int) {
		if crashHeadStart >= 0 && at > crashHeadStart {
			return
		}
		if found && at >= best.at {
			return
		}
		if lvl, fatal, _, ok := normalizeLogLevelValue(token); ok {
			best = placedLogLevel{level: lvl, fatal: fatal, at: at}
			found = true
		}
	}

	if loc := headerTokenPattern.FindStringSubmatchIndex(head); loc != nil {
		consider(head[loc[2]:loc[3]], loc[0])
	}
	if loc := logHeaderPattern.FindStringIndex(head); loc != nil {
		consider("LOG", loc[0])
	}
	if loc := bracketedTokenPattern.FindStringSubmatchIndex(head); loc != nil {
		var token string
		if loc[2] >= 0 {
			token = head[loc[2]:loc[3]]
		} else if loc[4] >= 0 {
			token = head[loc[4]:loc[5]]
		}
		consider(token, loc[0])
	}
	if loc := tabLowerHeaderPattern.FindStringSubmatchIndex(head); loc != nil {
		consider(head[loc[2]:loc[3]], loc[0])
	}
	return best, found
}

func matchesSignalDeath(text string) bool {
	return signalDeathPattern.MatchString(text) && !signalHandlerRegistrationRe.MatchString(text)
}

func stripBareEmptyKVs(s string) string {
	// Single-pass O(n) scan: strips bare empty key=value pairs (`error=`,
	// `error=,`, `error= next_key=val`) without re-scanning from index 0.
	var b strings.Builder
	pos := 0
	copied := 0
	for pos < len(s) {
		loc := kvBareEmptyKeyPattern.FindStringIndex(s[pos:])
		if loc == nil {
			break
		}
		matchStart := pos + loc[0]
		eqEnd := pos + loc[1]
		keyStart := matchStart
		if !((s[keyStart] >= 'a' && s[keyStart] <= 'z') || (s[keyStart] >= 'A' && s[keyStart] <= 'Z')) {
			keyStart++
		} else if matchStart > 0 {
			// `^` anchored mid-string right after a non-delimiter byte (e.g. `error=error=`).
			pos = eqEnd
			continue
		}
		k := eqEnd
		for k < len(s) && (s[k] == ' ' || s[k] == '\t' || s[k] == '\r' || s[k] == '\n' || s[k] == '\f' || s[k] == '\v') {
			k++
		}
		isEmpty := false
		if k == len(s) || s[k] == ',' || s[k] == ';' || s[k] == ')' || s[k] == ']' || s[k] == '}' {
			isEmpty = true
		} else if k > eqEnd && ((s[k] >= 'a' && s[k] <= 'z') || (s[k] >= 'A' && s[k] <= 'Z') || s[k] == '_') {
			j := k + 1
			for j < len(s) && ((s[j] >= 'a' && s[j] <= 'z') || (s[j] >= 'A' && s[j] <= 'Z') || (s[j] >= '0' && s[j] <= '9') || s[j] == '_' || s[j] == '.' || s[j] == '-') {
				j++
			}
			if j < len(s) && s[j] == '=' {
				isEmpty = true
			}
		}
		if isEmpty {
			b.WriteString(s[copied:keyStart])
			b.WriteByte(' ')
			copied = eqEnd
			if k > eqEnd {
				pos = k - 1
			} else {
				pos = k
			}
		} else {
			pos = max(eqEnd, k)
		}
	}
	if copied == 0 {
		return s
	}
	b.WriteString(s[copied:])
	return b.String()
}

func sanitizeForKeywordLevel(text string) string {
	s := prometheusZeroMetricPattern.ReplaceAllString(text, " ")
	s = jsonEmptyLevelFieldPattern.ReplaceAllString(s, " ")
	s = jsonPanicBoolTruePattern.ReplaceAllString(s, " ")
	s = queryParamLevelPattern.ReplaceAllString(s, " ")
	s = stripBareEmptyKVs(s)
	s = kvEmptyValPattern.ReplaceAllString(s, " ")
	s = kvFlagOrThresholdPattern.ReplaceAllString(s, " ")
	s = benignNonFatalPattern.ReplaceAllString(s, " ")
	s = benignZeroCriticalPattern.ReplaceAllString(s, " ")
	return s
}

func detectKeywordLevel(body string) (detectedLogLevel, bool) {
	sanitized := sanitizeForKeywordLevel(body)
	if keywordFatalCaseInsensitivePattern.MatchString(sanitized) ||
		matchesSignalDeath(sanitized) ||
		keywordFatalExceptionPattern.MatchString(sanitized) ||
		standaloneExceptionClassPattern.MatchString(trimLogSpace(body)) {
		return detectedLogLevel{Level: logLevelError, Source: logLevelSourceKeyword, Fatal: true}, true
	}
	if keywordErrorPattern.MatchString(sanitized) {
		return detectedLogLevel{Level: logLevelError, Source: logLevelSourceKeyword, Fatal: false}, true
	}
	if keywordWarnPattern.MatchString(sanitized) {
		return detectedLogLevel{Level: logLevelWarn, Source: logLevelSourceKeyword, Fatal: false}, true
	}
	if keywordDebugPattern.MatchString(sanitized) {
		return detectedLogLevel{Level: logLevelDebug, Source: logLevelSourceKeyword, Fatal: false}, true
	}
	if keywordInfoPattern.MatchString(sanitized) {
		return detectedLogLevel{Level: logLevelInfo, Source: logLevelSourceKeyword, Fatal: false}, true
	}
	return detectedLogLevel{}, false
}

// detectLogLevel resolves a log line's severity using the same authoritative
// precedence as packages/k8s-ui/src/utils/log-level.ts: structured fields
// (JSON/CNPG/Pino/Monolog/logfmt), then logger headers (klog, CloudWatch/Telegraf,
// npm ERR!, console/bracketed/tab tokens), then sanitized keyword fallback.
func detectLogLevel(raw string) detectedLogLevel {
	rawTrimmed := trimLogSpace(stripANSI(raw))
	if rawTrimmed == "" {
		return detectedLogLevel{Level: logLevelUnknown, Source: logLevelSourceNone}
	}
	body := stripUpToTwoTimestamps(rawTrimmed)
	if body == "" {
		return detectedLogLevel{Level: logLevelUnknown, Source: logLevelSourceNone}
	}

	if d, ok := detectJSONLevel(body); ok {
		return d
	}

	// Normalize non-ASCII JS whitespace only on non-JSON lines so JSON string
	// contents remain untouched while RE2 `\s` matches JS RegExp `\s`.
	body = normalizeJSSpaces(body)

	maskedBody := maskQuotedSpans(body)
	// Measure the 100 UTF-16 code unit header window on the original body before
	// masking so multi-byte UTF-8 characters inside quoted values do not shrink
	// the window differently from TypeScript.
	cut := len(truncateUTF16(body, logHeaderWindow))
	head := maskedBody[:cut]
	crashHeadStart := -1
	if loc := leadingCrashHeadPattern.FindStringIndex(head); loc != nil {
		crashHeadStart = loc[0]
	}

	fromHeader, hasHeader := detectHeaderLevel(body, head, crashHeadStart)
	var fromLogfmt placedLogLevel
	var logfmtMsg string
	var hasLogfmt bool
	if body[0] != '{' {
		if candidate, msg, ok := detectLogfmtLevel(body, maskedBody); ok && (crashHeadStart < 0 || candidate.at <= crashHeadStart) {
			fromLogfmt = candidate
			logfmtMsg = msg
			hasLogfmt = true
		}
	}
	if hasLogfmt && (!hasHeader || fromLogfmt.at <= fromHeader.at) {
		res := detectedLogLevel{Level: fromLogfmt.level, Source: logLevelSourceStructured, Fatal: fromLogfmt.fatal}
		if res.Level == logLevelInfo || res.Level == logLevelWarn {
			res.StructuredMsg = logfmtMsg
		}
		return res
	}
	if hasHeader {
		return detectedLogLevel{Level: fromHeader.level, Source: logLevelSourceHeader, Fatal: fromHeader.fatal}
	}

	if d, ok := detectKeywordLevel(body); ok {
		return d
	}
	return detectedLogLevel{Level: logLevelUnknown, Source: logLevelSourceNone}
}
