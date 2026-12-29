package logs

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestAnalyzeLogs_VLLMBuriedRootCauseAcrossTailLengths verifies that a buried
// multi-worker NCCL root cause stays pinned as tail_lines grows: 4 worker
// processes emit 42 ERROR frames each + NCCL RuntimeError, followed by
// EngineCore frames + WorkerProc wrapper, followed by 98 APIServer INFO frames
// + EngineCore wrapper. CrashLine must remain pinned to the real NCCL root
// cause instead of jumping to the wrapper line.
func TestAnalyzeLogs_VLLMBuriedRootCauseAcrossTailLengths(t *testing.T) {
	var b strings.Builder
	for i := range 60 {
		fmt.Fprintf(&b, "2026-09-29T05:23:10Z (Init) INFO loading weight shard %d\n", i)
	}
	for w := 1; w <= 4; w++ {
		for i := range 42 {
			fmt.Fprintf(&b, "2026-09-29T05:23:15Z (Worker pid=505%d) ERROR 09-29 05:23:15 [multiproc_executor.py:944] frame %d\n", w, i)
		}
		fmt.Fprintf(&b, "2026-09-29T05:23:15Z (Worker pid=505%d) ERROR 09-29 05:23:15 [multiproc_executor.py:944] RuntimeError: NCCL error: unhandled cuda error (run with NCCL_DEBUG=INFO for details)\n", w)
	}
	for i := range 30 {
		fmt.Fprintf(&b, "2026-09-29T05:23:15Z (EngineCore pid=4662) ERROR frame %d\n", i)
	}
	b.WriteString("2026-09-29T05:23:15Z (EngineCore pid=4662) Exception: WorkerProc initialization failed due to an exception in a background process. See stack trace for root cause.\n")
	for i := range 98 {
		fmt.Fprintf(&b, "2026-09-29T05:23:16Z (APIServer pid=3686) INFO frame %d\n", i)
	}
	b.WriteString("2026-09-29T05:23:16Z (APIServer pid=3686) RuntimeError: Engine core initialization failed. See root cause above. Failed core proc(s): {}\n")

	all := strings.Split(strings.TrimSpace(b.String()), "\n")

	for _, tail := range []int{150, 175, 200, 250, 300, 350} {
		raw := strings.Join(all[len(all)-tail:], "\n")
		got := AnalyzeLogs(raw)
		if got.CrashLineKind != CrashLineFatalPattern || !strings.Contains(got.CrashLine, "NCCL error") {
			t.Errorf("tail=%d: got [%s] %q, want fatal_pattern with NCCL error", tail, got.CrashLineKind, got.CrashLine)
		}
		if len(got.Filtered.Lines) > maxFilteredLines {
			t.Errorf("tail=%d: rendered %d lines, exceeds cap %d", tail, len(got.Filtered.Lines), maxFilteredLines)
		}
		if !strings.Contains(strings.Join(got.Filtered.Lines, "\n"), "NCCL error") {
			t.Errorf("tail=%d: pinned NCCL error missing from Filtered.Lines", tail)
		}
	}

	// Short tail that only reaches the APIServer wrapper degrades honestly to
	// last_matched_line instead of claiming fatal_pattern on a delegation wrapper.
	short := strings.Join(all[len(all)-50:], "\n")
	gotShort := AnalyzeLogs(short)
	if gotShort.CrashLineKind != CrashLineLastMatchedLine || !strings.Contains(gotShort.CrashLine, "Engine core initialization failed") {
		t.Fatalf("short tail: got [%s] %q, want last_matched_line wrapper", gotShort.CrashLineKind, gotShort.CrashLine)
	}
}

func TestAnalyzeLogs_FatalStrengthHierarchy(t *testing.T) {
	cases := []struct {
		name     string
		lines    []string
		wantSub  string
		wantKind string
	}{
		{
			name: "hard panic beats earlier handled exception and declared FATAL",
			lines: []string{
				"ERROR ValueError: invalid header",
				"FATAL shutting down worker",
				"panic: runtime error: invalid memory address or nil pointer dereference",
			},
			wantSub:  "panic: runtime error",
			wantKind: CrashLineFatalPattern,
		},
		{
			name: "substantive FATAL beats earlier handled exception",
			lines: []string{
				"ERROR ValidationError: bad email format",
				"FATAL cannot connect to primary database after 5 retries",
			},
			wantSub:  "FATAL cannot connect to primary database",
			wantKind: CrashLineFatalPattern,
		},
		{
			name: "concrete exception beats generic exit banners",
			lines: []string{
				"ERROR RuntimeError: CUDA out of memory",
				"[CRITICAL] Worker failed to boot.",
				"CRITICAL Shutting down",
				"INFO gave up: app entered FATAL state",
			},
			wantSub:  "CUDA out of memory",
			wantKind: CrashLineFatalPattern,
		},
		{
			name: "FATAL with concrete detail is not treated as generic banner",
			lines: []string{
				"ERROR ValidationError: bad query param",
				"FATAL: cannot bind port 8080, exiting",
			},
			wantSub:  "cannot bind port 8080",
			wantKind: CrashLineFatalPattern,
		},
		{
			name: "secondary SIGABRT and Fatal Python error do not hide earlier root exception",
			lines: []string{
				"(Worker pid=10) ERROR RuntimeError: NCCL error: unhandled cuda error",
				"*** SIGABRT received ***",
				"Fatal Python error: Aborted",
			},
			wantSub:  "NCCL error",
			wantKind: CrashLineFatalPattern,
		},
		{
			name: "non-abort SIGSEGV outranks earlier handled exception",
			lines: []string{
				"ERROR KeyError: 'optional_flag'",
				"worker terminated by signal 11 (SIGSEGV) during install",
			},
			wantSub:  "SIGSEGV",
			wantKind: CrashLineFatalPattern,
		},
		{
			name: "nginx alert and crit yield to emerg",
			lines: []string{
				"2026/09/29 05:00:01 [alert] 1#1: worker process 42 exited on signal 9",
				"2026/09/29 05:00:02 [crit] 1#1: connect() to unix:/run/app.sock failed",
				"2026/09/29 05:00:03 [emerg] 1#1: bind() to 0.0.0.0:80 failed (98: Address already in use)",
			},
			wantSub:  "[emerg]",
			wantKind: CrashLineFatalPattern,
		},
		{
			name: "supervisord CRIT yields to FATAL",
			lines: []string{
				"2026-09-29 05:00:01,000 CRIT Supervisor is running as root.",
				"2026-09-29 05:00:05,000 FATAL Exited too quickly (process log may have details)",
			},
			wantSub:  "FATAL Exited too quickly",
			wantKind: CrashLineFatalPattern,
		},
		{
			name: "Go recovered panic yields to real crash",
			lines: []string{
				"ERROR http: recovered panic: nil pointer dereference in /healthz",
				"FATAL database migration checksum mismatch",
			},
			wantSub:  "FATAL database migration checksum mismatch",
			wantKind: CrashLineFatalPattern,
		},
		{
			name: "recovered panic alone degrades to last_matched_line",
			lines: []string{
				"INFO starting server",
				"ERROR http: recovered panic: nil pointer dereference",
			},
			wantSub:  "recovered panic",
			wantKind: CrashLineLastMatchedLine,
		},
		{
			name: "delegation wrapper even with FATAL prefix stays demoted below concrete crash",
			lines: []string{
				"ERROR RuntimeError: missing checkpoint weights",
				"FATAL: Engine core initialization failed. See root cause above.",
			},
			wantSub:  "missing checkpoint weights",
			wantKind: CrashLineFatalPattern,
		},
		{
			name: "SQL single-quoted literal inside INFO query does not false-trigger hard crash",
			lines: []string{
				`INFO db executing SELECT * FROM events WHERE message = 'panic: boom'`,
				"ERROR connection pool closed",
			},
			wantSub:  "connection pool closed",
			wantKind: CrashLineLastMatchedLine,
		},
		{
			name: "single-quoted subprocess panic in non-SQL INFO line is rescued",
			lines: []string{
				`INFO worker stderr: 'panic: assignment to entry in nil map'`,
				"WARN retry aborted",
			},
			wantSub:  "panic: assignment to entry in nil map",
			wantKind: CrashLineFatalPattern,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := AnalyzeLogs(strings.Join(tc.lines, "\n"))
			if got.CrashLineKind != tc.wantKind || !strings.Contains(got.CrashLine, tc.wantSub) {
				t.Fatalf("got [%s] %q, want [%s] containing %q", got.CrashLineKind, got.CrashLine, tc.wantKind, tc.wantSub)
			}
		})
	}
}

