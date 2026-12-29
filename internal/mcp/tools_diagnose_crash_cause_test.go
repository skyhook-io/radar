package mcp

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/skyhook-io/radar/internal/issues"
	radarlogs "github.com/skyhook-io/radar/pkg/logs"
)

func diagnoseLogEntry(pod, container, rawLogs string) podLogEntry {
	entry := podLogEntry{Pod: pod, Container: container}
	populatePodLogEntry(&entry, rawLogs, "")
	return entry
}

func TestCrashCauseForDiagnoseSelectsAndDeduplicatesEvidence(t *testing.T) {
	now := time.Now()
	pods := []*corev1.Pod{
		activeCrashLoopPod("api-1", "app", now),
		activeCrashLoopPod("api-0", "app", now),
	}
	previous := []podLogEntry{
		diagnoseLogEntry("api-0", "app", "WARN retrying\npanic: assignment to entry in nil map\nERROR cleanup failed"),
		diagnoseLogEntry("api-1", "app", "WARN retrying\npanic: assignment to entry in nil map\nERROR cleanup failed"),
	}

	got, truncated := crashCauseForDiagnose(pods, nil, previous, now)
	if truncated {
		t.Fatal("crash cause unexpectedly truncated")
	}
	if len(got) != 1 {
		t.Fatalf("crash causes = %+v, want one deduplicated row", got)
	}
	cause := got[0]
	if strings.Join(cause.Pods, ",") != "api-0,api-1" {
		t.Fatalf("pods = %v, want both replicas", cause.Pods)
	}
	if cause.Container != "app" || cause.Reason != "Error" || cause.ExitCode != 1 {
		t.Fatalf("status attribution = %+v, want app/Error/1", cause)
	}
	if cause.State != "down" {
		t.Fatalf("state = %q, want down", cause.State)
	}
	if cause.LogLine != "panic: assignment to entry in nil map" || cause.LogSource != "previous" || cause.LineSelection != crashLineFatalPattern {
		t.Fatalf("selected evidence = %+v, want matched previous panic", cause)
	}
}

func TestCrashCauseForDiagnoseUsesCurrentLogsForCurrentTermination(t *testing.T) {
	now := time.Now()
	pod := activeCrashLoopPod("api-0", "app", now)
	pod.Status.ContainerStatuses[0].State = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 2}}
	current := []podLogEntry{diagnoseLogEntry("api-0", "app", "FATAL current instance failed")}
	previous := []podLogEntry{diagnoseLogEntry("api-0", "app", "FATAL previous instance failed")}

	got, _ := crashCauseForDiagnose([]*corev1.Pod{pod}, current, previous, now)
	if len(got) != 1 {
		t.Fatalf("crash causes = %+v, want one", got)
	}
	if got[0].ExitCode != 2 || got[0].LogLine != "FATAL current instance failed" || got[0].LogSource != "current" {
		t.Fatalf("current termination pairing = %+v", got[0])
	}
}

func TestCrashCauseForDiagnoseFallbackAndRedaction(t *testing.T) {
	now := time.Now()
	pods := []*corev1.Pod{
		activeCrashLoopPod("fallback", "app", now),
		activeCrashLoopPod("secret", "app", now),
	}
	secret := "sk-abc123def456ghi789jkl012mno345pqr678stu901"
	previous := []podLogEntry{
		diagnoseLogEntry("fallback", "app", "INFO starting\nconnection closed"),
		diagnoseLogEntry("secret", "app", "FATAL authentication failed with key "+secret),
	}

	got, _ := crashCauseForDiagnose(pods, nil, previous, now)
	if len(got) != 2 {
		t.Fatalf("crash causes = %+v, want two", got)
	}
	if got[0].LogLine != "connection closed" || got[0].LineSelection != crashLineLogTail {
		t.Fatalf("fallback evidence = %+v", got[0])
	}
	if strings.Contains(got[1].LogLine, secret) || !strings.Contains(got[1].LogLine, "[REDACTED]") {
		t.Fatalf("secret evidence was not preserved in redacted form: %q", got[1].LogLine)
	}
}

