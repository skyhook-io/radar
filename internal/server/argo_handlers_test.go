package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/gitops"
)

func TestEnforceArgoSelectiveSyncSafety(t *testing.T) {
	trueValue := true
	resource := gitops.ArgoSyncResource{Group: "apps", Kind: "Deployment", Namespace: "default", Name: "api"}
	opts := enforceArgoSelectiveSyncSafety(gitops.ArgoSyncOptions{
		Resources: []gitops.ArgoSyncResource{resource},
		Revision:  "unsafe-revision",
		Prune:     &trueValue,
		DryRun:    &trueValue,
		Force:     &trueValue,
		ApplyOnly: &trueValue,
	})
	if opts.Revision != "" || opts.Prune == nil || *opts.Prune || opts.ApplyOnly == nil || *opts.ApplyOnly {
		t.Fatalf("selective sync safety not enforced: %#v", opts)
	}
	if opts.DryRun == nil || !*opts.DryRun || opts.Force == nil || !*opts.Force || len(opts.Resources) != 1 {
		t.Fatalf("allowed selective sync options changed: %#v", opts)
	}
}

func TestEnforceArgoSelectiveSyncSafetyLeavesFullSyncUnchanged(t *testing.T) {
	trueValue := true
	original := gitops.ArgoSyncOptions{Revision: "release", Prune: &trueValue, ApplyOnly: &trueValue}
	opts := enforceArgoSelectiveSyncSafety(original)
	if opts.Revision != "release" || opts.Prune != original.Prune || opts.ApplyOnly != original.ApplyOnly {
		t.Fatalf("full sync options changed: %#v", opts)
	}
}

// Argo numbers history from 0, so the handler must accept id 0 while still
// rejecting a request that names no id at all.
func TestHandleArgoRollbackHistoryID(t *testing.T) {
	appGVR := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
	seed := func(t *testing.T) *dynamicfake.FakeDynamicClient {
		t.Helper()
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
			runtime.NewScheme(),
			map[schema.GroupVersionResource]string{appGVR: "ApplicationList"},
			&unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "argoproj.io/v1alpha1",
				"kind":       "Application",
				"metadata":   map[string]any{"name": "demo", "namespace": "argocd"},
				"spec":       map[string]any{"project": "default"},
				"status": map[string]any{"history": []any{map[string]any{
					"id":       int64(0),
					"revision": "abc123",
					"source":   map[string]any{"repoURL": "https://example.com/repo", "path": "app", "targetRevision": "HEAD"},
				}}},
			}},
		)
		if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
			{Group: "argoproj.io", Version: "v1alpha1", Kind: "Application", Name: "applications", Namespaced: true, IsCRD: true, Verbs: []string{"get", "patch"}},
		}); err != nil {
			t.Fatalf("seed argo app: %v", err)
		}
		t.Cleanup(k8s.ResetTestDynamicState)
		return dyn
	}
	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/argo/applications/argocd/demo/rollback", strings.NewReader(body))
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("namespace", "argocd")
		rctx.URLParams.Add("name", "demo")
		req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
		rr := httptest.NewRecorder()
		(&Server{}).handleArgoRollback(rr, req)
		return rr
	}

	t.Run("id 0 rolls back to the first history entry", func(t *testing.T) {
		dyn := seed(t)
		rr := post(`{"id":0}`)
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", rr.Code, rr.Body.String())
		}
		var patch map[string]any
		for _, action := range dyn.Actions() {
			if pa, ok := action.(clienttesting.PatchAction); ok {
				if err := json.Unmarshal(pa.GetPatch(), &patch); err != nil {
					t.Fatalf("patch body not JSON: %v", err)
				}
			}
		}
		revision, _, _ := unstructured.NestedString(patch, "operation", "sync", "revision")
		if revision != "abc123" {
			t.Fatalf("operation.sync.revision = %q, want abc123; patch=%v", revision, patch)
		}
	})

	for _, body := range []string{``, `{}`, `{"id":-1}`} {
		t.Run("rejects body "+body, func(t *testing.T) {
			dyn := seed(t)
			rr := post(body)
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body=%s", rr.Code, rr.Body.String())
			}
			for _, action := range dyn.Actions() {
				if _, ok := action.(clienttesting.PatchAction); ok {
					t.Fatalf("rejected request still patched the Application: %v", dyn.Actions())
				}
			}
		})
	}
}