func TestAnalyzeLogs_StructuredFormats(t *testing.T) {
	cases := []struct {
		name     string
		raw      string
		wantSub  string
		wantKind string
	}{
		{
			name:     "JSON structlog exc_info carries real exception under generic msg",
			raw:      "{\"level\":\"error\",\"msg\":\"request failed\",\"exc_info\":\"Traceback (most recent call last):\\n  File \\\"/app/a.py\\\", line 9, in f\\n    raise RuntimeError('echo')\\nRuntimeError: cuda driver version insufficient\"}\n",
			wantSub:  "cuda driver version insufficient",
			wantKind: CrashLineFatalPattern,
		},
		{
			name:     "JSON stack array scanned cleanly",
			raw:      `{"level":"error","msg":"worker crashed","stack":["goroutine 1 [running]:","panic: close of closed channel"]}`,
			wantSub:  "panic: close of closed channel",
			wantKind: CrashLineFatalPattern,
		},
		{
			name:     "JSON structured signal SIGSEGV is hard fatal",
			raw:      "ERROR ValueError: bad input\n" + `{"level":"error","msg":"child exited","signal":"SIGSEGV"}`,
			wantSub:  `"signal":"SIGSEGV"`,
			wantKind: CrashLineFatalPattern,
		},
		{
			name:     "JSON structured signal SIGABRT preserves earlier root exception",
			raw:      "ERROR RuntimeError: NCCL timeout\n" + `{"level":"error","msg":"child exited","signal":"SIGABRT"}`,
			wantSub:  "NCCL timeout",
			wantKind: CrashLineFatalPattern,
		},
		{
			name:     "JSON aliased numeric logLevel 60 and MongoDB s:F",
			raw:      `{"logLevel":60,"msg":"cannot open WAL segment"}`,
			wantSub:  "cannot open WAL segment",
			wantKind: CrashLineFatalPattern,
		},
		{
			name:     "JSON MongoDB s:F",
			raw:      `{"s":"F","msg":"WiredTiger metadata corrupted"}`,
			wantSub:  "WiredTiger metadata corrupted",
			wantKind: CrashLineFatalPattern,
		},
		{
			name:     "JSON nested error object error.message",
			raw:      `{"level":"error","msg":"startup failed","error":{"message":"OutOfMemoryError: Java heap space"}}`,
			wantSub:  "OutOfMemoryError",
			wantKind: CrashLineFatalPattern,
		},
		{
			name:     "JSON wrapper fields.error and fields.stack",
			raw:      `{"level":"error","msg":"handler crash","fields":{"error":"panic: slice bounds out of range"}}`,
			wantSub:  "slice bounds out of range",
			wantKind: CrashLineFatalPattern,
		},
		{
			name:     "CloudNativePG postgres record FATAL",
			raw:      `{"level":"info","logger":"postgres","msg":"record","record":{"error_severity":"FATAL","message":"password authentication failed for user \"app\""}}`,
			wantSub:  "password authentication failed",
			wantKind: CrashLineFatalPattern,
		},
		{
			name:     "logfmt escaped newline in stack field",
			raw:      `level=error msg="worker died" stack="Traceback (most recent call last):\n  File \"a.py\", line 1\n    raise ValueError()\nRuntimeError: gpu lost"`,
			wantSub:  "RuntimeError: gpu lost",
			wantKind: CrashLineFatalPattern,
		},
		{
			name:     "structured DEBUG suppresses soft exception prose while rescuing hard panic",
			raw:      "{\"level\":\"debug\",\"msg\":\"ValueError: dry-run check\"}\n{\"level\":\"info\",\"msg\":\"ready\"}\n",
			wantSub:  `"ready"`,
			wantKind: CrashLineLogTail,
		},
		{
			name:     "structured DEBUG rescues hard panic",
			raw:      `{"level":"debug","msg":"panic: invariant violated"}`,
			wantSub:  "panic: invariant violated",
			wantKind: CrashLineFatalPattern,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := AnalyzeLogs(tc.raw)
			if got.CrashLineKind != tc.wantKind || !strings.Contains(got.CrashLine, tc.wantSub) {
				t.Fatalf("got [%s] %q, want [%s] containing %q", got.CrashLineKind, got.CrashLine, tc.wantKind, tc.wantSub)
			}
		})
	}
}

func TestAnalyzeLogs_WorkerScopedPythonContext(t *testing.T) {
	t.Run("interleaved worker destructor does not mask other worker crash", func(t *testing.T) {
		raw := strings.Join([]string{
			"(Worker pid=101) Exception ignored in: <function ResourceTracker.__del__ at 0x7f>",
			"(Worker pid=101) Traceback (most recent call last):",
			`(Worker pid=101)   File "/usr/lib/python3.12/multiprocessing/resource_tracker.py", line 100, in __del__`,
			"(Worker pid=101)     os.unlink(name)",
			"(Worker pid=102) RuntimeError: NCCL communicator init failed",
			"(Worker pid=101) FileNotFoundError: [Errno 2] No such file or directory",
		}, "\n")
		got := AnalyzeLogs(raw)
		if got.CrashLineKind != CrashLineFatalPattern || !strings.Contains(got.CrashLine, "NCCL communicator init failed") {
			t.Fatalf("got [%s] %q, want worker 102 NCCL error", got.CrashLineKind, got.CrashLine)
		}
		if strings.Contains(strings.Join(got.Filtered.Lines, "\n"), "FileNotFoundError") {
			t.Fatalf("destructor FileNotFoundError should be suppressed: %#v", got.Filtered.Lines)
		}
	})

	t.Run("destructor-only tail falls back to non-destructor line", func(t *testing.T) {
		raw := strings.Join([]string{
			"INFO shutting down cleanly",
			"Exception ignored in: <function Socket.__del__ at 0x7f>",
			"Traceback (most recent call last):",
			`  File "/app/sock.py", line 10, in __del__`,
			"    self.close()",
			"OSError: bad file descriptor",
		}, "\n")
		got := AnalyzeLogs(raw)
		if !got.Filtered.Fallback {
			t.Fatalf("expected Fallback=true for destructor-only logs, got %+v", got.Filtered)
		}
		if got.CrashLineKind != CrashLineLogTail || got.CrashLine != "INFO shutting down cleanly" {
			t.Fatalf("got [%s] %q, want non-destructor fallback line", got.CrashLineKind, got.CrashLine)
		}
	})

	t.Run("traceback source echo lines with raise/except are not chosen over real exception", func(t *testing.T) {
		raw := strings.Join([]string{
			"Traceback (most recent call last):",
			`  File "/app/main.py", line 42, in run`,
			"    except (ValueError, RuntimeError) as exc:",
			`  File "/app/main.py", line 50, in init_db`,
			"    raise ConnectionError('db down')",
			"psycopg2.OperationalError: FATAL: role \"app\" does not exist",
		}, "\n")
		got := AnalyzeLogs(raw)
		if got.CrashLineKind != CrashLineFatalPattern || !strings.Contains(got.CrashLine, "OperationalError") {
			t.Fatalf("got [%s] %q, want final OperationalError", got.CrashLineKind, got.CrashLine)
		}
	})
}

func TestAnalyzeLogs_PlainStderrOSRescueAndDNS(t *testing.T) {
	t.Run("plain stderr bind failure rescued over earlier warnings", func(t *testing.T) {
		raw := strings.Join([]string{
			"WARN config key deprecated",
			"listen tcp :8080: bind: address already in use",
		}, "\n")
		got := AnalyzeLogs(raw)
		if got.Filtered.Fallback {
			t.Fatal("expected matched=true for OS bind failure")
		}
		if got.CrashLineKind != CrashLineLastMatchedLine || !strings.Contains(got.CrashLine, "address already in use") {
			t.Fatalf("got [%s] %q, want bind address already in use", got.CrashLineKind, got.CrashLine)
		}
	})

	t.Run("exec no such file or directory rescued", func(t *testing.T) {
		raw := "exec /usr/local/bin/entrypoint: no such file or directory\n"
		got := AnalyzeLogs(raw)
		if got.Filtered.Fallback || !strings.Contains(got.CrashLine, "no such file or directory") {
			t.Fatalf("exec rescue failed: %+v", got)
		}
	})

	t.Run("benign read-only mount notice does not false-trigger", func(t *testing.T) {
		raw := "INFO /etc/config mounted as read-only file system\nINFO server ready\n"
		got := AnalyzeLogs(raw)
		if !got.Filtered.Fallback {
			t.Fatalf("benign mount notice triggered diagnostic filter: %+v", got.Filtered)
		}
	})

	t.Run("early DNS symptom pinned even in fallback mode and survives 50-line cap", func(t *testing.T) {
		var b strings.Builder
		b.WriteString("2026-09-29T05:00:00Z INFO dial tcp: lookup db.prod.svc.cluster.local: no such host\n")
		for i := range 30 {
			fmt.Fprintf(&b, "2026-09-29T05:00:%02dZ INFO retrying connection %d\n", i+1, i)
		}
		got := AnalyzeLogs(b.String())
		if !got.HasDNSSymptom || !got.Filtered.Fallback {
			t.Fatalf("expected HasDNSSymptom=true and Fallback=true, got %+v", got)
		}
		if len(got.Filtered.Lines) == 0 || !strings.Contains(got.Filtered.Lines[0], "no such host") {
			t.Fatalf("expected early DNS line pinned at head of fallback lines, got %#v", got.Filtered.Lines)
		}
	})

	t.Run("CoreDNS INFO NXDOMAIN access log suppressed", func(t *testing.T) {
		raw := `[INFO] 10.0.0.1:53 - 1 "A IN nope.default.svc.cluster.local. udp" NXDOMAIN`
		got := AnalyzeLogs(raw)
		if got.HasDNSSymptom {
			t.Fatalf("CoreDNS access log falsely set HasDNSSymptom")
		}
		if LineHasDNSSymptom(raw, false) {
			t.Fatalf("LineHasDNSSymptom falsely flagged CoreDNS INFO access log")
		}
	})
}

func TestCrashExcerpt_CentersAnchorAndProtectsSecrets(t *testing.T) {
	longJSON := `{"level":"error","msg":"request failed","blob":"` + strings.Repeat("a", 600) + `","stack":"Traceback (most recent call last):\nRuntimeError: CUDA out of memory"}`
	excerpt := CrashExcerpt(longJSON, 200)
	if utf8.RuneCountInString(excerpt) > 200 {
		t.Fatalf("excerpt exceeded 200 runes: %d", utf8.RuneCountInString(excerpt))
	}
	if !strings.Contains(excerpt, "CUDA out of memory") {
		t.Fatalf("excerpt lost crash anchor: %q", excerpt)
	}

	// Secret spanning cut boundary must never appear partially.
	withSecret := strings.Repeat("x", 180) + " postgres://app:hunter2-swordfish@db.prod.svc/app " + strings.Repeat("y", 200) + " panic: boom"
	secExcerpt := CrashExcerpt(withSecret, 160)
	if strings.Contains(secExcerpt, "hunter2") {
		t.Fatalf("excerpt leaked secret: %q", secExcerpt)
	}
	if !strings.Contains(secExcerpt, "panic: boom") {
		t.Fatalf("excerpt lost panic anchor: %q", secExcerpt)
	}
}

func TestAnalyzeLogs_TieredRenderingPreservesFatalAndBoundsLines(t *testing.T) {
	var b strings.Builder
	for i := range 40 {
		fmt.Fprintf(&b, "2026-09-29T05:00:%02dZ WARN slow query %d\n", i, i)
	}
	b.WriteString("2026-09-29T05:00:45Z FATAL disk quota exceeded on /var/lib/data\n")
	for i := range 40 {
		fmt.Fprintf(&b, "2026-09-29T05:01:%02dZ WARN retry backoff %d\n", i, i)
	}
	got := AnalyzeLogs(b.String())
	if len(got.Filtered.Lines) > maxFilteredLines {
		t.Fatalf("rendered %d lines, exceeds cap %d", len(got.Filtered.Lines), maxFilteredLines)
	}
	joined := strings.Join(got.Filtered.Lines, "\n")
	if !strings.Contains(joined, "FATAL disk quota exceeded") {
		t.Fatalf("FATAL line dropped by cap: %#v", got.Filtered.Lines)
	}
	if !strings.Contains(joined, "lines omitted") {
		t.Fatalf("expected omission sentinel in capped output: %#v", got.Filtered.Lines)
	}
}