func TestCrashCauseForDiagnoseIncludesRecentServingWarning(t *testing.T) {
	now := time.Now()
	recovered := activeCrashLoopPod("recovered", "app", now)
	recovered.Spec.Containers[0].ReadinessProbe = &corev1.Probe{}
	recovered.Status.ContainerStatuses[0].Ready = true
	recovered.Status.ContainerStatuses[0].State = corev1.ContainerState{
		Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(now.Add(-time.Minute))},
	}
	previous := []podLogEntry{
		diagnoseLogEntry("recovered", "app", "FATAL startup dependency unavailable"),
	}

	got, truncated := crashCauseForDiagnose([]*corev1.Pod{recovered}, nil, previous, now)
	if truncated || len(got) != 1 {
		t.Fatalf("recent serving crash causes=%+v truncated=%v, want one warning-context cause", got, truncated)
	}
	if strings.Join(got[0].Pods, ",") != "recovered" || got[0].LogLine != "FATAL startup dependency unavailable" {
		t.Fatalf("recent serving crash cause = %+v", got[0])
	}
	if got[0].State != "recovering" {
		t.Fatalf("recent serving crash state = %q, want recovering", got[0].State)
	}
}

func TestCrashCauseForDiagnoseKeepsRecoveringAndDownEvidenceSeparate(t *testing.T) {
	now := time.Now()
	down := activeCrashLoopPod("down", "app", now)
	recovering := activeCrashLoopPod("recovering", "app", now)
	recovering.Status.ContainerStatuses[0].Ready = true
	recovering.Status.ContainerStatuses[0].State = corev1.ContainerState{
		Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(now.Add(-time.Minute))},
	}
	previous := []podLogEntry{
		diagnoseLogEntry("down", "app", "FATAL shared startup failure"),
		diagnoseLogEntry("recovering", "app", "FATAL shared startup failure"),
	}

	got, truncated := crashCauseForDiagnose([]*corev1.Pod{recovering, down}, nil, previous, now)
	if truncated || len(got) != 2 {
		t.Fatalf("crash causes=%+v truncated=%v, want distinct down and recovering rows", got, truncated)
	}
	if got[0].State != "down" || strings.Join(got[0].Pods, ",") != "down" {
		t.Fatalf("down crash cause = %+v", got[0])
	}
	if got[1].State != "recovering" || strings.Join(got[1].Pods, ",") != "recovering" {
		t.Fatalf("recovering crash cause = %+v", got[1])
	}
}

func TestCrashCauseForDiagnoseFailsClosed(t *testing.T) {
	now := time.Now()
	failedOnce := activeCrashLoopPod("failed-once", "app", now)
	failedOnce.Status.ContainerStatuses[0].RestartCount = 0
	missing := activeCrashLoopPod("missing", "app", now)
	errored := activeCrashLoopPod("errored", "app", now)
	empty := activeCrashLoopPod("empty", "app", now)
	previous := []podLogEntry{
		diagnoseLogEntry("failed-once", "app", "FATAL not a crashloop"),
		{Pod: "errored", Container: "app", Error: "previous container not found"},
		diagnoseLogEntry("empty", "app", ""),
	}

	got, truncated := crashCauseForDiagnose([]*corev1.Pod{failedOnce, missing, errored, empty}, nil, previous, now)
	if truncated || len(got) != 0 {
		t.Fatalf("fail-closed cases returned causes=%+v truncated=%v", got, truncated)
	}
}

func TestCrashCauseForDiagnoseSupportsAlreadyFetchedInitLogs(t *testing.T) {
	now := time.Now()
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "api-0"},
		Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{{
			Name: "migrate", RestartCount: 2,
			State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 127}},
		}}},
	}
	previous := []podLogEntry{diagnoseLogEntry("api-0", "migrate", "FATAL migration binary missing")}

	got, _ := crashCauseForDiagnose([]*corev1.Pod{pod}, nil, previous, now)
	if len(got) != 1 || got[0].Container != "migrate" || got[0].ExitCode != 127 {
		t.Fatalf("init crash cause = %+v", got)
	}
}

