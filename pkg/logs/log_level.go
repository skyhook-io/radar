package logs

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
	StructuredMsg string // primary message field (msg/message/event/body) for structured INFO/DEBUG records
	StructuredErr string // primary error field (error/err) for structured INFO/DEBUG records
}

const logHeaderWindow = 100

var (
	// Matches packages/k8s-ui/src/utils/log-format.ts stripAnsi.
	ansiEscapePattern = regexp.MustCompile("\x1b\\[[0-9;]*[a-zA-Z]")
	// Full ECMA-48 CSI (parameter bytes 0x30-0x3F including `:;<=>?` for
	// colon-delimited truecolor SGR and private-mode sequences such as
	// ESC[?25l), single-line OSC (e.g. OSC 8 hyperlinks, bounded by `\n` so
	// an unclosed OSC can never swallow later lines), and 2+/nF charset
	// escapes such as ESC(B emitted by `tput sgr0`.
	ansiCSIPattern     = regexp.MustCompile("\x1b\\[[0-?]*[ -/]*[@-~]")
	ansiOSCPattern     = regexp.MustCompile("\x1b\\][^\x07\x1b\n]*(?:\x07|\x1b\\\\)")
	ansiCharsetPattern = regexp.MustCompile("\x1b[ -/]+[0-~]")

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

	jsonLevelFieldKeys = []string{"level", "level_name", "lvl", "severity", "levelname", "severityText", "log.level"}
	structuredMsgKeys  = []string{"msg", "message", "event", "body"}
	structuredErrKeys  = []string{"error", "err"}

	// Same tokenization as TS log-format.ts: quoted values (including hyphenated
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
	// "Error: invalid log level: INFO", "Outer$InnerException: check INFO logs").
	// Anchored away from `-`, `.`, `/`, `=` and requiring whitespace/EOL after `:`
	// so host:port (`svc-error:8080`), image:tag (`app-warn:v1`), and logfmt values
	// (`msg=Error:`) never override explicit logger levels.
	leadingCrashCIPattern       = regexp.MustCompile(`(?i)(?:^|[\s\[|(])(?:panic:(?:\s|$)|panicked at\b|error:(?:\s|$)|fatal(?:\s+error)?:(?:\s|$)|warn(?:ing)?:(?:\s|$))`)
	leadingExceptionHeadPattern = regexp.MustCompile(`(?:^|[\s.$|(])(?:Exception(?:\s+in\b|:(?:\s|$))|Error\s*\[[A-Z0-9_-]+\]:(?:\s|$)|[A-Z][A-Za-z0-9_]*(?:Error|Exception)(?:\s*\[[\w-]+\])?:(?:\s|$))`)

	// Keyword-level sanitization (RE2-safe; mirrors TS log-level.ts).
	jsonEmptyLevelFieldPattern  = regexp.MustCompile(`(?i)"(?:error|fatal|panic|critical|crit|exception|warn|warning|debug|info)"\s*:\s*(?:null|false|0|""|\[\]|\{\})\s*[,}]`)
	jsonPanicBoolTruePattern    = regexp.MustCompile(`(?i)"panic"\s*:\s*true\s*[,}]`)
	prometheusZeroMetricPattern = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*\{[^\n}]*\}\s+0(?:\.0+)?(?:\s|$)`)
	queryParamLevelPattern      = regexp.MustCompile(`(?i)[?&](?:error|fatal|panic|critical|crit|exception|warn|warning|debug|info)=[^\s"'&;)\]}]*`)
	kvBareEmptyKeyPattern       = regexp.MustCompile(`(?i)(?:^|[\s,;(\[{])(?:error|fatal|panic|critical|crit|exception|warn|warning|debug|info)=`)
	kvEmptyValPattern           = regexp.MustCompile(`(?i)\b(?:error|fatal|panic|critical|crit|exception|warn|warning|debug|info)\s*=\s*(?:""|''|"(?:0(?:\.0+)?%?|false|null|nil|none|<nil>|-|\[\]|\{\}|ok|n/a)"|'(?:0(?:\.0+)?%?|false|null|nil|none|<nil>|-|\[\]|\{\}|ok|n/a)'|0(?:\.0+)?%?|false|null|nil|none|<nil>|-|\[\]|\{\}|ok|n/a)(?:$|\s|[,;)\]}])`)
	goNilFieldPattern           = regexp.MustCompile(`\b[A-Za-z_]\w*:<nil>($|[\s,;)\]}])`)
	kvFlagOrThresholdPattern    = regexp.MustCompile(`(?i)(?:\b(?:panic|debug|info)\s*=\s*(?:true|1)|\b(?:critical|crit|warn|warning)\s*=\s*\d+(?:\.\d+)?%?|\berror\s*=\s*0(?:\.\d+)?%)(?:$|\s|[,;)\]}])`)
	benignNonFatalPattern       = regexp.MustCompile(`(?i)\bnon-fatal\b|\bfatal:\s*0(?:$|[\s,;)\]}])`)
	benignZeroCriticalPattern   = regexp.MustCompile(`\b0\s+critical\b|\b0\s+(?:fatal|FATAL)(?:$|[,;)\]}])`)

	// Signal-death forms: catches glog/Abseil/gunicorn/php-fpm/Go/POSIX banners
	// while excluding URL paths (`/docs/SIGSEGV`) and signal-handler setup chatter.
	signalDeathPattern          = regexp.MustCompile(`(?i)(?:^|[^/\w])SIG(?:SEGV|ABRT|BUS|ILL|FPE)\b`)
	signalHandlerRegistrationRe = regexp.MustCompile(`(?i)\b(?:signal\s+handlers?|SIG(?:SEGV|ABRT|BUS|ILL|FPE)\s+handlers?|register(?:ed|ing)?|install(?:ed|ing)?|altstack|ignori?ng|mask(?:ed|ing)?)\b`)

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

// StripANSI removes ANSI CSI, single-line OSC, charset (e.g. ESC(B)), and
// any leftover bare ESC bytes from s without altering surrounding text.
func StripANSI(s string) string {
	if !strings.ContainsRune(s, '\x1b') {
		return s
	}
	s = ansiOSCPattern.ReplaceAllString(s, "")
	s = ansiCSIPattern.ReplaceAllString(s, "")
	s = ansiCharsetPattern.ReplaceAllString(s, "")
	return strings.ReplaceAll(s, "\x1b", "")
}

func trimLogSpace(s string) string {
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), "\ufeff"))
}

