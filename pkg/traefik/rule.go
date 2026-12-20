// Package traefik holds pure rules about Traefik routes, shared with Radar Hub.
package traefik

import (
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// RuleHosts returns the hosts an IngressRoute match expression names in
// Host(...) and HostRegexp(...) calls: Host values lower-cased, regexps
// verbatim, de-duplicated, in order. It reads only those calls, not the full
// rule grammar, and returns nil when one is malformed or none is present, so
// a caller shows the raw rule instead. HostSNI is TCP and isn't read.
func RuleHosts(match string) []string { return ruleHosts(match, true) }

// RuleExactHosts is RuleHosts without HostRegexp patterns: the literal,
// lowercased names in Host() calls. A rule with a negation anywhere returns
// nil: telling which hosts it accepts would need the full rule grammar.
func RuleExactHosts(match string) []string {
	if hasNegation(match) {
		return nil
	}
	return ruleHosts(match, false)
}

// scanQuoted returns the index of the closing delimiter for a quoted string
// starting at start ('`' or '"'). Double-quoted strings honor backslash escapes
// (such as \" and \\); backtick strings are raw.
func scanQuoted(s string, start int) (int, bool) {
	q := s[start]
	if q == '`' {
		end := strings.IndexByte(s[start+1:], '`')
		if end < 0 {
			return -1, false
		}
		return start + 1 + end, true
	}
	for i := start + 1; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		if s[i] == '"' {
			return i, true
		}
	}
	return -1, false
}

func isIdentChar(b byte) bool {
	return unicode.IsLetter(rune(b)) || unicode.IsDigit(rune(b)) || b == '_'
}

// hasNegation reports a '!' outside quoted arguments.
func hasNegation(match string) bool {
	for i := 0; i < len(match); i++ {
		switch c := match[i]; c {
		case '`', '"':
			end, ok := scanQuoted(match, i)
			if !ok {
				return false
			}
			i = end
		case '!':
			return true
		}
	}
	return false
}

func ruleHosts(match string, withRegexp bool) []string {
	var out []string
	seen := map[string]bool{}
	for i := 0; i < len(match); {
		name, args, next, ok := nextHostCall(match, i)
		if next < 0 {
			break
		}
		if !ok {
			return nil
		}
		if name != "Host" && !withRegexp {
			i = next
			continue
		}
		for _, a := range args {
			if name == "Host" {
				a = strings.ToLower(a)
			}
			if !seen[a] {
				seen[a] = true
				out = append(out, a)
			}
		}
		i = next
	}
	return out
}

// NormalizeMatch makes equivalent match expressions compare equal for
// duplicate detection: whitespace outside quotes removed, the arguments of
// each Host/HostRegexp call sorted, and top-level ||-terms sorted.
func NormalizeMatch(match string) string {
	terms := splitTopLevel(stripSpace(match), "||")
	for i, term := range terms {
		terms[i] = sortHostArgs(term)
	}
	sort.Strings(terms)
	return strings.Join(terms, "||")
}

// nextHostCall finds the next Host( or HostRegexp( at or after i. next is -1
// when there is none; ok is false when the call is malformed.
func nextHostCall(s string, i int) (name string, args []string, next int, ok bool) {
	for ; i < len(s); i++ {
		if c := s[i]; c == '`' || c == '"' {
			end, closed := scanQuoted(s, i)
			if !closed {
				return "", nil, i, false
			}
			i = end
			continue
		}
		if i > 0 && isIdentChar(s[i-1]) {
			continue
		}
		for _, n := range []string{"HostRegexp(", "Host("} {
			if strings.HasPrefix(s[i:], n) {
				args, end, ok := readArgs(s, i+len(n))
				return strings.TrimSuffix(n, "("), args, end, ok
			}
		}
	}
	return "", nil, -1, false
}

// readArgs reads quoted, comma-separated arguments from j up to ')'.
func readArgs(s string, j int) ([]string, int, bool) {
	var args []string
	for {
		for j < len(s) && unicode.IsSpace(rune(s[j])) {
			j++
		}
		if j >= len(s) || (s[j] != '`' && s[j] != '"') {
			return nil, j, false
		}
		end, closed := scanQuoted(s, j)
		if !closed {
			return nil, len(s), false
		}
		var arg string
		if s[j] == '"' {
			unquoted, err := strconv.Unquote(s[j : end+1])
			if err != nil {
				return nil, j, false
			}
			arg = unquoted
		} else {
			arg = s[j+1 : end]
		}
		args = append(args, arg)
		j = end + 1
		for j < len(s) && unicode.IsSpace(rune(s[j])) {
			j++
		}
		if j < len(s) && s[j] == ',' {
			j++
			continue
		}
		if j < len(s) && s[j] == ')' {
			return args, j + 1, true
		}
		return nil, j, false
	}
}

func stripSpace(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '`' || c == '"' {
			end, closed := scanQuoted(s, i)
			if !closed {
				b.WriteString(s[i:])
				break
			}
			b.WriteString(s[i : end+1])
			i = end
			continue
		}
		if unicode.IsSpace(rune(c)) {
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

// splitTopLevel splits on sep outside quotes and parentheses.
func splitTopLevel(s, sep string) []string {
	var out []string
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '`' || c == '"':
			end, closed := scanQuoted(s, i)
			if !closed {
				return append(out, s[start:])
			}
			i = end
		case c == '(':
			depth++
		case c == ')':
			if depth > 0 {
				depth--
			}
		case depth == 0 && strings.HasPrefix(s[i:], sep):
			out = append(out, s[start:i])
			start = i + len(sep)
			i += len(sep) - 1
		}
	}
	return append(out, s[start:])
}

// sortHostArgs sorts the arguments of a term that is exactly one Host or
// HostRegexp call; any other term is returned unchanged.
func sortHostArgs(term string) string {
	name, args, next, ok := nextHostCall(term, 0)
	if !ok || next != len(term) || !strings.HasPrefix(term, name+"(") {
		return term
	}
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = strconv.Quote(a)
	}
	sort.Strings(quoted)
	return name + "(" + strings.Join(quoted, ",") + ")"
}
