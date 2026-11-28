package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	fakediscovery "k8s.io/client-go/discovery/fake"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	fakeclientset "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	"github.com/skyhook-io/radar/pkg/k8score"
)

var (
	testExternalSecretV1GVR      = schema.GroupVersionResource{Group: "external-secrets.io", Version: "v1", Resource: "externalsecrets"}
	testExternalSecretV1Beta1GVR = schema.GroupVersionResource{Group: "external-secrets.io", Version: "v1beta1", Resource: "externalsecrets"}
	testExternalSecretAlphaGVR   = schema.GroupVersionResource{Group: "external-secrets.io", Version: "v1alpha1", Resource: "externalsecrets"}
)

func testExternalSecretObject(apiVersion string, spec map[string]any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": apiVersion,
		"kind":       "ExternalSecret",
		"metadata": map[string]any{
			"name":            "db-creds",
			"namespace":       "payments",
			"uid":             "es-uid-1",
			"resourceVersion": "17",
		},
		"spec": spec,
		"status": map[string]any{
			"refreshTime":           "2026-11-28T10:00:00Z",
			"syncedResourceVersion": "1-abc",
			"conditions": []any{map[string]any{
				"type":   "Ready",
				"status": "True",
				"reason": "SecretSynced",
			}},
		},
	}}
}

func testExternalSecretDiscovery(versions ...string) discovery.DiscoveryInterface {
	d := fakeclientset.NewSimpleClientset().Discovery().(*fakediscovery.FakeDiscovery)
	for _, v := range versions {
		d.Resources = append(d.Resources, &metav1.APIResourceList{
			GroupVersion: "external-secrets.io/" + v,
			APIResources: []metav1.APIResource{{
				Name:       "externalsecrets",
				Kind:       "ExternalSecret",
				Namespaced: true,
				Verbs:      metav1.Verbs{"get", "list", "watch", "patch"},
			}},
		})
	}
	return d
}

func externalSecretTestServer(t *testing.T, disc discovery.DiscoveryInterface, objects ...runtime.Object) (*Server, *dynamicfake.FakeDynamicClient) {
	t.Helper()
	t.Cleanup(k8s.SnapshotTestConnection())
	t.Cleanup(k8s.SetTestLocalMode())

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		testExternalSecretV1GVR:      "ExternalSecretList",
		testExternalSecretV1Beta1GVR: "ExternalSecretList",
		testExternalSecretAlphaGVR:   "ExternalSecretList",
	}, objects...)
	if _, err := k8s.InstallTestServingConnection("eso-test", &rest.Config{Host: "https://eso-test"}, dyn, disc); err != nil {
		t.Fatalf("InstallTestServingConnection: %v", err)
	}
	return New(Config{DevMode: true}), dyn
}

func postExternalSecretRefresh(srv *Server, namespace, name, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/externalsecrets/"+namespace+"/"+name+"/refresh", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.router.ServeHTTP(rec, req)
	return rec
}

func externalSecretPatches(dyn *dynamicfake.FakeDynamicClient) []k8stesting.PatchAction {
	var out []k8stesting.PatchAction
	for _, a := range dyn.Actions() {
		if p, ok := a.(k8stesting.PatchAction); ok && a.GetResource().Group == k8score.ExternalSecretAPIGroup {
			out = append(out, p)
		}
	}
	return out
}

