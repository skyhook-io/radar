package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/helm"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/readreason"
)

// useHelmStoragePerNamespace points Radar's Helm client at an API server that
// answers Helm's release Secret lists with an empty list in readable
// namespaces and a 403 everywhere else.
func useHelmStoragePerNamespace(t *testing.T, readable ...string) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/version":
			_, _ = io.WriteString(w, `{"major":"1","minor":"30","gitVersion":"v1.30.0"}`)
		case r.URL.Path == "/api":
			_, _ = io.WriteString(w, `{"kind":"APIVersions","versions":["v1"]}`)
		case r.URL.Path == "/apis":
			_, _ = io.WriteString(w, `{"kind":"APIGroupList","apiVersion":"v1","groups":[]}`)
		case strings.HasSuffix(r.URL.Path, "/secrets") && strings.Contains(r.URL.RawQuery, "owner"):
			if r.URL.Path == "/api/v1/secrets" && r.URL.Query().Get("fieldSelector") == "metadata.namespace!=radar" {
				_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"SecretList","items":[]}`)
				return
			}
			for _, ns := range readable {
				if strings.Contains(r.URL.Path, "/namespaces/"+ns+"/") {
					_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"SecretList","items":[]}`)
					return
				}
			}
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	config := &rest.Config{Host: server.URL}
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	previousClient := k8s.SetTestClient(client)
	if err := k8s.InitTestDynamicResourceCache(dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	discovered := make(chan struct{})
	dc := k8s.GetDynamicResourceCache()
	dc.OnCRDDiscoveryComplete(func() { close(discovered) })
	dc.DiscoverAllCRDs()
	select {
	case <-discovered:
	case <-time.After(5 * time.Second):
		t.Fatal("empty CRD discovery did not complete")
	}
	helm.ResetTestClient()
	previousConfig := k8s.SetTestConfig(config)
	t.Cleanup(func() { k8s.SetTestConfig(previousConfig) })
	helm.Initialize(nil)
	t.Cleanup(func() {
		helm.ResetTestClient()
		k8s.SetTestClient(previousClient)
	})
}

