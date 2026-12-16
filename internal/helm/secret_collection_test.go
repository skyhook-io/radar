package helm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
)

// secretRecordingStorage is an API server with empty Helm storage that
// records the identity every Secret request was made as ("" for Radar's own).
type secretRecordingStorage struct {
	*httptest.Server
	mu      sync.Mutex
	secrets []string
}

func newSecretRecordingStorage(t *testing.T) *secretRecordingStorage {
	t.Helper()
	s := &secretRecordingStorage{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/version":
			_, _ = io.WriteString(w, `{"major":"1","minor":"30","gitVersion":"v1.30.0"}`)
		case r.URL.Path == "/api":
			_, _ = io.WriteString(w, `{"kind":"APIVersions","versions":["v1"]}`)
		case r.URL.Path == "/apis":
			_, _ = io.WriteString(w, `{"kind":"APIGroupList","apiVersion":"v1","groups":[]}`)
		case strings.Contains(r.URL.Path, "/secrets"):
			s.mu.Lock()
			s.secrets = append(s.secrets, r.Header.Get("Impersonate-User"))
			s.mu.Unlock()
			_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"SecretList","items":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *secretRecordingStorage) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.secrets...)
}

func setCollectionDisabled(t *testing.T, disabled bool) {
	t.Helper()
	prev := k8s.ForceDisableSecretCollection
	k8s.ForceDisableSecretCollection = disabled
	t.Cleanup(func() { k8s.ForceDisableSecretCollection = prev })
}

// helmReads runs the list, detail, manifest and values reads as user, the
// way the Helm routes do, and returns their errors.
func helmReads(c *Client, user *pkgauth.User) map[string]error {
	ctx := context.Background()
	errs := map[string]error{}
	_, errs["list"] = c.ListReleasesAsUser(ctx, "shop", user, nil)
	_, errs["list across namespaces"] = c.ListReleasesAcrossNamespaces(ctx, nil, user, nil)
	if user == nil {
		_, errs["detail"] = c.GetRelease(ctx, "shop", "web", nil)
		_, errs["manifest"] = c.GetManifest("shop", "web", 0)
		_, errs["values"] = c.GetValues("shop", "web", false)
	} else {
		_, errs["detail"] = c.GetReleaseAsUser(ctx, "shop", "web", user, nil)
		_, errs["manifest"] = c.GetManifestAsUser(context.Background(), "shop", "web", 0, user)
		_, errs["values"] = c.GetValuesAsUser(context.Background(), "shop", "web", false, user)
	}
	_, errs["upgrade check"] = c.batchCheckUpgrades(ctx, "shop", user)
	return errs
}

func TestHelmReadsSendNoSecretRequestAsRadarWhenCollectionDisabled(t *testing.T) {
	system := &pkgauth.User{Username: "radar:system:alerts", Groups: []string{"radar:system"}}
	for name, user := range map[string]*pkgauth.User{"Radar's own identity": nil, "radar:system": system} {
		t.Run(name, func(t *testing.T) {
			setCollectionDisabled(t, true)
			storage := newSecretRecordingStorage(t)
			c := NewStandaloneClient(&rest.Config{Host: storage.URL})
			for read, err := range helmReads(c, user) {
				if !errors.Is(err, k8s.ErrSecretCollectionDisabled) {
					t.Errorf("%s returned %v, want ErrSecretCollectionDisabled", read, err)
				}
				if ReleaseReadDeniedForCaller(err) {
					t.Errorf("%s: a policy setting was reported as the caller being denied", read)
				}
			}
			if got := storage.requests(); len(got) != 0 {
				t.Fatalf("sent %d Secret requests as Radar: %q", len(got), got)
			}
		})
	}
}

func TestHelmReadsAsPersonStillReadStorageWhenCollectionDisabled(t *testing.T) {
	setCollectionDisabled(t, true)
	storage := newSecretRecordingStorage(t)
	c := NewStandaloneClient(&rest.Config{Host: storage.URL})
	person := &pkgauth.User{Username: "alice", Groups: []string{"devs"}}
	for read, err := range helmReads(c, person) {
		if errors.Is(err, k8s.ErrSecretCollectionDisabled) {
			t.Errorf("%s: a person's own read was blocked", read)
		}
	}
	got := storage.requests()
	if len(got) == 0 {
		t.Fatal("no Secret request was sent for the person")
	}
	for _, as := range got {
		if as != "alice" {
			t.Fatalf("a Secret request went as %q, want every one impersonating alice: %q", as, got)
		}
	}
}

