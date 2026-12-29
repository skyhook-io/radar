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
	Fallback     bool     `json:"fallback"` // true when no strong diagnostic lines matched (returns last N raw lines, optionally preceded by a pinned earlier DNS failure)
}

type logTimestampPattern struct {
	re     *regexp.Regexp
	layout string
}

var (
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

// FilterLogs extracts diagnostically relevant log lines (panics, errors,
// warnings), preserving higher-severity failures over noisy errors/warnings
// when capped. When no strong diagnostic patterns match, falls back to the last
// 20 raw lines (optionally preceded by a pinned earlier DNS failure).
func FilterLogs(rawLogs string) FilteredLogs {
	return AnalyzeLogs(rawLogs).Filtered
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

func formatDedupRun(first, last normalizedLogLine, count int) string {
	if count <= 1 {
		return first.raw
	}
	if first.hasTimestamp {
		return fmt.Sprintf("%s (repeated ×%d, %s→%s)", first.raw, count, first.timestamp.Format("15:04:05"), last.timestamp.Format("15:04:05"))
	}
	return fmt.Sprintf("%s (repeated x%d)", first.raw, count)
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
		result = append(result, deduplicatedLogRun{text: formatDedupRun(first, last, count), occurrences: count})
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