func TestExternalSecretRefreshDirectHandler(t *testing.T) {
	t.Run("patches force-sync annotation on discovered v1 ExternalSecret without reading Secrets or exposing marker", func(t *testing.T) {
		es := testExternalSecretObject("external-secrets.io/v1", map[string]any{
			"refreshInterval": "1h",
		})
		srv, dyn := externalSecretTestServer(t, testExternalSecretDiscovery("v1beta1", "v1"), es)
		rec := postExternalSecretRefresh(srv, "payments", "db-creds", `{"uid":"es-uid-1"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}

		if strings.Contains(rec.Body.String(), "forceSyncMarker") || strings.Contains(rec.Body.String(), "force-sync") {
			t.Fatalf("response exposed internal refresh marker details: %s", rec.Body.String())
		}

		var resp externalSecretRefreshResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if resp.ActionID != resourceactions.ActionExternalSecretRefresh {
			t.Fatalf("actionId = %q, want %q", resp.ActionID, resourceactions.ActionExternalSecretRefresh)
		}
		if !resp.PatchAdmitted || resp.APIVersion != "external-secrets.io/v1" || resp.Message != "Refresh requested" {
			t.Fatalf("unexpected response: %+v", resp)
		}

		stored, err := dyn.Resource(testExternalSecretV1GVR).Namespace("payments").Get(context.Background(), "db-creds", metav1.GetOptions{})
		if err != nil {
			t.Fatalf("get stored ExternalSecret: %v", err)
		}
		marker := stored.GetAnnotations()[k8score.ExternalSecretForceSyncAnnotation]
		if strings.TrimSpace(marker) == "" {
			t.Fatalf("expected stored force-sync annotation, got %v", stored.GetAnnotations())
		}

		for _, action := range dyn.Actions() {
			if action.GetResource().Resource == "secrets" {
				t.Fatalf("refresh touched Secret resources: %v", action)
			}
		}
	})

	t.Run("uses discovered v1beta1 when cluster only serves v1beta1", func(t *testing.T) {
		es := testExternalSecretObject("external-secrets.io/v1beta1", map[string]any{
			"refreshPolicy": "OnChange",
		})
		srv, dyn := externalSecretTestServer(t, testExternalSecretDiscovery("v1beta1"), es)
		rec := postExternalSecretRefresh(srv, "payments", "db-creds", `{"uid":"es-uid-1"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		patches := externalSecretPatches(dyn)
		if len(patches) != 1 || patches[0].GetResource() != testExternalSecretV1Beta1GVR {
			t.Fatalf("patches = %v, want single patch on %v", patches, testExternalSecretV1Beta1GVR)
		}
	})

	t.Run("refuses unsupported policies, unsupported API versions, UID mismatch, and absent/failed discovery", func(t *testing.T) {
		createdOnce := testExternalSecretObject("external-secrets.io/v1", map[string]any{"refreshPolicy": "CreatedOnce"})
		srv, dyn := externalSecretTestServer(t, testExternalSecretDiscovery("v1"), createdOnce)
		rec := postExternalSecretRefresh(srv, "payments", "db-creds", `{"uid":"es-uid-1"}`)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), errCodeExternalSecretRefreshUnsupported) {
			t.Fatalf("CreatedOnce: status=%d body=%s", rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "force-sync") || strings.Contains(rec.Body.String(), "refreshPolicy") {
			t.Fatalf("error leaked internal flag names: %s", rec.Body.String())
		}
		if len(externalSecretPatches(dyn)) != 0 {
			t.Fatalf("CreatedOnce produced %d patches", len(externalSecretPatches(dyn)))
		}

		zeroInterval := testExternalSecretObject("external-secrets.io/v1", map[string]any{"refreshPolicy": "Periodic", "refreshInterval": "0s"})
		srv, dyn = externalSecretTestServer(t, testExternalSecretDiscovery("v1"), zeroInterval)
		rec = postExternalSecretRefresh(srv, "payments", "db-creds", `{"uid":"es-uid-1"}`)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), errCodeExternalSecretRefreshUnsupported) {
			t.Fatalf("Periodic 0s: status=%d body=%s", rec.Code, rec.Body.String())
		}
		if len(externalSecretPatches(dyn)) != 0 {
			t.Fatalf("Periodic 0s produced %d patches", len(externalSecretPatches(dyn)))
		}

		alphaES := testExternalSecretObject("external-secrets.io/v1alpha1", map[string]any{"refreshInterval": "1h"})
		srv, dyn = externalSecretTestServer(t, testExternalSecretDiscovery("v1alpha1"), alphaES)
		rec = postExternalSecretRefresh(srv, "payments", "db-creds", `{"uid":"es-uid-1"}`)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), errCodeExternalSecretUnsupportedVersion) {
			t.Fatalf("v1alpha1: status=%d body=%s", rec.Code, rec.Body.String())
		}
		if len(externalSecretPatches(dyn)) != 0 {
			t.Fatalf("v1alpha1 produced %d patches", len(externalSecretPatches(dyn)))
		}

		// Authoritatively absent ExternalSecret CRD -> 404.
		srv, _ = externalSecretTestServer(t, testExternalSecretDiscovery())
		rec = postExternalSecretRefresh(srv, "payments", "db-creds", `{"uid":"es-uid-1"}`)
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), errCodeExternalSecretNotInstalled) {
			t.Fatalf("absent CRD: status=%d body=%s", rec.Code, rec.Body.String())
		}

		// Discovery failure for external-secrets.io -> 503.
		failedDisc := &failingDiscoveryClient{
			DiscoveryInterface: testExternalSecretDiscovery(),
			resources: []*metav1.APIResourceList{{
				GroupVersion: "v1",
				APIResources: []metav1.APIResource{{Name: "pods", Kind: "Pod", Namespaced: true, Verbs: metav1.Verbs{"get", "list"}}},
			}},
			err: &discovery.ErrGroupDiscoveryFailed{
				Groups: map[schema.GroupVersion]error{
					{Group: "external-secrets.io", Version: "v1"}: errors.New("crd discovery error"),
				},
			},
		}
		srv, _ = externalSecretTestServer(t, failedDisc)
		rec = postExternalSecretRefresh(srv, "payments", "db-creds", `{"uid":"es-uid-1"}`)
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), errCodeExternalSecretDiscoveryUnavailable) {
			t.Fatalf("discovery failure: status=%d body=%s", rec.Code, rec.Body.String())
		}

		// UID mismatch -> 409 externalsecret_replaced.
		es := testExternalSecretObject("external-secrets.io/v1", map[string]any{"refreshInterval": "1h"})
		srv, dyn = externalSecretTestServer(t, testExternalSecretDiscovery("v1"), es)
		rec = postExternalSecretRefresh(srv, "payments", "db-creds", `{"uid":"wrong-uid"}`)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), errCodeExternalSecretReplaced) {
			t.Fatalf("UID mismatch: status=%d body=%s", rec.Code, rec.Body.String())
		}
		if len(externalSecretPatches(dyn)) != 0 {
			t.Fatalf("UID mismatch produced %d patches", len(externalSecretPatches(dyn)))
		}
	})

	t.Run("enforces namespace pin and route validation", func(t *testing.T) {
		prev := k8s.ForceNamespaceScope
		k8s.ForceNamespaceScope = true
		k8s.SetFallbackNamespace("allowed-ns")
		t.Cleanup(func() { k8s.ForceNamespaceScope = prev; k8s.SetFallbackNamespace("") })

		es := testExternalSecretObject("external-secrets.io/v1", map[string]any{"refreshInterval": "1h"})
		srv, dyn := externalSecretTestServer(t, testExternalSecretDiscovery("v1"), es)
		rec := postExternalSecretRefresh(srv, "payments", "db-creds", `{"uid":"es-uid-1"}`)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "outside_namespace_pin") {
			t.Fatalf("namespace pin: status=%d body=%s", rec.Code, rec.Body.String())
		}
		if len(externalSecretPatches(dyn)) != 0 {
			t.Fatalf("namespace pin produced %d patches", len(externalSecretPatches(dyn)))
		}

		rec = postExternalSecretRefresh(srv, "INVALID_NS", "db-creds", `{"uid":"es-uid-1"}`)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid namespace: status=%d body=%s", rec.Code, rec.Body.String())
		}
	})
}

