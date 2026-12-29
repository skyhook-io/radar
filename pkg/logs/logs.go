package logs

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/skyhook-io/radar/pkg/redaction"
)

// FilteredLogs contains selected, bounded log lines. Secrets are hidden before
// the lines are selected: a private key has several, and a pattern that matches
// a hidden value would tell what it is.
type FilteredLogs struct {
	Lines        []string `json:"lines"`
	TotalLines   int      `json:"totalLines"`
	MatchedLines int      `json:"matchedLines"`
	Fallback     bool     `json:"fallback"` // true if no error patterns matched, using last N raw lines
}

type logTimestampPattern struct {
	re     *regexp.Regexp
	layout string
}

var (
	// Hard process-exit crash markers (panics, Go/Rust "fatal [runtime] error:",
	// segfaults; paired with matchesSignalDeath/explicitSignalDeathPattern)
	// rescued even on lines whose logger declared INFO/LOG/DEBUG. Intentionally
	// excludes bare "fatal"/"critical" prose words so lines like "INFO all
	// critical services healthy" are never promoted.
	hardProcessExitNonSignalPattern = regexp.MustCompile(`(?i)\bpanic:|\bpanicked at\b|\bfatal(?:\s+runtime)?\s+error:|\bsegmentation fault\b`)

	// Explicit signal-death constructions (e.g. "worker terminated by SIGSEGV
	// during install", "terminated by signal SIGSEGV", "killed by signal: 11 (SIGSEGV)")
	// that unambiguously report a fatal signal even when an unrelated word like
	// "install" or "register" also appears on the line.
	explicitSignalDeathPattern = regexp.MustCompile(`(?i)(?:\b(?:terminated|killed|died|crashed|aborted|exited)\s+(?:by|with|on|from)\s+(?:signal(?::\s*\d*|\s+\d+)?\s*\(?|code\s+\d+\s*\(?)?|\breceived\s+(?:crash\s+)?signal:?\s+|\*\*\*\s+)SIG(?:SEGV|ABRT|BUS|ILL|FPE)\b`)

	// SQL statement markers used to gate single-quoted literal masking during
	// hard-crash rescue so SQL literals (`WHERE message='panic: boom'`) stay
	// suppressed while single-quoted subprocess errors (`'panic: boom'`) match.
	sqlQueryPattern = regexp.MustCompile(`(?i)\b(?:SELECT\b[^\n]*\bFROM\b|INSERT\s+INTO\b|UPDATE\b[^\n]*\bSET\b|DELETE\s+FROM\b|WHERE\b)`)

	// Concrete exception classes, canonical Python traceback headers, and
	// explicit subprocess/wrapper fatal/error prefixes rescued on declared
	// INFO/LOG/NOTICE lines (and primary message fields of structured INFO
	// records), e.g. Airflow "INFO - Traceback (most recent call last):",
	// "INFO - psql:...: ERROR: ...", "INFO - ERROR:root:...", "INFO - [FATAL] ...",
	// "INFO - fatal: ...", php-fpm "NOTICE: PHP message: PHP Parse error: ...",
	// or WildFly "INFO [stdout] ... ERROR ...". Excludes bare `ERROR`/`FATAL`
	// in prose such as "[info] received ERROR response" or "INFO all critical healthy".
	infoExceptionRescuePattern = regexp.MustCompile(`\bTraceback \(most recent call last\):|\b(?:FATAL|CRITICAL|SEVERE)(?::|\s+state\b)|\bfatal:\s|\bERROR:(?:\s|[A-Za-z_][\w.]*:)|\[(?:FATAL|CRITICAL|ERROR)\]|\bPHP (?:Fatal error|Parse error|Warning|Recoverable fatal error):|\[(?:stdout|stderr)\][^\n]*?\b(?:FATAL|ERROR|CRITICAL)\b|\bException(?:\s+in\b|:)|\bError\s*\[[A-Z0-9_-]+\]:|\b[A-Z][A-Za-z0-9_]*(?:Error|Exception)(?:\s*\[[\w-]+\])?[:)]`)

	// Always-terminal OS failure phrases rescued on declared console INFO/LOG
	// lines and CNPG Postgres records (structured JSON/logfmt INFO lines from
	// ordinary apps are excluded to avoid noisy retries in structured payloads;
	// benign startup/monitor notices are also excluded).
	infoOSRescuePattern   = regexp.MustCompile(`(?i)\b(?:address already in use|no space left on device|cannot allocate memory|read-only file system|command not found|executable file not found|out of memory)\b|(?:^|[\s:(\[])oom-kill(?:ed)?(?:$|[\s:)\],;.])`)
	benignOSInfoContextRe = regexp.MustCompile(`(?i)(?:mounted\s+as\s+read-only\s+file\s+system|oom-kill(?:ed)?\s+(?:monitor|watcher|handler)|out\s+of\s+memory\s+(?:monitor|watcher|handler)|,\s*continuing\b)`)

	rfc3339LogPrefix     = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})) (.*)$`)
	bracketedLogPrefix   = regexp.MustCompile(`^\[(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2}))\] (.*)$`)
	spaceDateLogPrefix   = regexp.MustCompile(`^(\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}) (.*)$`)
	logTimestampPatterns = []logTimestampPattern{
		{rfc3339LogPrefix, time.RFC3339Nano},
		{bracketedLogPrefix, time.RFC3339Nano},
		{spaceDateLogPrefix, "2006/01/02 15:04:05"},
	}
)

const (
	maxFilteredLines = 50
	headLines        = 30
	tailLines        = 20
	fallbackLines    = 20
)

func maskSingleQuotedSQL(s string) string {
	// Mask single-quoted SQL literals (e.g. `WHERE message='out of memory'`,
	// `WHERE message = 'panic: boom'`) without disturbing prose apostrophes
	// like `don't` or `can't`.
	if !strings.ContainsRune(s, '\'') {
		return s
	}
	b := []byte(s)
	for i := 0; i < len(b); i++ {
		if b[i] != '\'' {
			continue
		}
		if i > 0 && ((b[i-1] >= 'a' && b[i-1] <= 'z') || (b[i-1] >= 'A' && b[i-1] <= 'Z') || (b[i-1] >= '0' && b[i-1] <= '9')) {
			continue
		}
		j := i + 1
		for j < len(b) {
			if b[j] == '\\' && j+1 < len(b) {
				j += 2
				continue
			}
			if b[j] == '\'' {
				if j+1 < len(b) && b[j+1] == '\'' {
					j += 2
					continue
				}
				break
			}
			j++
		}
		if j >= len(b) {
			break
		}
		for k := i + 1; k < j; k++ {
			b[k] = ' '
		}
		i = j
	}
	return string(b)
}

var escapedWhitespaceReplacer = strings.NewReplacer(`\\`, `\\`, `\n`, " ", `\r`, " ", `\t`, " ")

func hasExplicitSignalDeath(text string) bool {
	return containsASCIIFold(text, "sig") && explicitSignalDeathPattern.MatchString(text)
}

func hasHardCrashSignal(text string, checkExplicitSig bool) bool {
	if hardProcessExitNonSignalPattern.MatchString(text) || matchesSignalDeath(text) {
		return true
	}
	return checkExplicitSig && hasExplicitSignalDeath(text)
}

func isDiagnosticLogLine(raw string) bool {
	rawTrimmed := trimLogSpace(stripANSI(raw))
	if rawTrimmed == "" {
		return false
	}
	body := stripUpToTwoTimestamps(rawTrimmed)
	if body == "" {
		return false
	}
	detected := detectLogLevelBody(body)
	// When a structured logger emitted an unrecognized level (e.g.
	// `{"level":"E","msg":"error: db down"}`), fall back to keyword severity
	// for diagnostic extraction while keeping detectLogLevel aligned with the
	// UI's `{unknown, structured}` contract.
	if detected.Source == logLevelSourceStructured && detected.Level == logLevelUnknown {
		if kw, ok := detectKeywordLevel(body); ok {
			detected = kw
		}
	}
	if detected.Level == logLevelError || detected.Level == logLevelWarn {
		return true
	}
	// Explicit signal deaths ("worker terminated by SIGSEGV during install")
	// survive unrelated "install"/"register" words that suppress bare SIGSEGV
	// handler-setup lines in detectLogLevel.
	if hasExplicitSignalDeath(body) {
		return true
	}

	// Only lines whose logger explicitly declared INFO/LOG/NOTICE/DEBUG skipped
	// keyword matching; keyword/none lines already ran detectKeywordLevel.
	isHeaderOrStructured := detected.Source == logLevelSourceStructured || detected.Source == logLevelSourceHeader
	isDebug := detected.Level == logLevelDebug
	if !isHeaderOrStructured || (detected.Level != logLevelInfo && !isDebug) {
		return false
	}

	// Rescue concrete process-exit crashes (panic:, panicked at, fatal error:,
	// segfaults, signal deaths) across both the full sanitized body (with
	// escaped \n/\r/\t normalized so multi-line JSON/logfmt payloads keep word
	// boundaries) and the decoded primary message/error fields (so unrelated
	// metadata like "stage":"install" cannot suppress a signal death in msg or
	// err). Mask single-quoted literals here only when the text looks like SQL
	// so `WHERE message='panic: boom'` stays suppressed without hiding
	// single-quoted subprocess crashes like `INFO worker stderr: 'panic: boom'`.
	bodyForHardCrash := body
	if strings.ContainsRune(bodyForHardCrash, '\\') {
		bodyForHardCrash = escapedWhitespaceReplacer.Replace(bodyForHardCrash)
	}
	sanitizedBody := sanitizeForKeywordLevel(bodyForHardCrash)
	hardBody := sanitizedBody
	if strings.ContainsRune(hardBody, '\'') && sqlQueryPattern.MatchString(hardBody) {
		hardBody = maskSingleQuotedSQL(hardBody)
	}
	if hasHardCrashSignal(hardBody, false) {
		return true
	}
	var decodedMsgSanitized string
	if detected.Source == logLevelSourceStructured {
		if detected.StructuredMsg != "" {
			decodedMsgSanitized = sanitizeForKeywordLevel(detected.StructuredMsg)
			hardMsg := decodedMsgSanitized
			if strings.ContainsRune(hardMsg, '\'') && sqlQueryPattern.MatchString(hardMsg) {
				hardMsg = maskSingleQuotedSQL(hardMsg)
			}
			if hasHardCrashSignal(hardMsg, true) {
				return true
			}
		}
		if detected.StructuredErr != "" {
			hardErr := sanitizeForKeywordLevel(detected.StructuredErr)
			if strings.ContainsRune(hardErr, '\'') && sqlQueryPattern.MatchString(hardErr) {
				hardErr = maskSingleQuotedSQL(hardErr)
			}
			if hasHardCrashSignal(hardErr, true) {
				return true
			}
		}
	}
	if isDebug {
		return false
	}

	// Softer exception/traceback/wrapper/OS rescues inspect only the primary
	// message on structured records (never unrelated nested fields) and mask
	// single-quoted literals on both structured and header lines.
	rescueText := sanitizedBody
	allowOSRescue := true
	if detected.Source == logLevelSourceStructured {
		if decodedMsgSanitized == "" {
			return false
		}
		rescueText = decodedMsgSanitized
		allowOSRescue = detected.CNPGPostgres
	}
	rescueText = maskSingleQuotedSQL(rescueText)
	if infoExceptionRescuePattern.MatchString(rescueText) {
		return true
	}
	return allowOSRescue && infoOSRescuePattern.MatchString(rescueText) && !benignOSInfoContextRe.MatchString(rescueText)
}

// FilterLogs extracts diagnostically relevant log lines (errors, warnings, panics).
// If no error patterns match, falls back to the last 20 raw lines.
func FilterLogs(rawLogs string) FilteredLogs {
	if rawLogs == "" {
		return FilteredLogs{}
	}

	totalLines := countLogLines(rawLogs)
	allLines := splitLogLines(redaction.RedactLog(rawLogs))

	// Match error/warning lines via structured/header/keyword severity detection.
	var matched []string
	for _, line := range allLines {
		if isDiagnosticLogLine(line) {
			matched = append(matched, line)
		}
	}

	if len(matched) == 0 {
		// Fallback: include last N raw lines
		start := 0
		if len(allLines) > fallbackLines {
			start = len(allLines) - fallbackLines
		}
		lines := deduplicateStackTraces(allLines[start:])
		return FilteredLogs{
			Lines:        lines,
			TotalLines:   totalLines,
			MatchedLines: 0,
			Fallback:     true,
		}
	}

	return formatMatchedLogs(totalLines, matched)
}

func formatMatchedLogs(totalLines int, matched []string) FilteredLogs {
	matchedLines := len(matched)
	runs := deduplicateLogRuns(matched, true)
	formatted := make([]string, 0, len(runs))
	if len(runs) > maxFilteredLines {
		omittedLines := 0
		for _, run := range runs[headLines : len(runs)-tailLines] {
			omittedLines += run.occurrences
		}
		truncated := make([]string, 0, maxFilteredLines+1)
		for _, run := range runs[:headLines] {
			truncated = append(truncated, run.text)
		}
		truncated = append(truncated, fmt.Sprintf("... (%d lines omitted) ...", omittedLines))
		for _, run := range runs[len(runs)-tailLines:] {
			truncated = append(truncated, run.text)
		}
		formatted = truncated
	} else {
		for _, run := range runs {
			formatted = append(formatted, run.text)
		}
	}

	// The pre-pass deliberately leaves raw duplicates for the legacy post-cap collapse.
	lines := deduplicateStackTraces(formatted)
	return FilteredLogs{
		Lines:        lines,
		TotalLines:   totalLines,
		MatchedLines: matchedLines,
		Fallback:     false,
	}
}

// FilterLogsByPattern uses pattern instead of the diagnostic filter when set.
func FilterLogsByPattern(rawLogs, pattern string) (FilteredLogs, error) {
	if strings.TrimSpace(pattern) == "" {
		return FilterLogs(rawLogs), nil
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return FilteredLogs{}, err
	}
	totalLines := countLogLines(rawLogs)
	allLines := splitLogLines(redaction.RedactLog(rawLogs))
	matched := make([]string, 0)
	for _, line := range allLines {
		if re.MatchString(line) {
			matched = append(matched, line)
		}
	}
	return formatMatchedLogs(totalLines, matched), nil
}

func splitLogLines(rawLogs string) []string {
	if rawLogs == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(rawLogs, "\n"), "\n")
}

func countLogLines(rawLogs string) int {
	if rawLogs == "" {
		return 0
	}
	return strings.Count(strings.TrimSuffix(rawLogs, "\n"), "\n") + 1
}

type normalizedLogLine struct {
	raw          string
	key          string
	timestamp    time.Time
	hasTimestamp bool
}

type deduplicatedLogRun struct {
	text        string
	occurrences int
}

func normalizeLogLine(line string) normalizedLogLine {
	for _, pattern := range logTimestampPatterns {
		match := pattern.re.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		timestamp, err := time.Parse(pattern.layout, match[1])
		if err == nil {
			return normalizedLogLine{raw: line, key: match[2], timestamp: timestamp, hasTimestamp: true}
		}
	}
	return normalizedLogLine{raw: line, key: line}
}

func deduplicateLogRuns(lines []string, timestampedOnly bool) []deduplicatedLogRun {
	if len(lines) == 0 {
		return nil
	}

	result := make([]deduplicatedLogRun, 0, len(lines))
	first := normalizeLogLine(lines[0])
	last := first
	count := 1

	flush := func() {
		text := first.raw
		if count > 1 {
			if first.hasTimestamp {
				text = fmt.Sprintf("%s (repeated ×%d, %s→%s)", first.raw, count, first.timestamp.Format("15:04:05"), last.timestamp.Format("15:04:05"))
			} else {
				text = fmt.Sprintf("%s (repeated x%d)", first.raw, count)
			}
		}
		result = append(result, deduplicatedLogRun{text: text, occurrences: count})
	}

	for _, line := range lines[1:] {
		current := normalizeLogLine(line)
		sameRun := current.key == last.key && current.hasTimestamp == last.hasTimestamp
		if timestampedOnly {
			sameRun = sameRun && current.hasTimestamp
		}
		if sameRun {
			last = current
			count++
			continue
		}
		flush()
		first = current
		last = current
		count = 1
	}
	flush()
	return result
}

// deduplicateStackTraces strips only validated timestamp prefixes before comparison.
func deduplicateStackTraces(lines []string) []string {
	runs := deduplicateLogRuns(lines, false)
	result := make([]string, 0, len(runs))
	for _, run := range runs {
		result = append(result, run.text)
	}
	return result
}
