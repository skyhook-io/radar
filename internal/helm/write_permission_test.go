package helm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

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

// A Helm write into a blocked namespace names the block, not the person's
// RBAC, which may well allow it. Nothing is asked of Kubernetes first.
func TestCheckWritePermissionBlockedNamespace(t *testing.T) {
	t.Cleanup(k8s.SetTestBlockedNamespaces("https://10.96.0.1:443", "radar", k8s.BlockedNamespacesConfig{Enabled: true, ExemptGroups: []string{"radar:owner"}}))
	for name, user := range map[string]*pkgauth.User{
		"member":            {Username: "alice", Groups: []string{"radar:member"}},
		"user-token member": {Username: "alice", Groups: []string{"system:authenticated"}, Token: "t", HubGroups: []string{"radar:member"}},
		// The Kubernetes groups don't name the owner group; HubGroups decide.
		"user-token, owner group only in Kubernetes groups": {Username: "alice", Groups: []string{"radar:owner"}, Token: "t", HubGroups: []string{"radar:member"}},
	} {
		status, err := CheckWritePermission(pkgauth.ContextWithUser(context.Background(), user), "radar")
		if status != http.StatusForbidden || err == nil || !k8s.IsBlockedRefusal(err.Error()) || strings.Contains(err.Error(), "RBAC") {
			t.Fatalf("%s: got %d %v, want 403 with the blocked-namespace message", name, status, err)
		}
	}
}

// In user-token mode the radar:* groups live in HubGroups, apart from the
// Kubernetes groups. An owner whose Kubernetes RBAC allows Helm keeps Helm
// writes in a blocked namespace.
func TestCheckWritePermissionBlockedNamespaceUserTokenOwner(t *testing.T) {
	apiserver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var review map[string]any
		_ = json.NewDecoder(r.Body).Decode(&review)
		review["status"] = map[string]any{"allowed": true}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(review)
	}))
	t.Cleanup(apiserver.Close)
	client, err := kubernetes.NewForConfig(&rest.Config{Host: apiserver.URL, QPS: -1, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
	if err != nil {
		t.Fatal(err)
	}
	prevClient := k8s.SetTestClient(client)
	t.Cleanup(func() { k8s.SetTestClient(prevClient) })
	t.Cleanup(k8s.SetTestBlockedNamespaces("", "", k8s.BlockedNamespacesConfig{Enabled: true, Namespaces: []string{"radar"}, ExemptGroups: []string{"radar:owner"}}))

	owner := &pkgauth.User{Username: "alice", Groups: []string{"system:authenticated"}, Token: "t", HubGroups: []string{"radar:owner"}}
	if status, err := CheckWritePermission(pkgauth.ContextWithUser(context.Background(), owner), "radar"); status != 0 || err != nil {
		t.Fatalf("user-token owner: got %d %v, want allowed", status, err)
	}
}
