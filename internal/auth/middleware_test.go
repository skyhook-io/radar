package auth

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/cloud"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
)

// echoUser is a handler that returns the authenticated user as JSON, or 204 if no user.
func echoUser(w http.ResponseWriter, r *http.Request) {
	user := UserFromContext(r.Context())
	if user == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	json.NewEncoder(w).Encode(user)
}

func proxyConfig() Config {
	return Config{
		Mode:         "proxy",
		Secret:       "test-secret",
		CookieTTL:    1 * time.Hour,
		UserHeader:   "X-Forwarded-User",
		GroupsHeader: "X-Forwarded-Groups",
	}
}

func oidcConfig() Config {
	return Config{
		Mode:      "oidc",
		Secret:    "test-secret",
		CookieTTL: 1 * time.Hour,
	}
}

func TestMiddleware_ExemptPaths(t *testing.T) {
	mw := Authenticate(proxyConfig())
	handler := mw(http.HandlerFunc(echoUser))

	tests := []struct {
		path string
		want int
	}{
		{"/api/health", http.StatusNoContent},              // exempt
		{"/api/connection", http.StatusUnauthorized},       // requires auth
		{"/api/connection/retry", http.StatusUnauthorized}, // requires auth — state-changing
		{"/auth/login", http.StatusNoContent},              // exempt
		{"/auth/callback", http.StatusNoContent},           // exempt
		{"/", http.StatusNoContent},                        // static asset — exempt
		{"/index.html", http.StatusNoContent},              // static asset — exempt
		{"/assets/main.js", http.StatusNoContent},          // static asset — exempt
		{"/api/resources/pods", http.StatusUnauthorized},   // requires auth
		{"/api/topology", http.StatusUnauthorized},         // requires auth
		{"/mcp", http.StatusUnauthorized},                  // requires auth
	}

	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			req := httptest.NewRequest("GET", tt.path, nil)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tt.want {
				t.Errorf("path %s: status = %d, want %d", tt.path, rec.Code, tt.want)
			}
		})
	}
}

func TestMiddleware_ProxyHeaders(t *testing.T) {
	mw := Authenticate(proxyConfig())
	handler := mw(http.HandlerFunc(echoUser))

	req := httptest.NewRequest("GET", "/api/resources/pods", nil)
	req.Header.Set("X-Forwarded-User", "alice")
	req.Header.Set("X-Forwarded-Groups", "devs, admins")
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}

	var user User
	json.NewDecoder(rec.Body).Decode(&user)
	if user.Username != "alice" {
		t.Errorf("username = %q, want %q", user.Username, "alice")
	}
	if len(user.Groups) != 2 || user.Groups[0] != "devs" || user.Groups[1] != "admins" {
		t.Errorf("groups = %v, want [devs admins]", user.Groups)
	}

	// Proxy mode must not mint or refresh a session cookie
	if values := rec.Header().Values("Set-Cookie"); len(values) != 0 {
		t.Error("proxy auth must not emit Set-Cookie")
	}
}

func TestMiddleware_ProxyHeaders_LogsAcceptedIdentity(t *testing.T) {
	resetForwardedIdentityLog()

	mw := Authenticate(proxyConfig())
	handler := mw(http.HandlerFunc(echoUser))

	var buf bytes.Buffer
	defer log.SetOutput(log.Writer())
	log.SetOutput(&buf)

	req := httptest.NewRequest("GET", "/api/resources/pods", nil)
	req.Header.Set("X-Forwarded-User", "dave")
	req.Header.Set("X-Forwarded-Groups", "radar:idp:read-only-team")
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	line := buf.String()
	if !strings.Contains(line, "[auth] accepted forwarded identity") {
		t.Fatalf("expected accepted-identity log line, got: %q", line)
	}
	if !strings.Contains(line, "dave") || !strings.Contains(line, "radar:idp:read-only-team") {
		t.Errorf("log line missing user/group: %q", line)
	}
}

func TestMiddleware_ProxyHeaders_NoUser(t *testing.T) {
	mw := Authenticate(proxyConfig())
	handler := mw(http.HandlerFunc(echoUser))

	req := httptest.NewRequest("GET", "/api/resources/pods", nil)
	// No proxy headers
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", rec.Code)
	}

	var resp map[string]string
	json.NewDecoder(rec.Body).Decode(&resp)
	if resp["error"] != "authentication required" {
		t.Errorf("error = %q, want %q", resp["error"], "authentication required")
	}
	if resp["authMode"] != "proxy" {
		t.Errorf("authMode = %q, want %q", resp["authMode"], "proxy")
	}
}

