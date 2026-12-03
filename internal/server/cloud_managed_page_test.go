package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestCloudModeListenerShowsCloudManagedPageAtAnyPath(t *testing.T) {
	t.Setenv("RADAR_CLOUD_MODE", "true")
	assets := fstest.MapFS{
		"images/radar/radar-icon.svg": {Data: []byte("<svg>icon</svg>")},
		"favicon.svg":                 {Data: []byte("<svg>fav</svg>")},
	}
	appReached := false
	handler := localTCPHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		appReached = true
		w.WriteHeader(http.StatusNoContent)
	}), cloudManagedPage("https://app.radarhq.io/clusters", assets))

	get := func(method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("X-Forwarded-User", "attacker")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// An Ingress left on after joining still sends /radar/... with the prefix.
	if rec := get(http.MethodGet, "/radar"); rec.Code != http.StatusFound || rec.Header().Get("Location") != "/radar/" {
		t.Fatalf("/radar: got %d to %q, want a redirect to /radar/ so relative links stay under the prefix", rec.Code, rec.Header().Get("Location"))
	}
	for _, path := range []string{`/\evil.example`, `/\\evil.example`, "/%5Cevil.example"} {
		if rec := get(http.MethodGet, path); rec.Code == http.StatusFound {
			t.Fatalf("%s: redirected to %q", path, rec.Header().Get("Location"))
		}
	}
	for _, path := range []string{"/", "/radar/", "/radar/c/x/pods", "/auth/login"} {
		rec := get(http.MethodGet, path)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200", path, rec.Code)
		}
		body := rec.Body.String()
		if !strings.Contains(body, `href="https://app.radarhq.io/clusters"`) {
			t.Fatalf("%s: page does not link to Radar Cloud's clusters:\n%s", path, body)
		}
		if strings.Contains(body, "attacker") {
			t.Fatalf("%s: page reflects request headers", path)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("%s: Cache-Control = %q, want no-store", path, got)
		}
	}

	for path, want := range map[string]string{
		"/radar/images/radar/radar-icon.svg":     "<svg>icon</svg>",
		"/radar/c/x/images/radar/radar-icon.svg": "<svg>icon</svg>",
		"/radar/favicon.svg":                     "<svg>fav</svg>",
		"/favicon.svg":                           "<svg>fav</svg>",
	} {
		rec := get(http.MethodGet, path)
		if rec.Code != http.StatusOK || rec.Body.String() != want || rec.Header().Get("Content-Type") != "image/svg+xml" {
			t.Fatalf("%s: got %d %q %q", path, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
		}
	}

	// API calls get a 401 without an auth mode, so an open Radar tab reloads
	// onto the page instead of polling 404s.
	for _, path := range []string{"/api/topology", "/radar/api/topology", "/radar/api/events/stream", "/api/health/"} {
		rec := get(http.MethodGet, path)
		if rec.Code != http.StatusUnauthorized || strings.Contains(rec.Body.String(), "authMode") || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: got %d %q", path, rec.Code, rec.Body.String())
		}
	}
	if rec := get(http.MethodPost, "/radar/"); rec.Code != http.StatusNotFound {
		t.Fatalf("POST /radar/: status = %d, want 404", rec.Code)
	}

	if rec := get(http.MethodGet, "/api/health"); rec.Code != http.StatusNoContent {
		t.Fatalf("health: status = %d", rec.Code)
	}
	if !appReached {
		t.Fatal("health did not reach the application")
	}
}

func TestCloudManagedLinkFollowsTheJoinedHub(t *testing.T) {
	hosted := CloudConnectConfig{HubAPIURL: "https://api.radarhq.io", HubAppURL: "https://app.radarhq.io"}
	for _, tc := range []struct {
		name, joined, want string
	}{
		{"hosted Hub: its app origin", "https://api.radarhq.io", "https://app.radarhq.io/clusters"},
		{"self-hosted Hub: its own origin", "https://radar.example.com", "https://radar.example.com/clusters"},
		{"self-hosted on a port", "https://radar.example.com:8443", "https://radar.example.com:8443/clusters"},
		{"unknown: hosted default", "", "https://app.radarhq.io/clusters"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := hosted
			cfg.JoinedHubOrigin = tc.joined
			if got := cfg.cloudManagedLink(); got != tc.want {
				t.Fatalf("link = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCloudManagedPageWithoutFrontendFiles(t *testing.T) {
	// Without the frontend files the icon request gets the page, not a crash.
	rec := httptest.NewRecorder()
	cloudManagedPage("https://radar.example.com/clusters", nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/radar/favicon.svg", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
}
