package upgrade

import (
	"context"
	"slices"
	"testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
)

type fakeUpgradeAuthorizer struct {
	namespaces        []string
	canList           map[string]bool
	listDecisions     map[string]EvidenceAuthorizationDecision
	nodeProxyDecision *EvidenceAuthorizationDecision
	subresourceCalls  int
	filterCalls       []string
	filtered          []string
	// filterUnchecked makes the per-namespace filter report a check it
	// couldn't answer.
	filterUnchecked bool
}

func (f *fakeUpgradeAuthorizer) Namespaces() []string { return f.namespaces }
func (f *fakeUpgradeAuthorizer) CanList(group, resource, namespace string) EvidenceAuthorizationDecision {
	key := group + "/" + resource + "/" + namespace
	if decision, ok := f.listDecisions[key]; ok {
		return decision
	}
	return EvidenceAuthorizationDecision{Allowed: f.canList[key], Authoritative: true}
}
func (f *fakeUpgradeAuthorizer) CanGetSubresource(group, resource, subresource string) EvidenceAuthorizationDecision {
	f.subresourceCalls++
	if f.nodeProxyDecision != nil {
		return *f.nodeProxyDecision
	}
	return EvidenceAuthorizationDecision{Authoritative: true}
}
func (f *fakeUpgradeAuthorizer) FilterNamespacesByCanList(group, resource string, namespaces []string) ([]string, bool) {
	f.filterCalls = append(f.filterCalls, group+"/"+resource)
	return f.filtered, !f.filterUnchecked
}

func TestResolveHelmNamespacesForAuthorizerDecisions(t *testing.T) {
	ctx := context.Background()

	t.Run("no namespaced access refuses helm collection", func(t *testing.T) {
		authz := &fakeUpgradeAuthorizer{namespaces: []string{}}
		if _, ok := ResolveHelmNamespaces(ctx, authz, []string{}); ok {
			t.Fatal("no-access scope must refuse Helm collection entirely")
		}
	})

	t.Run("scoped ceiling passes through unchanged", func(t *testing.T) {
		authz := &fakeUpgradeAuthorizer{}
		got, ok := ResolveHelmNamespaces(ctx, authz, []string{"team-a"})
		if !ok || !slices.Equal(got, []string{"team-a"}) {
			t.Fatalf("scoped resolution = (%v, %v), want the ceiling unchanged", got, ok)
		}
	})

	t.Run("authenticated cluster-wide without secrets narrows to secret-listable namespaces", func(t *testing.T) {
		authz := &fakeUpgradeAuthorizer{
			canList:  map[string]bool{"/secrets/": false},
			filtered: []string{"team-a"},
		}
		ctxUser := auth.ContextWithUser(ctx, &auth.User{Username: "alice"})
		got, ok := ResolveHelmNamespaces(ctxUser, authz, nil)
		if !ok || !slices.Equal(got, []string{"team-a"}) {
			t.Fatalf("secrets-narrowed resolution = (%v, %v), want [team-a]", got, ok)
		}
		if !slices.Contains(authz.filterCalls, "/secrets") {
			t.Fatalf("filter calls = %v, want a per-namespace secrets filter", authz.filterCalls)
		}
	})

	t.Run("an unanswered secrets check is reported, not passed off as a denial", func(t *testing.T) {
		ctxUser := auth.ContextWithUser(ctx, &auth.User{Username: "alice"})
		for _, filtered := range [][]string{{"team-a"}, nil} {
			authz := &fakeUpgradeAuthorizer{canList: map[string]bool{"/secrets/": false}, filtered: filtered, filterUnchecked: true}
			if _, ok, checked, _ := ResolveHelmNamespacesChecked(ctxUser, authz, nil); !ok || checked {
				t.Fatalf("filtered %v: ok=%v checked=%v, want ok and unchecked", filtered, ok, checked)
			}
		}
		authz := &fakeUpgradeAuthorizer{canList: map[string]bool{"/secrets/": false}, filtered: []string{"team-a"}}
		if _, _, checked, _ := ResolveHelmNamespacesChecked(ctxUser, authz, nil); !checked {
			t.Fatal("every check answered, want checked")
		}

	})

	t.Run("live cluster-wide Helm list reports the filtered namespace", func(t *testing.T) {
		t.Cleanup(k8s.SetTestProtectedNamespace("https://cluster", "radar"))
		prev := k8s.ForceDisableSecretCollection
		t.Cleanup(func() { k8s.ForceDisableSecretCollection = prev })
		ctxUser := auth.ContextWithUser(ctx, &auth.User{Username: "alice"})
		authz := &fakeUpgradeAuthorizer{canList: map[string]bool{"/secrets/": true}}
		for _, off := range []bool{false, true} {
			k8s.ForceDisableSecretCollection = off
			got, ok, checked, unread := ResolveHelmNamespacesChecked(ctxUser, authz, nil)
			if !ok || !checked || got != nil || !slices.Equal(unread, []string{"radar"}) {
				t.Fatalf("collection off=%v: got %v ok=%v checked=%v unread=%v", off, got, ok, checked, unread)
			}
		}
	})

	t.Run("authenticated cluster-wide with secrets stays cluster-wide", func(t *testing.T) {
		authz := &fakeUpgradeAuthorizer{canList: map[string]bool{"/secrets/": true}}
		ctxUser := auth.ContextWithUser(ctx, &auth.User{Username: "alice"})
		got, ok := ResolveHelmNamespaces(ctxUser, authz, nil)
		if !ok || got != nil {
			t.Fatalf("cluster-wide resolution = (%v, %v), want nil (cluster-wide)", got, ok)
		}
		if len(authz.filterCalls) != 0 {
			t.Fatalf("filter calls = %v, want none when cluster-wide secrets access exists", authz.filterCalls)
		}
	})
}

