package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/portforward/forwardtest"
)

type testPodHub struct {
	mu          sync.Mutex
	subscribers map[int]k8s.ResourceObserver
	nextID      int
}

func newTestPodHub() *testPodHub {
	return &testPodHub{subscribers: make(map[int]k8s.ResourceObserver)}
}

func (h *testPodHub) subscribe(fn k8s.ResourceObserver) func() {
	h.mu.Lock()
	id := h.nextID
	h.nextID++
	h.subscribers[id] = fn
	h.mu.Unlock()
	return func() {
		h.mu.Lock()
		delete(h.subscribers, id)
		h.mu.Unlock()
	}
}

func (h *testPodHub) emit(change k8s.ResourceChange, obj any) {
	h.mu.Lock()
	subs := make([]k8s.ResourceObserver, 0, len(h.subscribers))
	for _, fn := range h.subscribers {
		subs = append(subs, fn)
	}
	h.mu.Unlock()
	for _, fn := range subs {
		fn(nil, change, obj, nil)
	}
}

func (h *testPodHub) subscriberCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subscribers)
}

func pfReadyPod(ns, name string, labels map[string]string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: labels},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			Conditions: []corev1.PodCondition{
				{Type: corev1.PodReady, Status: corev1.ConditionTrue},
			},
		},
	}
}

func podinfoService(ns, name string, port int32) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: corev1.ServiceSpec{
			Selector: map[string]string{"app": name},
			Ports: []corev1.ServicePort{
				{Name: "http", Port: port, TargetPort: intstr.FromInt32(port)},
			},
		},
	}
}

