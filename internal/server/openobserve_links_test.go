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

const (
	ooSends   = `{"hits":[{"_timestamp":1}],"is_partial":false}`
	ooTracing = `{"hits":[{"service_k8s_namespace_name":"shop","service_k8s_deployment_name":"cart"}],"is_partial":false}`
	ooSilent  = `{"hits":[],"is_partial":false}`
	ooPartial = `{"hits":[],"is_partial":true}`
	ooRefused = ""
)

// streams maps a stream type to its schema; a missing type is a missing stream.
// searches maps one to its search answer; a missing one finds data for shop/cart.
func startOOStreams(t *testing.T, streams, searches map[string]string) (string, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.String())
		mu.Unlock()
		signal := r.URL.Query().Get("type")
		body, ok := streams[signal]
		if r.Method == http.MethodPost && r.URL.Path == "/api/default/_search" {
			if body, ok = searches[signal]; !ok {
				body, ok = map[string]string{"logs": ooSends, "traces": ooTracing}[signal], true
			}
		}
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
	both := map[string]string{"logs": ooLogSchema, "traces": ooTraceSchema}
	for _, tc := range []struct {
		name         string
		streams      map[string]string
		searches     map[string]string
		uid          string
		code         int
		logs, traces bool
	}{
		{name: "both", streams: both, uid: ooSetupUID, code: 200, logs: true, traces: true},
		{name: "no traces stream", streams: map[string]string{"logs": ooLogSchema}, uid: ooSetupUID, code: 200, logs: true},
		{name: "traces unreadable", streams: map[string]string{"logs": ooLogSchema, "traces": ""}, uid: ooSetupUID, code: 200, logs: true},
		{name: "nothing readable", streams: map[string]string{"logs": "", "traces": ""}, uid: ooSetupUID, code: 503},
		{name: "cluster sends no logs", streams: both, searches: map[string]string{"logs": ooSilent}, uid: ooSetupUID, code: 200, traces: true},
		{name: "cluster sends neither", streams: both, searches: map[string]string{"logs": ooSilent, "traces": ooSilent}, uid: ooSetupUID, code: 200},
		{name: "search refused", streams: both, searches: map[string]string{"logs": ooRefused}, uid: ooSetupUID, code: 200, logs: true, traces: true},
		{name: "search cut short", streams: both, searches: map[string]string{"logs": ooPartial}, uid: ooSetupUID, code: 200, logs: true, traces: true},
		{name: "another cluster's match", streams: map[string]string{"logs": ooLogSchema}, uid: "other-uid", code: 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := setupOpenObserveTest(t)
			base, seen := startOOStreams(t, tc.streams, tc.searches)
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

func TestOpenObserveLinksTracesPerWorkload(t *testing.T) {
	s := setupOpenObserveTest(t)
	base, seen := startOOStreams(t, map[string]string{"logs": ooLogSchema, "traces": ooTraceSchema}, nil)
	saveOOMatch(t, base, ooSetupUID)
	var wg sync.WaitGroup
	for _, name := range []string{"cart", "checkout", "cart", "orders"} {
		wg.Go(func() {
			if _, links := getOOLinks(s, "/x?kind=deployments&namespace=shop&name="+name); links.Logs == "" || (links.Traces != "") != (name == "cart") {
				t.Errorf("%s: %+v", name, links)
			}
		})
	}
	wg.Wait()
	searches := 0
	for _, u := range seen() {
		if strings.Contains(u, "/_search") {
			searches++
		}
	}
	if searches != 2 {
		t.Errorf("%d searches, want one for logs and one for traces: %v", searches, seen())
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
