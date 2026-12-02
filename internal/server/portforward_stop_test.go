package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"

	"github.com/skyhook-io/radar/internal/k8s"
)

func TestPortForwardManagerStopAllClosesSessions(t *testing.T) {
	firstCtx, firstCancel := context.WithCancel(context.Background())
	secondCtx, secondCancel := context.WithCancel(context.Background())
	firstStop := make(chan struct{})
	secondStop := make(chan struct{})
	first := &PortForwardSession{ID: "pf-1", Status: "running", cancel: firstCancel, stopCh: firstStop}
	second := &PortForwardSession{ID: "pf-2", Status: "starting", cancel: secondCancel, stopCh: secondStop}
	manager := &PortForwardManager{
		sessions: map[string]*PortForwardSession{
			first.ID:  first,
			second.ID: second,
		},
	}

	manager.stopAll()

	if len(manager.sessions) != 0 {
		t.Fatalf("expected all sessions removed, got %d", len(manager.sessions))
	}
	for _, session := range []*PortForwardSession{first, second} {
		if session.Status != "stopped" {
			t.Errorf("session %s status = %q, want stopped", session.ID, session.Status)
		}
	}
	for name, ctx := range map[string]context.Context{"first": firstCtx, "second": secondCtx} {
		select {
		case <-ctx.Done():
		default:
			t.Errorf("%s session context was not canceled", name)
		}
	}
	for name, stopCh := range map[string]chan struct{}{"first": firstStop, "second": secondStop} {
		select {
		case <-stopCh:
		default:
			t.Errorf("%s session stop channel was not closed", name)
		}
	}
}

func TestPortForwardManagerFinishStart(t *testing.T) {
	t.Run("missing session", func(t *testing.T) {
		manager := &PortForwardManager{sessions: make(map[string]*PortForwardSession)}

		response, err := manager.finishStart("pf-missing")

		if response != nil {
			t.Fatalf("response = %#v, want nil", response)
		}
		if !errors.Is(err, errPortForwardStoppedWhileStarting) {
			t.Fatalf("error = %v, want %v", err, errPortForwardStoppedWhileStarting)
		}
	})

	t.Run("stopped session", func(t *testing.T) {
		session := &PortForwardSession{ID: "pf-1", Status: "stopped"}
		manager := &PortForwardManager{sessions: map[string]*PortForwardSession{session.ID: session}}

		response, err := manager.finishStart(session.ID)

		if response != nil {
			t.Fatalf("response = %#v, want nil", response)
		}
		if !errors.Is(err, errPortForwardStoppedWhileStarting) {
			t.Fatalf("error = %v, want %v", err, errPortForwardStoppedWhileStarting)
		}
	})

	t.Run("startup error", func(t *testing.T) {
		session := &PortForwardSession{ID: "pf-1", Status: "error", Error: "dial failed"}
		manager := &PortForwardManager{sessions: map[string]*PortForwardSession{session.ID: session}}

		response, err := manager.finishStart(session.ID)

		if response != nil {
			t.Fatalf("response = %#v, want nil", response)
		}
		if err == nil || err.Error() != session.Error {
			t.Fatalf("error = %v, want %q", err, session.Error)
		}
	})

	t.Run("successful startup", func(t *testing.T) {
		session := &PortForwardSession{ID: "pf-1", Status: "starting", LocalPort: 12345}
		manager := &PortForwardManager{sessions: map[string]*PortForwardSession{session.ID: session}}

		response, err := manager.finishStart(session.ID)

		if err != nil {
			t.Fatalf("finishStart() error = %v", err)
		}
		if session.Status != "running" || response.Status != "running" {
			t.Fatalf("statuses = session %q, response %q; want running", session.Status, response.Status)
		}
		if response == session {
			t.Fatal("finishStart returned the live session instead of a response snapshot")
		}
	})
}

func admitTestConnection(t *testing.T, contextName string) k8s.Admission {
	t.Helper()
	k8s.RetireServingConnection()
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected, Context: contextName})
	admission, err := k8s.CaptureServingConnection()
	if err != nil {
		t.Fatalf("capture serving connection for %s: %v", contextName, err)
	}
	return admission
}

func listPortForwards(t *testing.T, s *Server) []*PortForwardSession {
	t.Helper()
	rec := httptest.NewRecorder()
	s.handleListPortForwards(rec, httptest.NewRequest(http.MethodGet, "/api/portforwards", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/portforwards status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var sessions []*PortForwardSession
	if err := json.Unmarshal(rec.Body.Bytes(), &sessions); err != nil {
		t.Fatalf("decode port-forward list: %v", err)
	}
	return sessions
}

func deletePortForward(t *testing.T, s *Server, id string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodDelete, "/api/portforwards/"+id, nil)
	route := chi.NewRouteContext()
	route.URLParams.Add("id", id)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, route))
	rec := httptest.NewRecorder()
	s.handleStopPortForward(rec, req)
	return rec
}

