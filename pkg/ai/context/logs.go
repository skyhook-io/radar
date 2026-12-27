package context

import (
	"encoding/json"
	"errors"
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
	// Crash-class markers: runtime panics, signals, and conventionally-named
	// exception classes ("Exception in thread ...", "Exception: ...",
	// "Error [ERR_MODULE_NOT_FOUND]: ...", "KeyError:", "Caused by: ...",
	// "(NoMethodError)"). Used to upgrade ERROR-level lines to LogTierFatal.
	fatalCrashLogPattern = regexp.MustCompile(`(?i)(\bpanic:|\bpanicked at\b|\bFATAL\b|\bCRITICAL\b|\bSIG(?:SEGV|ABRT|BUS|ILL|FPE)\b|segmentation fault|(?-i:\bException(?:\s+in\b|:)|\bError\s*\[[A-Z0-9_-]+\]:|\b[A-Z][A-Za-z0-9_]*(?:Error|Exception)(?:\s*\[[\w-]+\])?[:)]|\bCaused by:\s*\S))`)

	// Hard process-exit crash markers (panics, Go/Rust "fatal [runtime] error:",
	// signals, segfaults) rescued even on lines whose logger declared INFO/LOG/WARN.
	// Intentionally excludes bare "fatal"/"critical" prose words so INFO prose
	// like "INFO all critical services healthy" is never promoted.
	hardProcessExitCrashPattern     = regexp.MustCompile(`(?i)\bpanic:|\bpanicked at\b|\bfatal(?:\s+runtime)?\s+error:|\bSIG(?:SEGV|ABRT|BUS|ILL|FPE)\b|\bsegmentation fault\b`)
	hardProcessExitNonSignalPattern = regexp.MustCompile(`(?i)\bpanic:|\bpanicked at\b|\bfatal(?:\s+runtime)?\s+error:|\bsegmentation fault\b`)
	signalHandlerRegistrationRe     = regexp.MustCompile(`(?i)\b(?:signal\s+handler|crash\s+signal|handlers?\b|register(?:ed|ing)?|install(?:ed|ing)?|altstack|ignori?ng|mask(?:ed|ing)?)\b`)

	// Concrete exception-class and uppercase FATAL: / FATAL state markers rescued
	// on declared INFO/LOG/WARN lines (and primary message fields of structured
	// INFO records), e.g. Airflow "INFO - ModuleNotFoundError:", supervisord
	// "INFO gave up: app entered FATAL state", "WARN db: ... FATAL: password auth failed",
	// or Node "Error [ERR_MODULE_NOT_FOUND]: ...". Excludes bare `FATAL` in
	// logger level-name lists such as `(levels: DEBUG, INFO, WARN, ERROR, FATAL)`.
	infoExceptionRescuePattern = regexp.MustCompile(`(?-i:\bFATAL(?::|\s+state\b)|\bException(?:\s+in\b|:)|\bError\s*\[[A-Z0-9_-]+\]:|\b[A-Z][A-Za-z0-9_]*(?:Error|Exception)(?:\s*\[[\w-]+\])?[:)])`)

	// Always-terminal OS failure phrases rescued on declared INFO/LOG/WARN lines
	// and CNPG Postgres records (last-wins after traceback header, yields to
	// ordinary ERRORs and exception markers).
	infoOSRescuePattern       = regexp.MustCompile(`(?i)\b(?:address already in use|no space left on device|cannot allocate memory|read-only file system|command not found|executable file not found|out of memory)\b|(?:^|[\s:(\[])oom-kill(?:ed)?(?:$|[\s:)\],;.])`)
	benignOSInfoContextRe     = regexp.MustCompile(`(?i)(?:mounted\s+as\s+read-only\s+file\s+system|oom-kill(?:ed)?\s+(?:monitor|watcher|handler)|out\s+of\s+memory\s+(?:monitor|watcher|handler)|,\s*continuing\b)`)
	workerPrefixPattern       = regexp.MustCompile(`^((?:\([^)\n]+\)|\[[^\]\n]+\]):?\s+)`)
	sourceLocBracketPattern   = regexp.MustCompile(`^\[[^\]\n]+\.[A-Za-z0-9_]+:\d+\]$`)
	indentedStackFramePattern = regexp.MustCompile(`^(?:\s+at\s+\S|\t+at\s+\S|\s+File\s+"|goroutine\s+\d+\s+\[|created by\s+\S)`)
	goStackFuncLinePattern    = regexp.MustCompile(`^(?:[A-Za-z0-9_./*-]+(?:\.\(\*?[A-Za-z0-9_]+\))?\.[A-Za-z0-9_.*\[\]]+\([^)\n]*\)(?:\s*\+0x[0-9a-fA-F]+)?|\[signal SIG[A-Z]+:.*)$`)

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
	// traceback (e.g. "[core.py:704]     self._stop()",
	// "(APIServer pid=3686)     self._stop()", "ERROR     x()", or
	// Python logging "ERROR -     self._stop()").
	pythonPrefixedIndentPattern = regexp.MustCompile(`(?:[\])]\s|\b(?:ERROR|WARN(?:ING)?|INFO)(?:\s+-\s+|\s*:\s+|\s))\s{2,}`)

	// Anchored Python traceback file-location frame (`File "/path.py", line 12, in fn`)
	// after stripping any logger prefix and leading indentation.
	pythonTracebackFilePattern = regexp.MustCompile(`^File "[^"]+", line \d+(?:, in [^\n]+)?\s*$`)

	// Logger prefix immediately preceding Python traceback text (worker tags,
	// optional asctime/ISO/vLLM timestamp with optional fractional seconds and
	// `- logger -`, severity header, trailing vLLM timestamp, and source-location
	// bracket), used to measure relative source indentation beyond fixed padding.
	pythonLogHeaderPrefixPattern = regexp.MustCompile(`^(?:(?:\([^)\n]+\)|\[[^\]\n]+\]):?\s+)*(?:(?:\d{4}[-/]\d{2}[-/]\d{2}[T ]\d{2}:\d{2}:\d{2}(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?|\d{2}-\d{2}\s+\d{2}:\d{2}:\d{2}(?:[.,]\d+)?)\s+(?:-\s+[^\s-][^\n-]*?\s+-\s+)?)?(?:(?:ERROR|WARN(?:ING)?|INFO)(?:\s+-\s+|\s*:\s+|\s+))?(?:\d{2}-\d{2}\s+\d{2}:\d{2}:\d{2}(?:[.,]\d+)?\s+)?(?:\[[^\]\n]+\]\s+)?`)

	// Process-level fatal markers that must never be absorbed into a preceding
	// Python destructor block even if the destructor traceback was truncated.
	fatalProcessExitPattern = regexp.MustCompile(`(?i)(?:\bFATAL\b|\bpanic:|\bpanicked at\b|\bSIG(?:SEGV|ABRT|BUS|ILL|FPE)\b|segmentation fault)`)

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
	tracebackFrame      bool // logger-prefixed Python traceback frame/source line (`File "...", line N` or indented frame inside a traceback block)
	delegationWrapper   bool
	destructorHeader    bool
	destructorNoise     bool
	explicitFatal       bool // structured/header fatal level (Pino 60, JSON fatal, CNPG FATAL, klog F, FATAL header); exits destructor tracking
	processExitFatal    bool // hard process-exit fatal (explicit FATAL/CRITICAL, panic:, SIGSEGV/segfault, OutOfMemoryError, hardCrashMarker)
	hardCrashMarker     bool // rescued panic/fatal-error/signal/segfault on INFO/LOG line; beats generic ERRORs/WARNs and preserves split panic tail
	softExceptionMarker bool // rescued concrete exception or uppercase FATAL on INFO/WARN line; outranks ordinary ERRORs & WARNs
	softOSMarker        bool // rescued always-terminal OS failure on INFO/WARN line; last-wins after traceback header, yields to ordinary ERRORs & exceptions
	warnTrailingPhrase  bool // WARN promoted to Error tier via trailing OS phrase; does not count as an ordinary ERROR
	trailingPhraseOnly  bool
	dnsBackstopOnly     bool
	exceptClause        bool
	dnsSymptom          bool
	authoritativeBenign bool // true when structured/header explicitly declared INFO or DEBUG
	episodeID           int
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
	if !hardProcessExitCrashPattern.MatchString(text) {
		return false
	}
	if hardProcessExitNonSignalPattern.MatchString(text) {
		return true
	}
	// Bare SIGSEGV/SIGABRT/SIGBUS/SIGILL/SIGFPE mentions in signal-handler
	// registration chatter ("Installing crash signal handlers: SIGSEGV, SIGABRT")
	// are startup info, not process crashes.
	return !signalHandlerRegistrationRe.MatchString(text)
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
		c.explicitFatal = (detected.Source == logLevelSourceStructured || detected.Source == logLevelSourceHeader) && detected.Fatal
		c.authoritativeBenign = (detected.Source == logLevelSourceStructured || detected.Source == logLevelSourceHeader) &&
			(detected.Level == logLevelInfo || detected.Level == logLevelDebug) && !detected.CNPGPostgres
		c.exceptClause = pythonExceptClausePattern.MatchString(body)
		c.delegationWrapper = rootCauseDelegationPattern.MatchString(body)
		c.destructorHeader = pythonDestructorHeaderPattern.MatchString(body)
		eligibleCrash := !c.exceptClause && !c.delegationWrapper && !c.destructorHeader
		switch detected.Level {
		case logLevelError:
			fatalCandidate := sanitizeForKeywordLevel(body)
			hasFatalMarker := fatalCrashLogPattern.MatchString(fatalCandidate) || standaloneExceptionClassPattern.MatchString(body)
			if eligibleCrash && (detected.Fatal || hasFatalMarker) {
				c.tier = LogTierFatal
				c.processExitFatal = c.explicitFatal || fatalProcessExitPattern.MatchString(fatalCandidate) || strings.Contains(body, "OutOfMemoryError")
			} else {
				c.tier = LogTierError
			}
		case logLevelWarn:
			sanitized := sanitizeForKeywordLevel(body)
			rescueText := sanitized
			if detected.Source != logLevelSourceStructured {
				rescueText = maskSingleQuotedSQL(maskQuotedSpans(sanitized))
			}
			if eligibleCrash && hasHardCrashSignal(rescueText) {
				c.tier = LogTierFatal
				c.processExitFatal = true
			} else if eligibleCrash && infoExceptionRescuePattern.MatchString(rescueText) {
				c.tier = LogTierError
				c.softExceptionMarker = true
			} else if eligibleCrash && infoOSRescuePattern.MatchString(rescueText) && !benignOSInfoContextRe.MatchString(rescueText) {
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
			// deaths, segfaults) on declared INFO/LOG lines and primary messages
			// of structured INFO records; rescue concrete exception classes on
			// console INFO/LOG, CNPG Postgres, and primary structured INFO
			// message fields (`msg`/`message`); keep DEBUG out of soft rescues.
			isDebug := detected.Level == logLevelDebug
			if eligibleCrash && detected.Source == logLevelSourceStructured && detected.Level == logLevelInfo && !detected.CNPGPostgres {
				if detected.StructuredMsg != "" {
					msgSanitized := maskSingleQuotedSQL(maskQuotedSpans(sanitizeForKeywordLevel(detected.StructuredMsg)))
					if hasHardCrashSignal(msgSanitized) {
						c.tier = LogTierError
						c.hardCrashMarker = true
						c.processExitFatal = true
					} else if infoExceptionRescuePattern.MatchString(msgSanitized) {
						c.tier = LogTierError
						c.softExceptionMarker = true
					}
				}
			} else if detected.Source != logLevelSourceStructured || detected.CNPGPostgres || detected.Level == logLevelUnknown {
				sanitized := sanitizeForKeywordLevel(body)
				rescueText := sanitized
				if detected.Source != logLevelSourceStructured {
					rescueText = maskSingleQuotedSQL(maskQuotedSpans(sanitized))
				}
				if eligibleCrash && !isDebug && hasHardCrashSignal(rescueText) {
					c.tier = LogTierError
					c.hardCrashMarker = true
					c.processExitFatal = true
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

func isExplicitTracebackFileLine(normKey string) bool {
	prefix := pythonLogHeaderPrefixPattern.FindString(normKey)
	rest := strings.TrimLeft(normKey[len(prefix):], " \t")
	return pythonTracebackFilePattern.MatchString(rest)
}

func countIndentWidth(s string) int {
	w := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\t' {
			w += 4
		} else {
			w++
		}
	}
	return w
}

// tracebackPayloadIndent returns the visual whitespace width immediately before
// the Python traceback payload (either leading line whitespace for unprefixed
// lines or the whitespace run at the end of the logger prefix for prefixed
// lines), plus whether a logger prefix was present.
func tracebackPayloadIndent(normKey string) (int, bool) {
	prefix := pythonLogHeaderPrefixPattern.FindString(normKey)
	if prefix != "" {
		i := len(prefix)
		for i > 0 && (prefix[i-1] == ' ' || prefix[i-1] == '\t') {
			i--
		}
		return countIndentWidth(prefix[i:]), true
	}
	i := 0
	for i < len(normKey) && (normKey[i] == ' ' || normKey[i] == '\t') {
		i++
	}
	return countIndentWidth(normKey[:i]), false
}

type tracebackState struct {
	baseIndent int
	hasPrefix  bool
	remaining  int
	seq        uint64
}

type tracebackTracker struct {
	states  map[string]*tracebackState
	nextSeq uint64
}

func (t *tracebackTracker) set(key string, baseIndent int, hasPrefix bool) {
	if t.states == nil {
		t.states = make(map[string]*tracebackState, 4)
	}
	if len(t.states) >= 16 && t.states[key] == nil {
		var oldestKey string
		var oldestSeq uint64
		hasOldest := false
		for k, v := range t.states {
			if !hasOldest || v.seq < oldestSeq {
				oldestKey = k
				oldestSeq = v.seq
				hasOldest = true
			}
		}
		if hasOldest {
			delete(t.states, oldestKey)
		}
	}
	t.nextSeq++
	t.states[key] = &tracebackState{
		baseIndent: baseIndent,
		hasPrefix:  hasPrefix,
		remaining:  80,
		seq:        t.nextSeq,
	}
}

func (t *tracebackTracker) apply(normKey, body string, info *lineClassification) {
	key := extractWorkerKey(body)
	if info.bareTraceback {
		if info.destructorNoise || info.destructorHeader {
			delete(t.states, key)
			return
		}
		indent, hasPrefix := tracebackPayloadIndent(normKey)
		t.set(key, indent, hasPrefix)
		return
	}
	if info.destructorNoise || info.destructorHeader || info.delegationWrapper || info.hardCrashMarker || info.softExceptionMarker || info.tier == LogTierFatal {
		delete(t.states, key)
		return
	}
	if isExplicitTracebackFileLine(normKey) {
		indent, hasPrefix := tracebackPayloadIndent(normKey)
		if st := t.states[key]; st != nil && st.hasPrefix == hasPrefix {
			st.remaining = 80
		} else {
			t.set(key, max(0, indent-2), hasPrefix)
		}
		if info.tier == LogTierError && !info.exceptClause {
			info.tracebackFrame = true
		}
		return
	}
	st := t.states[key]
	if st == nil {
		return
	}
	st.remaining--
	if st.remaining < 0 || body == "" {
		delete(t.states, key)
		return
	}
	indent, hasPrefix := tracebackPayloadIndent(normKey)
	if hasPrefix == st.hasPrefix && indent >= st.baseIndent+2 {
		if info.tier == LogTierError && !info.exceptClause {
			info.tracebackFrame = true
		}
		return
	}
	delete(t.states, key)
}

func isPythonTracebackFrameLine(raw, body string) bool {
	normKey := normalizeLogLine(raw).key
	if isExplicitTracebackFileLine(normKey) {
		return true
	}
	if strings.HasPrefix(normKey, "  ") || strings.HasPrefix(normKey, "\t") {
		return true
	}
	return pythonPrefixedIndentPattern.MatchString(body)
}

func isStackContextLine(cleanRaw, body string) bool {
	if !isPythonTracebackFrameLine(cleanRaw, body) {
		return false
	}
	if strings.Contains(body, `File "`) {
		return true
	}
	// Do not treat ordinary uvicorn/FastAPI/vLLM/loguru INFO/DEBUG lines
	// (e.g. `INFO:     Started server process [1]`, `(APIServer pid=1) INFO:     ...`,
	// or `INFO     msg`) as traceback frames outside an open destructor block.
	d := detectLogLevel(cleanRaw)
	return !(d.Source == logLevelSourceHeader && (d.Level == logLevelInfo || d.Level == logLevelDebug))
}

// destructorTracker tracks Python "Exception ignored in:" shutdown destructor
// blocks per worker/rank prefix in a single forward pass over raw (unfiltered)
// lines with bounded O(1) memory, downgrading suppressed lines to LogTierWarn
// so interleaved multi-process workers (e.g. vLLM/PyTorch `[rank0]:`/`[rank1]:`
// or `(Worker pid=5051)`/`(Worker pid=5052)`) never swallow another worker's
// real crash or prematurely end another worker's destructor block.
type destructorState struct {
	seenTraceback bool
	remaining     int
	seq           uint64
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

func (d *destructorTracker) apply(raw string, info *lineClassification) {
	suppress := func() {
		info.destructorNoise = true
		if info.tier > LogTierWarn {
			info.tier = LogTierWarn
		}
	}
	cleanRaw := stripANSI(raw)
	body := strings.TrimSpace(normalizeLogLine(cleanRaw).key)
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
	// Never absorb an independent process-exit fatal (panic/FATAL/SIG*/klog F,
	// structured Pino 60 / JSON fatal / CNPG FATAL) or a delegation wrapper into
	// a preceding destructor block.
	if info.delegationWrapper || info.explicitFatal || fatalProcessExitPattern.MatchString(body) {
		delete(d.states, key)
		return
	}
	if !st.seenTraceback {
		if info.bareTraceback {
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
	if isPythonTracebackFrameLine(cleanRaw, body) {
		suppress()
		return
	}
	suppress()
	delete(d.states, key)
}

// LineHasDNSSymptom reports whether a single redacted log line or event text
// indicates a DNS resolution failure. Matched warning/error lines may trigger
// on generic lookup/.svc or NXDOMAIN tokens; unmatched lines ignore INFO-level
// server query logs (such as healthy CoreDNS NXDOMAIN access logs) and
// successful lookup logs.
func LineHasDNSSymptom(line string, matched bool) bool {
	body := strings.TrimSpace(normalizeLogLine(stripANSI(line)).key)
	if body == "" {
		return false
	}
	low := strings.ToLower(body)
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
	if strings.Contains(low, "nxdomain") {
		// Explicit DNS client failures (e.g. nslookup "** server can't find ...")
		// always indicate a DNS symptom regardless of hostname wording.
		if matched || strings.Contains(low, "server can't find") {
			return true
		}
		// Healthy DNS servers (CoreDNS, kube-dns, Unbound) log routine NXDOMAIN
		// queries at INFO/DEBUG level.
		detected := detectLogLevel(body)
		isBenignLevel := (detected.Level == logLevelInfo || detected.Level == logLevelDebug) &&
			(detected.Source == logLevelSourceStructured || detected.Source == logLevelSourceHeader || lowercaseInfoPrefixPattern.MatchString(body))
		return !isBenignLevel
	}
	return false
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

	// Determine the trailing suffix where bare OS/network/DNS phrases are
	// eligible as terminal crash evidence (not followed by ordinary non-frame
	// output that would indicate a recovered startup retry, e.g. "waiting for
	// db: connection refused" -> "connected" -> "Migration failed").
	trailingPhraseFloor := len(allLines)
	trailingMatchedOnlyFloor := len(allLines)
	seenNormalAfterFloor := false
	for i := len(allLines) - 1; i >= 0; i-- {
		cleanLine := stripANSI(allLines[i])
		body := strings.TrimSpace(normalizeLogLine(cleanLine).key)
		if body == "" {
			continue
		}
		if isStackContextLine(cleanLine, body) {
			if !seenNormalAfterFloor {
				trailingPhraseFloor = i
			}
			trailingMatchedOnlyFloor = i
			continue
		}
		detected := detectLogLevel(cleanLine)
		isNonBenign := detected.Level == logLevelError || detected.Level == logLevelWarn ||
			detected.Level == logLevelUnknown ||
			detected.Source == logLevelSourceNone || detected.Source == logLevelSourceKeyword
		if isNonBenign && (trailingOSPhrasePattern.MatchString(body) || LineHasDNSSymptom(body, false)) {
			if !seenNormalAfterFloor {
				trailingPhraseFloor = i
			}
			trailingMatchedOnlyFloor = i
			continue
		}
		if detected.Level == logLevelError || detected.Level == logLevelWarn {
			// A trailing WARN/ERROR (e.g. "WARN shutting down") does not count
			// as recovery after an unprefixed DNS line, though it stops bare
			// OS-phrase promotion of lines before it.
			seenNormalAfterFloor = true
			trailingMatchedOnlyFloor = i
			continue
		}
		break
	}

	var (
		matched                   []string
		matchedInfo               []lineClassification
		lastMatchedRawIdx         = -1
		lastMatchedInfo           lineClassification
		hasStructuredMatch        bool
		hasEligibleTrailingPhrase bool
		hasDNSSymptom             bool
		destructor                destructorTracker
		tracebacks                tracebackTracker
		episodeID                 int
		healthyStreak             int
		lastSignalTS              time.Time
		hasSignalTS               bool
		seenSignal                bool
	)
	trailingWindowStart := max(0, len(allLines)-recentTailPhraseWindow)
	for i, line := range allLines {
		eligibleTrailingPhrase := i >= trailingWindowStart && i >= trailingPhraseFloor
		info := classifyLogLine(line, eligibleTrailingPhrase)
		destructor.apply(line, &info)
		// Segment crashes into episodes separated by sustained healthy normal
		// traffic (>= 50 non-frame normal lines, or >= 5 non-frame normal lines
		// spanning a >60s timestamp gap) so an earlier recovered startup retry
		// or handled request exception never hijacks crashCause when tail_lines
		// grows, while a single INFO line between a root cause and a later NCCL
		// timeout stays in the same episode.
		cleanLine := stripANSI(line)
		norm := normalizeLogLine(cleanLine)
		trimmedBody := strings.TrimSpace(norm.key)
		tracebacks.apply(norm.key, trimmedBody, &info)
		isCrashSignal := (info.tier >= LogTierError || info.bareTraceback || info.hardCrashMarker || info.softExceptionMarker) &&
			!info.destructorNoise && !info.exceptClause && !info.delegationWrapper && !info.tracebackFrame &&
			!info.warnTrailingPhrase && !info.dnsBackstopOnly && !info.softOSMarker
		if isCrashSignal {
			if seenSignal && (healthyStreak >= 50 || (healthyStreak >= 5 && hasSignalTS && norm.hasTimestamp && norm.timestamp.Sub(lastSignalTS) > 60*time.Second)) {
				episodeID++
			}
			info.episodeID = episodeID
			healthyStreak = 0
			seenSignal = true
			if norm.hasTimestamp {
				lastSignalTS = norm.timestamp
				hasSignalTS = true
			}
		} else if info.delegationWrapper {
			info.episodeID = episodeID
			healthyStreak = 0
			seenSignal = true
			if norm.hasTimestamp {
				lastSignalTS = norm.timestamp
				hasSignalTS = true
			}
		} else if info.tier >= LogTierWarn {
			info.episodeID = episodeID
		} else if trimmedBody != "" && !isStackContextLine(cleanLine, trimmedBody) && !indentedStackFramePattern.MatchString(norm.key) && !goStackFuncLinePattern.MatchString(trimmedBody) {
			healthyStreak++
		}
		// Only count DNS symptoms from matched warning/error lines or unprefixed
		// terminal DNS lines (not authoritative INFO/DEBUG lines and not
		// recovered startup retries followed by ordinary output).
		if info.dnsSymptom && (info.tier >= LogTierWarn || (!info.authoritativeBenign && i >= trailingWindowStart && i >= trailingMatchedOnlyFloor)) {
			hasDNSSymptom = true
			if info.tier == LogTierNormal {
				info.tier = LogTierError
				info.trailingPhraseOnly = true
				info.dnsBackstopOnly = !eligibleTrailingPhrase
				if !info.dnsBackstopOnly {
					if seenSignal && (healthyStreak >= 50 || (healthyStreak >= 5 && hasSignalTS && norm.hasTimestamp && norm.timestamp.Sub(lastSignalTS) > 60*time.Second)) {
						episodeID++
					}
					healthyStreak = 0
					seenSignal = true
					if norm.hasTimestamp {
						lastSignalTS = norm.timestamp
						hasSignalTS = true
					}
				}
				info.episodeID = episodeID
			}
		}
		if info.tier >= LogTierWarn {
			matched = append(matched, line)
			matchedInfo = append(matchedInfo, info)
			lastMatchedRawIdx = i
			lastMatchedInfo = info
			if !info.trailingPhraseOnly {
				hasStructuredMatch = true
			} else if !info.dnsBackstopOnly {
				hasEligibleTrailingPhrase = true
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
		if hasEligibleTrailingPhrase {
			// Trailing bare OS/network phrase matched at the end of the log
			// without any structured severity marker: keep the full 20-line
			// raw fallback context in Lines while highlighting the eligible phrase line.
			for i := len(lines) - 1; i >= 0; i-- {
				if classifyLogLine(lines[i], true).trailingPhraseOnly {
					tiers[i] = LogTierError
					crashLine = strings.TrimSpace(lines[i])
					crashKind = CrashLineLastMatchedLine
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
		LineTiers:        lineTiers,
		CrashLine:        crashLine,
		CrashLineKind:    crashKind,
		CrashLineIdx:     crashLineIdx,
		HasDNSSymptom:    hasDNSSymptom,
		PreserveTailHead: preserveHead && len(tail) > 0,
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
			// or DNS-backstop retry repeated as a real terminal crash).
			firstInfo.destructorNoise = firstInfo.destructorNoise && infos[i].destructorNoise
			firstInfo.destructorHeader = firstInfo.destructorHeader && infos[i].destructorHeader
			firstInfo.delegationWrapper = firstInfo.delegationWrapper && infos[i].delegationWrapper
			firstInfo.tracebackFrame = firstInfo.tracebackFrame && infos[i].tracebackFrame
			firstInfo.exceptClause = firstInfo.exceptClause && infos[i].exceptClause
			firstInfo.explicitFatal = firstInfo.explicitFatal || infos[i].explicitFatal
			firstInfo.processExitFatal = firstInfo.processExitFatal || infos[i].processExitFatal
			firstInfo.dnsBackstopOnly = firstInfo.dnsBackstopOnly && infos[i].dnsBackstopOnly
			firstInfo.trailingPhraseOnly = firstInfo.trailingPhraseOnly && infos[i].trailingPhraseOnly
			firstInfo.hardCrashMarker = firstInfo.hardCrashMarker || infos[i].hardCrashMarker
			firstInfo.softExceptionMarker = firstInfo.softExceptionMarker || infos[i].softExceptionMarker
			firstInfo.softOSMarker = firstInfo.softOSMarker || infos[i].softOSMarker
			firstInfo.warnTrailingPhrase = firstInfo.warnTrailingPhrase || infos[i].warnTrailingPhrase
			if infos[i].episodeID > firstInfo.episodeID {
				firstInfo.episodeID = infos[i].episodeID
			}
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
	// Determine the final episode that owns crashCause:
	// - A bare traceback header preceding a delegation wrapper (e.g. vLLM's
	//   `(APIServer) Traceback (most recent call last):` right before
	//   `RuntimeError: Engine core initialization failed. See root cause above.`)
	//   belongs to the wrapper and must not open a new episode that drops the
	//   worker's earlier root cause.
	// - A hard process-exit fatal (explicit FATAL/CRITICAL, panic:, SIGSEGV,
	//   OutOfMemoryError, hardCrashMarker) is only superseded by a later
	//   episode's fatal, rescued exception, or non-wrapper traceback — never by
	//   trailing shutdown plain ERRORs, WARNs, or cleanup OS phrases.
	// - An app-level exception on an ordinary ERROR line (e.g. recovered
	//   `ERROR handled ValueError: bad request`) can be superseded by a later
	//   episode's terminal error or OS phrase after sustained healthy serving.
	lastAnyEp, lastConcreteEp := -1, -1
	sawProcessExitFatal, wrapperAfter := false, false
	for i := len(runs) - 1; i >= 0; i-- {
		run := runs[i]
		line := strings.TrimSpace(run.text)
		if line == "" || IsOmittedLogSentinel(line) || run.info.exceptClause || run.info.destructorNoise || run.info.tracebackFrame {
			continue
		}
		if run.info.delegationWrapper {
			wrapperAfter = true
			continue
		}
		if run.info.warnTrailingPhrase || run.info.dnsBackstopOnly || run.info.softOSMarker {
			continue
		}
		if run.info.bareTraceback {
			if !wrapperAfter {
				lastConcreteEp = max(lastConcreteEp, run.info.episodeID)
				lastAnyEp = max(lastAnyEp, run.info.episodeID)
			}
			continue
		}
		if run.info.tier >= LogTierError || run.info.hardCrashMarker || run.info.softExceptionMarker {
			wrapperAfter = false
		}
		if run.info.processExitFatal {
			sawProcessExitFatal = true
			lastConcreteEp = max(lastConcreteEp, run.info.episodeID)
			lastAnyEp = max(lastAnyEp, run.info.episodeID)
			continue
		}
		if run.info.tier == LogTierFatal || run.info.softExceptionMarker {
			lastConcreteEp = max(lastConcreteEp, run.info.episodeID)
			lastAnyEp = max(lastAnyEp, run.info.episodeID)
			continue
		}
		if run.info.tier >= LogTierError {
			lastAnyEp = max(lastAnyEp, run.info.episodeID)
		}
	}
	finalCrashEpisode := lastAnyEp
	if sawProcessExitFatal {
		finalCrashEpisode = lastConcreteEp
	}

	fatalIdx := -1
	lastHeaderIdx := -1
	lastWrapperIdx := -1
	firstHardCrashMarkerIdx := -1
	firstSoftExceptionIdx := -1
	postHeaderSoftExceptionIdx := -1
	lastSoftOSIdx := -1
	lastOrdinaryErrorIdx := -1

	for i, run := range runs {
		line := strings.TrimSpace(run.text)
		if line == "" || IsOmittedLogSentinel(line) {
			continue
		}
		inFinalEpisode := finalCrashEpisode < 0 || run.info.episodeID == finalCrashEpisode
		if run.info.bareTraceback {
			if !run.info.destructorNoise && inFinalEpisode {
				lastHeaderIdx = i
				postHeaderSoftExceptionIdx = -1
			}
			continue
		}
		if run.info.exceptClause || run.info.destructorNoise || run.info.tracebackFrame {
			continue
		}
		if run.info.delegationWrapper {
			if inFinalEpisode {
				lastWrapperIdx = i
			}
			continue
		}
		if run.info.tier == LogTierFatal {
			if inFinalEpisode && fatalIdx < 0 {
				fatalIdx = i
			}
			continue
		}
		if run.info.hardCrashMarker {
			if inFinalEpisode && firstHardCrashMarkerIdx < 0 {
				firstHardCrashMarkerIdx = i
			}
			continue
		}
		if run.info.softExceptionMarker {
			if inFinalEpisode {
				if firstSoftExceptionIdx < 0 {
					firstSoftExceptionIdx = i
				}
				if lastHeaderIdx >= 0 && i > lastHeaderIdx && postHeaderSoftExceptionIdx < 0 {
					postHeaderSoftExceptionIdx = i
				}
			}
			continue
		}
		if run.info.softOSMarker {
			if inFinalEpisode {
				lastSoftOSIdx = i
			}
			continue
		}
		if run.info.tier >= LogTierError && !run.info.dnsBackstopOnly && !run.info.trailingPhraseOnly && !run.info.warnTrailingPhrase {
			if inFinalEpisode {
				lastOrdinaryErrorIdx = i
			}
		}
	}
	if fatalIdx >= 0 {
		return fatalIdx, CrashLineFatalPattern
	}
	if firstHardCrashMarkerIdx >= 0 {
		// Rescued hard process-exit crashes on declared-INFO/LOG lines (e.g.
		// Postgres "LOG: ... Segmentation fault", {"level":"info","msg":"panic: boom"},
		// "INFO fatal error: ...") outrank generic ERRORs, shutdown warnings, and
		// delegation wrappers without claiming fatal_pattern.
		return firstHardCrashMarkerIdx, CrashLineLastMatchedLine
	}
	// Rescued concrete exception classes / FATAL: on WARN/INFO/structured-INFO
	// lines outrank ordinary ERRORs and delegation wrappers. When a bare
	// traceback header is present, require the rescued exception to follow the
	// latest traceback header so stale pre-traceback warnings never override a
	// post-traceback exception or hide traceback_header_only.
	if lastHeaderIdx >= 0 {
		if postHeaderSoftExceptionIdx >= 0 {
			return postHeaderSoftExceptionIdx, CrashLineLastMatchedLine
		}
	} else if firstSoftExceptionIdx >= 0 {
		return firstSoftExceptionIdx, CrashLineLastMatchedLine
	}

	hasOrdinaryErrorAfterHeader := lastOrdinaryErrorIdx > lastHeaderIdx
	if lastWrapperIdx >= 0 {
		// A concrete Error-tier line after the delegation wrapper still wins,
		// but trailing shutdown warnings, promoted WARN phrases, soft INFO
		// rescues, and destructor blocks must not displace the wrapper.
		stop := max(lastHeaderIdx, lastWrapperIdx)
		for i := len(runs) - 1; i > stop; i-- {
			if finalCrashEpisode >= 0 && runs[i].info.episodeID != finalCrashEpisode {
				continue
			}
			if runs[i].info.exceptClause || runs[i].info.delegationWrapper || runs[i].info.bareTraceback || runs[i].info.tracebackFrame || runs[i].info.destructorNoise || runs[i].info.dnsBackstopOnly || runs[i].info.trailingPhraseOnly || runs[i].info.warnTrailingPhrase || runs[i].info.softExceptionMarker || runs[i].info.softOSMarker {
				continue
			}
			if runs[i].info.tier < LogTierError {
				continue
			}
			line := strings.TrimSpace(runs[i].text)
			if line != "" && !IsOmittedLogSentinel(line) {
				return i, CrashLineLastMatchedLine
			}
		}
		return lastWrapperIdx, CrashLineLastMatchedLine
	}
	if !hasOrdinaryErrorAfterHeader && lastSoftOSIdx > lastHeaderIdx {
		return lastSoftOSIdx, CrashLineLastMatchedLine
	}
	for i := len(runs) - 1; i > lastHeaderIdx; i-- {
		if finalCrashEpisode >= 0 && runs[i].info.episodeID != finalCrashEpisode {
			continue
		}
		if runs[i].info.exceptClause || runs[i].info.bareTraceback || runs[i].info.tracebackFrame || runs[i].info.destructorNoise || runs[i].info.dnsBackstopOnly {
			continue
		}
		// When a real ordinary ERROR exists after any traceback header, do not
		// let a later rescued soft INFO/WARN line (e.g. "INFO cleanup: helper:
		// command not found") displace it.
		if hasOrdinaryErrorAfterHeader && (runs[i].info.softExceptionMarker || runs[i].info.softOSMarker) {
			continue
		}
		line := strings.TrimSpace(runs[i].text)
		if line != "" && !IsOmittedLogSentinel(line) {
			// If the latest match is only a trailing bare OS/network phrase
			// (e.g. shutdown telemetry "connection refused"), prefer an earlier
			// structured Error-tier line in the same episode so shutdown noise
			// never hides a real ERROR; phrases still outrank earlier WARNs and
			// earlier recovered episodes.
			if runs[i].info.trailingPhraseOnly || runs[i].info.warnTrailingPhrase {
				for j := i - 1; j > lastHeaderIdx; j-- {
					if finalCrashEpisode >= 0 && runs[j].info.episodeID != finalCrashEpisode {
						continue
					}
					if runs[j].info.exceptClause || runs[j].info.bareTraceback || runs[j].info.tracebackFrame || runs[j].info.destructorNoise || runs[j].info.delegationWrapper || runs[j].info.trailingPhraseOnly || runs[j].info.warnTrailingPhrase || runs[j].info.softExceptionMarker || runs[j].info.softOSMarker {
						continue
					}
					if runs[j].info.tier < LogTierError {
						continue
					}
					cand := strings.TrimSpace(runs[j].text)
					if cand != "" && !IsOmittedLogSentinel(cand) {
						return j, CrashLineLastMatchedLine
					}
				}
			}
			return i, CrashLineLastMatchedLine
		}
	}
	if lastHeaderIdx >= 0 {
		return lastHeaderIdx, CrashLineHeaderOnly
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
	var tracebacks tracebackTracker
	runs := make([]classifiedLogRun, 0, len(lines))
	origIdx := make([]int, 0, len(lines))
	for i, line := range lines {
		info := classifyLogLine(line, true)
		destructor.apply(line, &info)
		cleanLine := stripANSI(line)
		normKey := normalizeLogLine(cleanLine).key
		tracebacks.apply(normKey, strings.TrimSpace(normKey), &info)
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

type jsonBracketSpan struct {
	start    int
	end      int
	passMask uint8
}

// collectBalancedJSONSpans performs a strict amortized O(n) stack pass over
// line collecting all balanced `{...}` and `[...]` spans. Maintaining openObj /
// openArr counts ensures mismatched closers skip in O(1) and every pushed
// frame is popped at most once.
func collectBalancedJSONSpans(line string, passBit uint8, respectQuotes, initInStr bool) []jsonBracketSpan {
	type frame struct {
		open byte
		pos  int
	}
	var stack []frame
	var spans []jsonBracketSpan
	openObj, openArr := 0, 0
	inStr := initInStr
	for i := 0; i < len(line); i++ {
		c := line[i]
		if respectQuotes {
			// Skip `\"` and `\\` identically in both quote states so the
			// initInStr=false and initInStr=true passes remain exact boolean
			// complements across every byte of line, even after escaped quotes
			// in surrounding prose (`a="foo\"bar"` or `req={\"id\":1}`).
			if c == '\\' && i+1 < len(line) && (line[i+1] == '"' || line[i+1] == '\\') {
				i++
				continue
			}
			if c == '"' {
				inStr = !inStr
				continue
			}
			if inStr {
				continue
			}
		}
		switch c {
		case '{':
			stack = append(stack, frame{open: '{', pos: i})
			openObj++
		case '[':
			stack = append(stack, frame{open: '[', pos: i})
			openArr++
		case '}', ']':
			want := byte('{')
			if c == ']' {
				want = '['
			}
			if (want == '{' && openObj == 0) || (want == '[' && openArr == 0) {
				continue
			}
			for k := len(stack) - 1; k >= 0; k-- {
				op := stack[k].open
				if op == '{' {
					openObj--
				} else {
					openArr--
				}
				if op == want {
					spans = append(spans, jsonBracketSpan{start: stack[k].pos, end: i + 1, passMask: passBit})
					stack = stack[:k]
					break
				}
			}
		}
	}
	return spans
}

func insertSortedInt(s []int, v int) []int {
	idx, found := slices.BinarySearch(s, v)
	if found {
		return s
	}
	s = append(s, 0)
	copy(s[idx+1:], s[idx:])
	s[idx] = v
	return s
}

func hasValidJSONStart(b []byte) bool {
	if len(b) < 2 {
		return false
	}
	i := 1
	for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\n' || b[i] == '\r') {
		i++
	}
	if i >= len(b) {
		return false
	}
	if b[0] == '[' {
		return b[i] == '"' || b[i] == '{' || b[i] == '['
	}
	if b[0] != '{' || b[i] != '"' {
		return false
	}
	// Scan key string, require `:` and a valid JSON value start byte.
	i++
	for i < len(b) {
		if b[i] == '\\' {
			i += 2
			continue
		}
		if b[i] == '"' {
			i++
			break
		}
		i++
	}
	for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\n' || b[i] == '\r') {
		i++
	}
	if i >= len(b) || b[i] != ':' {
		return false
	}
	i++
	for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\n' || b[i] == '\r') {
		i++
	}
	if i >= len(b) {
		return false
	}
	c := b[i]
	return c == '"' || c == '{' || c == '[' || c == '-' || (c >= '0' && c <= '9') || c == 't' || c == 'f' || c == 'n'
}

func hasIntInOpenInterval(sorted []int, loExclusive, hiExclusive int) bool {
	if len(sorted) == 0 || loExclusive+1 >= hiExclusive {
		return false
	}
	idx, _ := slices.BinarySearch(sorted, loExclusive+1)
	return idx < len(sorted) && sorted[idx] < hiExclusive
}

// RedactJSONLine hides what else is a secret in a redacted line of a log that is
// a JSON object. As an object, it tells that the "-a" in a list of arguments
// belongs to redis-cli, or that a value is that of the name after it. Objects
// without a list, a value or an object in them tell no more than their text, and are not worth the time.
func RedactJSONLine(line string) string {
	if !strings.ContainsRune(line, '"') {
		return line
	}
	lastObjClose := strings.LastIndexByte(line, '}')
	lastArrClose := strings.LastIndexByte(line, ']')
	hasObj := lastObjClose >= 0 && strings.ContainsRune(line, '{') && (strings.ContainsRune(line, '[') || strings.Contains(line, "alue") || strings.Count(line, "{") >= 2)
	hasArr := lastArrClose >= 0 && strings.ContainsRune(line, '[')
	if !hasObj && !hasArr {
		return line
	}

	// Fast path: whole-line valid JSON (handles arbitrarily long keys/nesting
	// in one pass with zero scanning overhead).
	lineBytes := []byte(line)
	trimmed := strings.TrimSpace(line)
	if len(trimmed) >= 2 && ((trimmed[0] == '{' && trimmed[len(trimmed)-1] == '}') || (trimmed[0] == '[' && trimmed[len(trimmed)-1] == ']')) {
		lead := strings.Index(line, trimmed)
		trimmedBytes := lineBytes[lead : lead+len(trimmed)]
		if json.Valid(trimmedBytes) {
			redacted := string(RedactJSON(trimmedBytes))
			if redacted == trimmed {
				return line
			}
			return line[:lead] + redacted + line[lead+len(trimmed):]
		}
	}

	// Combine three strict O(n) bracket scans so embedded JSON is always found
	// regardless of outer truncation, surrounding prose quotes (even or odd:
	// `payload="{"args":[...]}"` or `payload="{"msg":"a}b","value":"secret"}"`),
	// or escaped prose quotes preceding embedded JSON.
	spans := collectBalancedJSONSpans(line, 1<<0, true, false)
	spans = append(spans, collectBalancedJSONSpans(line, 1<<1, true, true)...)
	spans = append(spans, collectBalancedJSONSpans(line, 1<<2, false, false)...)
	if len(spans) == 0 {
		return line
	}

	// Sort outermost-first (ascending start, descending end) and merge
	// identical (start, end) spans across passes into a single passMask.
	slices.SortFunc(spans, func(a, b jsonBracketSpan) int {
		if a.start != b.start {
			return a.start - b.start
		}
		return b.end - a.end
	})
	unique := spans[:0]
	for _, sp := range spans {
		if n := len(unique); n > 0 && unique[n-1].start == sp.start && unique[n-1].end == sp.end {
			unique[n-1].passMask |= sp.passMask
			continue
		}
		unique = append(unique, sp)
	}
	spans = unique

	// Track per-pass syntax-error byte offsets for failed spans > 64 bytes so
	// deeply nested invalid wrappers (`{"a":{"a":...1x...}}`) collapse to O(n)
	// without skipping valid inner spans from an alternate quote-parity pass.
	// A cumulative validation byte budget bounds worst-case CPU even on crafted
	// inputs and fails closed if exhausted on a potentially sensitive span.
	var failedErrPos [3][]int
	validationBudget := max(32*len(line), 65536)

	var out strings.Builder
	written := 0
	coveredEnd := 0
	changed := false
	for _, sp := range spans {
		if sp.start < coveredEnd {
			continue
		}
		if sp.end-sp.start < 2 {
			continue
		}
		open := line[sp.start]
		next := sp.start + 1
		for next < sp.end && (line[next] == ' ' || line[next] == '\t') {
			next++
		}
		if next >= sp.end {
			continue
		}
		if open == '{' && line[next] != '"' {
			continue
		}
		if open == '[' && line[next] != '"' && line[next] != '{' && line[next] != '[' {
			continue
		}
		spanBytes := lineBytes[sp.start:sp.end]
		if !hasValidJSONStart(spanBytes) {
			continue
		}
		pruned := true
		for p := 0; p < 3; p++ {
			if sp.passMask&(1<<p) == 0 {
				continue
			}
			// Guard against jsonv2 reporting bad 6-byte `\uXXXX` escape errors
			// at the end of the escape (up to 5 bytes past an adjacent nested
			// span opener).
			lo := sp.start + 5
			if p == 2 {
				lo = max(next+2, sp.start+5)
			}
			if !hasIntInOpenInterval(failedErrPos[p], lo, sp.end) {
				pruned = false
				break
			}
		}
		if pruned {
			continue
		}
		span := line[sp.start:sp.end]
		if validationBudget <= 0 {
			if strings.ContainsRune(span, '"') && (strings.ContainsRune(span, '[') || strings.Contains(span, "alue") || strings.ContainsRune(span, ':')) {
				return uncheckedDocument
			}
			continue
		}
		if !json.Valid(spanBytes) {
			scanned := len(spanBytes)
			if len(spanBytes) > 64 {
				var raw json.RawMessage
				err := json.Unmarshal(spanBytes, &raw)
				if err != nil && strings.Contains(err.Error(), "max depth") {
					// Valid-so-far JSON exceeding Go's 10,000-level nesting
					// limit: fail closed on the entire line so neither pruned
					// inner spans nor overlapping suffixes past sp.end can leak.
					return uncheckedDocument
				}
				var synErr *json.SyntaxError
				if errors.As(err, &synErr) && synErr.Offset > 0 {
					scanned = int(synErr.Offset)
					errPos := sp.start + int(synErr.Offset) - 1
					for p := 0; p < 3; p++ {
						if sp.passMask&(1<<p) != 0 {
							failedErrPos[p] = insertSortedInt(failedErrPos[p], errPos)
						}
					}
				}
			}
			validationBudget -= scanned
			continue
		}
		validationBudget -= len(spanBytes)
		coveredEnd = sp.end
		redacted := string(RedactJSON(spanBytes))
		if redacted != span {
			if !changed {
				out.Grow(len(line))
				changed = true
			}
			out.WriteString(line[written:sp.start])
			out.WriteString(redacted)
			written = sp.end
		}
	}
	if !changed {
		return line
	}
	out.WriteString(line[written:])
	return out.String()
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
