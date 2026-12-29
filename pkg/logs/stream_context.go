package logs

import (
	"regexp"
	"strings"
)

var (
	// Matches leading multi-process worker prefixes such as:
	//   (Worker pid=5051) ..., (EngineCore_DP0 pid=205) ..., (APIServer pid=3686) ...
	workerParenPrefixPattern = regexp.MustCompile(`^\(([A-Za-z0-9_.:-]{1,40}(?:\s+pid=\d+)?)\)`)

	// Matches Python traceback frame headers (with or without logger prefix):
	//   File "/app/main.py", line 12, in <module>
	pythonFileFramePattern = regexp.MustCompile(`(?:^|\s)File "[^"\n]+", line \d+(?:, in [^\n]+)?$`)

	// Matches Python destructor teardown banners:
	//   Exception ignored in: <function ResourceTracker.__del__ at 0x7f>
	//   Exception ignored while calling deallocator ...
	pythonDestructorPattern = regexp.MustCompile(`(?:^|\s)Exception ignored (?:in:|while calling deallocator)`)

	// Matches a Python exception type terminating a traceback even when its
	// class name does not end in `Error`/`Exception` (e.g.
	// `django.core.exceptions.ImproperlyConfigured: ...`, `SystemExit: 1`, `KeyboardInterrupt`).
	pythonTerminalExceptionRe = regexp.MustCompile(`^(?:[A-Za-z_][\w]*\.)*[A-Z][A-Za-z0-9_]*(?::\s+\S|$)`)
)

const maxTracebackEchoLinesPerFrame = 6

type pythonWorkerState struct {
	inDestructor   bool
	inTraceback    bool
	sawFileFrame   bool
	afterFileFrame bool
	fileIndent     int
	echoLines      int
	destructorSeen int
}

// streamContext runs Stage 3 across a sequential log stream. It scopes Python
// destructor teardown blocks (`Exception ignored in:`) and traceback source-code
// echo lines by worker prefix so one worker's teardown noise or echoed `raise`
// statement never masks another worker's real crash.
type streamContext struct {
	workers map[string]*pythonWorkerState
}

func (c *streamContext) stateFor(workerKey string, create bool) *pythonWorkerState {
	if c.workers == nil {
		if !create {
			return nil
		}
		c.workers = make(map[string]*pythonWorkerState, 4)
	}
	st := c.workers[workerKey]
	if st == nil && create {
		if len(c.workers) >= 64 {
			clear(c.workers)
		}
		st = &pythonWorkerState{}
		c.workers[workerKey] = st
	}
	return st
}