func waitForSessionState(t *testing.T, m *PortForwardManager, id string, pred func(*PortForwardSession) bool) *PortForwardSession {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		m.mu.RLock()
		s, ok := m.sessions[id]
		var snap PortForwardSession
		if ok {
			snap = *s
		}
		m.mu.RUnlock()
		if ok && pred(&snap) {
			return &snap
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for session %s; last state: status=%q pod=%q error=%q", id, snap.Status, snap.PodName, snap.Error)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestPortForwardPodDeletedMarksPodForwardErrorImmediately(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	admission := admitTestConnection(t, "cluster-a")
	hub := newTestPodHub()
	tunnelStopped := make(chan struct{})

	m := newPortForwardManager()
	m.subscribePodChanges = hub.subscribe
	m.runForward = func(_ context.Context, _ PortForwardSession, stopCh <-chan struct{}, readyCh chan struct{}, _ io.Writer) error {
		close(readyCh)
		<-stopCh
		close(tunnelStopped)
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	session := &PortForwardSession{
		Namespace:     "default",
		PodName:       "web-1",
		PodPort:       8080,
		LocalPort:     58080,
		ListenAddress: "127.0.0.1",
		Status:        "starting",
		cancel:        cancel,
		stopCh:        make(chan struct{}),
		k8sClient:     fake.NewSimpleClientset(),
	}
	id, ok := m.register(session, admission)
	if !ok {
		t.Fatal("register failed")
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		m.runSession(ctx, session)
	}()

	waitForSessionState(t, m, id, func(s *PortForwardSession) bool { return s.Status == "running" })

	hub.emit(k8s.ResourceChange{Kind: "Pod", Namespace: "default", Name: "web-1", Operation: "delete"}, nil)

	select {
	case <-tunnelStopped:
	case <-time.After(2 * time.Second):
		t.Fatal("tunnel stopCh was not closed when pod was deleted")
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("pod-direct session goroutine did not exit after pod deletion")
	}

	got := waitForSessionState(t, m, id, func(s *PortForwardSession) bool { return s.Status == "error" })
	if !strings.Contains(got.Error, "web-1") || !strings.Contains(strings.ToLower(got.Error), "deleted") {
		t.Fatalf("error = %q, want message naming deleted pod web-1", got.Error)
	}
	if strings.Contains(got.Error, "may not be available") {
		t.Fatalf("error = %q, must not blame port availability", got.Error)
	}
	if hub.subscriberCount() != 0 {
		t.Fatalf("pod observer leaked: %d subscribers left", hub.subscriberCount())
	}
}

func TestPortForwardPodTerminatingAndFailedUpdatesStatusImmediately(t *testing.T) {
	now := metav1.Now()
	cases := []struct {
		name       string
		pod        *corev1.Pod
		wantSubstr string
	}{
		{
			name: "terminating pod",
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "db-0", DeletionTimestamp: &now},
				Status:     corev1.PodStatus{Phase: corev1.PodRunning},
			},
			wantSubstr: "terminating",
		},
		{
			name: "failed pod",
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "db-0"},
				Status:     corev1.PodStatus{Phase: corev1.PodFailed},
			},
			wantSubstr: "Failed",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(k8s.SnapshotTestConnection())
			admission := admitTestConnection(t, "cluster-a")
			hub := newTestPodHub()

			m := newPortForwardManager()
			m.subscribePodChanges = hub.subscribe
			m.runForward = func(_ context.Context, _ PortForwardSession, stopCh <-chan struct{}, readyCh chan struct{}, _ io.Writer) error {
				close(readyCh)
				<-stopCh
				return nil
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			session := &PortForwardSession{
				Namespace:     "default",
				PodName:       "db-0",
				PodPort:       5432,
				LocalPort:     55432,
				ListenAddress: "127.0.0.1",
				Status:        "starting",
				cancel:        cancel,
				stopCh:        make(chan struct{}),
				k8sClient:     fake.NewSimpleClientset(),
			}
			id, ok := m.register(session, admission)
			if !ok {
				t.Fatal("register failed")
			}

			done := make(chan struct{})
			go func() {
				defer close(done)
				m.runSession(ctx, session)
			}()

			waitForSessionState(t, m, id, func(s *PortForwardSession) bool { return s.Status == "running" })
			hub.emit(k8s.ResourceChange{Kind: "Pod", Namespace: "default", Name: "db-0", Operation: "update"}, tc.pod)

			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("session did not stop after pod became unavailable")
			}
			got := waitForSessionState(t, m, id, func(s *PortForwardSession) bool { return s.Status == "error" })
			if !strings.Contains(got.Error, tc.wantSubstr) {
				t.Fatalf("error = %q, want substring %q", got.Error, tc.wantSubstr)
			}
		})
	}
}

