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
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/rest"
	ktesting "k8s.io/client-go/testing"
)

type accessRoundTripFunc func(*http.Request) (*http.Response, error)

func (f accessRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func resolveAccessTestEntry(t *testing.T, route pkgactions.ReviewRoute, kind, action string) resourceactions.Entry {
	t.Helper()
	group := ""
	hasGroup := route == pkgactions.ReviewRouteService
	entry, ok := resolveReviewedActionAccessEntry(resourceactions.Default(), route, group, hasGroup, kind, action)
	if !ok {
		t.Fatalf("failed to resolve %s %s/%s", route, kind, action)
	}
	return entry
}

func TestReviewedActionAccessUsesActualPermissions(t *testing.T) {
	for _, tc := range []struct {
		route                                  pkgactions.ReviewRoute
		kind, action, group, version, resource string
		lists                                  []authv1.ResourceAttributes
	}{
		{pkgactions.ReviewRouteScalar, "Deployment", "scale", "apps", "v1", "deployments", nil},
		{pkgactions.ReviewRouteScalar, "StatefulSet", "scale", "apps", "v1", "statefulsets", nil},
		{pkgactions.ReviewRouteScalar, "Rollout", "scale", "argoproj.io", "v1alpha1", "rollouts", nil},
		{pkgactions.ReviewRouteScalar, "Deployment", "pause", "apps", "v1", "deployments", nil},
		{pkgactions.ReviewRouteScalar, "Deployment", "resume", "apps", "v1", "deployments", nil},
		{pkgactions.ReviewRouteScalar, "Deployment", "restart", "apps", "v1", "deployments", nil},
		{pkgactions.ReviewRouteScalar, "StatefulSet", "restart", "apps", "v1", "statefulsets", nil},
		{pkgactions.ReviewRouteScalar, "DaemonSet", "restart", "apps", "v1", "daemonsets", nil},
		{pkgactions.ReviewRouteScalar, "Rollout", "restart", "argoproj.io", "v1alpha1", "rollouts", nil},
		{pkgactions.ReviewRouteScalar, "Deployment", "setContainerResources", "apps", "v1", "deployments", nil},
		{pkgactions.ReviewRouteScalar, "Deployment", "setPodTemplateLabel", "apps", "v1", "deployments", []authv1.ResourceAttributes{{Version: "v1", Resource: "services", Namespace: "prod", Verb: "list"}}},
		{pkgactions.ReviewRouteService, "Service", "setServiceSelectorLabel", "", "v1", "services", []authv1.ResourceAttributes{{Version: "v1", Resource: "pods", Namespace: "prod", Verb: "list"}, {Group: "discovery.k8s.io", Version: "v1", Resource: "endpointslices", Namespace: "prod", Verb: "list"}}},
		{pkgactions.ReviewRouteScalar, "CronJob", "suspend", "batch", "v1", "cronjobs", nil},
		{pkgactions.ReviewRouteScalar, "CronJob", "resume", "batch", "v1", "cronjobs", nil},
	} {
		t.Run(tc.kind+"/"+tc.action, func(t *testing.T) {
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
			entry := resolveAccessTestEntry(t, tc.route, tc.kind, tc.action)
			if gotAccess := reviewedActionAccess(t.Context(), client, entry, "prod", "checkout"); gotAccess != "allowed" {
				t.Fatal(gotAccess)
			}
			want := []authv1.ResourceAttributes{
				{Group: tc.group, Version: tc.version, Resource: tc.resource, Namespace: "prod", Name: "checkout", Verb: "get"},
				{Group: tc.group, Version: tc.version, Resource: tc.resource, Namespace: "prod", Name: "checkout", Verb: "patch"},
			}
			want = append(want, tc.lists...)
			if !reflect.DeepEqual(got, want) || len(client.Actions()) != len(want) {
				t.Fatalf("requests=%#v, want=%#v", got, want)
			}
		})
	}
}

func TestReviewedActionAccessChecksPreservesSubresourceAndCollectionScope(t *testing.T) {
	reg := resourceactions.Default()

	podEvict, ok := reg.LookupByID(pkgactions.ActionPodEvict)
	if !ok {
		t.Fatal("missing core/Pod/evict entry")
	}
	gotPod, ok := reviewedActionAccessChecks(podEvict, "prod", "web-0")
	if !ok {
		t.Fatal("reviewedActionAccessChecks failed for core/Pod/evict")
	}
	wantPod := []authv1.ResourceAttributes{
		{Group: "", Version: "v1", Resource: "pods", Namespace: "prod", Name: "web-0", Verb: "get"},
		{Group: "", Version: "v1", Resource: "pods", Subresource: "eviction", Namespace: "prod", Name: "web-0", Verb: "create"},
	}
	if !reflect.DeepEqual(gotPod, wantPod) {
		t.Fatalf("pod evict checks = %#v, want %#v", gotPod, wantPod)
	}

	cronTrigger, ok := reg.LookupByID(pkgactions.ActionCronJobTrigger)
	if !ok {
		t.Fatal("missing batch/CronJob/trigger entry")
	}
	gotTrigger, ok := reviewedActionAccessChecks(cronTrigger, "prod", "nightly")
	if !ok {
		t.Fatal("reviewedActionAccessChecks failed for batch/CronJob/trigger")
	}
	wantTrigger := []authv1.ResourceAttributes{
		{Group: "batch", Version: "v1", Resource: "cronjobs", Namespace: "prod", Name: "nightly", Verb: "get"},
		{Group: "batch", Version: "v1", Resource: "jobs", Namespace: "prod", Name: "", Verb: "create"},
	}
	if !reflect.DeepEqual(gotTrigger, wantTrigger) {
		t.Fatalf("cronjob trigger checks = %#v, want %#v", gotTrigger, wantTrigger)
	}

	// Typed actions remain rejected by the scalar and service route resolvers.
	for _, tc := range []struct {
		route    pkgactions.ReviewRoute
		group    string
		hasGroup bool
		kind     string
		action   string
	}{
		{pkgactions.ReviewRouteScalar, "", false, "Deployment", "rollback"},
		{pkgactions.ReviewRouteScalar, "", false, "CronJob", "trigger"},
		{pkgactions.ReviewRouteScalar, "", false, "Pod", "evict"},
		{pkgactions.ReviewRouteTyped, "apps", true, "Deployment", "rollback"},
		{pkgactions.ReviewRouteTyped, "", true, "Pod", "evict"},
	} {
		if _, ok := resolveReviewedActionAccessEntry(reg, tc.route, tc.group, tc.hasGroup, tc.kind, tc.action); ok {
			t.Errorf("resolveReviewedActionAccessEntry(%+v) succeeded, want false", tc)
		}
	}
}

func TestReviewedActionAccessIncompleteReviews(t *testing.T) {
	allowed := map[string]any{"allowed": true}
	denied := map[string]any{"allowed": false}
	entry := resolveAccessTestEntry(t, pkgactions.ReviewRouteScalar, "Deployment", "restart")
	for _, tc := range []struct {
		name       string
		get, patch map[string]any
		want       string
	}{
		{"patch forbidden", allowed, denied, "denied"},
		{"explicit denial", allowed, map[string]any{"allowed": false, "denied": true}, "denied"},
		{"empty status", allowed, map[string]any{}, "unknown"},
		{"contradiction", allowed, map[string]any{"allowed": true, "denied": true}, "unknown"},
		{"evaluation incomplete", allowed, map[string]any{"allowed": true, "evaluationError": "missing authorizer"}, "unknown"},
		{"review API unavailable", nil, allowed, "unknown"},
		{"known denial despite unavailable other review", nil, denied, "denied"},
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
			if got := reviewedActionAccess(context.Background(), client, entry, "prod", "checkout"); got != tc.want {
				t.Fatalf("access %s, want %s", got, tc.want)
			}
		})
	}
}

