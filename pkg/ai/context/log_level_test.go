package context

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

type logSeverityFixture struct {
	Cases []struct {
		Name   string         `json:"name"`
		Line   string         `json:"line"`
		Level  logLevel       `json:"level"`
		Source logLevelSource `json:"source"`
		Fatal  bool           `json:"fatal"`
	} `json:"cases"`
}

func TestDetectLogLevel_SharedConformanceFixture(t *testing.T) {
	data, err := os.ReadFile("testdata/log_severity.json")
	if err != nil {
		t.Fatalf("read shared log_severity.json fixture: %v", err)
	}
	var fixture logSeverityFixture
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatalf("unmarshal log_severity.json: %v", err)
	}
	if len(fixture.Cases) == 0 {
		t.Fatal("shared log_severity.json fixture has no cases")
	}

	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			got := detectLogLevel(tc.Line)
			if got.Level != tc.Level || got.Source != tc.Source || got.Fatal != tc.Fatal {
				t.Errorf("detectLogLevel(%q) = %+v, want level=%q source=%q fatal=%v", tc.Line, got, tc.Level, tc.Source, tc.Fatal)
			}
			// Verify kubelet `--timestamps` parity when an outer RFC3339 transport
			// timestamp is prepended (covers both untimestamped and single-timestamped
			// application lines; skip already-double-timestamped cases and negative
			// invalid-timestamp fixtures).
			if !strings.Contains(tc.Name, "double-timestamped") && !strings.Contains(tc.Name, "invalid ") {
				prefixed := "2026-09-30T10:00:00.123456Z " + tc.Line
				gotPrefixed := detectLogLevel(prefixed)
				if gotPrefixed.Level != tc.Level || gotPrefixed.Source != tc.Source || gotPrefixed.Fatal != tc.Fatal {
					t.Errorf("detectLogLevel(%q) [kubelet-prefixed] = %+v, want level=%q source=%q fatal=%v", prefixed, gotPrefixed, tc.Level, tc.Source, tc.Fatal)
				}
			}
		})
	}
}

