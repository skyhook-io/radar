package k8s

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime/schema"

	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/k8score"
)

func setSecretCollectionDisabled(t *testing.T, disabled bool) {
	t.Helper()
	prev := ForceDisableSecretCollection
	ForceDisableSecretCollection = disabled
	t.Cleanup(func() { ForceDisableSecretCollection = prev })
}

func setManualSecretAccess(t *testing.T, manual bool) {
	t.Helper()
	prev := ManualSecretAccess
	ManualSecretAccess = manual
	t.Cleanup(func() { ManualSecretAccess = prev })
}

func TestParseSecretAccess(t *testing.T) {
	for _, v := range []string{"auto", "manual", "none"} {
		got, err := ParseSecretAccess(v)
		if err != nil || string(got) != v {
			t.Errorf("ParseSecretAccess(%q) = %q, %v", v, got, err)
		}
	}
	for _, v := range []string{"", "None", "off", "false", "read"} {
		if _, err := ParseSecretAccess(v); err == nil || !strings.Contains(err.Error(), "must be auto, manual or none") {
			t.Errorf("ParseSecretAccess(%q) = %v, want an error naming the valid values", v, err)
		}
	}
}

// Secret collection off: the startup probe never lists Secrets, and Secrets
// are left out of the scope map, so no informer starts and reads report the
// kind as not collected rather than Radar being forbidden.
func TestProbeResourceAccessSkipsSecretsWhenCollectionDisabled(t *testing.T) {
	setSecretCollectionDisabled(t, true)
	var listedSecrets bool
	dyn := fakeDyn(t, func(gvr schema.GroupVersionResource, _ string) bool {
		if gvr.Resource == "secrets" {
			listedSecrets = true
		}
		return true
	})
	result, _ := probeResourceAccess(context.Background(), dyn, []string{"default"}, false)
	if listedSecrets {
		t.Fatal("the probe listed Secrets with collection disabled")
	}
	if _, ok := result.Scopes[k8score.Secrets]; ok {
		t.Fatalf("Secrets scope = %+v, want no entry", result.Scopes[k8score.Secrets])
	}
	if result.Perms.Secrets {
		t.Fatal("resources.secrets reported readable with collection disabled")
	}
	if !result.Perms.Pods || !result.Perms.ConfigMaps {
		t.Fatal("other kinds must still be probed")
	}
}

// Under manual an admin can grant Secrets in any namespace: every namespace
// is probed, past the scope-candidate cap, and Radar collects exactly where a
// list succeeds.
func TestManualSecretProbeFindsGrantsPastTheCandidateCap(t *testing.T) {
	setSecretCollectionDisabled(t, false)
	setManualSecretAccess(t, true)
	if MaxScopeCandidates >= 60 {
		t.Fatalf("MaxScopeCandidates = %d; the test needs the cap below 60", MaxScopeCandidates)
	}
	namespaces := make([]string, 60)
	for i := range namespaces {
		namespaces[i] = fmt.Sprintf("ns-%02d", i+1)
	}
	dyn := fakeDyn(t, func(gvr schema.GroupVersionResource, namespace string) bool {
		if gvr.Resource == "secrets" {
			return namespace == "ns-03" || namespace == "ns-57"
		}
		return true
	})
	// The general probe leaves Secrets to the manual probe.
	result, _ := probeResourceAccess(context.Background(), dyn, namespaces[:MaxScopeCandidates], false)
	if _, ok := result.Scopes[k8score.Secrets]; ok {
		t.Fatalf("the general probe recorded Secrets under manual: %+v", result.Scopes[k8score.Secrets])
	}
	scan := probeSecretNamespaces(context.Background(), dyn, namespaces, false)
	if scan.hadErrors {
		t.Fatal("the manual probe reported errors")
	}
	applyManualSecretScan(result, scan)
	scope := result.Scopes[k8score.Secrets]
	if !scope.Enabled || scope.Namespace != "ns-03" || !slices.Equal(result.ScopeNamespaces[k8score.Secrets], []string{"ns-03", "ns-57"}) {
		t.Fatalf("Secrets scope = %+v namespaces %v, want ns-03 and ns-57", scope, result.ScopeNamespaces[k8score.Secrets])
	}
	if denied := result.DeniedNamespaces[k8score.Secrets]; len(denied) != 58 || slices.Contains(denied, "ns-57") {
		t.Fatalf("denied = %d namespaces %v, want the other 58", len(denied), denied)
	}
	if !result.Perms.Secrets || !result.NamespaceScoped {
		t.Fatalf("perms.secrets=%v namespaceScoped=%v, want both true", result.Perms.Secrets, result.NamespaceScoped)
	}

	// Cluster-wide access needs no namespace probes.
	all := fakeDyn(t, func(schema.GroupVersionResource, string) bool { return true })
	result, _ = probeResourceAccess(context.Background(), all, nil, false)
	applyManualSecretScan(result, probeSecretNamespaces(context.Background(), all, namespaces, false))
	if scope := result.Scopes[k8score.Secrets]; !scope.Enabled || scope.Namespace != "" {
		t.Fatalf("Secrets scope with cluster-wide access = %+v, want cluster-wide", scope)
	}
}