func TestCrashCauseForDiagnoseBoundsRowsAndLines(t *testing.T) {
	now := time.Now()
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "many"}}
	previous := make([]podLogEntry, 0, maxDiagnoseCrashCauses+1)
	for i := 0; i < maxDiagnoseCrashCauses+1; i++ {
		name := "app-" + string(rune('a'+i))
		pod.Spec.Containers = append(pod.Spec.Containers, corev1.Container{Name: name})
		pod.Status.ContainerStatuses = append(pod.Status.ContainerStatuses, corev1.ContainerStatus{
			Name: name, RestartCount: 1,
			State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: int32(i + 1)}},
		})
		previous = append(previous, diagnoseLogEntry("many", name, "FATAL bounded failure"))
	}

	got, truncated := crashCauseForDiagnose([]*corev1.Pod{pod}, nil, previous, now)
	if !truncated || len(got) != maxDiagnoseCrashCauses {
		t.Fatalf("bounded causes len=%d truncated=%v", len(got), truncated)
	}

	longPod := activeCrashLoopPod("long", "app", now)
	longLine := "FATAL " + strings.Repeat("界", maxCrashCauseRunes)
	longCauses, longTruncated := crashCauseForDiagnose(
		[]*corev1.Pod{longPod},
		nil,
		[]podLogEntry{diagnoseLogEntry("long", "app", longLine)},
		now,
	)
	if longTruncated || len(longCauses) != 1 {
		t.Fatalf("long line causes=%+v truncated=%v", longCauses, longTruncated)
	}
	if len([]rune(longCauses[0].LogLine)) != maxCrashCauseRunes || !strings.HasSuffix(longCauses[0].LogLine, "…") {
		t.Fatalf("bounded line has %d runes", len([]rune(longCauses[0].LogLine)))
	}
}

func TestCrashCauseForDiagnoseBoundsTotalBytes(t *testing.T) {
	now := time.Now()
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "many"}}
	previous := make([]podLogEntry, 0, maxDiagnoseCrashCauses)
	for i := 0; i < maxDiagnoseCrashCauses; i++ {
		name := "app-" + string(rune('a'+i))
		pod.Spec.Containers = append(pod.Spec.Containers, corev1.Container{Name: name})
		pod.Status.ContainerStatuses = append(pod.Status.ContainerStatuses, corev1.ContainerStatus{
			Name: name, RestartCount: 1,
			State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: int32(i + 1)}},
		})
		line := "FATAL " + strings.Repeat("界", maxCrashCauseRunes-6)
		previous = append(previous, diagnoseLogEntry("many", name, line))
	}

	got, truncated := crashCauseForDiagnose([]*corev1.Pod{pod}, nil, previous, now)
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if !truncated || len(encoded) > maxCrashCauseBytes {
		t.Fatalf("byte-bounded causes len=%d bytes=%d truncated=%v", len(got), len(encoded), truncated)
	}
}

func TestDiagnoseResponseKeepsRelatedIssuesWithCrashCause(t *testing.T) {
	response := diagnoseResponse{
		Resource:      map[string]any{"kind": "Pod"},
		RelatedIssues: []issues.Issue{{Kind: "Pod", Name: "api-0"}},
		CrashCause: []diagnoseCrashCause{{
			Pods: []string{"api-0"}, Container: "app", Reason: "Error", ExitCode: 1,
			LogLine: "FATAL startup failed", LogSource: "previous",
		}},
	}
	encoded, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		RelatedIssues []issues.Issue       `json:"relatedIssues"`
		CrashCause    []diagnoseCrashCause `json:"crashCause"`
	}
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.RelatedIssues) != 1 || decoded.RelatedIssues[0].Name != "api-0" || len(decoded.CrashCause) != 1 {
		t.Fatalf("response lost additive fields: %+v", decoded)
	}
}

