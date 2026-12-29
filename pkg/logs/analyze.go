package logs

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/skyhook-io/radar/pkg/redaction"
)

const (
	maxWeakRescueLineBytes = 512
	maxPromotedInfoBytes   = 4096
)

// Crash-line selection confidence tokens, in descending confidence order.
const (
	CrashLineFatalPattern    = "fatal_pattern"
	CrashLineLastMatchedLine = "last_matched_line"
	CrashLineHeaderOnly      = "traceback_header_only"
	CrashLineLogTail         = "log_tail"
)

// LogAnalysis is the pre-cap diagnostic summary of a raw container log stream.
type LogAnalysis struct {
	Filtered      FilteredLogs
	CrashLine     string
	CrashAnchor   string // Stage 2 matched crash/DNS phrase carried straight into CrashExcerptWithAnchor
	CrashLineKind string
	HasDNSSymptom bool
}

var omittedSentinelPattern = regexp.MustCompile(`^\.\.\. \(\d+ lines omitted\) \.\.\.$`)

// AnalyzeLogs runs the 5-stage diagnostic pipeline over a raw container log:
//
//  0. Redact secrets once upfront (redaction.RedactLog).
//  1. Parse each line once (timestamp, ANSI, severity, structured fields, worker).
//  2. Classify each line with shallow, orthogonal detectors -> lineEvidence + anchor.
//  3. Apply worker-scoped Python traceback / destructor context.
//  4. Deduplicate consecutive identical runs and select CrashLine + DNS pin PRE-CAP.
//  5. Render a severity-tiered 50-row excerpt in O(n) with pinned lines and omission counts.
func AnalyzeLogs(rawLogs string) LogAnalysis {
	if rawLogs == "" {
		return LogAnalysis{}
	}

	totalLines := countLogLines(rawLogs)
	allLines := splitLogLines(redaction.RedactLog(rawLogs))
	trailingFloor := computeTrailingWindowFloor(allLines)

	var ctx streamContext
	var runs []classifiedLogRun
	var curFirst, curLast normalizedLogLine
	var curEv lineEvidence
	curIsDeclaredInfo := false
	curCount := 0

	matchedLines := 0
	hasStrongMatch := false
	hasDNS := false
	firstDNSIdx := -1
	firstDNSLine := ""
	firstDNSAnchor := ""

	flushRun := func() {
		if curCount == 0 {
			return
		}
		display := curFirst
		if curEv.weakRescue {
			suffixBytes := len(formatDedupRun(normalizedLogLine{timestamp: curFirst.timestamp, hasTimestamp: curFirst.hasTimestamp}, curLast, curCount))
			budget := max(64, maxWeakRescueLineBytes-suffixBytes)
			display.raw = boundDisplayLine(curFirst, curEv.anchor, budget)
		} else if curIsDeclaredInfo && len(curFirst.raw) > maxPromotedInfoBytes {
			display.raw = boundDisplayLine(curFirst, curEv.anchor, maxPromotedInfoBytes)
		}
		runs = append(runs, classifiedLogRun{
			text:        formatDedupRun(display, curLast, curCount),
			rawLine:     curFirst.raw,
			lastRawLine: curLast.raw,
			occurrences: curCount,
			ev:          curEv,
		})
		curCount = 0
	}

	fallbackStart := max(0, len(allLines)-fallbackLines)
	fallbackTail := make([]string, 0, fallbackLines)
	fallbackDestructor := make([]bool, 0, fallbackLines)
	lastWeakTailLine := ""
	lastWeakTailAnchor := ""

	for i, line := range allLines {
		p := parseLine(line)
		ev := classifyLine(p, i >= trailingFloor)
		ctx.apply(p, &ev)

		if ev.dnsSymptom && !ev.destructor && !ev.sourceEcho {
			hasDNS = true
			if firstDNSIdx < 0 {
				firstDNSIdx = i
				firstDNSLine = line
				firstDNSAnchor = ev.anchor
			}
		}

		if i >= fallbackStart {
			fallbackTail = append(fallbackTail, line)
			fallbackDestructor = append(fallbackDestructor, ev.destructor)
			if ev.weakRescue && !ev.destructor && !ev.sourceEcho && !ev.dnsOnlyRescue {
				lastWeakTailLine = line
				lastWeakTailAnchor = ev.anchor
			}
		}

		if ev.tier == tierNone || ev.destructor {
			continue
		}

		if !ev.weakRescue && !ev.sourceEcho {
			hasStrongMatch = true
		}
		matchedLines++

		if curCount > 0 && p.norm.key == curFirst.key && p.norm.hasTimestamp == curFirst.hasTimestamp {
			curLast = p.norm
			curEv = mergeEvidence(curEv, ev)
			curCount++
			continue
		}
		flushRun()
		curFirst = p.norm
		curLast = p.norm
		curEv = ev
		curIsDeclaredInfo = p.effectiveLevel().Level == logLevelInfo
		curCount = 1
	}
	flushRun()

	// Fallback path: no strong diagnostic matches -> return last 20 raw lines
	// (optionally preceded by a bounded earlier DNS failure with omission marker).
	if !hasStrongMatch {
		deduped := deduplicateStackTraces(fallbackTail)
		if firstDNSLine != "" && !sliceContainsDNSSymptom(deduped) {
			dnsNorm := normalizeLogLine(firstDNSLine)
			pinnedDNS := boundDisplayLine(dnsNorm, firstDNSAnchor, maxWeakRescueLineBytes)
			if omitted := fallbackStart - firstDNSIdx - 1; omitted > 0 {
				deduped = append([]string{pinnedDNS, fmt.Sprintf("... (%d lines omitted) ...", omitted)}, deduped...)
			} else {
				deduped = append([]string{pinnedDNS}, deduped...)
			}
		}
		crashLine, crashKind := selectFallbackTailLine(fallbackTail, fallbackDestructor)
		crashAnchor := ""
		if lastWeakTailLine != "" {
			crashLine = lastWeakTailLine
			crashAnchor = lastWeakTailAnchor
			crashKind = CrashLineLogTail
		}
		return LogAnalysis{
			Filtered: FilteredLogs{
				Lines:        deduped,
				TotalLines:   totalLines,
				MatchedLines: 0,
				Fallback:     true,
			},
			CrashLine:     crashLine,
			CrashAnchor:   crashAnchor,
			CrashLineKind: crashKind,
			HasDNSSymptom: hasDNS,
		}
	}

	// Stage 4: pre-cap crash selection and optional DNS pin.
	pinnedIdx, crashKind := selectCrashRun(runs)
	var crashLine, crashAnchor string
	if pinnedIdx >= 0 {
		if crashKind == CrashLineLastMatchedLine {
			crashLine = runs[pinnedIdx].lastRawLine
		} else {
			crashLine = runs[pinnedIdx].rawLine
		}
		crashAnchor = runs[pinnedIdx].ev.anchor
	}
	extraPinIdx := -1
	if hasDNS && (pinnedIdx < 0 || !runs[pinnedIdx].ev.dnsSymptom) {
		for i := range runs {
			if runs[i].ev.dnsSymptom && !runs[i].ev.sourceEcho {
				extraPinIdx = i
				break
			}
		}
	}

	// Stage 5: severity-tiered 50-row rendering with pinned runs guaranteed.
	rendered := renderTieredRuns(runs, pinnedIdx, extraPinIdx)

	return LogAnalysis{
		Filtered: FilteredLogs{
			Lines:        rendered,
			TotalLines:   totalLines,
			MatchedLines: matchedLines,
			Fallback:     false,
		},
		CrashLine:     crashLine,
		CrashAnchor:   crashAnchor,
		CrashLineKind: crashKind,
		HasDNSSymptom: hasDNS,
	}
}

