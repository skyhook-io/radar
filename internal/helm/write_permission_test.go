package helm

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
)

func TestCheckWritePermissionOperatorDisabled(t *testing.T) {
	previous := k8s.ForceDisableHelmWrite
	k8s.ForceDisableHelmWrite = true
	t.Cleanup(func() { k8s.ForceDisableHelmWrite = previous })
	for _, user := range []*pkgauth.User{nil, {Username: "alice"}} {
		for _, namespace := range []string{"", "team-a"} {
			ctx := pkgauth.ContextWithUser(context.Background(), user)
			status, err := CheckWritePermission(ctx, namespace)
			if user != nil && namespace == "" {
				if status != 0 || err != nil {
					t.Fatalf("authenticated cache refresh refused: %d %v", status, err)
				}
				continue
			}
			if status != http.StatusForbidden || err == nil || !strings.Contains(err.Error(), "--disable-helm-write") {
				t.Fatalf("user=%v namespace=%q: want operator-disabled refusal, got %d %v", user, namespace, status, err)
			}
		}
	}
}

func TestCheckWritePermissionNoClientFailsClosed(t *testing.T) {
	previous := k8s.SetTestClient(nil)
	t.Cleanup(func() { k8s.SetTestClient(previous) })
	for _, namespace := range []string{"", "team-a"} {
		status, err := CheckWritePermission(t.Context(), namespace)
		if status != http.StatusServiceUnavailable || err == nil {
			t.Fatalf("namespace=%q: want unavailable preflight, got %d %v", namespace, status, err)
		}
	}
}

// Without a signed-in person Helm would write as Radar, and Helm stores each
// release as a Secret that --secret-access=none keeps Radar from touching.
// A signed-in person's write is still decided by their own RBAC.
func TestCheckWritePermissionSecretCollectionDisabled(t *testing.T) {
	previous := k8s.ForceDisableSecretCollection
	k8s.ForceDisableSecretCollection = true
	t.Cleanup(func() { k8s.ForceDisableSecretCollection = previous })
	for _, namespace := range []string{"", "team-a"} {
		status, err := CheckWritePermission(t.Context(), namespace)
		if status != http.StatusForbidden || err == nil || !strings.Contains(err.Error(), k8s.SecretCollectionDisabledMessage) {
			t.Fatalf("namespace=%q: want Secret collection refusal, got %d %v", namespace, status, err)
		}
	}
	ctx := pkgauth.ContextWithUser(t.Context(), &pkgauth.User{Username: "alice"})
	if _, err := CheckWritePermission(ctx, "team-a"); err != nil && strings.Contains(err.Error(), k8s.SecretCollectionDisabledMessage) {
		t.Fatalf("signed-in write refused by Radar's own Secret policy: %v", err)
	}
}
