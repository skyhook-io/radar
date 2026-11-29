package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	authv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	fakediscovery "k8s.io/client-go/discovery/fake"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	fakeclientset "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	ktesting "k8s.io/client-go/testing"
)

type accessRoundTripFunc func(*http.Request) (*http.Response, error)

func (f accessRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestResourceActionAccessUsesExactPermissionsForAllActions(t *testing.T) {
	reg := resourceactions.Default()

	cases := []struct {
		actionID pkgactions.ActionID
		want     []authv1.ResourceAttributes
	}{
		{
			pkgactions.ActionDeploymentScale,
			[]authv1.ResourceAttributes{
				{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout", Verb: "get"},
				{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout", Verb: "patch"},
			},
		},
		{
			pkgactions.ActionDeploymentSetContainerResources,
			[]authv1.ResourceAttributes{
				{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout", Verb: "get"},
				{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout", Verb: "patch"},
			},
		},
		{
			pkgactions.ActionStatefulSetScale,
			[]authv1.ResourceAttributes{
				{Group: "apps", Version: "v1", Resource: "statefulsets", Namespace: "prod", Name: "checkout", Verb: "get"},
				{Group: "apps", Version: "v1", Resource: "statefulsets", Namespace: "prod", Name: "checkout", Verb: "patch"},
			},
		},
		{
			pkgactions.ActionRolloutScale,
			[]authv1.ResourceAttributes{
				{Group: "argoproj.io", Version: "v1alpha1", Resource: "rollouts", Namespace: "prod", Name: "checkout", Verb: "get"},
				{Group: "argoproj.io", Version: "v1alpha1", Resource: "rollouts", Namespace: "prod", Name: "checkout", Verb: "patch"},
			},
		},
		{
			pkgactions.ActionDeploymentPause,
			[]authv1.ResourceAttributes{
				{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout", Verb: "get"},
				{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout", Verb: "patch"},
			},
		},
		{
			pkgactions.ActionDeploymentResume,
			[]authv1.ResourceAttributes{
				{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout", Verb: "get"},
				{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout", Verb: "patch"},
			},
		},
		{
			pkgactions.ActionCronJobSuspend,
			[]authv1.ResourceAttributes{
				{Group: "batch", Version: "v1", Resource: "cronjobs", Namespace: "prod", Name: "checkout", Verb: "get"},
				{Group: "batch", Version: "v1", Resource: "cronjobs", Namespace: "prod", Name: "checkout", Verb: "patch"},
			},
		},
		{
			pkgactions.ActionCronJobResume,
			[]authv1.ResourceAttributes{
				{Group: "batch", Version: "v1", Resource: "cronjobs", Namespace: "prod", Name: "checkout", Verb: "get"},
				{Group: "batch", Version: "v1", Resource: "cronjobs", Namespace: "prod", Name: "checkout", Verb: "patch"},
			},
		},
		{
			pkgactions.ActionDeploymentRestart,
			[]authv1.ResourceAttributes{
				{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout", Verb: "get"},
				{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout", Verb: "patch"},
			},
		},
		{
			pkgactions.ActionStatefulSetRestart,
			[]authv1.ResourceAttributes{
				{Group: "apps", Version: "v1", Resource: "statefulsets", Namespace: "prod", Name: "checkout", Verb: "get"},
				{Group: "apps", Version: "v1", Resource: "statefulsets", Namespace: "prod", Name: "checkout", Verb: "patch"},
			},
		},
		{
			pkgactions.ActionDaemonSetRestart,
			[]authv1.ResourceAttributes{
				{Group: "apps", Version: "v1", Resource: "daemonsets", Namespace: "prod", Name: "checkout", Verb: "get"},
				{Group: "apps", Version: "v1", Resource: "daemonsets", Namespace: "prod", Name: "checkout", Verb: "patch"},
			},
		},
		{
			pkgactions.ActionRolloutRestart,
			[]authv1.ResourceAttributes{
				{Group: "argoproj.io", Version: "v1alpha1", Resource: "rollouts", Namespace: "prod", Name: "checkout", Verb: "get"},
				{Group: "argoproj.io", Version: "v1alpha1", Resource: "rollouts", Namespace: "prod", Name: "checkout", Verb: "patch"},
			},
		},
		{
			pkgactions.ActionDeploymentSetPodTemplateLabel,
			[]authv1.ResourceAttributes{
				{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout", Verb: "get"},
				{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout", Verb: "patch"},
				{Group: "", Version: "v1", Resource: "services", Namespace: "prod", Verb: "list"},
			},
		},
		{
			pkgactions.ActionServiceSetSelectorLabel,
			[]authv1.ResourceAttributes{
				{Group: "", Version: "v1", Resource: "services", Namespace: "prod", Name: "checkout", Verb: "get"},
				{Group: "", Version: "v1", Resource: "services", Namespace: "prod", Name: "checkout", Verb: "patch"},
				{Group: "", Version: "v1", Resource: "pods", Namespace: "prod", Verb: "list"},
				{Group: "discovery.k8s.io", Version: "v1", Resource: "endpointslices", Namespace: "prod", Verb: "list"},
			},
		},
		{
			pkgactions.ActionDeploymentRollback,
			[]authv1.ResourceAttributes{
				{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout", Verb: "get"},
				{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout", Verb: "patch"},
				{Group: "apps", Version: "v1", Resource: "replicasets", Namespace: "prod", Verb: "list"},
			},
		},
		{
			pkgactions.ActionCronJobTrigger,
			[]authv1.ResourceAttributes{
				{Group: "batch", Version: "v1", Resource: "cronjobs", Namespace: "prod", Name: "checkout", Verb: "get"},
				{Group: "batch", Version: "v1", Resource: "jobs", Namespace: "prod", Verb: "create"},
			},
		},
		{
			pkgactions.ActionPodEvict,
			[]authv1.ResourceAttributes{
				{Group: "", Version: "v1", Resource: "pods", Namespace: "prod", Name: "checkout", Verb: "get"},
				{Group: "", Version: "v1", Resource: "pods", Subresource: "eviction", Namespace: "prod", Name: "checkout", Verb: "create"},
			},
		},
	}

	if len(cases) != len(reg.ReviewedActionIDs()) {
		t.Fatalf("test cases cover %d actions, registry has %d", len(cases), len(reg.ReviewedActionIDs()))
	}

	for _, tc := range cases {
		t.Run(string(tc.actionID), func(t *testing.T) {
			client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
			var got []authv1.ResourceAttributes
			client.PrependReactor("create", "selfsubjectaccessreviews", func(a ktesting.Action) (bool, runtime.Object, error) {
				if a.GetNamespace() != "" || a.GetResource() != authv1.SchemeGroupVersion.WithResource("selfsubjectaccessreviews") {
					t.Fatal(a)
				}
				req := a.(ktesting.CreateAction).GetObject().(*unstructured.Unstructured)
				var review authv1.SelfSubjectAccessReview
				if err := runtime.DefaultUnstructuredConverter.FromUnstructured(req.Object, &review); err != nil {
					t.Fatal(err)
				}
				got = append(got, *review.Spec.ResourceAttributes)
				if review.Spec.ResourceAttributes.Verb == "list" {
					_, named, err := unstructured.NestedString(req.Object, "spec", "resourceAttributes", "name")
					if err != nil || named {
						t.Fatalf("list authorization must be namespace-wide: %v", req.Object)
					}
				}
				req.Object["status"] = map[string]any{"allowed": true}
				return true, req, nil
			})
			entry, ok := reg.LookupByID(tc.actionID)
			if !ok {
				t.Fatalf("missing entry %q", tc.actionID)
			}
			if verdict := checkResourceActionAccess(t.Context(), client, nil, entry, "prod", "checkout"); verdict != pkgactions.AccessAllowed {
				t.Fatalf("verdict = %q, want allowed", verdict)
			}
			if !reflect.DeepEqual(got, tc.want) || len(client.Actions()) != len(tc.want) {
				t.Fatalf("SSAR checks = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestResourceActionAccessIncompleteSelectorNarrowedAndLiveGVR(t *testing.T) {
	reg := resourceactions.Default()

	t.Run("incomplete and contradictory SSAR statuses fail closed to unknown while known denials return denied", func(t *testing.T) {
		allowed := map[string]any{"allowed": true}
		denied := map[string]any{"allowed": false}
		entry, _ := reg.LookupByID(pkgactions.ActionDeploymentRestart)
		for _, tc := range []struct {
			name       string
			get, patch map[string]any
			want       pkgactions.AccessVerdict
		}{
			{"patch forbidden", allowed, denied, pkgactions.AccessDenied},
			{"explicit denial", allowed, map[string]any{"allowed": false, "denied": true}, pkgactions.AccessDenied},
			{"empty status", allowed, map[string]any{}, pkgactions.AccessUnknown},
			{"contradiction", allowed, map[string]any{"allowed": true, "denied": true}, pkgactions.AccessUnknown},
			{"evaluation incomplete", allowed, map[string]any{"allowed": true, "evaluationError": "missing authorizer"}, pkgactions.AccessUnknown},
			{"review API unavailable", nil, allowed, pkgactions.AccessUnknown},
			{"known denial despite unavailable other review", nil, denied, pkgactions.AccessDenied},
		} {
			t.Run(tc.name, func(t *testing.T) {
				client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
				client.PrependReactor("create", "selfsubjectaccessreviews", func(a ktesting.Action) (bool, runtime.Object, error) {
					q := a.(ktesting.CreateAction).GetObject().(*unstructured.Unstructured)
					verb, _, _ := unstructured.NestedString(q.Object, "spec", "resourceAttributes", "verb")
					state := tc.patch
					if verb == "get" {
						state = tc.get
					}
					if state == nil {
						return true, nil, errors.New("self-review unavailable")
					}
					q.Object["status"] = state
					return true, q, nil
				})
				if got := checkResourceActionAccess(context.Background(), client, nil, entry, "prod", "checkout"); got != tc.want {
					t.Fatalf("access = %q, want %q", got, tc.want)
				}
			})
		}
	})

	t.Run("selector-narrowed list denial yields unknown for Service selector while Deployment service list denial yields denied", func(t *testing.T) {
		svcEntry, ok := reg.LookupByID(pkgactions.ActionServiceSetSelectorLabel)
		if !ok {
			t.Fatal("missing Service selector action")
		}
		depEntry, ok := reg.LookupByID(pkgactions.ActionDeploymentSetPodTemplateLabel)
		if !ok {
			t.Fatal("missing Deployment pod template label action")
		}
		for _, tc := range []struct {
			entry                  resourceactions.Entry
			denyVerb, denyResource string
			want                   pkgactions.AccessVerdict
		}{
			{svcEntry, "list", "pods", pkgactions.AccessUnknown},
			{svcEntry, "list", "endpointslices", pkgactions.AccessUnknown},
			{svcEntry, "patch", "services", pkgactions.AccessDenied},
			{svcEntry, "get", "services", pkgactions.AccessDenied},
			{depEntry, "list", "services", pkgactions.AccessDenied},
			{depEntry, "patch", "deployments", pkgactions.AccessDenied},
		} {
			client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
			client.PrependReactor("create", "selfsubjectaccessreviews", func(a ktesting.Action) (bool, runtime.Object, error) {
				q := a.(ktesting.CreateAction).GetObject().(*unstructured.Unstructured)
				verb, _, _ := unstructured.NestedString(q.Object, "spec", "resourceAttributes", "verb")
				res, _, _ := unstructured.NestedString(q.Object, "spec", "resourceAttributes", "resource")
				q.Object["status"] = map[string]any{"allowed": !(verb == tc.denyVerb && res == tc.denyResource)}
				return true, q, nil
			})
			if got := checkResourceActionAccess(t.Context(), client, nil, tc.entry, "prod", "checkout"); got != tc.want {
				t.Errorf("%s deny %s/%s: access=%q, want %q", tc.entry.Spec.ID, tc.denyVerb, tc.denyResource, got, tc.want)
			}
		}
	})

	t.Run("live GVR resolution resolves dynamic-version target and auxiliary CRDs", func(t *testing.T) {
		fakeDisc := fakeclientset.NewSimpleClientset().Discovery().(*fakediscovery.FakeDiscovery)
		fakeDisc.Resources = []*metav1.APIResourceList{{
			GroupVersion: "example.io/v1beta2",
			APIResources: []metav1.APIResource{
				{Name: "widgets", Kind: "Widget", Namespaced: true, Verbs: metav1.Verbs{"get", "patch"}},
				{Name: "widgetpolicies", Kind: "WidgetPolicy", Namespaced: false, Verbs: metav1.Verbs{"list"}},
			},
		}}
		restore, err := k8s.SetTestResourceDiscovery(fakeDisc)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(restore)
		disc := k8s.GetResourceDiscovery()
		dynEntry := resourceactions.Entry{
			Spec: pkgactions.Spec{
				ID:         "example.io/Widget/tune",
				Key:        pkgactions.ActionKey{Group: "example.io", Kind: "Widget", Action: "tune"},
				Target:     pkgactions.TargetResource{Group: "example.io", Kind: "Widget", Resource: "widgets", Scope: pkgactions.ScopeNamespaced},
				Reviewable: true,
				PreviewPermissions: []pkgactions.Permission{
					{Group: "example.io", Resource: "widgets", Verb: "get"},
					{Group: "example.io", Resource: "widgetpolicies", Verb: "list"},
				},
				ExecutePermissions: []pkgactions.Permission{
					{Group: "example.io", Resource: "widgets", Verb: "patch"},
				},
			},
		}
		// Without discovery, unresolved dynamic CRD fails closed to unknown.
		if checks, ok := resourceActionAccessChecks(dynEntry, nil, "prod", "w-1"); ok || len(checks) != 0 {
			t.Fatalf("expected unresolved dynamic CRD without discovery, got %+v %v", checks, ok)
		}
		// With live discovery, both target CRD and cluster-scoped auxiliary CRD resolve cleanly.
		checks, ok := resourceActionAccessChecks(dynEntry, disc, "prod", "w-1")
		if !ok || len(checks) != 3 {
			t.Fatalf("checks = %+v (ok=%v), want 3", checks, ok)
		}
		wantAttrs := []authv1.ResourceAttributes{
			{Group: "example.io", Version: "v1beta2", Resource: "widgets", Namespace: "prod", Name: "w-1", Verb: "get"},
			{Group: "example.io", Version: "v1beta2", Resource: "widgets", Namespace: "prod", Name: "w-1", Verb: "patch"},
			{Group: "example.io", Version: "v1beta2", Resource: "widgetpolicies", Namespace: "", Name: "", Verb: "list"},
		}
		for i, want := range wantAttrs {
			if !reflect.DeepEqual(checks[i].attributes, want) {
				t.Errorf("check[%d] = %#v, want %#v", i, checks[i].attributes, want)
			}
		}
	})
}

func TestResourceActionAccessMountedRouteIsolationEvictionAndAdvisoryBoundary(t *testing.T) {
	_, shared := reviewedRestartRouter(t, reviewedDeployment())
	var (
		users  []string
		checks []authv1.ResourceAttributes
	)
	cfg := &rest.Config{
		Host: "https://k8s.test",
		Transport: accessRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.Method != http.MethodPost || r.URL.Path != "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews" {
				t.Errorf("unexpected Kubernetes request: %s %s", r.Method, r.URL.Path)
			}
			u := r.Header.Get("Impersonate-User")
			users = append(users, u)
			if u == "operator" && !slices.Contains(r.Header.Values("Impersonate-Group"), "operators") {
				t.Error("review lost the caller's authenticated groups")
			}
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatal(err)
			}
			var review authv1.SelfSubjectAccessReview
			if err := json.Unmarshal(body, &review); err != nil {
				t.Fatal(err)
			}
			attr := *review.Spec.ResourceAttributes
			checks = append(checks, attr)

			// Grant operator everything in "prod", deny "other-ns", and deny pods/eviction for "evict-denied".
			allowed := false
			switch u {
			case "operator":
				allowed = attr.Namespace == "prod"
			case "evict-denied":
				allowed = attr.Namespace == "prod" && !(attr.Resource == "pods" && attr.Subresource == "eviction" && attr.Verb == "create")
			case "limited-list":
				allowed = attr.Namespace == "prod" && attr.Verb != "list"
			case "observer":
				allowed = false
			}
			respBody, _ := json.Marshal(map[string]any{
				"kind":       "SelfSubjectAccessReview",
				"apiVersion": "authorization.k8s.io/v1",
				"status":     map[string]any{"allowed": allowed},
			})
			return &http.Response{
				StatusCode: http.StatusCreated,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(bytes.NewReader(respBody)),
			}, nil
		}),
	}
	connID, err := k8s.InstallTestServingConnection("access-routes", cfg, shared, appsDiscovery())
	if err != nil {
		t.Fatal(err)
	}

	router := chi.NewRouter()
	(&Server{listenAddress: "0.0.0.0", authConfig: auth.Config{Mode: "proxy", Secret: "test-secret"}}).setupAppRoutes(router)
	as := func(user string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Header.Set("X-Forwarded-User", user)
			r.Header.Set("X-Forwarded-Groups", "operators")
			router.ServeHTTP(w, r)
		})
	}

	// 1. Typed actions (eviction, rollback, trigger) and scalar actions all work through /api/resource-actions/access.
	for _, tc := range []struct {
		user       string
		actionID   pkgactions.ActionID
		ns, name   string
		wantAccess pkgactions.AccessVerdict
		wantChecks int
	}{
		{"operator", pkgactions.ActionDeploymentScale, "prod", "web", pkgactions.AccessAllowed, 2},
		{"operator", pkgactions.ActionDeploymentSetContainerResources, "prod", "web", pkgactions.AccessAllowed, 2},
		{"operator", pkgactions.ActionDeploymentSetPodTemplateLabel, "prod", "web", pkgactions.AccessAllowed, 3},
		{"operator", pkgactions.ActionServiceSetSelectorLabel, "prod", "web", pkgactions.AccessAllowed, 4},
		{"limited-list", pkgactions.ActionDeploymentSetPodTemplateLabel, "prod", "web", pkgactions.AccessDenied, 3},
		{"limited-list", pkgactions.ActionServiceSetSelectorLabel, "prod", "web", pkgactions.AccessUnknown, 4},
		{"operator", pkgactions.ActionDeploymentRollback, "prod", "web", pkgactions.AccessAllowed, 3},
		{"operator", pkgactions.ActionCronJobTrigger, "prod", "nightly", pkgactions.AccessAllowed, 2},
		{"operator", pkgactions.ActionPodEvict, "prod", "web-0", pkgactions.AccessAllowed, 2},
		// Exact namespace check: operator denied in other-ns.
		{"operator", pkgactions.ActionPodEvict, "other-ns", "web-0", pkgactions.AccessDenied, 1},
		// Exact subresource check: user with pods:get but without pods/eviction:create is denied!
		{"evict-denied", pkgactions.ActionPodEvict, "prod", "web-0", pkgactions.AccessDenied, 2},
		// Observer denied even though the action is registered in the registry (no permission inferred from registry membership!).
		{"observer", pkgactions.ActionDeploymentPause, "prod", "web", pkgactions.AccessDenied, 1},
	} {
		before := len(checks)
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/resource-actions/access", strings.NewReader(
			`{"actionId":"`+string(tc.actionID)+`","target":{"namespace":"`+tc.ns+`","name":"`+tc.name+`"},"requireUserIdentity":true}`,
		))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		as(tc.user).ServeHTTP(w, req)
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("%s %s: status=%d cache-control=%q body=%s", tc.user, tc.actionID, w.Code, w.Header().Get("Cache-Control"), w.Body.String())
		}
		resp, err := pkgactions.DecodeActionAccessResponse(w.Body.Bytes())
		if err != nil {
			t.Fatalf("%s %s decode: %v", tc.user, tc.actionID, err)
		}
		if resp.ActionID != tc.actionID || resp.Access != tc.wantAccess {
			t.Fatalf("%s %s: resp=%+v, want access=%q", tc.user, tc.actionID, resp, tc.wantAccess)
		}
		if len(checks)-before != tc.wantChecks {
			t.Fatalf("%s %s: SSAR count=%d (%+v), want %d", tc.user, tc.actionID, len(checks)-before, checks[before:], tc.wantChecks)
		}
	}

	// Verify eviction specifically checked pods/eviction subresource with exact Pod name.
	var sawEvictionSubresource bool
	for _, c := range checks {
		if c.Group == "" && c.Resource == "pods" && c.Subresource == "eviction" && c.Verb == "create" && c.Namespace == "prod" && c.Name == "web-0" {
			sawEvictionSubresource = true
			break
		}
	}
	if !sawEvictionSubresource {
		t.Fatalf("missing exact pods/eviction subresource SSAR in %+v", checks)
	}

	// 2. Rejections (noncanonical IDs, unsupported actions, review on access, bad params, non-human caller with requireUserIdentity, stale connection) never reach K8s.
	beforeRejects := len(checks)
	token := strings.Repeat("ab", 32)
	for _, tc := range []struct {
		user, body string
		wantCode   int
	}{
		{"operator", `{"actionId":"apps/Deployment/set-images","target":{"namespace":"prod","name":"web"}}`, http.StatusBadRequest},
		{"operator", `{"actionId":"core/Node/cordon","target":{"name":"node-1"}}`, http.StatusBadRequest},
		{"operator", `{"actionId":"apps/Deployment/SCALE","target":{"namespace":"prod","name":"web"}}`, http.StatusBadRequest},
		{"operator", `{"actionId":"apps/Deployment/pause","target":{"namespace":"prod","name":"web"},"review":{"uid":"u","token":"` + token + `"}}`, http.StatusBadRequest},
		{"operator", `{"actionId":"core/Pod/evict","target":{"namespace":"prod","name":"web-0"},"parameters":{}}`, http.StatusBadRequest},
		{"operator", `{"actionId":"apps/Deployment/scale","target":{"namespace":"prod","name":"web"},"parameters":{"replicas":-1}}`, http.StatusBadRequest},
		{"operator", `{"actionId":"apps/Deployment/pause","target":{"namespace":"prod","name":"web"},"user":"someone-else"}`, http.StatusBadRequest},
		{"operator", `{"actionId":"apps/Deployment/pause","actionId":"apps/Deployment/resume","target":{"namespace":"prod","name":"web"}}`, http.StatusBadRequest},
		{"radar:ai:org", `{"actionId":"apps/Deployment/pause","target":{"namespace":"prod","name":"web"},"requireUserIdentity":true}`, http.StatusForbidden},
		{"system:serviceaccount:prod:agent", `{"actionId":"apps/Deployment/pause","target":{"namespace":"prod","name":"web"},"requireUserIdentity":true}`, http.StatusForbidden},
	} {
		code, _, _ := requestUnifiedAction(t, as(tc.user), "access", tc.body)
		if code != tc.wantCode {
			t.Errorf("access %+v: got %d, want %d", tc, code, tc.wantCode)
		}
	}

	// Stale X-Radar-Connection -> 409 before touching K8s.
	{
		code, _, out := requestUnifiedAction(t, as("operator"), "access",
			`{"actionId":"apps/Deployment/scale","target":{"namespace":"prod","name":"web"}}`,
			func(r *http.Request) { r.Header.Set(connectionHeader, connID+"-stale") },
		)
		if code != http.StatusConflict || out["error_code"] != errCodeContextChanged {
			t.Fatalf("stale connection access: %d %v", code, out)
		}
	}

	// Standalone router with requireUserIdentity: true fails 403; standalone without requireUserIdentity uses active connection cleanly.
	{
		standalone := chi.NewRouter()
		(&Server{}).setupAppRoutes(standalone)
		code, _, out := requestUnifiedAction(t, standalone, "access", `{"actionId":"apps/Deployment/pause","target":{"namespace":"prod","name":"web"},"requireUserIdentity":true}`)
		if code != http.StatusForbidden || out["error_code"] != "workload_action_user_required" {
			t.Fatalf("standalone requireUserIdentity=true: got %d %v, want 403", code, out)
		}
	}

	if len(checks) != beforeRejects {
		t.Fatalf("rejected requests reached Kubernetes: %+v", checks[beforeRejects:])
	}

	// 3. Custom server registry governs live access availability (unregistered action fails 400).
	customReg := resourceactions.NewRegistry()
	scaleEntry, _ := resourceactions.Default().LookupByID(pkgactions.ActionDeploymentScale)
	if err := customReg.Register(scaleEntry); err != nil {
		t.Fatal(err)
	}
	customRouter := chi.NewRouter()
	(&Server{
		listenAddress:  "0.0.0.0",
		authConfig:     auth.Config{Mode: "proxy", Secret: "test-secret"},
		actionRegistry: customReg,
	}).setupAppRoutes(customRouter)
	asCustom := func(user string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Header.Set("X-Forwarded-User", user)
			r.Header.Set("X-Forwarded-Groups", "operators")
			customRouter.ServeHTTP(w, r)
		})
	}
	if code, _, out := requestUnifiedAction(t, asCustom("operator"), "access", `{"actionId":"apps/Deployment/scale","target":{"namespace":"prod","name":"web"}}`); code != http.StatusOK || out["access"] != "allowed" {
		t.Fatalf("custom registry scale: %d %v", code, out)
	}
	if code, _, _ := requestUnifiedAction(t, asCustom("operator"), "access", `{"actionId":"apps/Deployment/pause","target":{"namespace":"prod","name":"web"}}`); code != http.StatusBadRequest {
		t.Fatalf("custom registry unregistered pause: got %d, want 400", code)
	}

	// 4. Missing base REST config fails closed to "unknown" and never touches shared client.
	if _, err := k8s.InstallTestServingConnection("access-no-config", nil, shared, appsDiscovery()); err != nil {
		t.Fatal(err)
	}
	if code, _, out := requestUnifiedAction(t, as("operator"), "access", `{"actionId":"apps/Deployment/scale","target":{"namespace":"prod","name":"web"}}`); code != http.StatusOK || out["access"] != "unknown" {
		t.Fatalf("missing config fail-closed: %d %v", code, out)
	}
	if len(shared.Actions()) != 0 {
		t.Fatalf("shared dynamic client was called: %v", shared.Actions())
	}
	if len(users) == 0 {
		t.Fatal("expected impersonated SSAR calls")
	}
}