func TestAnalyzeLogs_ArchitecturalInvariants(t *testing.T) {
	t.Run("vLLM advisory INFO out of memory does not beat real RuntimeError", func(t *testing.T) {
		raw := strings.Join([]string{
			"INFO 09-29 05:23:10 If you are running out of memory, consider decreasing gpu_memory_utilization",
			`{"level":"info","msg":"previous container OOMKilled"}`,
			`{"level":"debug","msg":"configured out of memory limit 4Gi"}`,
			"(Worker pid=5051) ERROR RuntimeError: NCCL error: unhandled cuda error",
		}, "\n")
		got := AnalyzeLogs(raw)
		if got.CrashLineKind != CrashLineFatalPattern || !strings.Contains(got.CrashLine, "NCCL error") {
			t.Fatalf("got [%s] %q, want NCCL error", got.CrashLineKind, got.CrashLine)
		}
	})

	t.Run("trailing INFO DNS retry does not displace explicit ERROR", func(t *testing.T) {
		raw := strings.Join([]string{
			"ERROR invalid model configuration",
			"INFO retry dial tcp: lookup db.default.svc: no such host",
		}, "\n")
		got := AnalyzeLogs(raw)
		if got.CrashLineKind != CrashLineLastMatchedLine || !strings.Contains(got.CrashLine, "invalid model configuration") {
			t.Fatalf("got [%s] %q, want explicit ERROR over weak INFO DNS retry", got.CrashLineKind, got.CrashLine)
		}
		if !got.HasDNSSymptom {
			t.Fatal("expected HasDNSSymptom=true")
		}
	})

	t.Run("successful INFO svc lookup and dnsmasq/unbound NXDOMAIN are not DNS failures", func(t *testing.T) {
		for _, line := range []string{
			"INFO lookup payments.shop.svc -> 10.0.0.4",
			"dnsmasq[123]: reply foo.default.svc is NXDOMAIN",
			"unbound[123]: info: 10.0.0.1 foo.default.svc. A IN NXDOMAIN",
		} {
			got := AnalyzeLogs(line)
			if got.HasDNSSymptom || !got.Filtered.Fallback {
				t.Errorf("%q falsely flagged DNS: hasDNS=%v fallback=%v", line, got.HasDNSSymptom, got.Filtered.Fallback)
			}
		}
	})

	t.Run("trailing logfmt level=debug never overrides authoritative ERROR header", func(t *testing.T) {
		raw := "ERROR failed to apply config level=debug component=api\n"
		got := AnalyzeLogs(raw)
		if got.Filtered.Fallback || got.CrashLineKind != CrashLineLastMatchedLine || !strings.Contains(got.CrashLine, "failed to apply config") {
			t.Fatalf("header ERROR overridden by trailing level=debug: %+v", got)
		}
	})

	t.Run("wrapper msg does not suppress real exception in exc_info of same JSON record", func(t *testing.T) {
		raw := `{"level":"error","msg":"Engine core initialization failed. See root cause above.","exc_info":"Traceback (most recent call last):\n  File \"/app/w.py\", line 9\n    raise RuntimeError('echo')\nRuntimeError: NCCL timeout"}`
		got := AnalyzeLogs(raw)
		if got.CrashLineKind != CrashLineFatalPattern || !strings.Contains(got.CrashAnchor, "NCCL timeout") {
			t.Fatalf("got [%s] anchor=%q, want fatal_pattern with NCCL timeout anchor", got.CrashLineKind, got.CrashAnchor)
		}
	})

	t.Run("hard panic in non-standard JSON output field is rescued", func(t *testing.T) {
		raw := `{"level":"info","msg":"child output","output":"panic: unexpected nil deref"}`
		got := AnalyzeLogs(raw)
		if got.CrashLineKind != CrashLineFatalPattern || !strings.Contains(got.CrashAnchor, "panic:") {
			t.Fatalf("got [%s] anchor=%q, want rescued hard panic", got.CrashLineKind, got.CrashAnchor)
		}
	})

	t.Run("uniformly indented traceback and Django ImproperlyConfigured promote cleanly", func(t *testing.T) {
		raw1 := strings.Join([]string{
			"  Traceback (most recent call last):",
			`  File "/app/worker.py", line 14, in run`,
			"    raise RuntimeError('echo')",
			"  RuntimeError: worker pool crashed",
		}, "\n")
		got1 := AnalyzeLogs(raw1)
		if got1.CrashLineKind != CrashLineFatalPattern || !strings.Contains(got1.CrashLine, "worker pool crashed") {
			t.Fatalf("uniformly indented traceback failed: [%s] %q", got1.CrashLineKind, got1.CrashLine)
		}

		raw2 := strings.Join([]string{
			"Traceback (most recent call last):",
			`  File "/app/settings.py", line 5, in <module>`,
			"    load_secret()",
			"django.core.exceptions.ImproperlyConfigured: SECRET_KEY must not be empty",
		}, "\n")
		got2 := AnalyzeLogs(raw2)
		if got2.CrashLineKind != CrashLineFatalPattern || !strings.Contains(got2.CrashLine, "ImproperlyConfigured") {
			t.Fatalf("non-*Error Python exception failed: [%s] %q", got2.CrashLineKind, got2.CrashLine)
		}
	})

	t.Run("earlier startup WARN does not hide later bare traceback header", func(t *testing.T) {
		raw := "WARN deprecated config flag\nTraceback (most recent call last):\n"
		got := AnalyzeLogs(raw)
		if got.CrashLineKind != CrashLineHeaderOnly || !strings.Contains(got.CrashLine, "Traceback") {
			t.Fatalf("got [%s] %q, want traceback_header_only", got.CrashLineKind, got.CrashLine)
		}
	})

	t.Run("mixed timestamped and untimestamped identical lines do not merge", func(t *testing.T) {
		raw := "2026-09-29T05:23:15Z ERROR timeout\nERROR timeout\n"
		got := AnalyzeLogs(raw)
		joined := strings.Join(got.Filtered.Lines, "\n")
		if strings.Contains(joined, "00:00:00") || len(got.Filtered.Lines) != 2 {
			t.Fatalf("mixed timestamp lines merged unexpectedly: %#v", got.Filtered.Lines)
		}
	})

	t.Run("fallback pinned early DNS line inserts omission sentinel when non-adjacent", func(t *testing.T) {
		var b strings.Builder
		b.WriteString("2026-09-29T05:00:00Z INFO dial tcp: lookup db.prod.svc: no such host\n")
		for i := range 30 {
			fmt.Fprintf(&b, "2026-09-29T05:00:%02dZ INFO heartbeat %d\n", i+1, i)
		}
		got := AnalyzeLogs(b.String())
		if !got.Filtered.Fallback || len(got.Filtered.Lines) < 2 || !strings.Contains(got.Filtered.Lines[1], "lines omitted") {
			t.Fatalf("expected omission sentinel after pinned early DNS line, got %#v", got.Filtered.Lines[:min(3, len(got.Filtered.Lines))])
		}
	})

	t.Run("FATAL with concrete exception beats earlier handled exception", func(t *testing.T) {
		raw := strings.Join([]string{
			"ERROR ValidationError: invalid email format",
			"FATAL ConnectionError: cannot reach primary database",
		}, "\n")
		got := AnalyzeLogs(raw)
		if got.CrashLineKind != CrashLineFatalPattern || !strings.Contains(got.CrashLine, "ConnectionError") {
			t.Fatalf("got [%s] %q, want FATAL ConnectionError over earlier ValidationError", got.CrashLineKind, got.CrashLine)
		}
	})

	t.Run("DNS offset scan handles invalid UTF-8 and byte-expanding Unicode without panicking", func(t *testing.T) {
		for name, line := range map[string]string{
			"invalid_latin1": "\xe9\xe9\xe9\xe9\xe9\xe9\xe9 no such host",
			"unicode_expand": "ȺȺȺȺȺȺȺȺ dial tcp: lookup db.prod.svc: no such host",
		} {
			got := AnalyzeLogs(line)
			if !got.HasDNSSymptom {
				t.Errorf("%s: expected HasDNSSymptom=true", name)
			}
			excerpt := CrashExcerpt(strings.Repeat("x", 300)+line, 120)
			if !strings.Contains(excerpt, "no such host") {
				t.Errorf("%s: excerpt lost DNS anchor: %q", name, excerpt)
			}
		}
	})

	t.Run("linear O(n) rendering on 5000 matched lines", func(t *testing.T) {
		var b strings.Builder
		for i := range 5000 {
			fmt.Fprintf(&b, "ERROR request %d failed\n", i)
		}
		b.WriteString("FATAL out of file descriptors\n")
		got := AnalyzeLogs(b.String())
		if len(got.Filtered.Lines) > maxFilteredLines {
			t.Fatalf("rendered %d lines, exceeds cap %d", len(got.Filtered.Lines), maxFilteredLines)
		}
		if got.CrashLineKind != CrashLineFatalPattern || !strings.Contains(got.CrashLine, "out of file descriptors") {
			t.Fatalf("got [%s] %q, want FATAL", got.CrashLineKind, got.CrashLine)
		}
	})
}

