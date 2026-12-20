package podlogs

import (
	"strings"

	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
	"github.com/skyhook-io/redact"
)

// ShowSecrets turns off the redaction of logs that people read
// (--show-secrets-in-logs). It is set once, before Radar serves anything. What
// AI agents read is redacted regardless.
var ShowSecrets bool

// Redactor hides the secrets in the lines of one container's log. It remembers
// the lines before, as a private key has several.
type Redactor struct {
	// Always hides secrets even with ShowSecrets, for what is written to a file
	// that people share.
	Always bool
	lines  redact.Lines
}

// Line returns a line without its timestamp, with the secrets in it hidden.
func (r *Redactor) Line(content string) string {
	if ShowSecrets && !r.Always {
		return content
	}
	return aicontext.RedactJSONLine(r.lines.Next(content))
}

// Text redacts a whole log whose lines start with a timestamp.
func (r *Redactor) Text(log string) string {
	if ShowSecrets && !r.Always {
		return log
	}
	var out strings.Builder
	out.Grow(len(log))
	for line := range strings.Lines(log) {
		text := strings.TrimSuffix(line, "\n")
		timestamp, content := ParseLine(text)
		if timestamp != "" {
			out.WriteString(timestamp)
			out.WriteByte(' ')
		}
		out.WriteString(r.Line(content))
		out.WriteString(line[len(text):])
	}
	return out.String()
}

// RedactLog redacts a whole log whose lines may start with a timestamp. Unlike
// Redactor, it can tell from a line what the lines before it are.
func RedactLog(log string) string {
	if ShowSecrets {
		return log
	}
	var timestamps, texts []string
	for line := range strings.SplitSeq(log, "\n") {
		timestamp, content := ParseLine(line)
		if timestamp != "" {
			timestamp += " "
		}
		timestamps, texts = append(timestamps, timestamp), append(texts, content)
	}
	for i, text := range aicontext.RedactLines(texts) {
		texts[i] = timestamps[i] + text
	}
	return strings.Join(texts, "\n")
}