// Someone who can read Helm's storage in team-a but not team-b sees team-b's
// releases in the Helm view, built from their objects. Issues must say it
// didn't check team-b instead of reading as nothing wrong, whether the read
// named both namespaces or Radar narrowed "all namespaces" to team-a.
func TestIssuesSayWhichNamespacesHelmWasNotCheckedIn(t *testing.T) {
	useTestResourceCache(t, fake.NewClientset(testNamespaces("team-a", "team-b")...))
	useHelmStoragePerNamespace(t, "team-a")
	env := newAuthTestServer(t)

	perms := &auth.UserPermissions{AllowedNamespaces: nil}
	perms.SetCanI("list", "", "secrets", "", false)
	perms.SetCanI("list", "", "secrets", "team-a", true)
	perms.SetCanI("list", "", "secrets", "team-b", false)
	env.srv.seedUserPerms("mixed", nil, perms)
	k8s.PermissionCacheFor(k8s.CaptureConnection(t.Context()), env.srv.permCache).Set("mixed", nil, perms)

	want := []map[string]any{{"source": "helm", "reason": "caller_access_denied", "namespaces": []any{"team-b"}}}
	for _, path := range []string{"/api/issues", "/api/issues?namespaces=team-a,team-b"} {
		t.Run(path, func(t *testing.T) {
			resp := env.authGet(t, path, "mixed", "")
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status %d", resp.StatusCode)
			}
			var body struct {
				Unchecked []map[string]any `json:"unchecked_sources"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			var helmEntries []map[string]any
			for _, entry := range body.Unchecked {
				if entry["source"] == "helm" {
					helmEntries = append(helmEntries, entry)
				}
			}
			if !reflect.DeepEqual(helmEntries, want) {
				t.Fatalf("helm unchecked = %v, want %v", helmEntries, want)
			}
		})
	}
}

// The Helm list for a caller who can read Helm's records in team-a only:
// team-b is named as unread rather than left out without a word.
func TestHelmInventoryNamesNamespacesItCouldNotRead(t *testing.T) {
	useTestResourceCache(t, fake.NewClientset(testNamespaces("team-a", "team-b")...))
	useHelmStoragePerNamespace(t, "team-a")
	env := newAuthTestServer(t)

	perms := &auth.UserPermissions{AllowedNamespaces: nil}
	perms.SetCanI("list", "", "secrets", "", false)
	perms.SetCanI("list", "", "secrets", "team-a", true)
	perms.SetCanI("list", "", "secrets", "team-b", false)
	env.srv.seedUserPerms("mixed", nil, perms)
	k8s.PermissionCacheFor(k8s.CaptureConnection(t.Context()), env.srv.permCache).Set("mixed", nil, perms)

	for _, path := range []string{"/api/helm/inventory", "/api/helm/inventory?namespaces=team-a,team-b"} {
		t.Run(path, func(t *testing.T) {
			resp := env.authGet(t, path, "mixed", "")
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				body, _ := io.ReadAll(resp.Body)
				t.Fatalf("status %d: %s", resp.StatusCode, body)
			}
			var inventory helm.ReleaseInventory
			if err := json.NewDecoder(resp.Body).Decode(&inventory); err != nil {
				t.Fatal(err)
			}
			if inventory.StorageReadNowhere {
				t.Fatalf("team-a was read, but storageReadNowhere is set: %+v", inventory)
			}
			if inventory.StorageDenied == nil || inventory.StorageDenied.Count != 1 || !reflect.DeepEqual(inventory.StorageDenied.Names, []string{"team-b"}) {
				t.Fatalf("storageDenied = %+v, want team-b", inventory.StorageDenied)
			}
		})
	}
}

// When no namespace's Secrets check is answered, the read falls back to one
// cluster-wide list, which the caller may be refused even though a namespace
// would allow it. Neither the Helm list nor Issues may report that refusal as the
// caller's access.
func TestHelmUnansweredChecksAreNotReportedAsDenials(t *testing.T) {
	useTestResourceCache(t, fake.NewClientset(testNamespaces("team-a", "team-b")...))
	useHelmStoragePerNamespace(t, "team-a")
	env := newAuthTestServer(t)

	// Only the cluster-wide answer is known; the per-namespace checks reach
	// the test API server, which has no SubjectAccessReview route.
	perms := &auth.UserPermissions{AllowedNamespaces: nil}
	perms.SetCanI("list", "", "secrets", "", false)
	env.srv.seedUserPerms("unanswered", nil, perms)
	k8s.PermissionCacheFor(k8s.CaptureConnection(t.Context()), env.srv.permCache).Set("unanswered", nil, perms)

	resp := env.authGet(t, "/api/helm/inventory", "unanswered", "")
	var failure struct {
		ErrorCode string `json:"error_code"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&failure); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || failure.ErrorCode != string(readreason.UserPermissionCheckFailed) {
		t.Fatalf("inventory = %d %q, want 503 %s: a retryable error, not a denial", resp.StatusCode, failure.ErrorCode, readreason.UserPermissionCheckFailed)
	}

	resp = env.authGet(t, "/api/issues", "unanswered", "")
	var body struct {
		Unchecked []map[string]any `json:"unchecked_sources"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	var helmEntries []map[string]any
	for _, entry := range body.Unchecked {
		if entry["source"] == "helm" {
			helmEntries = append(helmEntries, entry)
		}
	}
	if len(helmEntries) != 1 || helmEntries[0]["reason"] != "read_failed" {
		t.Fatalf("helm unchecked = %v, want one read_failed entry", helmEntries)
	}
}

func TestHelmProtectedNamespaceCoverage(t *testing.T) {
	useTestResourceCache(t, fake.NewClientset(testNamespaces("team-a", "radar")...))
	useHelmStoragePerNamespace(t, "team-a")
	t.Cleanup(k8s.SetTestProtectedNamespace(k8s.GetConfig().Host, "radar"))
	env := newAuthTestServer(t)
	perms := &auth.UserPermissions{}
	perms.SetCanI("list", "", "secrets", "", true)
	env.srv.seedUserPerms("reader", nil, perms)
	k8s.PermissionCacheFor(k8s.CaptureConnection(t.Context()), env.srv.permCache).Set("reader", nil, perms)

	get := func(path string, out any) {
		t.Helper()
		resp := env.authGet(t, path, "reader", "")
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("%s: %d %s", path, resp.StatusCode, body)
		}
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
	resp := env.authGet(t, "/api/helm/releases?namespace=radar", "reader", "")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || !k8s.IsBlockedRefusal(string(body)) {
		t.Fatalf("protected release list: %d %s", resp.StatusCode, body)
	}
	var inventory helm.ReleaseInventory
	get("/api/helm/inventory", &inventory)
	if inventory.StorageReadNowhere || inventory.StorageDenied == nil || !reflect.DeepEqual(inventory.StorageDenied.Names, []string{"radar"}) || inventory.ObjectCoverage == nil {
		t.Fatalf("inventory = %+v", inventory)
	}
	if inventory.StorageProtectedNamespace != "radar" || !strings.Contains(inventory.Summary(), "Radar protects its own namespace") || strings.Contains(inventory.Summary(), "need get and list") {
		t.Fatalf("misleading access guidance: %s", inventory.Summary())
	}
	ctx := k8s.CaptureConnection(auth.ContextWithUser(t.Context(), &auth.User{Username: "reader"}))
	_, unavailable, _, _, err := helm.GetClient(ctx).ListManifestResourcesAcrossNamespaces(ctx, nil, auth.UserFromContext(ctx))
	if err != nil || !reflect.DeepEqual(unavailable, []string{"radar"}) {
		t.Fatalf("upgrade manifests unavailable=%v, err=%v", unavailable, err)
	}
	var issues struct {
		Unchecked []struct {
			Reason     string   `json:"reason"`
			Source     string   `json:"source"`
			Namespaces []string `json:"namespaces"`
		} `json:"unchecked_sources"`
	}
	get("/api/issues", &issues)
	for _, entry := range issues.Unchecked {
		if entry.Source == "helm" && entry.Reason == "radar_namespace_protected" && reflect.DeepEqual(entry.Namespaces, []string{"radar"}) {
			return
		}
	}
	t.Fatalf("missing Helm coverage gap: %+v", issues.Unchecked)
}