// apply updates ev in place based on active per-worker Python traceback and
// destructor state.
func (c *streamContext) apply(p parsedLine, ev *lineEvidence) {
	if p.body == "" {
		if st := c.stateFor(p.workerKey, false); st != nil {
			*st = pythonWorkerState{}
		}
		return
	}

	// Structured JSON/logfmt lines handle multi-line fields internally via
	// forEachLiveSubline and cleanly terminate any active console traceback/destructor.
	if p.structured.kind != structuredNone {
		if st := c.stateFor(p.workerKey, false); st != nil {
			*st = pythonWorkerState{}
		}
		return
	}

	// Destructor header arms per-worker teardown suppression immediately.
	if matchesPythonDestructorHeader(p.body) {
		st := c.stateFor(p.workerKey, true)
		*st = pythonWorkerState{inDestructor: true}
		ev.destructor = true
		ev.tier = tierNone
		ev.fatalStrength = fatalNone
		ev.dnsSymptom = false
		return
	}

	st := c.stateFor(p.workerKey, false)

	// Handle active destructor block: suppress traceback frames, indented echoes,
	// and the destructor's final exception line (up to a bounded length).
	if st != nil && st.inDestructor {
		st.destructorSeen++
		if st.destructorSeen > 40 {
			st.inDestructor = false
		} else if isBareTracebackHeader(p.body) || isPythonFileFrame(p.body) || pythonLineIndent(p) > 0 {
			ev.destructor = true
			ev.tier = tierNone
			ev.fatalStrength = fatalNone
			ev.dnsSymptom = false
			return
		} else if isDestructorTerminalException(p, *ev) {
			st.inDestructor = false
			ev.destructor = true
			ev.tier = tierNone
			ev.fatalStrength = fatalNone
			ev.dnsSymptom = false
			return
		} else {
			st.inDestructor = false
		}
	}

	// Track Python tracebacks so source-code lines more deeply indented than
	// `File "...", line N` are marked sourceEcho (never fatal_pattern), and so
	// non-`*Error` terminal exceptions (like `django.core.exceptions.ImproperlyConfigured`)
	// are promoted instead of falling back to traceback_header_only.
	if isBareTracebackHeader(p.body) {
		st = c.stateFor(p.workerKey, true)
		*st = pythonWorkerState{inTraceback: true}
		return
	}
	if isPythonFileFrame(p.body) {
		st = c.stateFor(p.workerKey, true)
		st.inTraceback = true
		st.sawFileFrame = true
		st.afterFileFrame = true
		st.fileIndent = pythonLineIndent(p)
		st.echoLines = 0
		ev.sourceEcho = true
		if ev.tier == tierFatal {
			ev.tier = tierError
			ev.fatalStrength = fatalNone
		}
		return
	}

	if st != nil && st.inTraceback {
		indent := pythonLineIndent(p)
		if st.afterFileFrame && ev.fatalStrength != fatalHard && indent > st.fileIndent && st.echoLines < maxTracebackEchoLinesPerFrame {
			st.echoLines++
			ev.sourceEcho = true
			ev.fatalStrength = fatalNone
			if ev.tier == tierFatal {
				ev.tier = tierError
			}
			return
		}
		// A non-indented (or less-indented) line after a File frame terminates
		// the traceback. Promote custom Python exception classes that don't end
		// in Error/Exception (e.g. `django.core.exceptions.ImproperlyConfigured: ...`).
		sawFrame := st.sawFileFrame
		st.inTraceback = false
		st.sawFileFrame = false
		st.afterFileFrame = false
		if sawFrame && ev.tier == tierNone && p.level.Source != logLevelSourceHeader {
			candidate := stripPythonLoggerPrefix(p)
			if pythonTerminalExceptionRe.MatchString(candidate) && !strings.HasPrefix(candidate, "INFO") && !strings.HasPrefix(candidate, "WARN") {
				ev.tier = tierFatal
				ev.fatalStrength = fatalException
				ev.anchor = candidate
			}
		}
	}
}

func extractWorkerKey(payload, body string) string {
	if m := workerParenPrefixPattern.FindStringSubmatch(body); m != nil {
		return m[1]
	}
	return ""
}

func matchesPythonDestructorHeader(line string) bool {
	return strings.Contains(line, "Exception ignored ") && pythonDestructorPattern.MatchString(line)
}

func isPythonFileFrame(line string) bool {
	return strings.Contains(line, `File "`) && pythonFileFramePattern.MatchString(line)
}

// pythonLineIndent measures indentation of the Python message text after any
// worker prefix (`(Worker pid=101) `) or bracketed logger tag (`[core.py:704] `).
// This lets uniformly-indented subprocess tracebacks distinguish `  File ...`
// (indent 2) from `    raise ...` (indent 4) and `  RuntimeError: ...` (indent 2).
func pythonLineIndent(p parsedLine) int {
	if n := countLeadingSpaces(p.payload); n > 0 {
		return n
	}
	s := p.body
	if p.workerKey != "" {
		prefix := "(" + p.workerKey + ") "
		if after, ok := strings.CutPrefix(s, prefix); ok {
			if n := countLeadingSpaces(after); n > 0 {
				return n
			}
			s = after
		}
	}
	if idx := strings.Index(s, "] "); idx >= 0 && idx < 120 {
		return countLeadingSpaces(s[idx+2:])
	}
	return 0
}

func stripPythonLoggerPrefix(p parsedLine) string {
	s := p.body
	if p.workerKey != "" {
		if after, ok := strings.CutPrefix(s, "("+p.workerKey+") "); ok {
			s = strings.TrimSpace(after)
		}
	}
	if idx := strings.Index(s, "] "); idx >= 0 && idx < 120 {
		s = strings.TrimSpace(s[idx+2:])
	}
	return s
}

func countLeadingSpaces(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] == ' ' {
			n++
		} else if s[i] == '\t' {
			n += 4
		} else {
			break
		}
	}
	return n
}

func isDestructorTerminalException(p parsedLine, ev lineEvidence) bool {
	if ev.fatalStrength == fatalHard {
		return false
	}
	if p.level.Source == logLevelSourceHeader && (p.level.Level == logLevelError || p.level.Level == logLevelWarn) {
		return false
	}
	return ev.fatalStrength == fatalException || ev.tier == tierError
}
