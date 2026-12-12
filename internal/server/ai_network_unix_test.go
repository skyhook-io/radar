//go:build !windows

package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/cloud"
	"github.com/skyhook-io/radar/internal/config"
	"github.com/skyhook-io/radar/internal/investigationrefs"
	"github.com/skyhook-io/radar/internal/k8s"
)

// aiNetworkTestServer is a connected, auth-off, loopback Server whose only
// agent CLI records every launch in the returned marker file.
func aiNetworkTestServer(t *testing.T) (*Server, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", "")
	marker := filepath.Join(home, "agent-ran")
	bin := filepath.Join(home, "claude")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho \"$@\" >> "+marker+"\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RADAR_AI_CLI_BIN", bin)
	prevConn := k8s.GetConnectionStatus()
	k8s.SetConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
	t.Cleanup(func() { k8s.SetConnectionStatus(prevConn) })

	mcp := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	s := &Server{
		listenAddress:           DefaultListenAddress,
		authConfig:              auth.Config{Mode: "none"},
		mcpHandler:              mcp,
		mcpInvestigationHandler: mcp,
		aiInvestigationRefs:     investigationrefs.NewRegistry(),
	}
	t.Cleanup(func() {
		if runs := s.aiRunManager(); runs != nil {
			runs.Shutdown()
		}
	})
	s.refreshAIEngine(t.Context())
	if s.aiRunManager() == nil {
		t.Fatal("precondition: the loopback test server has no AI engine")
	}
	return s, marker
}

type aiEndpoint struct {
	name    string
	method  string
	path    string
	body    string
	handler func(*Server) http.HandlerFunc
}

// Every endpoint that can start, steer or read an investigation, or run the
// agent CLI.
var aiEndpoints = []aiEndpoint{
	{"consent", http.MethodPost, "/api/diagnose/consent", `{"surface":"claude:full-local"}`, func(s *Server) http.HandlerFunc { return s.handleDiagnoseConsent }},
	{"signin", http.MethodGet, "/api/agents/signin?agent=claude", "", func(s *Server) http.HandlerFunc { return s.handleAgentSignin }},
	{"start", http.MethodPost, "/api/diagnose/runs", `{"question":"why is it down?","agent":"claude"}`, func(s *Server) http.HandlerFunc { return s.handleDiagnoseStart }},
	{"list", http.MethodGet, "/api/diagnose/runs", "", func(s *Server) http.HandlerFunc { return s.handleDiagnoseList }},
	{"get", http.MethodGet, "/api/diagnose/runs/run-1", "", func(s *Server) http.HandlerFunc { return s.handleDiagnoseGet }},
	{"turn", http.MethodPost, "/api/diagnose/runs/run-1/turns", `{"question":"and now?"}`, func(s *Server) http.HandlerFunc { return s.handleDiagnoseTurn }},
	{"stop", http.MethodPost, "/api/diagnose/runs/run-1/stop", "", func(s *Server) http.HandlerFunc { return s.handleDiagnoseStop }},
	{"stream", http.MethodGet, "/api/diagnose/runs/run-1/stream", "", func(s *Server) http.HandlerFunc { return s.handleDiagnoseRunStream }},
	{"clear history", http.MethodPost, "/api/diagnose/history/clear", "", func(s *Server) http.HandlerFunc { return s.handleDiagnoseHistoryClear }},
}

func aiRequest(method, host, path, body string) *http.Request {
	return httptest.NewRequest(method, "http://"+host+path, strings.NewReader(body))
}

type agentsAnswer struct {
	Agents         []json.RawMessage `json:"agents"`
	Enabled        bool              `json:"enabled"`
	Eligible       bool              `json:"eligible"`
	SharedListener bool              `json:"sharedListener"`
}

// serveAI calls handler as a direct request, or as one that arrived through the
// Radar Hub tunnel.
func serveAI(handler http.HandlerFunc, req *http.Request, tunnel bool) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h := http.Handler(handler)
	if tunnel {
		h = cloud.AuthenticatedTunnelHandler(h)
	}
	h.ServeHTTP(rec, req)
	return rec
}

func listAgentsAt(t *testing.T, s *Server, host string, tunnel bool) agentsAnswer {
	t.Helper()
	rec := serveAI(s.handleListAgents, aiRequest(http.MethodGet, host, "/api/agents", ""), tunnel)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/agents = %d %s, want 200", rec.Code, rec.Body.String())
	}
	var answer agentsAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	return answer
}