func TestResolveCachedEvidenceNamespaces(t *testing.T) {
	t.Run("cluster-wide grant preserves cluster-wide scope", func(t *testing.T) {
		authz := &fakeUpgradeAuthorizer{canList: map[string]bool{"/configmaps/": true}}
		if got := resolveCachedEvidenceNamespaces(k8s.Current(), authz, "", "configmaps", nil); got != nil {
			t.Fatalf("scope = %v, want nil cluster-wide scope", got)
		}
	})

	t.Run("cluster-wide scan narrows to resource-specific grants", func(t *testing.T) {
		authz := &fakeUpgradeAuthorizer{canList: map[string]bool{"/configmaps/": false}, filtered: []string{"team-a"}}
		if got := resolveCachedEvidenceNamespaces(k8s.Current(), authz, "", "configmaps", nil); !slices.Equal(got, []string{"team-a"}) {
			t.Fatalf("scope = %v, want [team-a]", got)
		}
		if !slices.Contains(authz.filterCalls, "/configmaps") {
			t.Fatalf("filter calls = %v, want configmaps authorization", authz.filterCalls)
		}
	})

	t.Run("no resource grant remains explicitly empty", func(t *testing.T) {
		authz := &fakeUpgradeAuthorizer{canList: map[string]bool{"/persistentvolumeclaims/": false}}
		got := resolveCachedEvidenceNamespaces(k8s.Current(), authz, "", "persistentvolumeclaims", []string{"team-a"})
		if got == nil || len(got) != 0 {
			t.Fatalf("scope = %#v, want explicit empty scope", got)
		}
	})
}

// Constrained mode never grants nodes/proxy, so Radar asks for no kubelet
// evidence and reports it as not collected; legacy mode asks as before.
func TestNodeRuntimeAccess(t *testing.T) {
	allowed := EvidenceAuthorizationDecision{Allowed: true, Authoritative: true}
	denied := EvidenceAuthorizationDecision{Authoritative: true}

	authz := &fakeUpgradeAuthorizer{nodeProxyDecision: &allowed}
	if collect, forbidden, constrained := nodeRuntimeAccess(authz, false, true, true); collect || !forbidden || !constrained || authz.subresourceCalls != 0 {
		t.Fatalf("constrained = (%v, %v, %v), %d checks; want no request, reported as constrained", collect, forbidden, constrained, authz.subresourceCalls)
	}
	if collect, forbidden, constrained := nodeRuntimeAccess(authz, false, false, true); collect || forbidden || constrained {
		t.Fatalf("constrained without Node access = (%v, %v, %v), want nothing to report", collect, forbidden, constrained)
	}

	for _, tc := range []struct {
		decision                EvidenceAuthorizationDecision
		wantCollect, wantDenied bool
	}{{allowed, true, false}, {denied, false, true}} {
		authz := &fakeUpgradeAuthorizer{nodeProxyDecision: &tc.decision}
		collect, forbidden, constrained := nodeRuntimeAccess(authz, false, true, false)
		if collect != tc.wantCollect || forbidden != tc.wantDenied || constrained || authz.subresourceCalls != 1 {
			t.Fatalf("legacy %+v = (%v, %v, %v), %d checks", tc.decision, collect, forbidden, constrained, authz.subresourceCalls)
		}
	}
	if collect, forbidden, _ := nodeRuntimeAccess(&fakeUpgradeAuthorizer{}, true, true, false); collect || forbidden {
		t.Fatal("no access must request and report nothing")
	}
}
