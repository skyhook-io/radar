package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	radarlogs "github.com/skyhook-io/radar/pkg/logs"
)

func setupCrashEvidenceTestServer(t *testing.T, logHandler http.HandlerFunc, pods ...*corev1.Pod) (*Server, *chi.Mux, *fake.Clientset) {
	t.Helper()
	fakeClient := fake.NewSimpleClientset()
	for _, p := range pods {
		if _, err := fakeClient.CoreV1().Pods(p.Namespace).Create(context.Background(), p, metav1.CreateOptions{}); err != nil {
			t.Fatalf("create fake pod: %v", err)
		}
	}
	useTestResourceCache(t, fakeClient)

	apiserver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/log") && logHandler != nil {
			logHandler(w, r)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(apiserver.Close)

	k8sClient, err := kubernetes.NewForConfig(&rest.Config{Host: apiserver.URL})
	if err != nil {
		t.Fatalf("build clientset: %v", err)
	}
	prevClient := k8s.SetTestClient(k8sClient)
	t.Cleanup(func() { k8s.SetTestClient(prevClient) })

	s := &Server{}
	router := chi.NewRouter()
	router.Get("/api/pods/{namespace}/{name}/crash-evidence", s.handlePodCrashEvidence)
	return s, router, fakeClient
}

func TestSelectCrashEvidenceTargets_EligibilityAndOrder(t *testing.T) {
	now := time.Now().UTC()
	recentFinish := metav1.NewTime(now.Add(-30 * time.Second))
	oldFinish := metav1.NewTime(now.Add(-20 * time.Minute))
	oldStart := metav1.NewTime(now.Add(-15 * time.Minute))
	alwaysPolicy := corev1.ContainerRestartPolicyAlways

	t.Run("CrashLoopBackOff picks previous and skips OOMKilled", func(t *testing.T) {
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "api-1", UID: "u1"},
			Spec: corev1.PodSpec{
				InitContainers: []corev1.Container{{Name: "init-fail"}},
				Containers:     []corev1.Container{{Name: "app"}, {Name: "oom"}},
			},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				InitContainerStatuses: []corev1.ContainerStatus{{
					Name:         "init-fail",
					RestartCount: 2,
					State:        corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
					LastTerminationState: corev1.ContainerState{
						Terminated: &corev1.ContainerStateTerminated{ExitCode: 2, Reason: "Error", FinishedAt: recentFinish},
					},
				}},
				ContainerStatuses: []corev1.ContainerStatus{
					{
						Name:         "app",
						RestartCount: 4,
						State:        corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
						LastTerminationState: corev1.ContainerState{
							Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error", FinishedAt: recentFinish},
						},
					},
					{
						Name:         "oom",
						RestartCount: 3,
						State:        corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
						LastTerminationState: corev1.ContainerState{
							Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "OOMKilled", FinishedAt: recentFinish},
						},
					},
				},
			},
		}
		targets, truncated := selectCrashEvidenceTargets(pod, now)
		if truncated {
			t.Fatalf("expected truncated=false")
		}
		if len(targets) != 2 {
			t.Fatalf("got %d targets, want 2: %#v", len(targets), targets)
		}
		if targets[0].container != "init-fail" || targets[0].logSource != crashEvidenceSourcePrevious || !targets[0].isInit {
			t.Fatalf("target[0] = %#v", targets[0])
		}
		if targets[1].container != "app" || targets[1].logSource != crashEvidenceSourcePrevious || targets[1].exitCode == nil || *targets[1].exitCode != 1 {
			t.Fatalf("target[1] = %#v", targets[1])
		}
	})

	t.Run("old OOMKilled followed by current non-OOM failure is NOT skipped", func(t *testing.T) {
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "api-2", UID: "u2"},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
			Status: corev1.PodStatus{
				Phase: corev1.PodFailed,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:         "app",
					RestartCount: 1,
					State: corev1.ContainerState{
						Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error", FinishedAt: recentFinish},
					},
					LastTerminationState: corev1.ContainerState{
						Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "OOMKilled", FinishedAt: oldFinish},
					},
				}},
			},
		}
		targets, _ := selectCrashEvidenceTargets(pod, now)
		if len(targets) != 1 || targets[0].logSource != crashEvidenceSourceCurrent || targets[0].exitCode == nil || *targets[0].exitCode != 1 {
			t.Fatalf("got %#v, want 1 current target with exit 1", targets)
		}
	})

	t.Run("failed Job with RestartCount 0 and SIGKILL native sidecar selects only main container", func(t *testing.T) {
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "batch", Name: "job-1", UID: "u3"},
			Spec: corev1.PodSpec{
				RestartPolicy: corev1.RestartPolicyNever,
				InitContainers: []corev1.Container{{
					Name:          "proxy",
					RestartPolicy: &alwaysPolicy,
				}},
				Containers: []corev1.Container{{Name: "worker"}},
			},
			Status: corev1.PodStatus{
				Phase: corev1.PodFailed,
				InitContainerStatuses: []corev1.ContainerStatus{{
					Name: "proxy",
					State: corev1.ContainerState{
						Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "Error", FinishedAt: recentFinish},
					},
				}},
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:         "worker",
					RestartCount: 0,
					State: corev1.ContainerState{
						Terminated: &corev1.ContainerStateTerminated{ExitCode: 2, Reason: "Error", FinishedAt: recentFinish},
					},
				}},
			},
		}
		targets, _ := selectCrashEvidenceTargets(pod, now)
		if len(targets) != 1 || targets[0].container != "worker" || targets[0].logSource != crashEvidenceSourceCurrent {
			t.Fatalf("got %#v, want only worker current target", targets)
		}
	})

	t.Run("deleting and Succeeded pods are skipped", func(t *testing.T) {
		delTime := metav1.NewTime(now)
		deleting := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "del", UID: "u4", DeletionTimestamp: &delTime},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:  "app",
					State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 143, Reason: "Error"}},
				}},
			},
		}
		if got, _ := selectCrashEvidenceTargets(deleting, now); len(got) != 0 {
			t.Fatalf("deleting pod produced targets: %#v", got)
		}
		succeeded := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "ok", UID: "u5"},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
			Status: corev1.PodStatus{
				Phase: corev1.PodSucceeded,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:         "app",
					RestartCount: 1,
					State:        corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0, Reason: "Completed"}},
					LastTerminationState: corev1.ContainerState{
						Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error", FinishedAt: recentFinish},
					},
				}},
			},
		}
		if got, _ := selectCrashEvidenceTargets(succeeded, now); len(got) != 0 {
			t.Fatalf("succeeded pod produced targets: %#v", got)
		}
	})

	t.Run("recovered container running >5m with 1 restart is skipped, while active exit-0 restart loop stays eligible", func(t *testing.T) {
		recovered := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "recovered", UID: "u6"},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:         "app",
					RestartCount: 1,
					Ready:        true,
					State:        corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: oldStart}},
					LastTerminationState: corev1.ContainerState{
						Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error", FinishedAt: oldFinish},
					},
				}},
			},
		}
		if got, _ := selectCrashEvidenceTargets(recovered, now); len(got) != 0 {
			t.Fatalf("recovered pod produced targets: %#v", got)
		}

		// Active exit-0 restart loop (e.g., liveness kill with graceful exit 0)
		// caught in Running state with 4 restarts inside the 30m hysteresis window.
		exitZeroLoop := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "exit0", UID: "u7"},
			Spec:       corev1.PodSpec{RestartPolicy: corev1.RestartPolicyAlways, Containers: []corev1.Container{{Name: "app"}}},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:         "app",
					RestartCount: 4,
					Ready:        true,
					State:        corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(now.Add(-8 * time.Minute))}},
					LastTerminationState: corev1.ContainerState{
						Terminated: &corev1.ContainerStateTerminated{
							ExitCode:   0,
							Reason:     "Completed",
							StartedAt:  metav1.NewTime(now.Add(-12 * time.Minute)),
							FinishedAt: metav1.NewTime(now.Add(-8*time.Minute - 5*time.Second)),
						},
					},
				}},
			},
		}
		got, _ := selectCrashEvidenceTargets(exitZeroLoop, now)
		if len(got) != 1 || got[0].logSource != crashEvidenceSourcePrevious || got[0].exitCode == nil || *got[0].exitCode != 0 {
			t.Fatalf("exit-0 restart loop got %#v, want 1 previous target with exitCode=0", got)
		}
	})

	t.Run("more than 4 failing containers capped in init-then-main spec order", func(t *testing.T) {
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "many", UID: "u8"},
			Spec: corev1.PodSpec{
				InitContainers: []corev1.Container{{Name: "init-a"}},
				Containers:     []corev1.Container{{Name: "c1"}, {Name: "c2"}, {Name: "c3"}, {Name: "c4"}},
			},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				InitContainerStatuses: []corev1.ContainerStatus{{
					Name: "init-a", RestartCount: 2,
					State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
					LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, FinishedAt: recentFinish}},
				}},
				ContainerStatuses: []corev1.ContainerStatus{
					{Name: "c1", RestartCount: 2, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}, LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, FinishedAt: recentFinish}}},
					{Name: "c2", RestartCount: 2, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}, LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, FinishedAt: recentFinish}}},
					{Name: "c3", RestartCount: 2, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}, LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, FinishedAt: recentFinish}}},
					{Name: "c4", RestartCount: 2, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}, LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, FinishedAt: recentFinish}}},
				},
			},
		}
		targets, truncated := selectCrashEvidenceTargets(pod, now)
		if !truncated || len(targets) != 4 {
			t.Fatalf("got len=%d truncated=%v, want 4/true", len(targets), truncated)
		}
		want := []string{"init-a", "c1", "c2", "c3"}
		for i, name := range want {
			if targets[i].container != name {
				t.Fatalf("target[%d]=%q, want %q", i, targets[i].container, name)
			}
		}
	})
}

