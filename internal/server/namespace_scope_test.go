package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/internal/settings"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/k8score"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// newTestServer constructs a Server with just the state needed by the
// namespace-pick helpers. Avoids the full New() path so we can drive the
// helpers directly without spinning up auth providers or a router.
//
// Only restores the context name on cleanup — does NOT call ResetTestState
// (which would nuke the connection state TestMain established).
func newTestServer(t *testing.T) *Server {
	t.Helper()
	prev := k8s.SetTestContextName("test-ctx")
	t.Cleanup(func() { k8s.SetTestContextName(prev) })
	return &Server{}
}

func reqAs(username string) *http.Request {
	r := httptest.NewRequest("GET", "/api/cluster/namespace", nil)
	if username != "" {
		ctx := pkgauth.ContextWithUser(r.Context(), &pkgauth.User{Username: username})
		r = r.WithContext(ctx)
	}
	return r
}

func TestNsPreferenceKey_PerUserIsolation(t *testing.T) {
	// Different users must produce distinct keys. Without the username,
	// one user's pick would shadow another's.
	if nsPreferenceKey("alice", "ctx") == nsPreferenceKey("bob", "ctx") {
		t.Error("alice and bob produced the same nsPreferenceKey")
	}
	// Same user, same context — keys must match.
	if nsPreferenceKey("alice", "ctx") != nsPreferenceKey("alice", "ctx") {
		t.Error("nsPreferenceKey is not deterministic")
	}
	// Empty username (no-auth) collapses to a per-context key.
	if nsPreferenceKey("", "ctx-a") == nsPreferenceKey("", "ctx-b") {
		t.Error("no-auth keys for different contexts should differ")
	}
	// Substring confusion: alice/foo must not collide with alic/efoo etc.
	// The \x00 separator makes this safe — verify by counterexample.
	if nsPreferenceKey("alice", "foo") == nsPreferenceKey("ali", "cefoo") {
		t.Error("nsPreferenceKey separator is ambiguous")
	}
}

func TestDeniedNamespacesUsesCoreWorkloadVisibility(t *testing.T) {
	permissions := &k8s.PermissionCheckResult{
		Scopes: map[string]k8score.ResourceScope{
			k8score.Pods:        {Enabled: true, Namespace: "team-a"},
			k8score.Deployments: {Enabled: true, Namespace: "team-b"},
			k8score.Nodes:       {Enabled: true},
		},
	}

	got := deniedNamespaces([]string{"team-a", "team-b", "team-c"}, permissions, false, "")
	if !slices.Equal(got, []string{"team-c"}) {
		t.Fatalf("deniedNamespaces = %v, want [team-c]", got)
	}
}

func TestDeniedNamespacesHandlesMultiNamespaceAndUnknownPermissions(t *testing.T) {
	permissions := &k8s.PermissionCheckResult{
		Scopes: map[string]k8score.ResourceScope{
			k8score.Pods: {Enabled: true, Namespace: "team-a"},
		},
		ScopeNamespaces: map[string][]string{
			k8score.Pods: {"team-a", "team-b"},
		},
	}

	if got := deniedNamespaces([]string{"team-a", "team-b"}, permissions, false, ""); len(got) != 0 {
		t.Fatalf("multi-namespace grants marked denied: %v", got)
	}
	if got := deniedNamespaces([]string{"team-a"}, nil, false, ""); len(got) != 0 {
		t.Fatalf("unknown permissions marked denied: %v", got)
	}
	clusterWide := &k8s.PermissionCheckResult{
		Scopes: map[string]k8score.ResourceScope{
			k8score.Deployments: {Enabled: true},
		},
	}
	if got := deniedNamespaces([]string{"team-a", "team-b"}, clusterWide, false, ""); len(got) != 0 {
		t.Fatalf("cluster-wide workload access marked denied: %v", got)
	}
}

func TestDeniedNamespacesOnlyMarksCurrentCacheScope(t *testing.T) {
	permissions := &k8s.PermissionCheckResult{Scopes: map[string]k8score.ResourceScope{}}

	got := deniedNamespaces([]string{"team-a", "team-b"}, permissions, true, "team-a")
	if !slices.Equal(got, []string{"team-a"}) {
		t.Fatalf("deniedNamespaces = %v, want [team-a]", got)
	}
	if got := deniedNamespaces([]string{"team-a", "team-b"}, permissions, true, ""); len(got) != 0 {
		t.Fatalf("namespaces marked denied without an active cache scope: %v", got)
	}
}

func TestSetAndGetActiveNamespaceForUser_PerUser(t *testing.T) {
	s := newTestServer(t)

	// Alice picks alpha; Bob picks beta + gamma. Each must read back their own picks.
	s.setActiveNamespaceForUser(reqAs("alice"), []string{"alpha"})
	s.setActiveNamespaceForUser(reqAs("bob"), []string{"beta", "gamma"})

	if got := s.getActiveNamespaceForUser(reqAs("alice")); !slices.Equal(got, []string{"alpha"}) {
		t.Errorf("alice: got %v, want [alpha]", got)
	}
	if got := s.getActiveNamespaceForUser(reqAs("bob")); !slices.Equal(got, []string{"beta", "gamma"}) {
		t.Errorf("bob: got %v, want [beta gamma]", got)
	}

	// A third user with no pick gets the empty default.
	if got := s.getActiveNamespaceForUser(reqAs("carol")); len(got) != 0 {
		t.Errorf("carol: expected empty pick, got %v", got)
	}
}

func TestSetActiveNamespaceForUser_EmptyClears(t *testing.T) {
	s := newTestServer(t)

	s.setActiveNamespaceForUser(reqAs("alice"), []string{"alpha", "beta"})
	s.setActiveNamespaceForUser(reqAs("alice"), nil) // clear

	if got := s.getActiveNamespaceForUser(reqAs("alice")); len(got) != 0 {
		t.Errorf("expected empty after nil-clear, got %v", got)
	}

	s.setActiveNamespaceForUser(reqAs("alice"), []string{"alpha"})
	s.setActiveNamespaceForUser(reqAs("alice"), []string{}) // empty slice also clears

	if got := s.getActiveNamespaceForUser(reqAs("alice")); len(got) != 0 {
		t.Errorf("expected empty after empty-slice clear, got %v", got)
	}
}

