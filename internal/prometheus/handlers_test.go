package prometheus

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/cloud"
	"github.com/skyhook-io/radar/internal/errorlog"
	"github.com/skyhook-io/radar/pkg/prom"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestHandleConnectOptionalReturnsUnavailableStatus(t *testing.T) {
	errorlog.Reset()
	t.Cleanup(errorlog.Reset)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not prometheus", http.StatusInternalServerError)
	}))
	defer srv.Close()
	client := testClient(t, "test-context", nil)
	client.Configure(srv.URL, nil)

	req := httptest.NewRequest(http.MethodPost, "/prometheus/connect?optional=true", nil)
	rec := httptest.NewRecorder()
	testRoutes(client).handleConnect(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status code = %d, want %d; body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
	var status prom.Status
	if err := json.NewDecoder(rec.Body).Decode(&status); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if status.Connected {
		t.Fatal("Connected = true, want false")
	}
	if status.Error == "" {
		t.Fatal("Error is empty, want connection failure detail")
	}
	for _, entry := range errorlog.GetEntries() {
		if entry.Source == "prometheus" && entry.Level == "error" {
			t.Fatalf("optional connect recorded error log entry: %+v", entry)
		}
	}
}

func TestAnyNodeUsesDocker(t *testing.T) {
	tests := []struct {
		name    string
		nodes   []*corev1.Node
		wantHit bool
	}{
		{
			name:    "no nodes",
			nodes:   nil,
			wantHit: false,
		},
		{
			name: "containerd only",
			nodes: []*corev1.Node{
				nodeWithRuntime("node-1", "containerd://1.6.21"),
				nodeWithRuntime("node-2", "containerd://1.7.0"),
			},
			wantHit: false,
		},
		{
			name: "cri-o only",
			nodes: []*corev1.Node{
				nodeWithRuntime("node-1", "cri-o://1.27.1"),
			},
			wantHit: false,
		},
		{
			name: "docker only",
			nodes: []*corev1.Node{
				nodeWithRuntime("node-1", "docker://24.0.2"),
			},
			wantHit: true,
		},
		{
			name: "mixed — one docker node among containerd",
			nodes: []*corev1.Node{
				nodeWithRuntime("node-1", "containerd://1.6.21"),
				nodeWithRuntime("node-2", "docker://20.10.23"),
				nodeWithRuntime("node-3", "containerd://1.7.0"),
			},
			wantHit: true,
		},
		{
			name: "empty runtime string",
			nodes: []*corev1.Node{
				nodeWithRuntime("node-1", ""),
			},
			wantHit: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := anyNodeUsesDocker(tt.nodes)
			if tt.wantHit && got == "" {
				t.Error("expected cri-docker hint, got empty string")
			}
			if !tt.wantHit && got != "" {
				t.Errorf("expected no hint, got: %s", got)
			}
			if tt.wantHit && got != criDockerHint {
				t.Errorf("hint text mismatch:\n  got:  %s\n  want: %s", got, criDockerHint)
			}
		})
	}
}

func nodeWithRuntime(name, runtimeVersion string) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Status: corev1.NodeStatus{
			NodeInfo: corev1.NodeSystemInfo{
				ContainerRuntimeVersion: runtimeVersion,
			},
		},
	}
}

func TestHandleStatusReportsOpenObservePath(t *testing.T) {
	t.Cleanup(func() { openObservePath.Store(nil) })
	for _, path := range []string{"", "hub", "local"} {
		SetOpenObservePath(func() string { return path })
		rec := httptest.NewRecorder()
		testRoutes(nil).handleStatus(rec, httptest.NewRequest(http.MethodGet, "/prometheus/status", nil))
		var body map[string]any
		if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		got, present := body["openobserve"]
		if path == "" && present || path != "" && got != path {
			t.Fatalf("path %q: openobserve = %v (present %v)", path, got, present)
		}
		if _, ok := body["available"]; !ok {
			t.Fatalf("status fields missing: %v", body)
		}
	}
}

// The UI stores a connect reply as the status, so it carries the same
// OpenObserve path the status does.
func TestHandleConnectReportsOpenObservePath(t *testing.T) {
	t.Cleanup(func() { openObservePath.Store(nil) })
	SetOpenObservePath(func() string { return "local" })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not prometheus", http.StatusInternalServerError)
	}))
	defer srv.Close()
	client := testClient(t, "test-context", nil)
	client.Configure(srv.URL, nil)

	rec := httptest.NewRecorder()
	testRoutes(client).handleConnect(rec, httptest.NewRequest(http.MethodPost, "/prometheus/connect?optional=true", nil))
	var body map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body["openobserve"] != "local" || body["error"] == nil {
		t.Fatalf("code=%d body=%v", rec.Code, body)
	}
}

// A user's Discover asks Hub first; when Hub now selects OpenObserve the relay
// answers and Prometheus is never searched. Automatic connects never ask Hub.
func TestHandleConnectAsksHubFirst(t *testing.T) {
	client, promHits, promURL := withRelayTestClient(t)
	client.Configure(promURL, nil)
	routes := Routes{Capture: func(context.Context) (*Client, error) { return client, nil }}
	t.Cleanup(func() { checkHubMetricsSource = cloud.CheckMetricsSourceNow })
	var checks int
	checkHubMetricsSource = func(context.Context) bool {
		checks++
		client = testClient(t, "hub-agent", nil)
		_ = client.EnableRelay(testRelayConfig(&fakeRelayTransport{}, nil))
		return true
	}

	rec := httptest.NewRecorder()
	routes.handleConnect(rec, httptest.NewRequest(http.MethodPost, "/prometheus/connect?optional=true", nil))
	if checks != 0 {
		t.Fatalf("automatic connect asked Hub %d times", checks)
	}

	promHits.Store(0)
	rec = httptest.NewRecorder()
	routes.handleConnect(rec, httptest.NewRequest(http.MethodPost, "/prometheus/connect", nil))
	var status prom.Status
	if err := json.NewDecoder(rec.Body).Decode(&status); err != nil {
		t.Fatal(err)
	}
	if checks != 1 || rec.Code != http.StatusOK || status.Source == nil || status.Source.Via != "hub" || status.ContextName != "hub-agent" {
		t.Fatalf("checks=%d code=%d status=%+v", checks, rec.Code, status)
	}
	if n := promHits.Load(); n != 0 {
		t.Fatalf("Prometheus probed %d times after Hub selected OpenObserve", n)
	}
}

func TestHandleStatusChecksTheRelayOnlyWhenAsked(t *testing.T) {
	client, _, _ := withRelayTestClient(t)
	f := &fakeRelayTransport{err: errors.New("down")}
	var unavailable bool
	cfg := testRelayConfig(f, func() (bool, string) { return unavailable, "OpenObserve unavailable: down" })
	cfg.NewTransport = func(time.Duration, int64) prom.Transport {
		unavailable = true
		return relayTransportFunc{f}
	}
	if err := client.EnableRelay(cfg); err != nil {
		t.Fatal(err)
	}
	read := func(target string) prom.Status {
		rec := httptest.NewRecorder()
		testRoutes(client).handleStatus(rec, httptest.NewRequest(http.MethodGet, target, nil))
		var st prom.Status
		if err := json.NewDecoder(rec.Body).Decode(&st); err != nil {
			t.Fatal(err)
		}
		return st
	}
	if st := read("/prometheus/status"); !st.Connected {
		t.Fatalf("plain status = %+v", st)
	}
	if st := read("/prometheus/status?check=true"); st.Connected || st.Source == nil || !st.Source.Unavailable {
		t.Fatalf("checked status = %+v", st)
	}
}
