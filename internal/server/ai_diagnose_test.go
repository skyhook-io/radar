package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/skyhook-io/radar/internal/ai"
	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/config"
	"github.com/skyhook-io/radar/internal/investigationrefs"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/settings"
)

func TestCanonicalDiagnoseTargetWithoutCache(t *testing.T) {
	k8s.ResetResourceCache()
	t.Cleanup(func() {
		if err := k8s.InitTestResourceCache(testFakeClient); err != nil {
			t.Fatalf("restore package fixture cache: %v", err)
		}
	})

	tests := []struct {
		name      string
		kind      string
		group     string
		wantKind  string
		wantGroup string
	}{
		{name: "plural built-in from resource view", kind: "deployments", wantKind: "Deployment", wantGroup: "apps"},
		{name: "singular built-in from issue", kind: "Deployment", wantKind: "Deployment", wantGroup: "apps"},
		{name: "built-in alias", kind: "svc", wantKind: "Service", wantGroup: ""},
		{name: "mixed-case explicit built-in group", kind: "deployment", group: "Apps", wantKind: "Deployment", wantGroup: "apps"},
		{name: "explicit colliding CRD group", kind: "Service", group: "Serving.Knative.Dev", wantKind: "Service", wantGroup: "serving.knative.dev"},
		{name: "explicit custom workload", kind: "Rollout", group: "Argoproj.IO", wantKind: "Rollout", wantGroup: "argoproj.io"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			kind, group := canonicalDiagnoseTarget(t.Context(), tt.kind, tt.group, "prod", "checkout")
			if kind != tt.wantKind || group != tt.wantGroup {
				t.Fatalf("canonicalDiagnoseTarget(%q, %q) = (%q, %q), want (%q, %q)",
					tt.kind, tt.group, kind, group, tt.wantKind, tt.wantGroup)
			}
		})
	}
}

func TestDiagnoseExplanationRejectsMixedIntent(t *testing.T) {
	for _, body := range []string{
		`{"explainAssessment":2,"question":"something else"}`,
		`{"explainAssessment":2,"apply":true,"fix":"delete something"}`,
		`{"explainAssessment":2,"verify":true,"question":"recheck"}`,
		`{"explainAssessment":2,"fix":"another operation"}`,
		`{"explainAssessment":0}`,
		`{"explainAssessment":-1}`,
	} {
		t.Run(body, func(t *testing.T) {
			s := &Server{listenAddress: DefaultListenAddress, aiDiagnoser: &ai.Diagnoser{}, aiRuns: &ai.RunManager{}}
			req := httptest.NewRequest(http.MethodPost, "http://localhost/api/diagnose/runs/run-1/turns", strings.NewReader(body))
			rctx := chi.NewRouteContext()
			rctx.URLParams.Add("id", "run-1")
			req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
			response := httptest.NewRecorder()
			s.handleDiagnoseTurn(response, req)
			if response.Code != http.StatusBadRequest {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
		})
	}
}

func TestHandleDiagnoseTurnRejectsApplyAndVerify(t *testing.T) {
	m := ai.NewRunManager(nil, func() string { return "localhost:9280" }, "", func() string { return "fake-test" }, nil)
	t.Cleanup(m.Shutdown)
	s := &Server{listenAddress: DefaultListenAddress, aiRuns: m}
	body := bytes.NewBufferString(`{"apply":true,"verify":true,"fix":"scale to 2"}`)
	req := httptest.NewRequest(http.MethodPost, "http://localhost/api/diagnose/runs/run-1/turns", body)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", "run-1")
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	recorder := httptest.NewRecorder()

	s.handleDiagnoseTurn(recorder, req)

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "apply and verify cannot be requested together") {
		t.Fatalf("response did not explain invalid modes: %s", recorder.Body.String())
	}
}

func TestHandleDiagnoseTurnRejectsBlankVerification(t *testing.T) {
	m := ai.NewRunManager(nil, func() string { return "localhost:9280" }, "", func() string { return "fake-test" }, nil)
	t.Cleanup(m.Shutdown)
	s := &Server{listenAddress: DefaultListenAddress, aiRuns: m}
	body := bytes.NewBufferString(`{"question":"  ","verify":true}`)
	req := httptest.NewRequest(http.MethodPost, "http://localhost/api/diagnose/runs/run-1/turns", body)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", "run-1")
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	recorder := httptest.NewRecorder()

	s.handleDiagnoseTurn(recorder, req)

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "verification requires a question") {
		t.Fatalf("response did not explain blank verification: %s", recorder.Body.String())
	}
}

