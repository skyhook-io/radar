package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/skyhook-io/radar/internal/k8s"
)

// A Radar in remote cluster mode is a pod, like an in-cluster one: listeners
// it opens and shells it starts are on the pod, and it serves one cluster for
// its whole life.
func TestRemoteClusterRefusesPodOnlyAndSwitchingFeatures(t *testing.T) {
	t.Cleanup(k8s.SetTestRemoteMode())
	previous := k8s.ForceDisableLocalTerminal
	k8s.ForceDisableLocalTerminal = false
	t.Cleanup(func() { k8s.ForceDisableLocalTerminal = previous })
	s := &Server{listenAddress: DefaultListenAddress}

	w := httptest.NewRecorder()
	s.handleStartPortForward(w, httptest.NewRequest(http.MethodPost, "/api/portforward", strings.NewReader(`{}`)))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "runs in a pod") {
		t.Fatalf("port-forward: %d %s", w.Code, w.Body)
	}

	w = httptest.NewRecorder()
	s.handleLocalTerminal(w, httptest.NewRequest(http.MethodGet, "/api/local-terminal", nil))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "runs in a pod") {
		t.Fatalf("local terminal: %d %s", w.Code, w.Body)
	}

	router := chi.NewRouter()
	router.Post("/contexts/{name}", s.handleSwitchContext)
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/contexts/other", nil))
	if w.Code != http.StatusForbidden && (w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "one remote cluster")) {
		t.Fatalf("context switch: %d %s", w.Code, w.Body)
	}

	if connectionIdentityPublished() {
		t.Fatal("remote cluster mode publishes connection IDs, which two pods of a rolling update would not share")
	}
}

func TestLocalRadarKeepsSwitchingAndConnectionIDs(t *testing.T) {
	t.Cleanup(k8s.SetTestLocalMode())
	if !connectionIdentityPublished() {
		t.Fatal("local Radar stopped publishing connection IDs")
	}
	if code, msg := (&Server{listenAddress: DefaultListenAddress}).localTerminalUnavailable(httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/local-terminal", nil)); code == http.StatusBadRequest {
		t.Fatalf("local terminal refused on a local Radar: %s", msg)
	}
}

// Remote cluster mode reports the "local" deployment mode, so every lane
// gated on a person's own machine must also check that Radar is not a pod.
func TestRemoteClusterClosesLocalMachineLanes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		setup  func() func()
		remote bool
	}{
		{name: "local", setup: k8s.SetTestLocalMode},
		{name: "remote", setup: k8s.SetTestRemoteMode, remote: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(tc.setup())
			s := &Server{listenAddress: DefaultListenAddress}
			request := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/application-evidence/candidates", nil)
			request.RemoteAddr = "127.0.0.1:40000"
			if got := s.cloudConnectDriverEnabled(); got == tc.remote {
				t.Errorf("cloud install driver enabled = %t", got)
			}
			if got := s.applicationEvidenceEnabled(request); got == tc.remote {
				t.Errorf("application evidence enabled = %t", got)
			}
			if got, want := s.configManagement() == "operator", tc.remote; got != want {
				t.Errorf("configManagement = %q", s.configManagement())
			}
		})
	}
}