// TestSelectCrashLogLineCorpus pins the selected evidence line and its
// selection token across real-world crash-log shapes.
func TestSelectCrashLogLineCorpus(t *testing.T) {
	cases := []struct {
		name       string
		lines      []string
		unfiltered bool
		want       string
		selection  string
	}{
		{"go panic header beats later noise",
			[]string{"panic: runtime error: index out of range", "goroutine 1 [running]:", "ERROR shutdown hook failed"},
			false, "panic: runtime error: index out of range", crashLineFatalPattern},
		{"go runtime fatal error",
			[]string{"fatal error: concurrent map read and map write", "goroutine 7 [running]:"},
			false, "fatal error: concurrent map read and map write", crashLineFatalPattern},
		{"rust panicked at (1.73+ format)",
			[]string{"thread 'main' panicked at src/main.rs:4:6:", "note: run with `RUST_BACKTRACE=1`"},
			false, "thread 'main' panicked at src/main.rs:4:6:", crashLineFatalPattern},
		{"rust panicked at (pre-1.73 format)",
			[]string{"thread 'main' panicked at 'called Option::unwrap() on a None value', src/main.rs:5:20"},
			false, "thread 'main' panicked at 'called Option::unwrap() on a None value', src/main.rs:5:20", crashLineFatalPattern},
		{"python exception final beats bare traceback header",
			[]string{"Traceback (most recent call last):", `  File "/app/main.py", line 12, in <module>`, "redis.exceptions.ConnectionError: Error 111 connecting to redis:6379"},
			false, "redis.exceptions.ConnectionError: Error 111 connecting to redis:6379", crashLineFatalPattern},
		{"python bare KeyError final is crash-class",
			[]string{"Traceback (most recent call last):", `  File "/app/main.py", line 12, in <module>`, "KeyError: 'FLAG'"},
			false, "KeyError: 'FLAG'", crashLineFatalPattern},
		{"python chained tracebacks skip every bare header",
			[]string{"2026-07-22T10:00:00Z Traceback (most recent call last):", "2026-07-22T10:00:00Z Traceback (most recent call last):", "2026-07-22T10:00:01Z FATAL worker cannot start"},
			false, "2026-07-22T10:00:01Z FATAL worker cannot start", crashLineFatalPattern},
		{"line after a bare header is picked but labeled honestly, not as block content",
			[]string{"Traceback (most recent call last):", "WARN cleanup handler slow"},
			false, "WARN cleanup handler slow", crashLineLastMatchedLine},
		{"header-only capture is labeled as such, and a line preceding the traceback never substitutes",
			[]string{"INFO starting worker", "Traceback (most recent call last):"},
			false, "Traceback (most recent call last):", crashLineHeaderOnly},
		{"jvm exception in thread",
			[]string{`Exception in thread "main" java.lang.NullPointerException`, "\tat com.example.Main.main(Main.java:4)"},
			false, `Exception in thread "main" java.lang.NullPointerException`, crashLineFatalPattern},
		{"jvm caused-by class suffix",
			[]string{"Caused by: java.net.ConnectException: Connection refused"},
			false, "Caused by: java.net.ConnectException: Connection refused", crashLineFatalPattern},
		{"dotnet unhandled exception",
			[]string{"Unhandled exception. System.InvalidOperationException: Sequence contains no elements"},
			false, "Unhandled exception. System.InvalidOperationException: Sequence contains no elements", crashLineFatalPattern},
		{"node stack top",
			[]string{"TypeError: Cannot read properties of undefined (reading 'foo')", "    at Object.<anonymous> (/app/index.js:3:1)"},
			false, "TypeError: Cannot read properties of undefined (reading 'foo')", crashLineFatalPattern},
		{"ruby exception class suffix",
			[]string{"main.rb:4:in 'foo': undefined method 'bar' (NoMethodError)"},
			false, "main.rb:4:in 'foo': undefined method 'bar' (NoMethodError)", crashLineFatalPattern},
		{"signal death",
			[]string{"WARN latency high", "SIGSEGV: segmentation violation code=0x1 addr=0x18"},
			false, "SIGSEGV: segmentation violation code=0x1 addr=0x18", crashLineFatalPattern},
		{"fatal beats earlier generic error regardless of position",
			[]string{"ERROR connection pool exhausted", "FATAL shutting down"},
			false, "FATAL shutting down", crashLineFatalPattern},
		{"lowercase exception prose does not outrank a later real crash header",
			[]string{"WARN caught exception in background thread, continuing", "panic: send on closed channel"},
			false, "panic: send on closed channel", crashLineFatalPattern},
		{"dedup-decorated traceback header is still a bare header",
			[]string{"Traceback (most recent call last): (repeated x3)", "KeyError: 'FLAG'"},
			false, "KeyError: 'FLAG'", crashLineFatalPattern},
		{"dedup-decorated header alone is labeled header-only",
			[]string{"2026-07-22T10:00:00Z Traceback (most recent call last): (repeated ×4, 10:00:00→10:04:00)"},
			false, "2026-07-22T10:00:00Z Traceback (most recent call last): (repeated ×4, 10:00:00→10:04:00)", crashLineHeaderOnly},
		{"concrete ERROR beats trailing WARN across omission gap",
			[]string{"ERROR db timeout", "... (42 lines omitted) ...", "WARN db retry gave up"},
			false, "ERROR db timeout", crashLineLastMatchedLine},
		{"multiple WARNs pick the latest, labeled as matched-line",
			[]string{"WARN db timeout", "... (42 lines omitted) ...", "WARN db retry gave up"},
			false, "WARN db retry gave up", crashLineLastMatchedLine},
		{"no matches at all fall to the raw tail, labeled as such",
			[]string{"INFO starting", "connection closed"},
			true, "connection closed", crashLineLogTail},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, selection := selectCrashLogLine(tc.lines, tc.unfiltered)
			if got != tc.want || selection != tc.selection {
				t.Fatalf("selectCrashLogLine: selected %q (%s), want %q (%s)", got, selection, tc.want, tc.selection)
			}
			raw := strings.Join(tc.lines, "\n")
			if !strings.Contains(raw, "... (") && !strings.Contains(raw, "(repeated ") {
				analyzed := radarlogs.AnalyzeLogs(raw)
				if analyzed.CrashLine != tc.want || analyzed.CrashLineKind != tc.selection {
					t.Fatalf("AnalyzeLogs: selected %q (%s), want %q (%s)", analyzed.CrashLine, analyzed.CrashLineKind, tc.want, tc.selection)
				}
			}
		})
	}
}