// SelectCrashLogLine selects the highest-confidence crash evidence line from a
// slice of already-filtered or fallback log lines using the exact same pipeline
// as AnalyzeLogs.
func SelectCrashLogLine(lines []string, fallbackOnly bool) (string, string) {
	if len(lines) == 0 {
		return "", ""
	}
	var ctx streamContext
	destructor := make([]bool, len(lines))
	if fallbackOnly {
		for i, line := range lines {
			if isOmittedLogSentinel(line) {
				ctx = streamContext{}
				continue
			}
			p := parseLine(stripDedupSuffix(line))
			ev := classifyLine(p, true)
			ctx.apply(p, &ev)
			destructor[i] = ev.destructor
		}
		return selectFallbackTailLine(lines, destructor)
	}

	runs := make([]classifiedLogRun, 0, len(lines))
	for i, line := range lines {
		if isOmittedLogSentinel(line) {
			ctx = streamContext{}
			continue
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		p := parseLine(stripDedupSuffix(line))
		ev := classifyLine(p, true)
		ctx.apply(p, &ev)
		destructor[i] = ev.destructor
		if ev.tier == tierNone || ev.destructor {
			continue
		}
		runs = append(runs, classifiedLogRun{
			text:        line,
			rawLine:     line,
			lastRawLine: line,
			occurrences: 1,
			ev:          ev,
		})
	}
	if len(runs) == 0 {
		return selectFallbackTailLine(lines, destructor)
	}
	idx, kind := selectCrashRun(runs)
	if idx < 0 {
		return "", ""
	}
	return runs[idx].rawLine, kind
}

// selectCrashRun picks the single highest-confidence run across all pre-cap
// deduplicated runs using the unified evidenceRank ladder:
//  1. rankFatal: highest fatalStrength, earliest tie-break (fatal_pattern).
//  2. rankError: latest standalone concrete error (last_matched_line).
//  3. rankCascadeCause: latest dependency cascade quoting a substantive cause (last_matched_line).
//  4. rankWrapper: latest bare wrapper/recovered panic/app-exit line (last_matched_line).
//  5. rankWarn: latest warning — only beats a bare traceback header when it
//     appears after the header (last_matched_line).
//  6. rankBareHeader: bare traceback header (traceback_header_only).
//  7. rankWeakRescue: concrete INFO DNS or trailing-window OS rescue (last_matched_line).
//  8. rankTeardown: pure graceful shutdown / SIGTERM receipt (last_matched_line).
//  9. rankSourceEcho: fallback matched line (last_matched_line).
func selectCrashRun(runs []classifiedLogRun) (int, string) {
	bestFatalIdx := -1
	var bestFatalStrength fatalStrength

	lastErrorIdx := -1
	lastCascadeCauseIdx := -1
	lastWrapperIdx := -1
	lastWarnIdx := -1
	lastTeardownIdx := -1
	lastWeakIdx := -1
	lastBareHeaderIdx := -1
	lastSourceEchoIdx := -1

	for i := range runs {
		ev := runs[i].ev
		switch ev.rank() {
		case rankFatal:
			if bestFatalIdx < 0 || ev.fatalStrength > bestFatalStrength {
				bestFatalIdx = i
				bestFatalStrength = ev.fatalStrength
			}
		case rankError:
			lastErrorIdx = i
		case rankCascadeCause:
			lastCascadeCauseIdx = i
		case rankWrapper:
			lastWrapperIdx = i
		case rankWarn:
			lastWarnIdx = i
		case rankTeardown:
			lastTeardownIdx = i
		case rankWeakRescue:
			lastWeakIdx = i
		case rankBareHeader:
			lastBareHeaderIdx = i
		case rankSourceEcho:
			lastSourceEchoIdx = i
		}
	}

	switch {
	case bestFatalIdx >= 0:
		return bestFatalIdx, CrashLineFatalPattern
	case lastErrorIdx >= 0:
		return lastErrorIdx, CrashLineLastMatchedLine
	case lastCascadeCauseIdx >= 0:
		return lastCascadeCauseIdx, CrashLineLastMatchedLine
	case lastWrapperIdx >= 0:
		return lastWrapperIdx, CrashLineLastMatchedLine
	case lastWarnIdx >= 0 && (lastBareHeaderIdx < 0 || lastWarnIdx > lastBareHeaderIdx):
		return lastWarnIdx, CrashLineLastMatchedLine
	case lastBareHeaderIdx >= 0:
		return lastBareHeaderIdx, CrashLineHeaderOnly
	case lastWarnIdx >= 0:
		return lastWarnIdx, CrashLineLastMatchedLine
	case lastWeakIdx >= 0:
		return lastWeakIdx, CrashLineLastMatchedLine
	case lastTeardownIdx >= 0:
		return lastTeardownIdx, CrashLineLastMatchedLine
	case lastSourceEchoIdx >= 0:
		return lastSourceEchoIdx, CrashLineLastMatchedLine
	default:
		return -1, ""
	}
}

// CrashExcerpt bounds line to maxRunes while keeping the winning crash or DNS
// signal visible and ensuring secrets are never half-cut.
func CrashExcerpt(line string, maxRunes int) string {
	return CrashExcerptWithAnchor(line, "", maxRunes)
}

// CrashExcerptWithAnchor bounds line to maxRunes using an already-computed
// Stage 2 anchor when available (avoiding re-classification), falling back to
// classifyLine only when anchor is empty.
func CrashExcerptWithAnchor(line, anchor string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(line) <= maxRunes {
		return line
	}
	// Redact upfront once before slicing so neither the left nor right window
	// boundary can ever split an unredacted credential.
	line = redaction.RedactKnownSecrets(line)
	if utf8.RuneCountInString(line) <= maxRunes {
		return line
	}

	if anchor == "" {
		p := parseLine(line)
		anchor = classifyLine(p, true).anchor
	}
	if anchor != "" {
		if idx := findAnchorByteOffset(line, anchor); idx >= 0 {
			// If the full first line of the diagnostic anchor (bounded at 3/4 of
			// maxRunes) already fits inside the opening prefix, preserve the start
			// of the line (`msg` / key fields) rather than shifting right into
			// trailing stack frames. Long late errors shift via windowAroundByte.
			matchRune := utf8.RuneCountInString(line[:idx])
			anchorSpan := min(utf8.RuneCountInString(firstLine(anchor)), max(48, (maxRunes*3)/4))
			if matchRune+anchorSpan <= maxRunes-1 {
				return truncateRunesSuffix(line, maxRunes)
			}
			return windowAroundByte(line, idx, maxRunes)
		}
	}
	return truncateRunesSuffix(line, maxRunes)
}

func findAnchorByteOffset(line, anchor string) int {
	if idx := strings.Index(line, anchor); idx >= 0 {
		return idx
	}
	// JSON strings may have escaped newlines/quotes in the raw line; probe a
	// UTF-8-safe prefix of the anchor before the first escaped delimiter.
	probe := anchor[:runePrefixBytes(anchor, 48)]
	if cut := strings.IndexAny(probe, "\n\"\\"); cut >= 4 {
		probe = probe[:cut]
	}
	if probe != "" {
		if idx := strings.Index(line, probe); idx >= 0 {
			return idx
		}
	}
	if off := findDNSMarkerOffset(line); off >= 0 {
		return off
	}
	return -1
}

// windowAroundByte extracts a UTF-8-safe window of at most maxRunes runes
// centered around matchByte. Caller must pass already-redacted text.
func windowAroundByte(text string, matchByte, maxRunes int) string {
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return text
	}
	matchRune := utf8.RuneCountInString(text[:min(matchByte, len(text))])
	lead := max(0, maxRunes/4)
	start := max(0, matchRune-lead)
	if start+maxRunes > len(runes) {
		start = max(0, len(runes)-maxRunes)
	}
	end := min(len(runes), start+maxRunes)
	hasPrefix := start > 0
	hasSuffix := end < len(runes)
	if hasPrefix {
		start++
	}
	if hasSuffix {
		end--
	}
	if start >= end {
		return truncateRunesSuffix(text, maxRunes)
	}
	var b strings.Builder
	if hasPrefix {
		b.WriteString("…")
	}
	b.WriteString(string(runes[start:end]))
	if hasSuffix {
		b.WriteString("…")
	}
	return b.String()
}

