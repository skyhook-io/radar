package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/config"
	"github.com/skyhook-io/radar/internal/connectionruntime"
	"github.com/skyhook-io/radar/pkg/argoapi"
)

// fakeArgoCDServer accepts "good-token" (and no token) and rejects the rest.
func fakeArgoCDServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/version", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"Version": "v2.13.0"}`))
	})
	mux.HandleFunc("/api/v1/session/userinfo", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer good-token" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error": "invalid session", "message": "token is expired"}`))
			return
		}
		_, _ = w.Write([]byte(`{"loggedIn": true, "username": "admin"}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// TestArgoCDStatus pins the Settings Overview status endpoint: unconfigured
// reports configured/connected false, and a probed connection reports both true
// plus the resolved address.
func TestArgoCDStatus(t *testing.T) {
	s := setupArgoCDTest(t)

	var out struct {
		Configured bool   `json:"configured"`
		Connected  bool   `json:"connected"`
		Address    string `json:"address"`
	}
	getStatus := func() {
		rec := httptest.NewRecorder()
		s.handleArgoCDStatus(rec, httptest.NewRequest(http.MethodGet, "/api/integrations/argocd/status", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status code = %d, want 200; body = %s", rec.Code, rec.Body.String())
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode: %v", err)
		}
	}

	getStatus()
	if out.Configured || out.Connected {
		t.Fatalf("unconfigured: configured=%v connected=%v, want false/false", out.Configured, out.Connected)
	}

	srv := fakeArgoCDServer(t)
	currentTestIntegrations().ArgoCD.SetConfig(srv.URL, "good-token", false, true)
	if err := currentTestIntegrations().ArgoCD.Probe(context.Background()); err != nil {
		t.Fatalf("probe: %v", err)
	}

	getStatus()
	if !out.Configured || !out.Connected {
		t.Fatalf("connected: configured=%v connected=%v, want true/true", out.Configured, out.Connected)
	}
	if out.Address != srv.URL {
		t.Fatalf("address = %q, want %q", out.Address, srv.URL)
	}
}

func TestArgoCDStatusExplainsNameOnlyTokenBinding(t *testing.T) {
	t.Setenv("RADAR_CLOUD_MODE", "false")
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	s := setupArgoCDTest(t)
	currentTestIntegrations().ArgoCD.RestoreConfig("", "legacy-token", false, "prod", "")

	var out struct {
		Configured bool   `json:"configured"`
		Connected  bool   `json:"connected"`
		Connecting bool   `json:"connecting"`
		Reason     string `json:"reason"`
	}
	rec := httptest.NewRecorder()
	s.handleArgoCDStatus(rec, httptest.NewRequest(http.MethodGet, "/api/integrations/argocd/status", nil))
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !out.Configured || out.Connected || out.Connecting || !strings.Contains(out.Reason, "explicit server URL") {
		t.Fatalf("local status = %+v, want explicit server URL guidance", out)
	}

	s.authConfig = auth.Config{Mode: "proxy"}
	rec = httptest.NewRecorder()
	s.handleArgoCDStatus(rec, httptest.NewRequest(http.MethodGet, "/api/integrations/argocd/status", nil))
	out = struct {
		Configured bool   `json:"configured"`
		Connected  bool   `json:"connected"`
		Connecting bool   `json:"connecting"`
		Reason     string `json:"reason"`
	}{}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !out.Configured || out.Connected || out.Connecting || !strings.Contains(out.Reason, "RADAR_ARGOCD_URL") {
		t.Fatalf("operator status = %+v, want RADAR_ARGOCD_URL guidance", out)
	}
}

// setupArgoCDTest isolates the on-disk config and the live argocd manager.
func setupArgoCDTest(t *testing.T) *Server {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	return serverWithTestIntegrations(t, connectionruntime.Settings{})
}

func putArgoCD(t *testing.T, s *Server, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/api/integrations/argocd", strings.NewReader(body))
	w := httptest.NewRecorder()
	s.handleApplyArgoCDConfig(w, req)
	return w
}

func TestApplySameArgoCDConfigReplacesMemberInBackoff(t *testing.T) {
	s := setupArgoCDTest(t)
	var ready atomic.Bool
	var reads atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !ready.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if r.URL.Path == "/api/version" {
			_, _ = w.Write([]byte(`{"Version":"v3.0.0"}`))
			return
		}
		reads.Add(1)
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer backend.Close()
	editTestIntegrations(t, s, func(settings *connectionruntime.Settings) { settings.ArgoCD.URL = backend.URL })
	previous := currentTestIntegrations()
	query := argoapi.ManagedResourcesQuery{AppNamespace: "argocd", AppName: "demo"}
	deadline := time.Now().Add(3 * time.Second)
	for {
		_, err := previous.ArgoCD.ManagedResourcesCached(t.Context(), query)
		if err != nil && strings.Contains(err.Error(), "retry throttled") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("live member did not enter backoff: %v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	ready.Store(true)
	w := putArgoCD(t, s, `{"argoCdUrl":"`+backend.URL+`"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	after := currentTestIntegrations()
	if after.ArgoCD == previous.ArgoCD || after.Metrics != previous.Metrics || after.Cost != previous.Cost || after.Traffic != previous.Traffic {
		t.Fatal("save should replace only the Argo CD member")
	}
	if _, err := after.ArgoCD.ManagedResourcesCached(t.Context(), query); err != nil || reads.Load() != 1 {
		t.Fatalf("next read did not reach Argo CD: %v, reads=%d", err, reads.Load())
	}
}

func TestApplyArgoCDConfig_ReplaceToken(t *testing.T) {
	s := setupArgoCDTest(t)
	srv := fakeArgoCDServer(t)

	w := putArgoCD(t, s, `{"argoCdUrl": "`+srv.URL+`", "argoCdToken": "good-token"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}

	var resp struct {
		Connected bool   `json:"connected"`
		Address   string `json:"address"`
		TokenSet  bool   `json:"tokenSet"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Connected || resp.Address != srv.URL || !resp.TokenSet {
		t.Errorf("resp = %+v", resp)
	}

	saved := config.Load()
	if saved.ArgoCDToken != "good-token" || saved.ArgoCDURL != srv.URL {
		t.Errorf("persisted config = %+v", saved)
	}
}

func TestApplyArgoCDConfig_PreserveTokenWhenAbsent(t *testing.T) {
	s := setupArgoCDTest(t)
	srv := fakeArgoCDServer(t)

	// Stored URL matches the URL being re-submitted — the real round-trip
	// case (same origin, redacted token omitted).
	if _, err := config.Update(func(c *config.Config) {
		c.ArgoCDURL = srv.URL
		c.ArgoCDToken = "good-token"
	}); err != nil {
		t.Fatal(err)
	}

	// No argoCdToken key at all — the GET-redaction round-trip case.
	w := putArgoCD(t, s, `{"argoCdUrl": "`+srv.URL+`"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	if got := config.Load().ArgoCDToken; got != "good-token" {
		t.Errorf("token = %q, want preserved good-token", got)
	}
}

// TestApplyArgoCDConfig_RejectsTokenReuseOnOriginChange pins the critical
// invariant: a stored token is never forwarded to a different Argo origin. A
// URL change without a re-supplied token is rejected, and neither the running
// client nor disk sends the old token to the new host.
func TestApplyArgoCDConfig_RejectsTokenReuseOnOriginChange(t *testing.T) {
	s := setupArgoCDTest(t)
	srv := fakeArgoCDServer(t)

	if _, err := config.Update(func(c *config.Config) {
		c.ArgoCDURL = srv.URL
		c.ArgoCDToken = "good-token"
	}); err != nil {
		t.Fatal(err)
	}

	// Change only the URL (to a different host), omit the token → must reject.
	w := putArgoCD(t, s, `{"argoCdUrl": "https://attacker.example.com"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body = %s", w.Code, w.Body.String())
	}
	if got := config.Load().ArgoCDURL; got != srv.URL {
		t.Errorf("URL = %q, want unchanged %q (nothing persisted)", got, srv.URL)
	}
	if got := config.Load().ArgoCDToken; got != "good-token" {
		t.Errorf("token = %q, want unchanged", got)
	}
}

func TestApplyArgoCDConfig_ClearToken(t *testing.T) {
	s := setupArgoCDTest(t)
	srv := fakeArgoCDServer(t)

	if _, err := config.Update(func(c *config.Config) {
		c.ArgoCDToken = "good-token"
	}); err != nil {
		t.Fatal(err)
	}

	w := putArgoCD(t, s, `{"argoCdUrl": "`+srv.URL+`", "argoCdToken": ""}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	if got := config.Load().ArgoCDToken; got != "" {
		t.Errorf("token = %q, want cleared", got)
	}
}

func TestApplyArgoCDConfig_ProbeFailPersistsNothing(t *testing.T) {
	s := setupArgoCDTest(t)

	if _, err := config.Update(func(c *config.Config) {
		c.ArgoCDURL = "https://old.example.com"
		c.ArgoCDToken = "old-token"
	}); err != nil {
		t.Fatal(err)
	}

	// Supply a token so the request reaches the probe (a reused token against a
	// new origin is rejected earlier — that path has its own test).
	w := putArgoCD(t, s, `{"argoCdUrl": "http://127.0.0.1:1", "argoCdToken": "new-token"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body = %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "unreachable") {
		t.Errorf("body = %s, want unreachable message", w.Body.String())
	}

	saved := config.Load()
	if saved.ArgoCDURL != "https://old.example.com" || saved.ArgoCDToken != "old-token" {
		t.Errorf("config changed after failed probe: %+v", saved)
	}
}

func TestApplyArgoCDConfig_TokenInvalidDistinctMessage(t *testing.T) {
	s := setupArgoCDTest(t)
	srv := fakeArgoCDServer(t)

	w := putArgoCD(t, s, `{"argoCdUrl": "`+srv.URL+`", "argoCdToken": "bad-token"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body = %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "rejected the token") {
		t.Errorf("body = %s, want token-rejection message", w.Body.String())
	}
	if strings.Contains(w.Body.String(), "unreachable") {
		t.Errorf("token rejection must not read as unreachable: %s", w.Body.String())
	}
	if got := config.Load().ArgoCDToken; got != "" {
		t.Errorf("token persisted after failed probe: %q", got)
	}
}

func TestApplyArgoCDConfig_RejectsTokenWithoutURL(t *testing.T) {
	s := setupArgoCDTest(t)
	for _, body := range []string{
		`{"argoCdToken": "secret-token"}`,
		`{"argoCdUrl": "   ", "argoCdToken": "secret-token"}`,
	} {
		w := putArgoCD(t, s, body)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("body %s: status = %d, want 400; resp = %s", body, w.Code, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), "explicit server URL") {
			t.Fatalf("body %s: resp = %s, want explicit server URL guidance", body, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "secret-token") {
			t.Fatalf("body %s: response echoed token: %s", body, w.Body.String())
		}
		if saved := config.Load(); saved.ArgoCDToken != "" || saved.ArgoCDURL != "" {
			t.Fatalf("rejected config persisted: %+v", saved)
		}
	}

	// Clearing the URL while reusing a previously saved token must also reject
	// without modifying the persisted config.
	srv := fakeArgoCDServer(t)
	if _, err := config.Update(func(c *config.Config) {
		c.ArgoCDURL = srv.URL
		c.ArgoCDToken = "good-token"
	}); err != nil {
		t.Fatal(err)
	}
	w := putArgoCD(t, s, `{"argoCdUrl": ""}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "explicit server URL") {
		t.Fatalf("clearing URL with retained token: status=%d body=%s", w.Code, w.Body.String())
	}
	if saved := config.Load(); saved.ArgoCDURL != srv.URL || saved.ArgoCDToken != "good-token" {
		t.Fatalf("persisted config changed after rejected clear-URL: %+v", saved)
	}
}

func TestApplyArgoCDConfig_InvalidURL(t *testing.T) {
	s := setupArgoCDTest(t)
	w := putArgoCD(t, s, `{"argoCdUrl": "not a url"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", w.Code)
	}
}

// TestApplyArgoCDConfig_RejectsCredentialBearingURL pins that the PUT applies the
// same strict validation as the env input — a URL embedding userinfo (or a query)
// is rejected, so it can't be persisted and later surfaced in GET /api/config.
func TestApplyArgoCDConfig_RejectsCredentialBearingURL(t *testing.T) {
	s := setupArgoCDTest(t)
	for _, bad := range []string{
		`{"argoCdUrl": "https://user:pass@argocd.example.com"}`,
		`{"argoCdUrl": "https://argocd.example.com/api?token=secret"}`,
	} {
		w := putArgoCD(t, s, bad)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("body %s: status = %d, want 400", bad, w.Code)
		}
		if saved := config.Load(); saved.ArgoCDURL != "" {
			t.Fatalf("a rejected URL must not be persisted, got %q", saved.ArgoCDURL)
		}
	}
}

// TestApplyArgoCDConfig_RefusedWhenEnvManaged pins the read-only invariant: an
// environment-provisioned integration refuses UI edits with 409, so a Settings
// change can't silently no-op against the declarative source of truth.
func TestApplyArgoCDConfig_RefusedWhenEnvManaged(t *testing.T) {
	s := setupArgoCDTest(t)
	editTestIntegrations(t, s, func(cfg *connectionruntime.Settings) {
		cfg.ArgoEnv = true
		cfg.ArgoCD = argoapi.Connection{URL: "https://argocd.example.com", Token: "env-token", InsecureTLS: false}
	})

	w := putArgoCD(t, s, `{"argoCdUrl": "https://other.example.com", "argoCdToken": "new-token"}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409 when env-managed; body = %s", w.Code, w.Body.String())
	}
}

// TestGetConfigReflectsEnvManaged pins that the config endpoint surfaces the
// effective env URL/TLS (not stale disk values) and the env-managed + token-set
// signals, all without leaking the token.
func TestGetConfigReflectsEnvManaged(t *testing.T) {
	s := setupArgoCDTest(t)

	// Stale disk config that env-managed mode must override in the response.
	if _, err := config.Update(func(c *config.Config) {
		c.ArgoCDURL = "https://disk.example.com"
		c.ArgoCDInsecureTLS = false
	}); err != nil {
		t.Fatal(err)
	}
	editTestIntegrations(t, s, func(cfg *connectionruntime.Settings) {
		cfg.ArgoEnv = true
		cfg.ArgoCD = argoapi.Connection{URL: "https://env.example.com", Token: "env-token", InsecureTLS: true}
	})

	req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
	w := httptest.NewRecorder()
	s.handleGetConfig(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	if strings.Contains(w.Body.String(), "env-token") {
		t.Error("GET /api/config leaked the env-managed Argo CD token")
	}

	var resp struct {
		File             config.Config `json:"file"`
		ArgoCDTokenSet   bool          `json:"argoCdTokenSet"`
		ArgoCDEnvManaged bool          `json:"argoCdEnvManaged"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.ArgoCDEnvManaged {
		t.Error("argoCdEnvManaged should be true when provisioned from the environment")
	}
	if !resp.ArgoCDTokenSet {
		t.Error("argoCdTokenSet should be true when env-managed")
	}
	if resp.File.ArgoCDURL != "https://env.example.com" || !resp.File.ArgoCDInsecureTLS {
		t.Errorf("config should reflect the effective env endpoint, got url=%q insecure=%v",
			resp.File.ArgoCDURL, resp.File.ArgoCDInsecureTLS)
	}
}

// TestGetConfigSurfacesEnvError pins that a failed env provisioning surfaces the
// reason (argoCdEnvError) with env-managed=true and tokenSet=false — so the UI
// shows an error state instead of a phantom "configured", and the stale disk URL
// is not presented as the effective endpoint.
func TestGetConfigSurfacesEnvError(t *testing.T) {
	s := setupArgoCDTest(t)

	// Stale disk config with BOTH a URL and a token — neither may surface in the
	// errored state (the token must not even flip argoCdTokenSet).
	if _, err := config.Update(func(c *config.Config) {
		c.ArgoCDURL = "https://stale.example.com"
		c.ArgoCDToken = "stale-disk-token"
	}); err != nil {
		t.Fatal(err)
	}
	editTestIntegrations(t, s, func(cfg *connectionruntime.Settings) {
		cfg.ArgoEnv = true
		cfg.ArgoError = errors.New("invalid RADAR_ARGOCD_URL: must include a host")
	})

	req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
	w := httptest.NewRecorder()
	s.handleGetConfig(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}

	var resp struct {
		File             config.Config `json:"file"`
		ArgoCDTokenSet   bool          `json:"argoCdTokenSet"`
		ArgoCDEnvManaged bool          `json:"argoCdEnvManaged"`
		ArgoCDEnvError   string        `json:"argoCdEnvError"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.ArgoCDEnvManaged || resp.ArgoCDEnvError == "" {
		t.Errorf("errored env provisioning should surface envManaged=true + a reason, got managed=%v err=%q",
			resp.ArgoCDEnvManaged, resp.ArgoCDEnvError)
	}
	if resp.ArgoCDTokenSet {
		t.Error("argoCdTokenSet must be false in the errored state (no token)")
	}
	if resp.File.ArgoCDURL == "https://stale.example.com" {
		t.Error("the stale disk URL must not be presented as the effective endpoint")
	}
}

// TestApplyArgoCDConfig_RefusedWhenEnvErrored pins that the read-only invariant
// holds even when env provisioning failed — a UI edit still can't override the
// declarative (broken) config; the operator must fix the deployment.
func TestApplyArgoCDConfig_RefusedWhenEnvErrored(t *testing.T) {
	s := setupArgoCDTest(t)
	editTestIntegrations(t, s, func(cfg *connectionruntime.Settings) { cfg.ArgoEnv = true; cfg.ArgoError = errors.New("some reason") })

	w := putArgoCD(t, s, `{"argoCdUrl": "https://other.example.com", "argoCdToken": "new-token"}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409 when env-managed (errored); body = %s", w.Code, w.Body.String())
	}
}

func TestGetConfigRedactsArgoCDToken(t *testing.T) {
	s := setupArgoCDTest(t)

	if _, err := config.Update(func(c *config.Config) {
		c.ArgoCDURL = "https://argocd.example.com"
		c.ArgoCDToken = "super-secret"
	}); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
	w := httptest.NewRecorder()
	s.handleGetConfig(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}

	body := w.Body.String()
	if strings.Contains(body, "super-secret") {
		t.Error("GET /api/config leaked the Argo CD token")
	}

	var resp struct {
		File           config.Config `json:"file"`
		ArgoCDTokenSet bool          `json:"argoCdTokenSet"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.File.ArgoCDToken != "" {
		t.Error("file.argoCdToken should be redacted")
	}
	if !resp.ArgoCDTokenSet {
		t.Error("argoCdTokenSet should be true when a token is configured")
	}
	if resp.File.ArgoCDURL != "https://argocd.example.com" {
		t.Errorf("argoCdUrl = %q, should not be redacted", resp.File.ArgoCDURL)
	}
}

func TestPutConfigPreservesArgoCDToken(t *testing.T) {
	s := setupArgoCDTest(t)

	if _, err := config.Update(func(c *config.Config) {
		c.ArgoCDToken = "super-secret"
	}); err != nil {
		t.Fatal(err)
	}

	// Full-replacement PUT without the (redacted) token — must not wipe it.
	req := httptest.NewRequest(http.MethodPut, "/api/config", strings.NewReader(`{"port": 9999}`))
	w := httptest.NewRecorder()
	s.handlePutConfig(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "super-secret") {
		t.Error("PUT /api/config response leaked the Argo CD token")
	}

	saved := config.Load()
	if saved.ArgoCDToken != "super-secret" {
		t.Errorf("token = %q, want preserved super-secret", saved.ArgoCDToken)
	}
	if saved.Port != 9999 {
		t.Errorf("Port = %d, want 9999", saved.Port)
	}
}

// TestPutConfigPreservesIntegrationFields pins that the startup-config PUT owns
// NONE of the live integration connection fields: a full-replacement PUT that
// carries different (or empty) prometheusUrl / argoCdUrl / argoCdInsecureTls
// must leave the stored integration config untouched. This is the guardrail
// against a startup Save racing an in-flight Apply/Connect and reverting — or
// clearing the token on — a live integration.
func TestPutConfigPreservesIntegrationFields(t *testing.T) {
	s := setupArgoCDTest(t)

	if _, err := config.Update(func(c *config.Config) {
		c.ArgoCDURL = "https://argo.internal:8080"
		c.ArgoCDToken = "tok"
		c.ArgoCDInsecureTLS = true
		c.ArgoCDTokenContext = "prod"
		c.ArgoCDTokenBinding = "kcb1_source"
		c.PrometheusURL = "http://prom.internal:9090"
		c.PrometheusHeaders = map[string]string{"Authorization": "Bearer disk"}
		c.PrometheusHeadersFromEnv = map[string]string{"X-Tenant": "env-tenant"}
	}); err != nil {
		t.Fatal(err)
	}

	// Startup PUT that echoes back stale/empty integration fields.
	req := httptest.NewRequest(http.MethodPut, "/api/config",
		strings.NewReader(`{"port": 9999, "argoCdUrl": "https://attacker.example", "prometheusUrl": ""}`))
	w := httptest.NewRecorder()
	s.handlePutConfig(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}

	saved := config.Load()
	if saved.ArgoCDURL != "https://argo.internal:8080" {
		t.Errorf("argoCdUrl = %q, want unchanged (integration-owned)", saved.ArgoCDURL)
	}
	if saved.ArgoCDToken != "tok" {
		t.Errorf("token = %q, want preserved (origin unchanged, not cleared)", saved.ArgoCDToken)
	}
	if !saved.ArgoCDInsecureTLS {
		t.Error("argoCdInsecureTls flipped by a startup PUT")
	}
	if saved.ArgoCDTokenContext != "prod" || saved.ArgoCDTokenBinding != "kcb1_source" {
		t.Errorf("Argo token binding changed: context=%q binding=%q", saved.ArgoCDTokenContext, saved.ArgoCDTokenBinding)
	}
	if saved.PrometheusURL != "http://prom.internal:9090" {
		t.Errorf("prometheusUrl = %q, want unchanged", saved.PrometheusURL)
	}
	if saved.PrometheusHeaders["Authorization"] != "Bearer disk" || saved.PrometheusHeadersFromEnv["X-Tenant"] != "env-tenant" {
		t.Errorf("Prometheus headers changed: disk=%v env=%v", saved.PrometheusHeaders, saved.PrometheusHeadersFromEnv)
	}
	if saved.Port != 9999 {
		t.Errorf("Port = %d, want the startup field applied", saved.Port)
	}
}

// A server that serves reads without a token shows as connected — and says
// so — only after a read has actually succeeded; a 401 on the same shape
// stays "not connected" so Settings never invites the user to rely on it.
func TestArgoCDStatus_AnonymousReadIsConnectedOnlyOnceItWorks(t *testing.T) {
	s := setupArgoCDTest(t)
	var allow bool
	mux := http.NewServeMux()
	mux.HandleFunc("/api/version", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"Version":"v3.5.2"}`)) })
	mux.HandleFunc("/api/v1/applications/billing", func(w http.ResponseWriter, r *http.Request) {
		if !allow {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"metadata":{"uid":"u1"},"status":{"resources":[]}}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	currentTestIntegrations().ArgoCD.SetConfig(srv.URL, "", false, false)

	var out struct {
		Connected bool `json:"connected"`
		Anonymous bool `json:"anonymous"`
	}
	getStatus := func() {
		rec := httptest.NewRecorder()
		s.handleArgoCDStatus(rec, httptest.NewRequest(http.MethodGet, "/api/integrations/argocd/status", nil))
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode: %v", err)
		}
	}
	q := argoapi.ApplicationQuery{AppName: "billing", AppNamespace: "argocd"}
	if err := currentTestIntegrations().ArgoCD.Probe(context.Background()); err != nil {
		t.Fatalf("connect: %v", err)
	}
	if _, err := currentTestIntegrations().ArgoCD.ApplicationHealthCached(context.Background(), q); err == nil {
		t.Fatal("refused read must fail")
	}
	getStatus()
	if out.Connected || out.Anonymous {
		t.Fatalf("refused anonymous read: status = %+v, want not connected", out)
	}
	allow = true
	currentTestIntegrations().ArgoCD.Reset()
	if err := currentTestIntegrations().ArgoCD.Probe(context.Background()); err != nil {
		t.Fatalf("reconnect: %v", err)
	}
	if _, err := currentTestIntegrations().ArgoCD.ApplicationHealthCached(context.Background(), q); err != nil {
		t.Fatalf("allowed read: %v", err)
	}
	getStatus()
	if !out.Connected || !out.Anonymous {
		t.Fatalf("allowed anonymous read: status = %+v, want connected+anonymous", out)
	}
}

// Settings sends people to "check Argo CD" when a configured connection
// doesn't deliver; the status must say what went wrong, in plain words.
func TestArgoCDStatus_ReportsWhyAConfiguredServerIsNotReachable(t *testing.T) {
	s := setupArgoCDTest(t)
	currentTestIntegrations().ArgoCD.SetConfig("http://127.0.0.1:1", "tok", false, true)
	_ = currentTestIntegrations().ArgoCD.Probe(context.Background())
	rec := httptest.NewRecorder()
	s.handleArgoCDStatus(rec, httptest.NewRequest(http.MethodGet, "/api/integrations/argocd/status", nil))
	var out struct {
		Configured bool   `json:"configured"`
		Connected  bool   `json:"connected"`
		Reason     string `json:"reason"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !out.Configured || out.Connected || !strings.Contains(out.Reason, "the server couldn't be reached") {
		t.Fatalf("status = %+v, want a plain reason for the failed connection", out)
	}
}

// While the first connection is being made, Settings says so instead of
// "Not connected", and answers without waiting for it.
func TestArgoCDStatus_ReportsConnecting(t *testing.T) {
	s := setupArgoCDTest(t)
	srv := hungArgoServer(t)
	currentTestIntegrations().ArgoCD.SetConfig(srv.URL, "argo-secret", false, true)

	var out struct {
		Connected  bool `json:"connected"`
		Connecting bool `json:"connecting"`
	}
	start := time.Now()
	rec := httptest.NewRecorder()
	s.handleArgoCDStatus(rec, httptest.NewRequest(http.MethodGet, "/api/integrations/argocd/status", nil))
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("status waited %s", elapsed)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Connected || !out.Connecting {
		t.Fatalf("status = %+v, want connecting", out)
	}
}

// A read that gets no answer through a working connection keeps it
// "Connected", and Settings says what the last read ran into.
func TestArgoCDStatus_ReportsAFailedReadWhileConnected(t *testing.T) {
	s := setupArgoCDTest(t)
	release := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/api/version", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"Version":"v3.5.2"}`)) })
	mux.HandleFunc("/api/v1/session/userinfo", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"loggedIn":true}`)) })
	mux.HandleFunc("/api/v1/applications/", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(func() {
		currentTestIntegrations().ArgoCD.SetConfig("", "", false, true) // stop the re-check before the server goes
		close(release)
		srv.Close()
	})
	currentTestIntegrations().ArgoCD.SetConfig(srv.URL, "argo-secret", false, true)
	if err := currentTestIntegrations().ArgoCD.Probe(context.Background()); err != nil {
		t.Fatalf("connect: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := currentTestIntegrations().ArgoCD.ManagedResourcesCached(ctx, argoapi.ManagedResourcesQuery{AppName: "billing", AppNamespace: "argocd"}); err == nil {
		t.Fatal("read must fail")
	}

	var out struct {
		Connected bool   `json:"connected"`
		Reason    string `json:"reason"`
	}
	rec := httptest.NewRecorder()
	s.handleArgoCDStatus(rec, httptest.NewRequest(http.MethodGet, "/api/integrations/argocd/status", nil))
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !out.Connected || out.Reason != "Radar's last read from Argo CD failed: the request timed out." {
		t.Fatalf("status = %+v, want connected with the failed read", out)
	}
}

// A save whose check fails puts the previous settings back and connects them
// again right away, so the next page read doesn't answer "connecting".
func TestApplyArgoCDConfig_FailedSaveReconnectsThePreviousSettings(t *testing.T) {
	s := setupArgoCDTest(t)
	srv := fakeArgoCDServer(t)
	if w := putArgoCD(t, s, `{"argoCdUrl": "`+srv.URL+`", "argoCdToken": "good-token"}`); w.Code != http.StatusOK {
		t.Fatalf("first save: %d %s", w.Code, w.Body.String())
	}
	if w := putArgoCD(t, s, `{"argoCdUrl": "http://127.0.0.1:1", "argoCdToken": "new-token"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("failing save: %d %s", w.Code, w.Body.String())
	}
	// Address reads state only; it starts nothing.
	deadline := time.Now().Add(5 * time.Second)
	for currentTestIntegrations().ArgoCD.Address() != srv.URL {
		if time.Now().After(deadline) {
			t.Fatal("the previous settings weren't connected again before any read asked")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestApplyArgoCDConfig_RejectsMalformedTokenBeforeProbe(t *testing.T) {
	s := setupArgoCDTest(t)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) { t.Error("unexpected probe") }))
	defer backend.Close()
	w := putArgoCD(t, s, `{"argoCdUrl":"`+backend.URL+`","argoCdToken":"fixture\n"}`)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "line breaks") || strings.Contains(w.Body.String(), "fixture") || config.Load().ArgoCDToken != "" {
		t.Fatalf("expected safe refusal before persistence, got %d", w.Code)
	}
}