func TestSetActiveNamespaceForUser_NoAuth(t *testing.T) {
	s := newTestServer(t)

	// Auth disabled — empty username path. The key is still per-context.
	s.setActiveNamespaceForUser(reqAs(""), []string{"alpha"})
	if got := s.getActiveNamespaceForUser(reqAs("")); !slices.Equal(got, []string{"alpha"}) {
		t.Errorf("no-auth: got %v, want [alpha]", got)
	}
}

func TestSetActiveNamespaceForUser_DefensiveCopy(t *testing.T) {
	// Mutating the caller's slice after a Set must not corrupt stored state.
	s := newTestServer(t)
	picks := []string{"alpha", "beta"}
	s.setActiveNamespaceForUser(reqAs("alice"), picks)
	picks[0] = "MUTATED"

	got := s.getActiveNamespaceForUser(reqAs("alice"))
	if !slices.Equal(got, []string{"alpha", "beta"}) {
		t.Errorf("stored picks were mutated by caller: got %v", got)
	}
}

func TestSetActiveNamespaceForUser_NoContext(t *testing.T) {
	// When no kubeconfig context is set (e.g. before initial connection),
	// set/get must be no-ops — there's no cluster to scope to.
	prev := k8s.SetTestContextName("")
	t.Cleanup(func() { k8s.SetTestContextName(prev) })
	s := &Server{}

	s.setActiveNamespaceForUser(reqAs("alice"), []string{"alpha"})
	if got := s.getActiveNamespaceForUser(reqAs("alice")); len(got) != 0 {
		t.Errorf("expected empty without context, got %v", got)
	}
}

func TestClearAllNamespacePreferences(t *testing.T) {
	s := newTestServer(t)

	s.setActiveNamespaceForUser(reqAs("alice"), []string{"alpha"})
	s.setActiveNamespaceForUser(reqAs("bob"), []string{"beta", "gamma"})
	s.setActiveNamespaceForUser(reqAs(""), []string{"delta"})

	s.clearAllNamespacePreferences()

	for _, user := range []string{"alice", "bob", ""} {
		if got := s.getActiveNamespaceForUser(reqAs(user)); len(got) != 0 {
			t.Errorf("user=%q: expected cleared, got %v", user, got)
		}
	}
}

func TestFinalizePostContextSwitch_ClearsBothCaches(t *testing.T) {
	// Pin the load-bearing claim from the comment on finalizePostContextSwitch:
	// it MUST clear permCache AND every user's namespace pick. A regression
	// that drops either side leaves stale state attached to the new cluster.
	s := newTestServer(t)
	s.permCache = pkgauth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)
	s.seedUserPerms("alice", nil, &pkgauth.UserPermissions{AllowedNamespaces: []string{"alpha"}})
	s.setActiveNamespaceForUser(reqAs("alice"), []string{"alpha"})
	s.setActiveNamespaceForUser(reqAs("bob"), []string{"beta", "gamma"})

	s.finalizePostContextSwitch()

	if got := s.permCache.Get("alice", nil); got != nil {
		t.Errorf("permCache.Get(alice, nil) = %+v after finalize, want nil", got)
	}
	if got := s.getActiveNamespaceForUser(reqAs("alice")); len(got) != 0 {
		t.Errorf("alice ns pick survived: %v", got)
	}
	if got := s.getActiveNamespaceForUser(reqAs("bob")); len(got) != 0 {
		t.Errorf("bob ns pick survived: %v", got)
	}
}

func TestFinalizePostContextSwitch_NilPermCacheNoCrash(t *testing.T) {
	// finalizePostContextSwitch is called from CAPI connect / context switch
	// before s.permCache may have been initialized in some paths; guarding
	// nil is the contract.
	s := newTestServer(t)
	s.permCache = nil
	s.setActiveNamespaceForUser(reqAs("alice"), []string{"alpha"})

	s.finalizePostContextSwitch() // must not panic

	if got := s.getActiveNamespaceForUser(reqAs("alice")); len(got) != 0 {
		t.Errorf("ns pick survived nil-permCache finalize: %v", got)
	}
}

func TestClearAllNamespacePreferences_OnContextSwitch(t *testing.T) {
	// Picks made under context A must not survive a switch to context B —
	// they reference namespaces that don't exist on the new cluster.
	s := newTestServer(t)

	k8s.SetTestContextName("ctx-a")
	s.setActiveNamespaceForUser(reqAs("alice"), []string{"alpha", "beta"})

	// Switch context (callers do this via PerformContextSwitch which calls
	// clearAllNamespacePreferences before swapping context).
	s.clearAllNamespacePreferences()
	k8s.SetTestContextName("ctx-b")

	if got := s.getActiveNamespaceForUser(reqAs("alice")); len(got) != 0 {
		t.Errorf("pick survived context switch: got %v", got)
	}
}

func TestIntersectPicksWithAllowed(t *testing.T) {
	tests := []struct {
		name    string
		picks   []string
		allowed []string
		want    []string
	}{
		{
			name:    "empty picks returns nil (no narrowing)",
			picks:   nil,
			allowed: []string{"alpha", "beta"},
			want:    nil,
		},
		{
			name:    "nil allowed = cluster-admin pass-through",
			picks:   []string{"alpha", "beta"},
			allowed: nil,
			want:    []string{"alpha", "beta"},
		},
		{
			name:    "all picks allowed",
			picks:   []string{"alpha", "beta"},
			allowed: []string{"alpha", "beta", "gamma"},
			want:    []string{"alpha", "beta"},
		},
		{
			name:    "partial revocation drops only stale entries",
			picks:   []string{"alpha", "beta", "gamma"},
			allowed: []string{"alpha", "gamma"},
			want:    []string{"alpha", "gamma"},
		},
		{
			name:    "full revocation returns empty (caller decides to clear)",
			picks:   []string{"alpha", "beta"},
			allowed: []string{"gamma", "delta"},
			want:    []string{},
		},
		{
			name:    "preserves pick order",
			picks:   []string{"gamma", "alpha", "beta"},
			allowed: []string{"alpha", "beta", "gamma"},
			want:    []string{"gamma", "alpha", "beta"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := intersectPicksWithAllowed(tt.picks, tt.allowed)
			if !slices.Equal(got, tt.want) {
				t.Errorf("intersectPicksWithAllowed(%v, %v) = %v, want %v", tt.picks, tt.allowed, got, tt.want)
			}
		})
	}
}

func TestResolveHelmNamespaces_NoAuthUsesBackendFallback(t *testing.T) {
	s := newTestServer(t)
	restoreHelmNamespaceFallbackState(t)

	got, ok := s.resolveHelmNamespaces(reqAs(""))
	if !ok {
		t.Fatal("resolveHelmNamespaces returned ok=false")
	}
	if !slices.Equal(got, []string{"backend-fallback"}) {
		t.Fatalf("namespaces = %v, want backend fallback namespace", got)
	}
}

