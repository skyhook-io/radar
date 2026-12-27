package context

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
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
			wantKind:    CrashLineFatalPattern,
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

		// Short 3-line recovered DNS retry must NOT override the real unpatterned
		// crash line or set HasDNSSymptom.
		shortRecoveredDNS := AnalyzeLogs("waiting for db: lookup db.prod.svc: no such host\nconnected to db\nMigration 0012 failed: column missing\n")
		if !shortRecoveredDNS.Filtered.Fallback || shortRecoveredDNS.CrashLineKind != CrashLineLogTail || shortRecoveredDNS.CrashLine != "Migration 0012 failed: column missing" {
			t.Fatalf("short recovered DNS retry displaced migration failure: [%s] %q fallback=%v", shortRecoveredDNS.CrashLineKind, shortRecoveredDNS.CrashLine, shortRecoveredDNS.Filtered.Fallback)
		}
		if shortRecoveredDNS.HasDNSSymptom {
			t.Fatalf("short recovered DNS retry must not trigger HasDNSSymptom")
		}

		// Successful lookup logs with error:null or timeout=2s config must NOT trigger DNS symptoms.
		for _, benignDNS := range []string{
			`{"level":"info","msg":"lookup api.default.svc succeeded","error":null}` + "\n",
			"INFO lookup api.default.svc succeeded timeout=2s\n",
			"\x1b[32minfo:\x1b[0m query returned NXDOMAIN\n",
		} {
			if got := AnalyzeLogs(benignDNS); got.HasDNSSymptom {
				t.Fatalf("benign DNS line %q falsely triggered HasDNSSymptom", benignDNS)
			}
			if LineHasDNSSymptom(benignDNS, false) {
				t.Fatalf("LineHasDNSSymptom(%q, false) = true, want false", benignDNS)
			}
		}

		// Terminal unprefixed NXDOMAIN beats an earlier WARN as crashCause.
		termNX := AnalyzeLogs("WARN deprecated flag --legacy\n** server can't find db.prod.svc.cluster.local: NXDOMAIN\n")
		if !termNX.HasDNSSymptom || !strings.Contains(termNX.CrashLine, "NXDOMAIN") {
			t.Fatalf("terminal NXDOMAIN lost to earlier WARN: dns=%v crash=[%s] %q", termNX.HasDNSSymptom, termNX.CrashLineKind, termNX.CrashLine)
		}

		// Authoritative JSON INFO mentioning "no such host" stays unmatched (not promoted to LogTierError).
		authInfoDNS := AnalyzeLogs("WARN cache size near limit\n" + `{"level":"info","msg":"optional telemetry sink unavailable (no such host), disabling telemetry"}` + "\n")
		if authInfoDNS.Filtered.MatchedLines != 1 || authInfoDNS.HasDNSSymptom {
			t.Fatalf("authoritative JSON INFO DNS note was promoted: matched=%d dns=%v lines=%#v", authInfoDNS.Filtered.MatchedLines, authInfoDNS.HasDNSSymptom, authInfoDNS.Filtered.Lines)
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

		// Oversized middle line must NOT silently join non-adjacent tail lines
		// and must explicitly mark dropped lines before tail[0].
		middleOversized := strings.Join([]string{
			"WARN start",
			"INFO before gap",
			"INFO " + strings.Repeat("blob ", 2000),
			"INFO after gap",
		}, "\n")
		gotMid := AnalyzeLogs(middleOversized)
		if len(gotMid.Filtered.Tail) != 2 || gotMid.Filtered.Tail[0] != "... (2 lines omitted) ..." || gotMid.Filtered.Tail[1] != "INFO after gap" {
			t.Fatalf("oversized middle line must keep explicit leading omission marker + contiguous suffix, got %#v", gotMid.Filtered.Tail)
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

	t.Run("adversarial DA regressions: multiprocess destructors, dedup merge, traceback scoping, structured INFO rescue, episode stability, Node errors, and RedactJSONLine", func(t *testing.T) {
		// 1. Unrelated earlier traceback + ERROR must not force a later traceback + INFO ValueError onto the vLLM wrapper.
		multiTB := []string{
			"Traceback (most recent call last):",
			"ERROR retry failed",
			"Traceback (most recent call last):",
			"INFO ValueError: invalid model path",
			"RuntimeError: Engine core initialization failed. See root cause above.",
		}
		for n := 2; n <= len(multiTB); n++ {
			got := AnalyzeLogs(strings.Join(multiTB[len(multiTB)-n:], "\n"))
			if !strings.Contains(got.CrashLine, "ValueError: invalid model path") {
				t.Fatalf("suffix=%d: earlier traceback caused wrapper jump: [%s] %q", n, got.CrashLineKind, got.CrashLine)
			}
		}

		// 2. Interleaved multi-worker Python destructor must not swallow another worker's real exception or leak destructor noise.
		interleaved := strings.Join([]string{
			"[rank0]: Exception ignored in: <function Pool.__del__>",
			"[rank0]: Traceback (most recent call last):",
			"[rank0]:   File \"/app/a.py\", line 5, in __del__",
			"[rank1]: ValueError: invalid model path",
			"[rank0]: AttributeError: pool closed",
			"RuntimeError: Engine core initialization failed. See root cause above.",
		}, "\n")
		gotInter := AnalyzeLogs(interleaved)
		if gotInter.CrashLineKind != CrashLineFatalPattern || !strings.Contains(gotInter.CrashLine, "[rank1]: ValueError: invalid model path") {
			t.Fatalf("interleaved destructor swallowed rank1 crash or promoted AttributeError: [%s] %q", gotInter.CrashLineKind, gotInter.CrashLine)
		}

		// 3. Deduplicating a destructor exception with a later identical real crash must clear destructorNoise.
		dedupReal := strings.Join([]string{
			"WARN low memory",
			"Exception ignored in: <function Connection.__del__ at 0x7f>",
			"Traceback (most recent call last):",
			`  File "/app/conn.py", line 18, in __del__`,
			"    self.close()",
			"RuntimeError: Event loop is closed",
			"INFO shutting down main loop",
			"RuntimeError: Event loop is closed",
		}, "\n")
		gotDedupReal := AnalyzeLogs(dedupReal)
		if gotDedupReal.CrashLineKind != CrashLineFatalPattern || !strings.Contains(gotDedupReal.CrashLine, "RuntimeError: Event loop is closed") {
			t.Fatalf("deduplicated destructor+real crash stayed suppressed: [%s] %q", gotDedupReal.CrashLineKind, gotDedupReal.CrashLine)
		}

		// 4. Structured JSON and logfmt INFO primary message fields rescue concrete exceptions.
		for _, rec := range []string{
			`{"level":"info","msg":"ValueError: tensor parallel size 3 must divide 8"}`,
			`level=info msg="ModuleNotFoundError: No module named 'vllm'"`,
		} {
			got := AnalyzeLogs(rec + "\nWARN shutting down\n")
			if got.Filtered.Fallback || !strings.Contains(got.CrashLine, "Error:") {
				t.Fatalf("structured INFO exception %q was dropped: fallback=%v crash=[%s] %q", rec, got.Filtered.Fallback, got.CrashLineKind, got.CrashLine)
			}
		}

		// 5. Rescued WARN FATAL:/exception beats ordinary ERROR in both orders (no regression vs base).
		for _, raw := range []string{
			"WARN db: failed to connect: FATAL: password authentication failed\nERROR Application run failed\n",
			"ERROR cache warmup failed, continuing\nWARN db: failed to connect: FATAL: password authentication failed\n",
		} {
			got := AnalyzeLogs(raw)
			if !strings.Contains(got.CrashLine, "password authentication failed") {
				t.Fatalf("ordinary ERROR beat rescued WARN FATAL: [%s] %q", got.CrashLineKind, got.CrashLine)
			}
		}

		// 6. Stale pre-traceback WARN exception must not beat post-traceback INFO exception or hide traceback_header_only.
		staleBeforeTB := AnalyzeLogs(strings.Join([]string{
			"WARN startup retry: ConnectionError: connection refused",
			"Traceback (most recent call last):",
			`  File "/app/dag.py", line 1, in <module>`,
			"2026-09-29 22:33:00,972 INFO - ModuleNotFoundError: No module named 'x'",
		}, "\n"))
		if !strings.Contains(staleBeforeTB.CrashLine, "ModuleNotFoundError") {
			t.Fatalf("stale pre-traceback WARN beat post-traceback ModuleNotFoundError: [%s] %q", staleBeforeTB.CrashLineKind, staleBeforeTB.CrashLine)
		}
		staleBeforeUnmatchedTB := AnalyzeLogs(strings.Join([]string{
			"WARN startup retry: ConnectionError: connection refused",
			"Traceback (most recent call last):",
			`  File "/app/wsgi.py", line 1, in <module>`,
			"django.core.exceptions.ImproperlyConfigured: missing SECRET_KEY",
		}, "\n"))
		if staleBeforeUnmatchedTB.CrashLineKind != CrashLineHeaderOnly {
			t.Fatalf("stale pre-traceback WARN hid traceback_header_only: [%s] %q", staleBeforeUnmatchedTB.CrashLineKind, staleBeforeUnmatchedTB.CrashLine)
		}

		// 7. Episode-bounded fatal stability: earlier recovered startup retry / handled 500 does not hijack terminal crash as tail_lines grows.
		var episodeLines []string
		episodeLines = append(episodeLines, "2026-09-30T10:00:01Z ERROR [db] Connection attempt 1/5 failed: java.net.ConnectException: Connection refused")
		for i := 0; i < 60; i++ {
			episodeLines = append(episodeLines, fmt.Sprintf("2026-09-30T10:05:%02dZ INFO serving request %d", i%60, i))
		}
		episodeLines = append(episodeLines, "2026-09-30T10:15:00Z ERROR [worker] java.lang.OutOfMemoryError: Java heap space")
		for _, n := range []int{20, 50, len(episodeLines)} {
			got := AnalyzeLogs(strings.Join(episodeLines[len(episodeLines)-n:], "\n"))
			if got.CrashLineKind != CrashLineFatalPattern || !strings.Contains(got.CrashLine, "OutOfMemoryError") {
				t.Fatalf("tail=%d: earlier recovered ConnectException hijacked terminal OutOfMemoryError: [%s] %q", n, got.CrashLineKind, got.CrashLine)
			}
		}

		// 8. Healthy signal-handler registration, DEBUG OS chatter, SQL quoted strings, and continuing entrypoints are NOT rescued.
		healthyNoRescue := strings.Join([]string{
			"INFO Installing crash signal handlers: SIGSEGV, SIGABRT, SIGBUS",
			"WARN Unable to register custom SIGSEGV altstack; using default",
			"INFO Logger initialized (levels: DEBUG, INFO, WARN, ERROR, FATAL)",
			"INFO Health check summary: 0 FATAL, 0 ERROR",
			`INFO Audit: user searched "panic: nil pointer"`,
			"INFO Root filesystem mounted as read-only file system",
			"INFO Starting cgroup v2 oom-kill monitor",
			"DEBUG installing out of memory handler",
			"2026-12-27 10:00:00 UTC [12] LOG: statement: SELECT count(*) FROM events WHERE message = 'out of memory'",
			"INFO entrypoint: lsb_release: command not found, continuing",
		}, "\n")
		gotHealthy := AnalyzeLogs(healthyNoRescue)
		if gotHealthy.Filtered.MatchedLines != 1 || !strings.Contains(gotHealthy.Filtered.Lines[0], "altstack") {
			t.Fatalf("healthy INFO/DEBUG/SQL lines were falsely rescued: matched=%d lines=%#v", gotHealthy.Filtered.MatchedLines, gotHealthy.Filtered.Lines)
		}
		if gotHealthy.LineTiers[0] != LogTierWarn {
			t.Fatalf("WARN signal altstack registration must stay LogTierWarn, got tier=%d", gotHealthy.LineTiers[0])
		}

		// 9. Node.js Error [ERR_MODULE_NOT_FOUND]: is fatal_pattern and preserves top frames; bare Error: preserves top frames too.
		var nodeLines []string
		nodeLines = append(nodeLines, "Error [ERR_MODULE_NOT_FOUND]: Cannot find package 'express' imported from /app/server.mjs")
		nodeLines = append(nodeLines, "    at userEntry (/app/server.mjs:3:1)")
		for i := 0; i < 25; i++ {
			nodeLines = append(nodeLines, fmt.Sprintf("    at nodeInternal (node:internal/modules/esm/resolve:%d:9)", i))
		}
		gotNode := AnalyzeLogs(strings.Join(nodeLines, "\n"))
		if gotNode.CrashLineKind != CrashLineFatalPattern || !strings.Contains(gotNode.CrashLine, "ERR_MODULE_NOT_FOUND") {
			t.Fatalf("Node coded error missed fatal_pattern: [%s] %q", gotNode.CrashLineKind, gotNode.CrashLine)
		}
		if !strings.Contains(strings.Join(gotNode.Filtered.Tail, "\n"), "userEntry (/app/server.mjs:3:1)") {
			t.Fatalf("Node coded error lost top stack frame in Tail: %#v", gotNode.Filtered.Tail)
		}

		// 10. SelectCrashLogLine(lines, false) filters LogTierNormal lines (INFO/frames never beat ERROR/Traceback).
		if gotLine, gotKind := SelectCrashLogLine([]string{"ERROR database connection failed", "INFO shutting down gracefully"}, false); gotLine != "ERROR database connection failed" || gotKind != CrashLineLastMatchedLine {
			t.Fatalf("SelectCrashLogLine let INFO beat ERROR: [%s] %q", gotKind, gotLine)
		}
		if gotLine, gotKind := SelectCrashLogLine([]string{"Traceback (most recent call last):", `  File "/app/main.py", line 12, in <module>`, "    run()"}, false); gotLine != "Traceback (most recent call last):" || gotKind != CrashLineHeaderOnly {
			t.Fatalf("SelectCrashLogLine let frame beat Traceback header: [%s] %q", gotKind, gotLine)
		}

		// 11. buildTrailingTail preserves goroutine 1 head on <=20 runs exceeding 8 KiB.
		var shortHeavyPanic strings.Builder
		shortHeavyPanic.WriteString("panic: nil pointer dereference\n")
		shortHeavyPanic.WriteString("goroutine 1 [running]:\n")
		shortHeavyPanic.WriteString("\t/app/handler.go:42 +0x20\n")
		for i := 0; i < 10; i++ {
			fmt.Fprintf(&shortHeavyPanic, "INFO dump %d %s\n", i, strings.Repeat("z", 1024))
		}
		gotShortPanic := AnalyzeLogs(shortHeavyPanic.String())
		if !strings.Contains(strings.Join(gotShortPanic.Filtered.Tail, "\n"), "goroutine 1 [running]:") {
			t.Fatalf("short heavy panic lost goroutine 1 head in Tail: %#v", gotShortPanic.Filtered.Tail)
		}

		// 12. RedactJSONLine does NOT destructively truncate benign Python reprs with 65+ dicts and handles truncated nested JSON fast.
		var pyRepr strings.Builder
		pyRepr.WriteString("INFO batch=[")
		for i := 0; i < 70; i++ {
			if i > 0 {
				pyRepr.WriteString(", ")
			}
			fmt.Fprintf(&pyRepr, `{"id": %d, "ok": True}`, i)
		}
		pyRepr.WriteString("] RuntimeError: CUDA out of memory")
		redactedPy := RedactJSONLine(pyRepr.String())
		if !strings.Contains(redactedPy, "RuntimeError: CUDA out of memory") || strings.Contains(redactedPy, HiddenValue) {
			t.Fatalf("RedactJSONLine destructively truncated benign Python repr: %q", redactedPy[max(0, len(redactedPy)-120):])
		}
		truncatedNested := strings.Repeat(`{"a":`, 70) + `"payload":"` + strings.Repeat("x", 64*1024)
		if got := RedactJSONLine(truncatedNested); got != truncatedNested {
			t.Fatalf("truncated nested JSON without closing brace should pass through fast without destructive mutation")
		}

		// 13. IsOmittedLogSentinel rejects non-numeric text and >9-digit counts.
		if IsOmittedLogSentinel("... (not a number lines omitted) ...") {
			t.Fatal("IsOmittedLogSentinel accepted non-numeric sentinel")
		}
		if IsOmittedLogSentinel("... (1000000000000000000 lines omitted) ...") {
			t.Fatal("IsOmittedLogSentinel accepted 19-digit sentinel")
		}

		// 14. RedactJSONLine single-pass stack redacts secrets inside deeply
		// truncated nested JSON, >256B first keys, nested non-JSON wrappers,
		// and odd stray quotes without leaking credentials.
		for _, tc := range []struct {
			name   string
			input  string
			secret string
		}{
			{"40 nested unbalanced openers before redis-cli array", strings.Repeat(`{"a":`, 40) + `{"args":["redis-cli","-a","hunter2"]}`, "hunter2"},
			{"4-level truncated 2.5KB JSON with inner secret", `{"a":{"b":{"c":{"pad":"` + strings.Repeat("x", 2500) + `","args":["redis-cli","-a","hunter3"]}`, "hunter3"},
			{"first JSON key longer than 256 bytes", `{"` + strings.Repeat("k", 260) + `":1,"name":"DB_PASSWORD","value":"hunter4"}`, "hunter4"},
			{"5 nested non-JSON Python dict wrappers around valid JSON secret", `{"a":True,"b":{"a":True,"b":{"a":True,"b":{"a":True,"b":{"a":True,"b":{"pad":"` + strings.Repeat("x", 2500) + `","name":"DB_PASSWORD","value":"hunter5"}}}}}}`, "hunter5"},
			{"odd 69 stray bad openers before valid JSON secret", strings.Repeat(`{"bad`, 69) + ` {"args":["redis-cli","-a","hunter6","PING"]}`, "hunter6"},
		} {
			got := RedactJSONLine(tc.input)
			if strings.Contains(got, tc.secret) {
				t.Fatalf("RedactJSONLine leaked %q in case %s", tc.secret, tc.name)
			}
		}

		// 15. Uvicorn/FastAPI/vLLM `INFO:     ` lines are NOT treated as Python
		// traceback frames in trailingPhraseFloor or episode healthyStreak.
		uvicornRecovered := strings.Join([]string{
			"waiting for db: lookup db.prod.svc: no such host",
			"INFO:     Started server process [1]",
			"INFO:     Waiting for application startup.",
			"INFO:     Application startup complete.",
			"INFO:     Uvicorn running on http://0.0.0.0:8000 (Press CTRL+C to quit)",
			"INFO:     Shutting down",
			"INFO:     Waiting for application shutdown.",
			"INFO:     Application shutdown complete.",
			"INFO:     Finished server process [1]",
		}, "\n")
		gotUvi := AnalyzeLogs(uvicornRecovered)
		if !gotUvi.Filtered.Fallback || gotUvi.CrashLineKind != CrashLineLogTail || gotUvi.HasDNSSymptom {
			t.Fatalf("uvicorn INFO lines treated as traceback frames: fallback=%v kind=%s dns=%v crash=%q", gotUvi.Filtered.Fallback, gotUvi.CrashLineKind, gotUvi.HasDNSSymptom, gotUvi.CrashLine)
		}
		var uvicornEpisode []string
		uvicornEpisode = append(uvicornEpisode, "2026-12-27T10:00:01Z ERROR:    Exception in ASGI application")
		for i := 0; i < 60; i++ {
			uvicornEpisode = append(uvicornEpisode, fmt.Sprintf("2026-12-27T10:05:%02dZ (APIServer pid=1) INFO:     10.0.0.1:5000 - \"GET /health HTTP/1.1\" 200 OK", i%60))
		}
		uvicornEpisode = append(uvicornEpisode, "2026-12-27T11:00:00Z torch.OutOfMemoryError: CUDA out of memory")
		gotUviEp := AnalyzeLogs(strings.Join(uvicornEpisode, "\n"))
		if gotUviEp.CrashLineKind != CrashLineFatalPattern || !strings.Contains(gotUviEp.CrashLine, "OutOfMemoryError") {
			t.Fatalf("uvicorn INFO lines prevented episode split: [%s] %q", gotUviEp.CrashLineKind, gotUviEp.CrashLine)
		}

		// 16. Mixed-severity episodes: earlier handled Fatal does NOT hijack a
		// later episode's Traceback + rescued INFO ModuleNotFoundError; and a
		// single INFO line across a 10m NCCL timeout stays in the SAME episode.
		mixedEp := []string{
			"2026-09-30T10:00:00Z ERROR handled ValueError: bad request",
			"2026-09-30T10:00:10Z INFO serving request 1",
			"2026-09-30T10:00:20Z INFO serving request 2",
			"2026-09-30T10:00:30Z INFO serving request 3",
			"2026-09-30T10:00:40Z INFO serving request 4",
			"2026-09-30T10:00:50Z INFO serving request 5",
			"2026-09-30T10:02:00Z Traceback (most recent call last):",
			"2026-09-30T10:02:01Z INFO - ModuleNotFoundError: No module named 'torch'",
		}
		for _, n := range []int{2, len(mixedEp)} {
			got := AnalyzeLogs(strings.Join(mixedEp[len(mixedEp)-n:], "\n"))
			if !strings.Contains(got.CrashLine, "ModuleNotFoundError") {
				t.Fatalf("tail=%d: earlier handled ValueError hijacked later episode ModuleNotFoundError: [%s] %q", n, got.CrashLineKind, got.CrashLine)
			}
		}
		singleInfoGap := strings.Join([]string{
			"2026-09-30T10:00:00Z [rank1]: ValueError: invalid tensor shape",
			"2026-09-30T10:00:01Z [rank0]: INFO waiting for collective barrier",
			"2026-09-30T10:10:01Z [rank0]: torch.distributed.DistBackendError: NCCL timeout",
		}, "\n")
		gotSingleGap := AnalyzeLogs(singleInfoGap)
		if !strings.Contains(gotSingleGap.CrashLine, "ValueError: invalid tensor shape") {
			t.Fatalf("single INFO line split root cause from 10m NCCL timeout: [%s] %q", gotSingleGap.CrashLineKind, gotSingleGap.CrashLine)
		}

		// 17. Bracketed non-RFC3339 timestamps crossing a ms tick still stay grouped in destructorTracker.
		bracketedTSDestructor := strings.Join([]string{
			"[2026-09-29 22:12:42,867] Exception ignored in: <function Pool.__del__>",
			"[2026-09-29 22:12:42,868] Traceback (most recent call last):",
			`[2026-09-29 22:12:42,868]   File "/app/a.py", line 5, in __del__`,
			"[2026-09-29 22:12:42,869] AttributeError: pool closed",
			"ERROR real application failure",
		}, "\n")
		gotBrk := AnalyzeLogs(bracketedTSDestructor)
		if !strings.Contains(gotBrk.CrashLine, "ERROR real application failure") {
			t.Fatalf("bracketed timestamp broke destructorTracker and leaked AttributeError: [%s] %q", gotBrk.CrashLineKind, gotBrk.CrashLine)
		}

		// 18. Structured INFO messages with quoted panic/exception prose are NOT rescued.
		for _, quotedStructured := range []string{
			`{"level":"info","msg":"Audit: user searched \"panic: nil pointer\""}`,
			`{"level":"info","msg":"SELECT count(*) FROM events WHERE msg = 'ValueError: bad'"}`,
			`level=info msg="Audit: user searched 'panic: nil pointer'"`,
		} {
			got := AnalyzeLogs(quotedStructured + "\n")
			if !got.Filtered.Fallback || got.Filtered.MatchedLines != 0 {
				t.Fatalf("quoted prose inside structured INFO %q was falsely rescued: matched=%d lines=%#v", quotedStructured, got.Filtered.MatchedLines, got.Filtered.Lines)
			}
		}

		// 19. RedactJSONLine: prose-wrapped double-quoted JSON (even quotes, embedded
		// closing braces in strings, escaped prose quotes) and linear-time adversarial inputs.
		for _, tc := range []struct {
			name   string
			input  string
			secret string
		}{
			{
				name:   "double-quoted embedded args",
				input:  `INFO payload="{"args":["redis-cli","-a","hunter2"]}"`,
				secret: "hunter2",
			},
			{
				name:   "double-quoted embedded with inner closing brace in string",
				input:  `INFO payload="{"msg":"a}b","name":"DB_PASSWORD","value":"hunter2"}"`,
				secret: "hunter2",
			},
			{
				name:   "even stray quotes around embedded JSON",
				input:  `INFO msg="unclosed {"args":["redis-cli","-a","hunter2"]} trailing="`,
				secret: "hunter2",
			},
			{
				name:   "escaped prose quote before double-quoted JSON",
				input:  `INFO a="foo\"bar" b="{"args":["redis-cli","-a","hunter2"]}"`,
				secret: "hunter2",
			},
			{
				name:   "escaped prose quote plus inner closing brace in JSON string",
				input:  `INFO a="foo\"bar" b="{"msg":"a}b","value":"hunter2","name":"DB_PASSWORD"}"`,
				secret: "hunter2",
			},
			{
				name:   "escaped prose JSON before bracketed secret in argv",
				input:  `INFO req={\"id\":1} argv=["redis-cli","-a","hunt]er2","PING"]`,
				secret: "hunt]er2",
			},
			{
				name:   "escaped prose quote plus inner closing brace and bracketed secret",
				input:  `INFO a="foo\"bar" b="{"msg":"a}b","args":["redis-cli","-a","hunt]er2"]}"`,
				secret: "hunt]er2",
			},
			{
				name:   "10000-level nesting depth limit fails closed without leaking nested secret",
				input:  strings.Repeat("[", 9999) + `{"pad":[],"value":"hunter2","name":"DB_PASSWORD"}` + strings.Repeat("]", 9999),
				secret: "hunter2",
			},
			{
				name:   "10000-level nesting closed inside string fails closed for entire line",
				input:  strings.Repeat("[", 10000) + `{"pad":"` + strings.Repeat("]", 10000) + `","value":"hunter2","name":"DB_PASSWORD"}`,
				secret: "hunter2",
			},
			{
				name:   "bad unicode escape before nested array does not prune inner secret",
				input:  `["C:\u",["redis-cli","-a","hunt]er2","PING","` + strings.Repeat("p", 80) + `"]]`,
				secret: "hunt]er2",
			},
		} {
			got := RedactJSONLine(tc.input)
			if strings.Contains(got, tc.secret) {
				t.Fatalf("RedactJSONLine(%s) leaked secret %q: %s", tc.name, tc.secret, got)
			}
		}
		// Adversarial DoS inputs must complete rapidly with linear (non-quadratic) allocations.
		dosInputs := []struct {
			name  string
			input string
		}{
			{"mismatched braces and brackets", strings.Repeat("{", 32768) + strings.Repeat("]", 32768) + `"}` + `"`},
			{"mismatched braces with trailing arr quote", strings.Repeat("{", 32000) + strings.Repeat("]", 32000) + `["`},
			{"deep invalid nested late syntax error", strings.Repeat(`{"a":`, 5000) + `1x` + strings.Repeat(`}`, 5000)},
			{"deep invalid nested early syntax error x", strings.Repeat(`{"a":x,`, 4000) + strings.Repeat(`}`, 4000)},
			{"deep invalid nested missing colon", strings.Repeat(`{"a"`, 6000) + strings.Repeat(`}`, 6000)},
			{"deep invalid nested passes prefilter fails early", strings.Repeat(`{"a":1 x,`, 4000) + strings.Repeat(`}`, 4000)},
		}
		for _, tc := range dosInputs {
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			start := time.Now()
			_ = RedactJSONLine(tc.input)
			elapsed := time.Since(start)
			runtime.ReadMemStats(&after)
			allocBytes := after.TotalAlloc - before.TotalAlloc
			// Strict linear ceiling (quadratic copying on 30-64 KiB would allocate >100 MiB).
			maxAllowedAlloc := uint64(64*len(tc.input) + 4*1024*1024)
			if elapsed > 2*time.Second || allocBytes > maxAllowedAlloc {
				t.Fatalf("RedactJSONLine(%s, len=%d) exceeded linear bounds: elapsed=%v alloc=%d (max=%d)", tc.name, len(tc.input), elapsed, allocBytes, maxAllowedAlloc)
			}
		}

		// 20. Episode scoping & vLLM wrapper traceback attribution:
		// (a) vLLM #3481 WITH logger-prefixed (APIServer) ERROR Traceback + ERROR File/source frames
		// (testing both integer seconds with interleaved worker INFO, fractional seconds, and Python asctime).
		for _, tc := range []struct {
			name   string
			suffix []string
		}{
			{
				name: "vllm integer ts + interleaved worker",
				suffix: []string{
					"(APIServer pid=3686) ERROR 09-29 05:23:16 [api_server.py:100] Traceback (most recent call last):",
					`(APIServer pid=3686) ERROR 09-29 05:23:16 [api_server.py:100]   File "/vllm/entrypoints/api_server.py", line 100, in run`,
					"(Worker pid=5052) INFO terminating worker cleanly",
					`(APIServer pid=3686) ERROR 09-29 05:23:16 [api_server.py:100]     engine.start()`,
					"(APIServer pid=3686) ERROR 09-29 05:23:16 [api_server.py:100] RuntimeError: Engine core initialization failed. See root cause above.",
				},
			},
			{
				name: "vllm fractional seconds",
				suffix: []string{
					"(APIServer pid=3686) ERROR 09-29 05:23:16.123 [api_server.py:100] Traceback (most recent call last):",
					`(APIServer pid=3686) ERROR 09-29 05:23:16.123 [api_server.py:100]   File "/vllm/entrypoints/api_server.py", line 100, in run`,
					`(APIServer pid=3686) ERROR 09-29 05:23:16.123 [api_server.py:100]     engine.start()`,
					"(APIServer pid=3686) ERROR 09-29 05:23:16.123 [api_server.py:100] RuntimeError: Engine core initialization failed. See root cause above.",
				},
			},
			{
				name: "python asctime with logger name",
				suffix: []string{
					"2026-09-29 05:23:16,972 - app.api - ERROR - Traceback (most recent call last):",
					`2026-09-29 05:23:16,972 - app.api - ERROR -   File "/app/x.py", line 5, in run`,
					"2026-09-29 05:23:16,972 - app.api - ERROR -     engine.start()",
					"2026-09-29 05:23:16,972 - app.api - ERROR - RuntimeError: Engine core initialization failed. See root cause above.",
				},
			},
		} {
			var vllmWithWrapperTB []string
			vllmWithWrapperTB = append(vllmWithWrapperTB, "(Worker pid=5051) ERROR RuntimeError: NCCL error: unhandled system error")
			for i := 0; i < 98; i++ {
				vllmWithWrapperTB = append(vllmWithWrapperTB, fmt.Sprintf("(APIServer pid=3686) INFO startup step %d", i))
			}
			vllmWithWrapperTB = append(vllmWithWrapperTB, tc.suffix...)
			gotVLLM := AnalyzeLogs(strings.Join(vllmWithWrapperTB, "\n"))
			if gotVLLM.CrashLineKind != CrashLineFatalPattern || !strings.Contains(gotVLLM.CrashLine, "NCCL error") {
				t.Fatalf("vLLM wrapper variant %q displaced Worker root cause: [%s] %q", tc.name, gotVLLM.CrashLineKind, gotVLLM.CrashLine)
			}
		}
		// (a2) Padded logger prefixes & indented tracebacks do NOT suppress genuine final exceptions
		// whose class names don't end in Error/Exception (e.g. ImproperlyConfigured, NoSuchBucket),
		// and non-traceback prose containing `File "...", line N` is NOT treated as a frame.
		paddedException := strings.Join([]string{
			"ERROR:    Traceback (most recent call last):",
			`ERROR:      File "/app/main.py", line 12, in main`,
			"ERROR:        raise ImproperlyConfigured('missing SECRET_KEY')",
			"ERROR:    django.core.exceptions.ImproperlyConfigured: missing SECRET_KEY",
		}, "\n")
		gotPadded := AnalyzeLogs(paddedException)
		if gotPadded.CrashLineKind != CrashLineLastMatchedLine || !strings.Contains(gotPadded.CrashLine, "ImproperlyConfigured: missing SECRET_KEY") {
			t.Fatalf("padded logger prefix suppressed genuine Python exception: [%s] %q", gotPadded.CrashLineKind, gotPadded.CrashLine)
		}
		indentedException := strings.Join([]string{
			"  Traceback (most recent call last):",
			`    File "/app/x.py", line 5, in load`,
			"      return client.get_object()",
			"  botocore.errorfactory.NoSuchBucket: An error occurred (NoSuchBucket) when calling GetObject",
		}, "\n")
		gotIndented := AnalyzeLogs(indentedException)
		if gotIndented.CrashLineKind != CrashLineLastMatchedLine || !strings.Contains(gotIndented.CrashLine, "NoSuchBucket") {
			t.Fatalf("indented traceback suppressed genuine final exception: [%s] %q", gotIndented.CrashLineKind, gotIndented.CrashLine)
		}
		for _, nonFrameLine := range []string{
			`ERROR template File "/etc/a.tmpl", line 12: unexpected end`,
			`ERROR could not parse File "/etc/app.conf", line 12`,
		} {
			gotFileProse := AnalyzeLogs("WARN starting up\n" + nonFrameLine)
			if gotFileProse.CrashLineKind != CrashLineLastMatchedLine || gotFileProse.CrashLine != nonFrameLine {
				t.Fatalf("non-traceback File prose %q was suppressed: [%s] %q", nonFrameLine, gotFileProse.CrashLineKind, gotFileProse.CrashLine)
			}
		}
		// (b) Explicit FATAL followed by >60s shutdown plain ERROR keeps FATAL.
		shutdownAfterFatal := strings.Join([]string{
			`2026-12-27T10:00:00Z FATAL migration failed: relation "users" does not exist`,
			"2026-12-27T10:00:10Z INFO draining connections 1",
			"2026-12-27T10:00:25Z INFO draining connections 2",
			"2026-12-27T10:00:40Z INFO draining connections 3",
			"2026-12-27T10:00:55Z INFO draining connections 4",
			"2026-12-27T10:01:02Z INFO draining connections 5",
			"2026-12-27T10:01:05Z ERROR failed to upload traces: context deadline exceeded",
		}, "\n")
		gotShutFatal := AnalyzeLogs(shutdownAfterFatal)
		if gotShutFatal.CrashLineKind != CrashLineFatalPattern || !strings.Contains(gotShutFatal.CrashLine, "migration failed") {
			t.Fatalf("shutdown ERROR displaced earlier FATAL: [%s] %q", gotShutFatal.CrashLineKind, gotShutFatal.CrashLine)
		}
		// (c) Go panic + 60-line goroutine dump + trailing exit ERROR keeps panic.
		var goGoroutineDump []string
		goGoroutineDump = append(goGoroutineDump,
			"panic: runtime error: invalid memory address or nil pointer dereference",
			"[signal SIGSEGV: segmentation violation code=0x1 addr=0x0 pc=0x4a2]",
			"goroutine 1 [running]:",
		)
		for i := 0; i < 60; i++ {
			goGoroutineDump = append(goGoroutineDump,
				fmt.Sprintf("net/http.(*conn).serve(0xc0001a2000, {0x%x, 0x10})", i),
				fmt.Sprintf("main.handler%d(0xc0001a2000, 0x10)", i),
				fmt.Sprintf("\t/app/main.go:%d +0x1a", i+10),
			)
		}
		goGoroutineDump = append(goGoroutineDump, "ERROR: server exited with status 2")
		gotGoDump := AnalyzeLogs(strings.Join(goGoroutineDump, "\n"))
		if gotGoDump.CrashLineKind != CrashLineFatalPattern || !strings.Contains(gotGoDump.CrashLine, "panic: runtime error") {
			t.Fatalf("exit ERROR after Go goroutine dump displaced panic: [%s] %q", gotGoDump.CrashLineKind, gotGoDump.CrashLine)
		}
		// (d) OutOfMemoryError + >60s INFO + WARN trailing phrase or INFO softOSMarker keeps OOM.
		for _, tailNoise := range []string{
			"2026-09-30T10:01:15Z WARN otel exporter: dial tcp 10.0.0.2:4317: connect: connection refused",
			"2026-09-30T10:01:15Z INFO cleanup: helper: command not found",
		} {
			oomDrain := strings.Join([]string{
				"2026-09-30T10:00:00Z ERROR [worker] java.lang.OutOfMemoryError: Java heap space",
				"2026-09-30T10:00:10Z INFO draining connections 1",
				"2026-09-30T10:00:25Z INFO draining connections 2",
				"2026-09-30T10:00:40Z INFO draining connections 3",
				"2026-09-30T10:00:55Z INFO draining connections 4",
				"2026-09-30T10:01:10Z INFO draining connections 5",
				tailNoise,
			}, "\n")
			gotOOM := AnalyzeLogs(oomDrain)
			if gotOOM.CrashLineKind != CrashLineFatalPattern || !strings.Contains(gotOOM.CrashLine, "OutOfMemoryError") {
				t.Fatalf("shutdown noise %q displaced earlier OutOfMemoryError: [%s] %q", tailNoise, gotOOM.CrashLineKind, gotOOM.CrashLine)
			}
		}
		// (e) Recovered app-level ERROR ValueError + 50 healthy INFO + terminal permission denied
		// selects permission denied (trailing-phrase fallback must not cross into earlier episode).
		recoveredThenPerm := "ERROR handled ValueError: bad request\n" +
			strings.Repeat("INFO serving requests\n", 50) +
			"open /etc/secret/key.pem: permission denied"
		gotPerm := AnalyzeLogs(recoveredThenPerm)
		if !strings.Contains(gotPerm.CrashLine, "permission denied") {
			t.Fatalf("earlier recovered ValueError hijacked terminal permission denied: [%s] %q", gotPerm.CrashLineKind, gotPerm.CrashLine)
		}
		// (f) Earlier episode delegation wrapper must not override later episode traceback_header_only.
		wrapperThenTB := "(APIServer pid=1) RuntimeError: Engine core initialization failed. See root cause above.\n" +
			strings.Repeat("INFO serving requests\n", 50) +
			"Traceback (most recent call last):"
		gotWTB := AnalyzeLogs(wrapperThenTB)
		if gotWTB.CrashLineKind != CrashLineHeaderOnly || !strings.Contains(gotWTB.CrashLine, "Traceback") {
			t.Fatalf("earlier delegation wrapper overrode later bare traceback: [%s] %q", gotWTB.CrashLineKind, gotWTB.CrashLine)
		}

		// 21. destructorTracker deterministically evicts oldest key even when unprefixed key "" is oldest.
		var dt destructorTracker
		info0 := lineClassification{destructorHeader: true, tier: LogTierWarn}
		dt.apply("Exception ignored in: <unprefixed>", &info0)
		for i := 0; i < 20; i++ {
			info := lineClassification{destructorHeader: true, tier: LogTierWarn}
			dt.apply(fmt.Sprintf("[rank%d]: Exception ignored in: <worker>", i), &info)
		}
		if len(dt.states) != 16 {
			t.Fatalf("destructorTracker exceeded 16-entry cap: len=%d", len(dt.states))
		}
		if _, hasUnprefixed := dt.states[""]; hasUnprefixed {
			t.Fatalf("destructorTracker failed to evict oldest unprefixed key \"\"")
		}
	})
}