func activeCrashLoopPod(name, container string, now time.Time) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: container}}},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
			Name: container, RestartCount: 2,
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
				Reason: "Error", ExitCode: 1, FinishedAt: metav1.NewTime(now.Add(-time.Second)),
			}},
		}}},
	}
}

func TestCrashCauseSelectsPreCapFatalErrorAcrossTailLengths(t *testing.T) {
	now := time.Now()
	pod := activeCrashLoopPod("vllm-0", "server", now)

	var b strings.Builder
	for i := 0; i < 100; i++ {
		fmt.Fprintf(&b, "2026-09-29T05:23:10Z (Init) INFO loading shard %d\n", i)
	}
	for w := 1; w <= 4; w++ {
		for i := 0; i < 42; i++ {
			fmt.Fprintf(&b, "2026-09-29T05:23:15Z (Worker pid=505%d) ERROR frame %d\n", w, i)
		}
		fmt.Fprintf(&b, "2026-09-29T05:23:15Z (Worker pid=505%d) ERROR RuntimeError: NCCL error: unhandled cuda error (run with NCCL_DEBUG=INFO for details)\n", w)
	}
	for i := 0; i < 30; i++ {
		fmt.Fprintf(&b, "2026-09-29T05:23:16Z (EngineCore pid=4662) ERROR frame %d\n", i)
	}
	b.WriteString("2026-09-29T05:23:16Z (EngineCore pid=4662) Exception: WorkerProc initialization failed due to an exception in a background process. See stack trace for root cause.\n")
	for i := 0; i < 98; i++ {
		fmt.Fprintf(&b, "2026-09-29T05:23:17Z (APIServer pid=3686) INFO frame %d\n", i)
	}
	b.WriteString("2026-09-29T05:23:17Z (APIServer pid=3686) RuntimeError: Engine core initialization failed. See root cause above. Failed core proc(s): {}\n")

	lines := strings.Split(strings.TrimSpace(b.String()), "\n")

	for _, n := range []int{150, 170, 200, 210, 240, 300, 400} {
		raw := strings.Join(lines[len(lines)-n:], "\n")
		entry := diagnoseLogEntry("vllm-0", "server", raw)

		got, truncated := crashCauseForDiagnose([]*corev1.Pod{pod}, nil, []podLogEntry{entry}, now)
		if truncated || len(got) != 1 {
			t.Fatalf("tail=%d: got=%+v truncated=%v", n, got, truncated)
		}
		if got[0].LineSelection != crashLineFatalPattern || !strings.Contains(got[0].LogLine, "NCCL error") {
			t.Errorf("tail=%d: selected [%s] %q, want fatal_pattern with NCCL error", n, got[0].LineSelection, got[0].LogLine)
		}
		if !strings.Contains(strings.Join(entry.Logs.Lines, "\n"), "NCCL error") {
			t.Errorf("tail=%d: NCCL error omitted from Logs.Lines: %#v", n, entry.Logs.Lines)
		}
		wire, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(wire), "crashLine") || strings.Contains(string(wire), "hasDNSSymptom") {
			t.Fatalf("tail=%d: private fields leaked into podLogEntry JSON: %s", n, wire)
		}
	}

	for _, n := range []int{100, 50} {
		raw := strings.Join(lines[len(lines)-n:], "\n")
		entry := diagnoseLogEntry("vllm-0", "server", raw)
		got, _ := crashCauseForDiagnose([]*corev1.Pod{pod}, nil, []podLogEntry{entry}, now)
		if len(got) != 1 {
			t.Fatalf("tail=%d: got=%+v", n, got)
		}
		if got[0].LineSelection != crashLineLastMatchedLine || !strings.Contains(got[0].LogLine, "Engine core initialization failed") {
			t.Errorf("tail=%d: got [%s] %q, want last_matched_line with latest APIServer wrapper", n, got[0].LineSelection, got[0].LogLine)
		}
	}
}