func TestReviewedActionAccessDoesNotExcludeSelectorLimitedReviewer(t *testing.T) {
	for _, tc := range []struct {
		route                                            pkgactions.ReviewRoute
		action, kind, refusedVerb, refusedResource, want string
	}{
		{pkgactions.ReviewRouteService, "setServiceSelectorLabel", "Service", "list", "pods", "unknown"},
		{pkgactions.ReviewRouteService, "setServiceSelectorLabel", "Service", "list", "endpointslices", "unknown"},
		{pkgactions.ReviewRouteService, "setServiceSelectorLabel", "Service", "patch", "services", "denied"},
		{pkgactions.ReviewRouteScalar, "setPodTemplateLabel", "Deployment", "list", "services", "denied"},
	} {
		t.Run(tc.action+"/"+tc.refusedVerb+"/"+tc.refusedResource, func(t *testing.T) {
			client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
			client.PrependReactor("create", "selfsubjectaccessreviews", func(a ktesting.Action) (bool, runtime.Object, error) {
				review := a.(ktesting.CreateAction).GetObject().(*unstructured.Unstructured)
				verb, _, _ := unstructured.NestedString(review.Object, "spec", "resourceAttributes", "verb")
				resource, _, _ := unstructured.NestedString(review.Object, "spec", "resourceAttributes", "resource")
				review.Object["status"] = map[string]any{"allowed": !(verb == tc.refusedVerb && resource == tc.refusedResource)}
				return true, review, nil
			})
			entry := resolveAccessTestEntry(t, tc.route, tc.kind, tc.action)
			if got := reviewedActionAccess(t.Context(), client, entry, "prod", "checkout"); got != tc.want {
				t.Fatalf("access %s, want %s", got, tc.want)
			}
		})
	}
}

