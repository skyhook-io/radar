package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/skyhook-io/radar/internal/connectionruntime"
	prometheuspkg "github.com/skyhook-io/radar/internal/prometheus"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
)

func TestResolveRightsizingScanScopeUnrestrictedRequiresClusterListPerKind(t *testing.T) {
	s := newTestServer(t)
	s.permCache = pkgauth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)
	perms := &pkgauth.UserPermissions{AllowedNamespaces: nil}
	perms.SetCanI("list", "apps", "deployments", "", true)
	perms.SetCanI("list", "apps", "statefulsets", "", false)
	perms.SetCanI("list", "apps", "daemonsets", "", true)
	s.seedUserPerms("alice", nil, perms)

	scope := s.resolveRightsizingScanScope(reqAs("alice"), nil)
	if namespaces, ok := scope.NamespacesByKind["Deployment"]; !ok || namespaces != nil {
		t.Fatalf("Deployment scope = %v, present=%v; want unrestricted nil scope", namespaces, ok)
	}
	if _, ok := scope.NamespacesByKind["StatefulSet"]; ok {
		t.Fatal("StatefulSet included despite denied cluster-wide list")
	}
	if namespaces, ok := scope.NamespacesByKind["DaemonSet"]; !ok || namespaces != nil {
		t.Fatalf("DaemonSet scope = %v, present=%v; want unrestricted nil scope", namespaces, ok)
	}
	if !slices.Equal(scope.RestrictedKinds, []string{"StatefulSet"}) {
		t.Fatalf("restricted kinds = %v, want [StatefulSet]", scope.RestrictedKinds)
	}
}

func TestResolveRightsizingScanScopeSelectedNamespacesWithoutAuth(t *testing.T) {
	s := newTestServer(t)
	scope := s.resolveRightsizingScanScope(reqAs(""), []string{"beta", "alpha"})
	for _, kind := range []string{"Deployment", "StatefulSet", "DaemonSet"} {
		if got := scope.NamespacesByKind[kind]; !slices.Equal(got, []string{"alpha", "beta"}) {
			t.Errorf("%s namespaces = %v, want [alpha beta]", kind, got)
		}
	}
	if len(scope.RestrictedKinds) != 0 {
		t.Fatalf("restricted kinds = %v, want none", scope.RestrictedKinds)
	}
}

func TestResolveRightsizingScanScopeFiltersEachKindAcrossNamespaces(t *testing.T) {
	s := newTestServer(t)
	s.permCache = pkgauth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)
	perms := &pkgauth.UserPermissions{AllowedNamespaces: []string{"alpha", "beta"}}
	perms.SetCanI("list", "apps", "deployments", "alpha", true)
	perms.SetCanI("list", "apps", "deployments", "beta", false)
	perms.SetCanI("list", "apps", "statefulsets", "alpha", true)
	perms.SetCanI("list", "apps", "statefulsets", "beta", true)
	perms.SetCanI("list", "apps", "daemonsets", "alpha", false)
	perms.SetCanI("list", "apps", "daemonsets", "beta", false)
	s.seedUserPerms("alice", nil, perms)

	scope := s.resolveRightsizingScanScope(reqAs("alice"), []string{"beta", "alpha"})
	if got := scope.NamespacesByKind["Deployment"]; !slices.Equal(got, []string{"alpha"}) {
		t.Fatalf("Deployment namespaces = %v, want [alpha]", got)
	}
	if got := scope.NamespacesByKind["StatefulSet"]; !slices.Equal(got, []string{"alpha", "beta"}) {
		t.Fatalf("StatefulSet namespaces = %v, want [alpha beta]", got)
	}
	if _, ok := scope.NamespacesByKind["DaemonSet"]; ok {
		t.Fatal("DaemonSet included despite no readable requested namespace")
	}
	if !slices.Equal(scope.RestrictedKinds, []string{"Deployment", "DaemonSet"}) {
		t.Fatalf("restricted kinds = %v, want [Deployment DaemonSet]", scope.RestrictedKinds)
	}
}

func TestResolveRightsizingScanScopeNoNamespaceAccessExcludesAllKinds(t *testing.T) {
	s := newTestServer(t)
	scope := s.resolveRightsizingScanScope(reqAs(""), []string{})
	if len(scope.NamespacesByKind) != 0 {
		t.Fatalf("scope includes kinds with no namespace access: %v", scope.NamespacesByKind)
	}
	if !slices.Equal(scope.RestrictedKinds, []string{"Deployment", "StatefulSet", "DaemonSet"}) {
		t.Fatalf("restricted kinds = %v, want every scan kind", scope.RestrictedKinds)
	}
}

func TestHandleRightsizingScanExplicitDeniedNamespaceReturnsForbidden(t *testing.T) {
	s := newTestServer(t)
	s.permCache = pkgauth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)
	s.seedUserPerms("alice", nil, &pkgauth.UserPermissions{AllowedNamespaces: []string{"alpha"}})
	req := httptest.NewRequest(http.MethodPost, "/api/prometheus/rightsizing/scan?namespace=beta", nil)
	req = req.WithContext(pkgauth.ContextWithUser(req.Context(), &pkgauth.User{Username: "alice"}))
	rec := httptest.NewRecorder()

	s.handleRightsizingScan(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403; body=%s", rec.Code, rec.Body.String())
	}
}