func TestCrashCauseWrapperDemotionAndSourceEchoControls(t *testing.T) {
	t.Run("forward-reference wrapper does not hide subsequent fatal error", func(t *testing.T) {
		lines := []string{
			"2026-09-29T05:23:17.100Z Exception: See root cause below.",
			"2026-09-29T05:23:17.101Z Traceback (most recent call last):",
			"2026-09-29T05:23:17.102Z RuntimeError: CUDA out of memory",
		}
		got, selection := selectCrashLogLine(lines, false)
		if selection != crashLineFatalPattern || !strings.Contains(got, "CUDA out of memory") {
			t.Fatalf("got [%s] %q, want CUDA out of memory as fatal_pattern", selection, got)
		}
	})

	t.Run("vLLM EngineDeadError wrapper is demoted below real error", func(t *testing.T) {
		lines := []string{
			"(APIServer pid=3686) EngineDeadError: EngineCore encountered an issue. See stack trace (above) for the root cause.",
			"(Worker pid=5055) torch.OutOfMemoryError: CUDA out of memory.",
		}
		got, selection := selectCrashLogLine(lines, false)
		if selection != crashLineFatalPattern || !strings.Contains(got, "CUDA out of memory") {
			t.Fatalf("got [%s] %q, want CUDA out of memory as fatal_pattern", selection, got)
		}
		onlyWrapper, selOnly := selectCrashLogLine(lines[:1], false)
		if selOnly != crashLineLastMatchedLine || !strings.Contains(onlyWrapper, "EngineDeadError") {
			t.Fatalf("wrapper-only got [%s] %q, want last_matched_line", selOnly, onlyWrapper)
		}
	})

	t.Run("later concrete ERROR wins over earlier wrapper in fallback path", func(t *testing.T) {
		lines := []string{
			"(EngineCore pid=4662) Exception: WorkerProc initialization failed. See stack trace for root cause.",
			"(Worker pid=5055) ERROR failed to bind NCCL socket: address already in use",
		}
		got, selection := selectCrashLogLine(lines, false)
		if selection != crashLineLastMatchedLine || !strings.Contains(got, "address already in use") {
			t.Fatalf("got [%s] %q, want later concrete ERROR line as last_matched_line", selection, got)
		}
	})

	t.Run("wrapper followed by bare traceback header does not downgrade to header-only", func(t *testing.T) {
		lines := []string{
			"(APIServer pid=3686) RuntimeError: Engine core initialization failed. See root cause above.",
			"Traceback (most recent call last):",
		}
		got, selection := selectCrashLogLine(lines, false)
		if selection != crashLineLastMatchedLine || !strings.Contains(got, "Engine core initialization failed") {
			t.Fatalf("got [%s] %q, want wrapper as last_matched_line instead of header-only", selection, got)
		}
	})

	t.Run("prefixed Python traceback source echoes and Exception ignored header do not match fatal_pattern", func(t *testing.T) {
		now := time.Now()
		pod := activeCrashLoopPod("vllm-0", "server", now)
		raw := strings.Join([]string{
			"2026-09-29T05:23:16.100Z (EngineCore pid=4662) ERROR 09-29 05:23:16 [core.py:704] Traceback (most recent call last):",
			`2026-09-29T05:23:16.101Z (EngineCore pid=4662) ERROR 09-29 05:23:16 [core.py:704]   File "/usr/local/lib/python3.12/dist-packages/vllm/v1/engine/core.py", line 704, in run_engine_core`,
			"2026-09-29T05:23:16.102Z (EngineCore pid=4662) ERROR 09-29 05:23:16 [core.py:704]     raise Exception(",
			"2026-09-29T05:23:16.103Z (EngineCore pid=4662) ERROR 09-29 05:23:16 [core.py:704]     except Exception:",
			"2026-09-29T05:23:16.104Z (EngineCore pid=4662) ERROR 09-29 05:23:16 [core.py:704]     except Exception as e:",
			"2026-09-29T05:23:16.105Z (EngineCore pid=4662) ERROR 09-29 05:23:16 [core.py:704]     except (ValueError, RuntimeError) as e:",
			"2026-09-29T05:23:16.106Z Exception ignored in: <function ResourceTracker.__del__ at 0x7f>",
			"2026-09-29T05:23:16.107Z (EngineCore pid=4662) Exception: WorkerProc initialization failed due to an exception in a background process. See stack trace for root cause.",
		}, "\n")
		entry := diagnoseLogEntry("vllm-0", "server", raw)
		got, _ := crashCauseForDiagnose([]*corev1.Pod{pod}, nil, []podLogEntry{entry}, now)
		if len(got) != 1 || got[0].LineSelection != crashLineLastMatchedLine || !strings.Contains(got[0].LogLine, "WorkerProc initialization failed") {
			t.Fatalf("source echo or teardown header outranked delegation wrapper: got=%+v", got)
		}
	})

	genuineControls := []struct {
		name string
		line string
	}{
		{"worker NCCL error mentioning NCCL_DEBUG for details",
			"(Worker pid=5055) ERROR 09-29 05:23:15 [v1/executor/multiproc_executor.py:944] RuntimeError: NCCL error: unhandled cuda error (run with NCCL_DEBUG=INFO for details)"},
		{"concrete error mentioning logs above for details",
			"(EngineCore pid=4662) torch.OutOfMemoryError: CUDA allocation failed. See logs above for details."},
		{"fatal line with lowercase except prose",
			"FATAL: every check passed except auth: token invalid"},
		{"fatal line with uppercase except prose",
			"FATAL: every check passed except OAuth: token invalid"},
		{"fatal line with exception-named except prose",
			"FATAL: every check passed except ConnectionError: connection refused"},
		{"go panic",
			"panic: corrupted allocation table"},
		{"structured JSON CUDA OOM",
			`{"level":"error","msg":"RuntimeError: CUDA out of memory"}`},
	}
	for _, tc := range genuineControls {
		t.Run(tc.name, func(t *testing.T) {
			got, selection := selectCrashLogLine([]string{tc.line}, false)
			if got != tc.line || selection != crashLineFatalPattern {
				t.Fatalf("genuine error was demoted: got [%s] %q, want fatal_pattern", selection, got)
			}
		})
	}
}