func TestPortForwardServiceReconnectsWhenPodDeleted(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	admission := admitTestConnection(t, "cluster-a")
	hub := newTestPodHub()

	client := fake.NewSimpleClientset(
		podinfoService("default", "podinfo", 9898),
		pfReadyPod("default", "podinfo-old", map[string]string{"app": "podinfo"}),
	)

	var (
		mu       sync.Mutex
		attempts []PortForwardSession
	)
	m := newPortForwardManager()
	m.subscribePodChanges = hub.subscribe
	m.backoffInitial = 10 * time.Millisecond
	m.backoffMax = 40 * time.Millisecond
	m.runForward = func(_ context.Context, snap PortForwardSession, stopCh <-chan struct{}, readyCh chan struct{}, _ io.Writer) error {
		mu.Lock()
		attempts = append(attempts, snap)
		mu.Unlock()
		close(readyCh)
		<-stopCh
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	session := &PortForwardSession{
		Namespace:     "default",
		PodName:       "podinfo-old",
		PodPort:       9898,
		LocalPort:     58540,
		ListenAddress: "127.0.0.1",
		ServiceName:   "podinfo",
		ServicePort:   9898,
		Status:        "starting",
		cancel:        cancel,
		stopCh:        make(chan struct{}),
		k8sClient:     client,
	}
	id, ok := m.register(session, admission)
	if !ok {
		t.Fatal("register failed")
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		m.runSession(ctx, session)
	}()

	waitForSessionState(t, m, id, func(s *PortForwardSession) bool {
		return s.Status == "running" && s.PodName == "podinfo-old"
	})

	// Delete the old pod before any replacement exists.
	if err := client.CoreV1().Pods("default").Delete(ctx, "podinfo-old", metav1.DeleteOptions{}); err != nil {
		t.Fatalf("delete old pod: %v", err)
	}
	hub.emit(k8s.ResourceChange{Kind: "Pod", Namespace: "default", Name: "podinfo-old", Operation: "delete"}, nil)

	reconnecting := waitForSessionState(t, m, id, func(s *PortForwardSession) bool {
		return s.Status == "reconnecting"
	})
	if reconnecting.Error == "" {
		t.Fatal("expected reconnecting session to carry cause in Error")
	}
	if got := m.countForAdmission(admission.ID()); got != 1 {
		t.Fatalf("countForAdmission while reconnecting = %d, want 1", got)
	}

	// Bring up the replacement pod and verify automatic reconnection on the same local port.
	if _, err := client.CoreV1().Pods("default").Create(ctx, pfReadyPod("default", "podinfo-new", map[string]string{"app": "podinfo"}), metav1.CreateOptions{}); err != nil {
		t.Fatalf("create replacement pod: %v", err)
	}

	reconnected := waitForSessionState(t, m, id, func(s *PortForwardSession) bool {
		return s.Status == "running" && s.PodName == "podinfo-new"
	})
	if reconnected.LocalPort != 58540 {
		t.Fatalf("LocalPort = %d, want 58540", reconnected.LocalPort)
	}
	if reconnected.Error != "" {
		t.Fatalf("Error after reconnect = %q, want empty", reconnected.Error)
	}

	mu.Lock()
	gotAttempts := append([]PortForwardSession(nil), attempts...)
	mu.Unlock()
	if len(gotAttempts) != 2 {
		t.Fatalf("attempts = %d, want 2", len(gotAttempts))
	}
	if gotAttempts[0].PodName != "podinfo-old" || gotAttempts[1].PodName != "podinfo-new" {
		t.Fatalf("attempt pods = [%s, %s], want [podinfo-old, podinfo-new]", gotAttempts[0].PodName, gotAttempts[1].PodName)
	}

	m.stopForAdmission(id, admission.ID())
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("session goroutine did not exit after stop")
	}
}

func TestPortForwardServiceReconnectsAfterConnectionDropAndStopsCleanly(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	admission := admitTestConnection(t, "cluster-a")
	hub := newTestPodHub()

	client := fake.NewSimpleClientset(
		podinfoService("default", "openbao", 8200),
		pfReadyPod("default", "openbao-0", map[string]string{"app": "openbao"}),
	)

	var calls atomic.Int32
	m := newPortForwardManager()
	m.subscribePodChanges = hub.subscribe
	m.backoffInitial = 10 * time.Millisecond
	m.backoffMax = 30 * time.Millisecond
	m.runForward = func(_ context.Context, _ PortForwardSession, stopCh <-chan struct{}, readyCh chan struct{}, errOut io.Writer) error {
		n := calls.Add(1)
		close(readyCh)
		if n == 1 {
			fmt.Fprintln(errOut, "an error occurred forwarding 58200 -> 8200: EOF")
			return errors.New("lost connection to pod")
		}
		<-stopCh
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	session := &PortForwardSession{
		Namespace:     "default",
		PodName:       "openbao-0",
		PodPort:       8200,
		LocalPort:     58200,
		ListenAddress: "127.0.0.1",
		ServiceName:   "openbao",
		ServicePort:   8200,
		Status:        "starting",
		cancel:        cancel,
		stopCh:        make(chan struct{}),
		k8sClient:     client,
	}
	id, ok := m.register(session, admission)
	if !ok {
		t.Fatal("register failed")
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		m.runSession(ctx, session)
	}()

	waitForSessionState(t, m, id, func(s *PortForwardSession) bool {
		return s.Status == "running" && calls.Load() >= 2
	})

	m.stopForAdmission(id, admission.ID())
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("session did not exit after stop")
	}
}