func TestReadCrashLogStreamBounded_PreservesMultilineContextAndRejectsOverflow(t *testing.T) {
	// A >256 KiB Kubernetes Secret manifest within the 1 MiB cap must NOT be
	// head-clipped before Stage 0 redaction, so `kind: Secret` remains visible
	// when redacting a trailing `stringData` entry.
	var sb strings.Builder
	sb.WriteString("apiVersion: v1\nkind: Secret\nmetadata:\n  name: app-creds\nstringData:\n")
	pad := strings.Repeat("x", 1024)
	for i := 0; i < 300; i++ {
		fmt.Fprintf(&sb, "  pad_%03d: %s\n", i, pad)
	}
	sb.WriteString("  db_note: plain-value-only-secret-by-manifest\n")
	sb.WriteString("FATAL: failed applying manifest db_note\n")
	raw := sb.String()
	if int64(len(raw)) <= 256*1024 || int64(len(raw)) >= crashEvidenceMaxStreamBytes {
		t.Fatalf("unexpected fixture size %d", len(raw))
	}

	got, overflowed, err := readCrashLogStreamBounded(strings.NewReader(raw), crashEvidenceMaxStreamBytes)
	if err != nil || overflowed {
		t.Fatalf("readCrashLogStreamBounded err=%v overflowed=%v", err, overflowed)
	}
	if len(got) != len(raw) {
		t.Fatalf("len(got)=%d, want %d (must preserve full <=1MiB stream for multiline redaction)", len(got), len(raw))
	}
	// Verify multiline Secret redaction keeps the innocuously named tail value hidden.
	secretTail := "apiVersion: v1\nkind: Secret\nmetadata:\n  name: app-creds\nstringData:\n" +
		strings.Repeat("  pad: "+strings.Repeat("x", 1000)+"\n", 280) +
		"  custom_note: supersecretplaintext123\n"
	status, line, _ := analyzeCrashLogBytes([]byte(secretTail))
	if status == crashEvidenceStatusOK && strings.Contains(line, "supersecretplaintext123") {
		t.Fatalf("multiline Secret tail leaked unredacted value: %q", line)
	}

	// Stream exceeding maxStreamBytes must return overflowed=true instead of
	// returning a misleading prefix.
	oversized := strings.Repeat("INFO noisy line\n", 80_000) // ~1.28 MiB
	_, overflowed, err = readCrashLogStreamBounded(strings.NewReader(oversized), crashEvidenceMaxStreamBytes)
	if err != nil || !overflowed {
		t.Fatalf("oversized stream: err=%v overflowed=%v, want overflowed=true", err, overflowed)
	}
}

