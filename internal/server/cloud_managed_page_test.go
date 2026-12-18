package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/skyhook-io/radar/internal/cloud"
)

func joinedStatus() cloud.JoinStatus { return cloud.JoinStatus{Phase: cloud.JoinJoined} }

func noFrontendURL(context.Context) (string, bool) { return "", false }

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
	}), cloudManagedPage(joinedStatus, noFrontendURL, "https://app.radarhq.io/clusters", assets))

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

func TestCloudManagedPageKeepsAnExplicitAppAddress(t *testing.T) {
	discovered := "https://discovered.example.com"
	ctx := context.Background()
	if _, ok := (CloudConnectConfig{HubAppURLExplicit: true}).frontendLookup()(ctx); ok {
		t.Fatal("RADAR_HUB_APP_URL set: the page must not use the address the Hub reports")
	}
	cfg := CloudConnectConfig{HubAPIURL: "https://api.radarhq.io", HubAppURL: "https://radar.internal.example", HubAppURLExplicit: true}
	rec := httptest.NewRecorder()
	cloudManagedPage(joinedStatus, cfg.frontendLookup(), cfg.cloudManagedLink(), nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/radar/", nil))
	if body := rec.Body.String(); !strings.Contains(body, "https://radar.internal.example/clusters") || strings.Contains(body, discovered) {
		t.Fatalf("page link should be the configured address, got:\n%s", body)
	}
}

func TestCloudManagedPageWithoutFrontendFiles(t *testing.T) {
	// Without the frontend files the icon request gets the page, not a crash.
	rec := httptest.NewRecorder()
	cloudManagedPage(joinedStatus, noFrontendURL, "https://radar.example.com/clusters", nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/radar/favicon.svg", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestCloudManagedPageShowsTheJoinStatus(t *testing.T) {
	const frontend = "https://app.example.com"
	const fallback = "https://guessed.example.com/clusters"
	for _, tc := range []struct {
		name   string
		status cloud.JoinStatus
		want   []string
		link   string // "" means no link
	}{
		{"connecting", cloud.JoinStatus{Phase: cloud.JoinConnecting}, []string{"Connecting this cluster to Radar Cloud", "hasn&#39;t finished connecting"}, frontend + "/clusters"},
		{"joined", cloud.JoinStatus{Phase: cloud.JoinJoined}, []string{"Radar for this cluster is in Radar Cloud", "Open Radar Cloud"}, frontend + "/clusters"},
		{"pending approval", cloud.JoinStatus{Phase: cloud.JoinPendingApproval}, []string{"Waiting for approval in Radar Cloud", "approve it on the Clusters page", "Open the Clusters page"}, frontend + "/clusters"},
		{"key rejected", cloud.JoinStatus{Phase: cloud.JoinKeyRejected}, []string{"doesn&#39;t accept this cluster&#39;s key", "Put a current key in the Radar settings, wherever Radar was installed from"}, frontend + "/clusters"},
		{"token rejected", cloud.JoinStatus{Phase: cloud.JoinTokenRejected}, []string{"doesn&#39;t accept this cluster&#39;s token", "Put a current token", "then restart Radar"}, frontend + "/clusters"},
		{"unreachable", cloud.JoinStatus{Phase: cloud.JoinUnreachable, Host: "api.radarhq.io"}, []string{"This cluster can&#39;t reach Radar Cloud", "Radar can&#39;t connect to api.radarhq.io", "outbound connections to api.radarhq.io"}, ""},
		{"untrusted certificate", cloud.JoinStatus{Phase: cloud.JoinUnreachable, Host: "hub.example.com:8443", UntrustedCert: true}, []string{"Radar reached hub.example.com:8443", "doesn&#39;t trust its certificate", "cloud.caBundle"}, ""},
		{"untrusted certificate, token mode", cloud.JoinStatus{Phase: cloud.JoinUnreachable, Host: "hub.example.com:8443", UntrustedCert: true, TokenMode: true}, []string{"enrollment key instead of a token", "cloud.caBundle"}, ""},
		{"removed", cloud.JoinStatus{Phase: cloud.JoinRemoved}, []string{"This cluster was removed from Radar Cloud", "let it back in under Settings &gt; Enrollment keys", "remove its Radar Cloud settings wherever Radar was installed from"}, frontend + "/clusters"},
		{"plan limit", cloud.JoinStatus{Phase: cloud.JoinPlanLimit}, []string{"Radar Cloud has no room for this cluster", "every 10 minutes"}, frontend + "/clusters"},
		{"key full", cloud.JoinStatus{Phase: cloud.JoinKeyFull}, []string{"key is at its cluster limit", "Enrollment keys page"}, frontend + "/clusters"},
		{"already connected", cloud.JoinStatus{Phase: cloud.JoinRefused, Refusal: cloud.RefusalAlreadyConnected}, []string{"hasn&#39;t joined Radar Cloud yet", "Another Radar with this cluster&#39;s identity"}, frontend + "/clusters"},
		{"unexpected answer", cloud.JoinStatus{Phase: cloud.JoinRefused, Refusal: cloud.RefusalUnexpected}, []string{"gave an answer Radar can&#39;t use", "The Radar log has the details"}, frontend + "/clusters"},
		{"stopped", cloud.JoinStatus{Phase: cloud.JoinStopped}, []string{"Radar stopped trying to join Radar Cloud", "The Radar log says what to fix"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lookups := 0
			frontendURL := func(context.Context) (string, bool) { lookups++; return frontend, true }
			h := cloudManagedPage(func() cloud.JoinStatus { return tc.status }, frontendURL, fallback, nil)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/radar/", nil))
			body := rec.Body.String()
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d", rec.Code)
			}
			for _, want := range tc.want {
				if !strings.Contains(body, want) {
					t.Errorf("page lacks %q:\n%s", want, body)
				}
			}
			if tc.link == "" {
				if strings.Contains(body, `class="button"`) || lookups != 0 {
					t.Errorf("page links to Radar Cloud (lookups %d):\n%s", lookups, body)
				}
			} else if !strings.Contains(body, `href="`+tc.link+`"`) {
				t.Errorf("page does not link to %s:\n%s", tc.link, body)
			}
			if strings.Contains(body, "\u2014") {
				t.Errorf("page has an em-dash")
			}
		})
	}
}

// The page follows the status as it changes, without a restart.
func TestCloudManagedPageRendersPerRequest(t *testing.T) {
	status := cloud.JoinStatus{Phase: cloud.JoinConnecting}
	h := cloudManagedPage(func() cloud.JoinStatus { return status }, noFrontendURL, "https://guessed.example.com/clusters", nil)
	get := func() string {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		return rec.Body.String()
	}
	if body := get(); !strings.Contains(body, "Connecting this cluster") {
		t.Fatalf("first load:\n%s", body)
	}
	status = cloud.JoinStatus{Phase: cloud.JoinJoined}
	body := get()
	if !strings.Contains(body, "Radar for this cluster is in Radar Cloud") {
		t.Fatalf("after joining:\n%s", body)
	}
	// Without the Hub's frontend_url the guessed clusters page stays.
	if !strings.Contains(body, `href="https://guessed.example.com/clusters"`) {
		t.Fatalf("fallback link missing:\n%s", body)
	}
}
