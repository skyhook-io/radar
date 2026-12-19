package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/config"
	"github.com/skyhook-io/radar/internal/openobserve"
)

const ooLinksPath = "/api/integrations/openobserve/links?kind=deployments&namespace=shop&name=cart"

func getOOLinks(s *Server, path string) (*httptest.ResponseRecorder, openobserve.WorkloadLinks) {
	w := httptest.NewRecorder()
	s.handleOpenObserveLinks(w, httptest.NewRequest(http.MethodGet, path, nil))
	var links openobserve.WorkloadLinks
	_ = json.Unmarshal(w.Body.Bytes(), &links)
	return w, links
}

// streams maps a stream type to its answer; a missing type is a missing stream.
func startOOStreams(t *testing.T, streams map[string]string) (string, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.String())
		mu.Unlock()
		body, ok := streams[r.URL.Query().Get("type")]
		switch {
		case !ok:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":404,"message":"stream not found"}`))
		case body == "":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			_, _ = w.Write([]byte(body))
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() []string { mu.Lock(); defer mu.Unlock(); return seen }
}

func saveOOMatch(t *testing.T, baseURL, uid string) {
	t.Helper()
	saveOOForSetup(t, config.OpenObserveConfig{BaseURL: baseURL, Org: "default", User: "sa@example.com", Token: "oo-secret",
		Matches: map[string]config.OpenObserveMatch{uid: {Label: "k8s_cluster_uid", Value: uid, By: "id"}}})
}

const (
	ooLogSchema   = `{"schema":[{"name":"k8s_cluster_uid"},{"name":"k8s_namespace_name"},{"name":"k8s_deployment_name"},{"name":"k8s_pod_name"}]}`
	ooTraceSchema = `{"schema":[{"name":"service_k8s_cluster_uid"},{"name":"service_k8s_namespace_name"},{"name":"service_k8s_deployment_name"}]}`
)

func TestOpenObserveLinks(t *testing.T) {
	for _, tc := range []struct {
		name         string
		streams      map[string]string
		uid          string
		code         int
		logs, traces bool
	}{
		{name: "both", streams: map[string]string{"logs": ooLogSchema, "traces": ooTraceSchema}, uid: ooSetupUID, code: 200, logs: true, traces: true},
		{name: "no traces stream", streams: map[string]string{"logs": ooLogSchema}, uid: ooSetupUID, code: 200, logs: true},
		{name: "traces unreadable", streams: map[string]string{"logs": ooLogSchema, "traces": ""}, uid: ooSetupUID, code: 200, logs: true},
		{name: "nothing readable", streams: map[string]string{"logs": "", "traces": ""}, uid: ooSetupUID, code: 503},
		{name: "another cluster's match", streams: map[string]string{"logs": ooLogSchema}, uid: "other-uid", code: 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := setupOpenObserveTest(t)
			base, seen := startOOStreams(t, tc.streams)
			saveOOMatch(t, base, tc.uid)
			w, links := getOOLinks(s, ooLinksPath)
			if w.Code != tc.code || (links.Logs != "") != tc.logs || (links.Traces != "") != tc.traces {
				t.Fatalf("%d %s", w.Code, w.Body.String())
			}
			if tc.logs && !strings.HasPrefix(links.Logs, base+"/web/logs?") {
				t.Errorf("logs = %s", links.Logs)
			}
			if strings.Contains(w.Body.String(), "oo-secret") {
				t.Error("answer carries the token")
			}
			if tc.uid != ooSetupUID && len(seen()) > 0 {
				t.Errorf("asked OpenObserve for an unmatched cluster: %v", seen())
			}
		})
	}
}

func TestOpenObserveLinksRefusals(t *testing.T) {
	s := setupOpenObserveTest(t)
	for _, path := range []string{
		"/x?kind=services&namespace=shop&name=cart",
		"/x?kind=pods&namespace=shop",
		"/x?kind=pods&namespace=shop&name=a%27%20OR%201%3D1",
	} {
		if w, _ := getOOLinks(s, path); w.Code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", path, w.Code)
		}
	}
	// A shared listener may read links: they carry no token.
	s.listenAddress = "0.0.0.0"
	if w, _ := getOOLinks(s, ooLinksPath); w.Code != http.StatusOK {
		t.Errorf("shared listener = %d, want 200", w.Code)
	}
	s.authConfig = auth.Config{Mode: "proxy"}
	if w, _ := getOOLinks(s, ooLinksPath); w.Code != http.StatusForbidden {
		t.Errorf("authentication on = %d, want 403", w.Code)
	}
}