func TestExternalSecretRefreshRunsAsCallerIdentity(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	t.Cleanup(k8s.SetTestLocalMode())

	var mu sync.Mutex
	var calls []string
	groups := []string{"secret-ops"}
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path+" as "+r.Header.Get("Impersonate-User"))
		mu.Unlock()
		if got := r.Header.Values("Impersonate-Group"); !slices.Equal(got, groups) {
			t.Errorf("%s %s groups = %v, want %v", r.Method, r.URL.Path, got, groups)
		}
		es := testExternalSecretObject("external-secrets.io/v1", map[string]any{"refreshInterval": "1h"})
		if r.Method == http.MethodPatch {
			var patch map[string]any
			if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
				t.Errorf("decode patch: %v", err)
			}
			marker, _, _ := unstructured.NestedString(patch, "metadata", "annotations", k8score.ExternalSecretForceSyncAnnotation)
			es.SetAnnotations(map[string]string{k8score.ExternalSecretForceSyncAnnotation: marker})
		}
		return jsonHTTPResponse(r, http.StatusOK, es.Object), nil
	})

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		testExternalSecretV1GVR: "ExternalSecretList",
	})
	if _, err := k8s.InstallTestServingConnection("impersonate-eso", &rest.Config{Host: "https://impersonate-eso.test", Transport: transport}, dyn, testExternalSecretDiscovery("v1")); err != nil {
		t.Fatalf("InstallTestServingConnection: %v", err)
	}
	srv := New(Config{DevMode: true})

	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/externalsecrets/payments/db-creds/refresh", strings.NewReader(`{"uid":"es-uid-1"}`))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "bob", Groups: groups}))
	rec := httptest.NewRecorder()
	srv.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	mu.Lock()
	defer mu.Unlock()
	want := []string{
		"GET /apis/external-secrets.io/v1/namespaces/payments/externalsecrets/db-creds as bob",
		"PATCH /apis/external-secrets.io/v1/namespaces/payments/externalsecrets/db-creds as bob",
	}
	if !slices.Equal(calls, want) {
		t.Fatalf("API calls = %v, want %v", calls, want)
	}
	if len(dyn.Actions()) != 0 {
		t.Fatalf("shared dynamic client received %d actions during impersonated request", len(dyn.Actions()))
	}
}
