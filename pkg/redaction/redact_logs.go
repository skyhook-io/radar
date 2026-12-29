package redaction

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/skyhook-io/redact"
)

var (
	rfc3339LogPrefix  = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})) (.*)$`)
	ansiEscapePattern = regexp.MustCompile("\x1b\\[[0-9;]*[a-zA-Z]")
)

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

func mayNeedJSONRedaction(s string) bool {
	return strings.ContainsRune(s, '[') || strings.Contains(s, "alue") || strings.Count(s, "{") >= 2
}

// RedactJSONLine hides what else is a secret in a redacted line of a log that
// is or ends with a JSON object (including logger-prefixed or ANSI-wrapped JSON).
// As an object, it tells that the "-a" in a list of arguments belongs to
// redis-cli, or that a value is that of the name after it. Objects without a
// list, a value or a nested object tell no more than their text, and are not
// worth the time.
func RedactJSONLine(line string) string {
	if !strings.ContainsRune(line, '}') {
		return line
	}
	hasANSI := strings.ContainsRune(line, '\x1b')
	if !hasANSI && !mayNeedJSONRedaction(line) {
		return line
	}
	// Try matching the trailing JSON object directly first so colored prefixes
	// (`\x1b[32mINFO\x1b[0m {"args":[...]}`) preserve their ANSI formatting.
	if redacted, ok := redactJSONSuffix(line); ok {
		return redacted
	}
	if !hasANSI {
		return line
	}
	// Fall back to ANSI-stripped text when ANSI codes wrap or trail the JSON
	// object itself (`\x1b[32m{"args":[...]}\x1b[0m`).
	clean := ansiEscapePattern.ReplaceAllString(line, "")
	if !mayNeedJSONRedaction(clean) {
		return line
	}
	if redacted, ok := redactJSONSuffix(clean); ok {
		return redacted
	}
	return line
}

func redactJSONSuffix(text string) (string, bool) {
	trimmed := strings.TrimRight(text, " \t\r")
	if len(trimmed) < 2 || trimmed[len(trimmed)-1] != '}' {
		return "", false
	}
	// Preserve an optional UTF-8 BOM and leading indentation before applying
	// the bounded 256-byte prefix scan budget.
	prefixStart := 0
	if strings.HasPrefix(trimmed, "\ufeff") {
		prefixStart = len("\ufeff")
	}
	for prefixStart < len(trimmed) && (trimmed[prefixStart] == ' ' || trimmed[prefixStart] == '\t' || trimmed[prefixStart] == '\r') {
		prefixStart++
	}
	// Check at most 3 `{` candidates within 256 bytes after BOM/indent so
	// malformed or multi-brace non-JSON lines stay strictly O(n).
	for pos, attempts := prefixStart, 0; pos < len(trimmed) && attempts < 3; {
		rel := strings.IndexByte(trimmed[pos:], '{')
		if rel < 0 {
			break
		}
		start := pos + rel
		if start > prefixStart+256 {
			break
		}
		pos = start + 1
		if start > prefixStart {
			switch trimmed[start-1] {
			case ' ', '\t', '\r', ':', '=', ']', ')', '|', '>', '-':
			default:
				continue
			}
		}
		attempts++
		candidate := trimmed[start:]
		if !mayNeedJSONRedaction(candidate) {
			break
		}
		if !json.Valid([]byte(candidate)) {
			continue
		}
		redacted := string(RedactJSON([]byte(candidate)))
		if redacted != candidate {
			return trimmed[:start] + redacted, true
		}
		return "", false
	}
	return "", false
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

// RedactLog is RedactSecrets for a log, whose lines may each start with the
// timestamp that Kubernetes adds. What the lines say belongs together without it.
func RedactLog(raw string) string {
	if first, _, _ := strings.Cut(raw, "\n"); !rfc3339LogPrefix.MatchString(first) {
		lines := strings.Split(RedactSecrets(raw), "\n")
		for i, line := range lines {
			if updated := RedactJSONLine(line); updated != line {
				lines[i] = redactBase64Secrets(updated, nil)
			}
		}
		return strings.Join(lines, "\n")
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
