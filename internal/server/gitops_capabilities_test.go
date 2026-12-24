package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	authv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakediscovery "k8s.io/client-go/discovery/fake"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	fakeclientset "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	ktesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/gitops"
)

func TestGitOpsCapabilitiesArgo(t *testing.T) {
	app := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "argoproj.io/v1alpha1", "kind": "Application", "metadata": map[string]any{"name": "demo", "namespace": "argocd"}}}
	for _, tc := range []struct {
		name    string
		allowed bool
		err     error
	}{{"allowed", true, nil}, {"denied", false, nil}, {"review failed", false, errors.New("offline")}} {
		t.Run(tc.name, func(t *testing.T) {
			client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), app)
			calls := 0
			actions, err := gitOpsCapabilities(context.Background(), client, "applications", "argocd", "demo", func(_ context.Context, a authv1.ResourceAttributes) (bool, error) {
				calls++
				if a.Version != "v1alpha1" || a.Group != "argoproj.io" || a.Resource != "applications" || a.Name != "demo" || a.Namespace != "argocd" || (a.Verb != "patch" && a.Verb != "get") {
					t.Fatalf("wrong SAR: %+v", a)
				}
				return tc.allowed, tc.err
			})
			if err != nil {
				t.Fatal(err)
			}
			if calls != 2 || len(actions) != 7 {
				t.Fatalf("calls=%d actions=%v", calls, actions)
			}
			for action, capability := range actions {
				if tc.err != nil {
					if capability.Allowed != nil || capability.Reason == "" {
						t.Errorf("unknown %s=%+v", action, capability)
					}
					continue
				}
				wantDenied := 0
				if !tc.allowed {
					wantDenied = 2
					if action == "refresh" {
						wantDenied = 1
					}
				}
				if capability.Allowed == nil || *capability.Allowed != tc.allowed || len(capability.Denied) != wantDenied {
					t.Errorf("%s=%+v", action, capability)
				}
			}
		})
	}
}

func TestGitOpsCapabilitiesFluxPartialAndCrossNamespaceSource(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "kustomize.toolkit.fluxcd.io/v1", "kind": "Kustomization", "metadata": map[string]any{"name": "demo", "namespace": "apps"}, "spec": map[string]any{"sourceRef": map[string]any{"kind": "GitRepository", "name": "repo", "namespace": "sources"}}}}
	for _, tc := range []struct {
		name   string
		denied []string
	}{{"none", nil}, {"get", []string{"get"}}, {"patch", []string{"patch"}}, {"get and patch", []string{"get", "patch"}}} {
		t.Run("source denial "+tc.name, func(t *testing.T) {
			calls := []authv1.ResourceAttributes{}
			actions, err := gitOpsCapabilities(context.Background(), dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), obj), "kustomizations", "apps", "demo", func(_ context.Context, a authv1.ResourceAttributes) (bool, error) {
				calls = append(calls, a)
				if a.Resource == "gitrepositories" {
					if a.Version != "v1" || a.Group != "source.toolkit.fluxcd.io" || a.Name != "repo" || a.Namespace != "sources" {
						t.Fatalf("wrong source SAR: %+v", a)
					}
					return !slices.Contains(tc.denied, a.Verb), nil
				}
				return true, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if !(*actions["reconcile"].Allowed) || !(*actions["suspend"].Allowed) || !(*actions["resume"].Allowed) {
				t.Fatalf("local actions denied: %v", actions)
			}
			sync := actions["sync-with-source"]
			if *sync.Allowed != (len(tc.denied) == 0) || len(sync.Denied) != len(tc.denied) {
				t.Fatalf("source permission not enforced: %+v, calls=%v", sync, calls)
			}
			for i, verb := range tc.denied {
				want := gitOpsPermission{Verb: verb, Group: "source.toolkit.fluxcd.io", Version: "v1", Resource: "gitrepositories", Namespace: "sources", Name: "repo", Kind: "GitRepository", Source: true}
				if sync.Denied[i] != want {
					t.Fatalf("denied[%d]=%+v, want %+v", i, sync.Denied[i], want)
				}
			}
			if len(calls) != 3 {
				t.Fatalf("each permission should be reviewed once, got %d reviews: %v", len(calls), calls)
			}
		})
	}
}

