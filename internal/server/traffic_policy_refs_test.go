package server

import (
	"context"
	"net/http"
	"testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/traffic"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
)

// A policy's name is a read of that policy: the plugin's attribution of a
// flow is delivered only for kinds the caller may list, and a cluster-wide
// policy needs the cluster-scoped grant.
func TestRedactPolicyRefsPerCaller(t *testing.T) {
	env := newAuthTestServer(t)
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"shop"}}
	perms.SetCanI("list", "networking.k8s.io", "networkpolicies", "shop", true)
	perms.SetCanI("list", "cilium.io", "ciliumnetworkpolicies", "shop", false)
	perms.SetCanI("list", "cilium.io", "ciliumclusterwidenetworkpolicies", "", false)
	env.srv.seedUserPerms("reader", nil, perms)

	req, _ := http.NewRequest("GET", "/", nil)
	user := &auth.User{Username: "reader"}
	req = req.WithContext(pkgauth.ContextWithUser(context.Background(), user))

	pv := &traffic.PolicyVerdict{
		DeniedBy: []traffic.PolicyRef{
			{Kind: "NetworkPolicy", Namespace: "shop", Name: "deny-all"},
			{Kind: "CiliumNetworkPolicy", Namespace: "shop", Name: "l7"},
			{Kind: "CiliumClusterwideNetworkPolicy", Name: "segmentation"},
			{Kind: "SomeFuturePolicy", Namespace: "shop", Name: "x"},
		},
		AllowedBy: []traffic.PolicyRef{
			{Kind: "NetworkPolicy", Namespace: "shop", Name: "allow-web"},
			{Kind: "CiliumNetworkPolicy", Namespace: "shop", Name: "allow-l7"},
		},
	}
	got := env.srv.redactPolicyRefs(req, pv)
	if len(got.DeniedBy) != 1 || got.DeniedBy[0].Name != "deny-all" {
		t.Fatalf("DeniedBy = %+v", got.DeniedBy)
	}
	if len(got.AllowedBy) != 1 || got.AllowedBy[0].Name != "allow-web" {
		t.Fatalf("AllowedBy = %+v", got.AllowedBy)
	}
	if got.Withheld != 3 {
		t.Fatalf("Withheld = %d, want 3 (denies only; an unreadable allow is dropped uncounted)", got.Withheld)
	}
	if env.srv.redactPolicyRefs(req, nil) != nil {
		t.Fatal("nil verdict must stay nil")
	}
}

// Calico's NetworkPolicy shares its kind with Kubernetes'. The group decides
// which one a caller must be able to read, and Calico's two API groups name
// the same object, so either grant is enough.
func TestRedactPolicyRefsCalicoAndKubernetesNetworkPolicy(t *testing.T) {
	calicoRef := traffic.PolicyRef{Group: traffic.PolicyGroupCalico, Kind: "NetworkPolicy", Namespace: "shop", Name: "lock-web"}
	k8sRef := traffic.PolicyRef{Kind: "NetworkPolicy", Namespace: "shop", Name: "deny-all"}
	tests := []struct {
		name  string
		grant string // the one API group the caller may list networkpolicies in
		want  traffic.PolicyRef
	}{
		{name: "Kubernetes only", grant: "networking.k8s.io", want: k8sRef},
		{name: "Calico API server", grant: "projectcalico.org", want: calicoRef},
		{name: "Calico CRDs", grant: "crd.projectcalico.org", want: calicoRef},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := newAuthTestServer(t)
			perms := &auth.UserPermissions{AllowedNamespaces: []string{"shop"}}
			for _, g := range []string{"networking.k8s.io", "projectcalico.org", "crd.projectcalico.org"} {
				perms.SetCanI("list", g, "networkpolicies", "shop", g == tt.grant)
			}
			username := "reader" + string(rune('a'+i))
			env.srv.seedUserPerms(username, nil, perms)
			req, _ := http.NewRequest("GET", "/", nil)
			req = req.WithContext(pkgauth.ContextWithUser(context.Background(), &auth.User{Username: username}))

			got := env.srv.redactPolicyRefs(req, &traffic.PolicyVerdict{DeniedBy: []traffic.PolicyRef{calicoRef, k8sRef}})
			if len(got.DeniedBy) != 1 || got.DeniedBy[0] != tt.want || got.Withheld != 1 {
				t.Fatalf("redacted = %+v, want only %+v and one withheld", got, tt.want)
			}
		})
	}
}