// A caller without a browser sends no Origin, so the same-origin guard lets it
// through. The network rule must refuse it before consent is recorded or any
// agent CLI runs, whether the request names a non-loopback Host or Radar
// itself listens beyond loopback (where a loopback Host can be spoofed). A Radar
// Hub user reaching this Radar through the tunnel is refused the same way, as
// the local terminal refuses them.
func TestAIInvestigationsRefusedFromTheNetwork(t *testing.T) {
	for _, tc := range []struct {
		name          string
		listenAddress string
		host          string
		tunnel        bool
		// Whether the UI tells the user to restart Radar on loopback; a Hub
		// user can't, and a loopback listener needs no restart.
		restartAdvice bool
	}{
		{"non-loopback Host on a loopback listener", DefaultListenAddress, "192.0.2.10:9280", false, false},
		{"shared listener", AllInterfacesAddress, "192.0.2.10:9280", false, true},
		{"loopback Host on a shared listener", AllInterfacesAddress, "127.0.0.1:9280", false, true},
		{"Radar Hub tunnel", DefaultListenAddress, "127.0.0.1:9280", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, marker := aiNetworkTestServer(t)
			// The engine is already running, so the refusal can't come from
			// it being off.
			s.listenAddress = tc.listenAddress

			agents := listAgentsAt(t, s, tc.host, tc.tunnel)
			if agents.Eligible || agents.Enabled || agents.SharedListener != tc.restartAdvice || len(agents.Agents) != 0 {
				t.Errorf("GET /api/agents = %+v, want off, sharedListener %v, no agents listed", agents, tc.restartAdvice)
			}
			for _, ep := range aiEndpoints {
				rec := serveAI(ep.handler(s), aiRequest(ep.method, tc.host, ep.path, ep.body), tc.tunnel)
				if rec.Code != http.StatusForbidden {
					t.Errorf("%s = %d %s, want 403", ep.name, rec.Code, rec.Body.String())
				}
			}
			if config.AIConsentGiven("claude:full-local") {
				t.Error("consent was recorded")
			}
			if _, err := os.Stat(marker); err == nil {
				t.Error("the agent CLI ran")
			}
		})
	}
}

func TestSharedListenerNeverStartsTheAIEngine(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	bin := filepath.Join(home, "claude")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RADAR_AI_CLI_BIN", bin)
	mcp := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	for _, address := range []string{AllInterfacesAddress, "192.0.2.10", "::"} {
		s := &Server{
			listenAddress:           address,
			authConfig:              auth.Config{Mode: "none"},
			mcpHandler:              mcp,
			mcpInvestigationHandler: mcp,
			aiInvestigationRefs:     investigationrefs.NewRegistry(),
		}
		s.refreshAIEngine(t.Context())
		if runs := s.aiRunManager(); runs != nil {
			runs.Shutdown()
			t.Errorf("listen address %q started the AI engine", address)
		}
	}
}

// Signing in is what turns investigations off for a team Radar behind a
// hostname, so telling its users to restart on loopback would send them
// nowhere.
func TestAIRestartAdviceOnlyWhenItIsTheReason(t *testing.T) {
	s, _ := aiNetworkTestServer(t)
	s.listenAddress = AllInterfacesAddress
	s.authConfig = auth.Config{Mode: "proxy"}
	if got := listAgentsAt(t, s, "radar.example.com", false); got.SharedListener || got.Eligible {
		t.Errorf("auth on: GET /api/agents = %+v, want off with no restart advice", got)
	}
	s.authConfig = auth.Config{Mode: "none"}
	s.mcpInvestigationHandler = nil
	if got := listAgentsAt(t, s, "192.0.2.10:9280", false); got.SharedListener || got.Eligible {
		t.Errorf("MCP off: GET /api/agents = %+v, want off with no restart advice", got)
	}
}

func TestAIInvestigationsAvailableOnLoopback(t *testing.T) {
	s, marker := aiNetworkTestServer(t)
	for _, host := range []string{"127.0.0.1:9280", "localhost:9280", "[::1]:9280"} {
		agents := listAgentsAt(t, s, host, false)
		if !agents.Eligible || !agents.Enabled || agents.SharedListener || len(agents.Agents) == 0 {
			t.Errorf("%s: GET /api/agents = %+v, want investigations on", host, agents)
		}
	}
	rec := httptest.NewRecorder()
	s.handleDiagnoseConsent(rec, aiRequest(http.MethodPost, "127.0.0.1:9280", "/api/diagnose/consent", `{"surface":"claude:full-local"}`))
	if rec.Code != http.StatusOK || !config.AIConsentGiven("claude:full-local") {
		t.Fatalf("consent over loopback = %d %s, want it recorded", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	s.handleDiagnoseList(rec, aiRequest(http.MethodGet, "127.0.0.1:9280", "/api/diagnose/runs", ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("run list over loopback = %d %s, want 200", rec.Code, rec.Body.String())
	}
	// Agent detection may have run the CLI already; only the run counts here.
	if err := os.Remove(marker); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	s.handleDiagnoseStart(rec, aiRequest(http.MethodPost, "127.0.0.1:9280", "/api/diagnose/runs", `{"question":"why is it down?","agent":"claude","profile":"full-local"}`))
	if rec.Code >= 300 {
		t.Fatalf("start over loopback = %d %s, want the run started", rec.Code, rec.Body.String())
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the run started over loopback, but the agent CLI never ran")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