// TestListAgents_Eligible pins the eligibility signal that drives the UI's
// "install an agent to enable this" nudge: true only when the deployment mode
// supports local BYO-agent diagnosis (no proxy/OIDC auth AND /mcp mounted) —
// the same gate the boot-time engine init uses.
func TestListAgents_Eligible(t *testing.T) {
	mcp := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	cases := []struct {
		name       string
		mode       string
		operator   bool
		mcp        http.Handler
		want       bool
		wantReason string
	}{
		{"local mode + mcp mounted", "none", false, mcp, true, ""},
		{"auth enabled", "proxy", false, mcp, false, "shared"},
		{"operator-managed, auth off", "none", true, mcp, false, "shared"},
		{"mcp disabled", "none", false, nil, false, "no-mcp"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.operator {
				settings.SetOperatorConfig(&settings.OperatorConfig{Version: 1})
				t.Cleanup(func() { settings.SetOperatorConfig(nil) })
			}
			s := &Server{
				listenAddress:           DefaultListenAddress,
				authConfig:              auth.Config{Mode: c.mode},
				mcpHandler:              c.mcp,
				mcpInvestigationHandler: c.mcp,
				aiInvestigationRefs:     investigationrefs.NewRegistry(),
			}
			rec := httptest.NewRecorder()
			s.handleListAgents(rec, httptest.NewRequest(http.MethodGet, "http://localhost/api/agents", nil))
			var resp struct {
				Eligible          bool   `json:"eligible"`
				UnavailableReason string `json:"unavailableReason"`
			}
			if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if resp.Eligible != c.want {
				t.Errorf("eligible = %v, want %v", resp.Eligible, c.want)
			}
			if resp.UnavailableReason != c.wantReason {
				t.Errorf("unavailableReason = %q, want %q", resp.UnavailableReason, c.wantReason)
			}
		})
	}
}

