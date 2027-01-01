package server

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
)

type ownSecretAnswers struct{ audit, raw, home, counts bool }

// ownSecretFlags reads onlyProtectedSecretsUnread from every response that
// carries it, and checks that the audit still reports Secrets as missing.
func ownSecretFlags(t *testing.T, env *authTestEnv, query, user string, wantMissing bool) ownSecretAnswers {
	t.Helper()
	get := func(path string) (got struct {
		MissingInputs              []string       `json:"missingInputs"`
		OnlyProtectedSecretsUnread bool           `json:"onlyProtectedSecretsUnread"`
		Audit                      DashboardAudit `json:"audit"`
		ResourceCountsResponse
	}) {
		resp := env.authGet(t, path, user, "")
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: status %d", path, resp.StatusCode)
		}
		if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	full, raw, home, counts := get("/api/audit?"+query), get("/api/audit?raw=true&"+query), get("/api/dashboard?"+query), get("/api/resource-counts?"+query)
	for path, missing := range map[string][]string{"audit": full.MissingInputs, "raw audit": raw.MissingInputs, "dashboard": home.Audit.MissingInputs} {
		if slices.Contains(missing, "secrets") != wantMissing {
			t.Errorf("%s %q: %s missingInputs = %v, want secrets %v", user, query, path, missing, wantMissing)
		}
	}
	if counts.OnlyProtectedSecretsUnread {
		protectedGap := slices.ContainsFunc(counts.Coverage["Secret"].Gaps, func(g resourceapi.Gap) bool { return g.Code == readreason.RadarNamespaceProtected })
		refused := slices.Contains(counts.Forbidden, "Secret") && counts.Reasons["Secret"] == "blocked-in-radar"
		if !protectedGap && !refused {
			t.Errorf("%s %q: the Secret count no longer reports its gap: coverage %+v, forbidden %v, reasons %v", user, query, counts.Coverage["Secret"], counts.Forbidden, counts.Reasons)
		}
	}
	return ownSecretAnswers{full.OnlyProtectedSecretsUnread, raw.OnlyProtectedSecretsUnread, home.Audit.OnlyProtectedSecretsUnread, counts.OnlyProtectedSecretsUnread}
}

func secretsIn(namespaces ...string) []runtime.Object {
	var out []runtime.Object
	for _, ns := range namespaces {
		out = append(out, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "s", Namespace: ns}})
	}
	return out
}

func secretPerms(namespaces []string, grants map[string]bool) *auth.UserPermissions {
	perms := &auth.UserPermissions{AllowedNamespaces: namespaces}
	for ns, allowed := range grants {
		perms.SetCanI("list", "", "secrets", ns, allowed)
	}
	return perms
}