func TestCapabilitiesReportSecretCollection(t *testing.T) {
	for _, tc := range []struct {
		disabled    bool
		manual      bool
		user        string
		wantSecrets bool
		wantField   string
	}{
		{disabled: false, user: "alice", wantSecrets: true, wantField: `"secretCollection":"enabled"`},
		// With collection off a person reads Secrets live, so their own RBAC
		// decides; Radar's background identities never read live.
		{disabled: true, user: "bob", wantSecrets: true, wantField: `"secretCollection":"disabled-by-policy"`},
		{disabled: true, user: "refused", wantSecrets: false, wantField: `"secretCollection":"disabled-by-policy"`},
		{disabled: true, user: "radar:system:alerts", wantSecrets: false, wantField: `"secretCollection":"disabled-by-policy"`},
		{manual: true, user: "carol", wantSecrets: true, wantField: `"secretCollection":"manual"`},
	} {
		t.Run(tc.user, func(t *testing.T) {
			setSecretCollectionDisabled(t, tc.disabled)
			setManualSecretAccess(t, tc.manual)
			refused := "refused"
			useSARServer(t).refuseSecrets.Store(&refused)
			caps, err := CheckCapabilitiesForUser(t.Context(), &pkgauth.User{Username: tc.user})
			if err != nil {
				t.Fatal(err)
			}
			if caps.Secrets != tc.wantSecrets || caps.SecretsUpdate != tc.wantSecrets {
				t.Fatalf("secrets=%v secretsUpdate=%v, want %v", caps.Secrets, caps.SecretsUpdate, tc.wantSecrets)
			}
			if !caps.Logs {
				t.Fatal("other capabilities must be unaffected")
			}
			raw, err := json.Marshal(caps)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(raw), tc.wantField) {
				t.Fatalf("capabilities JSON %s lacks %s", raw, tc.wantField)
			}
		})
	}
}

func TestOwnSecretReadBlocked(t *testing.T) {
	system := &pkgauth.User{Username: "radar:system:alerts", Groups: []string{"radar:system"}}
	ai := &pkgauth.User{Username: "radar:ai:org-1", Groups: []string{"radar:ai:reader"}}
	person := &pkgauth.User{Username: "alice", Groups: []string{"devs"}}

	setSecretCollectionDisabled(t, false)
	for _, manual := range []bool{false, true} {
		setManualSecretAccess(t, manual)
		for _, u := range []*pkgauth.User{nil, system, ai, person} {
			if OwnSecretReadBlocked(u) {
				t.Fatalf("blocked %+v with collection enabled (manual=%v)", u, manual)
			}
		}
	}
	setManualSecretAccess(t, false)
	setSecretCollectionDisabled(t, true)
	for _, u := range []*pkgauth.User{nil, system, ai} {
		if !OwnSecretReadBlocked(u) {
			t.Fatalf("Radar's own identity %+v may still read Secrets", u)
		}
	}
	if OwnSecretReadBlocked(person) {
		t.Fatal("a person's own read was blocked")
	}
}
