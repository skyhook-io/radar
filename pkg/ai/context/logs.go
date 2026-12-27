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
	Lines        []string `json:"lines"`
	Tail         []string `json:"tail,omitempty"` // trailing unmatched raw lines after the last match (omitted on fallback or explicit grep)
	TotalLines   int      `json:"totalLines"`
	MatchedLines int      `json:"matchedLines"`
	Fallback     bool     `json:"fallback"` // true if no error patterns matched, using last N raw lines
}

// LogLineTier ranks diagnostic importance for bounded log selection and
// multi-pod bundle budgeting.
type LogLineTier uint8

const (
	LogTierNormal LogLineTier = iota
	LogTierWarn
	LogTierError
	LogTierFatal
)

// Crash-line selection confidence tokens returned by AnalyzeLogs and
// SelectCrashLogLine in descending order of confidence.
const (
	CrashLineFatalPattern    = "fatal_pattern"         // matched a concrete crash-class marker
	CrashLineHeaderOnly      = "traceback_header_only" // a bare traceback header matched without its informative line
	CrashLineLastMatchedLine = "last_matched_line"     // no concrete crash-class marker; latest matched line (may be a delegation wrapper, ERROR, or WARN)
	CrashLineLogTail         = "log_tail"              // nothing matched the diagnostic filter; raw tail
)

// LogAnalysis pairs the bounded FilteredLogs display excerpt with pre-cap
// diagnostic signals computed over the full redacted log stream.
type LogAnalysis struct {
	Filtered         FilteredLogs
	LineTiers        []LogLineTier // parallel to Filtered.Lines (LogTierNormal for omission sentinels / fallback)
	CrashLine        string
	CrashLineKind    string
	CrashLineIdx     int // index of CrashLine in Filtered.Lines, or -1 if absent
	HasDNSSymptom    bool
	PreserveTailHead bool // true when Filtered.Tail starts with panic/traceback head frames
}

type logTimestampPattern struct {
	re     *regexp.Regexp
	layout string
}

var (
	// Crash-class markers: runtime panics, signal deaths, and conventionally-named
	// exception classes ("Exception in thread ...", "Exception: ...",
	// "Error [ERR_MODULE_NOT_FOUND]: ...", "KeyError:", "Caused by: ...",
	// "(NoMethodError)"). Used to upgrade ERROR-level lines to LogTierFatal.
	fatalCrashLogPattern = regexp.MustCompile(`(?i)(\bpanic:|\bpanicked at\b|\bFATAL\b|\bCRITICAL\b|segmentation fault|(?-i:\bException(?:\s+in\b|:)|\bError\s*\[[A-Z0-9_-]+\]:|\b[A-Z][A-Za-z0-9_]*(?:Error|Exception)(?:\s*\[[\w-]+\])?[:)]|\bCaused by:\s*\S))`)

	// Hard process-exit crash markers (panics, Go/Rust "fatal [runtime] error:",
	// segfaults; paired with matchesSignalDeath from log_level.go) rescued even
	// on lines whose logger declared INFO/LOG/WARN/DEBUG. Intentionally excludes
	// bare "fatal"/"critical" prose words so INFO prose like "INFO all critical
	// services healthy" is never promoted.
	hardProcessExitNonSignalPattern = regexp.MustCompile(`(?i)\bpanic:|\bpanicked at\b|\bfatal(?:\s+runtime)?\s+error:|\bsegmentation fault\b`)

	// Concrete exception-class and uppercase FATAL: / FATAL state markers rescued
	// on declared INFO/LOG/WARN lines (and primary message fields of structured
	// INFO records), e.g. Airflow "INFO - ModuleNotFoundError:", supervisord
	// "INFO gave up: app entered FATAL state", "WARN db: ... FATAL: password auth failed",
	// or Node "Error [ERR_MODULE_NOT_FOUND]: ...". Excludes bare `FATAL` in
	// logger level-name lists such as `(levels: DEBUG, INFO, WARN, ERROR, FATAL)`.
	infoExceptionRescuePattern = regexp.MustCompile(`(?-i:\bFATAL(?::|\s+state\b)|\bException(?:\s+in\b|:)|\bError\s*\[[A-Z0-9_-]+\]:|\b[A-Z][A-Za-z0-9_]*(?:Error|Exception)(?:\s*\[[\w-]+\])?[:)])`)

	// Always-terminal OS failure phrases rescued on declared INFO/LOG/WARN lines
	// and CNPG Postgres records (yields to ordinary ERRORs and exception markers).
	infoOSRescuePattern       = regexp.MustCompile(`(?i)\b(?:address already in use|no space left on device|cannot allocate memory|read-only file system|command not found|executable file not found|out of memory)\b|(?:^|[\s:(\[])oom-kill(?:ed)?(?:$|[\s:)\],;.])`)
	benignOSInfoContextRe     = regexp.MustCompile(`(?i)(?:mounted\s+as\s+read-only\s+file\s+system|oom-kill(?:ed)?\s+(?:monitor|watcher|handler)|out\s+of\s+memory\s+(?:monitor|watcher|handler)|,\s*continuing\b)`)
	workerPrefixPattern       = regexp.MustCompile(`^((?:\([^)\n]+\)|\[[^\]\n]+\]):?\s+)`)
	sourceLocBracketPattern   = regexp.MustCompile(`^\[[^\]\n]+\.[A-Za-z0-9_]+:\d+\]$`)
	indentedStackFramePattern = regexp.MustCompile(`^(?:\s+at\s+\S|\t+at\s+\S|\s+File\s+"|goroutine\s+\d+\s+\[|created by\s+\S)`)

	// Lowercase info/debug logger prefixes (e.g. Unbound
	// "[1790720767] unbound[7:0] info: ... NXDOMAIN", syslog
	// "Dec 27 12:00:00 host unbound[7:0] info: ... NXDOMAIN", or
	// "info query returned NXDOMAIN") used to suppress routine DNS server
	// NXDOMAIN logs in LineHasDNSSymptom without matching hostnames like info.default.svc.
	lowercaseInfoPrefixPattern = regexp.MustCompile(`(?i)^(?:(?:\S+\s+){0,6}(?:info|debug):|(?:\S+\s+)?(?:info|debug)(?:\s|$))`)

	// Bare OS/network error phrases that can also appear in recovered startup
	// retry loops ("waiting for db: connection refused"). Only matched when
	// near the end of the log stream (or on a line that already carries a
	// warning/error severity marker).
	trailingOSPhrasePattern = regexp.MustCompile(`(?i)\b(?:connection refused|permission denied|no such file or directory|no such host|temporary failure in name resolution|name or service not known|server misbehaving)\b`)

	// Delegation wrapper lines that explicitly point elsewhere in the log for
	// the root cause (e.g. vLLM's "See stack trace for root cause." or "See
	// root cause above."). Demoted below concrete fatal lines so they don't
	// hide the real failure or claim fatal_pattern confidence when the real
	// error fell outside the fetched tail.
	rootCauseDelegationPattern = regexp.MustCompile(`(?i)\bsee\s+(?:the\s+)?(?:(?:stack\s*trace|traceback)(?:\s*\((?:above|below|earlier)\))?\s+for\s+(?:the\s+)?root\s+cause|root\s+cause\s+(?:above|below|earlier))\b`)

	// Python interpreter shutdown destructor header ("Exception ignored in: ...").
	// Its immediately following Traceback + exception line are shutdown noise,
	// not the process's primary crash cause.
	pythonDestructorHeaderPattern = regexp.MustCompile(`(?i)\bException ignored in:`)

	// Indented source-code / caret lines inside a logger-prefixed Python
	// destructor traceback (e.g. "[core.py:704]     self._stop()",
	// "(APIServer pid=3686)     self._stop()").
	pythonPrefixedIndentPattern = regexp.MustCompile(`(?:[\])]\s|\b(?:ERROR|WARN(?:ING)?|INFO)(?:\s+-\s+|\s*:\s+|\s))\s{2,}`)

	// Process-level fatal markers that must never be absorbed into a preceding
	// Python destructor block even if the destructor traceback was truncated.
	fatalProcessExitPattern = regexp.MustCompile(`(?i)(?:\bFATAL\b|\bpanic:|\bpanicked at\b|segmentation fault)`)

	// Python traceback source-code echo of an except clause ("except Exception:",
	// "except (ValueError, RuntimeError) as e:"), which ends with ":" but is
	// source code rather than a raised exception.
	pythonExceptClausePattern = regexp.MustCompile(`(?:^|\s)except\s+(?:(?:[A-Za-z_][A-Za-z0-9_.]*\.)?(?:Exception|[A-Z][A-Za-z0-9_]*(?:Error|Exception))|\([^)\n]*(?:Exception|[A-Z][A-Za-z0-9_]*(?:Error|Exception))[^)\n]*\))(?:\s+as\s+[A-Za-z_][A-Za-z0-9_]*)?:\s*$`)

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
	maxFilteredLines       = 50
	maxRenderedLines       = maxFilteredLines + 1 // matches 30 head + 1 omission sentinel + 20 tail
	headLines              = 30
	tailLines              = 20
	recentMatchedTail      = 10
	recentTailPhraseWindow = 10
	fallbackLines          = 20
	tailHeadLines          = 10
	tailEndLines           = 10
	maxTailBytes           = 8 * 1024
)

