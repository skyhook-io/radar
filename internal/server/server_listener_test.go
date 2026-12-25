package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/cloud"
	"github.com/skyhook-io/radar/internal/k8s"
)

func TestLocalTCPHandlerCloudModeExposesExactHealthOnly(t *testing.T) {
	t.Setenv("RADAR_CLOUD_MODE", "true")
	checkHealthOnlyListener(t)
}

func TestLocalTCPHandlerRemoteTargetExposesExactHealthOnly(t *testing.T) {
	t.Setenv("RADAR_CLOUD_MODE", "false")
	t.Cleanup(k8s.SetTestRemoteMode())
	checkHealthOnlyListener(t)
}

func TestRemoteClusterSeparatesPodProbesFromTunnel(t *testing.T) {
	t.Setenv("RADAR_CLOUD_MODE", "true")
	t.Cleanup(k8s.SetTestRemoteMode())
	s := New(Config{DevMode: true, AuthConfig: auth.Config{Mode: "proxy"}})
	t.Cleanup(s.Stop)
	tunnel := cloud.AuthenticatedTunnelHandler(s.Handler())
	get := func(h http.Handler, path string, identity bool) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if identity {
			req.Header.Set(s.authConfig.UserHeader, "alice")
			req.Header.Set(s.authConfig.GroupsHeader, "radar:viewer")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	// Exercise the actual pod router without the managed landing page.
	for _, path := range []string{"/api/auth/me", "/api/events/stream", "/mcp", "/metrics", "/api/health/"} {
		if w := get(s.router, path, true); w.Code != http.StatusNotFound {
			t.Errorf("pod %s: got %d, want 404", path, w.Code)
		}
	}
	var probe, details map[string]any
	w := get(s.router, "/api/health?probe=1", false)
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &probe) != nil || len(probe) != 1 || probe["status"] == nil {
		t.Fatalf("pod health: %d %s", w.Code, w.Body)
	}
	w = get(tunnel, "/api/health", false)
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &details) != nil || details["status"] != probe["status"] || details["runtime"] == nil {
		t.Fatalf("tunnel health: %d %s", w.Code, w.Body)
	}
	if w := get(s.Handler(), "/api/health", true); w.Code != http.StatusNotFound {
		t.Fatalf("full handler outside tunnel: got %d, want 404", w.Code)
	}
	if w := get(tunnel, "/api/auth/me", false); w.Code != http.StatusUnauthorized {
		t.Fatalf("no Hub user: got %d, want 401", w.Code)
	}
	var me map[string]any
	w = get(tunnel, "/api/auth/me", true)
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &me) != nil || me["username"] != "alice" {
		t.Fatalf("tunnel identity: %d %s", w.Code, w.Body)
	}
}

func checkHealthOnlyListener(t *testing.T) {
	t.Helper()
	var reached []string
	handler := localTCPHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = append(reached, r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	}), http.NotFoundHandler())

	for _, tc := range []struct {
		path string
		want int
	}{
		{path: "/api/health", want: http.StatusNoContent},
		{path: "/api/health?probe=1", want: http.StatusNoContent},
		{path: "/api/health/", want: http.StatusNotFound},
		{path: "/auth/login", want: http.StatusNotFound},
		{path: "/api/topology", want: http.StatusNotFound},
		{path: "/", want: http.StatusNotFound},
	} {
		t.Run(tc.path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			req.Header.Set("X-Forwarded-User", "attacker")
			req.Header.Set("X-Forwarded-Groups", "radar:owner")
			rec := httptest.NewRecorder()

			handler.ServeHTTP(rec, req)

			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
		})
	}
	if len(reached) != 2 || reached[0] != "/api/health" || reached[1] != "/api/health" {
		t.Fatalf("underlying handler reached for %v, want only exact health paths", reached)
	}
}

func TestLocalTCPHandlerNonCloudPreservesApplication(t *testing.T) {
	t.Setenv("RADAR_CLOUD_MODE", "false")
	handler := localTCPHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	}), http.NotFoundHandler())

	for _, path := range []string{"/api/health", "/auth/login", "/api/topology", "/"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("path %q status = %d, want %d", path, rec.Code, http.StatusAccepted)
		}
	}
}
