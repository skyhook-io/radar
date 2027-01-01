package logs

import (
	"encoding/json"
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
			// timestamp is prepended (skip already-double-timestamped cases and
			// negative invalid-timestamp fixtures).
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

func TestFilterLogs_StructuredSeverityParity(t *testing.T) {
	t.Run("Pino numeric warn, error, and fatal levels match while info stays excluded", func(t *testing.T) {
		raw := strings.Join([]string{
			`{"level":30,"time":1790720767281,"msg":"server started"}`,
			`{"level":40,"time":1790720767282,"msg":"slow query"}`,
			`{"level":50,"time":1790720767283,"msg":"request failed"}`,
			`{"level":60,"time":1790720767284,"msg":"fatal shutdown"}`,
		}, "\n")
		got := FilterLogs(raw)
		if got.Fallback || got.MatchedLines != 3 {
			t.Fatalf("expected 3 matched lines (warn+error+fatal, excluding info 30), got fallback=%v matched=%d lines=%#v", got.Fallback, got.MatchedLines, got.Lines)
		}
	})

	t.Run("Monolog numeric 200 INFO stays excluded while 400 ERROR matches", func(t *testing.T) {
		raw := strings.Join([]string{
			`{"level":100,"level_name":"DEBUG","message":"boot"}`,
			`{"level":200,"level_name":"INFO","message":"handled request"}`,
			`{"level":400,"level_name":"ERROR","message":"db connection failed"}`,
		}, "\n")
		got := FilterLogs(raw)
		if got.Fallback || got.MatchedLines != 1 || !strings.Contains(got.Lines[0], "db connection failed") {
			t.Fatalf("expected only Monolog 400 ERROR matched, got %#v", got)
		}
	})

	t.Run("CNPG Postgres nested error_severity matches FATAL and excludes routine LOG", func(t *testing.T) {
		raw := strings.Join([]string{
			`{"level":"info","logger":"postgres","msg":"record","record":{"error_severity":"LOG","message":"database system is ready"}}`,
			`{"level":"info","logger":"postgres","msg":"record","record":{"error_severity":"FATAL","message":"password authentication failed for user app"}}`,
		}, "\n")
		got := FilterLogs(raw)
		if got.Fallback || got.MatchedLines != 1 || !strings.Contains(got.Lines[0], "password authentication failed") {
			t.Fatalf("expected only CNPG FATAL matched, got %#v", got)
		}
	})

	t.Run("mixed logfmt, slog duplicate keys, and unquoted logfmt values match TS parity", func(t *testing.T) {
		raw := strings.Join([]string{
			`ts=2026-12-27T16:00:01Z level=40 levelname=ERROR msg="db pool exhausted"`,
			`ts=2026-12-27T16:00:02Z severity=17 severityText=ERROR msg="cannot open WAL"`,
			`ts=2026-12-27T16:00:03Z level=INFO msg="client log level set" level=error`,
			`ts=2026-12-27T16:00:04Z msg=[INFO] level=error component=worker`,
			`ts=2026-12-27T16:00:05Z host=svc-error:8080 level=info msg="upstream connected"`,
			`ts=2026-12-27T16:00:06Z msg=Error: level=info`,
		}, "\n")
		got := FilterLogs(raw)
		if got.Fallback || got.MatchedLines != 3 {
			t.Fatalf("expected exactly 3 error logfmt lines matched, got fallback=%v matched=%d lines=%#v", got.Fallback, got.MatchedLines, got.Lines)
		}
		// Unquoted Java exception in msg= still resolves as structured info in
		// detectLogLevel (TS parity) while FilterLogs rescues the concrete exception.
		excLine := `ts=2026-12-27T16:00:06Z msg=java.lang.IllegalStateException: level=info`
		if d := detectLogLevel(excLine); d.Level != logLevelInfo || d.Source != logLevelSourceStructured {
			t.Fatalf("detectLogLevel(%q) = %+v, want info/structured", excLine, d)
		}
		if res := FilterLogs("INFO startup\n" + excLine); res.Fallback || res.MatchedLines != 1 {
			t.Fatalf("expected FilterLogs to rescue concrete exception in structured INFO msg, got %#v", res)
		}
	})

	t.Run("authoritative INFO and benign false positives stay unmatched", func(t *testing.T) {
		raw := strings.Join([]string{
			`time=2026-09-30T10:00:00Z level=info msg="retrying after error: connection reset"`,
			`{"level":"info","message":"RequestCompleted GET / 404","error":null}`,
			`{"level":"info","logger":"instance","msg":"record","record":{"error_severity":"FATAL","message":"unrelated nested text"}}`,
			`[otel.javaagent 2026-09-29 22:31:56:986 +0000] [EndpointMetricCollector] INFO software.amazon.opentelemetry.EndpointCollector - Error rate 0`,
			`INFO all critical services healthy`,
			`GET /healthz 200 errors=0 debug=false`,
			`http_requests_total{status="error"} 0`,
			`2026-12-27T16:00:12Z health summary: 0 fatal, fatal: 0`,
			`2026-12-27T16:00:13Z non-fatal startup probe delay`,
			`2026-12-27T16:00:14Z Installing signal handlers: SIGSEGV, SIGABRT`,
			`2026-12-27T16:00:14Z msg="installing signal handlers" SIGSEGV`,
			`2026-12-27T16:00:15Z status={Phase:Running LastError:<nil>,PrevError:<nil>}`,
			`INFO query executed: SELECT * FROM logs WHERE message = 'out of memory'`,
			`INFO SELECT * FROM logs WHERE message='out of memory'`,
			`INFO SELECT * FROM logs WHERE message = 'panic: boom'`,
			`INFO SELECT * FROM logs WHERE message='panic: boom'`,
			`INFO rootfs mounted as read-only file system`,
			`INFO oom-kill monitor started`,
			`[info] received ERROR response`,
			`DEBUG ModuleNotFoundError: optional plugin absent`,
			`{"level":"debug","msg":"ModuleNotFoundError: optional plugin absent"}`,
			`{"level":"info","msg":"SELECT * FROM logs WHERE message = 'out of memory'"}`,
		}, "\n")
		got := FilterLogs(raw)
		if !got.Fallback || got.MatchedLines != 0 {
			t.Fatalf("benign/authoritative INFO lines must stay unmatched (fallback), got matched=%d lines=%#v", got.MatchedLines, got.Lines)
		}
	})

	t.Run("declared INFO/LOG/NOTICE/DEBUG/CNPG and unrecognized structured crash lines are rescued", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			line string
		}{
			{"postgres LOG segfault", "LOG:  server process (PID 72) was terminated by signal 11: Segmentation fault"},
			{"postgres LOG OOM fork", "LOG: could not fork new process for connection: Cannot allocate memory"},
			{"supervisord INFO entered FATAL state", "2026-09-29 22:33:00,972 INFO gave up: app entered FATAL state, too many start retries too quickly"},
			{"INFO Go runtime fatal error", "INFO fatal error: concurrent map read and map write"},
			{"CNPG LOG segfault", `{"level":"info","logger":"postgres","msg":"record","record":{"error_severity":"LOG","message":"server process (PID 72) was terminated by signal 11: Segmentation fault"}}`},
			{"CNPG LOG OOM", `{"level": "info", "logger": "postgres", "msg": "record", "record": {"error_severity": "LOG", "message": "could not fork: Cannot allocate memory"}}`},
			{"supervisord INFO SIGSEGV", "2026-09-29 22:33:00,972 INFO exited: app (terminated by SIGSEGV (core dumped); not expected)"},
			{"SIGSEGV death with unrelated install word", "worker terminated by SIGSEGV during install"},
			{"SIGSEGV signal without number with install word", "worker terminated by signal SIGSEGV during install"},
			{"SIGSEGV killed by signal colon with install word", "worker killed by signal: SIGSEGV during install"},
			{"SIGSEGV killed by signal colon number with install word", "worker killed by signal: 11 (SIGSEGV) during install"},
			{"airflow INFO ModuleNotFoundError", "2026-09-29 22:33:00,972 INFO - ModuleNotFoundError: No module named 'x'"},
			{"airflow INFO Traceback header", "{subprocess.py:93} INFO - Traceback (most recent call last):"},
			{"airflow INFO psql ERROR", `{subprocess.py:93} INFO - psql:db.sql:12: ERROR:  relation "foo" does not exist`},
			{"airflow INFO python ERROR:root", "INFO - ERROR:root:connection failed"},
			{"INFO bracketed FATAL", "INFO - [FATAL] Unable to load configuration"},
			{"INFO git fatal prefix", "INFO - fatal: unable to access remote repository"},
			{"php-fpm NOTICE Parse error", `NOTICE: PHP message: PHP Parse error:  syntax error, unexpected token "}" in /app/index.php on line 4`},
			{"php-fpm NOTICE Warning", "NOTICE: PHP message: PHP Warning:  mysqli_connect(): Connection refused"},
			{"WildFly INFO stdout ERROR", "INFO  [stdout] (ServerService Thread Pool -- 64) ERROR com.acme.Db - connection refused"},
			{"klog v2 quoted INFO panic", `I0929 22:27:48.228549       1 worker.go:42] "panic: runtime error: invalid memory address or nil pointer dereference"`},
			{"klog v2 quoted INFO exception", `I0929 22:27:48.228549       1 runner.go:88] "ModuleNotFoundError: No module named 'x'"`},
			{"console INFO quoted panic", `INFO worker stderr: "panic: assignment to entry in nil map"`},
			{"console INFO single-quoted panic", `INFO worker stderr: 'panic: boom'`},
			{"console INFO Python dict stderr panic", `INFO result: {'stderr': 'panic: runtime error: nil pointer'}`},
			{"console INFO unbalanced quote before Rust panic", `INFO thread 'foo"bar' panicked at src/main.rs:4:6: unexpected "token"`},
			{"JSON info with panic", `{"level":"info","msg":"panic: boom"}`},
			{"JSON info with multiline panic", `{"level":"info","msg":"worker stderr:\npanic: boom"}`},
			{"JSON debug with multiline panic", `{"level":"debug","msg":"worker stderr:\npanic: boom"}`},
			{"JSON info with multiline fatal error", `{"level":"info","msg":"job output:\nfatal error: all goroutines are asleep - deadlock!"}`},
			{"JSON info with multiline segfault", `{"level":"info","msg":"script output:\nSegmentation fault (core dumped)"}`},
			{"JSON info SIGSEGV with unrelated install metadata", `{"level":"info","stage":"install","msg":"signal: SIGSEGV"}`},
			{"JSON info SIGSEGV with install pod name", `{"level":"info","msg":"child crashed: SIGSEGV","pod":"install-crds-x7"}`},
			{"JSON info with quoted panic", `{"level":"info","msg":"worker stderr: \"panic: slice bounds out of range\""}`},
			{"JSON info with Traceback", `{"level":"info","msg":"Traceback (most recent call last):"}`},
			{"JSON info error field panic", `{"level":"info","msg":"worker exited","error":"panic: index out of range"}`},
			{"JSON info error field multiline panic", `{"level":"info","msg":"worker exited","err":"out:\npanic: index out of range"}`},
			{"JSON debug err SIGSEGV with unrelated install metadata", `{"level":"debug","msg":"worker exited","err":"signal: SIGSEGV","stage":"install"}`},
			{"structlog JSON info event panic", `{"level":"info","event":"panic: boom"}`},
			{"OTel JSON info body panic", `{"severity":9,"severityText":"INFO","body":"panic: worker stopped"}`},
			{"logfmt debug err panic", `level=debug msg="worker exited" err="panic: index out of range"`},
			{"logfmt info single-quoted err panic", `level=info msg="worker exited" err='panic: index out of range'`},
			{"logfmt info event before msg exception", `level=info event=worker_exit msg="ModuleNotFoundError: No module named 'x'"`},
			{"logfmt info empty msg falls through to event exception", `level=info msg="" event="ModuleNotFoundError: boom"`},
			{"logfmt info err SIGSEGV with install pod", `level=info pod=install-crds-x7 err="signal: SIGSEGV"`},
			{"logfmt info err SIGSEGV", `level=info msg="process exited" err="signal: SIGSEGV"`},
			{"unrecognized JSON level E panic", `{"level":"E","msg":"panic: boom"}`},
			{"unrecognized JSON level E error", `{"level":"E","msg":"error: db down"}`},
			{"npm ERR!", "npm ERR! code E404 Not Found"},
			{"glog SIGSEGV banner", "*** SIGSEGV (@0x0) received by PID 1 (TID 0x7f1a) from PID 0; stack trace: ***"},
			{"address already in use", "2026-12-27T16:00:10Z listen tcp :8080: bind: address already in use"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				got := FilterLogs("INFO startup\n" + tc.line + "\nINFO shutdown\n")
				if got.Fallback || got.MatchedLines != 1 || got.Lines[0] != tc.line {
					t.Fatalf("expected %q to be matched by FilterLogs, got fallback=%v matched=%d lines=%#v", tc.line, got.Fallback, got.MatchedLines, got.Lines)
				}
			})
		}
	})

	t.Run("linear time on adversarial unterminated quotes and bare empty kvs", func(t *testing.T) {
		malformed := `msg="` + strings.Repeat(`\"`, 5000)
		if got := detectLogLevel(malformed); got.Level != logLevelUnknown || got.Source != logLevelSourceNone {
			t.Fatalf("unexpected level for malformed unterminated quote: %+v", got)
		}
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

func TestStripANSI(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"plain line", "plain line"},
		{"\x1b[31mFATAL:\x1b[0m crash", "FATAL: crash"},
		{"\x1b[?25l\x1b[1;33mWARN\x1b[0m hidden cursor\x1b[?25h", "WARN hidden cursor"},
		{"\x1b[38:2::255:0:0mFATAL:\x1b[0m\x1b(B truecolor", "FATAL: truecolor"},
		{"\x1b]8;;https://example.com\x07click\x1b]8;;\x07 error", "click error"},
		{"\x1b]8;;https://example.com\x1b\\link\x1b]8;;\x1b\\ boom", "link boom"},
		// Unclosed OSC must not swallow the following line up to a later BEL/ST.
		{"\x1b]8;;unclosed\nFATAL: real error\n\x1b]8;;\x07tail", "]8;;unclosed\nFATAL: real error\ntail"},
		// Bare ESC bytes are removed so they cannot split tokens before redaction.
		{"Bearer \x1btoken", "Bearer token"},
	}
	for _, tc := range cases {
		if got := StripANSI(tc.in); got != tc.want {
			t.Fatalf("StripANSI(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
