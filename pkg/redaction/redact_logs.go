package redaction

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/skyhook-io/redact"
)

var rfc3339LogPrefix = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})) (.*)$`)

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
// without a list, a value or a nested object tell no more than their text, and
// are not worth the time.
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
		hidePasswordsOnNextLine(lines)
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
	hidePasswordsOnNextLine(clean)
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

var (
	passwordLabelAtEnd = regexp.MustCompile(`(?i)(?:password|passwd|passphrase|(?:^|[^a-z])(pwd))["']?\s*:$`)
	terminalColor      = regexp.MustCompile("\x1b\\[[0-9;]*[a-zA-Z]")
)

// hidePasswordsOnNextLine hides a line that is a single word after a line that
// ends in "password:". The redact package leaves it, as it is mostly the output
// of a command, but an agent can do without that word. It does not hide a value
// with other words on its line, shorter than 4 bytes or ending in a colon, nor
// one after "password=", which in a list of variables is mostly empty. A path
// after "pwd:" is the working directory.
func hidePasswordsOnNextLine(lines []string) {
	afterLabel, afterPwd := false, false
	for i, line := range lines {
		if strings.Contains(line, "\x1b") {
			line = terminalColor.ReplaceAllString(line, "")
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if afterLabel && len(line) >= 4 && !strings.ContainsAny(line, " \t") && !strings.HasSuffix(line, ":") && !isJSONRecord(line) &&
			!(afterPwd && line[0] == '/') {
			lines[i] = HiddenValue
		}
		afterLabel, afterPwd = false, false
		if strings.HasSuffix(line, ":") {
			label := passwordLabelAtEnd.FindStringSubmatch(line)
			afterLabel, afterPwd = label != nil, label != nil && label[1] != ""
		}
	}
}

func isJSONRecord(line string) bool {
	return (line[0] == '{' || line[0] == '[') && json.Valid([]byte(line))
}
