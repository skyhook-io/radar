package helm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"helm.sh/helm/v3/pkg/release"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func countingHelmStorage(t *testing.T, secrets ...corev1.Secret) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var lists atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/version":
			_, _ = io.WriteString(w, `{"major":"1","minor":"30","gitVersion":"v1.30.0"}`)
		case r.URL.Path == "/api":
			_, _ = io.WriteString(w, `{"kind":"APIVersions","versions":["v1"]}`)
		case r.URL.Path == "/apis":
			_, _ = io.WriteString(w, `{"kind":"APIGroupList","apiVersion":"v1","groups":[]}`)
		case strings.HasSuffix(r.URL.Path, "/secrets"):
			lists.Add(1)
			_ = json.NewEncoder(w).Encode(corev1.SecretList{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "SecretList"}, Items: secrets})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server, &lists
}

// A client bound to an explicit rest.Config must read release storage on
// that cluster, even when Radar's own client points somewhere else.
func TestStandaloneClientReadsReleaseStorageOnItsOwnCluster(t *testing.T) {
	radarCluster, radarLists := countingHelmStorage(t)
	ownCluster, ownLists := countingHelmStorage(t)
	radarClient, err := kubernetes.NewForConfig(&rest.Config{Host: radarCluster.URL})
	if err != nil {
		t.Fatal(err)
	}
	previous := k8s.SetTestClient(radarClient)
	t.Cleanup(func() { k8s.SetTestClient(previous) })

	c := NewStandaloneClient(&rest.Config{Host: ownCluster.URL})
	ctx := context.Background()
	if _, err := c.BatchCheckUpgrades(ctx, "shop"); err != nil {
		t.Fatalf("BatchCheckUpgrades: %v", err)
	}
	if _, err := c.ListReleasesAcrossNamespaces(ctx, []string{"shop"}, nil, nil); err != nil {
		t.Fatalf("ListReleasesAcrossNamespaces: %v", err)
	}
	if _, err := c.ListReleases(ctx, "shop", nil); err != nil {
		t.Fatalf("ListReleases: %v", err)
	}
	if radarLists.Load() != 0 || ownLists.Load() != 3 {
		t.Fatalf("release storage lists: Radar's cluster %d, the client's own %d; want 0 and 3", radarLists.Load(), ownLists.Load())
	}
}

// One namespace Radar protects must not cost the others their upgrade hints, or
// put a failure banner on the Helm page for everyone who can see it.
func TestBatchUpgradeCheckSkipsRadarsProtectedNamespace(t *testing.T) {
	rel := helmTestRelease("api", "shop", 1, release.StatusDeployed, "Install complete")
	cluster, lists := countingHelmStorage(t, *helmReleaseSecret(t, "shop", rel, true))
	t.Cleanup(k8s.SetTestProtectedNamespace(cluster.URL, "radar"))
	c := NewStandaloneClient(&rest.Config{Host: cluster.URL})
	user := &pkgauth.User{Username: "dev"}
	if _, err := c.BatchCheckUpgradesAsUser(t.Context(), "radar", user); err == nil || !k8s.IsBlockedRefusal(err.Error()) {
		t.Fatalf("reading the protected namespace: %v, want Radar's refusal", err)
	}
	info, err := c.BatchCheckUpgradesAcrossNamespaces(t.Context(), []string{"radar", "shop"}, user)
	if err != nil {
		t.Fatal(err)
	}
	if info.Releases["shop/api"] == nil {
		t.Fatalf("releases = %v, want shop/api", info.Releases)
	}
	if got := lists.Load(); got != 1 {
		t.Fatalf("release storage lists = %d, want 1 (shop only)", got)
	}
}

// Rejected credentials say nothing about the caller's access, so they are a
// failure and not a namespace to skip.
func TestBatchUpgradeCheckReportsRejectedCredentials(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(server.Close)
	c := NewStandaloneClient(&rest.Config{Host: server.URL})
	if _, err := c.BatchCheckUpgradesAcrossNamespaces(t.Context(), []string{"shop"}, &pkgauth.User{Username: "dev"}); err == nil {
		t.Fatal("rejected credentials were skipped")
	}
}

func TestCloudInstallClientKeepsExplicitConfig(t *testing.T) {
	cloud, cloudLists := countingHelmStorage(t)
	other, otherLists := countingHelmStorage(t)
	t.Cleanup(k8s.SnapshotTestConnection())
	k8s.SetTestConfig(&rest.Config{Host: other.URL})
	ctx := k8s.CaptureConnection(t.Context())
	ResetTestClient()
	t.Cleanup(ResetTestClient)
	if err := InitializeWithRESTConfig(&rest.Config{Host: cloud.URL}); err != nil {
		t.Fatal(err)
	}
	client := GetClient(ctx)
	if _, err := client.ListReleases(ctx, "shop", nil); err != nil {
		t.Fatal(err)
	}
	action, err := client.actionConfigForWrite(ctx, "shop")
	if err != nil {
		t.Fatal(err)
	}
	config, err := action.RESTClientGetter.ToRESTConfig()
	if err != nil || config.Host != cloud.URL || cloudLists.Load() != 1 || otherLists.Load() != 0 {
		t.Fatalf("action config %v, err %v, release lists on explicit target %d, other %d", config, err, cloudLists.Load(), otherLists.Load())
	}
}

// With no explicit rest.Config and Radar's client not set up yet, a release
// read reports that instead of panicking on a nil client.
func TestReleaseStorageReadWithoutAClusterClientFails(t *testing.T) {
	previous := k8s.SetTestClient(nil)
	t.Cleanup(func() { k8s.SetTestClient(previous) })
	c := &Client{}
	if _, err := c.ListReleasesAcrossNamespaces(context.Background(), []string{"shop"}, nil, nil); err == nil {
		t.Fatal("want an error with no cluster client")
	}
}