// A role that can patch nothing must see both the target and the source
// grant for Sync with source, not just the first denied operation.
func TestGitOpsCapabilitiesListsEveryDeniedPermission(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "kustomize.toolkit.fluxcd.io/v1", "kind": "Kustomization", "metadata": map[string]any{"name": "demo", "namespace": "apps"}, "spec": map[string]any{"sourceRef": map[string]any{"kind": "GitRepository", "name": "repo"}}}}
	actions, err := gitOpsCapabilities(context.Background(), dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), obj), "kustomizations", "apps", "demo", func(_ context.Context, a authv1.ResourceAttributes) (bool, error) {
		return a.Verb == "get", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []gitOpsPermission{
		{Verb: "patch", Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Resource: "kustomizations", Namespace: "apps", Name: "demo", Kind: "Kustomization"},
		{Verb: "patch", Group: "source.toolkit.fluxcd.io", Version: "v1", Resource: "gitrepositories", Namespace: "apps", Name: "repo", Kind: "GitRepository", Source: true},
	}
	if sync := actions["sync-with-source"]; *sync.Allowed || !slices.Equal(sync.Denied, want) {
		t.Fatalf("sync-with-source=%+v", sync)
	}
	if reconcile := actions["reconcile"]; *reconcile.Allowed || !slices.Equal(reconcile.Denied, want[:1]) {
		t.Fatalf("reconcile=%+v", reconcile)
	}
}