func TestOnlyProtectedSecretsUnread(t *testing.T) {
	all := ownSecretAnswers{true, true, true, true}
	none := ownSecretAnswers{}
	install := func(t *testing.T, cache func() error) *authTestEnv {
		installDashboardCache(t, cache)
		t.Cleanup(k8s.SetTestProtectedNamespace("", "radar"))
		return newAuthTestServer(t)
	}

	t.Run("by caller and selection", func(t *testing.T) {
		env := install(t, func() error {
			return k8s.InitTestResourceCache(fake.NewClientset(append(testNamespaces("alpha", "beta", "radar"), secretsIn("alpha", "radar")...)...))
		})
		env.srv.seedUserPerms("admin", nil, secretPerms(nil, map[string]bool{"": true, "alpha": true, "beta": true}))
		env.srv.seedUserPerms("no-secrets", nil, secretPerms(nil, map[string]bool{"": false, "alpha": false, "beta": false}))
		env.srv.seedUserPerms("alpha-secrets", nil, secretPerms([]string{"alpha", "beta", "radar"}, map[string]bool{"alpha": true, "beta": false}))
		env.srv.seedUserPerms("alpha-only", nil, secretPerms([]string{"alpha", "radar"}, map[string]bool{"alpha": true}))
		for _, tc := range []struct {
			user, query string
			missing     bool
			want        ownSecretAnswers
		}{
			{"admin", "", true, all},
			{"admin", "namespaces=alpha,radar", true, all},
			{"admin", "namespaces=radar", true, all},
			{"admin", "namespaces=alpha", false, none},
			{"no-secrets", "", true, none},
			{"no-secrets", "namespaces=alpha,radar", true, none},
			{"alpha-secrets", "", true, none},
			{"alpha-secrets", "namespaces=alpha,radar", true, all},
			{"alpha-secrets", "namespaces=alpha,beta", true, none},
			{"alpha-only", "", true, all},
			{"alpha-only", "namespaces=alpha,radar", true, all},
			// Same scan as the line above, but beta was asked for and never read.
			{"alpha-only", "namespaces=alpha,beta,radar", true, none},
			{"alpha-only", "namespaces=alpha,radar", true, all},
			{"alpha-only", "namespaces=beta,radar", true, none},
		} {
			if got := ownSecretFlags(t, env, tc.query, tc.user, tc.missing); got != tc.want {
				t.Errorf("%s %q = %+v, want %+v", tc.user, tc.query, got, tc.want)
			}
		}

		for _, tc := range []struct {
			name, user, query string
			namespaces        []string
		}{
			{"access to beta ended before the scan", "alpha-only", "?namespaces=alpha,beta,radar", []string{"alpha", "beta", "radar"}},
			{"Radar is pinned to its own namespace", "admin", "?namespaces=alpha,beta,radar", []string{"radar"}},
			{"with no namespaces named, access to beta ended before the scan", "alpha-only", "", []string{"beta", "radar"}},
		} {
			r := requestWithUser("GET", "/api/audit"+tc.query, &auth.User{Username: tc.user})
			if env.srv.auditResults(r, k8s.GetResourceCache(), tc.namespaces).OnlyProtectedSecretsUnread {
				t.Errorf("%s: only Radar's own namespace is reported unread", tc.name)
			}
		}
		// Nothing is protected from a caller without a signed-in user.
		if got := getDashboardNoAuth(t, "").Audit; got.OnlyProtectedSecretsUnread || slices.Contains(got.MissingInputs, "secrets") {
			t.Errorf("without sign-in: audit = %+v, want every Secret read", got)
		}
	})

	t.Run("without a protected namespace", func(t *testing.T) {
		env := install(t, func() error { return k8s.InitTestResourceCache(fake.NewClientset(testNamespaces("alpha", "radar")...)) })
		t.Cleanup(k8s.SetTestProtectedNamespace("", ""))
		env.srv.seedUserPerms("no-secrets", nil, secretPerms(nil, map[string]bool{"": false, "alpha": false, "radar": false}))
		if got := ownSecretFlags(t, env, "", "no-secrets", true); got != none {
			t.Errorf("= %+v, want %+v", got, none)
		}
	})

	t.Run("a scan from while Secrets loaded keeps its answer once they are in", func(t *testing.T) {
		env := install(t, func() error {
			return k8s.InitTestPromotedSyncingCache(fake.NewClientset(testNamespaces("alpha", "radar")...), 5*time.Second, time.Hour, map[string]time.Duration{"secrets": 2 * time.Second})
		})
		env.srv.seedUserPerms("admin", nil, secretPerms(nil, map[string]bool{"": true, "alpha": true}))
		r := requestWithUser("GET", "/api/audit", &auth.User{Username: "admin"})
		cache := k8s.GetResourceCache()
		countsSay := func() bool {
			resp := env.authGet(t, "/api/resource-counts", "admin", "")
			defer resp.Body.Close()
			var got ResourceCountsResponse
			if err := json.NewDecoder(resp.Body).Decode(&got); err != nil || resp.StatusCode != http.StatusOK {
				t.Fatalf("resource counts: status %d, %v", resp.StatusCode, err)
			}
			return got.OnlyProtectedSecretsUnread
		}
		waitForReadiness(t, k8score.Namespaces, k8score.KindReady)
		during := getCachedResults(cache, nil, env.srv.auditOptions(r))
		countsDuring := countsSay()
		if cache.IsKindReady(k8score.Secrets) {
			t.Fatal("Secrets loaded before the scan")
		}
		waitForReadiness(t, k8score.Secrets, k8score.KindReady)
		after := env.srv.auditResults(r, cache, nil)
		if countsAfter := countsSay(); countsDuring || !countsAfter {
			t.Errorf("resource counts: %v while Secrets loaded, %v after, want false then true", countsDuring, countsAfter)
		}
		if during.OnlyProtectedSecretsUnread || after.OnlyProtectedSecretsUnread || !slices.Contains(after.MissingInputs, "secrets") {
			t.Errorf("during = %v, after = %v, missing %v; want Secrets missing for more than Radar's own namespace", during.OnlyProtectedSecretsUnread, after.OnlyProtectedSecretsUnread, after.MissingInputs)
		}
	})

	t.Run("Secrets of a namespace Radar doesn't list yet", func(t *testing.T) {
		env := install(t, func() error {
			return k8s.InitTestResourceCache(fake.NewClientset(append(testNamespaces("alpha", "radar"), secretsIn("alpha", "new")...)...))
		})
		// Access to "new" is never asked about, so its Secrets are dropped.
		env.srv.seedUserPerms("viewer", nil, secretPerms(nil, map[string]bool{"": false, "alpha": true, "new": true}))
		if got := ownSecretFlags(t, env, "", "viewer", true); got.audit || got.raw || got.home {
			t.Errorf("= %+v, want the audit to keep its warning", got)
		}
	})

	t.Run("Namespaces Radar can't list", func(t *testing.T) {
		env := install(t, func() error {
			return k8s.InitScopedTestResourceCache(fake.NewClientset(secretsIn("alpha", "radar")...), map[string]k8score.ResourceScope{k8score.Secrets: {Enabled: true}})
		})
		env.srv.seedUserPerms("admin", nil, secretPerms(nil, map[string]bool{"": true, "alpha": true}))
		if got := ownSecretFlags(t, env, "", "admin", true); got != none {
			t.Errorf("all namespaces = %+v, want %+v", got, none)
		}
		if got := ownSecretFlags(t, env, "namespaces=alpha,radar", "admin", true); got != all {
			t.Errorf("named namespaces = %+v, want %+v", got, all)
		}
	})

	t.Run("Secrets collected in only some namespaces", func(t *testing.T) {
		for name, objects := range map[string][]runtime.Object{
			"namespaces listed": testNamespaces("alpha", "beta", "radar"), "namespaces unknown": nil,
		} {
			scopes := map[string]k8score.ResourceScope{k8score.Secrets: {Enabled: true, Namespace: "alpha"}}
			if objects != nil {
				scopes[k8score.Namespaces] = k8score.ResourceScope{Enabled: true}
			}
			env := install(t, func() error {
				return k8s.InitScopedTestResourceCacheNamespaces(fake.NewClientset(objects...), scopes, map[string][]string{k8score.Secrets: {"alpha", "radar"}})
			})
			env.srv.seedUserPerms("admin", nil, secretPerms(nil, map[string]bool{"": true, "alpha": true, "beta": true}))
			env.srv.seedUserPerms("limited", nil, secretPerms([]string{"alpha", "beta", "radar"}, map[string]bool{"alpha": true, "beta": true}))
			for _, user := range []string{"admin", "limited"} {
				if got := ownSecretFlags(t, env, "", user, true); got != none {
					t.Errorf("%s: %s, all namespaces = %+v, want %+v", name, user, got, none)
				}
			}
			if got := ownSecretFlags(t, env, "namespaces=alpha,radar", "admin", true); got != all {
				t.Errorf("%s: collected namespaces = %+v, want %+v", name, got, all)
			}
		}
	})
}

func TestReadsAll(t *testing.T) {
	for _, tc := range []struct {
		read, described []string
		want            bool
	}{
		{nil, nil, true},
		{nil, []string{"alpha"}, true},
		{[]string{"alpha", "radar"}, []string{"radar", "alpha"}, true},
		{[]string{"alpha", "radar"}, []string{"alpha", "beta", "radar"}, false},
		{[]string{"alpha", "radar"}, nil, false},
		{[]string{}, []string{"alpha"}, false},
	} {
		if got := readsAll(tc.read, tc.described); got != tc.want {
			t.Errorf("readsAll(%v, %v) = %v, want %v", tc.read, tc.described, got, tc.want)
		}
	}
}
