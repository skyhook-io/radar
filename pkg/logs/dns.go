package logs

import (
	"regexp"
	"strings"
)

var (
	// Routine DNS-server query access logs (CoreDNS, Unbound, dnsmasq) at INFO/DEBUG
	// routinely record NXDOMAIN responses or `.svc` lookups during normal operation.
	dnsServerAccessLogPattern = regexp.MustCompile(`(?i)(?:"(?:A|AAAA|SRV|PTR|TXT|CNAME|SOA|NS|MX|ANY)\s+IN\s+[^"]+"\s|\bdnsmasq\[\d+\]:\s+(?:query|reply|forwarded|cached)\b|\bunbound\[\d+\]:\s+info:)`)

	dnsSimpleMarkers = []string{
		"no such host",
		"nxdomain",
		"temporary failure in name resolution",
		"name or service not known",
		"server misbehaving",
	}

	dnsFailureContextTerms = []string{
		"no such host",
		"nxdomain",
		"temporary failure",
		"name or service not known",
		"server misbehaving",
		"i/o timeout",
		"timeout",
		"timed out",
		"refused",
		"failed",
		"error",
		"dial ",
	}
)

// TextHasDNSSymptom reports whether raw text (such as a container error string
// or plain log line) contains one of the canonical DNS failure indicators.
func TextHasDNSSymptom(text string) bool {
	return findDNSMarkerOffset(text) >= 0
}

// LineHasDNSSymptom reports whether a single log line indicates a DNS failure.
// Routine INFO/DEBUG DNS-server access logs (e.g. CoreDNS logging NXDOMAIN)
// are excluded when the line is not already a matched diagnostic error.
func LineHasDNSSymptom(line string, matched bool) bool {
	p := parseLine(line)
	if p.body == "" {
		return false
	}
	has, _ := detectDNSSymptom(p, p.effectiveLevel(), matched)
	return has
}

func detectDNSSymptom(p parsedLine, eff detectedLogLevel, matched bool) (bool, string) {
	if !mayContainDNSMarker(p.body) {
		return false, ""
	}
	if isRoutineDNSServerLog(p.body, eff, matched) {
		return false, ""
	}
	// For structured records, check decoded diagnostic fields (err, stack, msg)
	// before falling back to raw body so metadata keys never false-positive.
	requireFailureForLookup := !matched && (eff.Level == logLevelInfo || eff.Level == logLevelDebug || eff.Level == logLevelUnknown)
	if p.structured.kind != structuredNone {
		for _, f := range p.fieldsForInspection() {
			if isRoutineDNSServerLog(f.text, eff, matched) {
				continue
			}
			if anchor := findDNSAnchorSubline(f.text, requireFailureForLookup); anchor != "" {
				return true, anchor
			}
		}
		return false, ""
	}
	if anchor := findDNSAnchorSubline(p.body, requireFailureForLookup); anchor != "" {
		return true, anchor
	}
	return false, ""
}

func isRoutineDNSServerLog(text string, eff detectedLogLevel, matched bool) bool {
	if eff.Level == logLevelError || eff.Level == logLevelWarn {
		return false
	}
	// Suppress routine DNS-server access logs (CoreDNS, dnsmasq, unbound)
	// regardless of whether their level came from header, keyword, or none.
	if dnsServerAccessLogPattern.MatchString(text) {
		return true
	}
	return !matched && eff.Level == logLevelDebug &&
		(eff.Source == logLevelSourceHeader || eff.Source == logLevelSourceStructured)
}

func findDNSAnchorSubline(text string, requireFailureForLookup bool) string {
	if !strings.ContainsRune(text, '\n') {
		if off := findDNSMarkerOffsetFiltered(text, requireFailureForLookup); off >= 0 {
			return strings.TrimSpace(text[off:])
		}
		return ""
	}
	for sub := range strings.SplitSeq(text, "\n") {
		if off := findDNSMarkerOffsetFiltered(sub, requireFailureForLookup); off >= 0 {
			return strings.TrimSpace(sub[off:])
		}
	}
	return ""
}

func mayContainDNSMarker(s string) bool {
	return containsASCIIFold(s, "host") ||
		containsASCIIFold(s, "nxdomain") ||
		containsASCIIFold(s, "name") ||
		containsASCIIFold(s, "misbehaving") ||
		containsASCIIFold(s, ".svc")
}

func findDNSMarkerOffset(text string) int {
	return findDNSMarkerOffsetFiltered(text, false)
}

func findDNSMarkerOffsetFiltered(text string, requireFailureForLookup bool) int {
	if text == "" || !mayContainDNSMarker(text) {
		return -1
	}
	best := -1
	for _, marker := range dnsSimpleMarkers {
		if idx := indexASCIIFold(text, marker); idx >= 0 && (best < 0 || idx < best) {
			best = idx
		}
	}
	if idx := indexASCIIFold(text, "lookup "); idx >= 0 && containsASCIIFold(text[idx:], ".svc") {
		if !requireFailureForLookup || hasDNSFailureContext(text) {
			if best < 0 || idx < best {
				best = idx
			}
		}
	}
	return best
}

func hasDNSFailureContext(text string) bool {
	for _, term := range dnsFailureContextTerms {
		if containsASCIIFold(text, term) {
			return true
		}
	}
	return false
}

// indexASCIIFold returns the byte offset of the first ASCII case-insensitive
// match of lowerNeedle inside s, or -1 if absent. Unlike strings.ToLower, it
// never alters byte lengths on invalid UTF-8 or multi-byte Unicode expansions
// (e.g. U+023A `Ⱥ`), so callers can safely slice s[idx:].
func indexASCIIFold(s, lowerNeedle string) int {
	n := len(lowerNeedle)
	if n == 0 {
		return 0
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
			return i
		}
	}
	return -1
}
