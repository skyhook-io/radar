package context

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/skyhook-io/redact"
)

// FilteredLogs contains selected, bounded log lines. Secrets are hidden before
// the lines are selected: a private key has several, and a pattern that matches
// a hidden value would tell what it is.
type FilteredLogs struct {
	Lines           []string `json:"lines"`
	TotalLines      int      `json:"totalLines"`
	MatchedLines    int      `json:"matchedLines"`
	Fallback        bool     `json:"fallback"` // true if no error patterns matched, using last N raw lines
	AllMatchedLines []string `json:"-"`        // full deduplicated matched lines before head/tail capping
}

type logTimestampPattern struct {
	re     *regexp.Regexp
	layout string
}

var (
	// Beyond level words and structured-log levels: `panicked at` is Rust's
	// stable panic marker; SIG*/segmentation fault mark signal deaths; the
	// case-sensitive class alternative catches conventionally-named exception
	// finals ("KeyError: ...", "Caused by: java.net.ConnectException: ...",
	// "(NoMethodError)") that carry no standalone level word — case-sensitive
	// so lowercase prose such as "an error:" never matches.
	errorPatterns        = regexp.MustCompile(`(?i)(\bERROR\b|\bFATAL\b|\bWARN(?:ING)?\b|\bException\b|\bpanic:|\bpanicked at\b|\bTraceback\b|\bCRITICAL\b|\bSIG(?:SEGV|ABRT|BUS|ILL|FPE)\b|segmentation fault|"level"\s*:\s*"(?:error|fatal|warn)"|(?-i:\b[A-Z][A-Za-z]*(?:Error|Exception)[:)]))`)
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

// FilterLogs extracts diagnostically relevant log lines (errors, warnings, panics).
// If no error patterns match, falls back to the last 20 raw lines.
func FilterLogs(rawLogs string) FilteredLogs {
	if rawLogs == "" {
		return FilteredLogs{}
	}

	totalLines := countLogLines(rawLogs)
	allLines := splitLogLines(redactLog(rawLogs))

	// Match error/warning patterns
	var matched []string
	for _, line := range allLines {
		if errorPatterns.MatchString(line) {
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

	allMatched := make([]string, 0, len(runs))
	for _, run := range runs {
		allMatched = append(allMatched, run.text)
	}

	// The pre-pass deliberately leaves raw duplicates for the legacy post-cap collapse.
	lines := deduplicateStackTraces(formatted)
	return FilteredLogs{
		Lines:           lines,
		TotalLines:      totalLines,
		MatchedLines:    matchedLines,
		Fallback:        false,
		AllMatchedLines: allMatched,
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
	allLines := splitLogLines(redactLog(rawLogs))
	matched := make([]string, 0)
	for _, line := range allLines {
		if re.MatchString(line) {
			matched = append(matched, line)
		}
	}
	return formatMatchedLogs(totalLines, matched), nil
}

// RedactLines hides the secrets in the lines of a log, which have no timestamps.
// There are as many lines after it.
func RedactLines(lines []string) []string {
	clean := strings.Split(redact.Text(strings.Join(lines, "\n")), "\n")
	if len(clean) == len(lines) {
		return redactJSONLines(clean)
	}
	// A secret with several lines became one. Line by line, it keeps them.
	var byLine redact.Lines
	each := make([]string, len(lines))
	for i, line := range lines {
		each[i] = byLine.Next(line)
	}
	clean = strings.Split(redact.Text(strings.Join(each, "\n")), "\n")
	if len(clean) >= len(lines) {
		return redactJSONLines(clean[:len(lines)])
	}
	// That misses a Secret whose kind comes after its data. What is the same in
	// both tells which lines became one.
	var out []string
	for len(clean) > 0 {
		skip, at := nextSame(each[len(out):], clean)
		out = append(out, clean[:skip]...)
		for range at - skip {
			out = append(out, HiddenValue)
		}
		clean = clean[skip:]
		if len(clean) > 0 {
			out, clean = append(out, clean[0]), clean[1:]
		}
	}
	for len(out) < len(lines) {
		out = append(out, HiddenValue)
	}
	return redactJSONLines(out)
}

// RedactJSONLine hides what else is a secret in a redacted line of a log that is
// a JSON object. As an object, it tells that the "-a" in a list of arguments
// belongs to redis-cli, or that a value is that of the name after it. Objects
// without a list, a value or an object in them tell no more than their text, and are not worth the time.
func RedactJSONLine(line string) string {
	if !strings.ContainsRune(line, '[') && !strings.Contains(line, "alue") && strings.Count(line, "{") < 2 {
		return line
	}
	if text := strings.TrimSpace(line); len(text) < 2 || text[0] != '{' || text[len(text)-1] != '}' {
		return line
	}
	return string(RedactJSON([]byte(line)))
}

func redactJSONLines(lines []string) []string {
	for i, line := range lines {
		lines[i] = RedactJSONLine(line)
	}
	return lines
}

// nextSame returns the index of the first line of clean that is also in lines, and
// where it is there. clean is lines after some runs of them became one line.
func nextSame(lines, clean []string) (inClean, inLines int) {
	fewer := len(lines) - len(clean)
	for i, line := range clean {
		if k := slices.Index(lines[i:i+fewer+1], line); k >= 0 {
			return i, i + k
		}
	}
	return len(clean), len(clean)
}

// redactLog is RedactSecrets for a log, whose lines may each start with the
// timestamp that Kubernetes adds. What the lines say belongs together without it.
func redactLog(raw string) string {
	if first, _, _ := strings.Cut(raw, "\n"); !rfc3339LogPrefix.MatchString(first) {
		return strings.Join(redactJSONLines(strings.Split(RedactSecrets(raw), "\n")), "\n")
	}
	var timestamps, texts []string
	for line := range strings.SplitSeq(raw, "\n") {
		timestamp := ""
		if m := rfc3339LogPrefix.FindStringSubmatchIndex(line); m != nil {
			timestamp, line = line[:m[4]], line[m[4]:]
		}
		timestamps, texts = append(timestamps, timestamp), append(texts, line)
	}
	clean := RedactLines(texts)
	var out strings.Builder
	out.Grow(len(raw))
	for i, text := range clean {
		if i > 0 {
			out.WriteByte('\n')
		}
		out.WriteString(timestamps[i])
		out.WriteString(redactBase64Secrets(text, nil))
	}
	return out.String()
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