func TestAnalyzeLogs_StructuredSeverityParity(t *testing.T) {
	t.Run("Pino numeric error and fatal levels are matched and ranked", func(t *testing.T) {
		raw := strings.Join([]string{
			`{"level":30,"time":1790720767281,"msg":"server started"}`,
			`{"level":40,"time":1790720767282,"msg":"slow query"}`,
			`{"level":50,"time":1790720767283,"msg":"request failed"}`,
			`{"level":60,"time":1790720767284,"msg":"fatal shutdown"}`,
		}, "\n")
		got := AnalyzeLogs(raw)
		if got.Filtered.Fallback {
			t.Fatalf("expected structured Pino match, got fallback: %#v", got)
		}
		if got.CrashLineKind != CrashLineFatalPattern || !strings.Contains(got.CrashLine, `"level":60`) {
			t.Fatalf("expected Pino level 60 fatal crash line, got [%s] %q", got.CrashLineKind, got.CrashLine)
		}
		if got.Filtered.MatchedLines != 3 {
			t.Fatalf("expected 3 matched lines (warn+error+fatal, excluding info 30), got %d: %#v", got.Filtered.MatchedLines, got.Filtered.Lines)
		}
	})

	t.Run("Monolog numeric 200 INFO does not become Fatal while 400 ERROR matches", func(t *testing.T) {
		raw := strings.Join([]string{
			`{"level":100,"level_name":"DEBUG","message":"boot"}`,
			`{"level":200,"level_name":"INFO","message":"handled request"}`,
			`{"level":400,"level_name":"ERROR","message":"db connection failed"}`,
		}, "\n")
		got := AnalyzeLogs(raw)
		if got.Filtered.Fallback || got.Filtered.MatchedLines != 1 {
			t.Fatalf("expected only Monolog 400 ERROR matched, got fallback=%v matched=%d lines=%#v", got.Filtered.Fallback, got.Filtered.MatchedLines, got.Filtered.Lines)
		}
		if !strings.Contains(got.CrashLine, "db connection failed") {
			t.Fatalf("expected Monolog ERROR crash line, got [%s] %q", got.CrashLineKind, got.CrashLine)
		}
	})

	t.Run("CNPG Postgres nested error_severity promotes FATAL and ignores LOG", func(t *testing.T) {
		raw := strings.Join([]string{
			`{"level":"info","logger":"postgres","msg":"record","record":{"error_severity":"LOG","message":"database system is ready"}}`,
			`{"level":"info","logger":"postgres","msg":"record","record":{"error_severity":"FATAL","message":"password authentication failed for user app"}}`,
		}, "\n")
		got := AnalyzeLogs(raw)
		if got.Filtered.Fallback {
			t.Fatalf("expected CNPG FATAL match, got fallback")
		}
		if got.Filtered.MatchedLines != 1 {
			t.Fatalf("expected only CNPG FATAL matched (not LOG), got %d: %#v", got.Filtered.MatchedLines, got.Filtered.Lines)
		}
		if got.CrashLineKind != CrashLineFatalPattern || !strings.Contains(got.CrashLine, "password authentication failed") {
			t.Fatalf("expected CNPG FATAL crash line, got [%s] %q", got.CrashLineKind, got.CrashLine)
		}
	})

	t.Run("authoritative INFO lines with error/critical prose or error=null do not falsely match", func(t *testing.T) {
		raw := strings.Join([]string{
			`time=2026-09-30T10:00:00Z level=info msg="retrying after error: connection reset"`,
			`{"level":"info","message":"RequestCompleted GET / 404","error":null}`,
			`{"level":"info","logger":"instance","msg":"record","record":{"error_severity":"FATAL","message":"unrelated nested text"}}`,
			`[otel.javaagent 2026-09-29 22:31:56:986 +0000] [EndpointMetricCollector] INFO software.amazon.opentelemetry.EndpointCollector - Error rate 0`,
			`INFO all critical services healthy`,
			`GET /healthz 200 errors=0 debug=false`,
		}, "\n")
		got := AnalyzeLogs(raw)
		if !got.Filtered.Fallback || got.Filtered.MatchedLines != 0 {
			t.Fatalf("authoritative INFO / zero-error lines must stay unmatched (fallback), got matched=%d lines=%#v", got.Filtered.MatchedLines, got.Filtered.Lines)
		}
	})

	t.Run("declared LOG/INFO/CNPG and unrecognized structured crash lines beat trailing shutdown WARN", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			line string
		}{
			{"postgres LOG segfault", "LOG:  server process (PID 72) was terminated by signal 11: Segmentation fault"},
			{"postgres LOG OOM fork", "LOG: could not fork new process for connection: Cannot allocate memory"},
			{"supervisord INFO entered FATAL state", "2026-09-29 22:33:00,972 INFO gave up: app entered FATAL state, too many start retries too quickly"},
			{"WARN db FATAL auth failed", "WARN db: failed to connect: FATAL: password authentication failed"},
			{"INFO Go runtime fatal error", "INFO fatal error: concurrent map read and map write"},
			{"CNPG LOG segfault", `{"level":"info","logger":"postgres","msg":"record","record":{"error_severity":"LOG","message":"server process (PID 72) was terminated by signal 11: Segmentation fault"}}`},
			{"CNPG LOG spaced JSON OOM", `{"level": "info", "logger": "postgres", "msg": "record", "record": {"error_severity": "LOG", "message": "could not fork: Cannot allocate memory"}}`},
			{"WARN Java OutOfMemoryError", "WARN TaskSetManager: Lost task 0.0: java.lang.OutOfMemoryError: Java heap space"},
			{"WARN no space left on device", "WARN wal writer: no space left on device"},
			{"supervisord INFO SIGSEGV", "2026-09-29 22:33:00,972 INFO exited: app (terminated by SIGSEGV (core dumped); not expected)"},
			{"airflow INFO ModuleNotFoundError", "2026-09-29 22:33:00,972 INFO - ModuleNotFoundError: No module named 'x'"},
			{"JSON info with panic", `{"level":"info","msg":"panic: boom"}`},
			{"unrecognized JSON level E panic", `{"level":"E","msg":"panic: boom"}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				got := AnalyzeLogs("WARN startup\n" + tc.line + "\nWARN shutting down\n")
				if got.Filtered.Fallback {
					t.Fatalf("expected %q to be matched", tc.line)
				}
				if got.CrashLine != tc.line {
					t.Fatalf("expected crash line %q over trailing WARN, got [%s] %q", tc.line, got.CrashLineKind, got.CrashLine)
				}
			})
		}

		// Unrecognized structured level carrying a generic error or trailing OS phrase still matches.
		unrecErr := AnalyzeLogs("WARN startup\n" + `{"level":"E","msg":"error: db down"}` + "\n")
		if unrecErr.Filtered.Fallback || !strings.Contains(unrecErr.CrashLine, "error: db down") {
			t.Fatalf("expected unrecognized JSON level E error to match, got fallback=%v crash=%q", unrecErr.Filtered.Fallback, unrecErr.CrashLine)
		}
		unrecOS := AnalyzeLogs("WARN startup\n" + `{"level":"E","msg":"dial tcp 10.0.0.5:5432: connect: connection refused"}` + "\n")
		if unrecOS.Filtered.Fallback || !strings.Contains(unrecOS.CrashLine, "connection refused") {
			t.Fatalf("expected unrecognized JSON level E trailing OS phrase to match, got fallback=%v crash=%q", unrecOS.Filtered.Fallback, unrecOS.CrashLine)
		}

		// Rescued INFO soft markers must yield to ordinary ERRORs in BOTH orders
		// (soft before ERROR, and ERROR before soft cleanup line).
		softThenError := AnalyzeLogs(strings.Join([]string{
			"INFO entrypoint: lsb_release: command not found, continuing",
			"ERROR failed to load config: DATABASE_URL is not set",
		}, "\n"))
		if !strings.Contains(softThenError.CrashLine, "DATABASE_URL is not set") {
			t.Fatalf("rescued INFO soft marker beat real ERROR: [%s] %q", softThenError.CrashLineKind, softThenError.CrashLine)
		}
		errorThenSoft := AnalyzeLogs(strings.Join([]string{
			"ERROR database unavailable",
			"INFO cleanup: helper: command not found",
		}, "\n"))
		if !strings.Contains(errorThenSoft.CrashLine, "database unavailable") {
			t.Fatalf("later rescued INFO soft marker displaced earlier ERROR: [%s] %q", errorThenSoft.CrashLineKind, errorThenSoft.CrashLine)
		}

		// Trailing WARN promoted via OS phrase (single OR repeated across the
		// trailing-window boundary) must not hide an earlier rescued exception.
		excThenWarnOS := AnalyzeLogs(strings.Join([]string{
			"2026-09-29 22:33:00,972 INFO - ModuleNotFoundError: No module named 'x'",
			"WARN otel exporter: dial tcp 10.0.0.2:4317: connect: connection refused",
			"INFO retrying",
			"WARN otel exporter: dial tcp 10.0.0.2:4317: connect: connection refused",
		}, "\n"))
		if !strings.Contains(excThenWarnOS.CrashLine, "ModuleNotFoundError") {
			t.Fatalf("repeated WARN connection refused displaced rescued ModuleNotFoundError: [%s] %q", excThenWarnOS.CrashLineKind, excThenWarnOS.CrashLine)
		}

		// Earlier unrelated ERROR before a traceback must not suppress a rescued
		// exception after the traceback header.
		errBeforeTB := AnalyzeLogs(strings.Join([]string{
			"ERROR retry failed",
			"Traceback (most recent call last):",
			"2026-09-29 22:33:00,972 INFO - ModuleNotFoundError: No module named 'x'",
		}, "\n"))
		if !strings.Contains(errBeforeTB.CrashLine, "ModuleNotFoundError") {
			t.Fatalf("earlier ERROR before traceback suppressed rescued ModuleNotFoundError: [%s] %q", errBeforeTB.CrashLineKind, errBeforeTB.CrashLine)
		}

		// Delegation wrapper beats earlier harmless INFO soft OS failure.
		softBeforeWrapper := AnalyzeLogs(strings.Join([]string{
			"INFO entrypoint: lsb_release: command not found, continuing",
			"RuntimeError: Engine core initialization failed. See root cause above.",
		}, "\n"))
		if !strings.Contains(softBeforeWrapper.CrashLine, "Engine core initialization failed") {
			t.Fatalf("early INFO soft OS marker beat delegation wrapper: [%s] %q", softBeforeWrapper.CrashLineKind, softBeforeWrapper.CrashLine)
		}

		// Rescued WARN exception preserves top stack frames in split Tail.
		var warnOOM strings.Builder
		warnOOM.WriteString("WARN TaskSetManager: Lost task 0.0: java.lang.OutOfMemoryError: Java heap space\n")
		warnOOM.WriteString("\tat org.apache.spark.Executor.run(Executor.java:10)\n")
		for i := 0; i < 25; i++ {
			fmt.Fprintf(&warnOOM, "\tat java.lang.Thread.run(Thread.java:%d)\n", 800+i)
		}
		gotWarnOOM := AnalyzeLogs(warnOOM.String())
		if !strings.Contains(strings.Join(gotWarnOOM.Filtered.Tail, "\n"), "Executor.run(Executor.java:10)") {
			t.Fatalf("rescued WARN exception lost top stack frame in Tail: %#v", gotWarnOOM.Filtered.Tail)
		}

		// Early harmless INFO command-not-found before a traceback with unmatched
		// exception stays traceback_header_only; later OS failure beats earlier one.
		softBeforeTB := AnalyzeLogs(strings.Join([]string{
			"INFO entrypoint: lsb_release: command not found, continuing",
			"Traceback (most recent call last):",
			"  File \"/app/wsgi.py\", line 1, in <module>",
			"django.core.exceptions.ImproperlyConfigured: missing SECRET_KEY",
		}, "\n"))
		if softBeforeTB.CrashLineKind != CrashLineHeaderOnly {
			t.Fatalf("early INFO soft OS marker hid traceback_header_only: [%s] %q", softBeforeTB.CrashLineKind, softBeforeTB.CrashLine)
		}
		twoSoftOS := AnalyzeLogs(strings.Join([]string{
			"INFO entrypoint: lsb_release: command not found, continuing",
			"2026-09-30 10:00:00.123 UTC [72] LOG:  could not write wal: No space left on device",
		}, "\n"))
		if !strings.Contains(twoSoftOS.CrashLine, "No space left on device") {
			t.Fatalf("earlier INFO soft OS marker beat later No space left on device: [%s] %q", twoSoftOS.CrashLineKind, twoSoftOS.CrashLine)
		}

		// Prose LOG mid-sentence does not hide OS failures (neither always-terminal nor trailing).
		proseLog := AnalyzeLogs("WARN startup\ntee: cannot open LOG file: Permission denied\n")
		if !strings.Contains(proseLog.CrashLine, "Permission denied") {
			t.Fatalf("prose LOG hid Permission denied: [%s] %q", proseLog.CrashLineKind, proseLog.CrashLine)
		}
		redoLog := AnalyzeLogs("WARN startup\ncould not extend REDO LOG file: no space left on device\n")
		if redoLog.Filtered.Fallback || !strings.Contains(redoLog.CrashLine, "no space left on device") {
			t.Fatalf("prose LOG hid no space left on device: fallback=%v [%s] %q", redoLog.Filtered.Fallback, redoLog.CrashLineKind, redoLog.CrashLine)
		}

		// Structured Pino fatal (level 60) immediately exits Python destructor tracking.
		destructorThenPino := AnalyzeLogs(strings.Join([]string{
			"Exception ignored in: <function Foo.__del__>",
			`{"level":60,"msg":"worker process died"}`,
		}, "\n"))
		if destructorThenPino.CrashLineKind != CrashLineFatalPattern || !strings.Contains(destructorThenPino.CrashLine, "worker process died") {
			t.Fatalf("structured Pino fatal was absorbed by destructor tracker: [%s] %q", destructorThenPino.CrashLineKind, destructorThenPino.CrashLine)
		}

		// Rescued INFO-prefixed panic preserves goroutine-1 head in split Tail.
		var infoPanic strings.Builder
		infoPanic.WriteString(`{"level":"info","msg":"panic: runtime error: nil pointer"}` + "\n")
		infoPanic.WriteString("goroutine 1 [running]:\n")
		for i := 0; i < 25; i++ {
			infoPanic.WriteString("worker.loop()\n")
		}
		gotInfoPanic := AnalyzeLogs(infoPanic.String())
		if !strings.Contains(strings.Join(gotInfoPanic.Filtered.Tail, "\n"), "goroutine 1 [running]:") {
			t.Fatalf("rescued INFO panic lost goroutine 1 head in Tail: %#v", gotInfoPanic.Filtered.Tail)
		}

		// WARN carrying SIGSEGV keeps fatal_pattern priority over later generic ERRORs.
		warnSig := AnalyzeLogs("WARN worker exited with SIGSEGV\nERROR cleanup failed\n")
		if warnSig.CrashLineKind != CrashLineFatalPattern || !strings.Contains(warnSig.CrashLine, "SIGSEGV") {
			t.Fatalf("expected WARN SIGSEGV to claim fatal_pattern, got [%s] %q", warnSig.CrashLineKind, warnSig.CrashLine)
		}
	})

	t.Run("Go panic stack frame runtime/panic.go stays in Tail without discarding goroutine head", func(t *testing.T) {
		raw := strings.Join([]string{
			"panic: runtime error: invalid memory address",
			"goroutine 1 [running]:",
			"main.serve()",
			"\t/usr/local/go/src/runtime/panic.go:785 +0x132",
			"\t/app/main.go:42 +0x18",
		}, "\n")
		got := AnalyzeLogs(raw)
		if got.Filtered.MatchedLines != 1 {
			t.Fatalf("runtime/panic.go frame must not match as error line: matched=%d lines=%#v", got.Filtered.MatchedLines, got.Filtered.Lines)
		}
		tailJoined := strings.Join(got.Filtered.Tail, "\n")
		if !strings.Contains(tailJoined, "goroutine 1 [running]:") || !strings.Contains(tailJoined, "runtime/panic.go:785") {
			t.Fatalf("expected full goroutine 1 frames in Tail, got %#v", got.Filtered.Tail)
		}
	})

	t.Run("ANSI-colored Python destructor block stays suppressed", func(t *testing.T) {
		raw := strings.Join([]string{
			"\x1b[33mWARN\x1b[0m low memory",
			"\x1b[36m(APIServer pid=123)\x1b[0m Exception ignored in: <function Foo.__del__>",
			"\x1b[36m(APIServer pid=123)\x1b[0m Traceback (most recent call last):",
			"\x1b[36m(APIServer pid=123)\x1b[0m   File \"/app/core.py\", line 704, in _stop",
			"\x1b[36m(APIServer pid=123)\x1b[0m     self._proc.close()",
			"\x1b[36m(APIServer pid=123)\x1b[0m AttributeError: 'NoneType' object has no attribute 'close'",
		}, "\n")
		got := AnalyzeLogs(raw)
		if got.CrashLineKind == CrashLineFatalPattern || strings.Contains(got.CrashLine, "AttributeError") {
			t.Fatalf("ANSI-colored destructor AttributeError must not become fatal crashCause: [%s] %q", got.CrashLineKind, got.CrashLine)
		}
	})

	t.Run("unterminated quoted string with many escaped quotes finishes in linear time", func(t *testing.T) {
		malformed := `msg="` + strings.Repeat(`\"`, 5000)
		got := detectLogLevel(malformed)
		if got.Level != logLevelUnknown || got.Source != logLevelSourceNone {
			t.Fatalf("unexpected level for malformed unterminated quote: %+v", got)
		}
	})

	t.Run("Python source lines ending in exception names do not displace real traceback exception", func(t *testing.T) {
		raw := strings.Join([]string{
			"Traceback (most recent call last):",
			`  File "/app/main.py", line 2, in <module>`,
			"    from app.errors import ConfigError",
			"    raise ValueError",
			"ImportError: cannot import name 'ConfigError' from 'app.errors'",
		}, "\n")
		got := AnalyzeLogs(raw)
		if got.CrashLineKind != CrashLineFatalPattern || !strings.HasPrefix(got.CrashLine, "ImportError:") {
			t.Fatalf("source lines displaced real ImportError: [%s] %q", got.CrashLineKind, got.CrashLine)
		}
	})

	t.Run("debug or info path components do not suppress terminal OS failure phrases", func(t *testing.T) {
		for _, line := range []string{
			"open /var/log/debug/app.log: permission denied",
			"open /etc/app/info/config.yaml: permission denied",
			"exec /usr/local/bin/debug: no such file or directory",
		} {
			got := AnalyzeLogs("WARN deprecated flag\n" + line + "\n")
			if got.CrashLine != line {
				t.Fatalf("expected terminal OS phrase %q to beat WARN, got [%s] %q", line, got.CrashLineKind, got.CrashLine)
			}
		}
	})

	t.Run("fallback OS-phrase highlight ignores authoritative INFO lines", func(t *testing.T) {
		raw := strings.Join([]string{
			"open /etc/secret/key.pem: permission denied",
			`2026-09-30T10:00:01Z INFO waiting for sidecar: connection refused`,
		}, "\n")
		got := AnalyzeLogs(raw)
		if !got.Filtered.Fallback {
			t.Fatalf("expected fallback mode, got %#v", got.Filtered)
		}
		if got.CrashLineKind != CrashLineLogTail {
			t.Fatalf("expected log_tail when INFO follows earlier OS phrase, got [%s] %q", got.CrashLineKind, got.CrashLine)
		}

		framed := strings.Join([]string{
			"open /etc/secret/key.pem: permission denied",
			"  at main.go:42",
		}, "\n")
		gotFramed := AnalyzeLogs(framed)
		if !gotFramed.Filtered.Fallback || gotFramed.CrashLineKind != CrashLineLogTail || gotFramed.CrashLine != "open /etc/secret/key.pem: permission denied" {
			t.Fatalf("expected OS phrase highlighted before frame with log_tail kind, got [%s] %q", gotFramed.CrashLineKind, gotFramed.CrashLine)
		}
	})

	t.Run("INFO-level structured, tab-delimited, and lowercase Unbound NXDOMAIN do not trigger DNS symptoms", func(t *testing.T) {
		raw := strings.Join([]string{
			`I0929 22:27:51.404929 1 dns.go:42] query missing.default.svc returned NXDOMAIN`,
			`{"severity":"INFO","msg":"query returned NXDOMAIN"}`,
			`{"level":30,"msg":"query returned NXDOMAIN"}`,
			"2026-09-30T10:00:00Z\tinfo\txds\tquery returned NXDOMAIN",
			`unbound[7:0] info: 10.0.0.5 foo.default.svc. A IN NXDOMAIN 0.000123 1 42`,
			`[1790720767] unbound[7:0] info: example.com. A IN NXDOMAIN`,
			`Dec 27 12:00:00 unbound[7:0] info: example.com. A IN NXDOMAIN`,
			`Dec 27 12:00:00 host unbound[7:0] info: example.com. A IN NXDOMAIN`,
			`Dec 27 12:00:00 host unbound: [1234:0] info: example.com. A IN NXDOMAIN`,
			`info: query returned NXDOMAIN`,
			`info query returned NXDOMAIN`,
		}, "\n")
		got := AnalyzeLogs(raw)
		if got.HasDNSSymptom {
			t.Fatalf("INFO-level DNS server logs must not trigger HasDNSSymptom")
		}

		// Negative controls: unprefixed client failures mentioning "info" or "debug" still trigger DNS symptoms.
		for _, clientLine := range []string{
			"** server can't find info.default.svc.cluster.local: NXDOMAIN\n",
			"** server can't find debug: NXDOMAIN\n",
		} {
			if !AnalyzeLogs(clientLine).HasDNSSymptom {
				t.Fatalf("client NXDOMAIN %q must still trigger HasDNSSymptom", clientLine)
			}
		}

		// Unbound INFO query mentioning lookup + .svc + NXDOMAIN must stay suppressed.
		if AnalyzeLogs("unbound[7:0] info: lookup foo.default.svc returned NXDOMAIN\n").HasDNSSymptom {
			t.Fatalf("unbound info lookup .svc NXDOMAIN must not trigger HasDNSSymptom")
		}
	})

	t.Run("sanitizeForKeywordLevel is linear on adversarial repeated bare empty kvs", func(t *testing.T) {
		for _, input := range []string{
			strings.Repeat("error=", 10000),
			strings.Repeat("error= ", 10000),
		} {
			_ = detectLogLevel(input)
		}
		if got := detectLogLevel("a=1 error= fatal= status=ok"); got.Level != logLevelUnknown {
			t.Fatalf("chained bare empty kvs should stay unknown, got %+v", got)
		}
	})
}