func TestGitOpsCapabilitiesDeniedWinsOverUnknown(t *testing.T) {
	actions, err := gitOpsCapabilities(context.Background(), nil, "applications", "argocd", "demo", func(_ context.Context, a authv1.ResourceAttributes) (bool, error) {
		if a.Verb == "get" {
			return false, errors.New("offline")
		}
		return false, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if sync := actions["sync"]; sync.Allowed == nil || *sync.Allowed || len(sync.Denied) != 1 || sync.Denied[0].Verb != "patch" {
		t.Fatalf("sync=%+v", sync)
	}
}

func TestGitOpsCapabilitiesUnreadableTarget(t *testing.T) {
	client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	_, err := gitOpsCapabilities(context.Background(), client, "kustomizations", "argocd", "missing", func(context.Context, authv1.ResourceAttributes) (bool, error) {
		t.Fatal("SAR after failed GET")
		return true, nil
	})
	if !apierrors.IsNotFound(err) {
		t.Fatalf("error=%v", err)
	}
}

func TestHandleGitOpsCapabilitiesReviewsCaller(t *testing.T) {
	for _, tc := range []struct {
		name       string
		allowed    bool
		local      bool
		tokenMode  bool
		system     bool
		noToken    bool
		noConfig   bool
		reviewFail bool
		evaluation string
		unknown    bool
		readOnly   bool
		flux       bool
		switches   bool
	}{
		{name: "impersonation allowed", allowed: true, evaluation: "another authorizer failed"},
		{name: "impersonation denied"},
		{name: "local allowed", local: true, allowed: true, evaluation: "another authorizer failed"},
		{name: "local denied", local: true},
		{name: "token allowed", tokenMode: true, allowed: true},
		{name: "token denied", tokenMode: true},
		{name: "token missing", tokenMode: true, noToken: true, unknown: true},
		{name: "token client unavailable", tokenMode: true, noConfig: true, unknown: true},
		{name: "token review failed", tokenMode: true, reviewFail: true, unknown: true},
		{name: "token evaluation failed", tokenMode: true, evaluation: "authorizer unavailable", unknown: true},
		{name: "token allowed despite evaluation error", tokenMode: true, allowed: true, evaluation: "another authorizer failed"},
		{name: "Flux human without a token skips the live read", tokenMode: true, noToken: true, flux: true, unknown: true},
		{name: "background identity without a token can only read", tokenMode: true, system: true, noToken: true, readOnly: true},
		{name: "Flux background identity skips the live read", tokenMode: true, system: true, noToken: true, flux: true, readOnly: true},
		{name: "system with a token uses the token", tokenMode: true, system: true, allowed: true},
		{name: "keeps reviewing the original connection after a switch", local: true, allowed: true, switches: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			previousMode := pkgauth.CurrentCredentialMode()
			mode := pkgauth.CredentialsImpersonate
			if tc.tokenMode {
				mode = pkgauth.CredentialsUserToken
			}
			pkgauth.SetCredentialMode(mode)
			t.Cleanup(func() { pkgauth.SetCredentialMode(previousMode) })
			useToken := tc.tokenMode && !tc.noToken
			selfReview := tc.local || useToken
			reviewCalls := 0
			api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				path, kind := "/apis/authorization.k8s.io/v1/subjectaccessreviews", "SubjectAccessReview"
				if selfReview {
					path, kind = "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews", "SelfSubjectAccessReview"
				}
				if r.Method != http.MethodPost || r.URL.Path != path {
					t.Errorf("unexpected review request: %s %s", r.Method, r.URL.Path)
				}
				wantToken := "Bearer sa-token"
				if useToken {
					wantToken = "Bearer alice-token"
				}
				if r.Header.Get("Authorization") != wantToken || r.Header.Get("Impersonate-User") != "" || len(r.Header.Values("Impersonate-Group")) != 0 {
					t.Errorf("wrong review credentials: %v", r.Header)
				}
				var review authv1.SubjectAccessReview
				if err := json.NewDecoder(r.Body).Decode(&review); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				reviewCalls++
				if reviewCalls == 1 && tc.switches {
					k8s.SetTestClient(nil)
				}
				if selfReview && (review.Spec.User != "" || len(review.Spec.Groups) != 0) {
					t.Errorf("SSAR supplied a subject: %+v", review.Spec)
				}
				if !selfReview && (review.Spec.User != "alice" || !slices.Equal(review.Spec.Groups, []string{"radar:viewer", "system:authenticated"})) {
					t.Errorf("wrong caller identity: %+v", review.Spec)
				}
				a := review.Spec.ResourceAttributes
				if a == nil || a.Version != "v1alpha1" || a.Name != "demo" || a.Namespace != "argocd" || a.Resource != "applications" || a.Group != "argoproj.io" || (a.Verb != "patch" && a.Verb != "get") {
					t.Errorf("wrong review attributes: %+v", a)
				}
				if tc.reviewFail {
					http.Error(w, "review unavailable", http.StatusForbidden)
					return
				}
				review.TypeMeta = metav1.TypeMeta{APIVersion: "authorization.k8s.io/v1", Kind: kind}
				review.Status.Allowed = tc.allowed
				review.Status.EvaluationError = tc.evaluation
				json.NewEncoder(w).Encode(review)
			}))
			defer api.Close()
			config := &rest.Config{Host: api.URL, BearerToken: "sa-token", TLSClientConfig: rest.TLSClientConfig{Insecure: true}, ContentConfig: rest.ContentConfig{ContentType: "application/json", AcceptContentTypes: "application/json"}}
			client, err := kubernetes.NewForConfig(config)
			if err != nil {
				t.Fatal(err)
			}
			if tc.noConfig {
				config = nil
			}
			previousConfig := k8s.SetTestConfig(config)
			defer k8s.SetTestConfig(previousConfig)
			previousClient := k8s.SetTestClient(client)
			defer k8s.SetTestClient(previousClient)
			previousConnection := k8s.GetConnectionStatus()
			k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
			defer k8s.PublishTestConnectionStatus(previousConnection)
			router := chi.NewRouter()
			router.Get("/gitops/capabilities/{kind}/{namespace}/{name}", (&Server{}).handleGitOpsCapabilities)
			user := &auth.User{Username: "alice", Groups: []string{"radar:viewer"}, System: tc.system}
			if !tc.noToken {
				user.Token = "alice-token"
			}
			kind, wantActions := "applications", 7
			if tc.flux {
				kind, wantActions = "kustomizations", 4
			}
			path := "/gitops/capabilities/" + kind + "/argocd/demo"
			request := requestWithUser(http.MethodGet, path, user)
			if tc.local {
				request = httptest.NewRequest(http.MethodGet, path, nil)
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, request)
			var body struct {
				Actions map[string]gitOpsActionCapability `json:"actions"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			wantCalls := 2
			if tc.noConfig || tc.tokenMode && tc.noToken {
				wantCalls = 0
			}
			if w.Code != 200 || reviewCalls != wantCalls || len(body.Actions) != wantActions {
				t.Fatalf("response=%d %s review calls=%d, want %d", w.Code, w.Body, reviewCalls, wantCalls)
			}
			for name, action := range body.Actions {
				if tc.readOnly {
					if !action.Unsupported || action.Allowed != nil || action.Reason != systemReadOnlyReason {
						t.Errorf("%s should report a read-only identity: %+v", name, action)
					}
				} else if tc.unknown {
					if action.Unsupported || action.Allowed != nil || len(action.Denied) != 0 || action.Reason != unknownPermissionReason {
						t.Errorf("%s should stay unknown: %+v", name, action)
					}
				} else if action.Allowed == nil || *action.Allowed != tc.allowed {
					t.Errorf("%s: %+v, want allowed=%t", name, action, tc.allowed)
				}
			}
		})
	}
}

// A Flux target the caller can't read denies every action on the read, and
// still names a missing patch so the grant guidance is complete.
func TestGitOpsCapabilitiesForbiddenTarget(t *testing.T) {
	read := gitOpsPermission{Verb: "get", Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Resource: "kustomizations", Namespace: "apps", Name: "demo", Kind: "Kustomization"}
	patch := read
	patch.Verb = "patch"
	for _, tc := range []struct {
		name         string
		patchAllowed bool
		want         []gitOpsPermission
	}{{"patch allowed", true, []gitOpsPermission{read}}, {"patch denied", false, []gitOpsPermission{read, patch}}} {
		t.Run(tc.name, func(t *testing.T) {
			client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
			client.PrependReactor("get", "kustomizations", func(ktesting.Action) (bool, runtime.Object, error) {
				return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "kustomize.toolkit.fluxcd.io", Resource: "kustomizations"}, "demo", errors.New(`User "alice" cannot get resource "kustomizations" in API group "kustomize.toolkit.fluxcd.io" in the namespace "apps"`))
			})
			reviews := 0
			actions, err := gitOpsCapabilities(context.Background(), client, "kustomizations", "apps", "demo", func(_ context.Context, a authv1.ResourceAttributes) (bool, error) {
				reviews++
				if a.Verb != "patch" || a.Resource != "kustomizations" {
					t.Fatalf("unexpected review %+v", a)
				}
				return tc.patchAllowed, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if reviews != 1 || len(actions) != 4 {
				t.Fatalf("reviews=%d actions=%v", reviews, actions)
			}
			for action, capability := range actions {
				if capability.Allowed == nil || *capability.Allowed || !slices.Equal(capability.Denied, tc.want) {
					t.Errorf("%s=%+v", action, capability)
				}
			}
		})
	}
}

func TestGitOpsCapabilitiesUnclassifiedForbiddenTarget(t *testing.T) {
	client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	client.PrependReactor("get", "kustomizations", func(ktesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "kustomize.toolkit.fluxcd.io", Resource: "kustomizations"}, "demo", errors.New("blocked"))
	})
	_, err := gitOpsCapabilities(context.Background(), client, "kustomizations", "apps", "demo", func(context.Context, authv1.ResourceAttributes) (bool, error) { return true, nil })
	if !apierrors.IsForbidden(err) {
		t.Fatalf("err=%v", err)
	}
}

func TestGitOpsCapabilitiesRefreshDoesNotRequireGet(t *testing.T) {
	client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	actions, err := gitOpsCapabilities(context.Background(), client, "applications", "argocd", "demo", func(_ context.Context, attrs authv1.ResourceAttributes) (bool, error) {
		return attrs.Verb == "patch", nil
	})
	if err != nil || !*actions["refresh"].Allowed || *actions["sync"].Allowed || len(actions["sync"].Denied) != 1 || actions["sync"].Denied[0].Verb != "get" || len(client.Actions()) != 0 {
		t.Fatalf("%v %v", actions, err)
	}
}

func TestWriteGitOpsSyncWithSourceUnsupported(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "helm.toolkit.fluxcd.io/v2", "kind": "HelmRelease", "metadata": map[string]any{"name": "demo", "namespace": "apps"}, "spec": map[string]any{}}}
	client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), obj)
	_, err := gitops.SyncFluxWithSource(context.Background(), client, "helmrelease", "apps", "demo")
	w := httptest.NewRecorder()
	(&Server{}).writeGitOpsError(w, err, "flux", "sync-with-source", "apps", "demo")
	var body map[string]any
	json.Unmarshal(w.Body.Bytes(), &body)
	if w.Code != http.StatusBadRequest || !strings.Contains(body["error"].(string), "no source reference") {
		t.Fatalf("%d %v", w.Code, body)
	}
	for _, action := range client.Actions() {
		if action.GetVerb() == "patch" {
			t.Fatalf("patched an unsupported sync: %v", action)
		}
	}
}

func TestGitOpsCapabilitiesUnsupportedSyncWithSource(t *testing.T) {
	for _, tc := range []struct {
		name string
		obj  *unstructured.Unstructured
	}{
		{"no source", &unstructured.Unstructured{Object: map[string]any{"apiVersion": "kustomize.toolkit.fluxcd.io/v1", "kind": "Kustomization", "metadata": map[string]any{"name": "demo", "namespace": "apps"}, "spec": map[string]any{}}}},
	} {
		for _, allowed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/allowed=%t", tc.name, allowed), func(t *testing.T) {
				resource := strings.ToLower(tc.obj.GetKind()) + "s"
				actions, err := gitOpsCapabilities(context.Background(), dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), tc.obj), resource, "apps", "demo", func(context.Context, authv1.ResourceAttributes) (bool, error) { return allowed, nil })
				if err != nil {
					t.Fatal(err)
				}
				capability := actions["sync-with-source"]
				if !capability.Unsupported || capability.Allowed != nil || capability.Reason == "" || strings.Contains(capability.Reason, "retrying") {
					t.Fatalf("sync-with-source=%+v", capability)
				}
				if reconcile := actions["reconcile"]; *reconcile.Allowed != allowed {
					t.Fatalf("reconcile=%+v", reconcile)
				}
			})
		}
	}
}

func TestGitOpsCapabilitiesHelmSourceChain(t *testing.T) {
	for _, inline := range []bool{false, true} {
		for _, deniedResource := range []string{"", "helmcharts", "helmrepositories", "helmreleases", "all", "unreadable chart"} {
			t.Run(fmt.Sprintf("inline=%t/deny=%s", inline, deniedResource), func(t *testing.T) {
				spec := map[string]any{"chartRef": map[string]any{"kind": "HelmChart", "name": "shared", "namespace": "charts"}}
				chartName := "shared"
				if inline {
					spec = map[string]any{"chart": map[string]any{"spec": map[string]any{"sourceRef": map[string]any{"kind": "HelmRepository", "name": "repo", "namespace": "charts"}}}}
					chartName = "apps-demo"
				}
				hr := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "helm.toolkit.fluxcd.io/v2", "kind": "HelmRelease", "metadata": map[string]any{"name": "demo", "namespace": "apps"}, "spec": spec, "status": map[string]any{"helmChart": "stale/old-chart"}}}
				chart := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "source.toolkit.fluxcd.io/v1", "kind": "HelmChart", "metadata": map[string]any{"name": chartName, "namespace": "charts"}, "spec": map[string]any{"sourceRef": map[string]any{"kind": "HelmRepository", "name": "repo"}, "suspend": true}}}
				client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), hr, chart)
				if deniedResource == "unreadable chart" {
					client.PrependReactor("get", "helmcharts", func(ktesting.Action) (bool, runtime.Object, error) {
						return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "source.toolkit.fluxcd.io", Resource: "helmcharts"}, chartName, errors.New(`User "alice" cannot get resource "helmcharts"`))
					})
				}
				reviews := map[authv1.ResourceAttributes]int{}
				actions, err := gitOpsCapabilities(context.Background(), client, "helmreleases", "apps", "demo", func(_ context.Context, attrs authv1.ResourceAttributes) (bool, error) {
					reviews[attrs]++
					return deniedResource != "all" && (attrs.Resource != deniedResource || attrs.Verb != "patch") && deniedResource != "unreadable chart", nil
				})
				if err != nil {
					t.Fatal(err)
				}
				sync := actions["sync-with-source"]
				if sync.Unsupported || sync.Allowed == nil || *sync.Allowed != (deniedResource == "") {
					t.Fatalf("sync-with-source=%+v", sync)
				}
				want := []gitOpsPermission{}
				for _, target := range []gitOpsPermission{
					{Group: "helm.toolkit.fluxcd.io", Version: "v2", Resource: "helmreleases", Namespace: "apps", Name: "demo", Kind: "HelmRelease"},
					{Group: "source.toolkit.fluxcd.io", Version: "v1", Resource: "helmcharts", Namespace: "charts", Name: chartName, Kind: "HelmChart", Source: true},
					{Group: "source.toolkit.fluxcd.io", Version: "v1", Resource: "helmrepositories", Namespace: "charts", Name: "repo", Kind: "HelmRepository", Source: true},
				} {
					if deniedResource == "unreadable chart" && target.Resource == "helmrepositories" {
						continue
					}
					if (deniedResource == "all" && target.Resource == "helmrepositories") || (deniedResource == "unreadable chart" && target.Resource == "helmcharts") {
						target.Verb = "get"
						want = append(want, target)
					}
					if deniedResource == "all" || deniedResource == "unreadable chart" || deniedResource == target.Resource {
						target.Verb = "patch"
						want = append(want, target)
					}
				}
				if !slices.Equal(sync.Denied, want) {
					t.Fatalf("denied=%+v, want %+v", sync.Denied, want)
				}
				if deniedResource != "unreadable chart" {
					for _, verb := range []string{"get", "patch"} {
						attrs := authv1.ResourceAttributes{Verb: verb, Group: "source.toolkit.fluxcd.io", Version: "v1", Resource: "helmrepositories", Namespace: "charts", Name: "repo"}
						if reviews[attrs] != 1 {
							t.Fatalf("upstream permission missing: %+v; reviews=%v", attrs, reviews)
						}
					}
				}
				for attrs, count := range reviews {
					if count != 1 {
						t.Errorf("reviewed %+v %d times", attrs, count)
					}
				}
				for _, action := range client.Actions() {
					if action.GetVerb() == "patch" || (action.GetResource().Resource == "helmcharts" && action.(ktesting.GetAction).GetName() != chartName) {
						t.Fatalf("unexpected action: %+v", action)
					}
				}
			})
		}
	}
}

func TestGitOpsCapabilitiesExternalArtifact(t *testing.T) {
	for _, kind := range []string{"Kustomization", "HelmRelease"} {
		t.Run(kind, func(t *testing.T) {
			apiVersion, field := "kustomize.toolkit.fluxcd.io/v1", "sourceRef"
			if kind == "HelmRelease" {
				apiVersion, field = "helm.toolkit.fluxcd.io/v2", "chartRef"
			}
			obj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind, "metadata": map[string]any{"name": "demo", "namespace": "apps"}, "spec": map[string]any{field: map[string]any{"kind": "ExternalArtifact", "name": "artifact"}}}}
			client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), obj)
			actions, err := gitOpsCapabilities(context.Background(), client, kind, "apps", "demo", func(_ context.Context, attrs authv1.ResourceAttributes) (bool, error) {
				if attrs.Resource == "externalartifacts" {
					t.Fatal("ExternalArtifact is not reconciled")
				}
				return true, nil
			})
			if err != nil || actions["sync-with-source"].Allowed == nil || !*actions["sync-with-source"].Allowed || len(client.Actions()) != 1 {
				t.Fatalf("actions=%v err=%v API calls=%v", actions, err, client.Actions())
			}
		})
	}
}

// Flux generates an inline chart's HelmChart. Before it exists, or when its
// read fails for another reason, only sync-with-source is affected.
func TestGitOpsCapabilitiesHelmChartNotReadyAffectsOnlySyncWithSource(t *testing.T) {
	for _, tc := range []struct {
		name        string
		chartErr    error
		unsupported bool
		explicit    bool
	}{
		{name: "not created yet", unsupported: true},
		{name: "explicit chart missing", unsupported: true, explicit: true},
		{name: "read failed", chartErr: apierrors.NewInternalError(errors.New("etcd timeout"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hr := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "helm.toolkit.fluxcd.io/v2", "kind": "HelmRelease",
				"metadata": map[string]any{"name": "web", "namespace": "apps"},
				"spec":     map[string]any{"chart": map[string]any{"spec": map[string]any{"chart": "web", "sourceRef": map[string]any{"kind": "HelmRepository", "name": "repo"}}}},
			}}
			if tc.explicit {
				hr.Object["spec"] = map[string]any{"chartRef": map[string]any{"kind": "HelmChart", "name": "shared", "namespace": "charts"}}
			}
			client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), hr)
			if tc.chartErr != nil {
				client.PrependReactor("get", "helmcharts", func(ktesting.Action) (bool, runtime.Object, error) {
					return true, nil, tc.chartErr
				})
			}
			actions, err := gitOpsCapabilities(context.Background(), client, "helmreleases", "apps", "web", func(context.Context, authv1.ResourceAttributes) (bool, error) {
				return true, nil
			})
			if err != nil {
				t.Fatalf("capabilities failed for the whole object: %v", err)
			}
			for _, action := range []string{"reconcile", "suspend", "resume"} {
				if got := actions[action]; got.Allowed == nil || !*got.Allowed {
					t.Fatalf("%s lost its answer: %+v", action, got)
				}
			}
			sync := actions["sync-with-source"]
			if sync.Allowed != nil || sync.Unsupported != tc.unsupported {
				t.Fatalf("sync-with-source = %+v", sync)
			}
			if tc.explicit && sync.Reason != "HelmChart charts/shared was not found. Check the chart reference and that the object exists." {
				t.Fatalf("explicit chart reason = %q", sync.Reason)
			}
			if tc.unsupported && !tc.explicit && !strings.Contains(sync.Reason, "Flux hasn't created HelmChart apps/apps-web yet") {
				t.Fatalf("missing chart reason = %q", sync.Reason)
			}
			if !tc.unsupported && sync.Reason != unknownPermissionReason {
				t.Fatalf("failed read reason = %q", sync.Reason)
			}
		})
	}
}

func TestGitOpsCapabilitiesUsesServedFluxVersion(t *testing.T) {
	discovery := fakeclientset.NewSimpleClientset().Discovery().(*fakediscovery.FakeDiscovery)
	discovery.Resources = []*metav1.APIResourceList{{
		GroupVersion: "source.toolkit.fluxcd.io/v1beta2",
		APIResources: []metav1.APIResource{
			{Name: "ocirepositories", Kind: "OCIRepository", Namespaced: true, Verbs: metav1.Verbs{"get", "list", "watch", "patch"}},
		},
	}}
	restore, err := k8s.SetTestResourceDiscovery(discovery)
	if err != nil {
		t.Fatal(err)
	}
	defer restore()
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "source.toolkit.fluxcd.io/v1beta2", "kind": "OCIRepository",
		"metadata": map[string]any{"name": "repo", "namespace": "sources"},
	}}
	client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), obj)
	calls := 0
	actions, err := gitOpsCapabilities(context.Background(), client, "ocirepositories", "sources", "repo", func(_ context.Context, attrs authv1.ResourceAttributes) (bool, error) {
		calls++
		if attrs.Version != "v1beta2" {
			t.Errorf("SAR version = %q, want served v1beta2", attrs.Version)
		}
		return attrs.Version == "v1beta2", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("review calls = %d, want 1", calls)
	}
	for action, capability := range actions {
		if capability.Allowed == nil || !*capability.Allowed {
			t.Errorf("%s = %+v", action, capability)
		}
	}
}

func TestGitOpsCapabilitiesSveltos(t *testing.T) {
	for _, scope := range []struct {
		kind     string
		canon    string
		resource string
		ns       string
		wantNS   string
	}{
		{kind: "clusterprofiles", canon: "ClusterProfile", resource: "clusterprofiles", ns: "_", wantNS: ""},
		{kind: "profiles", canon: "Profile", resource: "profiles", ns: "fleet", wantNS: "fleet"},
	} {
		for _, tc := range []struct {
			name    string
			getOK   bool
			patchOK bool
			err     error
		}{
			{"allowed", true, true, nil},
			{"patch denied", true, false, nil},
			{"both denied", false, false, nil},
			{"review failed", false, false, errors.New("offline")},
		} {
			t.Run(scope.canon+"/"+tc.name, func(t *testing.T) {
				calls := 0
				actions, err := gitOpsCapabilities(context.Background(), nil, scope.kind, scope.ns, "platform", func(_ context.Context, a authv1.ResourceAttributes) (bool, error) {
					calls++
					if a.Group != gitops.SveltosConfigGroup || a.Version != "v1beta1" || a.Resource != scope.resource || a.Namespace != scope.wantNS || a.Name != "platform" || (a.Verb != "get" && a.Verb != "patch") {
						t.Fatalf("wrong SAR: %+v", a)
					}
					if tc.err != nil {
						return false, tc.err
					}
					if a.Verb == "get" {
						return tc.getOK, nil
					}
					return tc.patchOK, nil
				})
				if err != nil {
					t.Fatal(err)
				}
				if calls != 2 || len(actions) != 2 {
					t.Fatalf("calls=%d actions=%+v", calls, actions)
				}
				for _, action := range []string{"pause", "resume"} {
					cap := actions[action]
					if tc.err != nil {
						if cap.Allowed != nil || cap.Reason == "" {
							t.Errorf("%s = %+v, want unknown reason", action, cap)
						}
						continue
					}
					wantAllowed := tc.getOK && tc.patchOK
					if cap.Allowed == nil || *cap.Allowed != wantAllowed {
						t.Errorf("%s allowed = %v, want %v", action, cap.Allowed, wantAllowed)
					}
					if !wantAllowed {
						wantDenied := 0
						if !tc.getOK {
							wantDenied++
						}
						if !tc.patchOK {
							wantDenied++
						}
						if len(cap.Denied) != wantDenied {
							t.Errorf("%s denied = %+v, want %d", action, cap.Denied, wantDenied)
						}
					}
				}
			})
		}
	}
}

func TestGitOpsCapabilitiesSveltosUsesServedVersionAndValidatesScope(t *testing.T) {
	discovery := fakeclientset.NewSimpleClientset().Discovery().(*fakediscovery.FakeDiscovery)
	discovery.Resources = []*metav1.APIResourceList{{
		GroupVersion: "config.projectsveltos.io/v1",
		APIResources: []metav1.APIResource{
			{Name: "clusterprofiles", Kind: "ClusterProfile", Namespaced: false, Verbs: metav1.Verbs{"get", "list", "watch", "patch"}},
			{Name: "profiles", Kind: "Profile", Namespaced: true, Verbs: metav1.Verbs{"get", "list", "watch", "patch"}},
		},
	}}
	restore, err := k8s.SetTestResourceDiscovery(discovery)
	if err != nil {
		t.Fatal(err)
	}
	defer restore()

	actions, err := gitOpsCapabilities(context.Background(), nil, "clusterprofiles", "_", "platform", func(_ context.Context, attrs authv1.ResourceAttributes) (bool, error) {
		if attrs.Version != "v1" || attrs.Namespace != "" {
			t.Errorf("SAR = %+v, want served version v1 with empty namespace", attrs)
		}
		return true, nil
	})
	if err != nil || !*actions["pause"].Allowed || !*actions["resume"].Allowed {
		t.Fatalf("actions=%+v err=%v", actions, err)
	}

	client := newInMemoryK8sClient(t, func(r *http.Request) (*http.Response, error) {
		var review authv1.SelfSubjectAccessReview
		if err := json.NewDecoder(r.Body).Decode(&review); err != nil {
			t.Errorf("decode review: %v", err)
			return nil, err
		}
		review.TypeMeta = metav1.TypeMeta{APIVersion: "authorization.k8s.io/v1", Kind: "SelfSubjectAccessReview"}
		review.Status.Allowed = review.Spec.ResourceAttributes != nil && review.Spec.ResourceAttributes.Verb == "get"
		b, _ := json.Marshal(review)
		return jsonHTTPResponse(http.StatusCreated, string(b)), nil
	})
	previousClient := k8s.SetTestClient(client)
	defer k8s.SetTestClient(previousClient)
	previousConn := k8s.GetConnectionStatus()
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
	defer k8s.PublishTestConnectionStatus(previousConn)
	srv := New(Config{DevMode: true})
	t.Cleanup(srv.Stop)

	for _, bad := range []string{
		"/api/gitops/capabilities/clusterprofiles/fleet/platform",
		"/api/gitops/capabilities/profiles/_/platform",
	} {
		rec := serve(srv, http.MethodGet, bad, "")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET %s status = %d, want 400: %s", bad, rec.Code, rec.Body)
		}
	}

	rec := serve(srv, http.MethodGet, "/api/gitops/capabilities/clusterprofiles/_/platform", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET capabilities status = %d: %s", rec.Code, rec.Body)
	}
	var payload struct {
		Actions map[string]gitOpsActionCapability `json:"actions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Actions["pause"].Allowed == nil || *payload.Actions["pause"].Allowed || len(payload.Actions["pause"].Denied) != 1 || payload.Actions["pause"].Denied[0].Verb != "patch" {
		t.Fatalf("pause capability = %+v, want patch denied", payload.Actions["pause"])
	}
}