func TestResolveHelmNamespaces_AuthenticatedClusterWideUserDoesNotUseBackendFallback(t *testing.T) {
	s := newTestServer(t)
	restoreHelmNamespaceFallbackState(t)

	s.permCache = pkgauth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)
	s.seedUserPerms("alice", nil, &pkgauth.UserPermissions{AllowedNamespaces: nil})

	got, ok := s.resolveHelmNamespaces(reqAs("alice"))
	if !ok {
		t.Fatal("resolveHelmNamespaces returned ok=false")
	}
	if got != nil {
		t.Fatalf("namespaces = %v, want nil so Helm lists as the impersonated user cluster-wide", got)
	}
}

func TestResolveHelmNamespacesForScope_ClusterWideWorkloadReaderUsesPerNamespaceSecretAccess(t *testing.T) {
	s := newTestServer(t)
	perms := &pkgauth.UserPermissions{AllowedNamespaces: nil}
	perms.SetCanI("list", "", "secrets", "", false)
	perms.SetCanI("list", "", "secrets", "default", true)
	perms.SetCanI("list", "", "secrets", "broken", false)
	s.permCache = pkgauth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)
	s.seedUserPerms("alice", nil, perms)

	got, ok := s.resolveHelmNamespacesForScope(reqAs("alice"), nil)
	if !ok {
		t.Fatal("resolveHelmNamespacesForScope returned ok=false")
	}
	if !slices.Equal(got, []string{"default"}) {
		t.Fatalf("namespaces = %v, want the namespace with per-namespace Secret access", got)
	}
}

func restoreHelmNamespaceFallbackState(t *testing.T) {
	t.Helper()

	prevTimeout := k8s.NamespaceListTimeout
	k8s.NamespaceListTimeout = 100 * time.Millisecond
	t.Cleanup(func() { k8s.NamespaceListTimeout = prevTimeout })

	prevClient := k8s.SetTestClient(nil)
	t.Cleanup(func() { k8s.SetTestClient(prevClient) })

	dummyClient, err := kubernetes.NewForConfig(&rest.Config{Host: "http://127.0.0.1:1"})
	if err != nil {
		t.Fatalf("creating dummy client: %v", err)
	}
	k8s.SetTestClient(dummyClient)
	// No synced namespace cache to fall back to either.
	t.Cleanup(k8s.SwapResourceCacheForTest(nil))

	k8s.SetFallbackNamespace("backend-fallback")
	t.Cleanup(func() { k8s.SetFallbackNamespace("") })
}

// The shared TestMain cache holds exactly two namespaces: "default" and
// "broken". Anything else counts as deleted from the cluster.

// A data read never inherits the stored pick: the picker's selection is a UI
// preference that the UI sends explicitly, so a read naming no namespaces
// covers everything the caller may see.
func TestParseNamespacesForUser_IgnoresSavedPick(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newTestServer(t)
	s.setActiveNamespaceForUser(reqAs(""), []string{"default"})

	if got := s.parseNamespacesForUser(httptest.NewRequest("GET", "/api/resources/pods", nil)); got != nil {
		t.Fatalf("plain read = %v, want nil (all namespaces) despite the saved pick", got)
	}
	if got := s.parseNamespacesForUser(httptest.NewRequest("GET", "/api/resources/pods?namespaces=broken", nil)); !slices.Equal(got, []string{"broken"}) {
		t.Fatalf("explicit filter = %v, want [broken]", got)
	}
	if picks := s.getActiveNamespaceForUser(reqAs("")); !slices.Equal(picks, []string{"default"}) {
		t.Errorf("a data read disturbed the saved pick: %v", picks)
	}
}

// Ignoring the pick drops only the view filter: the caller's RBAC still bounds
// a plain read, and an explicit filter outside it is still denied.
func TestParseNamespacesForUser_IgnoresPickKeepsRBAC(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newTestServer(t)
	s.permCache = pkgauth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)
	s.seedUserPerms("alice", nil, &pkgauth.UserPermissions{AllowedNamespaces: []string{"default", "broken"}})
	s.seedUserPerms("carol", nil, &pkgauth.UserPermissions{AllowedNamespaces: []string{"broken"}})
	s.setActiveNamespaceForUser(reqAs("alice"), []string{"broken"})
	s.setActiveNamespaceForUser(reqAs("carol"), []string{"broken"})

	asUser := func(user, target string) *http.Request {
		r := httptest.NewRequest("GET", target, nil)
		return r.WithContext(pkgauth.ContextWithUser(r.Context(), &pkgauth.User{Username: user}))
	}

	if got := s.parseNamespacesForUser(asUser("alice", "/api/resources/pods")); !slices.Equal(got, []string{"default", "broken"}) {
		t.Fatalf("alice plain read = %v, want her RBAC ceiling [default broken], not her pick", got)
	}
	if got := s.parseNamespacesForUser(asUser("alice", "/api/resources/pods?namespaces=broken")); !slices.Equal(got, []string{"broken"}) {
		t.Fatalf("alice explicit filter = %v, want [broken]", got)
	}
	if got := s.parseNamespacesForUser(asUser("carol", "/api/resources/pods")); !slices.Equal(got, []string{"broken"}) {
		t.Fatalf("carol plain read = %v, want her RBAC ceiling [broken]", got)
	}
	if got := s.parseNamespacesForUser(asUser("carol", "/api/resources/pods?namespace=default")); !readscope.NoNamespaceAccess(got) {
		t.Fatalf("carol naming a denied namespace = %v, want no access", got)
	}
}