func TestPortForwardStopsWhenAdmissionRetires(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	s := &Server{portForwards: newPortForwardManager(), execSessions: newExecSessionManager()}

	admissionA := admitTestConnection(t, "cluster-a")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopCh := make(chan struct{})
	session := &PortForwardSession{Namespace: "default", PodName: "web", PodPort: 80, Status: "running", cancel: cancel, stopCh: stopCh}

	id, ok := s.portForwards.register(session, admissionA)
	if !ok {
		t.Fatal("register under live admission returned false")
	}
	if got := listPortForwards(t, s); len(got) != 1 || got[0].ID != id {
		t.Fatalf("cluster-a list = %+v, want [%s]", got, id)
	}

	k8s.RetireServingConnection()
	select {
	case <-stopCh:
	case <-time.After(2 * time.Second):
		t.Fatal("port-forward stopCh did not close when admission A retired")
	}
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("port-forward context was not canceled when admission A retired")
	}
	if got := listPortForwards(t, s); len(got) != 0 {
		t.Fatalf("list while nothing serving = %+v, want empty", got)
	}

	admitTestConnection(t, "cluster-b")
	if got := listPortForwards(t, s); len(got) != 0 {
		t.Fatalf("cluster-b list = %+v, want empty", got)
	}
	if got := s.portForwards.countForAdmission(k8s.ServingConnectionID()); got != 0 {
		t.Fatalf("cluster-b port-forward count = %d, want 0", got)
	}
}

func TestEndedPortForwardStaysListedUntilAdmissionRetires(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	s := &Server{portForwards: newPortForwardManager(), execSessions: newExecSessionManager()}

	admissionA := admitTestConnection(t, "cluster-a")
	_, cancel := context.WithCancel(context.Background())
	defer cancel()
	session := &PortForwardSession{Namespace: "default", PodName: "web", PodPort: 80, Status: "running", cancel: cancel, stopCh: make(chan struct{})}
	id, ok := s.portForwards.register(session, admissionA)
	if !ok {
		t.Fatal("register under live admission returned false")
	}
	for _, status := range []string{"starting", "running"} {
		s.portForwards.mu.Lock()
		session.Status = status
		s.portForwards.mu.Unlock()
		if got := s.portForwards.countForAdmission(admissionA.ID()); got != 1 {
			t.Fatalf("%s forward counted %d, want 1", status, got)
		}
	}
	s.portForwards.mu.Lock()
	session.Status, session.Error = "error", "Lost connection to pod"
	s.portForwards.mu.Unlock()
	cancel()

	if got := listPortForwards(t, s); len(got) != 1 || got[0].ID != id || got[0].Status != "error" {
		t.Fatalf("list after the tunnel ended = %+v, want [%s error]", got, id)
	}
	if got := s.portForwards.countForAdmission(admissionA.ID()); got != 0 {
		t.Fatalf("ended forward counted as live: %d", got)
	}
	k8s.RetireServingConnection()
	deadline := time.Now().Add(2 * time.Second)
	for {
		s.portForwards.mu.RLock()
		_, still := s.portForwards.sessions[id]
		s.portForwards.mu.RUnlock()
		if !still {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("ended session %s was not dropped when its admission retired", id)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestPortForwardRegisteredAfterAdmissionRetiresStopsAtOnce(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	m := newPortForwardManager()

	admissionA := admitTestConnection(t, "cluster-a")
	k8s.RetireServingConnection()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopCh := make(chan struct{})
	session := &PortForwardSession{Namespace: "default", PodName: "web", PodPort: 80, Status: "starting", cancel: cancel, stopCh: stopCh}

	id, ok := m.register(session, admissionA)
	if ok {
		t.Fatal("register under retired admission succeeded, want stopped at once")
	}
	select {
	case <-stopCh:
	default:
		t.Fatal("stopCh was not closed immediately on retired admission")
	}
	select {
	case <-ctx.Done():
	default:
		t.Fatal("context was not canceled immediately on retired admission")
	}
	if _, err := m.finishStart(id); !errors.Is(err, errPortForwardStoppedWhileStarting) {
		t.Fatalf("finishStart(%s) error = %v, want %v", id, err, errPortForwardStoppedWhileStarting)
	}
}

func TestPortForwardOldIDAcrossABAReturns404AndNotListed(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	s := &Server{portForwards: newPortForwardManager(), execSessions: newExecSessionManager()}

	admissionA1 := admitTestConnection(t, "cluster-a")
	_, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopCh := make(chan struct{})
	session := &PortForwardSession{Namespace: "default", PodName: "api", PodPort: 8080, Status: "running", cancel: cancel, stopCh: stopCh}
	oldID, ok := s.portForwards.register(session, admissionA1)
	if !ok {
		t.Fatal("register under A1 returned false")
	}

	admitTestConnection(t, "cluster-b")
	select {
	case <-stopCh:
	case <-time.After(2 * time.Second):
		t.Fatal("A1 session did not stop on switch to B")
	}

	admissionA2 := admitTestConnection(t, "cluster-a")
	if admissionA2.ID() == admissionA1.ID() {
		t.Fatalf("A->B->A reused admission ID %q", admissionA1.ID())
	}

	if got := listPortForwards(t, s); len(got) != 0 {
		t.Fatalf("A2 list = %+v, want empty", got)
	}
	if rec := deletePortForward(t, s, oldID); rec.Code != http.StatusNotFound {
		t.Fatalf("DELETE %s on A2 status = %d, want 404", oldID, rec.Code)
	}

	// Even if a retired session entry remained in the map (e.g. an errored
	// session whose watcher already exited), A2 must neither list nor delete it.
	s.portForwards.mu.Lock()
	s.portForwards.sessions[oldID] = &PortForwardSession{ID: oldID, admissionID: admissionA1.ID(), Status: "error"}
	s.portForwards.mu.Unlock()
	if got := listPortForwards(t, s); len(got) != 0 {
		t.Fatalf("A2 list exposed A1 session: %+v", got)
	}
	if rec := deletePortForward(t, s, oldID); rec.Code != http.StatusNotFound {
		t.Fatalf("DELETE %s of A1 session on A2 status = %d, want 404", oldID, rec.Code)
	}
}

func TestExecSocketClosesWhenAdmissionRetires(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	s := &Server{portForwards: newPortForwardManager(), execSessions: newExecSessionManager()}
	admissionA := admitTestConnection(t, "cluster-a")

	registered := make(chan struct{})
	canceled := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade websocket: %v", err)
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		session := &ExecSession{Namespace: "default", Pod: "shell", Container: "sh", conn: conn, cancel: cancel}
		id, ok := s.execSessions.register(session, admissionA, ctx.Done())
		if !ok {
			return
		}
		defer s.execSessions.unregister(id)
		close(registered)
		<-ctx.Done()
		close(canceled)
	}))
	defer ts.Close()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http")
	clientConn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial websocket: %v", err)
	}
	defer clientConn.Close()

	select {
	case <-registered:
	case <-time.After(2 * time.Second):
		t.Fatal("exec session did not register")
	}

	readErr := make(chan error, 1)
	go func() {
		_, _, err := clientConn.ReadMessage()
		readErr <- err
	}()

	rec := httptest.NewRecorder()
	s.handleGetSessions(rec, httptest.NewRequest(http.MethodGet, "/api/sessions", nil))
	var counts SessionCounts
	if err := json.Unmarshal(rec.Body.Bytes(), &counts); err != nil {
		t.Fatalf("decode /api/sessions: %v", err)
	}
	if counts.ExecSessions != 1 {
		t.Fatalf("/api/sessions execSessions = %d, want 1", counts.ExecSessions)
	}

	k8s.RetireServingConnection()

	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("exec session context was not canceled when admission retired")
	}
	select {
	case err := <-readErr:
		if err == nil {
			t.Fatal("expected websocket read error after admission retired")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("exec websocket did not close when admission retired")
	}
	if got := s.execSessions.countForAdmission(k8s.ServingConnectionID()); got != 0 {
		t.Fatalf("exec session count after retirement = %d, want 0", got)
	}
}