func TestMiddleware_SessionCookie(t *testing.T) {
	cfg := oidcConfig()
	mw := Authenticate(cfg)
	handler := mw(http.HandlerFunc(echoUser))

	// Create a valid session cookie
	user := &User{Username: "bob", Groups: []string{"ops"}}
	cookie := CreateSessionCookie(user, NewSessionID(), "", cfg.Secret, cfg.CookieTTL, false)[0]

	req := httptest.NewRequest("GET", "/api/topology", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}

	var parsed User
	json.NewDecoder(rec.Body).Decode(&parsed)
	if parsed.Username != "bob" {
		t.Errorf("username = %q, want %q", parsed.Username, "bob")
	}
}

func TestMiddleware_ProxyHeaders_RejectsReservedPrincipal(t *testing.T) {
	handler := Authenticate(proxyConfig())(http.HandlerFunc(echoUser))

	for name, hdr := range map[string][2]string{
		"reserved group":    {"alice", "devs, system:masters"},
		"reserved username": {"system:admin", ""},
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/api/resources/pods", nil)
			req.Header.Set("X-Forwarded-User", hdr[0])
			req.Header.Set("X-Forwarded-Groups", hdr[1])
			rec := httptest.NewRecorder()

			handler.ServeHTTP(rec, req)

			if rec.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403", rec.Code)
			}
			for _, c := range rec.Result().Cookies() {
				if c.Name == DefaultCookieName && c.Value != "" {
					t.Error("rejected identity must not be issued a session cookie")
				}
			}
		})
	}
}

func TestMiddleware_ProxyHeaders_ConstrainedModeNamesUnsupportedIdentities(t *testing.T) {
	pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationConstrained})
	t.Cleanup(func() { pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationLegacy}) })
	handler := Authenticate(proxyConfig())(http.HandlerFunc(echoUser))

	for name, tc := range map[string]struct{ user, groups, want string }{
		"system:masters":  {"alice", "devs, system:masters", pkgauth.MastersRefusalMessage},
		"service account": {"system:serviceaccount:shop:default", "", pkgauth.ServiceAccountRefusalMessage},
		"other reserved":  {"system:admin", "", "identity asserts a disallowed principal"},
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/api/resources/pods", nil)
			req.Header.Set("X-Forwarded-User", tc.user)
			req.Header.Set("X-Forwarded-Groups", tc.groups)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			var body map[string]string
			_ = json.NewDecoder(rec.Body).Decode(&body)
			if rec.Code != http.StatusForbidden || body["error"] != tc.want {
				t.Fatalf("%d %v", rec.Code, body)
			}
			if wantCode := tc.want != "identity asserts a disallowed principal"; wantCode != (body["error_code"] == pkgauth.IdentityUnsupportedErrorCode) {
				t.Fatalf("error_code = %q", body["error_code"])
			}
		})
	}
}

func TestMiddleware_SessionCookie_RejectsReservedPrincipal(t *testing.T) {
	cfg := oidcConfig()
	handler := Authenticate(cfg)(http.HandlerFunc(echoUser))

	user := &User{Username: "bob", Groups: []string{"ops", "system:masters"}}
	cookie := CreateSessionCookie(user, NewSessionID(), "", cfg.Secret, cfg.CookieTTL, false)[0]

	req := httptest.NewRequest("GET", "/api/topology", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
	cleared := false
	for _, c := range rec.Result().Cookies() {
		if c.Name == DefaultCookieName && c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Error("session carrying a reserved principal should be cleared")
	}
}

func TestMiddleware_Proxy_CurrentIdentity(t *testing.T) {
	cfg := proxyConfig()
	handler := Authenticate(cfg)(http.HandlerFunc(echoUser))
	// An older deployment issued this cookie. It is still valid and old
	// enough to trigger a sliding refresh if the session is consulted.
	cookie := makeCookieWithExpiry(&User{Username: "alice", Groups: []string{"devs", "admins"}},
		NewSessionID(), cfg.Secret, time.Now().Add(10*time.Minute))

	for _, tc := range []struct {
		name, path, user, groups string
		status                   int
		wantGroups               []string
	}{
		{"initial identity", "/api/topology", "alice", "devs, admins", 200, []string{"devs", "admins"}},
		{"group removed", "/api/topology", "alice", "devs", 200, []string{"devs"}},
		{"all groups removed", "/api/topology", "alice", "", 200, nil},
		{"switch users", "/api/topology", "bob", "viewers, team-a", 200, []string{"viewers", "team-a"}},
		{"reserved group", "/api/topology", "alice", "system:masters", 403, nil},
		{"signed out", "/api/topology", "", "", 401, nil},
		{"empty user", "/api/topology", "   ", "", 401, nil},
		{"anonymous soft auth", "/api/auth/me", "", "", 204, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			req.AddCookie(cookie)
			if tc.user != "" {
				req.Header.Set(cfg.UserHeader, tc.user)
			}
			if tc.groups != "" {
				req.Header.Set(cfg.GroupsHeader, tc.groups)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d", rec.Code, tc.status)
			}
			if len(rec.Header().Values("Set-Cookie")) != 0 {
				t.Error("proxy auth must not issue or refresh session cookies")
			}
			switch tc.status {
			case http.StatusOK:
				var got User
				if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
					t.Fatal(err)
				}
				if got.Username != tc.user || !slices.Equal(got.Groups, tc.wantGroups) {
					t.Errorf("identity = %+v, want %q with %v", got, tc.user, tc.wantGroups)
				}
			case http.StatusUnauthorized:
				var body map[string]string
				if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				if body["error"] != "authentication required" || body["authMode"] != "proxy" {
					t.Errorf("unexpected authentication error: %v", body)
				}
			}
		})
	}
}