// Data reads neither seed nor rewrite the stored pick. A stale saved pick is
// left for the preference read (GET /api/cluster/namespace-scope), which is
// what prunes it — in memory and in settings.json — before the UI adopts it.
func TestNamespaceScope_PrunesStalePickThatDataReadsLeaveAlone(t *testing.T) {
	cases := []struct {
		name        string
		saved       []string
		wantActives []string
		wantSaved   []string // nil = entry deleted
	}{
		// The entry must be deleted, not emptied: an empty entry is the
		// explicit-All marker, which would suppress the kubeconfig default.
		{name: "fully deleted", saved: []string{"ghost"}, wantActives: []string{}, wantSaved: nil},
		{name: "partially deleted", saved: []string{"default", "ghost"}, wantActives: []string{"default"}, wantSaved: []string{"default"}},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			prevCtx := k8s.SetTestContextName("test-ctx")
			t.Cleanup(func() { k8s.SetTestContextName(prevCtx) })
			if _, err := settings.Update(func(st *settings.Settings) {
				st.ActiveNamespaces = map[string][]string{"test-ctx": tt.saved}
			}); err != nil {
				t.Fatalf("settings.Update: %v", err)
			}
			srv := New(Config{DevMode: true})
			t.Cleanup(srv.Stop)

			if got := srv.parseNamespacesForUser(httptest.NewRequest("GET", "/api/resources/pods", nil)); got != nil {
				t.Fatalf("plain read = %v, want nil (all namespaces)", got)
			}
			if picks := srv.getActiveNamespaceForUser(reqAs("")); picks != nil {
				t.Fatalf("a data read seeded the pick: %v", picks)
			}
			if saved := settings.Load().ActiveNamespaces["test-ctx"]; !slices.Equal(saved, tt.saved) {
				t.Fatalf("a data read rewrote the saved pick: %v, want %v", saved, tt.saved)
			}

			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/cluster/namespace-scope", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("namespace-scope status = %d: %s", rec.Code, rec.Body.String())
			}
			var scope NamespaceScopeResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &scope); err != nil {
				t.Fatalf("decode namespace-scope: %v", err)
			}
			if !slices.Equal(scope.Actives, tt.wantActives) {
				t.Errorf("actives = %v, want %v", scope.Actives, tt.wantActives)
			}
			// The UI keys each tab's own pick by this context.
			if scope.Context != "test-ctx" {
				t.Errorf("context = %q, want %q", scope.Context, "test-ctx")
			}
			if picks := srv.getActiveNamespaceForUser(reqAs("")); !slices.Equal(picks, tt.wantSaved) {
				t.Errorf("in-memory pick = %v, want %v", picks, tt.wantSaved)
			}
			saved, ok := settings.Load().ActiveNamespaces["test-ctx"]
			if tt.wantSaved == nil && ok {
				t.Errorf("stale pick survived in settings (entry = %v, want deleted)", saved)
			}
			if tt.wantSaved != nil && !slices.Equal(saved, tt.wantSaved) {
				t.Errorf("saved pick = %v, want %v", saved, tt.wantSaved)
			}
		})
	}
}

// The initial selection (kubeconfig namespace locally, the --namespaces list
// for any user) is seeded only by the preference read. A data read that came
// first must neither seed it nor burn its eligibility.
func TestParseNamespacesForUser_DoesNotSeedInitialSelection(t *testing.T) {
	t.Run("kubeconfig namespace", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		s := newTestServer(t)
		prevNs := k8s.SetTestContextNamespace("default")
		t.Cleanup(func() { k8s.SetTestContextNamespace(prevNs) })

		if got := s.parseNamespacesForUser(httptest.NewRequest("GET", "/api/resources/pods", nil)); got != nil {
			t.Fatalf("plain read = %v, want nil (all namespaces)", got)
		}
		if picks := s.getActiveNamespaceForUser(reqAs("")); picks != nil {
			t.Fatalf("a data read seeded the kubeconfig namespace: %v", picks)
		}
		s.loadSavedNamespacePreference(reqAs(""))
		if picks := s.getActiveNamespaceForUser(reqAs("")); !slices.Equal(picks, []string{"default"}) {
			t.Fatalf("preference read seed = %v, want [default]", picks)
		}
	})
	t.Run("configured namespaces", func(t *testing.T) {
		s := newTestServer(t)
		k8s.SetFallbackNamespaces([]string{"broken"})
		t.Cleanup(func() { k8s.SetFallbackNamespace("") })
		system := reqAs("radar:system:alerts:test")

		if got := s.parseNamespacesForUser(system); got != nil {
			t.Fatalf("system read = %v, want nil (all namespaces), not the configured list", got)
		}
		if picks := s.getActiveNamespaceForUser(system); picks != nil {
			t.Fatalf("a data read seeded the configured list: %v", picks)
		}
		alice := reqAs("alice")
		s.loadSavedNamespacePreference(alice)
		if picks := s.getActiveNamespaceForUser(alice); !slices.Equal(picks, []string{"broken"}) {
			t.Fatalf("preference read seed = %v, want [broken]", picks)
		}
	})
}

func TestPruneToExistingNamespaces(t *testing.T) {
	tests := []struct {
		name     string
		picks    []string
		existing []string
		want     []string
	}{
		{
			name:     "nil existing (informer unavailable) leaves picks alone",
			picks:    []string{"alpha", "beta"},
			existing: nil,
			want:     []string{"alpha", "beta"},
		},
		{
			name:     "empty existing leaves picks alone",
			picks:    []string{"alpha"},
			existing: []string{},
			want:     []string{"alpha"},
		},
		{
			name:     "deleted namespace dropped, survivors kept",
			picks:    []string{"alpha", "ghost"},
			existing: []string{"alpha", "beta"},
			want:     []string{"alpha"},
		},
		{
			name:     "all deleted returns empty",
			picks:    []string{"ghost", "phantom"},
			existing: []string{"alpha"},
			want:     []string{},
		},
		{
			// Duplicates are preserved when they still exist — the prune must
			// not dedup, so a no-op prune leaves the pick byte-for-byte equal.
			name:     "duplicates preserved when all exist",
			picks:    []string{"alpha", "alpha"},
			existing: []string{"alpha", "beta"},
			want:     []string{"alpha", "alpha"},
		},
		{
			// Duplicate survives, the deleted sibling is dropped — the survivor
			// count differs from the input, so the eviction still commits.
			name:     "duplicate kept, deleted sibling dropped",
			picks:    []string{"alpha", "alpha", "ghost"},
			existing: []string{"alpha", "beta"},
			want:     []string{"alpha", "alpha"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := pruneToExistingNamespaces(tt.picks, tt.existing)
			if !slices.Equal(got, tt.want) {
				t.Errorf("pruneToExistingNamespaces(%v, %v) = %v, want %v", tt.picks, tt.existing, got, tt.want)
			}
		})
	}
}