func TestAnalyzeCrashLogBytes_StripsANSIBeforeRedactionAndHandlesEmpty(t *testing.T) {
	// Credential wrapped in ANSI color codes must be redacted, not exposed after stripping.
	coloredSecret := "\x1b[31mFATAL: auth failed with Bearer \x1b[1msuper-secret-token-1234567890\x1b[0m\n"
	status, line, sel := analyzeCrashLogBytes([]byte(coloredSecret))
	if status != crashEvidenceStatusOK || sel != radarlogs.CrashLineFatalPattern {
		t.Fatalf("status=%q sel=%q line=%q", status, sel, line)
	}
	if strings.Contains(line, "\x1b") {
		t.Fatalf("ANSI escape leaked into logLine: %q", line)
	}
	if strings.Contains(line, "super-secret-token-1234567890") {
		t.Fatalf("credential was not redacted: %q", line)
	}

	// ANSI-only output (including private-mode cursor hide ESC[?25l) yields empty.
	status, line, sel = analyzeCrashLogBytes([]byte("\x1b[?25l\x1b[31m   \x1b[0m\r\n"))
	if status != crashEvidenceStatusEmpty || line != "" || sel != "" {
		t.Fatalf("ANSI-only log: status=%q line=%q sel=%q, want empty", status, line, sel)
	}

	// Warning-only output yields last_matched_line (never fatal_pattern).
	status, line, sel = analyzeCrashLogBytes([]byte("INFO boot\nWARN retrying upstream connection\n"))
	if status != crashEvidenceStatusOK || sel != radarlogs.CrashLineLastMatchedLine || !strings.Contains(line, "retrying upstream") {
		t.Fatalf("warning-only log: status=%q sel=%q line=%q", status, sel, line)
	}

	// Carriage-return normalized BEFORE redaction (cannot reassemble split secrets)
	// and OSC 8 hyperlinks stripped cleanly.
	crSecret := "FATAL: auth failed Bearer tok\ren-1234567890abcdef\r\n"
	status, line, sel = analyzeCrashLogBytes([]byte(crSecret))
	if status != crashEvidenceStatusOK || strings.Contains(line, "\r") || strings.Contains(line, "token-1234567890abcdef") {
		t.Fatalf("CR normalization failed: status=%q sel=%q line=%q", status, sel, line)
	}
	oscLine := "\x1b]8;;https://docs.example.com\x07FATAL: connection refused\x1b]8;;\x07\n"
	status, line, sel = analyzeCrashLogBytes([]byte(oscLine))
	if status != crashEvidenceStatusOK || strings.Contains(line, "\x1b") || line != "FATAL: connection refused" {
		t.Fatalf("OSC stripping failed: status=%q sel=%q line=%q", status, sel, line)
	}

	// Colon-delimited truecolor CSI and non-CSI ESC(B) sequences between
	// "Bearer " and a token must be stripped before redaction, and an unclosed
	// OSC on an earlier line must not swallow the crash line below it.
	evasiveSecret := "\x1b]8;;unclosed\n\x1b[38:2::255:0:0mFATAL: auth failed Bearer \x1b(Bsecret-token-abcdef123456\x1b[0m\n\x1b]8;;\x07"
	status, line, sel = analyzeCrashLogBytes([]byte(evasiveSecret))
	if status != crashEvidenceStatusOK || sel != radarlogs.CrashLineFatalPattern {
		t.Fatalf("evasive ANSI secret: status=%q sel=%q line=%q", status, sel, line)
	}
	if strings.Contains(line, "\x1b") || strings.Contains(line, "38:2") || strings.Contains(line, "(B") {
		t.Fatalf("ANSI escape leaked into logLine: %q", line)
	}
	if strings.Contains(line, "secret-token-abcdef123456") {
		t.Fatalf("credential split by colon-CSI / ESC(B) was not redacted: %q", line)
	}
}