func TestHelmReadsAsRadarStillReadStorageWithCollectionAuto(t *testing.T) {
	setCollectionDisabled(t, false)
	storage := newSecretRecordingStorage(t)
	c := NewStandaloneClient(&rest.Config{Host: storage.URL})
	for read, err := range helmReads(c, nil) {
		if errors.Is(err, k8s.ErrSecretCollectionDisabled) {
			t.Errorf("%s was blocked with collection auto", read)
		}
	}
	if len(storage.requests()) == 0 {
		t.Fatal("no Secret request was sent with collection auto")
	}
}

// The inventory falls back to the stamps on objects, as it does when the
// caller is denied, and says why the storage went unread.
func TestInventoryObservesReleasesWhenCollectionDisabled(t *testing.T) {
	setCollectionDisabled(t, true)
	storage := newSecretRecordingStorage(t)
	c := NewStandaloneClient(&rest.Config{Host: storage.URL})
	objects := &recordingObjects{
		typed: map[string][]runtime.Object{"configmaps": {&corev1.ConfigMap{ObjectMeta: stampedMeta("cfg")}}},
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
			secretsGVR: {{Object: map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"namespace": "apps", "name": "other"}}}},
		},
	}
	inventory, err := c.ReadInventory(context.Background(), InventoryRequest{Scope: &ObjectScope{Provider: objects}})
	if err != nil {
		t.Fatal(err)
	}
	if got := storage.requests(); len(got) != 0 {
		t.Fatalf("sent %d Secret requests as Radar: %q", len(got), got)
	}
	if !inventory.StorageNotCollected || inventory.StorageDenied == nil || !reflect.DeepEqual(inventory.StorageDenied, resourceapi.AllNames()) {
		t.Fatalf("storage = notCollected %v, denied %+v; want not collected everywhere", inventory.StorageNotCollected, inventory.StorageDenied)
	}
	if len(inventory.Observed) != 1 || inventory.Observed[0].Name != "web" {
		t.Fatalf("observed = %+v, want web from its ConfigMap", inventory.Observed)
	}
	summary := inventory.Summary()
	if !strings.Contains(summary, k8s.SecretCollectionDisabledMessage) || strings.Contains(summary, "need get and list on Secrets") {
		t.Fatalf("summary blames access instead of the setting: %s", summary)
	}
}

func TestPolicyRefusalIsNotCollectedNotServerError(t *testing.T) {
	setCollectionDisabled(t, true)
	c := NewStandaloneClient(&rest.Config{Host: "http://127.0.0.1:1"})
	_, err := c.GetRelease(context.Background(), "shop", "web", nil)
	for name, write := range map[string]func(http.ResponseWriter, error){
		"detail":  writeGetReleaseError,
		"content": writeReleaseReadError,
	} {
		rec := httptest.NewRecorder()
		write(rec, err)
		var body map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if rec.Code != http.StatusServiceUnavailable || body["error_code"] != string(readreason.RadarKindNotCollected) || body["error"] != k8s.SecretCollectionDisabledMessage {
			t.Errorf("%s: %d %v, want 503 %s with the policy sentence", name, rec.Code, body, readreason.RadarKindNotCollected)
		}
	}
}

// Browsing a chart downloads it without reading release storage, so it works
// with Secret collection off.
func TestChartLocateWorksWhenCollectionDisabled(t *testing.T) {
	setCollectionDisabled(t, true)
	storage := newSecretRecordingStorage(t)
	c := NewStandaloneClient(&rest.Config{Host: storage.URL})

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Chart.yaml"), []byte("apiVersion: v2\nname: demo\nversion: 0.1.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path, err := c.locateChartPath(nil, dir, "")
	if err != nil {
		t.Fatalf("locateChartPath: %v", err)
	}
	if path == "" {
		t.Fatal("locateChartPath returned no path")
	}
	if got := storage.requests(); len(got) != 0 {
		t.Fatalf("sent %d Secret requests while locating a chart", len(got))
	}
}