func TestParseNamespacesForUser_ForcedCacheScope(t *testing.T) {
	s := newTestServer(t)
	k8s.ForceNamespaceScope = true
	k8s.SetFallbackNamespace("prod")
	t.Cleanup(func() {
		k8s.ForceNamespaceScope = false
		k8s.SetFallbackNamespace("")
	})

	cases := []struct {
		name string
		url  string
		want []string
	}{
		{name: "no query uses cache scope", url: "/api/resources/pods", want: []string{"prod"}},
		{name: "query including cache scope narrows to cache scope", url: "/api/resources/pods?namespaces=prod,staging", want: []string{"prod"}},
		{name: "query outside cache scope returns no access", url: "/api/resources/pods?namespace=staging", want: []string{}},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", tt.url, nil)
			if got := s.parseNamespacesForUser(req); !slices.Equal(got, tt.want) {
				t.Fatalf("parseNamespacesForUser(%q) = %v, want %v", tt.url, got, tt.want)
			}
		})
	}
}

// The prune validates a snapshot of the pick; if a concurrent POST replaces
// the pick before the prune's write, the write must be skipped — otherwise a
// slow read reverts the user's fresh pick to pruned survivors of the old one.
func TestPruneDeletedNamespacePicks_SkipsWhenPickChangedMidFlight(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newTestServer(t)
	req := reqAs("")

	// The stale snapshot a slow read is working from.
	snapshot := []string{"default", "ghost"}
	s.setActiveNamespaceForUser(req, snapshot)

	// A user POST lands while the read is pruning its snapshot.
	s.setActiveNamespaceForUser(req, []string{"broken"})

	survivors := s.pruneDeletedNamespacePicks(req, "test-ctx", snapshot)
	if !slices.Equal(survivors, []string{"default"}) {
		t.Fatalf("survivors = %v, want [default] (this request still filters by its own snapshot)", survivors)
	}
	// The fresh pick must be untouched — the prune's write was skipped.
	if picks := s.getActiveNamespaceForUser(req); !slices.Equal(picks, []string{"broken"}) {
		t.Errorf("fresh pick reverted by stale prune: %v, want [broken]", picks)
	}
	if saved := settings.Load().ActiveNamespaces["test-ctx"]; len(saved) != 0 {
		t.Errorf("stale prune persisted survivors over the fresh pick: %v", saved)
	}
}

// commitPickMutation is the single guarded writer every read-path pick
// mutation goes through. A stale snapshot must never revert a concurrent POST.
func TestCommitPickMutation_SkipsWhenPickChangedMidFlight(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newTestServer(t)
	req := reqAs("")

	// The snapshot a slow read computed its survivors from.
	snapshot := []string{"default", "ghost"}
	s.setActiveNamespaceForUser(req, snapshot)

	// A user POST replaces the pick before the read commits.
	s.setActiveNamespaceForUser(req, []string{"broken"})

	// The read tries to trim its stale snapshot down to survivors.
	s.commitPickMutation(req, "test-ctx", snapshot, []string{"default"}, false)

	if picks := s.getActiveNamespaceForUser(req); !slices.Equal(picks, []string{"broken"}) {
		t.Errorf("fresh pick reverted by stale mutation: %v, want [broken]", picks)
	}
}

// A commit whose snapshot still matches the live pick must go through — the
// guard only skips on mismatch, it doesn't block the common case.
func TestCommitPickMutation_AppliesWhenSnapshotStillLive(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newTestServer(t)
	req := reqAs("")

	snapshot := []string{"default", "ghost"}
	s.setActiveNamespaceForUser(req, snapshot)

	s.commitPickMutation(req, "test-ctx", snapshot, []string{"default"}, false)

	if picks := s.getActiveNamespaceForUser(req); !slices.Equal(picks, []string{"default"}) {
		t.Errorf("in-memory pick = %v, want [default]", picks)
	}
	// persist=false: the in-memory trim must NOT touch settings.json.
	if saved := settings.Load().ActiveNamespaces["test-ctx"]; len(saved) != 0 {
		t.Errorf("view-filter trim leaked to settings: %v", saved)
	}
}

// persist=false must not touch settings even when it clears the pick — the
// empty-fallback clear and RBAC trim are in-memory view filters.
func TestCommitPickMutation_ClearWithoutPersistKeepsSettings(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newTestServer(t)
	req := reqAs("")

	if _, err := settings.Update(func(st *settings.Settings) {
		st.ActiveNamespaces = map[string][]string{"test-ctx": {"default"}}
	}); err != nil {
		t.Fatalf("settings.Update: %v", err)
	}
	s.setActiveNamespaceForUser(req, []string{"default"})

	s.commitPickMutation(req, "test-ctx", []string{"default"}, nil, false)

	if picks := s.getActiveNamespaceForUser(req); len(picks) != 0 {
		t.Errorf("pick not cleared in memory: %v", picks)
	}
	if saved := settings.Load().ActiveNamespaces["test-ctx"]; !slices.Equal(saved, []string{"default"}) {
		t.Errorf("in-memory clear leaked to settings: %v, want [default] preserved", saved)
	}
}

// A context switch between the caller's snapshot and the helper's write must
// skip the whole mutation — the helper keys off the passed snapshot ctxName,
// never the live context. Regression guard for a helper that re-derived the
// key from k8s.GetContextName() at write time: it would compare against one
// context's pick and store under another's.
func TestCommitPickMutation_SkipsAcrossContextSwitch(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newTestServer(t) // live context = test-ctx
	req := reqAs("")

	snapshot := []string{"default"}
	s.setActiveNamespaceForUser(req, snapshot) // pick under test-ctx

	// Switch context and preseed the SAME-valued pick under the new context.
	// A helper that keyed off the live context would find expected==current
	// here and wrongly clear it; the snapshot-pinned helper must not.
	prev := k8s.SetTestContextName("other-ctx")
	s.setActiveNamespaceForUser(req, []string{"default"}) // pick under other-ctx

	// Caller snapshotted test-ctx; the switch to other-ctx already happened.
	s.commitPickMutation(req, "test-ctx", snapshot, nil, false)

	// other-ctx pick untouched — the context guard skipped the whole mutation.
	if picks := s.getActiveNamespaceForUser(req); !slices.Equal(picks, []string{"default"}) {
		t.Errorf("other-ctx pick mutated under the wrong key: %v, want [default]", picks)
	}
	k8s.SetTestContextName(prev)
	// test-ctx pick also untouched.
	if picks := s.getActiveNamespaceForUser(req); !slices.Equal(picks, snapshot) {
		t.Errorf("test-ctx pick mutated after context switch: %v, want %v", picks, snapshot)
	}
}

