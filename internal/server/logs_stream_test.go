package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/podlogs"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TestPodLogsStream_FlushesConnectedBeforeFollow asserts the pod-log SSE
// contract: the handler must flush its 200 + SSE headers + `connected` frame
// to the client before it opens the blocking follow log stream against the
// apiserver. Behind a buffering OIDC/ALB proxy a follow stream that stalls
// (accepts the connection but never sends headers) otherwise leaves the
// browser EventSource pending with 0 bytes, because nothing was flushed first.
//
// The fake apiserver emulates that stall: it accepts the GetLogs
// (`.../log?follow=true`) request and blocks without ever writing response
// headers. The client must still receive the 200 status line and the
// `connected` SSE frame promptly, even though the follow body never flows.
func TestPodLogsStream_FlushesConnectedBeforeFollow(t *testing.T) {
	// Fake apiserver: block the follow-log request without sending any bytes,
	// mimicking a stalled/proxy-buffered upstream stream.
	apiserver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/log") {
			// Accept the connection but never respond: hang until the client
			// disconnects (request context cancelled), so the goroutine exits.
			<-r.Context().Done()
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer apiserver.Close()

	client, err := kubernetes.NewForConfig(&rest.Config{Host: apiserver.URL})
	if err != nil {
		t.Fatalf("build clientset: %v", err)
	}
	prev := k8s.SetTestClient(client)
	t.Cleanup(func() { k8s.SetTestClient(prev) })

	s := &Server{}
	router := chi.NewRouter()
	router.Get("/api/pods/{namespace}/{name}/logs/stream", s.handlePodLogsStream)
	srv := httptest.NewServer(router)
	defer srv.Close()

	type result struct {
		status int
		body   string
		err    error
	}
	// Cancel any in-flight request on teardown so the blocked follow stream and
	// its connections unwind instead of leaking past the test.
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	resCh := make(chan result, 1)
	go func() {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/pods/prod/web/logs/stream?container=app", nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			resCh <- result{err: err}
			return
		}
		defer resp.Body.Close()
		// Read the first flushed chunk (headers arrive with it). The follow
		// body never flows, so read just enough to see the connected frame.
		buf := make([]byte, 512)
		n, _ := resp.Body.Read(buf)
		resCh <- result{status: resp.StatusCode, body: string(buf[:n])}
	}()

	select {
	case res := <-resCh:
		if res.err != nil {
			t.Fatalf("request failed: %v", res.err)
		}
		if res.status != http.StatusOK {
			t.Fatalf("status = %d, want 200 before the follow stream flows", res.status)
		}
		if !strings.Contains(res.body, "event: connected") {
			t.Fatalf("expected `connected` SSE frame before the blocking follow stream, got: %q", res.body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out: no 200 / connected frame arrived before deadline — pod-log EventSource pends indefinitely")
	}
}

func TestPodLogStreamEmitsFinalLineBeforeEnd(t *testing.T) {
	client := logAPIServer(t, http.StatusOK, "", "2026-10-13T10:00:00Z hi")
	previous := k8s.SetTestClient(client)
	defer k8s.SetTestClient(previous)
	stream := readSSEFor(t, "/api/pods/default/nginx-abc-xyz/logs/stream?container=nginx", 5*time.Second)
	if strings.Count(stream, `"content":"hi"`) != 1 || !strings.Contains(stream, `"timestamp":"2026-10-13T10:00:00Z"`) {
		t.Fatalf("final line lost: %s", stream)
	}
	if strings.Index(stream, "event: log") > strings.Index(stream, "event: end") {
		t.Fatalf("stream ended before final line: %s", stream)
	}
}

func TestWorkloadLogReaderEmitsFinalLine(t *testing.T) {
	client := logAPIServer(t, http.StatusOK, "", "2026-10-13T10:00:00Z hi")
	entries := make(chan podlogs.Entry, 2)
	if _, err := streamPodLogs(context.Background(), client, "default", "p", corev1.PodLogOptions{Container: "app", Timestamps: true, Follow: true}, 1, entries, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case entry := <-entries:
		if entry.Content != "hi" || entry.Timestamp != "2026-10-13T10:00:00Z" {
			t.Fatalf("entry=%+v", entry)
		}
	default:
		t.Fatal("unterminated final line lost")
	}
	if len(entries) != 0 {
		t.Fatal("final line duplicated")
	}
}

// A following stream must not outlive the connection it started on: after a
// switch it would show the next cluster's pod of the same name. It ends with a
// notice saying why and a clean end, so the browser neither shows a failure
// nor reconnects.
func TestPodLogStreamEndsWhenItsConnectionRetires(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	apiserver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/log") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("2026-10-13T10:00:00Z before the switch\n"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer apiserver.Close()
	client, err := kubernetes.NewForConfig(&rest.Config{Host: apiserver.URL})
	if err != nil {
		t.Fatal(err)
	}
	prev := k8s.SetTestClient(client)
	t.Cleanup(func() { k8s.SetTestClient(prev) })
	if _, ok := k8s.ServingAdmission(); !ok {
		t.Fatal("test fixture has no serving connection")
	}

	router := chi.NewRouter()
	router.Get("/api/pods/{namespace}/{name}/logs/stream", (&Server{}).handlePodLogsStream)
	srv := httptest.NewServer(router)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/pods/prod/web/logs/stream?container=app", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	var body strings.Builder
	buf := make([]byte, 4096)
	retired := false
	for {
		n, err := resp.Body.Read(buf)
		body.Write(buf[:n])
		if !retired && strings.Contains(body.String(), "before the switch") {
			k8s.RetireServingConnection()
			retired = true
		}
		if err != nil {
			break
		}
	}
	got := body.String()
	if !retired {
		t.Fatalf("stream never delivered the first line: %s", got)
	}
	if !strings.Contains(got, `"notice_code":"connection_closed"`) || !strings.Contains(got, `"reason":"connection_closed"`) {
		t.Fatalf("stream did not say it ended with its connection: %s", got)
	}
	if strings.Contains(got, "event: error") {
		t.Fatalf("a retired connection is not a stream failure: %s", got)
	}
	if strings.Index(got, "event: notice") > strings.Index(got, "event: end") {
		t.Fatalf("notice must come before the end: %s", got)
	}
}

// With no admitted connection to watch (a switch or credential recovery in
// progress), a stream would follow whatever client it got with nothing to end
// it, so it is refused.
func TestPodLogStreamRefusedWithoutAnAdmittedConnection(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	client := logAPIServer(t, http.StatusOK, "", "2026-10-13T10:00:00Z must not stream")
	prev := k8s.SetTestClient(client)
	t.Cleanup(func() { k8s.SetTestClient(prev) })
	k8s.RetireServingConnection()

	router := chi.NewRouter()
	router.Get("/api/pods/{namespace}/{name}/logs/stream", (&Server{}).handlePodLogsStream)
	srv := httptest.NewServer(router)
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/pods/prod/web/logs/stream?container=app")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf := make([]byte, 4096)
	n, _ := resp.Body.Read(buf)
	got := string(buf[:n])
	if strings.Contains(got, "must not stream") || !strings.Contains(got, "cluster connection is changing") {
		t.Fatalf("stream ran without a connection to watch: %s", got)
	}
}

// The retirement decides the stream's last answer even when an upstream end
// arrives before the watcher has cancelled anything.
func TestLogFollowReadsRetirementDirectly(t *testing.T) {
	done := make(chan struct{})
	f := &logFollow{done: done}
	rec := httptest.NewRecorder()
	if f.endIfRetired(rec, rec) {
		t.Fatal("ended a stream whose connection still serves")
	}
	close(done)
	if !f.endIfRetired(rec, rec) || !strings.Contains(rec.Body.String(), `"reason":"connection_closed"`) {
		t.Fatalf("retirement not reported: %s", rec.Body.String())
	}
}

func TestPodLogsStream_EndEventIncludesHasPreviousRunWhenRestarted(t *testing.T) {
	for _, tc := range []struct {
		name           string
		podName        string
		restarts       int32
		wantHasPrevRun bool
	}{
		{name: "restarted container", podName: "restarted-web", restarts: 2, wantHasPrevRun: true},
		{name: "fresh container", podName: "fresh-web", restarts: 0, wantHasPrevRun: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Namespace: "rad909", Name: tc.podName},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
				Status: corev1.PodStatus{
					ContainerStatuses: []corev1.ContainerStatus{{
						Name:         "app",
						RestartCount: tc.restarts,
					}},
				},
			}
			seedCNPGPods(t, pod)
			client := logAPIServer(t, http.StatusOK, "", "")
			prev := k8s.SetTestClient(client)
			t.Cleanup(func() { k8s.SetTestClient(prev) })

			got := readSSEFor(t, "/api/pods/rad909/"+tc.podName+"/logs/stream?container=app", 5*time.Second)
			if !strings.Contains(got, "event: end") {
				t.Fatalf("expected end event, got: %s", got)
			}
			hasFlag := strings.Contains(got, `"hasPreviousRun":true`)
			if hasFlag != tc.wantHasPrevRun {
				t.Fatalf("hasPreviousRun=%v, want %v (body=%s)", hasFlag, tc.wantHasPrevRun, got)
			}
		})
	}

	t.Run("pod recreated with different UID omits hasPreviousRun", func(t *testing.T) {
		original := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "rad909", Name: "recreated-web", UID: "uid-old"},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
			Status:     corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "app", RestartCount: 0}}},
		}
		seedCNPGPods(t, original)

		unblock := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			// Replace the cached pod with a new incarnation (different UID, RestartCount > 0) before EOF.
			_ = testFakeClient.CoreV1().Pods("rad909").Delete(context.Background(), "recreated-web", metav1.DeleteOptions{})
			replacement := original.DeepCopy()
			replacement.UID = "uid-new"
			replacement.Status.ContainerStatuses[0].RestartCount = 3
			_, _ = testFakeClient.CoreV1().Pods("rad909").Create(context.Background(), replacement, metav1.CreateOptions{})
			lister := k8s.GetResourceCache().Pods()
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				if p, err := lister.Pods("rad909").Get("recreated-web"); err == nil && p.UID == "uid-new" {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			<-unblock
		}))
		t.Cleanup(srv.Close)

		client, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
		if err != nil {
			t.Fatal(err)
		}
		prev := k8s.SetTestClient(client)
		t.Cleanup(func() { k8s.SetTestClient(prev) })
		close(unblock)

		got := readSSEFor(t, "/api/pods/rad909/recreated-web/logs/stream?container=app", 5*time.Second)
		if !strings.Contains(got, "event: end") {
			t.Fatalf("expected end event, got: %s", got)
		}
		if strings.Contains(got, `"hasPreviousRun":true`) {
			t.Fatalf("must not emit hasPreviousRun from a replaced pod UID: %s", got)
		}
		if !strings.Contains(got, `"podReplaced":true`) {
			t.Fatalf("expected podReplaced:true on end event when pod UID changed, got: %s", got)
		}
	})

	t.Run("logs_unavailable error carries hasPreviousRun and podReplaced", func(t *testing.T) {
		restarted := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "rad909", Name: "unavail-restarted", UID: "uid-unavail-1"},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
			Status:     corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "app", RestartCount: 2}}},
		}
		seedCNPGPods(t, restarted)
		client := logAPIServer(t, http.StatusOK, "", "unable to retrieve container logs for containerd://abc")
		prev := k8s.SetTestClient(client)
		t.Cleanup(func() { k8s.SetTestClient(prev) })

		got := readSSEFor(t, "/api/pods/rad909/unavail-restarted/logs/stream?container=app", 5*time.Second)
		if !strings.Contains(got, `"error_code":"logs_unavailable"`) || !strings.Contains(got, `"hasPreviousRun":true`) {
			t.Fatalf("expected logs_unavailable error with hasPreviousRun:true, got: %s", got)
		}
	})
}