func TestHandlePodCrashEvidence_EndToEndAndValidation(t *testing.T) {
	now := time.Now().UTC()
	recentFinish := metav1.NewTime(now.Add(-20 * time.Second))

	crashPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "vllm-0", UID: "uid-1"},
		Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{{Name: "fetch"}},
			Containers:     []corev1.Container{{Name: "vllm"}},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			InitContainerStatuses: []corev1.ContainerStatus{{
				Name:  "fetch",
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0, Reason: "Completed"}},
			}},
			ContainerStatuses: []corev1.ContainerStatus{{
				Name:         "vllm",
				RestartCount: 5,
				State:        corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
				LastTerminationState: corev1.ContainerState{
					Terminated: &corev1.ContainerStateTerminated{
						ExitCode:    1,
						Reason:      "Error",
						ContainerID: "containerd://old-run-5",
						FinishedAt:  recentFinish,
					},
				},
			}},
		},
	}

	var calls atomic.Int32
	_, router, _ := setupCrashEvidenceTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Query().Get("previous") != "true" || r.URL.Query().Get("container") != "vllm" {
			t.Errorf("unexpected log query: %s", r.URL.RawQuery)
		}
		if r.URL.Query().Get("limitBytes") != "" {
			t.Errorf("must not send limitBytes with tailLines, got %s", r.URL.RawQuery)
		}
		_, _ = w.Write([]byte("INFO engine starting\nTraceback (most recent call last):\nRuntimeError: NCCL error: unhandled cuda error\nEngineCore failed to start\n"))
	}, crashPod)

	req := httptest.NewRequest(http.MethodGet, "/api/pods/prod/vllm-0/crash-evidence", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control=%q, want no-store", got)
	}
	var resp PodCrashEvidenceResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.PodName != "vllm-0" || resp.Namespace != "prod" || resp.PodUID != "uid-1" {
		t.Fatalf("unexpected identity: %#v", resp)
	}
	if strings.Join(resp.Containers, ",") != "fetch,vllm" || strings.Join(resp.InitContainers, ",") != "fetch" {
		t.Fatalf("unexpected containers=%v init=%v", resp.Containers, resp.InitContainers)
	}
	if len(resp.Evidence) != 1 {
		t.Fatalf("evidence len=%d, want 1: %#v", len(resp.Evidence), resp.Evidence)
	}
	ev := resp.Evidence[0]
	if ev.Container != "vllm" || ev.LogSource != crashEvidenceSourcePrevious || ev.Status != crashEvidenceStatusOK || ev.RestartCount != 5 || ev.FinishedAt == "" {
		t.Fatalf("unexpected entry: %#v", ev)
	}
	if ev.LogLineSelection != radarlogs.CrashLineFatalPattern || !strings.Contains(ev.LogLine, "RuntimeError: NCCL error") {
		t.Fatalf("unexpected line/selection: %q (%s)", ev.LogLine, ev.LogLineSelection)
	}
	if calls.Load() != 1 {
		t.Fatalf("kubelet calls=%d, want 1", calls.Load())
	}
}