// The sync body's omitted fields keep their meaning end to end: no prune, and
// the Application's own sync options; an explicit [] clears them, and an
// explicit list replaces them.
func TestHandleArgoSyncBodyDefaults(t *testing.T) {
	appGVR := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
	seed := func(t *testing.T) *dynamicfake.FakeDynamicClient {
		t.Helper()
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
			runtime.NewScheme(),
			map[schema.GroupVersionResource]string{appGVR: "ApplicationList"},
			&unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "argoproj.io/v1alpha1",
				"kind":       "Application",
				"metadata":   map[string]any{"name": "demo", "namespace": "argocd"},
				"spec": map[string]any{
					"project":    "default",
					"source":     map[string]any{"repoURL": "https://example.com/repo", "path": "app"},
					"syncPolicy": map[string]any{"syncOptions": []any{"CreateNamespace=true", "ServerSideApply=true"}},
				},
			}},
		)
		if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
			{Group: "argoproj.io", Version: "v1alpha1", Kind: "Application", Name: "applications", Namespaced: true, IsCRD: true, Verbs: []string{"get", "patch"}},
		}); err != nil {
			t.Fatalf("seed argo app: %v", err)
		}
		t.Cleanup(k8s.ResetTestDynamicState)
		return dyn
	}
	syncWith := func(t *testing.T, body string) map[string]any {
		t.Helper()
		dyn := seed(t)
		req := httptest.NewRequest(http.MethodPost, "/api/argo/applications/argocd/demo/sync", strings.NewReader(body))
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("namespace", "argocd")
		rctx.URLParams.Add("name", "demo")
		req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
		rr := httptest.NewRecorder()
		(&Server{}).handleArgoSync(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", rr.Code, rr.Body.String())
		}
		var patch map[string]any
		for _, action := range dyn.Actions() {
			if pa, ok := action.(clienttesting.PatchAction); ok {
				if err := json.Unmarshal(pa.GetPatch(), &patch); err != nil {
					t.Fatalf("patch body not JSON: %v", err)
				}
			}
		}
		sync, _, _ := unstructured.NestedMap(patch, "operation", "sync")
		return sync
	}

	for _, tc := range []struct {
		name        string
		body        string
		wantPrune   bool
		wantOptions []any
	}{
		{name: "empty body", body: ``, wantOptions: []any{"CreateNamespace=true", "ServerSideApply=true"}},
		{name: "fields omitted", body: `{"dryRun":false}`, wantOptions: []any{"CreateNamespace=true", "ServerSideApply=true"}},
		{name: "null options", body: `{"syncOptions":null}`, wantOptions: []any{"CreateNamespace=true", "ServerSideApply=true"}},
		{name: "explicit empty options", body: `{"syncOptions":[]}`},
		{name: "explicit options and prune", body: `{"prune":true,"syncOptions":["Replace=true"]}`, wantPrune: true, wantOptions: []any{"Replace=true"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sync := syncWith(t, tc.body)
			if sync["prune"] != tc.wantPrune {
				t.Fatalf("prune = %#v, want %v", sync["prune"], tc.wantPrune)
			}
			got, _ := sync["syncOptions"].([]any)
			if len(got) != len(tc.wantOptions) || (len(got) > 0 && !reflect.DeepEqual(got, tc.wantOptions)) {
				t.Fatalf("syncOptions = %#v, want %#v", sync["syncOptions"], tc.wantOptions)
			}
		})
	}
}