type lineClassification struct {
	tier                LogLineTier
	bareTraceback       bool
	delegationWrapper   bool
	destructorHeader    bool
	destructorNoise     bool
	explicitFatal       bool // structured/header fatal level (Pino 60, JSON fatal, CNPG FATAL, klog F, FATAL header); exits destructor tracking
	hasExplicitHeader   bool // structured/header severity present; exits unprefixed destructor tracking
	hardCrashMarker     bool // rescued panic/fatal-error/signal/segfault on INFO/LOG/DEBUG line; beats generic ERRORs/WARNs
	softExceptionMarker bool // rescued concrete exception or uppercase FATAL on INFO/WARN line; outranks ordinary ERRORs & WARNs
	softOSMarker        bool // rescued always-terminal OS failure on INFO/WARN line; yields to ordinary ERRORs & exceptions
	warnTrailingPhrase  bool // WARN promoted to Error tier via trailing OS phrase
	trailingPhraseOnly  bool
	exceptClause        bool
	dnsSymptom          bool
	authoritativeBenign bool // true when structured/header explicitly declared INFO or DEBUG
}

func maskSingleQuotedSQL(s string) string {
	// Mask single-quoted literals (e.g. SQL `WHERE message = 'out of memory'`)
	// in addition to double-quoted spans without disturbing prose apostrophes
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

func hasHardCrashSignal(text string) bool {
	return hardProcessExitNonSignalPattern.MatchString(text) || matchesSignalDeath(text)
}

func classifyLogLine(raw string, inTrailingWindow bool) lineClassification {
	cleanRaw := stripANSI(raw)
	norm := normalizeLogLine(cleanRaw)
	body := trimLogSpace(norm.key)
	if body == "" {
		return lineClassification{}
	}
	var c lineClassification
	if isBareTracebackHeader(body) {
		c.tier = LogTierError
		c.bareTraceback = true
	} else {
		detected := detectLogLevel(cleanRaw)
		// When a structured logger emitted an unrecognized level (e.g.
		// `{"level":"E","msg":"error: db down"}`), fall back to keyword
		// severity for diagnostic extraction while keeping detectLogLevel
		// aligned with the UI's `{unknown, structured}` contract.
		if detected.Source == logLevelSourceStructured && detected.Level == logLevelUnknown {
			if kw, ok := detectKeywordLevel(stripUpToTwoTimestamps(trimLogSpace(cleanRaw))); ok {
				detected = kw
			}
		}
		c.hasExplicitHeader = detected.Source == logLevelSourceStructured || detected.Source == logLevelSourceHeader
		c.explicitFatal = c.hasExplicitHeader && detected.Fatal
		c.authoritativeBenign = c.hasExplicitHeader &&
			(detected.Level == logLevelInfo || detected.Level == logLevelDebug) && !detected.CNPGPostgres
		c.exceptClause = pythonExceptClausePattern.MatchString(body)
		c.delegationWrapper = rootCauseDelegationPattern.MatchString(body)
		c.destructorHeader = pythonDestructorHeaderPattern.MatchString(body)
		eligibleCrash := !c.exceptClause && !c.delegationWrapper && !c.destructorHeader
		switch detected.Level {
		case logLevelError:
			fatalCandidate := sanitizeForKeywordLevel(body)
			hasFatalMarker := fatalCrashLogPattern.MatchString(fatalCandidate) ||
				matchesSignalDeath(fatalCandidate) ||
				standaloneExceptionClassPattern.MatchString(body)
			if eligibleCrash && (detected.Fatal || hasFatalMarker) {
				c.tier = LogTierFatal
			} else {
				c.tier = LogTierError
			}
		case logLevelWarn:
			var rescueText string
			if detected.Source == logLevelSourceStructured {
				if detected.StructuredMsg != "" {
					rescueText = maskSingleQuotedSQL(maskQuotedSpans(sanitizeForKeywordLevel(detected.StructuredMsg)))
				}
			} else {
				rescueText = maskSingleQuotedSQL(maskQuotedSpans(sanitizeForKeywordLevel(body)))
			}
			if eligibleCrash && rescueText != "" && hasHardCrashSignal(rescueText) {
				c.tier = LogTierFatal
			} else if eligibleCrash && rescueText != "" && infoExceptionRescuePattern.MatchString(rescueText) {
				c.tier = LogTierError
				c.softExceptionMarker = true
			} else if eligibleCrash && rescueText != "" && infoOSRescuePattern.MatchString(rescueText) && !benignOSInfoContextRe.MatchString(rescueText) {
				c.tier = LogTierError
				c.softOSMarker = true
			} else if inTrailingWindow && trailingOSPhrasePattern.MatchString(body) {
				c.tier = LogTierError
				c.warnTrailingPhrase = true
			} else {
				c.tier = LogTierWarn
			}
		default:
			// Rescue concrete process-exit crashes (panic:, fatal error:, signal
			// deaths, segfaults) on declared INFO/LOG/DEBUG lines and primary
			// messages of structured INFO/CNPG records; rescue concrete exception
			// classes on console INFO/LOG and primary structured INFO/CNPG
			// message fields; keep DEBUG out of soft rescues.
			isDebug := detected.Level == logLevelDebug
			if eligibleCrash && detected.Source == logLevelSourceStructured && (detected.Level == logLevelInfo || isDebug) {
				if detected.StructuredMsg != "" {
					msgSanitized := maskSingleQuotedSQL(maskQuotedSpans(sanitizeForKeywordLevel(detected.StructuredMsg)))
					if hasHardCrashSignal(msgSanitized) {
						c.tier = LogTierError
						c.hardCrashMarker = true
					} else if !isDebug && infoExceptionRescuePattern.MatchString(msgSanitized) {
						c.tier = LogTierError
						c.softExceptionMarker = true
					} else if !isDebug && detected.CNPGPostgres && infoOSRescuePattern.MatchString(msgSanitized) && !benignOSInfoContextRe.MatchString(msgSanitized) {
						c.tier = LogTierError
						c.softOSMarker = true
					}
				}
			} else if detected.Source != logLevelSourceStructured || detected.Level == logLevelUnknown {
				rescueText := maskSingleQuotedSQL(maskQuotedSpans(sanitizeForKeywordLevel(body)))
				if eligibleCrash && hasHardCrashSignal(rescueText) {
					c.tier = LogTierError
					c.hardCrashMarker = true
				} else if eligibleCrash && !isDebug && infoExceptionRescuePattern.MatchString(rescueText) {
					c.tier = LogTierError
					c.softExceptionMarker = true
				} else if eligibleCrash && !isDebug && infoOSRescuePattern.MatchString(rescueText) && !benignOSInfoContextRe.MatchString(rescueText) {
					c.tier = LogTierError
					c.softOSMarker = true
				} else if (detected.Source == logLevelSourceNone || detected.Source == logLevelSourceKeyword || detected.Level == logLevelUnknown) &&
					inTrailingWindow && trailingOSPhrasePattern.MatchString(body) {
					c.tier = LogTierError
					c.trailingPhraseOnly = true
				}
			}
		}
	}
	c.dnsSymptom = LineHasDNSSymptom(body, c.tier >= LogTierWarn)
	return c
}

// destructorTracker tracks Python "Exception ignored in:" shutdown destructor
// blocks per worker/rank prefix in a single forward pass over raw (unfiltered)
// lines with bounded O(1) memory, downgrading suppressed lines to LogTierWarn
// so interleaved multi-process workers (e.g. vLLM/PyTorch `[rank0]:`/`[rank1]:`
// or `(Worker pid=5051)`/`(Worker pid=5052)`) never swallow another worker's
// real crash or prematurely end another worker's destructor block.
type destructorState struct {
	seenTraceback      bool
	tracebackHadPrefix bool
	remaining          int
	seq                uint64
}

type destructorTracker struct {
	states  map[string]*destructorState
	nextSeq uint64
}

func extractWorkerKey(body string) string {
	m := workerPrefixPattern.FindStringSubmatch(body)
	if m == nil {
		return ""
	}
	tag := strings.TrimSpace(m[1])
	// Exclude changing per-line bracketed timestamps (`[2026-09-29 ...]`,
	// `[1790720767]`) and source-location tags (`[core.py:704]`) so lines from
	// the same destructor block keep sharing key "".
	if len(tag) >= 2 && tag[0] == '[' {
		inner := tag[1:]
		if len(inner) > 0 && inner[0] >= '0' && inner[0] <= '9' {
			return ""
		}
		if sourceLocBracketPattern.MatchString(strings.TrimSuffix(tag, ":")) {
			return ""
		}
	}
	return tag
}

func stripWorkerKeyPrefix(normKey, key string) string {
	if key == "" {
		return normKey
	}
	if rest, ok := strings.CutPrefix(normKey, key); ok {
		if strings.HasPrefix(rest, " ") {
			return rest[1:]
		}
		return rest
	}
	return normKey
}

func (d *destructorTracker) apply(raw string, info *lineClassification) {
	suppress := func() {
		info.destructorNoise = true
		info.bareTraceback = false
		info.hardCrashMarker = false
		info.softExceptionMarker = false
		info.softOSMarker = false
		if info.tier > LogTierWarn {
			info.tier = LogTierWarn
		}
	}
	cleanRaw := stripANSI(raw)
	normKey := normalizeLogLine(cleanRaw).key
	body := strings.TrimSpace(normKey)
	key := extractWorkerKey(body)
	if info.destructorHeader {
		suppress()
		if d.states == nil {
			d.states = make(map[string]*destructorState, 4)
		}
		if len(d.states) >= 16 && d.states[key] == nil {
			// Deterministically evict the oldest active key (including key "").
			var oldestKey string
			var oldestSeq uint64
			hasOldest := false
			for k, v := range d.states {
				if !hasOldest || v.seq < oldestSeq {
					oldestKey = k
					oldestSeq = v.seq
					hasOldest = true
				}
			}
			if hasOldest {
				delete(d.states, oldestKey)
			}
		}
		d.nextSeq++
		d.states[key] = &destructorState{remaining: 40, seq: d.nextSeq}
		return
	}
	if len(d.states) == 0 {
		return
	}
	st := d.states[key]
	if st == nil {
		return
	}
	st.remaining--
	if st.remaining < 0 || body == "" {
		delete(d.states, key)
		return
	}
	// Never absorb an independent process-exit fatal (panic/FATAL/signal death/
	// klog F, structured Pino 60 / JSON fatal / CNPG FATAL) or a delegation
	// wrapper into a preceding destructor block.
	if info.delegationWrapper || info.explicitFatal || fatalProcessExitPattern.MatchString(body) || matchesSignalDeath(body) {
		delete(d.states, key)
		return
	}
	if !st.seenTraceback {
		if info.bareTraceback {
			payload := strings.TrimSpace(stripWorkerKeyPrefix(body, key))
			st.tracebackHadPrefix = !strings.HasPrefix(payload, "Traceback ")
			suppress()
			st.seenTraceback = true
			return
		}
		if info.tier == LogTierFatal {
			suppress()
		}
		delete(d.states, key)
		return
	}
	if st.tracebackHadPrefix {
		if strings.Contains(body, `File "`) || pythonPrefixedIndentPattern.MatchString(body) {
			suppress()
			return
		}
	} else {
		// An authoritative logger header (e.g. uvicorn `ERROR:    RuntimeError`)
		// cannot belong to an unprefixed Python destructor block; close without
		// suppressing it.
		if info.hasExplicitHeader {
			delete(d.states, key)
			return
		}
		payload := stripWorkerKeyPrefix(normKey, key)
		if strings.HasPrefix(payload, "  ") || strings.HasPrefix(payload, "\t") {
			suppress()
			return
		}
	}
	suppress()
	delete(d.states, key)
}

// LineHasDNSSymptom reports whether a single redacted log line or event text
// indicates a DNS resolution failure. Matched warning/error lines may trigger
// on generic lookup/.svc or NXDOMAIN tokens; unmatched lines ignore INFO/DEBUG
// logs (such as healthy CoreDNS/Unbound NXDOMAIN access logs and optional
// telemetry notes) and successful lookup logs.
func LineHasDNSSymptom(line string, matched bool) bool {
	body := strings.TrimSpace(normalizeLogLine(stripANSI(line)).key)
	if body == "" {
		return false
	}
	low := strings.ToLower(body)
	if !matched && !strings.Contains(low, "server can't find") {
		detected := detectLogLevel(body)
		if (detected.Level == logLevelInfo || detected.Level == logLevelDebug) &&
			(detected.Source == logLevelSourceStructured || detected.Source == logLevelSourceHeader) {
			return false
		}
		if lowercaseInfoPrefixPattern.MatchString(body) {
			return false
		}
	}
	if strings.Contains(low, "no such host") ||
		strings.Contains(low, "temporary failure in name resolution") ||
		strings.Contains(low, "name or service not known") ||
		strings.Contains(low, "server misbehaving") {
		return true
	}
	if strings.Contains(low, "lookup ") && strings.Contains(low, ".svc") {
		if matched {
			return true
		}
		sanitizedLow := strings.ToLower(sanitizeForKeywordLevel(body))
		if strings.Contains(sanitizedLow, "i/o timeout") ||
			strings.Contains(sanitizedLow, "timed out") ||
			strings.Contains(sanitizedLow, "refused") ||
			strings.Contains(sanitizedLow, "failed") ||
			strings.Contains(sanitizedLow, "error") ||
			strings.Contains(sanitizedLow, "cannot") ||
			strings.Contains(sanitizedLow, "can't") ||
			strings.Contains(sanitizedLow, "unable") ||
			strings.Contains(sanitizedLow, "nxdomain") {
			return true
		}
	}
	return strings.Contains(low, "nxdomain")
}

// IsOmittedLogSentinel reports whether line is an omission placeholder inserted
// between non-contiguous log segments.
func IsOmittedLogSentinel(line string) bool {
	return OmittedLogSentinelCount(line) > 0
}

// OmittedLogSentinelCount parses the omitted line count from a sentinel
// produced by FilterLogs/AnalyzeLogs, returning 0 if line is not a sentinel.
// Digits are capped at 9 so counts never overflow int64 or exceed the 36-byte
// sentinel budget.
func OmittedLogSentinelCount(line string) int {
	const prefix = "... ("
	const suffix = " lines omitted) ..."
	if !strings.HasPrefix(line, prefix) || !strings.HasSuffix(line, suffix) {
		return 0
	}
	mid := line[len(prefix) : len(line)-len(suffix)]
	if mid == "" || len(mid) > 9 {
		return 0
	}
	n := 0
	for i := 0; i < len(mid); i++ {
		if mid[i] < '0' || mid[i] > '9' {
			return 0
		}
		n = n*10 + int(mid[i]-'0')
	}
	return n
}

// isBareTracebackHeader matches Python's "Traceback (most recent call last):"
// line (possibly timestamp- or dedup-decorated), which carries no failure
// information on its own.
func isBareTracebackHeader(line string) bool {
	const marker = "(most recent call last):"
	idx := strings.Index(line, marker)
	if idx < 0 || !strings.Contains(line[:idx], "Traceback ") {
		return false
	}
	rest := strings.TrimSpace(line[idx+len(marker):])
	return rest == "" || strings.HasPrefix(rest, "(repeated ")
}

// FilterLogs extracts diagnostically relevant log lines (panics, errors,
// warnings), preserving higher-severity failures over noisy errors/warnings
// when capped and attaching any trailing unmatched lines in Tail.
// If no diagnostic patterns match, it falls back to the last 20 raw lines.
func FilterLogs(rawLogs string) FilteredLogs {
	return AnalyzeLogs(rawLogs).Filtered
}

// AnalyzeLogs redacts rawLogs once, computes pre-cap diagnostic signals
// (CrashLine, HasDNSSymptom), and returns a bounded FilteredLogs excerpt that
// guarantees any selected CrashLine is pinned inside Filtered.Lines.
func AnalyzeLogs(rawLogs string) LogAnalysis {
	if rawLogs == "" {
		return LogAnalysis{CrashLineIdx: -1}
	}

	totalLines := countLogLines(rawLogs)
	allLines := splitLogLines(redactLog(rawLogs))

	// Determine the trailing suffix (bounded to the last recentTailPhraseWindow
	// lines) where bare OS/network/DNS phrases are eligible as terminal crash
	// evidence (not followed by ordinary non-frame output indicating recovery).
	trailingWindowStart := max(0, len(allLines)-recentTailPhraseWindow)
	trailingPhraseFloor := len(allLines)
	for i := len(allLines) - 1; i >= trailingWindowStart; i-- {
		cleanLine := stripANSI(allLines[i])
		normKey := normalizeLogLine(cleanLine).key
		body := strings.TrimSpace(normKey)
		if body == "" {
			continue
		}
		if indentedStackFramePattern.MatchString(normKey) || strings.HasPrefix(normKey, "  ") || strings.HasPrefix(normKey, "\t") {
			trailingPhraseFloor = i
			continue
		}
		detected := detectLogLevel(cleanLine)
		if detected.Level == logLevelError || detected.Level == logLevelWarn {
			trailingPhraseFloor = i
			continue
		}
		isNonBenign := detected.Level == logLevelUnknown ||
			detected.Source == logLevelSourceNone || detected.Source == logLevelSourceKeyword
		if isNonBenign && (trailingOSPhrasePattern.MatchString(body) || LineHasDNSSymptom(body, false)) {
			trailingPhraseFloor = i
			continue
		}
		break
	}

	var (
		matched                []string
		matchedInfo            []lineClassification
		lastMatchedRawIdx      = -1
		lastMatchedInfo        lineClassification
		hasStructuredMatch     bool
		lastEligiblePhraseLine string
		hasDNSSymptom          bool
		destructor             destructorTracker
	)
	for i, line := range allLines {
		eligibleTrailingPhrase := i >= trailingPhraseFloor
		info := classifyLogLine(line, eligibleTrailingPhrase)
		destructor.apply(line, &info)
		// Count DNS symptoms from matched warning/error lines or unprefixed
		// terminal DNS lines (never authoritative INFO/DEBUG lines).
		if info.dnsSymptom && (info.tier >= LogTierWarn || (!info.authoritativeBenign && eligibleTrailingPhrase)) {
			hasDNSSymptom = true
			if info.tier == LogTierNormal {
				info.tier = LogTierError
				info.trailingPhraseOnly = true
			}
		}
		if info.tier >= LogTierWarn {
			matched = append(matched, line)
			matchedInfo = append(matchedInfo, info)
			lastMatchedRawIdx = i
			lastMatchedInfo = info
			if !info.trailingPhraseOnly {
				hasStructuredMatch = true
			} else {
				lastEligiblePhraseLine = line
			}
		}
	}

	if len(matched) == 0 || !hasStructuredMatch {
		start := 0
		if len(allLines) > fallbackLines {
			start = len(allLines) - fallbackLines
		}
		lines := deduplicateStackTraces(allLines[start:])
		tiers := make([]LogLineTier, len(lines))
		crashLine, crashKind, crashIdx := selectCrashFromLines(lines, true)
		if !hasDNSSymptom {
			// Match baseline fallback visibility: any non-INFO/DEBUG DNS line
			// in the 20-line fallback (e.g. `until nslookup ...; do echo waiting`)
			// still raises HasDNSSymptom.
			for _, l := range lines {
				if LineHasDNSSymptom(l, false) {
					hasDNSSymptom = true
					break
				}
			}
		}
		if lastEligiblePhraseLine != "" {
			// Trailing bare OS/network phrase matched at the end of the log
			// without any structured severity marker: keep the full 20-line
			// raw fallback context in Lines while highlighting the eligible phrase line.
			wantKey := normalizeLogLine(lastEligiblePhraseLine).key
			for i := len(lines) - 1; i >= 0; i-- {
				candKey := normalizeLogLine(lines[i]).key
				if candKey == wantKey || strings.HasPrefix(candKey, wantKey+" (repeated ") {
					tiers[i] = LogTierError
					crashLine = strings.TrimSpace(lines[i])
					crashIdx = i
					break
				}
			}
		}
		return LogAnalysis{
			Filtered: FilteredLogs{
				Lines:        lines,
				TotalLines:   totalLines,
				MatchedLines: 0,
				Fallback:     true,
			},
			LineTiers:     tiers,
			CrashLine:     crashLine,
			CrashLineKind: crashKind,
			CrashLineIdx:  crashIdx,
			HasDNSSymptom: hasDNSSymptom,
		}
	}

	runs := deduplicateClassifiedRuns(matched, matchedInfo)
	crashRunIdx, crashKind := selectCrashRun(runs)
	var crashLine string
	if crashRunIdx >= 0 {
		crashLine = strings.TrimSpace(runs[crashRunIdx].text)
	}

	dnsPinIdx := -1
	if hasDNSSymptom {
		for i, run := range runs {
			if run.info.dnsSymptom {
				dnsPinIdx = i
				break
			}
		}
	}

	lines, lineTiers, crashLineIdx := renderTieredRuns(runs, crashRunIdx, dnsPinIdx)

	var tail []string
	preserveHead := false
	if lastMatchedRawIdx < len(allLines)-1 {
		preserveHead = lastMatchedInfo.tier == LogTierFatal || lastMatchedInfo.bareTraceback || lastMatchedInfo.hardCrashMarker || lastMatchedInfo.softExceptionMarker
		if !preserveHead && lastMatchedInfo.tier == LogTierError {
			nextBody := normalizeLogLine(stripANSI(allLines[lastMatchedRawIdx+1])).key
			if indentedStackFramePattern.MatchString(nextBody) {
				preserveHead = true
			}
		}
		tail = buildTrailingTail(allLines[lastMatchedRawIdx+1:], preserveHead)
	}

	return LogAnalysis{
		Filtered: FilteredLogs{
			Lines:        lines,
			Tail:         tail,
			TotalLines:   totalLines,
			MatchedLines: len(matched),
			Fallback:     false,
		},
		LineTiers:     lineTiers,
		CrashLine:     crashLine,
		CrashLineKind: crashKind,
		CrashLineIdx:  crashLineIdx,
		HasDNSSymptom: hasDNSSymptom,
		// Under 32 KiB multi-pod pressure, walk head-first for Go panics and
		// stack traces, but walk end-first for bare Python traceback headers so
		// Python's closing exception line survives.
		PreserveTailHead: preserveHead && !lastMatchedInfo.bareTraceback && len(tail) > 0,
	}
}

// buildTrailingTail deduplicates trailing unmatched lines in O(1) memory using
// bounded head and suffix run buffers, enforcing maxTailBytes while preserving
// explicit omission markers for any dropped middle or trailing runs.
func buildTrailingTail(trailingRaw []string, preserveHead bool) []string {
	if len(trailingRaw) == 0 {
		return nil
	}

	var (
		headRuns      []deduplicatedLogRun
		suffixRing    [fallbackLines]deduplicatedLogRun
		suffixCount   int
		totalRuns     int
		totalRawLines int
		totalBytes    int
	)
	emitRun := func(run deduplicatedLogRun) {
		if preserveHead && len(headRuns) < tailHeadLines {
			headRuns = append(headRuns, run)
		}
		suffixRing[totalRuns%fallbackLines] = run
		if suffixCount < fallbackLines {
			suffixCount++
		}
		totalRuns++
		totalRawLines += run.occurrences
		totalBytes += len(run.text) + 1
	}

	first := normalizeLogLine(trailingRaw[0])
	last := first
	count := 1
	for _, line := range trailingRaw[1:] {
		current := normalizeLogLine(line)
		if current.key == last.key && current.hasTimestamp == last.hasTimestamp {
			last = current
			count++
			continue
		}
		emitRun(deduplicatedLogRun{text: formatDedupRun(first, last, count), occurrences: count})
		first = current
		last = current
		count = 1
	}
	emitRun(deduplicatedLogRun{text: formatDedupRun(first, last, count), occurrences: count})

	// Materialize the bounded suffix runs in chronological order (<= 20 runs).
	suffixRuns := make([]deduplicatedLogRun, suffixCount)
	startSlot := 0
	if totalRuns > fallbackLines {
		startSlot = totalRuns % fallbackLines
	}
	for i := 0; i < suffixCount; i++ {
		suffixRuns[i] = suffixRing[(startSlot+i)%fallbackLines]
	}

	if preserveHead && (totalRuns > fallbackLines || totalBytes > maxTailBytes) {
		var head []string
		headBytes := 0
		headBudget := maxTailBytes / 2
		headKeptLines := 0
		for _, run := range headRuns {
			lineBytes := len(run.text) + 1
			if headBytes+lineBytes > headBudget {
				break
			}
			head = append(head, run.text)
			headBytes += lineBytes
			headKeptLines += run.occurrences
		}

		// Candidate end runs are the last tailEndLines of suffixRuns, excluding
		// any runs already included in head when totalRuns <= fallbackLines.
		endCandidates := suffixRuns
		if totalRuns <= fallbackLines {
			if len(head) < len(endCandidates) {
				endCandidates = endCandidates[len(head):]
			} else {
				endCandidates = nil
			}
		}
		if len(endCandidates) > tailEndLines {
			endCandidates = endCandidates[len(endCandidates)-tailEndLines:]
		}
		var end []string
		endBytes := 0
		// Reserve space for up to two omission markers (middle/leading + optional trailing).
		endBudget := maxTailBytes - headBytes - 72
		endKeptLines := 0
		omittedAfterEnd := 0
		for i := len(endCandidates) - 1; i >= 0; i-- {
			lineBytes := len(endCandidates[i].text) + 1
			if endBytes+lineBytes > endBudget {
				if len(end) == 0 {
					omittedAfterEnd += endCandidates[i].occurrences
					continue
				}
				break
			}
			end = append(end, endCandidates[i].text)
			endBytes += lineBytes
			endKeptLines += endCandidates[i].occurrences
		}
		slices.Reverse(end)

		if len(head) == 0 && len(end) == 0 {
			if totalRawLines > 0 {
				return []string{fmt.Sprintf("... (%d lines omitted) ...", totalRawLines)}
			}
			return nil
		}
		out := make([]string, 0, len(head)+2+len(end))
		out = append(out, head...)
		middleOmitted := totalRawLines - headKeptLines - endKeptLines - omittedAfterEnd
		if middleOmitted > 0 {
			if len(end) > 0 {
				out = append(out, fmt.Sprintf("... (%d lines omitted) ...", middleOmitted))
			} else {
				// Nothing fit in end: fold all omitted trailing lines into one
				// explicit terminal omission marker.
				omittedAfterEnd += middleOmitted
			}
		}
		out = append(out, end...)
		if omittedAfterEnd > 0 {
			out = append(out, fmt.Sprintf("... (%d lines omitted) ...", omittedAfterEnd))
		}
		return out
	}

	// Enforce maxTailBytes as a contiguous suffix so huge unmatched JSON blobs
	// cannot turn a small matched get_pod_logs response into a multi-megabyte
	// payload or silently join non-adjacent lines. Prepend/append explicit
	// omission markers whenever lines were dropped before or after kept runs.
	var kept []string
	usedBytes := 0
	keptLines := 0
	omittedAfter := 0
	for i := len(suffixRuns) - 1; i >= 0; i-- {
		lineBytes := len(suffixRuns[i].text) + 1
		reserve := 0
		if omittedAfter > 0 {
			reserve += 36
		}
		if totalRawLines > keptLines+suffixRuns[i].occurrences+omittedAfter {
			reserve += 36
		}
		if usedBytes+lineBytes+reserve > maxTailBytes {
			if len(kept) == 0 {
				omittedAfter += suffixRuns[i].occurrences
				continue
			}
			break
		}
		kept = append(kept, suffixRuns[i].text)
		usedBytes += lineBytes
		keptLines += suffixRuns[i].occurrences
	}
	if len(kept) == 0 {
		if totalRawLines > 0 {
			return []string{fmt.Sprintf("... (%d lines omitted) ...", totalRawLines)}
		}
		return nil
	}
	slices.Reverse(kept)
	omittedBefore := totalRawLines - keptLines - omittedAfter
	out := make([]string, 0, len(kept)+2)
	if omittedBefore > 0 {
		out = append(out, fmt.Sprintf("... (%d lines omitted) ...", omittedBefore))
	}
	out = append(out, kept...)
	if omittedAfter > 0 {
		out = append(out, fmt.Sprintf("... (%d lines omitted) ...", omittedAfter))
	}
	return out
}

type classifiedLogRun struct {
	text        string
	occurrences int
	info        lineClassification
}

func deduplicateClassifiedRuns(lines []string, infos []lineClassification) []classifiedLogRun {
	if len(lines) == 0 {
		return nil
	}
	result := make([]classifiedLogRun, 0, min(len(lines), 1024))
	first := normalizeLogLine(lines[0])
	firstInfo := infos[0]
	last := first
	count := 1

	flush := func() {
		result = append(result, classifiedLogRun{
			text:        formatDedupRun(first, last, count),
			occurrences: count,
			info:        firstInfo,
		})
	}

	for i := 1; i < len(lines); i++ {
		current := normalizeLogLine(lines[i])
		if current.key == last.key && current.hasTimestamp == last.hasTimestamp {
			last = current
			count++
			// Preserve crash eligibility if a later occurrence in the merged
			// run is eligible (e.g. an earlier destructor-suppressed exception
			// repeated as a real terminal crash).
			firstInfo.destructorNoise = firstInfo.destructorNoise && infos[i].destructorNoise
			firstInfo.destructorHeader = firstInfo.destructorHeader && infos[i].destructorHeader
			firstInfo.delegationWrapper = firstInfo.delegationWrapper && infos[i].delegationWrapper
			firstInfo.exceptClause = firstInfo.exceptClause && infos[i].exceptClause
			firstInfo.bareTraceback = firstInfo.bareTraceback || infos[i].bareTraceback
			firstInfo.dnsSymptom = firstInfo.dnsSymptom || infos[i].dnsSymptom
			firstInfo.explicitFatal = firstInfo.explicitFatal || infos[i].explicitFatal
			firstInfo.trailingPhraseOnly = firstInfo.trailingPhraseOnly && infos[i].trailingPhraseOnly
			firstInfo.hardCrashMarker = firstInfo.hardCrashMarker || infos[i].hardCrashMarker
			firstInfo.softExceptionMarker = firstInfo.softExceptionMarker || infos[i].softExceptionMarker
			firstInfo.softOSMarker = firstInfo.softOSMarker || infos[i].softOSMarker
			firstInfo.warnTrailingPhrase = firstInfo.warnTrailingPhrase || infos[i].warnTrailingPhrase
			if infos[i].tier > firstInfo.tier {
				firstInfo.tier = infos[i].tier
			}
			continue
		}
		flush()
		first = current
		firstInfo = infos[i]
		last = current
		count = 1
	}
	flush()
	return result
}

func selectCrashRun(runs []classifiedLogRun) (int, string) {
	fatalIdx := -1
	firstHardCrashIdx := -1
	lastHeaderIdx := -1
	lastWrapperIdx := -1
	firstSoftExceptionIdx := -1
	postHeaderSoftExceptionIdx := -1
	lastOrdinaryErrorIdx := -1
	lastSoftOSIdx := -1
	lastTrailingPhraseIdx := -1
	lastGenericMatchIdx := -1

	for i, run := range runs {
		line := strings.TrimSpace(run.text)
		if line == "" || IsOmittedLogSentinel(line) {
			continue
		}
		if run.info.bareTraceback {
			if !run.info.destructorNoise {
				lastHeaderIdx = i
				postHeaderSoftExceptionIdx = -1
			}
			continue
		}
		if run.info.exceptClause || run.info.destructorNoise {
			continue
		}
		if run.info.delegationWrapper {
			lastWrapperIdx = i
			continue
		}
		if run.info.tier == LogTierFatal {
			if fatalIdx < 0 {
				fatalIdx = i
			}
			continue
		}
		if run.info.hardCrashMarker {
			if firstHardCrashIdx < 0 {
				firstHardCrashIdx = i
			}
			continue
		}
		if run.info.softExceptionMarker {
			if firstSoftExceptionIdx < 0 {
				firstSoftExceptionIdx = i
			}
			if lastHeaderIdx >= 0 && i > lastHeaderIdx && postHeaderSoftExceptionIdx < 0 {
				postHeaderSoftExceptionIdx = i
			}
			continue
		}
		if run.info.softOSMarker {
			lastSoftOSIdx = i
			continue
		}
		if run.info.trailingPhraseOnly || run.info.warnTrailingPhrase {
			lastTrailingPhraseIdx = i
			continue
		}
		if run.info.tier >= LogTierError {
			lastOrdinaryErrorIdx = i
			lastGenericMatchIdx = i
			continue
		}
		if run.info.tier == LogTierWarn {
			lastGenericMatchIdx = i
		}
	}

	if fatalIdx >= 0 {
		return fatalIdx, CrashLineFatalPattern
	}
	if firstHardCrashIdx >= 0 {
		// Rescued hard process-exit crashes on declared-INFO/LOG/DEBUG lines
		// outrank generic ERRORs, shutdown warnings, and delegation wrappers
		// without claiming fatal_pattern.
		return firstHardCrashIdx, CrashLineLastMatchedLine
	}
	// A bare traceback header preceding a delegation wrapper belongs to that
	// wrapper (e.g. vLLM's `(APIServer) Traceback` before `See root cause
	// above.`) and must not invalidate an earlier rescued exception.
	openHeaderIdx := lastHeaderIdx
	if lastWrapperIdx > lastHeaderIdx {
		openHeaderIdx = -1
	}
	if openHeaderIdx >= 0 {
		if postHeaderSoftExceptionIdx >= 0 {
			return postHeaderSoftExceptionIdx, CrashLineLastMatchedLine
		}
	} else if firstSoftExceptionIdx >= 0 {
		return firstSoftExceptionIdx, CrashLineLastMatchedLine
	}
	if lastWrapperIdx >= 0 {
		if lastOrdinaryErrorIdx > lastWrapperIdx {
			return lastOrdinaryErrorIdx, CrashLineLastMatchedLine
		}
		return lastWrapperIdx, CrashLineLastMatchedLine
	}
	if lastOrdinaryErrorIdx <= openHeaderIdx {
		// No ordinary ERROR after the traceback header: prefer rescued terminal
		// OS failures and trailing bare OS/network phrases over generic WARNs.
		if lastSoftOSIdx > openHeaderIdx {
			return lastSoftOSIdx, CrashLineLastMatchedLine
		}
		if lastTrailingPhraseIdx > openHeaderIdx {
			return lastTrailingPhraseIdx, CrashLineLastMatchedLine
		}
	}
	if lastGenericMatchIdx > openHeaderIdx {
		return lastGenericMatchIdx, CrashLineLastMatchedLine
	}
	if openHeaderIdx >= 0 {
		return openHeaderIdx, CrashLineHeaderOnly
	}
	for i := len(runs) - 1; i >= 0; i-- {
		line := strings.TrimSpace(runs[i].text)
		if line != "" && !IsOmittedLogSentinel(line) {
			return i, CrashLineLastMatchedLine
		}
	}
	return -1, ""
}

// SelectCrashLogLine picks the highest-signal crash-evidence line from a slice
// of log lines and reports its confidence token. Used directly for unit-tested
// line slices and fallback streams; AnalyzeLogs runs the same rules pre-cap.
func SelectCrashLogLine(lines []string, unfiltered bool) (string, string) {
	line, kind, _ := selectCrashFromLines(lines, unfiltered)
	return line, kind
}

func selectCrashFromLines(lines []string, unfiltered bool) (string, string, int) {
	if unfiltered {
		for i := len(lines) - 1; i >= 0; i-- {
			line := strings.TrimSpace(lines[i])
			if line != "" && !IsOmittedLogSentinel(line) {
				return line, CrashLineLogTail, i
			}
		}
		return "", "", -1
	}
	var destructor destructorTracker
	runs := make([]classifiedLogRun, 0, len(lines))
	origIdx := make([]int, 0, len(lines))
	for i, line := range lines {
		info := classifyLogLine(line, true)
		destructor.apply(line, &info)
		if info.tier < LogTierWarn {
			continue
		}
		runs = append(runs, classifiedLogRun{
			text:        line,
			occurrences: 1,
			info:        info,
		})
		origIdx = append(origIdx, i)
	}
	if len(runs) == 0 {
		for i := len(lines) - 1; i >= 0; i-- {
			line := strings.TrimSpace(lines[i])
			if line != "" && !IsOmittedLogSentinel(line) {
				return line, CrashLineLogTail, i
			}
		}
		return "", "", -1
	}
	idx, kind := selectCrashRun(runs)
	if idx < 0 {
		return "", "", -1
	}
	return strings.TrimSpace(lines[origIdx[idx]]), kind, origIdx[idx]
}

func renderTieredRuns(runs []classifiedLogRun, pinnedIdx, extraPinIdx int) ([]string, []LogLineTier, int) {
	if len(runs) <= maxFilteredLines {
		lines := make([]string, len(runs))
		tiers := make([]LogLineTier, len(runs))
		for i, run := range runs {
			lines[i] = run.text
			tiers[i] = run.info.tier
		}
		return lines, tiers, pinnedIdx
	}

	selected := make([]bool, len(runs))
	rendered := 0 // selected count + internal gaps between selected runs
	selectedCount := 0
	minSelected := len(runs)
	maxSelected := -1

	trySelect := func(idx int) bool {
		if idx < 0 || idx >= len(runs) || selected[idx] {
			return false
		}
		delta := renderedDelta(selected, idx, selectedCount, minSelected, maxSelected)
		if rendered+delta > maxRenderedLines {
			return false
		}
		selected[idx] = true
		rendered += delta
		selectedCount++
		if idx < minSelected {
			minSelected = idx
		}
		if idx > maxSelected {
			maxSelected = idx
		}
		return true
	}

	// 1. Pin the pre-cap crash candidate (and one supporting DNS line if any)
	// so every pre-cap diagnostic signal is backed by a visible line in Lines.
	if pinnedIdx >= 0 {
		trySelect(pinnedIdx)
	}
	if extraPinIdx >= 0 && extraPinIdx != pinnedIdx {
		trySelect(extraPinIdx)
	}

	// 2. Always keep a contiguous recent tail of matched lines.
	tailStart := max(0, len(runs)-recentMatchedTail)
	for i := len(runs) - 1; i >= tailStart; i-- {
		trySelect(i)
	}

	// 3. Fill remaining budget by descending severity tier, balancing head and
	// tail within an overflowing tier so uniform ERROR streams preserve the
	// familiar head-30 / tail-20 window while middle FATALs are never evicted.
	for _, tier := range []LogLineTier{LogTierFatal, LogTierError, LogTierWarn} {
		var candidates []int
		for i, run := range runs {
			if !selected[i] && run.info.tier == tier {
				candidates = append(candidates, i)
			}
		}
		if len(candidates) == 0 {
			continue
		}
		if rendered >= maxRenderedLines {
			break
		}
		selectBalancedCandidates(candidates, tier == LogTierFatal, trySelect, func() int { return rendered }, maxRenderedLines)
	}

	// 4. Fill any single-run gaps (`leftAdj && rightAdj`, delta == 0) in
	// descending severity order so "... (1 lines omitted) ..." sentinels are
	// replaced by the actual log lines at zero net row cost.
	for _, tier := range []LogLineTier{LogTierFatal, LogTierError, LogTierWarn} {
		for i := 1; i+1 < len(runs); i++ {
			if !selected[i] && runs[i].info.tier == tier && selected[i-1] && selected[i+1] {
				trySelect(i)
			}
		}
	}

	lines := make([]string, 0, rendered)
	tiers := make([]LogLineTier, 0, rendered)
	outPinnedIdx := -1
	lastSelected := -1
	for i, run := range runs {
		if !selected[i] {
			continue
		}
		if lastSelected >= 0 && i > lastSelected+1 {
			omitted := 0
			for k := lastSelected + 1; k < i; k++ {
				omitted += runs[k].occurrences
			}
			lines = append(lines, fmt.Sprintf("... (%d lines omitted) ...", omitted))
			tiers = append(tiers, LogTierNormal)
		}
		if i == pinnedIdx {
			outPinnedIdx = len(lines)
		}
		lines = append(lines, run.text)
		tiers = append(tiers, run.info.tier)
		lastSelected = i
	}
	return lines, tiers, outPinnedIdx
}

// renderedDelta computes in O(1) the net change in rendered rows (selected
// lines plus omission sentinels between non-adjacent selected runs) if
// selected[idx] flips from false to true.
func renderedDelta(selected []bool, idx, selectedCount, minSelected, maxSelected int) int {
	leftAdj := idx > 0 && selected[idx-1]
	rightAdj := idx+1 < len(selected) && selected[idx+1]
	hasLeft := !leftAdj && selectedCount > 0 && minSelected < idx
	hasRight := !rightAdj && selectedCount > 0 && maxSelected > idx
	gapDelta := 0
	switch {
	case leftAdj && rightAdj:
		// Adjacent on both sides means idx was a single-run gap; filling it
		// removes that sentinel.
		gapDelta = -1
	case leftAdj || rightAdj:
		// Extends an existing block into a gap or boundary: no new gap.
		gapDelta = 0
	case hasLeft && hasRight:
		// Splits one existing gap into two.
		gapDelta = 1
	case hasLeft || hasRight:
		// Creates one new gap between this isolated run and the existing set.
		gapDelta = 1
	}
	return 1 + gapDelta
}

func selectBalancedCandidates(candidates []int, splitEvenly bool, trySelect func(int) bool, getRendered func() int, limit int) {
	startRendered := getRendered()
	remaining := limit - startRendered
	if remaining <= 0 {
		return
	}
	// Each isolated candidate can cost up to 2 rows (line + gap sentinel).
	if len(candidates)*2 <= remaining {
		for _, idx := range candidates {
			trySelect(idx)
		}
		return
	}
	// Allocate row budget between head and tail: even 50/50 split for fatal
	// overflow (preserving both initiating and terminal crashes), and ~30/20
	// head/tail balance for error/warn tiers accounting for the reserved tail.
	headRowBudget := remaining / 2
	if !splitEvenly {
		headRowBudget = min(headLines+1, (remaining*3)/4)
	}
	if headRowBudget < 1 {
		headRowBudget = 1
	}
	headStop := startRendered + headRowBudget
	left := 0
	for ; left < len(candidates) && getRendered() < headStop; left++ {
		trySelect(candidates[left])
	}
	for right := len(candidates) - 1; right >= left && getRendered() < limit; right-- {
		trySelect(candidates[right])
	}
}

func formatGrepMatchedLogs(totalLines int, matched []string) FilteredLogs {
	matchedLines := len(matched)
	runs := deduplicateLogRuns(matched)
	lines := make([]string, 0, min(len(runs), maxRenderedLines))
	if len(runs) > maxFilteredLines {
		omittedLines := 0
		for _, run := range runs[headLines : len(runs)-tailLines] {
			omittedLines += run.occurrences
		}
		for _, run := range runs[:headLines] {
			lines = append(lines, run.text)
		}
		lines = append(lines, fmt.Sprintf("... (%d lines omitted) ...", omittedLines))
		for _, run := range runs[len(runs)-tailLines:] {
			lines = append(lines, run.text)
		}
	} else {
		for _, run := range runs {
			lines = append(lines, run.text)
		}
	}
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
	allLines := splitLogLines(redactLog(rawLogs))
	matched := make([]string, 0)
	for _, line := range allLines {
		if re.MatchString(line) {
			matched = append(matched, line)
		}
	}
	return formatGrepMatchedLogs(totalLines, matched), nil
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
	lines := strings.Split(strings.TrimSuffix(rawLogs, "\n"), "\n")
	for i, line := range lines {
		if strings.HasSuffix(line, "\r") {
			lines[i] = strings.TrimRight(line, "\r")
		}
	}
	return lines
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

func deduplicateLogRuns(lines []string) []deduplicatedLogRun {
	if len(lines) == 0 {
		return nil
	}

	result := make([]deduplicatedLogRun, 0, min(len(lines), 1024))
	first := normalizeLogLine(lines[0])
	last := first
	count := 1

	flush := func() {
		result = append(result, deduplicatedLogRun{
			text:        formatDedupRun(first, last, count),
			occurrences: count,
		})
	}

	for _, line := range lines[1:] {
		current := normalizeLogLine(line)
		if current.key == last.key && current.hasTimestamp == last.hasTimestamp {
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
	runs := deduplicateLogRuns(lines)
	result := make([]string, 0, len(runs))
	for _, run := range runs {
		result = append(result, run.text)
	}
	return result
}
