package context

import (
	"fmt"
	"strings"
	"testing"
)

// TestAnalyzeLogs_MultiRuntimeCrashCorpus verifies that decisive failure lines
// across common languages, runtimes, and Kubernetes components survive filtering
// and capping without requiring per-framework regex sprawl.
func TestAnalyzeLogs_MultiRuntimeCrashCorpus(t *testing.T) {
	cases := []struct {
		name        string
		raw         string
		wantInLines string
		wantInTail  string
		wantKind    string
	}{
		{
			name:        "go panic keeps panic in Lines and goroutine frames in Tail",
			raw:         "INFO booting\npanic: assignment to entry in nil map\ngoroutine 1 [running]:\nmain.serve()\n\t/app/main.go:42 +0x18\n",
			wantInLines: "panic: assignment to entry in nil map",
			wantInTail:  "/app/main.go:42",
			wantKind:    CrashLineFatalPattern,
		},
		{
			name:        "go runtime fatal error",
			raw:         "INFO ready\nfatal error: concurrent map read and map write\ngoroutine 7 [running]:\n",
			wantInLines: "fatal error: concurrent map read and map write",
			wantInTail:  "goroutine 7 [running]:",
			wantKind:    CrashLineFatalPattern,
		},
		{
			name:        "rust panic 1.73+",
			raw:         "INFO starting worker\nthread 'main' panicked at src/main.rs:4:6:\ncalled Option::unwrap() on a None value\n",
			wantInLines: "panicked at src/main.rs:4:6:",
			wantInTail:  "Option::unwrap()",
			wantKind:    CrashLineFatalPattern,
		},
		{
			name:        "python traceback exception and trailing line",
			raw:         "Traceback (most recent call last):\n  File \"/app/server.py\", line 19, in main\n    load_cfg()\nKeyError: 'DATABASE_URL'\n",
			wantInLines: "KeyError: 'DATABASE_URL'",
			wantKind:    CrashLineFatalPattern,
		},
		{
			name:        "java spring chained exception keeps Caused by",
			raw:         "2026-07-22T10:00:00Z INFO starting\n2026-07-22T10:00:01Z Exception in thread \"main\" org.springframework.beans.factory.BeanCreationException: failed\n\tat org.springframework.App.run(App.java:20)\n2026-07-22T10:00:01Z Caused by: java.sql.SQLException: Access denied\n",
			wantInLines: "Caused by: java.sql.SQLException: Access denied",
			wantKind:    CrashLineFatalPattern,
		},
		{
			name:        "node TypeError keeps error and trailing frames in Tail",
			raw:         "INFO listening\nTypeError: Cannot read properties of undefined (reading 'port')\n    at start (/app/index.js:12:5)\n",
			wantInLines: "TypeError: Cannot read properties of undefined",
			wantInTail:  "/app/index.js:12:5",
			wantKind:    CrashLineFatalPattern,
		},
		{
			name:        "ruby NoMethodError",
			raw:         "main.rb:4:in 'boot': undefined method 'connect' (NoMethodError)\n",
			wantInLines: "(NoMethodError)",
			wantKind:    CrashLineFatalPattern,
		},
		{
			name:        "dotnet unhandled exception",
			raw:         "Unhandled exception. System.InvalidOperationException: Sequence contains no elements\n   at Program.Main()\n",
			wantInLines: "System.InvalidOperationException",
			wantInTail:  "Program.Main()",
			wantKind:    CrashLineFatalPattern,
		},
		{
			name:        "klog E line without outer timestamp",
			raw:         "I1001 09:00:00.000001 1 main.go:10] starting\nE1001 09:00:01.000002 1 reflector.go:147] failed to list *v1.Pod: forbidden\n",
			wantInLines: "E1001 09:00:01.000002 1 reflector.go:147]",
			wantKind:    CrashLineLastMatchedLine,
		},
		{
			name:        "klog E line with kubelet RFC3339 timestamp prefix",
			raw:         "2026-10-01T09:00:00.000001Z I1001 09:00:00.000001 1 main.go:10] starting\n2026-10-01T09:00:01.000002Z E1001 09:00:01.000002 1 reflector.go:147] failed to list *v1.Pod: forbidden\n",
			wantInLines: "E1001 09:00:01.000002 1 reflector.go:147]",
			wantKind:    CrashLineLastMatchedLine,
		},
		{
			name:        "klog F line with kubelet RFC3339 timestamp prefix is fatal",
			raw:         "2026-10-01T09:00:00.000001Z W1001 09:00:00.000001 1 flags.go:20] deprecated flag\n2026-10-01T09:00:01.000002Z F1001 09:00:01.000002 1 server.go:88] unable to load client CA\n",
			wantInLines: "F1001 09:00:01.000002 1 server.go:88]",
			wantKind:    CrashLineFatalPattern,
		},
		{
			name:        "early WARN does not hide bind address already in use",
			raw:         "WARN flag --legacy is deprecated\nINFO binding :8080\nlisten tcp :8080: bind: address already in use\n",
			wantInLines: "address already in use",
			wantKind:    CrashLineLastMatchedLine,
		},
		{
			name:        "early WARN does not hide connection refused",
			raw:         "WARN pool size low\ndial tcp 10.0.0.5:5432: connect: connection refused\n",
			wantInLines: "connection refused",
			wantKind:    CrashLineLastMatchedLine,
		},
		{
			name:        "early WARN does not hide permission denied",
			raw:         "WARN config fallback\nopen /etc/secret/key.pem: permission denied\n",
			wantInLines: "permission denied",
			wantKind:    CrashLineLastMatchedLine,
		},
		{
			name:        "early WARN does not hide no such file or directory",
			raw:         "WARN slow boot\nexec /app/server: no such file or directory\n",
			wantInLines: "no such file or directory",
			wantKind:    CrashLineLastMatchedLine,
		},
		{
			name:        "early WARN does not hide no space left on device",
			raw:         "WARN cache warm\nwrite /var/lib/data/wal: no space left on device\n",
			wantInLines: "no space left on device",
			wantKind:    CrashLineLastMatchedLine,
		},
		{
			name:        "npm ERR! matched directly",
			raw:         "WARN deprecated package\nnpm ERR! missing script: start\n",
			wantInLines: "npm ERR! missing script: start",
			wantKind:    CrashLineLastMatchedLine,
		},
		{
			name:        "nginx emerg matched directly",
			raw:         "2026/07/20 10:00:00 [warn] worker_connections low\n2026/07/20 10:00:01 [emerg] 1#1: host not found in upstream \"api\"\n",
			wantInLines: "[emerg] 1#1: host not found in upstream",
			wantKind:    CrashLineLastMatchedLine,
		},
		{
			name:        "postgres FATAL matched over earlier warnings",
			raw:         "2026-07-20T10:00:00Z WARN shared_buffers low\n2026-07-20T10:00:01Z FATAL: password authentication failed for user \"app\"\n",
			wantInLines: "FATAL: password authentication failed",
			wantKind:    CrashLineFatalPattern,
		},
		{
			name:        "early WARN plus completely unpatterned Killed keeps Killed in Tail",
			raw:         "WARN deprecated env var\nINFO loading weights\nKilled\n",
			wantInLines: "WARN deprecated env var",
			wantInTail:  "Killed",
			wantKind:    CrashLineLastMatchedLine,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := AnalyzeLogs(tc.raw)
			if tc.wantInLines != "" && !strings.Contains(strings.Join(got.Filtered.Lines, "\n"), tc.wantInLines) {
				t.Errorf("Filtered.Lines missing %q:\nlines=%#v", tc.wantInLines, got.Filtered.Lines)
			}
			if tc.wantInTail != "" && !strings.Contains(strings.Join(got.Filtered.Tail, "\n"), tc.wantInTail) {
				t.Errorf("Filtered.Tail missing %q:\ntail=%#v", tc.wantInTail, got.Filtered.Tail)
			}
			if tc.wantKind != "" && got.CrashLineKind != tc.wantKind {
				t.Errorf("CrashLineKind = %q (line=%q), want %q", got.CrashLineKind, got.CrashLine, tc.wantKind)
			}
			if got.CrashLineIdx >= 0 && got.CrashLineIdx < len(got.Filtered.Lines) {
				if strings.TrimSpace(got.Filtered.Lines[got.CrashLineIdx]) != got.CrashLine {
					t.Errorf("CrashLineIdx=%d points to %q, want %q", got.CrashLineIdx, got.Filtered.Lines[got.CrashLineIdx], got.CrashLine)
				}
			}
		})
	}
}