// POST .../resume on an Application Radar never suspended turns auto-sync on
// with prune off, as Argo CD's UI does.
func TestHandleArgoResumeNeverAutomatedLeavesPruneOff(t *testing.T) {
	appGVR := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{appGVR: "ApplicationList"},
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "Application",
			"metadata":   map[string]any{"name": "demo", "namespace": "argocd"},
			"spec":       map[string]any{"project": "default"},
		}},
	)
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
		{Group: "argoproj.io", Version: "v1alpha1", Kind: "Application", Name: "applications", Namespaced: true, IsCRD: true, Verbs: []string{"get", "patch"}},
	}); err != nil {
		t.Fatalf("seed argo app: %v", err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	req := httptest.NewRequest(http.MethodPost, "/api/argo/applications/argocd/demo/resume", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("namespace", "argocd")
	rctx.URLParams.Add("name", "demo")
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rr := httptest.NewRecorder()
	(&Server{}).handleArgoResume(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rr.Code, rr.Body.String())
	}
	app, err := dyn.Resource(appGVR).Namespace("argocd").Get(context.Background(), "demo", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get app: %v", err)
	}
	automated, _, _ := unstructured.NestedMap(app.Object, "spec", "syncPolicy", "automated")
	if !reflect.DeepEqual(automated, map[string]any{"prune": false, "selfHeal": false}) {
		t.Fatalf("automated = %#v, want prune and selfHeal off", automated)
	}
}

func TestArgoAndFluxHandlerErrorStatuses(t *testing.T) {
	appGVR := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
	hrGVR := schema.GroupVersionResource{Group: "helm.toolkit.fluxcd.io", Version: "v2", Resource: "helmreleases"}
	ksGVR := schema.GroupVersionResource{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Resource: "kustomizations"}
	gitGVR := schema.GroupVersionResource{Group: "source.toolkit.fluxcd.io", Version: "v1", Resource: "gitrepositories"}

	vapInvalid := func(gr schema.GroupResource, name string) error {
		err := apierrors.NewForbidden(gr, name, errors.New(`ValidatingAdmissionPolicy 'freeze' with binding 'freeze' denied request: frozen`))
		err.ErrStatus.Reason, err.ErrStatus.Code = metav1.StatusReasonInvalid, http.StatusUnprocessableEntity
		return err
	}

	cases := []struct {
		name       string
		errFor     func(gr schema.GroupResource, kind, name string) error
		wantStatus int
		wantCode   string
	}{
		{
			name:       "unclassified invalid",
			errFor:     func(gr schema.GroupResource, kind, name string) error { return apierrors.NewInvalid(schema.GroupKind{Group: gr.Group, Kind: kind}, name, nil) },
			wantStatus: http.StatusInternalServerError,
		},
		{
			name:       "structured validating admission policy 422",
			errFor:     func(gr schema.GroupResource, _ string, name string) error { return vapInvalid(gr, name) },
			wantStatus: http.StatusForbidden,
			wantCode:   "admission_denied",
		},
		{
			name:       "throttling 429",
			errFor:     func(_ schema.GroupResource, _, _ string) error { return apierrors.NewTooManyRequests("rate limited", 1) },
			wantStatus: http.StatusInternalServerError,
		},
		{
			name:       "server timeout",
			errFor:     func(gr schema.GroupResource, _, _ string) error { return apierrors.NewServerTimeout(gr, "patch", 1) },
			wantStatus: http.StatusInternalServerError,
		},
		{
			name:       "context deadline exceeded",
			errFor:     func(_ schema.GroupResource, _, _ string) error { return context.DeadlineExceeded },
			wantStatus: http.StatusGatewayTimeout,
		},
	}

	for _, tc := range cases {
		t.Run("argo refresh "+tc.name, func(t *testing.T) {
			dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
				runtime.NewScheme(),
				map[schema.GroupVersionResource]string{appGVR: "ApplicationList"},
				&unstructured.Unstructured{Object: map[string]any{
					"apiVersion": "argoproj.io/v1alpha1",
					"kind":       "Application",
					"metadata":   map[string]any{"name": "demo", "namespace": "argocd"},
					"spec":       map[string]any{"project": "default"},
				}},
			)
			dyn.PrependReactor("patch", "applications", func(clienttesting.Action) (bool, runtime.Object, error) {
				return true, nil, tc.errFor(appGVR.GroupResource(), "Application", "demo")
			})
			if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
				{Group: "argoproj.io", Version: "v1alpha1", Kind: "Application", Name: "applications", Namespaced: true, IsCRD: true, Verbs: []string{"get", "patch"}},
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(k8s.ResetTestDynamicState)

			req := httptest.NewRequest(http.MethodPost, "/api/argo/applications/argocd/demo/refresh", nil)
			rctx := chi.NewRouteContext()
			rctx.URLParams.Add("namespace", "argocd")
			rctx.URLParams.Add("name", "demo")
			req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
			rr := httptest.NewRecorder()
			(&Server{}).handleArgoRefresh(rr, req)
			if rr.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", rr.Code, tc.wantStatus, rr.Body.String())
			}
			var body map[string]any
			if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode body %q: %v", rr.Body.String(), err)
			}
			if tc.wantCode != "" && body["error_code"] != tc.wantCode {
				t.Fatalf("error_code = %v, want %q; body=%v", body["error_code"], tc.wantCode, body)
			}
		})

		t.Run("flux reconcile "+tc.name, func(t *testing.T) {
			dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
				runtime.NewScheme(),
				map[schema.GroupVersionResource]string{hrGVR: "HelmReleaseList"},
				&unstructured.Unstructured{Object: map[string]any{
					"apiVersion": "helm.toolkit.fluxcd.io/v2",
					"kind":       "HelmRelease",
					"metadata":   map[string]any{"name": "demo", "namespace": "apps"},
				}},
			)
			dyn.PrependReactor("patch", "helmreleases", func(clienttesting.Action) (bool, runtime.Object, error) {
				return true, nil, tc.errFor(hrGVR.GroupResource(), "HelmRelease", "demo")
			})
			if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
				{Group: "helm.toolkit.fluxcd.io", Version: "v2", Kind: "HelmRelease", Name: "helmreleases", Namespaced: true, IsCRD: true, Verbs: []string{"get", "patch"}},
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(k8s.ResetTestDynamicState)

			req := httptest.NewRequest(http.MethodPost, "/api/flux/helmreleases/apps/demo/reconcile", nil)
			rctx := chi.NewRouteContext()
			rctx.URLParams.Add("kind", "helmreleases")
			rctx.URLParams.Add("namespace", "apps")
			rctx.URLParams.Add("name", "demo")
			req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
			rr := httptest.NewRecorder()
			(&Server{}).handleFluxReconcile(rr, req)
			if rr.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", rr.Code, tc.wantStatus, rr.Body.String())
			}
			var body map[string]any
			if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode body %q: %v", rr.Body.String(), err)
			}
			if tc.wantCode != "" && body["error_code"] != tc.wantCode {
				t.Fatalf("error_code = %v, want %q; body=%v", body["error_code"], tc.wantCode, body)
			}
		})

		t.Run("flux sync-with-source partial failure "+tc.name, func(t *testing.T) {
			dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
				runtime.NewScheme(),
				map[schema.GroupVersionResource]string{
					ksGVR:  "KustomizationList",
					gitGVR: "GitRepositoryList",
				},
				&unstructured.Unstructured{Object: map[string]any{
					"apiVersion": "kustomize.toolkit.fluxcd.io/v1",
					"kind":       "Kustomization",
					"metadata":   map[string]any{"name": "demo", "namespace": "apps"},
					"spec": map[string]any{
						"sourceRef": map[string]any{"kind": "GitRepository", "name": "repo", "namespace": "apps"},
					},
				}},
				&unstructured.Unstructured{Object: map[string]any{
					"apiVersion": "source.toolkit.fluxcd.io/v1",
					"kind":       "GitRepository",
					"metadata":   map[string]any{"name": "repo", "namespace": "apps"},
				}},
			)
			// Source patch succeeds; Kustomization patch fails -> PartialSyncError.
			dyn.PrependReactor("patch", "kustomizations", func(clienttesting.Action) (bool, runtime.Object, error) {
				return true, nil, tc.errFor(ksGVR.GroupResource(), "Kustomization", "demo")
			})
			if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
				{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Kind: "Kustomization", Name: "kustomizations", Namespaced: true, IsCRD: true, Verbs: []string{"get", "patch"}},
				{Group: "source.toolkit.fluxcd.io", Version: "v1", Kind: "GitRepository", Name: "gitrepositories", Namespaced: true, IsCRD: true, Verbs: []string{"get", "patch"}},
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(k8s.ResetTestDynamicState)

			req := httptest.NewRequest(http.MethodPost, "/api/flux/kustomizations/apps/demo/sync-with-source", nil)
			rctx := chi.NewRouteContext()
			rctx.URLParams.Add("kind", "kustomizations")
			rctx.URLParams.Add("namespace", "apps")
			rctx.URLParams.Add("name", "demo")
			req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
			rr := httptest.NewRecorder()
			(&Server{}).handleFluxSyncWithSource(rr, req)
			if rr.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", rr.Code, tc.wantStatus, rr.Body.String())
			}
			var body map[string]any
			if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode body %q: %v", rr.Body.String(), err)
			}
			if note, _ := body["note"].(string); !strings.Contains(note, "GitRepository apps/repo") {
				t.Fatalf("partial sync note = %q, want GitRepository apps/repo; body=%v", note, body)
			}
			if tc.wantCode != "" && body["error_code"] != tc.wantCode {
				t.Fatalf("error_code = %v, want %q; body=%v", body["error_code"], tc.wantCode, body)
			}
		})
	}
}