func truncateRunesSuffix(line string, maxRunes int) string {
	runes := []rune(line)
	if len(runes) <= maxRunes {
		return line
	}
	if maxRunes == 1 {
		return "…"
	}
	return string(runes[:maxRunes-1]) + "…"
}

func boundDisplayLine(norm normalizedLogLine, anchor string, maxBytes int) string {
	if len(norm.raw) <= maxBytes {
		return norm.raw
	}
	prefix := ""
	body := norm.raw
	if norm.hasTimestamp && len(norm.key) < len(norm.raw) {
		prefix = norm.raw[:len(norm.raw)-len(norm.key)]
		body = norm.key
	}
	availBytes := max(32, maxBytes-len(prefix))
	maxRunes := runeCapForBytes(body, availBytes)
	anchorIdx := -1
	if anchor != "" {
		anchorIdx = findAnchorByteOffset(body, anchor)
	}
	renderBody := func(limit int) string {
		if anchorIdx >= 0 {
			return windowAroundByte(body, anchorIdx, limit)
		}
		return truncateRunesSuffix(redaction.BeforeCut(body, limit), limit)
	}
	excerpt := renderBody(maxRunes)
	// Re-window cleanly if multibyte UTF-8 runes pushed byte length over budget
	// so the centered anchor stays intact instead of being chopped from the right.
	for len(prefix)+len(excerpt) > maxBytes && maxRunes > 16 {
		maxRunes = max(16, maxRunes*3/4)
		excerpt = renderBody(maxRunes)
	}
	return prefix + excerpt
}