func TestMiddleware_OIDC_IgnoresProxyHeaders(t *testing.T) {
	cfg := oidcConfig()
	handler := Authenticate(cfg)(http.HandlerFunc(echoUser))

	t.Run("cookie identity wins over spoofed proxy headers", func(t *testing.T) {
		cookie := CreateSessionCookie(&User{Username: "bob", Groups: []string{"ops"}}, NewSessionID(), "", cfg.Secret, cfg.CookieTTL, false)[0]
		req := httptest.NewRequest(http.MethodGet, "/api/topology", nil)
		req.AddCookie(cookie)
		req.Header.Set("X-Forwarded-User", "alice")
		req.Header.Set("X-Forwarded-Groups", "admins")
		rec := httptest.NewRecorder()

		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		var got User
		if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		if got.Username != "bob" || !slices.Equal(got.Groups, []string{"ops"}) {
			t.Errorf("OIDC mode should ignore proxy headers: got %+v, want bob/[ops]", got)
		}
	})

	t.Run("proxy headers without cookie rejected in OIDC mode", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/topology", nil)
		req.Header.Set("X-Forwarded-User", "alice")
		req.Header.Set("X-Forwarded-Groups", "admins")
		rec := httptest.NewRecorder()

		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
	})
}

func TestMiddleware_CloudProxyHeadersOverrideSessionWithoutSettingCookie(t *testing.T) {
	t.Setenv("RADAR_CLOUD_MODE", "true")
	cfg := proxyConfig()
	handler := cloud.AuthenticatedTunnelHandler(Authenticate(cfg)(http.HandlerFunc(echoUser)))

	cookie := CreateSessionCookie(
		&User{Username: "stale-user", Groups: []string{"radar:owner"}},
		NewSessionID(), "", cfg.Secret, cfg.CookieTTL, false,
	)[0]
	req := httptest.NewRequest(http.MethodGet, "/api/topology", nil)
	req.AddCookie(cookie)
	req.Header.Set(cfg.UserHeader, "current-user")
	req.Header.Set(cfg.GroupsHeader, "radar:viewer, radar:org:org-1")
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var got User
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.Username != "current-user" {
		t.Fatalf("username = %q, want current Hub header identity", got.Username)
	}
	if len(got.Groups) != 2 || got.Groups[0] != "radar:viewer" || got.Groups[1] != "radar:org:org-1" {
		t.Fatalf("groups = %v, want current Hub header groups", got.Groups)
	}
	if values := rec.Header().Values("Set-Cookie"); len(values) != 0 {
		t.Fatalf("cloud proxy auth emitted Set-Cookie: %v", values)
	}
}

func TestMiddleware_CloudProxyRequiresHeadersEvenWithSessionCookie(t *testing.T) {
	t.Setenv("RADAR_CLOUD_MODE", "true")
	cfg := proxyConfig()
	handler := cloud.AuthenticatedTunnelHandler(Authenticate(cfg)(http.HandlerFunc(echoUser)))

	cookie := CreateSessionCookie(&User{Username: "stale-user"}, NewSessionID(), "", cfg.Secret, cfg.CookieTTL, false)[0]
	req := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 without Hub proxy headers", rec.Code)
	}
	if values := rec.Header().Values("Set-Cookie"); len(values) != 0 {
		t.Fatalf("cloud proxy auth emitted Set-Cookie: %v", values)
	}
}

