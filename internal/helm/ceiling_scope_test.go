package helm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/k8s"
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

// An all-namespaces read under the ceiling reports the namespaces it left
// out, so callers like get_changes can say the answer is partial.
func TestListReleasesRecordingAccessReportsCeilingRefusals(t *testing.T) {
	setConstrainedImpersonation(t)
	split := splitSecretListsByCeiling
	t.Cleanup(func() { splitSecretListsByCeiling = split })
	splitSecretListsByCeiling = func(context.Context) (allowed, refused, unchecked []string) {
		return []string{"shop"}, []string{"payments"}, nil
	}
	var mu sync.Mutex
	var listed []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		listed = append(listed, r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"kind":"SecretList","apiVersion":"v1","items":[]}`))
	}))
	t.Cleanup(srv.Close)

	_, read, denied, err := NewStandaloneClient(&rest.Config{Host: srv.URL}).ListReleasesRecordingAccess(k8s.CaptureConnection(t.Context()), nil, &pkgauth.User{Username: "admin"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(read, []string{"shop"}) || !slices.Equal(denied, []string{"payments"}) {
		t.Fatalf("read %v denied %v, want shop read and payments reported", read, denied)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(listed) != 1 || listed[0] != "/api/v1/namespaces/shop/secrets" {
		t.Fatalf("sent %v, want one list in shop and nothing for payments", listed)
	}
}