// The first-request seed reads settings then stores. If a POST installs a
// fresh pick between the two, the seed must not overwrite it with the disk value.
func TestLoadSavedNamespacePreference_SeedDoesNotClobberFreshPick(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newTestServer(t)
	req := reqAs("")

	if _, err := settings.Update(func(st *settings.Settings) {
		st.ActiveNamespaces = map[string][]string{"test-ctx": {"default"}}
	}); err != nil {
		t.Fatalf("settings.Update: %v", err)
	}

	// A POST already set a different pick in memory.
	s.setActiveNamespaceForUser(req, []string{"broken"})

	s.loadSavedNamespacePreference(req)

	if picks := s.getActiveNamespaceForUser(req); !slices.Equal(picks, []string{"broken"}) {
		t.Errorf("seed clobbered fresh pick with disk value: %v, want [broken]", picks)
	}
}

// A context switch between snapshot and write must also skip the mutation —
// old-context survivors must not persist under the new context's key.
func TestPruneDeletedNamespacePicks_SkipsAcrossContextSwitch(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newTestServer(t)
	req := reqAs("")

	snapshot := []string{"default", "ghost"}
	s.setActiveNamespaceForUser(req, snapshot)

	// The pick was snapshotted under "test-ctx"; the context flips to
	// "other-ctx" before the prune runs. Preseed other-ctx with the SAME value,
	// so a prune that keyed off the live context would find its stored pick
	// equal to the snapshot and wrongly trim it. Prune carries the snapshot
	// ctx, so the commit guard (live context != snapshot ctx) skips the write.
	prev := k8s.SetTestContextName("other-ctx")
	s.setActiveNamespaceForUser(req, snapshot) // other-ctx pick == snapshot
	survivorsUnderOther := s.pruneDeletedNamespacePicks(req, "test-ctx", snapshot)
	_ = survivorsUnderOther

	// other-ctx's coincidentally-matching pick must NOT be trimmed to survivors.
	if picks := s.getActiveNamespaceForUser(req); !slices.Equal(picks, snapshot) {
		t.Errorf("new-context pick trimmed by a stale-snapshot prune: %v, want %v", picks, snapshot)
	}
	if saved := settings.Load().ActiveNamespaces["other-ctx"]; len(saved) != 0 {
		t.Errorf("survivors persisted under the new context's key: %v", saved)
	}
	k8s.SetTestContextName(prev)

	// The original context's pick is also untouched.
	if picks := s.getActiveNamespaceForUser(req); !slices.Equal(picks, snapshot) {
		t.Errorf("old-context pick mutated across switch: %v, want %v", picks, snapshot)
	}
}

// With no saved entry for the context, the first read defaults the pick to
// the kubeconfig context's explicitly-set namespace (kubectl parity). The
// seed is in-memory only — persisting it would freeze the kubeconfig value
// at first launch instead of following later kubens-style changes.
func TestLoadSavedNamespacePreference_DefaultsToKubeconfigNamespace(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newTestServer(t)
	req := reqAs("")
	prevNs := k8s.SetTestContextNamespace("default")
	t.Cleanup(func() { k8s.SetTestContextNamespace(prevNs) })

	s.loadSavedNamespacePreference(req)

	if picks := s.getActiveNamespaceForUser(req); !slices.Equal(picks, []string{"default"}) {
		t.Errorf("pick = %v, want [default]", picks)
	}
	if _, ok := settings.Load().ActiveNamespaces["test-ctx"]; ok {
		t.Error("kubeconfig-namespace seed was persisted to settings")
	}
}

// A kubeconfig context with no explicit namespace must not narrow the view —
// the historical "All namespaces" default stays.
func TestLoadSavedNamespacePreference_NoKubeconfigNamespaceNoSeed(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newTestServer(t)
	req := reqAs("")
	prevNs := k8s.SetTestContextNamespace("")
	t.Cleanup(func() { k8s.SetTestContextNamespace(prevNs) })

	s.loadSavedNamespacePreference(req)

	if picks := s.getActiveNamespaceForUser(req); picks != nil {
		t.Errorf("pick = %v, want none", picks)
	}
}

// A saved pick from a previous session wins over the kubeconfig namespace.
func TestLoadSavedNamespacePreference_SavedPickBeatsKubeconfigNamespace(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newTestServer(t)
	req := reqAs("")
	prevNs := k8s.SetTestContextNamespace("default")
	t.Cleanup(func() { k8s.SetTestContextNamespace(prevNs) })

	if _, err := settings.Update(func(st *settings.Settings) {
		st.ActiveNamespaces = map[string][]string{"test-ctx": {"saved"}}
	}); err != nil {
		t.Fatalf("settings.Update: %v", err)
	}

	s.loadSavedNamespacePreference(req)

	if picks := s.getActiveNamespaceForUser(req); !slices.Equal(picks, []string{"saved"}) {
		t.Errorf("pick = %v, want [saved]", picks)
	}
}

// An explicit "All namespaces" choice (persisted as an empty entry) must
// survive restarts — it suppresses the kubeconfig-namespace default.
func TestLoadSavedNamespacePreference_ExplicitAllBeatsKubeconfigNamespace(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newTestServer(t)
	req := reqAs("")
	prevNs := k8s.SetTestContextNamespace("default")
	t.Cleanup(func() { k8s.SetTestContextNamespace(prevNs) })

	if _, err := persistNamespacePick("test-ctx", nil, true); err != nil {
		t.Fatalf("persistNamespacePick: %v", err)
	}

	s.loadSavedNamespacePreference(req)

	if picks := s.getActiveNamespaceForUser(req); picks != nil {
		t.Errorf("pick = %v, want none (explicit All)", picks)
	}
}

// Authenticated users never get the shared kubeconfig default — the
// kubeconfig identity belongs to the server operator, not to them.
func TestLoadSavedNamespacePreference_AuthedUserGetsNoKubeconfigSeed(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newTestServer(t)
	req := reqAs("alice")
	prevNs := k8s.SetTestContextNamespace("default")
	t.Cleanup(func() { k8s.SetTestContextNamespace(prevNs) })

	s.loadSavedNamespacePreference(req)

	if picks := s.getActiveNamespaceForUser(req); picks != nil {
		t.Errorf("pick = %v, want none for authed user", picks)
	}
}

