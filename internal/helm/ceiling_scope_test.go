package helm

import (
	"context"
	"slices"
	"testing"

	pkgauth "github.com/skyhook-io/radar/pkg/auth"
)

func TestCeilingStorageScope(t *testing.T) {
	split := splitSecretListsByCeiling
	t.Cleanup(func() { splitSecretListsByCeiling = split })
	splitSecretListsByCeiling = func(context.Context) (allowed, refused, unchecked []string) {
		return []string{"staging", "payments"}, []string{"argocd", "shop"}, []string{"flaky"}
	}
	admin := &pkgauth.User{Username: "admin"}
	ctx := context.Background()

	if scope, refused := ceilingStorageScope(ctx, nil, admin); scope != nil || refused != nil {
		t.Fatalf("legacy mode: scope %v refused %v, want one cluster-wide read", scope, refused)
	}

	setConstrainedImpersonation(t)
	scope, refused := ceilingStorageScope(ctx, nil, admin)
	if !slices.Equal(scope, []string{"flaky", "payments", "staging"}) || !slices.Equal(refused, []string{"argocd", "shop"}) {
		t.Fatalf("all namespaces: scope %v refused %v", scope, refused)
	}
	if scope, refused := ceilingStorageScope(ctx, []string{"shop"}, admin); !slices.Equal(scope, []string{"shop"}) || refused != nil {
		t.Fatalf("picked namespaces: scope %v refused %v, want them unchanged", scope, refused)
	}
	if scope, refused := ceilingStorageScope(ctx, nil, nil); scope != nil || refused != nil {
		t.Fatalf("no user: scope %v refused %v, want Radar's own read unchanged", scope, refused)
	}

	splitSecretListsByCeiling = func(context.Context) (allowed, refused, unchecked []string) {
		return []string{}, []string{"argocd", "shop"}, []string{}
	}
	if scope, refused := ceilingStorageScope(ctx, nil, admin); scope != nil || refused != nil {
		t.Fatalf("nothing allowed: scope %v refused %v, want the cluster-wide read so its refusal names the ceiling", scope, refused)
	}
}