func TestCrashCauseOmittedSecretIsRedactedAndPreCapDNSSurvives(t *testing.T) {
	now := time.Now()
	pod := activeCrashLoopPod("api-0", "app", now)
	pod.Status.ContainerStatuses[0].State = corev1.ContainerState{
		Terminated: &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 2},
	}

	secret := "sk-abc123def456ghi789jkl012mno345pqr678stu901"
	var curBuf strings.Builder
	for i := 0; i < 35; i++ {
		fmt.Fprintf(&curBuf, "2026-09-29T05:00:%02dZ ERROR frame %d\n", i, i)
	}
	fmt.Fprintf(&curBuf, "2026-09-29T05:00:36Z FATAL dial tcp: lookup db.prod.svc.cluster.local: no such host (token=%s)\n", secret)
	for i := 0; i < 25; i++ {
		fmt.Fprintf(&curBuf, "2026-09-29T05:01:%02dZ ERROR cleanup %d\n", i, i)
	}

	curEntry := diagnoseLogEntry("api-0", "app", curBuf.String())
	prevEntry := diagnoseLogEntry("api-0", "app", "FATAL old previous error\n")

	got, _ := crashCauseForDiagnose([]*corev1.Pod{pod}, []podLogEntry{curEntry}, []podLogEntry{prevEntry}, now)
	if len(got) != 1 {
		t.Fatalf("got=%+v, want 1", got)
	}
	if got[0].LogSource != "current" || got[0].ExitCode != 2 || got[0].LineSelection != crashLineFatalPattern {
		t.Fatalf("wrong stream pairing: %+v", got[0])
	}
	if !strings.Contains(got[0].LogLine, "no such host") || strings.Contains(got[0].LogLine, secret) || !strings.Contains(got[0].LogLine, "[REDACTED]") {
		t.Fatalf("omitted secret-bearing line not preserved/redacted: %q", got[0].LogLine)
	}
	if !logEntriesContainDNSSymptoms([]podLogEntry{curEntry}) {
		t.Fatal("buried DNS failure was missed by logEntriesContainDNSSymptoms")
	}

	healthyCoreDNS := diagnoseLogEntry("coredns-0", "coredns", `[INFO] 10.0.0.1:53 - 1 "A IN nope.default.svc.cluster.local. udp" NXDOMAIN`)
	if logEntriesContainDNSSymptoms([]podLogEntry{healthyCoreDNS}) {
		t.Fatal("healthy CoreDNS INFO NXDOMAIN falsely triggered DNS symptoms")
	}

	// Explicit grep keeps literal matching-only semantics and does not populate
	// diagnostic crash-cause fields.
	grepEntry := podLogEntry{Pod: "api-0", Container: "app"}
	populatePodLogEntry(&grepEntry, curBuf.String(), "frame")
	if grepEntry.analyzed || grepEntry.crashLine != "" || grepEntry.crashLineSelection != "" {
		t.Fatalf("explicit grep must not populate crashLine, got analyzed=%v crash=%q (%s)", grepEntry.analyzed, grepEntry.crashLine, grepEntry.crashLineSelection)
	}

	// Oversized (>32 KiB) weak INFO DNS retry — or 40 distinct 900B INFO DNS retries —
	// must stay bounded so the aggregate 32 KiB capMultiPodLogBundles guard never drops subsequent ERRORs.
	hugeDNS := `{"level":"info","blob":"` + strings.Repeat("word ", 8000) + `","msg":"dial tcp: lookup db.default.svc: no such host"}` + "\nERROR config invalid\n"
	boundedEntry := diagnoseLogEntry("api-1", "app", hugeDNS)
	capped, stats := capMultiPodLogBundles([]podLogEntry{boundedEntry})
	if stats.Truncated || len(capped[0][0].Logs.Lines) < 2 || !strings.Contains(strings.Join(capped[0][0].Logs.Lines, "\n"), "ERROR config invalid") {
		t.Fatalf("oversized weak DNS line tripped aggregate cap and dropped ERROR: truncated=%v lines=%#v", stats.Truncated, capped[0][0].Logs.Lines)
	}

	var manyDNS strings.Builder
	pad900 := strings.Repeat("ctx ", 210)
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&manyDNS, "INFO retry %d %s dial tcp: lookup db-%d.default.svc: no such host\n", i, pad900, i)
	}
	manyDNS.WriteString("ERROR invalid model configuration\n")
	manyEntry := diagnoseLogEntry("api-2", "app", manyDNS.String())
	cappedMany, statsMany := capMultiPodLogBundles([]podLogEntry{manyEntry})
	if statsMany.Truncated || !strings.Contains(strings.Join(cappedMany[0][0].Logs.Lines, "\n"), "ERROR invalid model configuration") {
		t.Fatalf("40x900B weak INFO DNS retries filled 32 KiB cap and dropped ERROR: truncated=%v lines=%d", statsMany.Truncated, len(cappedMany[0][0].Logs.Lines))
	}

	// Ten replicas across BOTH current and previous bundles (20 streams) each
	// emitting 4x900B INFO DNS retries + an ERROR stay under the 32 KiB
	// aggregate cap so every replica's ERROR still reaches the caller.
	tenCur := make([]podLogEntry, 10)
	tenPrev := make([]podLogEntry, 10)
	for p := range tenCur {
		var sb strings.Builder
		for i := 0; i < 4; i++ {
			fmt.Fprintf(&sb, "INFO retry %d %s dial tcp: lookup db-%d-%d.default.svc: no such host\n", i, pad900, p, i)
		}
		fmt.Fprintf(&sb, "ERROR replica %d invalid model configuration\n", p)
		tenCur[p] = diagnoseLogEntry(fmt.Sprintf("api-%d", p), "app", sb.String())
		tenPrev[p] = diagnoseLogEntry(fmt.Sprintf("api-%d", p), "app", sb.String())
	}
	cappedTen, statsTen := capMultiPodLogBundles(tenCur, tenPrev)
	if statsTen.Truncated {
		t.Fatalf("10 replicas x 2 bundles with 4x900B weak DNS retries + ERROR tripped 32 KiB aggregate cap: %+v", statsTen)
	}
	for b := range cappedTen {
		for p, entry := range cappedTen[b] {
			if !strings.Contains(strings.Join(entry.Logs.Lines, "\n"), fmt.Sprintf("ERROR replica %d invalid model configuration", p)) {
				t.Fatalf("bundle %d replica %d lost its ERROR line: %#v", b, p, entry.Logs.Lines)
			}
		}
	}
}