// Under --namespace-scope the cache-scope lifecycle owns namespace defaulting;
// the view-filter seed must stay out of the way.
func TestLoadSavedNamespacePreference_SkipsSeedUnderForceNamespaceScope(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newTestServer(t)
	req := reqAs("")
	prevNs := k8s.SetTestContextNamespace("default")
	t.Cleanup(func() { k8s.SetTestContextNamespace(prevNs) })
	prevForce := k8s.ForceNamespaceScope
	k8s.ForceNamespaceScope = true
	t.Cleanup(func() { k8s.ForceNamespaceScope = prevForce })

	s.loadSavedNamespacePreference(req)

	if picks := s.getActiveNamespaceForUser(req); picks != nil {
		t.Errorf("pick = %v, want none under --namespace-scope", picks)
	}
}

// The two empty-pick persistence modes must round-trip distinctly: an explicit
// clear keeps an empty entry (user chose All), a system prune deletes it
// (context returns to the kubeconfig default).
func TestPersistNamespacePick_ExplicitAllRoundTrip(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	if _, err := persistNamespacePick("test-ctx", nil, true); err != nil {
		t.Fatalf("persistNamespacePick(explicitAll): %v", err)
	}
	saved, ok := settings.Load().ActiveNamespaces["test-ctx"]
	if !ok {
		t.Fatal("explicit-all marker was not persisted")
	}
	if len(saved) != 0 {
		t.Fatalf("explicit-all marker holds namespaces: %v", saved)
	}

	if _, err := persistNamespacePick("test-ctx", nil, false); err != nil {
		t.Fatalf("persistNamespacePick(prune): %v", err)
	}
	if _, ok := settings.Load().ActiveNamespaces["test-ctx"]; ok {
		t.Error("prune-to-empty left an entry behind")
	}
}

// A kubeconfig namespace that doesn't exist in the cluster must not seed —
// otherwise every read would seed it, prune it, and rewrite settings.json in
// a loop.
func TestLoadSavedNamespacePreference_NonexistentKubeconfigNamespaceNoSeed(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newTestServer(t)
	req := reqAs("")
	prevNs := k8s.SetTestContextNamespace("ghost")
	t.Cleanup(func() { k8s.SetTestContextNamespace(prevNs) })

	s.loadSavedNamespacePreference(req)

	if picks := s.getActiveNamespaceForUser(req); picks != nil {
		t.Errorf("pick = %v, want none for nonexistent kubeconfig namespace", picks)
	}
}

// The singular --namespace flag outranks the kubeconfig context namespace.
// This is what makes the flag effective for --no-browser and embedder flows,
// where no URL parameter carries it to the frontend.
func TestLoadSavedNamespacePreference_SingularFlagBeatsKubeconfigNamespace(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newTestServer(t)
	req := reqAs("")
	prevNs := k8s.SetTestContextNamespace("default")
	t.Cleanup(func() { k8s.SetTestContextNamespace(prevNs) })
	k8s.SetFallbackNamespace("broken")
	t.Cleanup(func() { k8s.SetFallbackNamespace("") })

	s.loadSavedNamespacePreference(req)

	if picks := s.getActiveNamespaceForUser(req); !slices.Equal(picks, []string{"broken"}) {
		t.Errorf("pick = %v, want [broken] (singular flag over kubeconfig)", picks)
	}
}

// A failed settings read must not seed: the zero value is indistinguishable
// from "never picked", and a seed would stick in memory past the transient
// failure, shadowing the user's real saved pick until restart.
func TestLoadSavedNamespacePreference_UnreadableSettingsNoSeed(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	s := newTestServer(t)
	req := reqAs("")
	prevNs := k8s.SetTestContextNamespace("default")
	t.Cleanup(func() { k8s.SetTestContextNamespace(prevNs) })

	if err := os.MkdirAll(filepath.Join(home, ".radar"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, ".radar", "settings.json"), []byte("{corrupt"), 0o644); err != nil {
		t.Fatalf("write corrupt settings: %v", err)
	}

	s.loadSavedNamespacePreference(req)

	if picks := s.getActiveNamespaceForUser(req); picks != nil {
		t.Errorf("pick = %v, want none while settings are unreadable", picks)
	}
}

// A user clear must hold for the session even when persisting the explicit-All
// marker to disk fails: the in-memory empty entry blocks the kubeconfig seed,
// so the clear isn't reverted by the response's own scope read.
func TestSetActiveNamespaceForUser_ClearBlocksKubeconfigSeed(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newTestServer(t)
	req := reqAs("")
	prevNs := k8s.SetTestContextNamespace("default")
	t.Cleanup(func() { k8s.SetTestContextNamespace(prevNs) })

	s.setActiveNamespaceForUser(req, []string{"default"})
	s.setActiveNamespaceForUser(req, nil) // clear; disk has no marker

	s.loadSavedNamespacePreference(req)

	if picks := s.getActiveNamespaceForUser(req); len(picks) != 0 {
		t.Errorf("pick = %v, want cleared (seed must not override an in-session clear)", picks)
	}
}

// --namespaces seeds each user's picker once per session; a clear back to
// "All namespaces" must stick instead of being re-applied on the next read.
func TestLoadSavedNamespacePreference_SeedsConfiguredNamespacesOnce(t *testing.T) {
	s := newTestServer(t)
	k8s.SetFallbackNamespaces([]string{"team-a", "team-b"})
	t.Cleanup(func() { k8s.SetFallbackNamespace("") })
	req := reqAs("alice")

	s.loadSavedNamespacePreference(req)
	if got := s.getActiveNamespaceForUser(req); !slices.Equal(got, []string{"team-a", "team-b"}) {
		t.Fatalf("configured seed = %v, want [team-a team-b]", got)
	}

	s.setActiveNamespaceForUser(req, nil) // user clears to All
	s.loadSavedNamespacePreference(req)
	if got := s.getActiveNamespaceForUser(req); len(got) != 0 {
		t.Fatalf("configured list re-seeded after clear: %v", got)
	}

	// A different user gets their own seed.
	bob := reqAs("bob")
	s.loadSavedNamespacePreference(bob)
	if got := s.getActiveNamespaceForUser(bob); !slices.Equal(got, []string{"team-a", "team-b"}) {
		t.Fatalf("second user seed = %v, want [team-a team-b]", got)
	}
}

// A locally persisted pick outranks the configured startup list, and the
// seed eligibility burned in that pass keeps the configured list from
// re-applying after the user clears.
func TestLoadSavedNamespacePreference_LocalSavedPickBeatsConfigured(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	s := newTestServer(t)
	k8s.SetFallbackNamespaces([]string{"team-a", "team-b"})
	t.Cleanup(func() { k8s.SetFallbackNamespace("") })
	if _, err := settings.Update(func(st *settings.Settings) {
		st.ActiveNamespaces = map[string][]string{"test-ctx": {"team-b"}}
	}); err != nil {
		t.Fatalf("settings.Update: %v", err)
	}

	req := reqAs("")
	s.loadSavedNamespacePreference(req)
	if got := s.getActiveNamespaceForUser(req); !slices.Equal(got, []string{"team-b"}) {
		t.Fatalf("saved pick = %v, want [team-b]", got)
	}
}