func runeCapForBytes(s string, maxBytes int) int {
	if len(s) <= maxBytes {
		return utf8.RuneCountInString(s)
	}
	n := 0
	for i := 0; i < len(s) && i < maxBytes; {
		_, sz := utf8.DecodeRuneInString(s[i:])
		if i+sz > maxBytes {
			break
		}
		i += sz
		n++
	}
	return max(16, n)
}

func computeTrailingWindowFloor(lines []string) int {
	nonEmpty := 0
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			nonEmpty++
			if nonEmpty >= fallbackLines {
				return i
			}
		}
	}
	return 0
}

func mergeEvidence(a, b lineEvidence) lineEvidence {
	out := a
	if b.tier > out.tier {
		out.tier = b.tier
	}
	if b.fatalStrength > out.fatalStrength {
		out.fatalStrength = b.fatalStrength
		out.anchor = b.anchor
	}
	out.dnsSymptom = out.dnsSymptom || b.dnsSymptom
	out.wrapper = out.wrapper && b.wrapper
	out.cascadeCause = (out.cascadeCause || b.cascadeCause) && out.wrapper
	out.teardown = out.teardown && b.teardown
	out.bareHeader = out.bareHeader && b.bareHeader
	out.sourceEcho = out.sourceEcho && b.sourceEcho
	out.destructor = out.destructor && b.destructor
	out.weakRescue = out.weakRescue && b.weakRescue
	out.dnsOnlyRescue = out.dnsOnlyRescue && b.dnsOnlyRescue
	if out.anchor == "" {
		out.anchor = b.anchor
	}
	return out
}

func selectFallbackTailLine(lines []string, destructor []bool) (string, string) {
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" || isOmittedLogSentinel(line) {
			continue
		}
		if i < len(destructor) && destructor[i] {
			continue
		}
		return line, CrashLineLogTail
	}
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line != "" && !isOmittedLogSentinel(line) {
			return line, CrashLineLogTail
		}
	}
	return "", ""
}

func isOmittedLogSentinel(line string) bool {
	return strings.HasPrefix(line, "... (") && omittedSentinelPattern.MatchString(line)
}

func sliceContainsDNSSymptom(lines []string) bool {
	for _, l := range lines {
		if LineHasDNSSymptom(l, false) {
			return true
		}
	}
	return false
}