func TestMiddleware_CloudProxyRejectsSpoofedHeadersOutsideTunnel(t *testing.T) {
	t.Setenv("RADAR_CLOUD_MODE", "true")
	cfg := proxyConfig()
	handler := Authenticate(cfg)(http.HandlerFunc(echoUser))

	req := httptest.NewRequest(http.MethodGet, "/api/topology", nil)
	req.Header.Set(cfg.UserHeader, "attacker")
	req.Header.Set(cfg.GroupsHeader, "radar:owner")
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 for unmarked forwarded identity", rec.Code)
	}
	if values := rec.Header().Values("Set-Cookie"); len(values) != 0 {
		t.Fatalf("rejected direct request emitted Set-Cookie: %v", values)
	}
}

func TestMiddleware_SoftAuthPath(t *testing.T) {
	mw := Authenticate(proxyConfig())
	handler := mw(http.HandlerFunc(echoUser))

	// /api/auth/me without auth should pass through (not 401)
	req := httptest.NewRequest("GET", "/api/auth/me", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Errorf("soft-auth path should pass through: status = %d, want 204", rec.Code)
	}
}

func TestMiddleware_SoftAuthPath_WithUser(t *testing.T) {
	t.Run("oidc session cookie", func(t *testing.T) {
		cfg := oidcConfig()
		handler := Authenticate(cfg)(http.HandlerFunc(echoUser))

		// /api/auth/me with valid cookie should include user in OIDC mode
		cookie := CreateSessionCookie(&User{Username: "carol"}, NewSessionID(), "", cfg.Secret, cfg.CookieTTL, false)[0]
		req := httptest.NewRequest("GET", "/api/auth/me", nil)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()

		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}

		var parsed User
		json.NewDecoder(rec.Body).Decode(&parsed)
		if parsed.Username != "carol" {
			t.Errorf("username = %q, want %q", parsed.Username, "carol")
		}
	})

	t.Run("proxy headers", func(t *testing.T) {
		cfg := proxyConfig()
		handler := Authenticate(cfg)(http.HandlerFunc(echoUser))

		// /api/auth/me with current proxy headers should include user without setting a cookie
		req := httptest.NewRequest("GET", "/api/auth/me", nil)
		req.Header.Set("X-Forwarded-User", "carol")
		req.Header.Set("X-Forwarded-Groups", "devs")
		rec := httptest.NewRecorder()

		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}

		var parsed User
		json.NewDecoder(rec.Body).Decode(&parsed)
		if parsed.Username != "carol" || !slices.Equal(parsed.Groups, []string{"devs"}) {
			t.Errorf("got user %+v, want carol/[devs]", parsed)
		}
		if values := rec.Header().Values("Set-Cookie"); len(values) != 0 {
			t.Error("proxy soft-auth must not emit Set-Cookie")
		}
	})
}

func TestMiddleware_OIDCMode_NoCookie(t *testing.T) {
	cfg := Config{Mode: "oidc", Secret: "test-secret"}
	mw := Authenticate(cfg)
	handler := mw(http.HandlerFunc(echoUser))

	req := httptest.NewRequest("GET", "/api/resources/pods", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", rec.Code)
	}

	var resp map[string]string
	json.NewDecoder(rec.Body).Decode(&resp)
	if resp["authMode"] != "oidc" {
		t.Errorf("authMode = %q, want %q", resp["authMode"], "oidc")
	}
}

func TestMiddleware_ProxyHeaders_GroupsTrimmed(t *testing.T) {
	mw := Authenticate(proxyConfig())
	handler := mw(http.HandlerFunc(echoUser))

	req := httptest.NewRequest("GET", "/api/resources/pods", nil)
	req.Header.Set("X-Forwarded-User", "alice")
	req.Header.Set("X-Forwarded-Groups", " devs , , admins ")
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	var user User
	json.NewDecoder(rec.Body).Decode(&user)
	// Empty strings should be filtered, spaces trimmed
	if len(user.Groups) != 2 {
		t.Errorf("groups = %v, want 2 groups (empty filtered)", user.Groups)
	}
	if user.Groups[0] != "devs" || user.Groups[1] != "admins" {
		t.Errorf("groups = %v, want [devs admins]", user.Groups)
	}
}