func TestReviewedActionAccessMountedRouteSeparationAndRegistryAvailability(t *testing.T) {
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
			checks = append(checks, *review.Spec.ResourceAttributes)
			respBody, _ := json.Marshal(map[string]any{
				"kind":       "SelfSubjectAccessReview",
				"apiVersion": "authorization.k8s.io/v1",
				"status":     map[string]any{"allowed": u == "operator"},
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

	// Scalar workload access supports aliases like "deploy", setContainerResources, and setPodTemplateLabel.
	for _, tc := range []struct {
		kind, action string
		wantChecks   int
	}{
		{"deploy", "scale", 2},
		{"Deployment", "setContainerResources", 2},
		{"Deployment", "setPodTemplateLabel", 3},
		{"Rollout", "restart", 2},
	} {
		before := len(checks)
		code, out := requestWorkloadAction(t, as("operator"), tc.kind, "access", map[string]any{"action": tc.action})
		if code != http.StatusOK || out["access"] != "allowed" {
			t.Fatalf("%s/%s: status=%d out=%v", tc.kind, tc.action, code, out)
		}
		if len(checks)-before != tc.wantChecks {
			t.Fatalf("%s/%s: got %d SSAR checks (%+v), want %d", tc.kind, tc.action, len(checks)-before, checks[before:], tc.wantChecks)
		}
	}

	// Authenticated observer gets denied and Cache-Control is private, no-store.
	{
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/workloads/Deployment/prod/web/actions/access", strings.NewReader(`{"action":"pause"}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		as("observer").ServeHTTP(w, req)
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("observer access: status=%d cache-control=%q body=%s", w.Code, w.Header().Get("Cache-Control"), w.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out["access"] != "denied" {
			t.Fatalf("observer access body=%s err=%v", w.Body.String(), err)
		}
	}

	// Service access accepts only Service routing and emits the exact 4 SSARs.
	beforeSvc := len(checks)
	if code, out := requestServiceAction(t, as("operator"), "access", map[string]any{"action": "setServiceSelectorLabel"}); code != http.StatusOK || out["access"] != "allowed" {
		t.Fatalf("service access: %d %v", code, out)
	}
	if len(checks)-beforeSvc != 4 {
		t.Fatalf("service access checks = %+v, want 4", checks[beforeSvc:])
	}

	// Strict route separation, strict JSON, and human-identity enforcement:
	// typed actions, Service actions on workload route, non-reviewable catalog
	// actions, wrong-case actions, non-legacy aliases, extra/duplicate keys,
	// and non-human/standalone callers are rejected without touching Kubernetes.
	beforeRejects := len(checks)
	for _, tc := range []struct {
		user, kind, body string
		code             int
	}{
		{"operator", "Deployment", `{"action":"rollback"}`, http.StatusBadRequest},
		{"operator", "CronJob", `{"action":"trigger"}`, http.StatusBadRequest},
		{"operator", "Pod", `{"action":"evict"}`, http.StatusBadRequest},
		{"operator", "Service", `{"action":"setServiceSelectorLabel"}`, http.StatusBadRequest},
		{"operator", "Deployment", `{"action":"set-images"}`, http.StatusBadRequest},
		{"operator", "Deployment", `{"action":"SCALE"}`, http.StatusBadRequest},
		{"operator", "Deployment", `{"action":"setpodtemplatelabel"}`, http.StatusBadRequest},
		{"operator", "ro", `{"action":"scale"}`, http.StatusBadRequest},
		{"operator", "Deployment", `{"action":"pause","user":"someone-else"}`, http.StatusBadRequest},
		{"operator", "Deployment", `{"action":"pause","action":"restart"}`, http.StatusBadRequest},
		{"radar:ai:org", "Deployment", `{"action":"pause"}`, http.StatusForbidden},
		{"system:serviceaccount:prod:agent", "Deployment", `{"action":"pause"}`, http.StatusForbidden},
	} {
		if code, _ := requestWorkloadAction(t, as(tc.user), tc.kind, "access", tc.body); code != tc.code {
			t.Errorf("workload access %+v: got %d, want %d", tc, code, tc.code)
		}
	}
	standalone := chi.NewRouter()
	(&Server{}).setupAppRoutes(standalone)
	if code, _ := requestWorkloadAction(t, standalone, "Deployment", "access", `{"action":"pause"}`); code != http.StatusForbidden {
		t.Fatalf("standalone access fallback: got %d, want 403", code)
	}
	for _, body := range []string{
		`{"action":"scale"}`,
		`{"action":"setPodTemplateLabel"}`,
		`{"action":"curl"}`,
		`{"action":"rollback"}`,
		`{"action":"SETSERVICESELECTORLABEL"}`,
	} {
		if code, _ := requestServiceActionRaw(t, as("operator"), "access", body); code != http.StatusBadRequest {
			t.Errorf("service access %s: got %d, want 400", body, code)
		}
	}

	// Typed reviewed routes must NOT expose an /access endpoint (404): hosted
	// typed-action reviewer eligibility stays conservatively unknown.
	for _, path := range []string{
		"/api/resource-actions/apps/Deployment/prod/web/access",
		"/api/resource-actions/batch/CronJob/prod/nightly/access",
		"/api/resource-actions/core/Pod/prod/web-0/access",
	} {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+path, strings.NewReader(`{"action":"rollback"}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		as("operator").ServeHTTP(w, req)
		if w.Code != http.StatusNotFound {
			t.Errorf("POST %s: got %d, want 404 (no typed access endpoint)", path, w.Code)
		}
	}

	// Connection binding rejects a stale X-Radar-Connection before hitting Kubernetes.
	{
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/workloads/Deployment/prod/web/actions/access", strings.NewReader(`{"action":"scale"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(connectionHeader, connID+"-stale")
		w := httptest.NewRecorder()
		as("operator").ServeHTTP(w, req)
		if w.Code != http.StatusConflict {
			t.Errorf("stale connection access: got %d, want 409 (%s)", w.Code, w.Body.String())
		}
	}

	if len(checks) != beforeRejects {
		t.Fatalf("rejected requests reached Kubernetes: %+v", checks[beforeRejects:])
	}

	// Custom server action registry governs live access availability.
	customReg := resourceactions.NewRegistry()
	scaleEntry, ok := resourceactions.Default().LookupByID(pkgactions.ActionDeploymentScale)
	if !ok {
		t.Fatal("missing default deployment scale entry")
	}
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
	if code, out := requestWorkloadAction(t, asCustom("operator"), "Deployment", "access", `{"action":"scale"}`); code != http.StatusOK || out["access"] != "allowed" {
		t.Fatalf("custom registry scale: %d %v", code, out)
	}
	if code, _ := requestWorkloadAction(t, asCustom("operator"), "Deployment", "access", `{"action":"pause"}`); code != http.StatusBadRequest {
		t.Fatalf("custom registry unregistered pause: got %d, want 400", code)
	}

	// Missing base REST config fails closed to "unknown" and never touches shared client.
	if _, err := k8s.InstallTestServingConnection("access-no-config", nil, shared, appsDiscovery()); err != nil {
		t.Fatal(err)
	}
	if code, out := requestWorkloadAction(t, as("operator"), "Deployment", "access", `{"action":"scale"}`); code != http.StatusOK || out["access"] != "unknown" {
		t.Fatalf("missing config fail-closed: %d %v", code, out)
	}

	if len(shared.Actions()) != 0 {
		t.Fatalf("shared dynamic client was called: %v", shared.Actions())
	}
	if len(users) == 0 {
		t.Fatal("expected impersonated SSAR calls")
	}
}

func TestReviewedActionAccessOnlyAsAuthenticatedCaller(t *testing.T) {
	_, shared := reviewedRestartRouter(t, reviewedDeployment())
	var users []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews" {
			t.Errorf("unexpected Kubernetes request: %s %s", r.Method, r.URL.Path)
		}
		u := r.Header.Get("Impersonate-User")
		users = append(users, u)
		if u == "operator" && !slices.Contains(r.Header.Values("Impersonate-Group"), "operators") {
			t.Error("review lost the caller's authenticated groups")
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"kind": "SelfSubjectAccessReview", "apiVersion": "authorization.k8s.io/v1", "status": map[string]any{"allowed": u == "operator"}})
	}))
	t.Cleanup(api.Close)
	if _, err := k8s.InstallTestServingConnection("access", &rest.Config{Host: api.URL}, shared, appsDiscovery()); err != nil {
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
	for _, user := range []string{"operator", "observer"} {
		status, got := requestWorkloadAction(t, as(user), "Deployment", "access", `{"action":"pause"}`)
		want := "allowed"
		if user == "observer" {
			want = "denied"
		}
		if status != 200 || got["access"] != want {
			t.Fatalf("%s: %d %v", user, status, got)
		}
	}
	if code, out := requestServiceAction(t, as("operator"), "access", map[string]any{"action": "setServiceSelectorLabel"}); code != 200 || out["access"] != "allowed" {
		t.Fatalf("service preflight: %d %v", code, out)
	}
	for _, tc := range []struct {
		user, kind, body string
		code             int
	}{
		{"operator", "Deployment", `{"action":"pause","user":"someone-else"}`, 400},
		{"operator", "Deployment", `{"action":"pause","action":"restart"}`, 400},
		{"operator", "Pod", `{"action":"restart"}`, 400},
		{"operator", "Node", `{"action":"restart"}`, 400},
		{"operator", "Service", `{"action":"setServiceSelectorLabel"}`, 400},
		{"operator", "Deployment", `{"action":"delete"}`, 400},
		{"radar:ai:org", "Deployment", `{"action":"pause"}`, 403},
		{"system:serviceaccount:prod:agent", "Deployment", `{"action":"pause"}`, 403},
	} {
		if code, _ := requestWorkloadAction(t, as(tc.user), tc.kind, "access", tc.body); code != tc.code {
			t.Errorf("%+v: got %d", tc, code)
		}
	}
	standalone := chi.NewRouter()
	(&Server{}).setupAppRoutes(standalone)
	if code, _ := requestWorkloadAction(t, standalone, "Deployment", "access", `{"action":"pause"}`); code != 403 {
		t.Fatalf("local service-account fallback: %d", code)
	}
	if !reflect.DeepEqual(users, []string{"operator", "operator", "observer", "operator", "operator", "operator", "operator"}) || len(shared.Actions()) != 0 {
		t.Fatalf("users %v, shared-client calls %v", users, shared.Actions())
	}
}
