package mcp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/helm"
	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/internal/k8s"
)

// An agent asking "what's broken?" must learn when Helm releases weren't
// checked, rather than read their absence as healthy.
func TestIssuesToolSaysWhenHelmReleasesCouldNotBeChecked(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		body     string
		wantWire string
	}{
		{
			name:     "API server error",
			status:   http.StatusInternalServerError,
			body:     `{"kind":"Status","apiVersion":"v1","status":"Failure","message":"etcdserver: request timed out","code":500}`,
			wantWire: `[{"reason":"read_failed","source":"helm"}]`,
		},
		{
			name:     "caller may not list release Secrets",
			status:   http.StatusForbidden,
			body:     `{"kind":"Status","apiVersion":"v1","status":"Failure","message":"secrets is forbidden","reason":"Forbidden","code":403}`,
			wantWire: `[{"reason":"caller_access_denied","source":"helm"}]`,
		},
		{
			// Radar's own credentials failing is not the caller's permissions.
			name:     "API server rejects Radar's credentials",
			status:   http.StatusUnauthorized,
			body:     `{"kind":"Status","apiVersion":"v1","status":"Failure","message":"Unauthorized","reason":"Unauthorized","code":401}`,
			wantWire: `[{"reason":"read_failed","source":"helm"}]`,
		},
		{
			name:   "read succeeded",
			status: http.StatusOK,
			body:   `{"apiVersion":"v1","kind":"SecretList","items":[]}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shop"}})
			if err := k8s.InitTestResourceCache(client); err != nil {
				t.Fatalf("InitTestResourceCache: %v", err)
			}
			t.Cleanup(k8s.ResetTestState)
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

			storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if !strings.HasSuffix(r.URL.Path, "/secrets") || !strings.Contains(r.URL.RawQuery, "owner") {
					http.NotFound(w, r)
					return
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(storage.Close)
			helm.ResetTestClient()
			previousConfig := k8s.SetTestConfig(&rest.Config{Host: storage.URL})
			t.Cleanup(func() { k8s.SetTestConfig(previousConfig) })
			helm.Initialize(nil)
			t.Cleanup(helm.ResetTestClient)

			result, _, err := handleIssuesTool(context.Background(), nil, issuesInput{Namespace: "shop"})
			if err != nil {
				t.Fatalf("handleIssuesTool: %v", err)
			}
			var wire map[string]any
			if err := json.Unmarshal([]byte(extractText(t, result)), &wire); err != nil {
				t.Fatalf("decode: %v", err)
			}
			got, present := wire["unchecked_sources"]
			gotJSON, _ := json.Marshal(got)
			if tc.wantWire != "" && string(gotJSON) != tc.wantWire {
				t.Errorf("unchecked_sources = %s, want %s", gotJSON, tc.wantWire)
			}
			if tc.wantWire == "" && present {
				t.Errorf("unchecked_sources = %s, want it absent", gotJSON)
			}
		})
	}
}

// A caller that already left gets no answer, so its read cut short is not
// a failed check.
func TestNativeHelmIssuesDoNotSayUncheckedWhenCallerLeft(t *testing.T) {
	helm.ResetTestClient()
	previousConfig := k8s.SetTestConfig(&rest.Config{Host: "http://127.0.0.1:1"})
	t.Cleanup(func() { k8s.SetTestConfig(previousConfig) })
	helm.Initialize(nil)
	t.Cleanup(helm.ResetTestClient)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, unchecked := nativeHelmIssuesForContext(ctx, "shop", issues.Filters{}); unchecked {
		t.Error("a caller that left was told Helm releases couldn't be checked")
	}
}

// Helm's storage is read live, so a --namespace-scope pin must limit it: an
// unscoped call reads the pinned namespace's release Secrets and no others.
func TestNativeHelmIssuesStayInsideTheNamespacePin(t *testing.T) {
	client := fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shop"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "other"}},
	)
	if err := k8s.InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestState)
	original, originalTarget := k8s.ForceNamespaceScope, k8s.GetNamespaceScopeTarget()
	t.Cleanup(func() {
		k8s.ForceNamespaceScope = original
		k8s.SetNamespaceScopeOverride(originalTarget)
	})
	k8s.ForceNamespaceScope = true
	k8s.SetNamespaceScopeOverride("shop")

	var mu sync.Mutex
	var paths []string
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"SecretList","items":[]}`)
	}))
	t.Cleanup(storage.Close)
	helm.ResetTestClient()
	previousConfig := k8s.SetTestConfig(&rest.Config{Host: storage.URL})
	t.Cleanup(func() { k8s.SetTestConfig(previousConfig) })
	helm.Initialize(nil)
	t.Cleanup(helm.ResetTestClient)

	nativeHelmIssuesForContext(context.Background(), "", issues.Filters{})
	mu.Lock()
	defer mu.Unlock()
	if len(paths) == 0 {
		t.Fatal("Helm's storage was not read")
	}
	for _, p := range paths {
		if strings.HasSuffix(p, "/secrets") && !strings.Contains(p, "/namespaces/shop/") {
			t.Fatalf("read Helm storage outside the pin: %v", paths)
		}
	}
}