// Proxies that forward Kubernetes impersonation headers send one
// Impersonate-Group header per group, often starting with
// system:authenticated.
func TestMiddleware_ProxyHeaders_RepeatedGroupHeaders(t *testing.T) {
	cfg := proxyConfig()
	cfg.GroupsHeader = "Impersonate-Group"
	handler := Authenticate(cfg)(http.HandlerFunc(echoUser))

	req := httptest.NewRequest("GET", "/api/resources/pods", nil)
	req.Header.Set("X-Forwarded-User", "ws:alice@example.com")
	req.Header.Add("Impersonate-Group", "system:authenticated")
	req.Header.Add("Impersonate-Group", "oidc:ws:platform-team")
	req.Header.Add("Impersonate-Group", "oidc:ws, oidc:sre")
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var user User
	json.NewDecoder(rec.Body).Decode(&user)
	want := []string{"system:authenticated", "oidc:ws:platform-team", "oidc:ws", "oidc:sre"}
	if !slices.Equal(user.Groups, want) {
		t.Errorf("groups = %v, want %v", user.Groups, want)
	}
}

func TestMiddleware_ProxyHeaders_RepeatedGroupHeadersStillRejectReserved(t *testing.T) {
	cfg := proxyConfig()
	cfg.GroupsHeader = "Impersonate-Group"
	handler := Authenticate(cfg)(http.HandlerFunc(echoUser))

	req := httptest.NewRequest("GET", "/api/resources/pods", nil)
	req.Header.Set("X-Forwarded-User", "alice")
	req.Header.Add("Impersonate-Group", "system:authenticated")
	req.Header.Add("Impersonate-Group", "system:masters")
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

func TestUserFromContext_NoUser(t *testing.T) {
	ctx := context.Background()
	user := UserFromContext(ctx)
	if user != nil {
		t.Error("UserFromContext should return nil for context without user")
	}
}

func TestUserFromContext_WithUser(t *testing.T) {
	user := &User{Username: "alice", Groups: []string{"devs"}}
	ctx := ContextWithUser(context.Background(), user)
	got := UserFromContext(ctx)
	if got == nil {
		t.Fatal("UserFromContext returned nil")
	}
	if got.Username != "alice" {
		t.Errorf("username = %q, want %q", got.Username, "alice")
	}
}

func TestIsExemptPath(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{
		{"/api/health", true},
		{"/api/health/detailed", true},
		{"/auth/login", true},
		{"/auth/callback", true},
		// Static assets are exempt; process diagnostics must require auth.
		{"/", true},
		{"/index.html", true},
		{"/assets/main.js", true},
		{"/debug/pprof/heap", false},
		// API paths require auth. /api/connection is non-exempt in both
		// modes (state-changing retry + kubeconfig context leak).
		{"/api/connection", false},
		{"/api/connection/retry", false},
		{"/api/resources/pods", false},
		{"/api/topology", false},
		{"/api/auth/me", false},
		{"/mcp", false},
	}

	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			got := isExemptPath(tt.path)
			if got != tt.want {
				t.Errorf("isExemptPath(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}

// TestIsExemptPath_CloudMode verifies that cloud-mode narrows the exempt set to
// the exact kubelet health path. Cloud owns authentication, so Radar's local
// /auth/* endpoints and static assets must not bypass the tunnel identity.
func TestIsExemptPath_CloudMode(t *testing.T) {
	t.Setenv("RADAR_CLOUD_MODE", "true")

	tests := []struct {
		path string
		want bool
	}{
		{"/api/health", true},
		{"/api/health/detailed", false},
		{"/auth/login", false},
		{"/auth/callback", false},
		{"/api/connection", false},
		{"/api/connection/retry", false},
		// Under non-cloud mode static assets would be exempt. Under
		// cloud-mode they must require auth.
		{"/", false},
		{"/index.html", false},
		{"/assets/main.js", false},
		{"/debug/pprof/heap", false},
		{"/debug/pprof/goroutine", false},
		{"/api/resources/pods", false},
		{"/api/topology", false},
		{"/mcp", false},
	}

	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			got := isExemptPath(tt.path)
			if got != tt.want {
				t.Errorf("isExemptPath(%q) under cloud-mode = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}

func TestIsSoftAuthPath(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{
		{"/api/auth/me", true},
		{"/api/resources/pods", false},
		{"/api/auth/me/extra", false},
	}

	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			got := isSoftAuthPath(tt.path)
			if got != tt.want {
				t.Errorf("isSoftAuthPath(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}

// --- Sliding TTL tests ---

// makeCookieWithExpiry creates a signed session cookie with a specific ExpiresAt.
func makeCookieWithExpiry(user *User, sid, secret string, expiresAt time.Time) *http.Cookie {
	// Use the public constructor, but we need to craft a specific expiry.
	// We compute the TTL that would produce the desired ExpiresAt from now.
	ttl := time.Until(expiresAt)
	return CreateSessionCookie(user, sid, "", secret, ttl, false)[0]
}

func TestMiddleware_SlidingTTL_ReissuesPastHalfLife(t *testing.T) {
	cfg := oidcConfig() // CookieTTL = 1h
	mw := Authenticate(cfg)
	handler := mw(http.HandlerFunc(echoUser))

	// Cookie that expires in 15 minutes (past half-life of 1h)
	sid := NewSessionID()
	cookie := makeCookieWithExpiry(&User{Username: "alice"}, sid, cfg.Secret, time.Now().Add(15*time.Minute))

	req := httptest.NewRequest("GET", "/api/topology", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}

	// Should have re-issued a session cookie
	found := false
	for _, c := range rec.Result().Cookies() {
		if c.Name == DefaultCookieName {
			found = true
			// New cookie should have ~1h MaxAge (the configured TTL)
			if c.MaxAge < 3500 || c.MaxAge > 3700 {
				t.Errorf("re-issued cookie MaxAge = %d, want ~3600", c.MaxAge)
			}
		}
	}
	if !found {
		t.Error("expected Set-Cookie for sliding TTL re-issue past half-life")
	}
}

func TestMiddleware_SlidingTTL_NoReissueWhenFresh(t *testing.T) {
	cfg := oidcConfig() // CookieTTL = 1h
	mw := Authenticate(cfg)
	handler := mw(http.HandlerFunc(echoUser))

	// Cookie that expires in 50 minutes (within first half of 1h TTL — fresh)
	sid := NewSessionID()
	cookie := makeCookieWithExpiry(&User{Username: "alice"}, sid, cfg.Secret, time.Now().Add(50*time.Minute))

	req := httptest.NewRequest("GET", "/api/topology", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}

	// Should NOT have set a cookie (still fresh)
	for _, c := range rec.Result().Cookies() {
		if c.Name == DefaultCookieName {
			t.Error("should not re-issue cookie when still in fresh half of TTL")
		}
	}
}

func TestMiddleware_SlidingTTL_ReissuesOnTTLDowngrade(t *testing.T) {
	cfg := oidcConfig()
	cfg.CookieTTL = 4 * time.Hour // simulate downgrade to 4h
	mw := Authenticate(cfg)
	handler := mw(http.HandlerFunc(echoUser))

	// Old cookie with 20h remaining (issued under 24h TTL)
	sid := NewSessionID()
	cookie := makeCookieWithExpiry(&User{Username: "alice"}, sid, cfg.Secret, time.Now().Add(20*time.Hour))

	req := httptest.NewRequest("GET", "/api/topology", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}

	// Should snap to new TTL
	found := false
	for _, c := range rec.Result().Cookies() {
		if c.Name == DefaultCookieName {
			found = true
			// New cookie should have ~4h MaxAge
			expected := int(4 * time.Hour / time.Second)
			if c.MaxAge < expected-100 || c.MaxAge > expected+100 {
				t.Errorf("re-issued cookie MaxAge = %d, want ~%d", c.MaxAge, expected)
			}
		}
	}
	if !found {
		t.Error("expected Set-Cookie for TTL downgrade snap")
	}
}

func TestMiddleware_SlidingTTL_PreservesSID(t *testing.T) {
	cfg := oidcConfig()
	mw := Authenticate(cfg)
	handler := mw(http.HandlerFunc(echoUser))

	// Cookie past half-life so it gets re-issued
	sid := "deadbeef01234567deadbeef01234567"
	cookie := makeCookieWithExpiry(&User{Username: "alice"}, sid, cfg.Secret, time.Now().Add(10*time.Minute))

	req := httptest.NewRequest("GET", "/api/topology", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	// Parse the re-issued cookie to verify sid
	for _, c := range rec.Result().Cookies() {
		if c.Name == DefaultCookieName {
			parseReq := httptest.NewRequest("GET", "/", nil)
			parseReq.AddCookie(c)
			session := ParseSessionCookie(parseReq, cfg.Secret)
			if session == nil {
				t.Fatal("failed to parse re-issued cookie")
			}
			if session.SID != sid {
				t.Errorf("re-issued SID = %q, want %q (should be preserved)", session.SID, sid)
			}
			return
		}
	}
	t.Error("expected Set-Cookie for sliding re-issue")
}

func TestMiddleware_SlidingTTL_PreservesIDToken(t *testing.T) {
	cfg := oidcConfig()
	mw := Authenticate(cfg)
	handler := mw(http.HandlerFunc(echoUser))

	// Cookie past half-life with an ID token (needed for RP-Initiated Logout)
	sid := NewSessionID()
	idToken := "eyJhbGciOiJSUzI1NiJ9.test-payload.test-sig"
	ttl := time.Until(time.Now().Add(10 * time.Minute))
	cookie := CreateSessionCookie(&User{Username: "alice"}, sid, idToken, cfg.Secret, ttl, false)[0]

	req := httptest.NewRequest("GET", "/api/topology", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	// Parse the re-issued cookie to verify IDToken survived
	for _, c := range rec.Result().Cookies() {
		if c.Name == DefaultCookieName {
			parseReq := httptest.NewRequest("GET", "/", nil)
			parseReq.AddCookie(c)
			session := ParseSessionCookie(parseReq, cfg.Secret)
			if session == nil {
				t.Fatal("failed to parse re-issued cookie")
			}
			if session.IDToken != idToken {
				t.Errorf("re-issued IDToken = %q, want %q (must survive for RP-Initiated Logout)", session.IDToken, idToken)
			}
			return
		}
	}
	t.Error("expected Set-Cookie for sliding re-issue")
}

func TestMiddleware_SlidingTTL_LegacyCookieMintsSID(t *testing.T) {
	cfg := oidcConfig()
	mw := Authenticate(cfg)
	handler := mw(http.HandlerFunc(echoUser))

	// Simulate a legacy cookie without SID by crafting a cookie whose parsed SID is ""
	// We do this by using the old schema format (no "s" field)
	legacyCookie := makeLegacyCookie("alice", cfg.Secret, time.Now().Add(10*time.Minute))

	req := httptest.NewRequest("GET", "/api/topology", nil)
	req.AddCookie(legacyCookie)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	// Re-issued cookie should have a minted SID
	for _, c := range rec.Result().Cookies() {
		if c.Name == DefaultCookieName {
			parseReq := httptest.NewRequest("GET", "/", nil)
			parseReq.AddCookie(c)
			session := ParseSessionCookie(parseReq, cfg.Secret)
			if session == nil {
				t.Fatal("failed to parse re-issued cookie")
			}
			if session.SID == "" {
				t.Error("re-issued cookie should have a minted SID for legacy cookie")
			}
			if len(session.SID) != 32 {
				t.Errorf("minted SID length = %d, want 32", len(session.SID))
			}
			return
		}
	}
	t.Error("expected Set-Cookie for legacy cookie re-issue")
}

// makeLegacyCookie creates a signed cookie using the old schema (no SID field).
func makeLegacyCookie(username, secret string, expiresAt time.Time) *http.Cookie {
	type legacyPayload struct {
		Username  string   `json:"u"`
		Groups    []string `json:"g,omitempty"`
		ExpiresAt int64    `json:"e"`
	}

	payload := legacyPayload{
		Username:  username,
		ExpiresAt: expiresAt.Unix(),
	}

	data, _ := json.Marshal(payload)
	encoded := base64.RawURLEncoding.EncodeToString(data)

	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprint(mac, encoded)
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))

	return &http.Cookie{
		Name:  DefaultCookieName,
		Value: encoded + "." + sig,
	}
}

func TestMiddleware_NoReissueOnExpiredCookie(t *testing.T) {
	cfg := oidcConfig()
	mw := Authenticate(cfg)
	handler := mw(http.HandlerFunc(echoUser))

	// Expired cookie
	cookie := makeCookieWithExpiry(&User{Username: "alice"}, NewSessionID(), cfg.Secret, time.Now().Add(-1*time.Minute))

	req := httptest.NewRequest("GET", "/api/topology", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	// Should get 401, not 200 with re-issue
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401 for expired cookie", rec.Code)
	}
}

// --- Revocation tests ---

func TestMiddleware_RevokedSession_Returns401(t *testing.T) {
	cfg := oidcConfig()
	revoker := NewMemoryRevoker()
	defer revoker.Stop()
	cfg.Revoker = revoker

	mw := Authenticate(cfg)
	handler := mw(http.HandlerFunc(echoUser))

	// Create a valid session cookie
	sid := "revoke-me-sid-1234567890abcdef"
	cookie := CreateSessionCookie(&User{Username: "alice"}, sid, "", cfg.Secret, cfg.CookieTTL, false)[0]

	// Revoke the session
	revoker.Revoke(sid, time.Now().Add(1*time.Hour))

	req := httptest.NewRequest("GET", "/api/topology", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401 for revoked session", rec.Code)
	}

	// Response should indicate session was revoked
	var resp map[string]string
	json.NewDecoder(rec.Body).Decode(&resp)
	if resp["error"] != "session revoked" {
		t.Errorf("error = %q, want %q", resp["error"], "session revoked")
	}

	// Session cookie should be cleared
	for _, c := range rec.Result().Cookies() {
		if c.Name == DefaultCookieName && c.MaxAge == -1 {
			return // found the clear cookie
		}
	}
	t.Error("revoked session should clear the session cookie")
}

func TestMiddleware_NonRevokedSession_PassesThrough(t *testing.T) {
	cfg := oidcConfig()
	revoker := NewMemoryRevoker()
	defer revoker.Stop()
	cfg.Revoker = revoker

	mw := Authenticate(cfg)
	handler := mw(http.HandlerFunc(echoUser))

	// Create a valid session cookie (NOT revoked)
	sid := NewSessionID()
	cookie := CreateSessionCookie(&User{Username: "bob"}, sid, "", cfg.Secret, cfg.CookieTTL, false)[0]

	req := httptest.NewRequest("GET", "/api/topology", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200 for non-revoked session", rec.Code)
	}
}

func TestMiddleware_NoRevoker_SkipsCheck(t *testing.T) {
	cfg := oidcConfig()
	// No revoker configured (backchannel logout not enabled)
	cfg.Revoker = nil

	mw := Authenticate(cfg)
	handler := mw(http.HandlerFunc(echoUser))

	sid := NewSessionID()
	cookie := CreateSessionCookie(&User{Username: "carol"}, sid, "", cfg.Secret, cfg.CookieTTL, false)[0]

	req := httptest.NewRequest("GET", "/api/topology", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200 when no revoker configured", rec.Code)
	}
}

func TestAuditLogActionOptionalFieldsAreGeneric(t *testing.T) {
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(previous)
	request := httptest.NewRequest(http.MethodPost, "http://localhost/api/example", nil)
	base := `[audit] user="local-kubeconfig" groups=[] action="example" path="/api/example" kind="ConfigMap" api_group="" ns="shop" name="web" container="app" variable="TOKEN" source="test" outcome="done"`
	code := 0
	for _, tc := range []struct {
		name           string
		executable     string
		argumentCount  int
		commandHash    string
		code           *int
		duration       time.Duration
		dir            string
		file           string
		bytes          int64
		profile        string
		debugContainer string
		suffix         string
	}{
		{name: "unset"},
		{name: "command metadata", executable: "printf", argumentCount: 1, commandHash: "digest", suffix: ` executable="printf" argumentCount=1 commandHash="digest"`},
		{name: "zero exit", code: &code, suffix: ` exitCode=0`},
		{name: "duration", duration: time.Second, suffix: ` duration=1s`},
		{name: "file", dir: "/data", file: "a.txt", bytes: 3, suffix: ` dir="/data" file="a.txt" bytes=3`},
		{name: "profile", profile: "general", debugContainer: "debug-1", suffix: ` debugContainer="debug-1" profile="general"`},
		{name: "all", executable: "true", commandHash: "digest", code: &code, duration: time.Second, suffix: ` executable="true" argumentCount=0 commandHash="digest" exitCode=0 duration=1s`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output.Reset()
			AuditLogAction(request, AuditActionDetails{Kind: "ConfigMap", Action: "example", Namespace: "shop", Name: "web", Container: "app", Variable: "TOKEN", Source: "test", Outcome: "done", Executable: tc.executable, ArgumentCount: tc.argumentCount, CommandHash: tc.commandHash, ExitCode: tc.code, Duration: tc.duration, Directory: tc.dir, File: tc.file, Bytes: tc.bytes, Profile: tc.profile, DebugContainer: tc.debugContainer})
			_, line, found := strings.Cut(output.String(), "[audit]")
			if !found || "[audit]"+strings.TrimSuffix(line, "\n") != base+tc.suffix {
				t.Fatalf("line=%q want=%q", output.String(), base+tc.suffix)
			}
		})
	}
}
