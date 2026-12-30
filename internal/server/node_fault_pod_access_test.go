package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/internal/k8s"
	"k8s.io/client-go/kubernetes/fake"
)

// A Pod's page reads its node's fault from the Node's own issues read, so that
// read must hand the fault to a caller who can read the Node and nothing about
// it to a caller who can only read the Pod's namespace.
func TestNodeFaultReachesOnlyCallersWhoCanReadTheNode(t *testing.T) {
	restoreFixtureCache(t)
	k8s.ResetResourceCache()
	if err := k8s.InitTestResourceCache(fake.NewClientset(k8s.NodeFaultTestObjects()...)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	const path = "/api/issues/resource/nodes/_/gpu-1"
	nodeFaults := func(t *testing.T, s *Server) []issues.Issue {
		t.Helper()
		w := resourceIssuesRequest(t, s, path)
		if w.Code != http.StatusOK {
			t.Fatalf("status %d (body %s)", w.Code, w.Body.String())
		}
		var rows []issues.Issue
		if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
			t.Fatalf("decode: %v", err)
		}
		var faults []issues.Issue
		for _, row := range rows {
			if row.Category == "node_fault" {
				faults = append(faults, row)
			}
		}
		return faults
	}

	t.Run("auth off", func(t *testing.T) {
		if got := nodeFaults(t, newAuthServer(auth.Config{Mode: "none"})); len(got) != 1 || got[0].Reason != "GpuMemWatch" {
			t.Fatalf("node faults %+v, want the GpuMemWatch fault", got)
		}
	})

	t.Run("can read nodes", func(t *testing.T) {
		s := newAuthServer(auth.Config{Mode: "proxy"})
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
		perms.SetCanI("get", "", "nodes", "", true)
		perms.SetCanI("list", "", "nodes", "", true)
		s.seedUserPerms("pg-user", nil, perms)
		if got := nodeFaults(t, s); len(got) != 1 || got[0].Reason != "GpuMemWatch" {
			t.Fatalf("node faults %+v, want the GpuMemWatch fault", got)
		}
	})

	t.Run("namespace only", func(t *testing.T) {
		s := newAuthServer(auth.Config{Mode: "proxy"})
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
		perms.SetCanI("get", "", "nodes", "", false)
		perms.SetCanI("list", "", "nodes", "", false)
		s.seedUserPerms("pg-user", nil, perms)
		w := resourceIssuesRequest(t, s, path)
		if w.Code != http.StatusForbidden {
			t.Fatalf("status %d, want 403 (body %s)", w.Code, w.Body.String())
		}
		for _, detail := range []string{"GpuMemWatch", "DBE detected", "NVSentinel"} {
			if strings.Contains(w.Body.String(), detail) {
				t.Fatalf("refusal leaks %q: %s", detail, w.Body.String())
			}
		}
	})
}