func TestAnalyzeLogs_TeardownAndAppExitWrappers(t *testing.T) {
	t.Run("Envoy SIGTERM warning yields to earlier substantive xDS warning", func(t *testing.T) {
		raw := strings.Join([]string{
			`[2026-12-29 15:25:05.311][1][warning][config] [./source/extensions/config_subscription/grpc/grpc_stream.h:226] DeltaAggregatedResources gRPC config stream to xds_cluster closed since 658s ago: 14, no healthy upstream{no_healthy_upstream}`,
			`[2026-12-29 15:25:06.334][1][warning][main] [source/server/server.cc:970] caught ENVOY_SIGTERM`,
		}, "\n")
		got := AnalyzeLogs(raw)
		if got.CrashLineKind != CrashLineLastMatchedLine || !strings.Contains(got.CrashLine, "no healthy upstream") {
			t.Fatalf("got [%s] %q, want xds_cluster upstream warning instead of SIGTERM", got.CrashLineKind, got.CrashLine)
		}
	})

	t.Run("SIGTERM receipt still returned when it is the only matched line", func(t *testing.T) {
		raw := strings.Join([]string{
			`[2026-12-29 15:25:00.000][1][info][main] starting server`,
			`[2026-12-29 15:25:06.334][1][warning][main] [source/server/server.cc:970] caught ENVOY_SIGTERM`,
		}, "\n")
		got := AnalyzeLogs(raw)
		if got.CrashLineKind != CrashLineLastMatchedLine || !strings.Contains(got.CrashLine, "caught ENVOY_SIGTERM") {
			t.Fatalf("got [%s] %q, want SIGTERM when no other warning/error exists", got.CrashLineKind, got.CrashLine)
		}
	})

	t.Run("Mimir app-exit and dependency cascade wrappers yield to concrete object-storage error and preserve anchor", func(t *testing.T) {
		raw := strings.Join([]string{
			`ts=2026-12-29T15:29:43.300324586Z caller=sanity_check.go:43 level=error msg="Unable to successfully connect to configured object storage" err="blocks storage: unable to successfully send a request to object storage: Get \"http://radar-mimir-minio.radar-metrics-mimir.svc:9000/mimir-tsdb/?location=\": dial tcp 172.20.34.175:9000: connect: connection refused"`,
			`ts=2026-12-29T15:29:43.300539299Z caller=mimir.go:1187 level=error msg="module failed" module=sanity-check err="starting module sanity-check: invalid service state: Failed, expected: Running, failure: blocks storage: unable to successfully send a request to object storage: Get \"http://radar-mimir-minio.radar-metrics-mimir.svc:9000/mimir-tsdb/?location=\": dial tcp 172.20.34.175:9000: connect: connection refused"`,
			`ts=2026-12-29T15:29:43.300620631Z caller=mimir.go:1187 level=error msg="module failed" module=server err="failed to start server, because it depends on module sanity-check, which has failed: invalid service state: Failed, expected: Running, failure: starting module sanity-check: connection refused"`,
			`ts=2026-12-29T15:29:43.300656781Z caller=mimir.go:1187 level=error msg="module failed" module=store-gateway err="failed to start store-gateway, because it depends on module memberlist-kv, which has failed: context canceled"`,
			`ts=2026-12-29T15:29:43.303072546Z caller=log.go:157 level=error msg="error running application" err="failed services\ngithub.com/grafana/mimir/pkg/mimir.(*Mimir).Run\n\t/__w/mimir/mimir/pkg/mimir/mimir.go:1230\nmain.main\n\t/__w/mimir/mimir/cmd/mimir/main.go:234\nruntime.main\n\t/usr/local/go/src/runtime/proc.go:290"`,
		}, "\n")
		got := AnalyzeLogs(raw)
		if got.CrashLineKind != CrashLineLastMatchedLine || !strings.Contains(got.CrashLine, "radar-mimir-minio") || !strings.Contains(got.CrashLine, "connection refused") {
			t.Fatalf("got [%s] %q, want object storage connection refused error", got.CrashLineKind, got.CrashLine)
		}
		if strings.Contains(got.CrashLine, "because it depends on") || strings.Contains(got.CrashLine, "failed services") {
			t.Fatalf("picked cascade/exit wrapper instead of root error: %q", got.CrashLine)
		}
		excerpt := CrashExcerptWithAnchor(got.CrashLine, got.CrashAnchor, 320)
		if !strings.Contains(excerpt, "connection refused") || !strings.Contains(excerpt, "radar-mimir-minio") {
			t.Fatalf("320-rune excerpt dropped MinIO URL or connection refused anchor: %q", excerpt)
		}
	})

	t.Run("error running application with concrete non-cascade error is not demoted", func(t *testing.T) {
		raw := strings.Join([]string{
			`ts=2026-12-29T15:29:40Z level=error msg="optional cache warmup failed"`,
			`ts=2026-12-29T15:29:43Z level=error msg="error running application" err="invalid flag --foo"`,
		}, "\n")
		got := AnalyzeLogs(raw)
		if !strings.Contains(got.CrashLine, "invalid flag --foo") {
			t.Fatalf("concrete application error was wrongly demoted: %q", got.CrashLine)
		}
	})

	t.Run("received signal INT teardown receipt yields to earlier substantive warning", func(t *testing.T) {
		raw := strings.Join([]string{
			`level=warn msg="upstream health check failed: 503 Service Unavailable"`,
			`level=warn msg="received signal: INT"`,
		}, "\n")
		got := AnalyzeLogs(raw)
		if !strings.Contains(got.CrashLine, "503 Service Unavailable") {
			t.Fatalf("got %q, want earlier substantive warning instead of signal INT receipt", got.CrashLine)
		}
	})

	t.Run("substantive ERROR mentioning SIGTERM is not demoted below earlier WARN", func(t *testing.T) {
		raw := strings.Join([]string{
			`level=warn msg="deprecated flag --old"`,
			`level=error msg="received SIGTERM" err="flush WAL: corrupt checksum"`,
		}, "\n")
		got := AnalyzeLogs(raw)
		if !strings.Contains(got.CrashLine, "corrupt checksum") {
			t.Fatalf("substantive ERROR with SIGTERM msg was wrongly demoted: %q", got.CrashLine)
		}
	})

	t.Run("unleveled concrete OS and INFO DNS failures beat trailing SIGTERM warning", func(t *testing.T) {
		rawOS := strings.Join([]string{
			`dial tcp 10.0.0.1:5432: connect: connection refused`,
			`[2026-12-29 15:25:06.334][1][warning][main] [source/server/server.cc:970] caught ENVOY_SIGTERM`,
		}, "\n")
		if got := AnalyzeLogs(rawOS); !strings.Contains(got.CrashLine, "connection refused") {
			t.Fatalf("SIGTERM beat unleveled OS rescue: %q", got.CrashLine)
		}

		rawDNS := strings.Join([]string{
			`level=info msg="dial tcp: lookup db.prod.svc.cluster.local: no such host"`,
			`[2026-12-29 15:25:06.334][1][warning][main] [source/server/server.cc:970] caught ENVOY_SIGTERM`,
		}, "\n")
		if got := AnalyzeLogs(rawDNS); !strings.Contains(got.CrashLine, "no such host") {
			t.Fatalf("SIGTERM beat INFO DNS rescue: %q", got.CrashLine)
		}
	})

	t.Run("structured signal field and Gunicorn/SIGTERM-received formats demote cleanly", func(t *testing.T) {
		cases := []struct {
			name     string
			teardown string
		}{
			{"structured signal terminated", `level=warn msg="received signal" signal=terminated`},
			{"structured signal SIGTERM", `{"level":"warn","msg":"shutting down","signal":"SIGTERM"}`},
			{"gunicorn worker sent SIGTERM", `[2026-12-29 15:25:06 +0000] [1] [ERROR] Worker (pid:7) was sent SIGTERM!`},
			{"SIGTERM received", `WARN: SIGTERM received, shutting down gracefully`},
			{"received signal 15", `ERROR: received signal 15`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				raw := strings.Join([]string{
					`level=warn msg="upstream health check failed: 503 Service Unavailable"`,
					tc.teardown,
				}, "\n")
				if got := AnalyzeLogs(raw); !strings.Contains(got.CrashLine, "503 Service Unavailable") {
					t.Fatalf("got %q, want earlier substantive warning instead of %s", got.CrashLine, tc.name)
				}
			})
		}
	})

	t.Run("truncated Mimir tail prefers cascade quoting connection refused over bare failed services", func(t *testing.T) {
		raw := strings.Join([]string{
			`ts=2026-12-29T15:29:43.300620631Z caller=mimir.go:1187 level=error msg="module failed" module=server err="failed to start server, because it depends on module sanity-check, which has failed: blocks storage: dial tcp 172.20.34.175:9000: connect: connection refused"`,
			`ts=2026-12-29T15:29:43.303072546Z caller=log.go:157 level=error msg="error running application" err="failed services\ngithub.com/grafana/mimir/pkg/mimir.(*Mimir).Run\n\t/mimir.go:1230"`,
		}, "\n")
		got := AnalyzeLogs(raw)
		if !strings.Contains(got.CrashLine, "connection refused") {
			t.Fatalf("got %q, want cascade carrying connection refused over bare failed services", got.CrashLine)
		}
	})

	t.Run("concrete structured errors with failed services, context canceled, or banner err are not demoted", func(t *testing.T) {
		cases := []struct {
			name string
			line string
			want string
		}{
			{
				"failed services with concrete detail",
				`level=error msg="error running application" err="failed services: invalid ring config"`,
				"invalid ring config",
			},
			{
				"failed services prefix in concrete error",
				`level=error msg="probe check" err="failed services healthcheck: 503 Service Unavailable"`,
				"503 Service Unavailable",
			},
			{
				"substantive msg with context canceled err",
				`{"level":"error","msg":"database migration failed","err":"context canceled"}`,
				"database migration failed",
			},
			{
				"substantive msg with generic exit banner err",
				`{"level":"error","msg":"missing TLS cert /etc/tls/tls.crt","err":"exiting with code 1"}`,
				"missing TLS cert",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				raw := strings.Join([]string{
					`level=error msg="earlier non-fatal cache warmup miss"`,
					tc.line,
				}, "\n")
				if got := AnalyzeLogs(raw); !strings.Contains(got.CrashLine, tc.want) {
					t.Fatalf("got %q, want concrete error containing %q", got.CrashLine, tc.want)
				}
			})
		}
	})

	t.Run("recovered panic mentioning SIGTERM stays wrapper above WARN", func(t *testing.T) {
		raw := strings.Join([]string{
			`level=warn msg="slow startup"`,
			`level=error msg="recovered from panic: caught SIGTERM while flushing"`,
		}, "\n")
		got := AnalyzeLogs(raw)
		if !strings.Contains(got.CrashLine, "recovered from panic") {
			t.Fatalf("recovered panic was downgraded below WARN: %q", got.CrashLine)
		}
	})

	t.Run("truncated cascade with non-OS substantive cause beats bare failed services", func(t *testing.T) {
		cases := []struct {
			name   string
			detail string
		}{
			{"invalid config", "invalid ring config"},
			{"x509 tls", "x509: certificate signed by unknown authority"},
			{"deadline exceeded", "context deadline exceeded"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				raw := strings.Join([]string{
					`level=error msg="module failed" module=server err="failed to start server, because it depends on module ring, which has failed: ` + tc.detail + `"`,
					`ERROR: error running application: failed services`,
				}, "\n")
				if got := AnalyzeLogs(raw); !strings.Contains(got.CrashLine, tc.detail) {
					t.Fatalf("got %q, want cascade carrying %q over bare failed services", got.CrashLine, tc.detail)
				}
			})
		}
	})

	t.Run("unparsed JSON error object, extra reason key, and multiline non-stack failed services are not demoted", func(t *testing.T) {
		cases := []struct {
			name string
			line string
			want string
		}{
			{
				"non-string JSON error object with SIGTERM msg",
				`{"level":"error","msg":"received SIGTERM","error":{"code":"WAL_CORRUPT"}}`,
				"WAL_CORRUPT",
			},
			{
				"extra reason field with generic exiting msg",
				`level=error msg="exiting" reason="invalid license"`,
				"invalid license",
			},
			{
				"multiline failed services with concrete detail line",
				"level=error msg=\"error running application\" err=\"failed services\\ninvalid tenant configuration\"",
				"invalid tenant configuration",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				raw := strings.Join([]string{
					`level=warn msg="earlier warning"`,
					`level=error msg="earlier non-fatal cache miss"`,
					tc.line,
				}, "\n")
				if got := AnalyzeLogs(raw); !strings.Contains(got.CrashLine, tc.want) {
					t.Fatalf("got %q, want concrete error containing %q", got.CrashLine, tc.want)
				}
			})
		}
	})

	t.Run("klog header, numeric JSON signal, interrupt, and shutting-down teardown err demote cleanly without matching bare numbers", func(t *testing.T) {
		demoteCases := []struct {
			name string
			line string
		}{
			{"klog SIGTERM warning", `W1229 15:25:06.334 1 main.go:55] caught SIGTERM`},
			{"numeric JSON signal 15", `{"level":"warn","msg":"received signal","signal":15}`},
			{"shutting down on interrupt", `WARN: shutting down on interrupt`},
			{"structured generic msg with teardown err", `{"level":"error","msg":"shutting down","err":"received SIGTERM"}`},
		}
		for _, tc := range demoteCases {
			t.Run(tc.name, func(t *testing.T) {
				raw := strings.Join([]string{
					`level=warn msg="upstream health check failed: 503 Service Unavailable"`,
					tc.line,
				}, "\n")
				if got := AnalyzeLogs(raw); !strings.Contains(got.CrashLine, "503 Service Unavailable") {
					t.Fatalf("got %q, want earlier substantive warning instead of %s", got.CrashLine, tc.name)
				}
			})
		}

		// Bare number without "signal" must not be misclassified as teardown.
		rawBareNum := strings.Join([]string{
			`level=warn msg="earlier advisory"`,
			`level=error msg="stopping after 2"`,
		}, "\n")
		if got := AnalyzeLogs(rawBareNum); !strings.Contains(got.CrashLine, "stopping after 2") {
			t.Fatalf("bare numeric message was wrongly demoted as teardown: %q", got.CrashLine)
		}
	})

	t.Run("ECS error.message, stderr, object cause, secondary unparsed error, and dotted failed-services detail are not demoted", func(t *testing.T) {
		cases := []struct {
			name string
			line string
			want string
		}{
			{
				"ECS error.message with generic exiting message",
				`{"log.level":"error","message":"exiting","error.message":"invalid license"}`,
				"invalid license",
			},
			{
				"stderr payload with received SIGTERM msg",
				`{"level":"error","msg":"received SIGTERM","stderr":"failed to flush WAL: corrupt checksum"}`,
				"corrupt checksum",
			},
			{
				"object cause with received SIGTERM msg",
				`{"level":"error","msg":"received SIGTERM","cause":{"code":"WAL_CORRUPT"}}`,
				"WAL_CORRUPT",
			},
			{
				"secondary unparsed error object alongside generic err",
				`{"level":"error","msg":"received SIGTERM","err":"exiting","error":{"code":"WAL_CORRUPT"}}`,
				"WAL_CORRUPT",
			},
			{
				"dotted token after failed services is not treated as a Go stack frame",
				"level=error msg=\"error running application\" err=\"failed services\\ntenant.limit.exceeded\"",
				"tenant.limit.exceeded",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				raw := strings.Join([]string{
					`level=warn msg="earlier warning"`,
					`level=error msg="earlier non-fatal cache miss"`,
					tc.line,
				}, "\n")
				if got := AnalyzeLogs(raw); !strings.Contains(got.CrashLine, tc.want) {
					t.Fatalf("got %q, want concrete error containing %q", got.CrashLine, tc.want)
				}
			})
		}
	})

	t.Run("wrapped dskit context-canceled cascade yields to earlier concrete cascade on truncated tail, and caught SIGTERM shutting down demotes", func(t *testing.T) {
		rawCascade := strings.Join([]string{
			`level=error msg="module failed" module=server err="failed to start server, because it depends on module sanity-check, which has failed: blocks storage: dial tcp 172.20.34.175:9000: connect: connection refused"`,
			`level=error msg="module failed" module=memberlist-kv err="failed to start memberlist-kv, because it depends on module sanity-check, which has failed: invalid service state: Failed, expected: Running, failure: starting module sanity-check: context canceled."`,
		}, "\n")
		if got := AnalyzeLogs(rawCascade); !strings.Contains(got.CrashLine, "connection refused") {
			t.Fatalf("wrapped generic cancellation cascade overwrote concrete cascade: %q", got.CrashLine)
		}

		for _, line := range []string{
			`Warning: caught SIGTERM, shutting down`,
			`WARN: received SIGTERM signal`,
			`{"level":"warn","msg":"received SIGTERM","note":"kubelet reason: rollout"}`,
		} {
			raw := strings.Join([]string{
				`level=warn msg="upstream health check failed: 503 Service Unavailable"`,
				line,
			}, "\n")
			if got := AnalyzeLogs(raw); !strings.Contains(got.CrashLine, "503 Service Unavailable") {
				t.Fatalf("got %q, want earlier warning instead of %q", got.CrashLine, line)
			}
		}
	})

	t.Run("non-graceful signal, nested fields.cause, and multi-hop cancellation cascades behave safely", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			line string
			want string
		}{
			{
				"SIGKILL with generic exiting msg is not demoted",
				`{"level":"error","msg":"exiting","signal":"SIGKILL"}`,
				`"signal":"SIGKILL"`,
			},
			{
				"numeric signal 11 with generic exiting msg is not demoted",
				`{"level":"error","msg":"exiting","signal":11}`,
				`"signal":11`,
			},
			{
				"nested fields.cause with received SIGTERM msg is not demoted",
				`{"level":"ERROR","fields":{"message":"received SIGTERM","cause":"WAL checksum mismatch"}}`,
				"WAL checksum mismatch",
			},
			{
				"object cause with sentinel message and code is not demoted",
				`{"level":"error","msg":"exiting","cause":{"message":"none","code":"WAL_CORRUPT"}}`,
				"WAL_CORRUPT",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				raw := strings.Join([]string{
					`level=warn msg="earlier warning"`,
					`level=error msg="earlier non-fatal cache miss"`,
					tc.line,
				}, "\n")
				if got := AnalyzeLogs(raw); !strings.Contains(got.CrashLine, tc.want) {
					t.Fatalf("got %q, want %q", got.CrashLine, tc.want)
				}
			})
		}

		// Multi-hop dskit cascade ending in context canceled yields to earlier concrete cascade,
		// and a long non-OS cascade preserves its terminal cause anchor in CrashExcerptWithAnchor.
		rawMultiHop := strings.Join([]string{
			`level=error msg="module failed" module=server err="failed to start server, because it depends on module sanity-check, which has failed: ` + strings.Repeat("wrapper context ", 18) + `x509: certificate signed by unknown authority"`,
			`level=error msg="module failed" module=querier err="failed to start querier, because it depends on module ring, which has failed: invalid service state: Failed, expected: Running, failure: starting module ring: failed to start ring, because it depends on module memberlist-kv, which has failed: context canceled"`,
		}, "\n")
		got := AnalyzeLogs(rawMultiHop)
		if !strings.Contains(got.CrashLine, "x509: certificate signed by unknown authority") {
			t.Fatalf("multi-hop cancellation cascade overwrote earlier concrete cascade: %q", got.CrashLine)
		}
		if excerpt := CrashExcerptWithAnchor(got.CrashLine, got.CrashAnchor, 220); !strings.Contains(excerpt, "x509: certificate signed by unknown authority") {
			t.Fatalf("bounded excerpt dropped cascade x509 cause: %q (anchor=%q)", excerpt, got.CrashAnchor)
		}
	})

	t.Run("nested err beats top-level cause, multi-property error objects and reason objects stay protected, and sanitized OS anchors stay exact", func(t *testing.T) {
		// Top-level cause must not shadow nested fields.err fatal/DNS diagnostics.
		rawPrecedence := `{"level":"error","msg":"worker failed","cause":"startup aborted","fields":{"err":"RuntimeError: NCCL timeout"}}`
		if got := AnalyzeLogs(rawPrecedence); got.CrashLineKind != CrashLineFatalPattern || !strings.Contains(got.CrashLine, "RuntimeError: NCCL timeout") {
			t.Fatalf("top-level cause shadowed nested fields.err: [%s] %q", got.CrashLineKind, got.CrashLine)
		}

		// Multi-property JSON error/reason objects must not be demoted.
		for _, line := range []string{
			`{"level":"error","msg":"received SIGTERM","error":{"message":"exiting","detail":"WAL checksum mismatch"}}`,
			`{"level":"error","msg":"exiting","reason":{"message":"none","code":"WAL_CORRUPT"}}`,
		} {
			raw := strings.Join([]string{
				`level=warn msg="earlier warning"`,
				`level=error msg="earlier cache miss"`,
				line,
			}, "\n")
			if got := AnalyzeLogs(raw); !strings.Contains(got.CrashLine, "WAL") {
				t.Fatalf("structured object error/reason was wrongly demoted: %q", got.CrashLine)
			}
		}

		// Cascade in msg with concrete err beats bare failed services.
		rawMsgCascade := strings.Join([]string{
			`{"level":"error","msg":"failed to start server, because it depends on module ring, which has failed","err":"invalid ring config"}`,
			`ERROR: error running application: failed services`,
		}, "\n")
		if got := AnalyzeLogs(rawMsgCascade); !strings.Contains(got.CrashLine, "invalid ring config") {
			t.Fatalf("msg cascade with concrete err lost to bare failed services: %q", got.CrashLine)
		}

		// Cascade ending in context canceled + Go stack yields to earlier concrete cascade.
		rawStackCancel := strings.Join([]string{
			`level=error msg="module failed" module=server err="failed to start server, because it depends on module sanity-check, which has failed: dial tcp 10.0.0.1:9000: connect: connection refused"`,
			"level=error msg=\"module failed\" module=ring err=\"failed to start ring, because it depends on module sanity-check, which has failed: context canceled\\nmain.main\\n\\t/app/main.go:42\"",
		}, "\n")
		if got := AnalyzeLogs(rawStackCancel); !strings.Contains(got.CrashLine, "connection refused") {
			t.Fatalf("stack-suffixed cancellation cascade overwrote concrete cascade: %q", got.CrashLine)
		}

		// Sanitized OS anchor (URL query param after connection refused) stays intact in bounded excerpt.
		rawSanitizedOS := `level=error msg="` + strings.Repeat("startup telemetry ", 18) + `dial tcp 10.0.0.1:9000: connect: connection refused on http://svc/api?debug=1 (non-fatal retry)"`
		gotOS := AnalyzeLogs(rawSanitizedOS)
		if excerpt := CrashExcerptWithAnchor(gotOS.CrashLine, gotOS.CrashAnchor, 180); !strings.Contains(excerpt, "connection refused") {
			t.Fatalf("sanitized OS anchor dropped connection refused from excerpt: %q (anchor=%q)", excerpt, gotOS.CrashAnchor)
		}

		// Top-level error.message alias must not shadow nested fields.err fatal exceptions.
		rawAliasPrecedence := `{"level":"error","error.message":"startup aborted","fields":{"err":"RuntimeError: NCCL timeout"}}`
		if got := AnalyzeLogs(rawAliasPrecedence); got.CrashLineKind != CrashLineFatalPattern || !strings.Contains(got.CrashLine, "RuntimeError: NCCL timeout") {
			t.Fatalf("error.message alias shadowed nested fields.err: [%s] %q", got.CrashLineKind, got.CrashLine)
		}

		// Zap-style Go stacktrace field does not disable failed-services / SIGTERM demotion,
		// and wrapped dskit context canceled without "depends on" yields to earlier concrete error.
		rawZapStack := strings.Join([]string{
			`level=error msg="blocks storage unavailable: dial tcp 10.0.0.1:9000: connect: connection refused"`,
			`level=error msg="module failed" module=memberlist-kv err="starting module memberlist-kv: invalid service state: Failed, expected: Running, failure: context canceled"`,
			`{"level":"error","msg":"error running application","err":"failed services","stacktrace":"main.main\n\t/app/main.go:42","signal":0}`,
		}, "\n")
		if got := AnalyzeLogs(rawZapStack); !strings.Contains(got.CrashLine, "connection refused") {
			t.Fatalf("zap stacktrace / wrapped dskit context canceled / signal:0 hid concrete error: %q", got.CrashLine)
		}

		// Long JSON record protected by reason preserves reason in bounded excerpt,
		// parenthetical error prose on signal 15 is not demoted, and failure exit banners
		// with SIGTERM stay above WARN.
		rawReasonAnchor := `{"level":"error","msg":"received SIGTERM","padding":"` + strings.Repeat("x", 260) + `","reason":"permission denied opening /var/lib/data"}`
		gotReason := AnalyzeLogs(rawReasonAnchor)
		if excerpt := CrashExcerptWithAnchor(gotReason.CrashLine, gotReason.CrashAnchor, 180); !strings.Contains(excerpt, "permission denied") {
			t.Fatalf("bounded excerpt dropped reason anchor: %q (anchor=%q)", excerpt, gotReason.CrashAnchor)
		}

		for _, line := range []string{
			`ERROR: received signal 15 (WAL checksum mismatch)`,
			`{"level":"error","msg":"worker failed to boot","signal":"SIGTERM"}`,
		} {
			raw := strings.Join([]string{
				`level=warn msg="earlier advisory warning"`,
				line,
			}, "\n")
			if got := AnalyzeLogs(raw); strings.Contains(got.CrashLine, "earlier advisory warning") {
				t.Fatalf("substantive error/failure banner was wrongly demoted below WARN: %q", got.CrashLine)
			}
		}

		// Substantive primary error must not be pushed out of the excerpt by a trailing short `reason`.
		rawPrimaryOverReason := `{"error":"admission webhook denied pod: missing required securityContext field ` + strings.Repeat("details ", 45) + `","level":"error","msg":"reconcile failed","reason":"Invalid"}`
		gotPrimary := AnalyzeLogs(rawPrimaryOverReason)
		if excerpt := CrashExcerptWithAnchor(gotPrimary.CrashLine, gotPrimary.CrashAnchor, 180); !strings.Contains(excerpt, "admission webhook denied pod") {
			t.Fatalf("trailing reason metadata pushed primary error out of excerpt: %q (anchor=%q)", excerpt, gotPrimary.CrashAnchor)
		}

		// Logfmt displaced error, stacktrace+stderr, alias+cause fatal, cascade+reason:context-canceled,
		// and prose "which has failed validation" all behave accurately.
		rawLogfmtDisplaced := `level=error msg="received SIGTERM" err="dial tcp 10.0.0.1:5432: connect: connection refused" error="exiting"`
		if got := AnalyzeLogs(rawLogfmtDisplaced); !strings.Contains(got.CrashAnchor, "connection refused") {
			t.Fatalf("logfmt higher-priority error dropped displaced err anchor: anchor=%q", got.CrashAnchor)
		}

		rawStackAndStderr := strings.Join([]string{
			`level=warn msg="earlier warning"`,
			`{"level":"error","msg":"received SIGTERM","stacktrace":"sync.(*Once).doSlow\n\t/usr/local/go/src/sync/once.go:74","stderr":"failed to flush WAL: corrupt checksum"}`,
		}, "\n")
		if got := AnalyzeLogs(rawStackAndStderr); !strings.Contains(got.CrashLine, "corrupt checksum") {
			t.Fatalf("stacktrace shadowed stderr and allowed demotion: %q", got.CrashLine)
		}

		rawAliasAndCauseFatal := `{"level":"error","error.message":"startup aborted","cause":"RuntimeError: NCCL timeout"}`
		if got := AnalyzeLogs(rawAliasAndCauseFatal); got.CrashLineKind != CrashLineFatalPattern {
			t.Fatalf("error.message shadowed fatal cause: [%s] %q", got.CrashLineKind, got.CrashLine)
		}

		rawCascadeWithCancelReason := strings.Join([]string{
			`level=error msg="object storage connection refused"`,
			`level=error msg="failed to start ring, because it depends on module sanity-check, which has failed" reason="context canceled"`,
		}, "\n")
		if got := AnalyzeLogs(rawCascadeWithCancelReason); !strings.Contains(got.CrashLine, "object storage") {
			t.Fatalf("cascade with reason=context canceled bypassed demotion: %q", got.CrashLine)
		}

		rawProseFailedValidation := strings.Join([]string{
			`level=error msg="earlier non-fatal cache miss"`,
			`ERROR: cannot validate manifest because it depends on component schema, which has failed validation (missing spec.template)`,
		}, "\n")
		if got := AnalyzeLogs(rawProseFailedValidation); !strings.Contains(got.CrashLine, "missing spec.template") {
			t.Fatalf("unanchored cascade regex demoted prose validation error: %q", got.CrashLine)
		}

		// WARN/INFO `cause` must not promote to fatal_pattern ahead of a real ERROR (JSON and logfmt).
		for _, tc := range []struct {
			name string
			warn string
		}{
			{"JSON WARN cause", `{"level":"warn","msg":"retrying broker","cause":"TimeoutError: broker 1"}`},
			{"logfmt WARN cause before level", `msg="retrying broker" cause="TimeoutError: broker 1" level=warn`},
		} {
			raw := strings.Join([]string{
				tc.warn,
				`{"level":"error","msg":"invalid listen address, shutting down server"}`,
			}, "\n")
			if got := AnalyzeLogs(raw); !strings.Contains(got.CrashLine, "invalid listen address") {
				t.Fatalf("%s wrongly outranked real ERROR: [%s] %q", tc.name, got.CrashLineKind, got.CrashLine)
			}
		}

		// Primary error stays anchored even when trailing `reason` contains an OS phrase.
		rawPrimaryOverOSReason := `{"error":"admission webhook denied pod: missing required securityContext field ` + strings.Repeat("details ", 45) + `","level":"error","msg":"reconcile failed","reason":"permission denied"}`
		gotPrimOS := AnalyzeLogs(rawPrimaryOverOSReason)
		if excerpt := CrashExcerptWithAnchor(gotPrimOS.CrashLine, gotPrimOS.CrashAnchor, 180); !strings.Contains(excerpt, "admission webhook denied pod") {
			t.Fatalf("trailing OS reason displaced primary error from excerpt: %q (anchor=%q)", excerpt, gotPrimOS.CrashAnchor)
		}

		// Multiple secondary errors (error.message + stderr + cause) all stay inspectable,
		// cascade with shadowed stderr stays rankError, and bare error running application +
		// received SIGTERM with context canceled + signal="0" demote cleanly.
		rawMultiExtra := `{"level":"error","error.message":"startup aborted","stacktrace":"main.main\n\t/app/main.go:42","stderr":"worker exited","cause":"RuntimeError: NCCL timeout"}`
		if got := AnalyzeLogs(rawMultiExtra); got.CrashLineKind != CrashLineFatalPattern {
			t.Fatalf("multi-secondary fatal cause was dropped: [%s] %q", got.CrashLineKind, got.CrashLine)
		}

		rawCascadeStderr := strings.Join([]string{
			`level=error msg="earlier non-fatal cache miss"`,
			`{"level":"error","msg":"failed to start server, because it depends on module ring, which has failed: context canceled","stacktrace":"main.main\n\t/app/main.go:42","stderr":"failed to flush WAL: corrupt checksum"}`,
		}, "\n")
		if got := AnalyzeLogs(rawCascadeStderr); !strings.Contains(got.CrashLine, "corrupt checksum") {
			t.Fatalf("cascade with shadowed stderr lost to earlier error: %q", got.CrashLine)
		}

		rawBareExitAndCancel := strings.Join([]string{
			`level=error msg="module failed" module=server err="failed to start server, because it depends on module sanity-check, which has failed: invalid ring config"`,
			`level=error msg="received SIGTERM" err="context canceled" signal=0`,
			`level=error msg="error running application" stacktrace="main.main\n\t/app/main.go:42" stack="main.main\n\t/app/main.go:43"`,
		}, "\n")
		if got := AnalyzeLogs(rawBareExitAndCancel); !strings.Contains(got.CrashLine, "invalid ring config") {
			t.Fatalf("bare app-exit / SIGTERM+cancel / dual-stack logfmt hid concrete cascade: %q", got.CrashLine)
		}

		// Early OS phrase already inside prefix must preserve opening `msg` instead of shifting right into stacktrace.
		rawEarlyOS := `level=error msg="failed to connect to primary database" host=postgres-primary.prod.svc.cluster.local err="dial tcp 10.0.0.5:5432: connect: connection refused" stacktrace="` + strings.Repeat("frame ", 80) + `"`
		gotEarlyOS := AnalyzeLogs(rawEarlyOS)
		if ex := CrashExcerptWithAnchor(gotEarlyOS.CrashLine, gotEarlyOS.CrashAnchor, 240); !strings.Contains(ex, "failed to connect to primary database") || !strings.Contains(ex, "connection refused") {
			t.Fatalf("early OS anchor chopped off opening msg: %q", ex)
		}

		// Entity-failure msg without err is NOT demoted; secondary delegation wrapper does not demote primary FATAL/OS error;
		// multiple reason/detail values preserve concrete detail; Mongo/unleveled cause promotes DNS; stderr-only anchors cleanly;
		// and stderr="-" sentinel does not block SIGTERM demotion.
		rawEntityFail := strings.Join([]string{
			`level=error msg="earlier non-fatal cache miss"`,
			`{"level":"error","msg":"service failed","service":"db-migrator","exit_code":1}`,
		}, "\n")
		if got := AnalyzeLogs(rawEntityFail); !strings.Contains(got.CrashLine, "db-migrator") {
			t.Fatalf("entity-failure msg without err was wrongly demoted: %q", got.CrashLine)
		}

		rawSecondaryWrap := strings.Join([]string{
			`level=error msg="earlier non-fatal cache miss"`,
			`{"level":"fatal","error":"no space left on device","cause":"see root cause above"}`,
		}, "\n")
		if got := AnalyzeLogs(rawSecondaryWrap); !strings.Contains(got.CrashLine, "no space left on device") {
			t.Fatalf("secondary delegation wrapper demoted primary FATAL OS error: %q", got.CrashLine)
		}

		rawMultiReason := strings.Join([]string{
			`level=error msg="failed to start ring, because it depends on module sanity-check, which has failed" reason="context canceled" detail="invalid ring config"`,
			`ERROR: error running application: failed services`,
		}, "\n")
		if got := AnalyzeLogs(rawMultiReason); !strings.Contains(got.CrashLine, "invalid ring config") {
			t.Fatalf("multi reason/detail cascade lost concrete detail: %q", got.CrashLine)
		}

		rawMongoDNS := `{"s":"E","msg":"info sync failed","cause":"lookup db.prod.svc.cluster.local: no such host"}`
		if got := AnalyzeLogs(rawMongoDNS); !got.HasDNSSymptom {
			t.Fatalf("hint-resolved error cause dropped DNS symptom: %+v", got)
		}

		rawStderrOnly := `{"level":"error","msg":"received SIGTERM","padding":"` + strings.Repeat("p", 260) + `","stderr":"failed to flush WAL: corrupt checksum"}`
		gotStderr := AnalyzeLogs(rawStderrOnly)
		if ex := CrashExcerptWithAnchor(gotStderr.CrashLine, gotStderr.CrashAnchor, 180); !strings.Contains(ex, "corrupt checksum") {
			t.Fatalf("stderr-only record dropped stderr from bounded excerpt: %q", ex)
		}

		rawSentinelStderr := strings.Join([]string{
			`level=warn msg="upstream health check failed: 503 Service Unavailable"`,
			`{"level":"warn","msg":"received SIGTERM","stderr":"-"}`,
		}, "\n")
		if got := AnalyzeLogs(rawSentinelStderr); !strings.Contains(got.CrashLine, "503 Service Unavailable") {
			t.Fatalf("sentinel stderr blocked SIGTERM demotion: %q", got.CrashLine)
		}

		// Substantive primary error + secondary OS `cause` keeps primary error in bounded excerpt.
		rawPrimaryOverOSCause := `{"error":"admission webhook denied pod: missing required securityContext field ` + strings.Repeat("details ", 45) + `","level":"error","msg":"reconcile failed","cause":"permission denied"}`
		gotPrimCause := AnalyzeLogs(rawPrimaryOverOSCause)
		if ex := CrashExcerptWithAnchor(gotPrimCause.CrashLine, gotPrimCause.CrashAnchor, 180); !strings.Contains(ex, "admission webhook denied pod") {
			t.Fatalf("secondary OS cause displaced primary error from excerpt: %q", ex)
		}
	})

	t.Run("Loki/Tempo failed services, plain-text context canceled, space-dated SIGTERM, and late long crash anchors", func(t *testing.T) {
		rawLoki := strings.Join([]string{
			`level=error msg="blocks storage unavailable: dial tcp 10.0.0.1:9000: connect: connection refused"`,
			`level=error msg="error running loki" err="failed services\nmain.main\n\t/app/main.go:42"`,
		}, "\n")
		if got := AnalyzeLogs(rawLoki); !strings.Contains(got.CrashLine, "connection refused") {
			t.Fatalf("Loki failed services hid root error: %q", got.CrashLine)
		}

		rawPlainCancel := strings.Join([]string{
			`level=error msg="module failed" module=server err="failed to start server, because it depends on module ring, which has failed: invalid ring config"`,
			`ERROR: context canceled`,
		}, "\n")
		if got := AnalyzeLogs(rawPlainCancel); !strings.Contains(got.CrashLine, "invalid ring config") {
			t.Fatalf("plain-text ERROR: context canceled hid concrete cascade: %q", got.CrashLine)
		}

		rawSpaceDated := strings.Join([]string{
			`2026-12-29 15:25:00,100 WARNING upstream health check failed: 503 Service Unavailable`,
			`2026-12-29 15:25:06,334 WARNING received SIGTERM`,
		}, "\n")
		if got := AnalyzeLogs(rawSpaceDated); !strings.Contains(got.CrashLine, "503 Service Unavailable") {
			t.Fatalf("space-dated WARNING received SIGTERM was not demoted: %q", got.CrashLine)
		}

		// Late 90-rune RuntimeError starting near rune 250 must shift via windowAroundByte rather than cutting off checksum mismatch.
		rawLateRuntime := `{"ts":"2026-12-29T15:25:00Z","logger":"worker","pad":"` + strings.Repeat("m", 195) + `","err":"RuntimeError: failed to load /var/lib/models/weights/shard-0001.safetensors: checksum mismatch"}`
		gotLate := AnalyzeLogs(rawLateRuntime)
		if ex := CrashExcerptWithAnchor(gotLate.CrashLine, gotLate.CrashAnchor, 320); !strings.Contains(ex, "checksum mismatch") {
			t.Fatalf("late RuntimeError lost trailing reason under prefix shortcut: %q", ex)
		}
	})

	t.Run("secondary field guards: WARN error.message, secondary cascade/recovered-panic, primary OS over secondary DNS, and failed-services primaryGeneric", func(t *testing.T) {
		// Explicit WARN ECS error.message must not outrank a real ERROR.
		rawWarnAlias := strings.Join([]string{
			`{"log.level":"warn","message":"retrying","error.message":"TimeoutError: broker 1"}`,
			`{"log.level":"error","message":"invalid listen address, shutting down server"}`,
		}, "\n")
		if got := AnalyzeLogs(rawWarnAlias); !strings.Contains(got.CrashLine, "invalid listen address") {
			t.Fatalf("WARN error.message wrongly beat ERROR: [%s] %q", got.CrashLineKind, got.CrashLine)
		}

		// Secondary fieldExtraErr cascade or recovered panic must not demote primary standalone error.
		for _, line := range []string{
			`{"level":"error","error":"dial tcp 10.0.0.1:5432: connect: connection refused","cause":"because it depends on module db, which has failed: context canceled"}`,
			`{"level":"fatal","error":"no space left on device","cause":"recovered panic: flush aborted"}`,
		} {
			raw := strings.Join([]string{
				`level=error msg="earlier non-fatal cache miss"`,
				line,
			}, "\n")
			if got := AnalyzeLogs(raw); strings.Contains(got.CrashLine, "cache miss") {
				t.Fatalf("secondary field demoted primary error: %q", got.CrashLine)
			}
		}

		// Primary OS error stays anchored ahead of secondary DNS cause (while keeping HasDNSSymptom).
		rawPrimOSOverSecDNS := `{"level":"error","error":"no space left on device","padding":"` + strings.Repeat("x", 260) + `","cause":"lookup db.prod.svc: no such host"}`
		gotPrimDNS := AnalyzeLogs(rawPrimOSOverSecDNS)
		if !gotPrimDNS.HasDNSSymptom {
			t.Fatalf("expected HasDNSSymptom=true on secondary DNS cause")
		}
		if ex := CrashExcerptWithAnchor(gotPrimDNS.CrashLine, gotPrimDNS.CrashAnchor, 180); !strings.Contains(ex, "no space left on device") {
			t.Fatalf("secondary DNS cause displaced primary OS error from excerpt: %q", ex)
		}

		// Long failed-services record protected by trailing cause keeps trailing cause in bounded excerpt (application and loki).
		for _, app := range []string{"application", "loki"} {
			rawFailedServicesCause := `{"level":"error","msg":"error running ` + app + `","err":"failed services","padding":"` + strings.Repeat("p", 260) + `","cause":"invalid ring config"}`
			gotFSC := AnalyzeLogs(rawFailedServicesCause)
			if ex := CrashExcerptWithAnchor(gotFSC.CrashLine, gotFSC.CrashAnchor, 180); !strings.Contains(ex, "invalid ring config") {
				t.Fatalf("failed-services (%s) primaryGeneric dropped trailing cause from excerpt: %q", app, ex)
			}
		}

		// Secondary recovered panic must NOT become fatalHard and outrank a genuine fatal crash.
		rawSecRecov := strings.Join([]string{
			`{"level":"error","error":"request flush failed","cause":"recovered panic: flush aborted"}`,
			`{"level":"fatal","error":"database pool exhausted"}`,
		}, "\n")
		if got := AnalyzeLogs(rawSecRecov); !strings.Contains(got.CrashLine, "database pool exhausted") || got.CrashLineKind != CrashLineFatalPattern {
			t.Fatalf("secondary recovered panic wrongly escalated to fatalHard: [%s] %q", got.CrashLineKind, got.CrashLine)
		}

		// Substantive non-OS primary error keeps its prefix ahead of a secondary DNS cause (while keeping HasDNSSymptom).
		rawPrimNonOSOverSecDNS := `{"level":"error","error":"admission webhook denied pod: missing required securityContext field ` + strings.Repeat("details ", 45) + `","cause":"lookup db.prod.svc: no such host"}`
		gotPrimNonOS := AnalyzeLogs(rawPrimNonOSOverSecDNS)
		if !gotPrimNonOS.HasDNSSymptom {
			t.Fatalf("expected HasDNSSymptom=true on secondary DNS cause")
		}
		if ex := CrashExcerptWithAnchor(gotPrimNonOS.CrashLine, gotPrimNonOS.CrashAnchor, 180); !strings.Contains(ex, "admission webhook denied pod") {
			t.Fatalf("secondary DNS cause displaced non-OS primary error from excerpt: %q", ex)
		}

		// Loki/Tempo context canceled, cascade cancellation, and bare unprefixed `error running application` demote cleanly.
		rawLokiCancel := strings.Join([]string{
			`level=error msg="blocks storage unavailable: dial tcp 10.0.0.1:9000: connect: connection refused"`,
			`level=error msg="error running loki" err="context canceled"`,
		}, "\n")
		if got := AnalyzeLogs(rawLokiCancel); !strings.Contains(got.CrashLine, "connection refused") {
			t.Fatalf("Loki context canceled hid root error: %q", got.CrashLine)
		}
		rawLokiCascadeCancel := strings.Join([]string{
			`level=error msg="module failed" module=server err="failed to start server, because it depends on module sanity-check, which has failed: invalid ring config"`,
			`level=error msg="error running loki" err="failed to start store-gateway, because it depends on module memberlist-kv, which has failed: context canceled"`,
		}, "\n")
		if got := AnalyzeLogs(rawLokiCascadeCancel); !strings.Contains(got.CrashLine, "invalid ring config") {
			t.Fatalf("Loki cancel cascade overwrote substantive cascade: %q", got.CrashLine)
		}
		rawBareUnprefixed := strings.Join([]string{
			`level=error msg="blocks storage unavailable: dial tcp 10.0.0.1:9000: connect: connection refused"`,
			`error running application`,
		}, "\n")
		if got := AnalyzeLogs(rawBareUnprefixed); !strings.Contains(got.CrashLine, "connection refused") {
			t.Fatalf("bare unprefixed error running application hid root error: %q", got.CrashLine)
		}

		// Go stacktrace must not shadow extraReasons when stderr duplicates generic err.
		rawDupStderrReason := `{"level":"error","msg":"received SIGTERM","err":"exiting","padding":"` + strings.Repeat("p", 260) + `","stacktrace":"main.main\n\t/app/main.go:42","stderr":"exiting","reason":"invalid license"}`
		gotDupStderr := AnalyzeLogs(rawDupStderrReason)
		if ex := CrashExcerptWithAnchor(gotDupStderr.CrashLine, gotDupStderr.CrashAnchor, 180); !strings.Contains(ex, "invalid license") {
			t.Fatalf("Go stacktrace shadowed extraReason when stderr duplicated err: %q (anchor=%q)", ex, gotDupStderr.CrashAnchor)
		}

		// Substantive cascade detail beats earlier generic reason="context canceled" on long records,
		// promoted cause with generic msg stays anchored past long padding,
		// unstructured "error running application: failed services" in msg anchors trailing reason,
		// and timestamped/bracketed "error running application" demotes cleanly.
		rawCascadeDetailOverCancel := `{"level":"error","msg":"module failed","err":"failed to start ring, because it depends on module sanity-check, which has failed: context canceled","reason":"context canceled","padding":"` + strings.Repeat("p", 260) + `","detail":"invalid ring config"}`
		gotCascDetail := AnalyzeLogs(rawCascadeDetailOverCancel)
		if ex := CrashExcerptWithAnchor(gotCascDetail.CrashLine, gotCascDetail.CrashAnchor, 180); !strings.Contains(ex, "invalid ring config") {
			t.Fatalf("generic reason shadowed substantive cascade detail: %q (anchor=%q)", ex, gotCascDetail.CrashAnchor)
		}

		rawPromotedCause := `{"level":"error","msg":"received SIGTERM","padding":"` + strings.Repeat("p", 350) + `","cause":"WAL checksum mismatch"}`
		gotPromCause := AnalyzeLogs(rawPromotedCause)
		if ex := CrashExcerptWithAnchor(gotPromCause.CrashLine, gotPromCause.CrashAnchor, 180); !strings.Contains(ex, "WAL checksum mismatch") {
			t.Fatalf("promoted cause with generic msg was clipped past excerpt: %q (anchor=%q)", ex, gotPromCause.CrashAnchor)
		}

		rawMsgFailedServicesReason := `{"level":"error","msg":"error running application: failed services","padding":"` + strings.Repeat("p", 260) + `","reason":"invalid ring config"}`
		gotMsgFS := AnalyzeLogs(rawMsgFailedServicesReason)
		if ex := CrashExcerptWithAnchor(gotMsgFS.CrashLine, gotMsgFS.CrashAnchor, 180); !strings.Contains(ex, "invalid ring config") {
			t.Fatalf("unstructured failed-services msg dropped trailing reason: %q (anchor=%q)", ex, gotMsgFS.CrashAnchor)
		}

		for _, line := range []string{
			`2026-12-29 15:25:06,334 error running application`,
			`[main] error running application`,
			`error running application: failed services`,
		} {
			raw := strings.Join([]string{
				`level=error msg="blocks storage unavailable: dial tcp 10.0.0.1:9000: connect: connection refused"`,
				line,
			}, "\n")
			if got := AnalyzeLogs(raw); !strings.Contains(got.CrashLine, "connection refused") {
				t.Fatalf("%q hid root error: %q", line, got.CrashLine)
			}
		}

		// Long single-sentence primary error with no msg preserves its opening prefix,
		// concrete msg prefix before "error running application: failed services" stays substantive,
		// failed-services msg with promoted cause anchors the cause past padding, and
		// cascade with reason="exiting" skips exiting in favor of detail="invalid ring config".
		rawLongNoMsg := `{"level":"error","error":"admission webhook validate.kyverno.svc denied the request for pod api-1 in namespace prod because container app must set runAsNonRoot true and drop ALL Linux capabilities before scheduling"}`
		gotLongNoMsg := AnalyzeLogs(rawLongNoMsg)
		if ex := CrashExcerptWithAnchor(gotLongNoMsg.CrashLine, gotLongNoMsg.CrashAnchor, 180); !strings.Contains(ex, "admission webhook") {
			t.Fatalf("long primary error with empty msg chopped off opening prefix: %q (anchor=%q)", ex, gotLongNoMsg.CrashAnchor)
		}

		rawPrefixedFS := `{"level":"error","msg":"invalid ring configuration: error running application: failed services","padding":"` + strings.Repeat("p", 260) + `","reason":"context canceled"}`
		gotPrefixedFS := AnalyzeLogs(rawPrefixedFS)
		if ex := CrashExcerptWithAnchor(gotPrefixedFS.CrashLine, gotPrefixedFS.CrashAnchor, 180); !strings.Contains(ex, "invalid ring configuration") {
			t.Fatalf("prefixed failed-services msg was wrongly treated as generic: %q (anchor=%q)", ex, gotPrefixedFS.CrashAnchor)
		}

		rawMsgFSCause := `{"level":"error","msg":"error running application: failed services","padding":"` + strings.Repeat("p", 260) + `","cause":"invalid ring config"}`
		gotMsgFSCause := AnalyzeLogs(rawMsgFSCause)
		if ex := CrashExcerptWithAnchor(gotMsgFSCause.CrashLine, gotMsgFSCause.CrashAnchor, 180); !strings.Contains(ex, "invalid ring config") {
			t.Fatalf("failed-services msg with promoted cause clipped cause: %q (anchor=%q)", ex, gotMsgFSCause.CrashAnchor)
		}

		rawCascadeExitingReason := `{"level":"error","msg":"module failed","err":"failed to start ring, because it depends on module sanity-check, which has failed: context canceled","reason":"exiting","padding":"` + strings.Repeat("p", 260) + `","detail":"invalid ring config"}`
		gotCascExiting := AnalyzeLogs(rawCascadeExitingReason)
		if ex := CrashExcerptWithAnchor(gotCascExiting.CrashLine, gotCascExiting.CrashAnchor, 180); !strings.Contains(ex, "invalid ring config") {
			t.Fatalf("cascade reason=exiting shadowed detail=invalid ring config: %q (anchor=%q)", ex, gotCascExiting.CrashAnchor)
		}
	})
}

func BenchmarkAnalyzeLogs_1000LinesJSON(b *testing.B) {
	var sb strings.Builder
	for i := range 1000 {
		switch {
		case i == 420:
			fmt.Fprintf(&sb, "2026-09-29T05:23:15Z {\"level\":\"error\",\"msg\":\"worker failed\",\"exc_info\":\"Traceback (most recent call last):\\n  File \\\"/app/w.py\\\", line 9\\n    raise RuntimeError()\\nRuntimeError: NCCL error %d\"}\n", i)
		case i%10 == 0:
			fmt.Fprintf(&sb, "2026-09-29T05:23:15Z {\"level\":\"warn\",\"msg\":\"slow downstream call\",\"latency_ms\":%d}\n", i)
		default:
			fmt.Fprintf(&sb, "2026-09-29T05:23:15Z {\"level\":\"info\",\"msg\":\"handled request\",\"id\":%d,\"path\":\"/v1/chat/completions\"}\n", i)
		}
	}
	raw := sb.String()
	b.ResetTimer()
	for range b.N {
		res := AnalyzeLogs(raw)
		if res.CrashLineKind != CrashLineFatalPattern {
			b.Fatalf("unexpected crash kind %q", res.CrashLineKind)
		}
	}
}