func TestRightsizingScanKeepsUnavailableSettingsResult(t *testing.T) {
	reason := errors.New("saved metrics configuration is invalid")
	s := serverWithTestIntegrations(t, connectionruntime.Settings{MetricsError: reason})
	request := func(method string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/prometheus/rightsizing/scan", nil)
		w := httptest.NewRecorder()
		s.handleRightsizingScan(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%s status = %d, body = %s", method, w.Code, w.Body)
		}
		return w
	}
	if w := request(http.MethodGet); w.Body.String() != "null\n" {
		t.Fatalf("initial snapshot = %s", w.Body)
	}
	request(http.MethodPost)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		w := request(http.MethodGet)
		var result prometheuspkg.RightsizingScanResponse
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if result.ScanStatus == "finished" {
			if result.State != prometheuspkg.RightsizingScanUnavailable || result.Reason != reason.Error() {
				t.Fatalf("unavailable result = %+v", result)
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("scan did not retain the settings failure")
}

func TestHasExplicitNamespaceFilter(t *testing.T) {
	for _, tt := range []struct {
		url  string
		want bool
	}{
		{url: "/api/prometheus/rightsizing/scan", want: false},
		{url: "/api/prometheus/rightsizing/scan?namespace=alpha", want: true},
		{url: "/api/prometheus/rightsizing/scan?namespaces=alpha,beta", want: true},
		{url: "/api/prometheus/rightsizing/scan?namespaces=,,", want: false},
	} {
		req := httptest.NewRequest(http.MethodPost, tt.url, nil)
		if got := hasExplicitNamespaceFilter(req); got != tt.want {
			t.Errorf("hasExplicitNamespaceFilter(%q) = %v, want %v", tt.url, got, tt.want)
		}
	}
}

func TestScanIDUsesOriginalScopeAndRechecksPermissions(t *testing.T) {
	s := newTestServer(t)
	manager := installTestMetrics(t, "").RightsizingScans()
	t.Cleanup(manager.Close)
	s.permCache = pkgauth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)
	perms := &pkgauth.UserPermissions{AllowedNamespaces: []string{"alpha"}}
	for _, resource := range []string{"deployments", "statefulsets", "daemonsets"} {
		perms.SetCanI("list", "apps", resource, "alpha", true)
	}
	s.seedUserPerms("alice", nil, perms)
	request := func(method, path, user, id string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		ctx := pkgauth.ContextWithUser(req.Context(), &pkgauth.User{Username: user})
		route := chi.NewRouteContext()
		route.URLParams.Add("scanId", id)
		req = req.WithContext(context.WithValue(ctx, chi.RouteCtxKey, route))
		rec := httptest.NewRecorder()
		s.handleRightsizingScan(rec, req)
		return rec
	}
	started := request(http.MethodPost, "/api/prometheus/rightsizing/scan?namespace=alpha", "alice", "")
	if started.Code != http.StatusOK {
		t.Fatalf("start: %d %s", started.Code, started.Body)
	}
	var scan prometheuspkg.RightsizingScanResponse
	if err := json.Unmarshal(started.Body.Bytes(), &scan); err != nil {
		t.Fatal(err)
	}
	if scan.ScanID == "" {
		t.Fatal("missing scan ID")
	}
	wrongFilter := request(http.MethodGet, "/api/prometheus/rightsizing/scan/"+scan.ScanID+"?namespace=beta", "alice", scan.ScanID)
	if wrongFilter.Code != http.StatusOK {
		t.Fatalf("ID lookup applied a new view filter: %d %s", wrongFilter.Code, wrongFilter.Body)
	}
	other := request(http.MethodGet, "/api/prometheus/rightsizing/scan/"+scan.ScanID, "bob", scan.ScanID)
	if other.Code != http.StatusNotFound {
		t.Fatalf("other user could inspect scan: %d", other.Code)
	}
	perms.SetCanI("list", "apps", "deployments", "alpha", false)
	revoked := request(http.MethodGet, "/api/prometheus/rightsizing/scan/"+scan.ScanID, "alice", scan.ScanID)
	if revoked.Code != http.StatusConflict {
		t.Fatalf("revoked scope still readable: %d %s", revoked.Code, revoked.Body)
	}
}

func TestResolveRightsizingScanScopeCNPGClusters(t *testing.T) {
	seedCNPGStorageCluster(t, "alpha")
	s := newTestServer(t)
	s.permCache = pkgauth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)
	for _, tc := range []struct {
		user           string
		clusters, pods bool
	}{{"reader", true, true}, {"no-clusters", false, true}, {"no-pods", true, false}} {
		for _, namespaces := range [][]string{nil, {"alpha"}} {
			perms := &pkgauth.UserPermissions{AllowedNamespaces: namespaces}
			scopeNS := ""
			if namespaces != nil {
				scopeNS = "alpha"
			}
			for _, resource := range []string{"deployments", "statefulsets", "daemonsets"} {
				perms.SetCanI("list", "apps", resource, scopeNS, true)
			}
			perms.SetCanI("list", "postgresql.cnpg.io", "clusters", "", tc.clusters && namespaces == nil)
			perms.SetCanI("list", "postgresql.cnpg.io", "clusters", scopeNS, tc.clusters)
			perms.SetCanI("get", "", "pods", scopeNS, tc.pods)
			s.seedUserPerms(tc.user, nil, perms)

			scope := s.resolveRightsizingScanScope(reqAs(tc.user), namespaces)
			got, readable := scope.NamespacesByKind["Cluster"]
			if want := tc.clusters && tc.pods; readable != want || !slices.Equal(got, namespaces) && want || slices.Contains(scope.RestrictedKinds, "Cluster") == want {
				t.Errorf("%s in %v: Clusters in %v (%v), restricted %v", tc.user, namespaces, got, readable, scope.RestrictedKinds)
			}
		}
	}
}