// TestListAgents_NoneInstalledIsAnEmptyList pins the wire shape a machine with
// no agent CLI gets: an empty array, never null.
func TestListAgents_NoneInstalledIsAnEmptyList(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", "")
	t.Setenv("LOCALAPPDATA", "")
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
	rec := httptest.NewRecorder()
	s.handleListAgents(rec, httptest.NewRequest(http.MethodGet, "http://localhost/api/agents", nil))
	var resp struct {
		Agents json.RawMessage `json:"agents"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	// Detection also probes fixed system directories, so a machine with a CLI
	// in /usr/local/bin returns a populated list here. Either way, never null.
	if string(resp.Agents) == "null" {
		t.Fatal(`agents encoded as null, want an array ("[]" when nothing is installed)`)
	}
}

// The UI names RADAR_AI_CLI_BIN only when the server says it is set; an
// embedding host that never sends the field must not get that explanation.
func TestListAgents_ReportsTheCLIOverride(t *testing.T) {
	for _, value := range []string{"", "/opt/typo/claude"} {
		t.Setenv("RADAR_AI_CLI_BIN", value)
		s := &Server{listenAddress: DefaultListenAddress, authConfig: auth.Config{Mode: "proxy"}}
		rec := httptest.NewRecorder()
		s.handleListAgents(rec, httptest.NewRequest(http.MethodGet, "http://localhost/api/agents", nil))
		var resp struct {
			CLIOverride bool `json:"cliOverride"`
		}
		if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if want := value != ""; resp.CLIOverride != want {
			t.Errorf("RADAR_AI_CLI_BIN=%q: cliOverride = %v, want %v", value, resp.CLIOverride, want)
		}
	}
}

// TestConsentMachineScoped pins the shared consent store: recording via the
// endpoint's config path must be visible to currentConsents (what /api/agents
// reports to the panel AND what the CLI reads) — one acknowledgment covers
// both surfaces' checks, per disclosure surface.
func TestConsentMachineScoped(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if c := currentConsents(); c["codex:safeguarded"] || c["codex:full-local"] {
		t.Fatalf("fresh HOME must have no consent, got %v", c)
	}
	if err := config.RecordAIConsent("codex:safeguarded"); err != nil {
		t.Fatal(err)
	}
	c := currentConsents()
	if !c["codex:safeguarded"] || c["codex:full-local"] {
		t.Fatalf("safeguarded consent must not cover full-local: %v", c)
	}
	if c["claude:safeguarded"] {
		t.Fatalf("Codex consent must not cover Claude's distinct disclosure: %v", c)
	}
	// A stale (older-version) acknowledgment must not count.
	if _, err := config.Update(func(c *config.Config) {
		c.AIConsent["codex:full-local"] = "v0"
	}); err != nil {
		t.Fatal(err)
	}
	if currentConsents()["codex:full-local"] {
		t.Fatal("an older disclosure version must not satisfy consent")
	}
}

func TestEveryAgentConsentSurfaceHasAVersion(t *testing.T) {
	for _, surface := range ai.AllConsentSurfaces() {
		if config.AIConsentVersion(surface) == "" {
			t.Errorf("consent surface %q has no disclosure version", surface)
		}
	}
}

func TestMergeDetectedWithDrivableUsesTheActualBackendSet(t *testing.T) {
	detected := []ai.AgentInfo{
		{Name: "claude", Supported: true, Profiles: ai.ProfilesFor("claude")},
		{Name: "codex", Supported: true, Profiles: ai.ProfilesFor("codex")},
	}
	drivable := []ai.AgentInfo{
		{Name: "codex", Path: "/override/codex", Present: true, Supported: true, Profiles: ai.ProfilesFor("codex")},
		{Name: "cursor-agent", Path: "/override/cursor-agent", Present: true, Supported: true, Profiles: ai.ProfilesFor("cursor-agent")},
	}

	got := mergeDetectedWithDrivable(detected, drivable)
	if got[0].Name != "claude" || got[0].Supported || len(got[0].Profiles) != 0 {
		t.Fatalf("PATH-only Claude must not be advertised as drivable: %+v", got[0])
	}
	if got[1].Name != "codex" || !got[1].Supported || got[1].Path != "/override/codex" {
		t.Fatalf("Codex must use the actual backend metadata: %+v", got[1])
	}
	if len(got) != 3 || got[2].Name != "cursor-agent" || !got[2].Supported {
		t.Fatalf("an override-only backend must still be advertised: %+v", got)
	}
}

func TestParseDiagnoseQuestionNormalizesScope(t *testing.T) {
	question, namespaces, lookBack, msg := parseDiagnoseQuestion("  checkout is slow \n", []string{" shop", "payments", "shop"}, "1h")
	if msg != "" || question != "checkout is slow" || lookBack != "1h" || !slices.Equal(namespaces, []string{"shop", "payments"}) {
		t.Fatalf("got %q %v %q %q", question, namespaces, lookBack, msg)
	}
	if _, _, _, msg := parseDiagnoseQuestion("", nil, ""); msg != "" {
		t.Fatalf("a resource-only run has no question to validate: %q", msg)
	}
	many := make([]string, maxDiagnoseNamespaces+1)
	for i := range many {
		many[i] = fmt.Sprintf("ns-%d", i)
	}
	if _, _, _, msg := parseDiagnoseQuestion("why?", many, ""); msg == "" {
		t.Fatal("more namespaces than the cap must be refused")
	}
}

func TestParseDiagnoseAskedAt(t *testing.T) {
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	if got, msg := parseDiagnoseAskedAt("", "why?", now); msg != "" || !got.IsZero() {
		t.Fatalf("empty means now: %v %q", got, msg)
	}
	if got, msg := parseDiagnoseAskedAt("2026-10-27T09:30:00+02:00", "why?", now); msg != "" || !got.Equal(time.Date(2026, 10, 27, 7, 30, 0, 0, time.UTC)) {
		t.Fatalf("an earlier asking time is kept: %v %q", got, msg)
	}
	for name, raw := range map[string]string{
		"not a time": "yesterday",
		"future":     "2026-10-29T12:00:00Z",
		"too old":    "2026-08-01T12:00:00Z",
	} {
		if _, msg := parseDiagnoseAskedAt(raw, "why?", now); msg == "" {
			t.Errorf("%s: %q must be refused", name, raw)
		}
	}
	if _, msg := parseDiagnoseAskedAt("2026-10-27T09:30:00Z", "", now); msg == "" {
		t.Fatal("askedAt without a question must be refused")
	}
}