func TestPortForwardServiceStopsReconnectingWhenServiceDeleted(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	admission := admitTestConnection(t, "cluster-a")
	hub := newTestPodHub()

	// Service is already gone when reconnect tries to resolve it.
	client := fake.NewSimpleClientset()

	m := newPortForwardManager()
	m.subscribePodChanges = hub.subscribe
	m.backoffInitial = 10 * time.Millisecond
	m.backoffMax = 20 * time.Millisecond
	m.runForward = func(_ context.Context, _ PortForwardSession, stopCh <-chan struct{}, readyCh chan struct{}, _ io.Writer) error {
		close(readyCh)
		<-stopCh
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	session := &PortForwardSession{
		Namespace:     "default",
		PodName:       "gone-pod",
		PodPort:       80,
		LocalPort:     58081,
		ListenAddress: "127.0.0.1",
		ServiceName:   "gone-svc",
		ServicePort:   80,
		Status:        "starting",
		cancel:        cancel,
		stopCh:        make(chan struct{}),
		k8sClient:     client,
	}
	id, ok := m.register(session, admission)
	if !ok {
		t.Fatal("register failed")
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		m.runSession(ctx, session)
	}()

	waitForSessionState(t, m, id, func(s *PortForwardSession) bool { return s.Status == "running" })
	hub.emit(k8s.ResourceChange{Kind: "Pod", Namespace: "default", Name: "gone-pod", Operation: "delete"}, nil)

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("session did not stop when backing service was deleted")
	}
	got := waitForSessionState(t, m, id, func(s *PortForwardSession) bool { return s.Status == "error" })
	if !strings.Contains(got.Error, "gone-svc") {
		t.Fatalf("error = %q, want message naming missing service gone-svc", got.Error)
	}
}

func TestPortForwardErrorFormattingAndCappedBuffer(t *testing.T) {
	t.Run("lost connection with stderr detail names cause", func(t *testing.T) {
		msg := formatPortForwardError("podinfo-abc", 9898, errors.New("lost connection to pod"), "error creating forwarding stream: EOF")
		if strings.Contains(msg, "may not be available") {
			t.Fatalf("error = %q, must not blame port availability", msg)
		}
		if !strings.Contains(msg, "podinfo-abc") || !strings.Contains(msg, "EOF") {
			t.Fatalf("error = %q, want pod name and stderr detail", msg)
		}
	})

	t.Run("lost connection without stderr names pod without blaming port", func(t *testing.T) {
		msg := formatPortForwardError("podinfo-abc", 9898, errors.New("lost connection to pod"), "")
		if strings.Contains(msg, "may not be available") || strings.Contains(msg, "9898") {
			t.Fatalf("error = %q, must not blame port 9898", msg)
		}
		if !strings.Contains(msg, "podinfo-abc") {
			t.Fatalf("error = %q, want pod name", msg)
		}
	})

	t.Run("connection refused names pod and port", func(t *testing.T) {
		msg := formatPortForwardError("web-1", 8080, errors.New("lost connection to pod"), "dial tcp 127.0.0.1:8080: connect: connection refused")
		if !strings.Contains(msg, "8080") || !strings.Contains(strings.ToLower(msg), "connection refused") {
			t.Fatalf("error = %q, want connection refused on port 8080", msg)
		}
	})

	t.Run("lost connection falls back to checking deleted pod via client", func(t *testing.T) {
		m := newPortForwardManager()
		session := &PortForwardSession{
			Namespace: "default",
			PodName:   "podinfo-gone",
			PodPort:   9898,
			k8sClient: fake.NewSimpleClientset(),
		}
		msg := m.describeTunnelError(context.Background(), session, errors.New("lost connection to pod"), "")
		if !strings.Contains(msg, "podinfo-gone") || !strings.Contains(strings.ToLower(msg), "deleted") {
			t.Fatalf("error = %q, want deleted pod diagnosis", msg)
		}
	})

	t.Run("pfTailBuffer bounds size and preserves last line", func(t *testing.T) {
		buf := newPFTailBuffer(32)
		for i := 0; i < 10; i++ {
			fmt.Fprintf(buf, "line-%d\n", i)
		}
		if got := buf.LastLine(); got != "line-9" {
			t.Fatalf("LastLine() = %q, want line-9", got)
		}
		buf.mu.Lock()
		n := len(buf.data)
		buf.mu.Unlock()
		if n > 32 {
			t.Fatalf("buffer size = %d, want <= 32", n)
		}
	})
}

