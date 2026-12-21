package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/skyhook-io/radar/internal/auth"
	cnpgsvc "github.com/skyhook-io/radar/internal/cnpg"
	integration "github.com/skyhook-io/radar/internal/integration"
	"github.com/skyhook-io/radar/internal/k8s"
)

func TestCNPGActionPartialOutcomeSerialization(t *testing.T) {
	err := &integration.ActionError{Status: http.StatusForbidden, Code: integration.ActionCodePartial, Message: "denied by admission policy", Completed: []string{"deleted PVC pg-2", "deleted PVC pg-2-wal"}}

	rec := httptest.NewRecorder()
	(&Server{}).writeCNPGActionError(rec, err, "destroyInstance", "db", "pg")
	body := rec.Body.String()
	if rec.Code != http.StatusForbidden || !strings.Contains(body, `"code":"partial"`) || !strings.Contains(body, `"completed":["deleted PVC pg-2","deleted PVC pg-2-wal"]`) {
		t.Errorf("response = %d %s", rec.Code, body)
	}
}

func TestCNPGClusterSessions_WaitsForPrimary(t *testing.T) {
	seedCNPGWorkspace(t, cnpgWorkspaceTestKinds, withUID(cnpgObj("postgresql.cnpg.io/v1", "Cluster", "pgsessionswait", "analytics", map[string]any{"instances": int64(1)}, nil), "analytics-uid"))
	resp, err := http.Get(testServer.URL + "/api/cnpg/clusters/pgsessionswait/analytics/sessions")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got cnpgsvc.CNPGSessionsResponse
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || got.State != "unavailable" || got.Error != "" || got.Reason != "Available once the primary is running" {
		t.Fatalf("%d: %+v", resp.StatusCode, got)
	}
	env := newAuthTestServer(t)
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"pgsessionswait"}}
	perms.SetCanI("get", cnpgsvc.Group, "clusters", "pgsessionswait", true)
	perms.SetCanI("list", "", "pods", "pgsessionswait", true)
	perms.SetCanI("create", "", "pods/exec", "pgsessionswait", false)
	env.srv.seedUserPerms("no-exec-before-primary", nil, perms)
	denied := env.authGet(t, "/api/cnpg/clusters/pgsessionswait/analytics/sessions", "no-exec-before-primary", "")
	defer denied.Body.Close()
	if err := json.NewDecoder(denied.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if denied.StatusCode != http.StatusOK || got.State != "denied" || got.Permission.Exec != integration.PermissionDenied {
		t.Fatalf("missing primary must not imply exec access: %d %+v", denied.StatusCode, got)
	}
}

// In user-token mode a member and an owner can share one Kubernetes identity;
// only their Hub groups differ. Reading CNPG sessions needs pods/exec, which
// a blocked namespace refuses to the member. That refusal must not be served
// to the owner from the per-identity cache, and a cached Kubernetes yes must
// not let the member past the block.
func TestCNPGClusterSessionsBlockedNamespaceSharedIdentity(t *testing.T) {
	const ns = "pgsessblocked"
	seedCNPGWorkspace(t, cnpgWorkspaceTestKinds, withUID(cnpgObj("postgresql.cnpg.io/v1", "Cluster", ns, "analytics", map[string]any{"instances": int64(1)}, nil), "blocked-uid"))
	t.Cleanup(k8s.SetTestBlockedNamespaces("", "", k8s.BlockedNamespacesConfig{Enabled: true, Namespaces: []string{ns}, ExemptGroups: []string{"radar:owner"}}))
	env := newAuthTestServer(t)
	kubeGroups := []string{"system:authenticated"}
	member := &auth.User{Username: "alice", Groups: kubeGroups, Token: "t", HubGroups: []string{"radar:member"}}
	owner := &auth.User{Username: "alice", Groups: kubeGroups, Token: "t", HubGroups: []string{"radar:owner"}}
	seed := func(exec *bool) {
		perms := &auth.UserPermissions{AllowedNamespaces: []string{ns}}
		perms.SetCanI("get", cnpgsvc.Group, "clusters", ns, true)
		perms.SetCanI("list", "", "pods", ns, true)
		if exec != nil {
			perms.SetCanI("create", "", "pods/exec", ns, *exec)
		}
		env.srv.seedUserPerms("alice", kubeGroups, perms)
	}
	sessions := func(user *auth.User) cnpgsvc.CNPGSessionsResponse {
		t.Helper()
		// Straight to the handler: the user-token identity comes from the
		// context, past the proxy-header sign-in.
		r := requestWithUser(http.MethodGet, "/api/cnpg/clusters/"+ns+"/analytics/sessions", user)
		route := chi.NewRouteContext()
		route.URLParams.Add("namespace", ns)
		route.URLParams.Add("name", "analytics")
		r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, route))
		rec := httptest.NewRecorder()
		env.srv.handleCNPGClusterSessions(rec, r)
		var got cnpgsvc.CNPGSessionsResponse
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
			t.Fatalf("sessions = %d %s", rec.Code, rec.Body.String())
		}
		return got
	}

	// Member first: refused, and the refusal isn't cached for the identity.
	seed(nil)
	if got := sessions(member); got.Permission.Exec != integration.PermissionDenied {
		t.Fatalf("member exec permission = %q, want denied", got.Permission.Exec)
	}
	if got := sessions(owner); got.Permission.Exec == integration.PermissionDenied {
		t.Fatalf("owner after member: exec permission = %q, the member's refusal leaked through the cache", got.Permission.Exec)
	}

	// Kubernetes says yes for the identity: the owner gets it, the member doesn't.
	allowed := true
	seed(&allowed)
	if got := sessions(owner); got.Permission.Exec != integration.PermissionAllowed {
		t.Fatalf("owner exec permission = %q, want allowed", got.Permission.Exec)
	}
	if got := sessions(member); got.Permission.Exec != integration.PermissionDenied {
		t.Fatalf("member with a cached Kubernetes yes: exec permission = %q, want denied", got.Permission.Exec)
	}
}