func TestExecOpenedAfterAdmissionRetiresSaysWhyAndCloses(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	s := &Server{portForwards: newPortForwardManager(), execSessions: newExecSessionManager()}
	admissionA := admitTestConnection(t, "cluster-a")
	k8s.RetireServingConnection()

	r := chi.NewRouter()
	r.Get("/api/pods/{namespace}/{name}/exec", func(w http.ResponseWriter, req *http.Request) {
		s.handlePodExec(w, req.WithContext(admissionA.Bind(req.Context())))
	})
	ts := httptest.NewServer(r)
	defer ts.Close()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/pods/default/shell/exec"
	clientConn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial websocket: %v", err)
	}
	defer clientConn.Close()
	_ = clientConn.SetReadDeadline(time.Now().Add(2 * time.Second))

	var msg struct {
		Type string `json:"type"`
		Data string `json:"data"`
	}
	if err := clientConn.ReadJSON(&msg); err != nil {
		t.Fatalf("read first frame: %v", err)
	}
	if msg.Type != "error" || !strings.Contains(msg.Data, "cluster connection changed") {
		t.Fatalf("first frame = %+v, want the connection-changed error", msg)
	}
	if _, _, err := clientConn.ReadMessage(); !websocket.IsCloseError(err, websocket.CloseNormalClosure) {
		t.Fatalf("after the error frame got %v, want a normal close", err)
	}
	if n := s.execSessions.countForAdmission(admissionA.ID()); n != 0 {
		t.Fatalf("retired admission still counts %d exec sessions", n)
	}
}
