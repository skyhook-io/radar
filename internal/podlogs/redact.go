package podlogs

import (
	"regexp"
	"strings"

	"github.com/skyhook-io/redact"
)

// ShowSecrets turns off the redaction of logs that people read
// (--show-secrets-in-logs). It is set once, before Radar serves anything. What
// AI agents read is redacted regardless.
var ShowSecrets bool

const hiddenLine = "[REDACTED]"

// Redactor hides the secrets in the lines of one container's log. It remembers
// whether the last line was inside a private key, which has several.
type Redactor struct {
	// Always hides secrets even with ShowSecrets, for what is written to a file
	// that people share.
	Always bool
	inKey  bool
	// keyLines is how many lines the key has had so far.
	keyLines int
	// before and after are how long the parts of the key's first line are that
	// the logger put around it.
	before, after int
	// block is a line such as "password:" whose value comes on the next lines,
	// with the ones that came so far.
	block string
}

// maxBlockLines ends a block, as every line is read together with those above.
const maxBlockLines = 20

// maxKeyLines is more than any private key has: one of 16384 bits has about 200.
// It ends a key whose last line never came.
const maxKeyLines = 250

// Line returns a line without its timestamp, with the secrets in it hidden.
func (r *Redactor) Line(content string) string {
	if ShowSecrets && !r.Always {
		return content
	}
	if r.inKey {
		r.keyLines++
		if strings.Contains(content, "-----END ") {
			r.inKey = startsKey(content)
			r.keyLines = 0
			return hiddenLine
		}
		inside := content[min(r.before, len(content)):]
		inside = strings.TrimSuffix(inside[:max(0, len(inside)-r.after)], `\n`)
		if r.keyLines <= maxKeyLines && (isKeyBody(content) || isKeyBody(inside)) {
			return hiddenLine
		}
		// The key was cut short: this line is something else.
		r.inKey = false
	}
	r.inKey, r.keyLines = startsKey(content), 0
	if r.inKey {
		r.before = strings.LastIndex(content, "-----BEGIN ")
		_, rest, _ := strings.Cut(content[r.before+len("-----BEGIN "):], "-----")
		r.after = len(strings.TrimPrefix(rest, `\n`))
	}
	return r.inBlock(content)
}

// inBlock redacts a line together with the lines above it that say what it is,
// as in a YAML document that was logged.
func (r *Redactor) inBlock(content string) string {
	above := r.block
	indented := strings.HasPrefix(content, " ") || strings.HasPrefix(content, "\t")
	switch end := strings.TrimRight(content, " "); {
	case strings.HasSuffix(end, ":") || blockScalar.MatchString(end):
		r.block = content
	case above != "" && indented && strings.Count(above, "\n") < maxBlockLines:
		r.block = above + "\n" + content
		clean := redact.Text(r.block)
		if strings.Count(clean, "\n") < strings.Count(r.block, "\n") {
			return hiddenLine // it became one with the line above
		}
		return clean[strings.LastIndexByte(clean, '\n')+1:]
	default:
		r.block = ""
	}
	return redact.Text(content)
}

// blockScalar matches the end of a YAML line such as "password: |-".
var blockScalar = regexp.MustCompile(`: *[|>][-+0-9]*$`)

// startsKey reports whether a private key starts in line and goes on after it.
func startsKey(line string) bool {
	_, header, found := strings.Cut(line[max(0, strings.LastIndex(line, "-----BEGIN ")):], "-----BEGIN ")
	if !found {
		return false
	}
	kind, rest, complete := strings.Cut(header, "-----")
	return complete && (strings.HasSuffix(kind, "PRIVATE KEY") || strings.HasSuffix(kind, "PRIVATE KEY BLOCK")) && !strings.Contains(rest, "-----END ")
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

// minKeyRun is fewer base64 characters than a line of a key has (64), and more
// than a word has. A commit hash or a path can have as many, but no capitals.
const minKeyRun = 40

// isKeyBody reports whether a line can be inside a private key: base64, also
// with what the logger puts around it, a header such as "DEK-Info:
// AES-128-CBC,…", or the empty line after those.
func isKeyBody(line string) bool {
	line = strings.TrimSpace(line)
	for _, header := range []string{"Proc-Type:", "DEK-Info:", "Version:", "Comment:", "Hash:", "Charset:", "MessageID:"} {
		if strings.HasPrefix(line, header) {
			return true
		}
	}
	run, capitals, keyLike := 0, false, false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if (c|0x20 < 'a' || c|0x20 > 'z') && (c < '0' || c > '9') && c != '+' && c != '/' && c != '=' {
			run, capitals = 0, false
			continue
		}
		run++
		capitals = capitals || c >= 'A' && c <= 'Z'
		keyLike = keyLike || capitals && run >= minKeyRun
	}
	return run == len(line) || keyLike
}