func TestPortForwardRealSPDYReleasesLocalPortOnReconnect(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	admission := admitTestConnection(t, "cluster-a")
	hub := newTestPodHub()

	var upgrades atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/namespaces/ns/services/svc", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"kind":"Service","apiVersion":"v1","metadata":{"name":"svc","namespace":"ns"},"spec":{"selector":{"app":"svc"},"ports":[{"port":8080,"targetPort":8080}]}}`))
	})
	mux.HandleFunc("GET /api/v1/namespaces/ns/pods", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"pod-2","namespace":"ns"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}}]}`))
	})
	mux.HandleFunc("/api/v1/namespaces/ns/pods/pod-1/portforward", func(w http.ResponseWriter, r *http.Request) {
		upgrades.Add(1)
		forwardtest.ServeTunnel(w, r)
	})
	mux.HandleFunc("/api/v1/namespaces/ns/pods/pod-2/portforward", func(w http.ResponseWriter, r *http.Request) {
		upgrades.Add(1)
		forwardtest.ServeTunnel(w, r)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	cfg := &rest.Config{Host: ts.URL}
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatalf("NewForConfig: %v", err)
	}
	localPort, err := findFreePort()
	if err != nil {
		t.Fatalf("findFreePort: %v", err)
	}

	m := newPortForwardManager()
	m.subscribePodChanges = hub.subscribe
	m.backoffInitial = 10 * time.Millisecond
	m.backoffMax = 30 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	session := &PortForwardSession{
		Namespace:     "ns",
		PodName:       "pod-1",
		PodPort:       8080,
		LocalPort:     localPort,
		ListenAddress: "127.0.0.1",
		ServiceName:   "svc",
		ServicePort:   8080,
		Status:        "starting",
		cancel:        cancel,
		stopCh:        make(chan struct{}),
		restConfig:    cfg,
		k8sClient:     client,
	}
	id, ok := m.register(session, admission)
	if !ok {
		t.Fatal("register failed")
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		m.runSession(ctx, session)
	}()

	waitForSessionState(t, m, id, func(s *PortForwardSession) bool {
		return s.Status == "running" && s.PodName == "pod-1"
	})

	// Simulate pod-1 being deleted; the real SPDY tunnel must release localPort so pod-2 can rebind it.
	hub.emit(k8s.ResourceChange{Kind: "Pod", Namespace: "ns", Name: "pod-1", Operation: "delete"}, nil)

	reconnected := waitForSessionState(t, m, id, func(s *PortForwardSession) bool {
		return s.Status == "running" && s.PodName == "pod-2"
	})
	if reconnected.LocalPort != localPort {
		t.Fatalf("LocalPort = %d, want %d", reconnected.LocalPort, localPort)
	}
	if upgrades.Load() < 2 {
		t.Fatalf("SPDY upgrades = %d, want >= 2", upgrades.Load())
	}

	m.stopForAdmission(id, admission.ID())
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("session did not exit after stop")
	}
}