func TestAnalyzeLogs_AdversarialInvariants(t *testing.T) {
	t.Run("alternating ERROR and INFO retries still collapse consecutive matched runs", func(t *testing.T) {
		var b strings.Builder
		for i := 0; i < 100; i++ {
			fmt.Fprintf(&b, "2026-07-22T10:00:%02dZ ERROR connect failed\n", i%60)
			fmt.Fprintf(&b, "2026-07-22T10:00:%02dZ INFO retrying in 1s\n", i%60)
		}
		got := AnalyzeLogs(b.String())
		if len(got.Filtered.Lines) != 1 || !strings.Contains(got.Filtered.Lines[0], "repeated ×100") {
			t.Fatalf("alternating ERROR/INFO did not collapse: %#v", got.Filtered.Lines)
		}
		if len(got.Filtered.Tail) != 1 || !strings.Contains(got.Filtered.Tail[0], "INFO retrying in 1s") {
			t.Fatalf("expected single trailing INFO line in Tail, got %#v", got.Filtered.Tail)
		}
	})

	t.Run("untimestamped repeated WARNs do not evict middle FATAL", func(t *testing.T) {
		var b strings.Builder
		for i := 0; i < 30; i++ {
			b.WriteString("WARN retrying connection\n")
		}
		b.WriteString("FATAL disk quota exceeded\n")
		for i := 0; i < 20; i++ {
			b.WriteString("WARN retrying connection\n")
		}
		got := AnalyzeLogs(b.String())
		if len(got.Filtered.Lines) != 3 {
			t.Fatalf("expected 3 deduplicated lines, got %d: %#v", len(got.Filtered.Lines), got.Filtered.Lines)
		}
		if got.Filtered.Lines[1] != "FATAL disk quota exceeded" || got.CrashLineIdx != 1 {
			t.Fatalf("middle FATAL lost: lines=%#v crashIdx=%d", got.Filtered.Lines, got.CrashLineIdx)
		}
	})

	t.Run("50 alternating FATAL and WARN stays within maxRenderedLines and pins crash line", func(t *testing.T) {
		var b strings.Builder
		for i := 0; i < 50; i++ {
			fmt.Fprintf(&b, "2026-07-22T10:00:%02dZ FATAL crash %d\n", i, i)
			fmt.Fprintf(&b, "2026-07-22T10:00:%02dZ WARN noise %d\n", i, i)
		}
		got := AnalyzeLogs(b.String())
		if len(got.Filtered.Lines) > maxRenderedLines {
			t.Fatalf("rendered %d rows, exceeds maxRenderedLines=%d", len(got.Filtered.Lines), maxRenderedLines)
		}
		if got.CrashLineIdx < 0 || got.Filtered.Lines[got.CrashLineIdx] != got.CrashLine {
			t.Fatalf("pinned crash line missing: idx=%d line=%q lines=%#v", got.CrashLineIdx, got.CrashLine, got.Filtered.Lines)
		}
		joined := strings.Join(got.Filtered.Lines, "\n")
		if !strings.Contains(joined, "FATAL crash 0") || !strings.Contains(joined, "FATAL crash 49") {
			t.Fatalf("expected both earliest and latest FATAL preserved under overflow: %#v", got.Filtered.Lines)
		}
	})

	t.Run("tail monotonicity when raising tail_lines introduces an early WARN", func(t *testing.T) {
		var lines []string
		lines = append(lines, "WARN deprecated flag")
		for i := 0; i < 30; i++ {
			lines = append(lines, fmt.Sprintf("INFO step %d", i))
		}
		lines = append(lines, "Killed")
		for i := 0; i < 14; i++ {
			lines = append(lines, fmt.Sprintf("INFO cleanup %d", i))
		}
		// Short tail (last 20 lines): fallback mode contains Killed at index 5.
		short := AnalyzeLogs(strings.Join(lines[len(lines)-20:], "\n"))
		if !short.Filtered.Fallback || !strings.Contains(strings.Join(short.Filtered.Lines, "\n"), "Killed") {
			t.Fatalf("short tail lost Killed: %#v", short.Filtered)
		}
		// Longer tail (all 46 lines): early WARN matches, and Tail still keeps 20 trailing lines including Killed.
		longer := AnalyzeLogs(strings.Join(lines, "\n"))
		if longer.Filtered.Fallback {
			t.Fatalf("expected matched mode with early WARN")
		}
		if !strings.Contains(strings.Join(longer.Filtered.Tail, "\n"), "Killed") {
			t.Fatalf("raising tail_lines lost Killed from Tail: lines=%#v tail=%#v", longer.Filtered.Lines, longer.Filtered.Tail)
		}
	})

	t.Run("DNS detection is per-line redacted and ignores healthy CoreDNS INFO NXDOMAIN", func(t *testing.T) {
		coreDNS := strings.Join([]string{
			`[INFO] 10.0.0.1:12345 - 54321 "A IN missing.default.svc.cluster.local. udp 55 false 512" NXDOMAIN qr,aa,rd 148 0.0002s`,
			`[INFO] 10.0.0.1:12346 - 54322 "AAAA IN app.default.svc.cluster.local. udp 55 false 512" NOERROR qr,aa,rd 148 0.0001s`,
		}, "\n")
		if got := AnalyzeLogs(coreDNS); got.HasDNSSymptom {
			t.Fatalf("healthy CoreDNS INFO NXDOMAIN must not trigger HasDNSSymptom")
		}

		splitLines := "INFO starting lookup table\nINFO connected to api.default.svc\n"
		if got := AnalyzeLogs(splitLines); got.HasDNSSymptom {
			t.Fatalf("lookup and .svc on separate lines must not trigger HasDNSSymptom")
		}

		successfulLookup := strings.Join([]string{
			"INFO dns lookup payments.shop.svc.cluster.local took 2ms",
			"INFO lookup api.default.svc succeeded",
			"ERROR unrelated downstream timeout",
		}, "\n")
		if got := AnalyzeLogs(successfulLookup); got.HasDNSSymptom {
			t.Fatalf("successful INFO lookup must not trigger HasDNSSymptom")
		}

		nslookupNXDOMAIN := "** server can't find mydb.default.svc.cluster.local: NXDOMAIN\n"
		if got := AnalyzeLogs(nslookupNXDOMAIN); !got.HasDNSSymptom {
			t.Fatalf("nslookup NXDOMAIN failure must trigger HasDNSSymptom")
		}

		// Unprefixed trailing NXDOMAIN followed by a WARN still gets backing
		// evidence in Filtered.Lines whenever HasDNSSymptom is true.
		nslookupBeforeWarn := "** server can't find db.prod.svc: NXDOMAIN\nWARN shutting down\n"
		gotNslookupWarn := AnalyzeLogs(nslookupBeforeWarn)
		if !gotNslookupWarn.HasDNSSymptom || !strings.Contains(strings.Join(gotNslookupWarn.Filtered.Lines, "\n"), "NXDOMAIN") {
			t.Fatalf("HasDNSSymptom without backing NXDOMAIN line in Lines: dns=%v lines=%#v", gotNslookupWarn.HasDNSSymptom, gotNslookupWarn.Filtered.Lines)
		}

		jsonInfoNXDOMAIN := `{"level":"info","msg":"query returned NXDOMAIN"}` + "\n"
		if got := AnalyzeLogs(jsonInfoNXDOMAIN); got.HasDNSSymptom {
			t.Fatalf("structured JSON info NXDOMAIN must not trigger HasDNSSymptom")
		}

		var recoveredDNS strings.Builder
		recoveredDNS.WriteString("waiting for db: lookup db.prod.svc: no such host\n")
		for i := 0; i < 15; i++ {
			fmt.Fprintf(&recoveredDNS, "INFO serving request %d\n", i)
		}
		if got := AnalyzeLogs(recoveredDNS.String()); got.HasDNSSymptom {
			t.Fatalf("early recovered unprefixed DNS retry must not trigger HasDNSSymptom")
		}

		// Explicit WARN carrying a DNS failure must stay matched (not downgraded to Fallback)
		// even when followed by >20 ordinary INFO lines.
		var warnDNS strings.Builder
		warnDNS.WriteString("WARN lookup db.prod.svc: no such host\n")
		for i := 0; i < 25; i++ {
			fmt.Fprintf(&warnDNS, "INFO serving request %d\n", i)
		}
		gotWarnDNS := AnalyzeLogs(warnDNS.String())
		if gotWarnDNS.Filtered.Fallback || gotWarnDNS.Filtered.MatchedLines != 1 || !gotWarnDNS.HasDNSSymptom {
			t.Fatalf("explicit WARN DNS failure became fallback: dns=%v filtered=%#v", gotWarnDNS.HasDNSSymptom, gotWarnDNS.Filtered)
		}
		if len(gotWarnDNS.Filtered.Lines) != 1 || !strings.Contains(gotWarnDNS.Filtered.Lines[0], "no such host") {
			t.Fatalf("explicit WARN DNS line missing from Lines: %#v", gotWarnDNS.Filtered.Lines)
		}

		// Short 3-line recovered DNS retry must NOT override the real unpatterned crash line.
		shortRecoveredDNS := AnalyzeLogs("waiting for db: lookup db.prod.svc: no such host\nconnected to db\nMigration 0012 failed: column missing\n")
		if !shortRecoveredDNS.Filtered.Fallback || shortRecoveredDNS.CrashLineKind != CrashLineLogTail || shortRecoveredDNS.CrashLine != "Migration 0012 failed: column missing" {
			t.Fatalf("short recovered DNS retry displaced migration failure: [%s] %q fallback=%v", shortRecoveredDNS.CrashLineKind, shortRecoveredDNS.CrashLine, shortRecoveredDNS.Filtered.Fallback)
		}

		// Repeated DNS failure (earlier recovered retry + terminal failure) must
		// remain eligible crash evidence after deduplication instead of falling
		// back to an unrelated earlier WARN.
		repeatedDNS := strings.Join([]string{
			"WARN deprecated",
			"lookup db.svc: no such host",
			"connected to db",
			"lookup db.svc: no such host",
		}, "\n")
		gotRepDNS := AnalyzeLogs(repeatedDNS)
		if !strings.Contains(gotRepDNS.CrashLine, "no such host") {
			t.Fatalf("deduplicated repeated DNS failure fell back to WARN: [%s] %q", gotRepDNS.CrashLineKind, gotRepDNS.CrashLine)
		}

		// DNS failure buried in middle of 80 ERROR lines is detected pre-cap
		// AND pinned inside Filtered.Lines so the warning has visible backing.
		var buried strings.Builder
		for i := 0; i < 40; i++ {
			fmt.Fprintf(&buried, "2026-07-22T10:00:%02dZ ERROR retry %d\n", i, i)
		}
		buried.WriteString("2026-07-22T10:00:41Z ERROR dial tcp: lookup db.prod.svc.cluster.local: no such host\n")
		for i := 0; i < 40; i++ {
			fmt.Fprintf(&buried, "2026-07-22T10:01:%02dZ ERROR after %d\n", i, i)
		}
		gotBuried := AnalyzeLogs(buried.String())
		if !gotBuried.HasDNSSymptom {
			t.Fatalf("buried DNS failure must set HasDNSSymptom pre-cap")
		}
		if !strings.Contains(strings.Join(gotBuried.Filtered.Lines, "\n"), "no such host") {
			t.Fatalf("buried DNS failure should be pinned in Filtered.Lines: %#v", gotBuried.Filtered.Lines)
		}
	})

	t.Run("multiline PEM private key is redacted before selection", func(t *testing.T) {
		raw := strings.Join([]string{
			"2026-07-22T10:00:00Z ERROR failed to parse key:",
			"2026-07-22T10:00:00Z -----BEGIN RSA PRIVATE KEY-----",
			"2026-07-22T10:00:00Z MIIEowIBAAKCAQEA0Z3VS5JJcds3xfn/ygWyF8PbnGy0AHB7Mhg13",
			"2026-07-22T10:00:00Z -----END RSA PRIVATE KEY-----",
		}, "\n")
		got := AnalyzeLogs(raw)
		combined := strings.Join(append(append([]string(nil), got.Filtered.Lines...), got.Filtered.Tail...), "\n")
		if strings.Contains(combined, "MIIEowIBAAKCAQEA") {
			t.Fatalf("private key body leaked into filtered output: %s", combined)
		}
	})

	t.Run("trailing shutdown warning and destructor AttributeError do not displace delegation wrapper", func(t *testing.T) {
		withWarning := strings.Join([]string{
			"(APIServer pid=3686) RuntimeError: Engine core initialization failed. See root cause above.",
			"/usr/lib/python3.12/multiprocessing/resource_tracker.py:254: UserWarning: resource_tracker: There appear to be 1 leaked semaphore objects",
			"warnings.warn('resource_tracker: There appear to be 1 leaked semaphore objects')",
		}, "\n")
		gotWarn := AnalyzeLogs(withWarning)
		if gotWarn.CrashLineKind != CrashLineLastMatchedLine || !strings.Contains(gotWarn.CrashLine, "Engine core initialization failed") {
			t.Fatalf("shutdown warning displaced wrapper: [%s] %q", gotWarn.CrashLineKind, gotWarn.CrashLine)
		}

		withDestructor := strings.Join([]string{
			"(APIServer pid=3686) EngineDeadError: EngineCore encountered an issue. See stack trace (above) for the root cause.",
			"Exception ignored in: <function ResourceTracker.__del__ at 0x7f>",
			"Traceback (most recent call last):",
			`  File "/usr/lib/python3.12/multiprocessing/resource_tracker.py", line 100, in _stop`,
			"AttributeError: 'NoneType' object has no attribute 'close'",
		}, "\n")
		gotDestructor := AnalyzeLogs(withDestructor)
		if gotDestructor.CrashLineKind != CrashLineLastMatchedLine || !strings.Contains(gotDestructor.CrashLine, "EngineDeadError") {
			t.Fatalf("destructor AttributeError displaced wrapper: [%s] %q", gotDestructor.CrashLineKind, gotDestructor.CrashLine)
		}

		destructorAlone := strings.Join([]string{
			"Exception ignored in: <function ResourceTracker.__del__ at 0x7f>",
			"Traceback (most recent call last):",
			`  File "/usr/lib/python3.12/multiprocessing/resource_tracker.py", line 100, in _stop`,
			"AttributeError: 'NoneType' object has no attribute 'close'",
		}, "\n")
		gotAlone := AnalyzeLogs(destructorAlone)
		if gotAlone.CrashLineKind != CrashLineLastMatchedLine || !strings.Contains(gotAlone.CrashLine, "AttributeError") {
			t.Fatalf("destructor alone should downgrade to last_matched_line, got [%s] %q", gotAlone.CrashLineKind, gotAlone.CrashLine)
		}
	})

	t.Run("recovered early startup connection refused does not hide later unpatterned crash", func(t *testing.T) {
		// Short 3-line crash loop log (no filler lines).
		short := AnalyzeLogs("waiting for db: connection refused\nconnected to db\nMigration 0012 failed: column missing\n")
		if !short.Filtered.Fallback {
			t.Fatalf("short log with early connection refused should stay in Fallback: %#v", short.Filtered)
		}
		if short.CrashLineKind != CrashLineLogTail || short.CrashLine != "Migration 0012 failed: column missing" {
			t.Fatalf("short log got [%s] %q, want Migration 0012 failed as log_tail", short.CrashLineKind, short.CrashLine)
		}

		// Explicit WARN with a trailing phrase must NOT downgrade into Fallback.
		explicitWarn := AnalyzeLogs("WARN connection refused\n")
		if explicitWarn.Filtered.Fallback || explicitWarn.Filtered.MatchedLines != 1 {
			t.Fatalf("explicit WARN connection refused became fallback: %#v", explicitWarn.Filtered)
		}

		// WARN + recovered connection refused + ordinary output + unpatterned crash
		// must NOT promote the recovered retry as crashCause.
		warnThenRecovered := AnalyzeLogs("WARN deprecated flag\nwaiting for db: connection refused\nconnected to db\nMigration 0012 failed: column missing\n")
		if strings.Contains(warnThenRecovered.CrashLine, "connection refused") {
			t.Fatalf("recovered retry after WARN falsely became crashCause: [%s] %q", warnThenRecovered.CrashLineKind, warnThenRecovered.CrashLine)
		}
		if !strings.Contains(strings.Join(warnThenRecovered.Filtered.Tail, "\n"), "Migration 0012 failed") {
			t.Fatalf("expected Migration 0012 failed preserved in Tail: %#v", warnThenRecovered.Filtered.Tail)
		}

		// Longer log with filler lines.
		var lines []string
		lines = append(lines, "waiting for db: connection refused")
		lines = append(lines, "connected to db")
		for i := 0; i < 12; i++ {
			lines = append(lines, fmt.Sprintf("applying migration %04d", i))
		}
		lines = append(lines, "Migration 0012 failed: column missing")
		got := AnalyzeLogs(strings.Join(lines, "\n"))
		if !got.Filtered.Fallback {
			t.Fatalf("early recovered connection refused should not disable fallback: lines=%#v tail=%#v", got.Filtered.Lines, got.Filtered.Tail)
		}
		if got.CrashLineKind != CrashLineLogTail || got.CrashLine != "Migration 0012 failed: column missing" {
			t.Fatalf("got [%s] %q, want Migration 0012 failed as log_tail", got.CrashLineKind, got.CrashLine)
		}
	})

	t.Run("large alternating FATAL/WARN stream runs in linear time within maxRenderedLines", func(t *testing.T) {
		var b strings.Builder
		for i := 0; i < 10000; i++ {
			fmt.Fprintf(&b, "FATAL crash %d\n", i)
			fmt.Fprintf(&b, "WARN noise %d\n", i)
		}
		got := AnalyzeLogs(b.String())
		if len(got.Filtered.Lines) > maxRenderedLines {
			t.Fatalf("rendered %d rows, exceeds maxRenderedLines=%d", len(got.Filtered.Lines), maxRenderedLines)
		}
		if got.CrashLineIdx < 0 || got.Filtered.Lines[got.CrashLineIdx] != "FATAL crash 0" {
			t.Fatalf("expected pinned FATAL crash 0, got idx=%d line=%q", got.CrashLineIdx, got.CrashLine)
		}
	})

	t.Run("prefixed destructor traceback is suppressed while unmatched destructor terminator does not suppress later FATAL", func(t *testing.T) {
		prefixedDestructor := strings.Join([]string{
			"2026-09-29T05:23:16Z (APIServer pid=3686) EngineDeadError: EngineCore failed. See stack trace (above) for the root cause.",
			"2026-09-29T05:23:17Z ERROR 09-29 05:23:17 [rt.py:1] Exception ignored in: <function ResourceTracker.__del__>",
			"2026-09-29T05:23:17Z ERROR 09-29 05:23:17 [rt.py:2] Traceback (most recent call last):",
			`2026-09-29T05:23:17Z ERROR 09-29 05:23:17 [rt.py:3]   File "/usr/lib/python3.12/multiprocessing/resource_tracker.py", line 77, in __del__`,
			"2026-09-29T05:23:17Z ERROR 09-29 05:23:17 [rt.py:4]     self._stop()",
			`2026-09-29T05:23:17Z ERROR 09-29 05:23:17 [rt.py:5]   File "/usr/lib/python3.12/multiprocessing/resource_tracker.py", line 100, in _stop`,
			"2026-09-29T05:23:17Z ERROR 09-29 05:23:17 [rt.py:6] AttributeError: 'NoneType' object has no attribute 'close'",
		}, "\n")
		gotPrefixed := AnalyzeLogs(prefixedDestructor)
		if gotPrefixed.CrashLineKind != CrashLineLastMatchedLine || !strings.Contains(gotPrefixed.CrashLine, "EngineDeadError") {
			t.Fatalf("prefixed destructor AttributeError displaced wrapper: [%s] %q", gotPrefixed.CrashLineKind, gotPrefixed.CrashLine)
		}
		for i, line := range gotPrefixed.Filtered.Lines {
			if strings.Contains(line, "AttributeError") && gotPrefixed.LineTiers[i] > LogTierWarn {
				t.Fatalf("destructor AttributeError kept tier %v > LogTierWarn", gotPrefixed.LineTiers[i])
			}
		}

		// vLLM "(APIServer pid=N)" prefixed destructor traceback must also be
		// suppressed so AttributeError does not displace the delegation wrapper,
		// and trailing shutdown connection refused must not displace the wrapper.
		vllmPidDestructor := strings.Join([]string{
			"(APIServer pid=3686) RuntimeError: Engine core initialization failed. See root cause above.",
			"(APIServer pid=3686) Exception ignored in: <function ResourceTracker.__del__>",
			"(APIServer pid=3686) Traceback (most recent call last):",
			`(APIServer pid=3686)   File "/usr/lib/python3.12/multiprocessing/resource_tracker.py", line 100, in _stop`,
			"(APIServer pid=3686)     self._stop()",
			"(APIServer pid=3686) AttributeError: 'NoneType' object has no attribute 'close'",
			"traces export: dial tcp 10.0.0.2:4317: connect: connection refused",
		}, "\n")
		gotVllmDestructor := AnalyzeLogs(vllmPidDestructor)
		if gotVllmDestructor.CrashLineKind != CrashLineLastMatchedLine || !strings.Contains(gotVllmDestructor.CrashLine, "Engine core initialization failed") {
			t.Fatalf("vLLM pid-prefixed destructor or telemetry displaced wrapper: [%s] %q", gotVllmDestructor.CrashLineKind, gotVllmDestructor.CrashLine)
		}

		// Independent FATAL immediately following Exception ignored in: must NOT be suppressed.
		immediateFatal := AnalyzeLogs("WARN starting\nException ignored in: <function ResourceTracker.__del__>\nFATAL: disk full\n")
		if immediateFatal.CrashLineKind != CrashLineFatalPattern || immediateFatal.CrashLine != "FATAL: disk full" {
			t.Fatalf("FATAL right after Exception ignored was suppressed: [%s] %q", immediateFatal.CrashLineKind, immediateFatal.CrashLine)
		}

		unmatchedTerminator := strings.Join([]string{
			"WARN startup warning",
			"Exception ignored in: <function Cleanup.__del__>",
			"Traceback (most recent call last):",
			`  File "/app/cleanup.py", line 10, in __del__`,
			"KeyboardInterrupt",
			"INFO continuing request handling",
			"INFO still running",
			"FATAL: disk full cannot write WAL",
		}, "\n")
		gotReal := AnalyzeLogs(unmatchedTerminator)
		if gotReal.CrashLineKind != CrashLineFatalPattern || !strings.Contains(gotReal.CrashLine, "disk full") {
			t.Fatalf("unmatched destructor terminator suppressed real FATAL: [%s] %q", gotReal.CrashLineKind, gotReal.CrashLine)
		}
	})

	t.Run("trailing phrase alone keeps 20-line fallback context while highlighting crash line", func(t *testing.T) {
		raw := strings.Join([]string{
			"loading /etc/app/config.yaml",
			"opening TLS key /etc/secret/key.pem",
			"open /etc/secret/key.pem: permission denied",
		}, "\n")
		got := AnalyzeLogs(raw)
		if !got.Filtered.Fallback {
			t.Fatalf("trailing-phrase-only log should stay in Fallback to preserve preceding context: %#v", got.Filtered)
		}
		if len(got.Filtered.Lines) != 3 || got.Filtered.Lines[0] != "loading /etc/app/config.yaml" {
			t.Fatalf("preceding context was dropped: %#v", got.Filtered.Lines)
		}
		if got.CrashLine != "open /etc/secret/key.pem: permission denied" || got.CrashLineKind != CrashLineLastMatchedLine {
			t.Fatalf("expected permission denied as crash line, got [%s] %q", got.CrashLineKind, got.CrashLine)
		}
	})

	t.Run("timestamped and logger-prefixed JSON secrets in Tail are redacted and Tail stays contiguous within maxTailBytes", func(t *testing.T) {
		raw := strings.Join([]string{
			"WARN deprecated flag",
			`[2026-07-22T10:00:00Z] {"args":["redis-cli","-a","hunter2","PING"]}`,
			`2026-07-22T10:00:01Z [2026-07-22T10:00:01Z] {"args":["redis-cli","-a","secret3","GET","k"]}`,
			`INFO {"args":["redis-cli","-a","secret4","PING"]}`,
			`INFO payload={"args":["redis-cli","-a","secret5","PING"]}`,
			`INFO req {42} {"args":["redis-cli","-a","secret6","PING"]}`,
			`INFO payload={"args":["redis-cli","-a","secret7","PING"]} duration=5ms`,
			`a{1}:b{2}:c{3}:d{4}: {"args":["redis-cli","-a","secret8","PING"]}`,
			`INFO payload=[{"args":["redis-cli","-a","secret9","PING"]}]`,
			`a: {1} b: {2} c: {3} d: {4} {"args":["redis-cli","-a","secret10","PING"]}`,
			`INFO payload='{"args":["redis-cli","-a","secret11","PING"]}'`,
			`INFO argv=["redis-cli","-a","secret12","PING"]`,
			strings.Repeat(`{"bad`, 70) + ` {"args":["redis-cli","-a","secret13","PING"]}`,
		}, "\n")
		got := AnalyzeLogs(raw)
		joined := strings.Join(append(append([]string(nil), got.Filtered.Lines...), got.Filtered.Tail...), "\n")
		for _, secret := range []string{"hunter2", "secret3", "secret4", "secret5", "secret6", "secret7", "secret8", "secret9", "secret10", "secret11", "secret12", "secret13"} {
			if strings.Contains(joined, secret) {
				t.Fatalf("prefixed JSON credential %q leaked in Tail: %s", secret, joined)
			}
		}

		// RedactJSONLine must never delete text between valid and invalid/undelimited braces.
		for _, tc := range []struct {
			input       string
			wantContain string
			ban         string
		}{
			{`ctx={} FATAL db write failed {code=5}`, `FATAL db write failed {code=5}`, ""},
			{`INFO {"ok":true} FATAL cannot load {config}`, `FATAL cannot load {config}`, ""},
			{`INFO {"args":["redis-cli","-a","pw123"]} FATAL cannot load {config}`, `FATAL cannot load {config}`, "pw123"},
		} {
			redacted := RedactJSONLine(tc.input)
			if !strings.Contains(redacted, tc.wantContain) {
				t.Fatalf("RedactJSONLine(%q) deleted text -> %q", tc.input, redacted)
			}
			if tc.ban != "" && strings.Contains(redacted, tc.ban) {
				t.Fatalf("RedactJSONLine(%q) leaked %q -> %q", tc.input, tc.ban, redacted)
			}
		}

		// Entirely oversized single-line tail must disclose omission rather than returning nil.
		allOversized := "WARN start\nINFO " + strings.Repeat("blob ", 2000) + "\n"
		gotAllOver := AnalyzeLogs(allOversized)
		if len(gotAllOver.Filtered.Tail) != 1 || !IsOmittedLogSentinel(gotAllOver.Filtered.Tail[0]) {
			t.Fatalf("entirely oversized tail must emit omission marker, got %#v", gotAllOver.Filtered.Tail)
		}

		// Oversized middle line must NOT silently join non-adjacent tail lines.
		middleOversized := strings.Join([]string{
			"WARN start",
			"INFO before gap",
			"INFO " + strings.Repeat("blob ", 2000),
			"INFO after gap",
		}, "\n")
		gotMid := AnalyzeLogs(middleOversized)
		if len(gotMid.Filtered.Tail) != 1 || gotMid.Filtered.Tail[0] != "INFO after gap" {
			t.Fatalf("oversized middle line must keep contiguous suffix only, got %#v", gotMid.Filtered.Tail)
		}

		// Oversized final line emits an explicit trailing omission marker.
		finalOversized := strings.Join([]string{
			"WARN start",
			"INFO last short line",
			"INFO " + strings.Repeat("blob ", 2000),
		}, "\n")
		gotFinal := AnalyzeLogs(finalOversized)
		if len(gotFinal.Filtered.Tail) != 2 || gotFinal.Filtered.Tail[0] != "INFO last short line" || !IsOmittedLogSentinel(gotFinal.Filtered.Tail[1]) {
			t.Fatalf("oversized final tail line should emit omission marker, got %#v", gotFinal.Filtered.Tail)
		}

		// Oversized trailing JSON blobs must stay bounded by maxTailBytes.
		var bigTail strings.Builder
		bigTail.WriteString("ERROR small failure\n")
		for i := 0; i < 20; i++ {
			fmt.Fprintf(&bigTail, "INFO blob %d %s\n", i, strings.Repeat("payload ", 300))
		}
		gotBig := AnalyzeLogs(bigTail.String())
		tailBytes := 0
		for _, line := range gotBig.Filtered.Tail {
			tailBytes += len(line) + 1
		}
		if tailBytes > maxTailBytes {
			t.Fatalf("Tail exceeded maxTailBytes: %d > %d", tailBytes, maxTailBytes)
		}
	})

	t.Run("go panic with large goroutine dump preserves goroutine 1 head and final lines in Tail", func(t *testing.T) {
		var b strings.Builder
		b.WriteString("panic: runtime error: invalid memory address\n")
		b.WriteString("goroutine 1 [running]:\n")
		b.WriteString("main.serve()\n")
		b.WriteString("\t/app/main.go:42 +0x18\n")
		for i := 2; i <= 35; i++ {
			fmt.Fprintf(&b, "goroutine %d [select]:\n", i)
			fmt.Fprintf(&b, "worker.loop(%d)\n", i)
		}
		got := AnalyzeLogs(b.String())
		tailJoined := strings.Join(got.Filtered.Tail, "\n")
		if !strings.Contains(tailJoined, "goroutine 1 [running]:") {
			t.Fatalf("panicking goroutine head dropped from Tail: %#v", got.Filtered.Tail)
		}
		if !strings.Contains(tailJoined, "lines omitted") {
			t.Fatalf("expected omission marker inside split panic Tail: %#v", got.Filtered.Tail)
		}
		if !strings.Contains(tailJoined, "worker.loop(35)") {
			t.Fatalf("final tail line dropped from split panic Tail: %#v", got.Filtered.Tail)
		}

		// Split panic tail whose final line exceeds budget still preserves an
		// explicit omission marker (and preceding short end line like Killed).
		var oversizedEnd strings.Builder
		oversizedEnd.WriteString("panic: runtime error: slice bounds out of range\n")
		oversizedEnd.WriteString("goroutine 1 [running]:\n")
		for i := 0; i < 25; i++ {
			fmt.Fprintf(&oversizedEnd, "frame %d\n", i)
		}
		oversizedEnd.WriteString("Killed\n")
		oversizedEnd.WriteString("INFO " + strings.Repeat("dump ", 1800) + "\n")
		gotOver := AnalyzeLogs(oversizedEnd.String())
		overTail := gotOver.Filtered.Tail
		if len(overTail) == 0 || !IsOmittedLogSentinel(overTail[len(overTail)-1]) {
			t.Fatalf("split panic tail with oversized final line must end with omission marker: %#v", overTail)
		}
		if !strings.Contains(strings.Join(overTail, "\n"), "Killed") {
			t.Fatalf("split panic tail lost Killed before oversized final line: %#v", overTail)
		}
	})

	t.Run("shutdown bare OS phrase does not displace earlier structured ERROR and benign fatal prose is not fatal_pattern", func(t *testing.T) {
		raw := strings.Join([]string{
			`ERROR: relation "users" does not exist`,
			"INFO shutting down",
			"traces export: dial tcp 10.0.0.2:4317: connect: connection refused",
		}, "\n")
		got := AnalyzeLogs(raw)
		if got.CrashLineKind != CrashLineLastMatchedLine || !strings.Contains(got.CrashLine, `relation "users"`) {
			t.Fatalf("shutdown connection refused displaced earlier structured ERROR: [%s] %q", got.CrashLineKind, got.CrashLine)
		}

		benign := strings.Join([]string{
			`{"level":"info","fatal":false,"msg":"ok"}`,
			"scan summary: 0 critical, 2 low",
			"ERROR actual failure",
		}, "\n")
		gotBenign := AnalyzeLogs(benign)
		if gotBenign.CrashLineKind != CrashLineLastMatchedLine || gotBenign.CrashLine != "ERROR actual failure" {
			t.Fatalf("benign fatal/critical prose falsely triggered fatal_pattern: [%s] %q", gotBenign.CrashLineKind, gotBenign.CrashLine)
		}

		// Real CRITICAL/FATAL/panic lines containing "0 CRITICAL" or "non-fatal"
		// must NOT be suppressed as benign prose.
		for _, realFatal := range []string{
			"worker-0 CRITICAL model load failed",
			"rank 0 CRITICAL CUDA initialization failed",
			"FATAL: giving up after 5 non-fatal retries",
			"panic: unexpected non-fatal response",
		} {
			gotReal := AnalyzeLogs("WARN startup\n" + realFatal + "\n")
			if gotReal.CrashLineKind != CrashLineFatalPattern || gotReal.CrashLine != realFatal {
				t.Fatalf("genuine fatal %q was suppressed: [%s] %q", realFatal, gotReal.CrashLineKind, gotReal.CrashLine)
			}
		}

		// Bare Rust anyhow "Caused by:" header must NOT match fatal_pattern
		// over the actual error line below it.
		anyhow := strings.Join([]string{
			"Error: failed to connect to database",
			"",
			"Caused by:",
			"    Connection refused (os error 111)",
		}, "\n")
		gotAnyhow := AnalyzeLogs(anyhow)
		if gotAnyhow.CrashLine == "Caused by:" || gotAnyhow.CrashLineKind == CrashLineFatalPattern {
			t.Fatalf("bare Rust anyhow 'Caused by:' falsely claimed fatal_pattern: [%s] %q", gotAnyhow.CrashLineKind, gotAnyhow.CrashLine)
		}
		if !strings.Contains(gotAnyhow.CrashLine, "Connection refused") {
			t.Fatalf("expected Connection refused from anyhow chain, got [%s] %q", gotAnyhow.CrashLineKind, gotAnyhow.CrashLine)
		}
	})
}