// --namespace (singular) steers RBAC probing but must NOT seed the picker;
// and after a context switch the configured list references the previous
// cluster, so it must not seed either.
func TestLoadSavedNamespacePreference_ConfiguredSeedGates(t *testing.T) {
	s := newTestServer(t)
	k8s.SetFallbackNamespace("solo-ns")
	t.Cleanup(func() { k8s.SetFallbackNamespace("") })
	req := reqAs("alice")
	s.loadSavedNamespacePreference(req)
	if got := s.getActiveNamespaceForUser(req); len(got) != 0 {
		t.Fatalf("--namespace must not seed the picker, got %v", got)
	}

	// Plural flag set, but context switched afterwards → stale list, no seed.
	k8s.SetFallbackNamespaces([]string{"team-a"})
	prev := k8s.SetTestContextName("other-ctx")
	t.Cleanup(func() { k8s.SetTestContextName(prev) })
	req2 := reqAs("bob")
	s.loadSavedNamespacePreference(req2)
	if got := s.getActiveNamespaceForUser(req2); len(got) != 0 {
		t.Fatalf("stale-context configured list must not seed, got %v", got)
	}
}

// Context switch drops seed marks: returning to the startup context
// re-applies the configured initial view to a fresh session.
func TestClearAllNamespacePreferences_ResetsSeedMarks(t *testing.T) {
	s := newTestServer(t)
	k8s.SetFallbackNamespaces([]string{"team-a"})
	t.Cleanup(func() { k8s.SetFallbackNamespace("") })
	req := reqAs("alice")

	s.loadSavedNamespacePreference(req)
	s.setActiveNamespaceForUser(req, nil) // clear → seed mark burned

	s.clearAllNamespacePreferences() // context switch

	s.loadSavedNamespacePreference(req)
	if got := s.getActiveNamespaceForUser(req); !slices.Equal(got, []string{"team-a"}) {
		t.Fatalf("seed after context-switch reset = %v, want [team-a]", got)
	}
}

// The deterministic seed-override case: a user who picked and then cleared
// BEFORE the first load must not receive the configured list — the explicit
// set burned seed eligibility even though no load had run yet.
func TestLoadSavedNamespacePreference_PostBeforeFirstLoadBurnsSeed(t *testing.T) {
	s := newTestServer(t)
	k8s.SetFallbackNamespaces([]string{"team-a", "team-b"})
	t.Cleanup(func() { k8s.SetFallbackNamespace("") })
	req := reqAs("alice")

	s.setActiveNamespaceForUser(req, []string{"team-b"}) // pick before any load
	s.setActiveNamespaceForUser(req, nil)                // then clear

	s.loadSavedNamespacePreference(req)
	if got := s.getActiveNamespaceForUser(req); len(got) != 0 {
		t.Fatalf("explicit clear before first load was overridden by seed: %v", got)
	}
}

// finalizePostContextSwitch takes nsPickMu itself; no caller may hold it.
// This pins the lock discipline: it must complete promptly when nothing
// holds the lock, and the rescope path in handleSetActiveNamespace releases
// it, keeping the lock free while it waits for the admission that reaches finalize.
func TestFinalizePostContextSwitch_TakesNsPickMuItself(t *testing.T) {
	s := newTestServer(t)
	s.setActiveNamespaceForUser(reqAs("alice"), []string{"alpha"})

	done := make(chan struct{})
	go func() {
		s.finalizePostContextSwitch()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("finalizePostContextSwitch blocked with no lock holders")
	}
	if got := s.getActiveNamespaceForUser(reqAs("alice")); len(got) != 0 {
		t.Fatalf("picks survived finalize: %v", got)
	}
}

// A stale settings snapshot must not resurrect a pick the user explicitly
// cleared: the settings seed goes through the same marker-gated protocol as
// the configured seed, and an explicit set/clear burns the marker.
func TestLoadSavedNamespacePreference_StaleSettingsCannotOverrideClear(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	s := newTestServer(t)
	if _, err := settings.Update(func(st *settings.Settings) {
		st.ActiveNamespaces = map[string][]string{"test-ctx": {"stale-ns"}}
	}); err != nil {
		t.Fatalf("settings.Update: %v", err)
	}
	req := reqAs("")

	// User expressed intent (set then clear) before/while a load's settings
	// snapshot was in flight; the disk entry still says stale-ns.
	s.setActiveNamespaceForUser(req, []string{"fresh-ns"})
	s.setActiveNamespaceForUser(req, nil)

	s.loadSavedNamespacePreference(req)
	if got := s.getActiveNamespaceForUser(req); len(got) != 0 {
		t.Fatalf("stale settings snapshot overrode explicit clear: %v", got)
	}
}

// A settings.json pick burns configured-seed eligibility: once the pick is
// later evicted (deleted-namespace prune, explicit clear), reads fall back to
// All namespaces — the configured list must not resurface.
func TestLoadSavedNamespacePreference_SettingsSeedBurnsConfigured(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	s := newTestServer(t)
	k8s.SetFallbackNamespaces([]string{"team-a", "team-b"})
	t.Cleanup(func() { k8s.SetFallbackNamespace("") })
	if _, err := settings.Update(func(st *settings.Settings) {
		st.ActiveNamespaces = map[string][]string{"test-ctx": {"team-b"}}
	}); err != nil {
		t.Fatalf("settings.Update: %v", err)
	}
	req := reqAs("")

	s.loadSavedNamespacePreference(req)
	if got := s.getActiveNamespaceForUser(req); !slices.Equal(got, []string{"team-b"}) {
		t.Fatalf("saved pick = %v, want [team-b]", got)
	}

	// Evict the pick the way the prune does: in-memory + settings entry.
	s.setActiveNamespaceForUser(req, nil)
	if _, err := settings.Update(func(st *settings.Settings) {
		st.ActiveNamespaces = map[string][]string{}
	}); err != nil {
		t.Fatalf("settings.Update: %v", err)
	}

	s.loadSavedNamespacePreference(req)
	if got := s.getActiveNamespaceForUser(req); len(got) != 0 {
		t.Fatalf("configured list resurfaced after settings pick eviction: %v", got)
	}
}