func TestHandlePodCrashEvidence_RejectsSameUIDRestartAndPodReplacement(t *testing.T) {
	now := time.Now().UTC()
	recentFinish := metav1.NewTime(now.Add(-20 * time.Second))

	makePod := func(uid types.UID, restarts int32, cid string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "api-0", UID: uid},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:         "app",
					RestartCount: restarts,
					State:        corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
					LastTerminationState: corev1.ContainerState{
						Terminated: &corev1.ContainerStateTerminated{
							ExitCode:    1,
							Reason:      "Error",
							ContainerID: cid,
							FinishedAt:  recentFinish,
						},
					},
				}},
			},
		}
	}

	t.Run("Waiting(N) to Running(N+1) with identical lastState preserves previous-run evidence", func(t *testing.T) {
		var fakeClient *fake.Clientset
		_, router, fc := setupCrashEvidenceTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			// Kubelet starts attempt 6 (RestartCount increments 5 -> 6) while
			// LastTerminationState still points to run-5's crash.
			updated := makePod("uid-same", 6, "containerd://run-5")
			updated.Status.ContainerStatuses[0].State = corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
			_, _ = fakeClient.CoreV1().Pods("prod").UpdateStatus(context.Background(), updated, metav1.UpdateOptions{})
			deadline := time.Now().Add(time.Second)
			for time.Now().Before(deadline) {
				if p := cachedPod(context.Background(), "prod", "api-0"); p != nil && len(p.Status.ContainerStatuses) > 0 && p.Status.ContainerStatuses[0].RestartCount == 6 {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			_, _ = w.Write([]byte("RuntimeError: from run 5\n"))
		}, makePod("uid-same", 5, "containerd://run-5"))
		fakeClient = fc

		req := httptest.NewRequest(http.MethodGet, "/api/pods/prod/api-0/crash-evidence", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var resp PodCrashEvidenceResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(resp.Evidence) != 1 || resp.Evidence[0].Status != crashEvidenceStatusOK || !strings.Contains(resp.Evidence[0].LogLine, "from run 5") {
			t.Fatalf("expected OK evidence when restartCount increments while lastState is unchanged, got %#v", resp.Evidence)
		}
	})

	t.Run("Terminated(N) to Waiting(N) mid-read promotes logSource to previous instead of dropping", func(t *testing.T) {
		termPod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "api-0", UID: "uid-term"},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:         "app",
					RestartCount: 4,
					State: corev1.ContainerState{
						Terminated: &corev1.ContainerStateTerminated{
							ExitCode:    1,
							Reason:      "Error",
							ContainerID: "containerd://run-4",
							FinishedAt:  recentFinish,
						},
					},
				}},
			},
		}
		var fakeClient *fake.Clientset
		_, router, fc := setupCrashEvidenceTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			updated := makePod("uid-term", 4, "containerd://run-4")
			_, _ = fakeClient.CoreV1().Pods("prod").UpdateStatus(context.Background(), updated, metav1.UpdateOptions{})
			deadline := time.Now().Add(time.Second)
			for time.Now().Before(deadline) {
				if p := cachedPod(context.Background(), "prod", "api-0"); p != nil && len(p.Status.ContainerStatuses) > 0 && p.Status.ContainerStatuses[0].State.Waiting != nil {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			_, _ = w.Write([]byte("RuntimeError: from terminated run 4\n"))
		}, termPod)
		fakeClient = fc

		req := httptest.NewRequest(http.MethodGet, "/api/pods/prod/api-0/crash-evidence", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		var resp PodCrashEvidenceResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(resp.Evidence) != 1 || resp.Evidence[0].Status != crashEvidenceStatusOK || resp.Evidence[0].LogSource != crashEvidenceSourcePrevious {
			t.Fatalf("expected OK with promoted logSource=previous, got %#v", resp.Evidence)
		}
	})

	t.Run("unidentified empty termination record enforces restartCount fallback", func(t *testing.T) {
		cs := corev1.ContainerStatus{
			Name:                 "app",
			RestartCount:         6,
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1}},
		}
		want := crashRunIdentity{
			restartCount: 5,
			term:         crashTermIdentity{present: true},
		}
		if _, ok := validateCrashRunIdentity(cs, crashEvidenceSourcePrevious, want); ok {
			t.Fatalf("unidentified termination record must not match across restartCount change")
		}
	})

	t.Run("same-UID container restart during read yields unavailable", func(t *testing.T) {
		var fakeClient *fake.Clientset
		_, router, fc := setupCrashEvidenceTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			// Simulate the container restarting while kubelet streams the log.
			updated := makePod("uid-same", 6, "containerd://run-6")
			_, _ = fakeClient.CoreV1().Pods("prod").UpdateStatus(context.Background(), updated, metav1.UpdateOptions{})
			// Wait briefly for the fake informer watch to observe the update.
			deadline := time.Now().Add(time.Second)
			for time.Now().Before(deadline) {
				if p := cachedPod(context.Background(), "prod", "api-0"); p != nil && len(p.Status.ContainerStatuses) > 0 && p.Status.ContainerStatuses[0].RestartCount == 6 {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			_, _ = w.Write([]byte("RuntimeError: from restart 6\n"))
		}, makePod("uid-same", 5, "containerd://run-5"))
		fakeClient = fc

		req := httptest.NewRequest(http.MethodGet, "/api/pods/prod/api-0/crash-evidence", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var resp PodCrashEvidenceResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(resp.Evidence) != 1 || resp.Evidence[0].Status != crashEvidenceStatusUnavailable || resp.Evidence[0].LogLine != "" {
			t.Fatalf("expected unavailable with cleared logLine on mid-read restart, got %#v", resp.Evidence)
		}
	})

	t.Run("pod deleted mid-read yields unavailable", func(t *testing.T) {
		var fakeClient *fake.Clientset
		_, router, fc := setupCrashEvidenceTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			_ = fakeClient.CoreV1().Pods("prod").Delete(context.Background(), "api-0", metav1.DeleteOptions{})
			deadline := time.Now().Add(time.Second)
			for time.Now().Before(deadline) {
				if cachedPod(context.Background(), "prod", "api-0") == nil {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			_, _ = w.Write([]byte("RuntimeError: boom\n"))
		}, makePod("uid-del", 2, "containerd://run-2"))
		fakeClient = fc

		req := httptest.NewRequest(http.MethodGet, "/api/pods/prod/api-0/crash-evidence", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		var resp PodCrashEvidenceResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(resp.Evidence) != 1 || resp.Evidence[0].Status != crashEvidenceStatusUnavailable || resp.Evidence[0].LogLine != "" {
			t.Fatalf("expected unavailable on mid-read pod deletion, got %#v", resp.Evidence)
		}
	})

	t.Run("too_large is also invalidated to unavailable on mid-read pod restart", func(t *testing.T) {
		var fakeClient *fake.Clientset
		_, router, fc := setupCrashEvidenceTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			updated := makePod("uid-large", 3, "containerd://run-3")
			_, _ = fakeClient.CoreV1().Pods("prod").UpdateStatus(context.Background(), updated, metav1.UpdateOptions{})
			deadline := time.Now().Add(time.Second)
			for time.Now().Before(deadline) {
				if p := cachedPod(context.Background(), "prod", "api-0"); p != nil && len(p.Status.ContainerStatuses) > 0 && p.Status.ContainerStatuses[0].RestartCount == 3 {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			_, _ = w.Write([]byte(strings.Repeat("INFO huge line\n", 80_000)))
		}, makePod("uid-large", 2, "containerd://run-2"))
		fakeClient = fc

		req := httptest.NewRequest(http.MethodGet, "/api/pods/prod/api-0/crash-evidence", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		var resp PodCrashEvidenceResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(resp.Evidence) != 1 || resp.Evidence[0].Status != crashEvidenceStatusUnavailable {
			t.Fatalf("expected too_large to downgrade to unavailable on mid-read restart, got %#v", resp.Evidence)
		}
	})
}

func TestHandlePodCrashEvidence_RBACAndErrorStatuses(t *testing.T) {
	now := time.Now().UTC()
	recentFinish := metav1.NewTime(now.Add(-20 * time.Second))
	crashPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "secret-ns", Name: "api-0", UID: "uid-rbac"},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{{
				Name:         "app",
				RestartCount: 2,
				State:        corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
				LastTerminationState: corev1.ContainerState{
					Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error", FinishedAt: recentFinish},
				},
			}},
		},
	}

	t.Run("apiserver 403 on pods/log propagates HTTP 403", func(t *testing.T) {
		_, router, _ := setupCrashEvidenceTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"pods \"api-0\" is forbidden","reason":"Forbidden","code":403}`))
		}, crashPod)

		req := httptest.NewRequest(http.MethodGet, "/api/pods/secret-ns/api-0/crash-evidence", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status=%d, want 403: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("authenticated user without namespace access gets 403 before kubelet read", func(t *testing.T) {
		var calls atomic.Int32
		s, router, _ := setupCrashEvidenceTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			_, _ = w.Write([]byte("RuntimeError: should never be read\n"))
		}, crashPod)
		s.authConfig = auth.Config{Mode: "proxy"}
		s.permCache = auth.NewPermissionCache()
		s.permCache.Set("alice", nil, &auth.UserPermissions{AllowedNamespaces: []string{"other-ns"}})

		req := httptest.NewRequest(http.MethodGet, "/api/pods/secret-ns/api-0/crash-evidence", nil)
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "alice"}))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status=%d, want 403: %s", rec.Code, rec.Body.String())
		}
		if calls.Load() != 0 {
			t.Fatalf("kubelet read ran despite namespace denial")
		}
	})

	t.Run("no previous terminated container returns unavailable", func(t *testing.T) {
		_, router, _ := setupCrashEvidenceTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"previous terminated container \"app\" in pod \"api-0\" not found","reason":"BadRequest","code":400}`))
		}, crashPod)

		req := httptest.NewRequest(http.MethodGet, "/api/pods/secret-ns/api-0/crash-evidence", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var resp PodCrashEvidenceResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(resp.Evidence) != 1 || resp.Evidence[0].Status != crashEvidenceStatusUnavailable || resp.Evidence[0].LogSource != crashEvidenceSourcePrevious {
			t.Fatalf("got %#v, want unavailable with logSource=previous", resp.Evidence)
		}
	})

	t.Run("oversized log returns too_large with logSource preserved", func(t *testing.T) {
		_, router, _ := setupCrashEvidenceTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(strings.Repeat("INFO huge line\n", 80_000)))
		}, crashPod)

		req := httptest.NewRequest(http.MethodGet, "/api/pods/secret-ns/api-0/crash-evidence", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var resp PodCrashEvidenceResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(resp.Evidence) != 1 || resp.Evidence[0].Status != crashEvidenceStatusTooLarge || resp.Evidence[0].LogSource != crashEvidenceSourcePrevious {
			t.Fatalf("got %#v, want too_large with logSource=previous", resp.Evidence)
		}
	})

	t.Run("apiserver 401 on pods/log maps to HTTP 403 preserving error message", func(t *testing.T) {
		_, router, _ := setupCrashEvidenceTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"Unauthorized","reason":"Unauthorized","code":401}`))
		}, crashPod)

		req := httptest.NewRequest(http.MethodGet, "/api/pods/secret-ns/api-0/crash-evidence", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status=%d, want 403: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("apiserver 404 on deleted pod propagates HTTP 404 instead of 503", func(t *testing.T) {
		_, router, _ := setupCrashEvidenceTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"pods \"api-0\" not found","reason":"NotFound","details":{"name":"api-0","kind":"pods"},"code":404}`))
		}, crashPod)

		req := httptest.NewRequest(http.MethodGet, "/api/pods/secret-ns/api-0/crash-evidence", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status=%d, want 404: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("apiserver 404 for missing node returns unavailable instead of hiding the pod with 404", func(t *testing.T) {
		_, router, _ := setupCrashEvidenceTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"nodes \"spot-1\" not found","reason":"NotFound","details":{"name":"spot-1","kind":"nodes"},"code":404}`))
		}, crashPod)

		req := httptest.NewRequest(http.MethodGet, "/api/pods/secret-ns/api-0/crash-evidence", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d, want 200 unavailable: %s", rec.Code, rec.Body.String())
		}
		var resp PodCrashEvidenceResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(resp.Evidence) != 1 || resp.Evidence[0].Status != crashEvidenceStatusUnavailable {
			t.Fatalf("got %#v, want unavailable", resp.Evidence)
		}
	})

	t.Run("indeterminate auth check returns HTTP 503 instead of 403", func(t *testing.T) {
		s, router, _ := setupCrashEvidenceTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			t.Errorf("kubelet read should not run when auth check is indeterminate")
		}, crashPod)
		s.authConfig = auth.Config{Mode: "proxy"}
		s.permCache = nil

		req := httptest.NewRequest(http.MethodGet, "/api/pods/secret-ns/api-0/crash-evidence", nil)
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "alice"}))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status=%d, want 503: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("all-targets kubelet 500 returns HTTP 500 and kubelet 503 returns HTTP 503", func(t *testing.T) {
		_, router500, _ := setupCrashEvidenceTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`internal error`))
		}, crashPod)

		req := httptest.NewRequest(http.MethodGet, "/api/pods/secret-ns/api-0/crash-evidence", nil)
		rec := httptest.NewRecorder()
		router500.ServeHTTP(rec, req)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status=%d, want 500: %s", rec.Code, rec.Body.String())
		}

		_, router503, _ := setupCrashEvidenceTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"kubelet unavailable","reason":"ServiceUnavailable","code":503}`))
		}, crashPod)

		req = httptest.NewRequest(http.MethodGet, "/api/pods/secret-ns/api-0/crash-evidence", nil)
		rec = httptest.NewRecorder()
		router503.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status=%d, want 503: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("healthy pod returns empty evidence array with zero kubelet calls", func(t *testing.T) {
		healthy := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "ok-0", UID: "uid-ok"},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:  "app",
					Ready: true,
					State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(now.Add(-time.Hour))}},
				}},
			},
		}
		var calls atomic.Int32
		_, router, _ := setupCrashEvidenceTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
		}, healthy)

		req := httptest.NewRequest(http.MethodGet, "/api/pods/prod/ok-0/crash-evidence", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), `"evidence":[]`) {
			t.Fatalf("expected non-null empty evidence array, got %s", rec.Body.String())
		}
		if calls.Load() != 0 {
			t.Fatalf("kubelet calls=%d, want 0", calls.Load())
		}
	})
}
