package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/pkg/architecture"
)

func TestArchPodReadScope_RequiresBothListAndGet(t *testing.T) {
	env := newAuthTestServer(t)

	// User with ONLY list pods (no get pods) must be denied pod-derived signals.
	listOnly := &auth.UserPermissions{AllowedNamespaces: []string{"app"}}
	listOnly.SetCanI("list", "", "pods", "app", true)
	listOnly.SetCanI("get", "", "pods", "app", false)
	env.srv.seedUserPerms("list-only", nil, listOnly)

	req := httptest.NewRequest("GET", "/api/architecture?namespaces=app&signals=1", nil)
	req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "list-only"}))
	cw, readable := env.srv.archPodReadScope(req, []string{"app"})
	if cw || len(readable) != 0 {
		t.Fatalf("list-only user must not pass archPodReadScope: clusterWide=%v readable=%v", cw, readable)
	}

	// User with both list + get pods in ns "a" only (denied in "b").
	partial := &auth.UserPermissions{AllowedNamespaces: []string{"a", "b"}}
	partial.SetCanI("list", "", "pods", "a", true)
	partial.SetCanI("get", "", "pods", "a", true)
	partial.SetCanI("list", "", "pods", "b", true)
	partial.SetCanI("get", "", "pods", "b", false)
	env.srv.seedUserPerms("partial", nil, partial)

	req2 := httptest.NewRequest("GET", "/api/architecture?namespaces=a,b&signals=1", nil)
	req2 = req2.WithContext(auth.ContextWithUser(req2.Context(), &auth.User{Username: "partial"}))
	cw2, readable2 := env.srv.archPodReadScope(req2, []string{"a", "b"})
	if cw2 || len(readable2) != 1 || readable2[0] != "a" {
		t.Fatalf("expected only namespace 'a' authorized, got clusterWide=%v readable=%v", cw2, readable2)
	}
}

func TestWriteArchitectureJSON_ETagAnd304(t *testing.T) {
	srv := &Server{}
	g1 := &architecture.Graph{
		Nodes: []architecture.Node{
			{ID: "wl/shop/Deployment/api", Name: "api", Namespace: "shop", Kind: "Deployment", Layer: architecture.LayerService, Status: "healthy"},
		},
		GeneratedAt: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC),
	}

	// 1. Initial 200 OK sets ETag, private Cache-Control, and connection/auth Vary.
	rec1 := httptest.NewRecorder()
	req1 := httptest.NewRequest(http.MethodGet, "/api/architecture", nil)
	srv.writeArchitectureJSON(rec1, req1, g1, "", nil)
	if rec1.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", rec1.Code)
	}
	etag1 := rec1.Header().Get("ETag")
	if !strings.HasPrefix(etag1, `W/"arch-`) {
		t.Fatalf("expected weak arch ETag, got %q", etag1)
	}
	if cc := rec1.Header().Get("Cache-Control"); cc != "private, no-cache" {
		t.Fatalf("expected Cache-Control private, no-cache, got %q", cc)
	}
	if vary := rec1.Header().Get("Vary"); !strings.Contains(vary, "X-Radar-Connection") {
		t.Fatalf("expected Vary to include X-Radar-Connection, got %q", vary)
	}
	if rec1.Body.Len() == 0 {
		t.Fatalf("expected JSON body on 200 OK")
	}

	// 2. Identical snapshot with a later GeneratedAt produces the exact same ETag and 304 Not Modified.
	g2 := *g1
	g2.GeneratedAt = g1.GeneratedAt.Add(30 * time.Second)
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/api/architecture", nil)
	req2.Header.Set("If-None-Match", etag1)
	srv.writeArchitectureJSON(rec2, req2, &g2, "", nil)
	if rec2.Code != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified for unchanged graph, got %d", rec2.Code)
	}
	if rec2.Body.Len() != 0 {
		t.Fatalf("expected empty body on 304 Not Modified, got %d bytes", rec2.Body.Len())
	}

	// Strong-quoted tag form in If-None-Match also matches under RFC 9110 weak comparison.
	recWeak := httptest.NewRecorder()
	reqWeak := httptest.NewRequest(http.MethodGet, "/api/architecture", nil)
	reqWeak.Header.Set("If-None-Match", `"other", `+strings.TrimPrefix(etag1, "W/"))
	srv.writeArchitectureJSON(recWeak, reqWeak, &g2, "", nil)
	if recWeak.Code != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified for weak-equivalent If-None-Match, got %d", recWeak.Code)
	}

	// 3. Topology change yields a fresh ETag and 200 OK even when old If-None-Match is sent.
	g3 := *g1
	g3.Nodes = append(append([]architecture.Node(nil), g1.Nodes...), architecture.Node{
		ID: "wl/shop/Deployment/db", Name: "db", Namespace: "shop", Kind: "Deployment", Layer: architecture.LayerData, Status: "healthy",
	})
	rec3 := httptest.NewRecorder()
	req3 := httptest.NewRequest(http.MethodGet, "/api/architecture", nil)
	req3.Header.Set("If-None-Match", etag1)
	srv.writeArchitectureJSON(rec3, req3, &g3, "", nil)
	if rec3.Code != http.StatusOK {
		t.Fatalf("expected 200 OK when graph changed, got %d", rec3.Code)
	}
	if etag3 := rec3.Header().Get("ETag"); etag3 == "" || etag3 == etag1 {
		t.Fatalf("expected new ETag on topology change, got %q (prev %q)", etag3, etag1)
	}
}

func TestQuantizeArchSince(t *testing.T) {
	cases := []struct {
		in   string
		want time.Duration
	}{
		{"", 15 * time.Minute},
		{"invalid", 15 * time.Minute},
		{"2m", 5 * time.Minute},
		{"5m", 5 * time.Minute},
		{"10m", 15 * time.Minute},
		{"45m", time.Hour},
		{"3h", 6 * time.Hour},
		{"12h", 24 * time.Hour},
		{"48h", 24 * time.Hour},
	}
	for _, tc := range cases {
		if got := quantizeArchSince(tc.in); got != tc.want {
			t.Fatalf("quantizeArchSince(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}