func containsASCIIFold(s, lowerNeedle string) bool {
	n := len(lowerNeedle)
	if n == 0 {
		return true
	}
	for i := 0; i+n <= len(s); i++ {
		match := true
		for j := 0; j < n; j++ {
			c := s[i+j]
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			if c != lowerNeedle[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func runePrefixBytes(s string, maxRunes int) int {
	if len(s) <= maxRunes {
		return len(s)
	}
	n := 0
	for i := range s {
		if n == maxRunes {
			return i
		}
		n++
	}
	return len(s)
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
		s := strings.ToLower(strings.TrimSpace(v))
		if s == "" {
			return "", false, false, false
		}
		if allDigitsPattern.MatchString(s) {
			f, err := strconv.ParseFloat(s, 64)
			if err != nil {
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

func decodeJSONScalar(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	// Only JSON strings and numbers can carry a severity level; skip nested
	// objects, arrays, booleans, and null without decoding them.
	c := raw[0]
	if c != '"' && c != '-' && (c < '0' || c > '9') {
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

// levelFieldSelector implements the shared textual-over-numeric field selection
// rule used by both JSON and logfmt detection (preferring an explicit recognized
// textual severity name over a scale-ambiguous numeric level or unknown name).
type levelFieldSelector struct {
	chosen      placedLogLevel
	hasChosen   bool
	fallback    placedLogLevel
	hasFallback bool
}

func (s *levelFieldSelector) consider(raw any, at int) {
	if s.hasChosen || raw == nil {
		return
	}
	lvl, fatal, numeric, ok := normalizeLogLevelValue(raw)
	if !ok {
		return
	}
	if !numeric && lvl != logLevelUnknown {
		s.chosen = placedLogLevel{level: lvl, fatal: fatal, at: at}
		s.hasChosen = true
		return
	}
	if !s.hasFallback {
		s.fallback = placedLogLevel{level: lvl, fatal: fatal, at: at}
		s.hasFallback = true
	}
}

func (s *levelFieldSelector) result() (placedLogLevel, bool) {
	if s.hasChosen {
		return s.chosen, true
	}
	if s.hasFallback {
		return s.fallback, true
	}
	return placedLogLevel{}, false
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

func decodeTopLevelJSON(trimmed string) (map[string]json.RawMessage, bool) {
	if len(trimmed) < 2 || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		return nil, false
	}
	// Decode top-level object into map[string]json.RawMessage: avoids nested
	// map/slice allocations for large payload fields while preserving exact
	// case-sensitive key lookups matching JS JSON.parse.
	dec := json.NewDecoder(strings.NewReader(trimmed))
	var obj map[string]json.RawMessage
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return nil, false
	}
	// Reject concatenated JSON objects (e.g. `{"level":"info"}{"level":"error"}`)
	// to match JSON.parse in TypeScript.
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, false
	}
	return obj, true
}

func detectJSONLevel(trimmed string) (detectedLogLevel, bool) {
	obj, ok := decodeTopLevelJSON(trimmed)
	if !ok {
		return detectedLogLevel{}, false
	}
	return detectJSONLevelFromMap(obj)
}

func detectJSONLevelFromMap(obj map[string]json.RawMessage) (detectedLogLevel, bool) {
	// CloudNativePG wraps each PostgreSQL line in an instance-manager record
	// whose outer level is usually info; the database's severity is nested.
	if logger, ok := decodeJSONString(obj["logger"]); ok && logger == "postgres" {
		if msg, ok := decodeJSONString(obj["msg"]); ok && msg == "record" {
			if recRaw := obj["record"]; len(recRaw) > 0 && recRaw[0] == '{' {
				var pgRec map[string]json.RawMessage
				if err := json.Unmarshal(recRaw, &pgRec); err == nil {
					if rawSev, ok := decodeJSONString(pgRec["error_severity"]); ok {
						if mapped, exists := postgresSeverities[strings.ToUpper(strings.TrimSpace(rawSev))]; exists {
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

	var sel levelFieldSelector
	for _, key := range jsonLevelFieldKeys {
		sel.consider(decodeJSONScalar(obj[key]), 0)
	}
	sel.consider(decodeJSONScalar(nestedLevel), 0)
	picked, ok := sel.result()
	if !ok {
		return detectedLogLevel{}, false
	}
	chosen := detectedLogLevel{Level: picked.level, Source: logLevelSourceStructured, Fatal: picked.fatal}
	if chosen.Level == logLevelInfo || chosen.Level == logLevelDebug {
		for _, msgKey := range structuredMsgKeys {
			if msg, ok := decodeJSONString(obj[msgKey]); ok && msg != "" {
				chosen.StructuredMsg = msg
				break
			}
		}
		for _, errKey := range structuredErrKeys {
			if errMsg, ok := decodeJSONString(obj[errKey]); ok && errMsg != "" {
				chosen.StructuredErr = errMsg
				break
			}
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

// forEachLogfmtPair visits each unmasked logfmt `key=val` pair in `line` whose
// match starts before `limit`, rejecting mid-line `^` matches without leading
// whitespace (e.g. `msg="a"level=error`) and pairs inside masked quoted spans.
func forEachLogfmtPair(line, maskedLine string, limit int, fn func(matchStart, matchEnd, keyStart, keyEnd, valStart, valEnd int)) {
	for offset := 0; offset < limit; {
		m := logfmtPairPattern.FindStringSubmatchIndex(line[offset:])
		if m == nil {
			break
		}
		matchStart := offset + m[0]
		matchEnd := offset + m[1]
		keyStart := offset + m[2]
		keyEnd := offset + m[3]
		valStart := offset + m[4]
		valEnd := offset + m[5]
		midLineAnchor := matchStart > 0 && m[0] == m[2]
		nextOffset := matchEnd
		if nextOffset <= offset {
			nextOffset = offset + 1
		}
		offset = nextOffset

		if matchStart >= limit {
			break
		}
		if midLineAnchor || maskedLine[keyStart] != line[keyStart] {
			continue
		}
		fn(matchStart, matchEnd, keyStart, keyEnd, valStart, valEnd)
	}
}

// maskNonLevelLogfmtValues masks unquoted non-level logfmt pair values
// (`msg=[INFO]`, `msg=Error:`, `msg=java.lang.IllegalStateException:`) inside
// the header window with spaces of the same byte length so header and
// crash-head scans never mistake logfmt field values for independent logger
// headers while preserving exact byte offsets.
func maskNonLevelLogfmtValues(body, maskedBody string, cut int) string {
	head := maskedBody[:cut]
	if !strings.ContainsRune(head, '=') {
		return head
	}
	var b strings.Builder
	copied := 0
	forEachLogfmtPair(body, maskedBody, cut, func(_, matchEnd, keyStart, keyEnd, _, _ int) {
		if logfmtLevelKeys[body[keyStart:keyEnd]] {
			return
		}
		valStart := keyEnd + 1
		valEnd := min(matchEnd, cut)
		if valEnd > valStart {
			b.WriteString(maskedBody[copied:valStart])
			for range valEnd - valStart {
				b.WriteByte(' ')
			}
			copied = valEnd
		}
	})
	if copied == 0 {
		return head
	}
	if copied < cut {
		b.WriteString(maskedBody[copied:cut])
	}
	return b.String()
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

func stripUpToTwoTimestamps(rawTrimmed string) string {
	// Kubelet `--timestamps` can prepend an outer transport timestamp to a line
	// that already carries an application timestamp (e.g. before JSON, klog, or
	// CloudWatch `E!`). Strip up to two valid outer timestamps without mutating
	// JSON payloads or Istio tab-delimited columns (`<ts>\tinfo\t...`).
	cur := rawTrimmed
	for range 2 {
		norm := normalizeLogLine(cur)
		if !norm.hasTimestamp {
			break
		}
		// Reject RFC3339 offsets >= 24h or >= 60m that Go's time.Parse accepts
		// (e.g. +24:00, +00:60).
		prefix := strings.TrimSpace(cur[:len(cur)-len(norm.key)])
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

func unquoteLogfmtValue(val string) string {
	if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
		if val[0] == '"' {
			if unq, err := strconv.Unquote(val); err == nil {
				return unq
			}
		}
		return val[1 : len(val)-1]
	}
	return val
}

func keyPriority(key string, keys []string) int {
	for i, k := range keys {
		if key == k {
			return i
		}
	}
	return -1
}

// detectLogfmtLevel scans a logfmt line once, collecting the winning level
// using the exact same field priority and textual-over-numeric preference as
// detectJSONLevel / TS log-level.ts (first duplicate key wins to match Go slog)
// and extracting the highest-priority non-empty msg/message/event/body and
// error/err fields for downstream diagnostic rescue.
func detectLogfmtLevel(line, maskedLine string) (placedLogLevel, string, string, bool) {
	if !logfmtLevelHintPattern.MatchString(maskedLine) {
		return placedLogLevel{}, "", "", false
	}
	type rawField struct {
		val string
		at  int
	}
	var fields map[string]rawField
	var msg, errMsg string
	msgPrio := len(structuredMsgKeys)
	errPrio := len(structuredErrKeys)
	forEachLogfmtPair(line, maskedLine, len(line), func(matchStart, _, keyStart, keyEnd, valStart, valEnd int) {
		key := line[keyStart:keyEnd]
		if logfmtLevelKeys[key] {
			if _, exists := fields[key]; exists {
				return
			}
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
		} else if prio := keyPriority(key, structuredMsgKeys); prio >= 0 && prio < msgPrio {
			if decoded := unquoteLogfmtValue(line[valStart:valEnd]); decoded != "" {
				msg = decoded
				msgPrio = prio
			}
		} else if prio := keyPriority(key, structuredErrKeys); prio >= 0 && prio < errPrio {
			if decoded := unquoteLogfmtValue(line[valStart:valEnd]); decoded != "" {
				errMsg = decoded
				errPrio = prio
			}
		}
	})
	if len(fields) == 0 {
		return placedLogLevel{}, "", "", false
	}
	var sel levelFieldSelector
	for _, key := range jsonLevelFieldKeys {
		if f, exists := fields[key]; exists {
			sel.consider(f.val, f.at)
		}
	}
	if picked, ok := sel.result(); ok {
		return picked, msg, errMsg, true
	}
	return placedLogLevel{}, "", "", false
}

func findCrashHeadStart(head string) int {
	ci := leadingCrashCIPattern.FindStringIndex(head)
	exc := leadingExceptionHeadPattern.FindStringIndex(head)
	if ci != nil && exc != nil {
		return min(ci[0], exc[0])
	}
	if ci != nil {
		return ci[0]
	}
	if exc != nil {
		return exc[0]
	}
	return -1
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
		switch m[1] {
		case "D":
			return placedLogLevel{level: logLevelDebug, at: 0}, true
		case "I":
			return placedLogLevel{level: logLevelInfo, at: 0}, true
		case "W":
			return placedLogLevel{level: logLevelWarn, at: 0}, true
		case "E":
			return placedLogLevel{level: logLevelError, at: 0}, true
		}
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
		for k < len(s) && (s[k] == ' ' || s[k] == '\t') {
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
	s := text
	if strings.ContainsRune(s, '{') {
		s = prometheusZeroMetricPattern.ReplaceAllString(s, " ")
	}
	if strings.ContainsRune(s, '"') && strings.ContainsRune(s, ':') {
		s = jsonEmptyLevelFieldPattern.ReplaceAllString(s, " ")
		s = jsonPanicBoolTruePattern.ReplaceAllString(s, " ")
	}
	if strings.ContainsAny(s, "?&") && strings.ContainsRune(s, '=') {
		s = queryParamLevelPattern.ReplaceAllString(s, " ")
	}
	if strings.ContainsRune(s, '=') {
		s = stripBareEmptyKVs(s)
		s = kvEmptyValPattern.ReplaceAllString(s, " ")
		s = kvFlagOrThresholdPattern.ReplaceAllString(s, " ")
	}
	if strings.Contains(s, ":<nil>") {
		s = goNilFieldPattern.ReplaceAllString(s, " $1")
	}
	if containsASCIIFold(s, "fatal") {
		s = benignNonFatalPattern.ReplaceAllString(s, " ")
	}
	if containsASCIIFold(s, "critical") || containsASCIIFold(s, "fatal") {
		s = benignZeroCriticalPattern.ReplaceAllString(s, " ")
	}
	return s
}

func detectKeywordLevel(body string) (detectedLogLevel, bool) {
	sanitized := sanitizeForKeywordLevel(body)
	if keywordFatalCaseInsensitivePattern.MatchString(sanitized) ||
		matchesSignalDeath(sanitized) ||
		keywordFatalExceptionPattern.MatchString(sanitized) ||
		standaloneExceptionClassPattern.MatchString(strings.TrimSpace(body)) {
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
// Verified against the shared fixture pkg/logs/testdata/log_severity.json.
func detectLogLevel(raw string) detectedLogLevel {
	rawTrimmed := trimLogSpace(stripANSI(raw))
	if rawTrimmed == "" {
		return detectedLogLevel{Level: logLevelUnknown, Source: logLevelSourceNone}
	}
	body := stripUpToTwoTimestamps(rawTrimmed)
	if body == "" {
		return detectedLogLevel{Level: logLevelUnknown, Source: logLevelSourceNone}
	}
	return detectLogLevelBody(body)
}

func detectLogLevelBody(body string) detectedLogLevel {
	obj, _ := decodeTopLevelJSON(body)
	return detectLogLevelBodyWithJSON(body, obj)
}

func detectLogLevelBodyWithJSON(body string, jsonObj map[string]json.RawMessage) detectedLogLevel {
	if jsonObj != nil {
		if d, ok := detectJSONLevelFromMap(jsonObj); ok {
			return d
		}
	}

	maskedBody := maskQuotedSpans(body)
	cut := runePrefixBytes(body, logHeaderWindow)
	head := maskNonLevelLogfmtValues(body, maskedBody, cut)
	crashHeadStart := findCrashHeadStart(head)

	fromHeader, hasHeader := detectHeaderLevel(body, head, crashHeadStart)
	var fromLogfmt placedLogLevel
	var logfmtMsg, logfmtErr string
	var hasLogfmt bool
	if body[0] != '{' {
		if candidate, msg, errMsg, ok := detectLogfmtLevel(body, maskedBody); ok && (crashHeadStart < 0 || candidate.at <= crashHeadStart) {
			fromLogfmt = candidate
			logfmtMsg = msg
			logfmtErr = errMsg
			hasLogfmt = true
		}
	}
	if hasLogfmt && (!hasHeader || fromLogfmt.at <= fromHeader.at) {
		res := detectedLogLevel{Level: fromLogfmt.level, Source: logLevelSourceStructured, Fatal: fromLogfmt.fatal}
		if res.Level == logLevelInfo || res.Level == logLevelDebug {
			res.StructuredMsg = logfmtMsg
			res.StructuredErr = logfmtErr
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
