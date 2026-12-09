package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

const sveltosResumePath = "/api/sveltos/clusterprofiles/_/platform/resume"
const sveltosPausePath = "/api/sveltos/clusterprofiles/_/platform/pause"
const sveltosReviewedVersion = `{"resourceVersion":"7","uid":"profile-uid"}`
const sveltosProfileChanged = "the profile changed since you opened it; review it again"

var sveltosClusterProfileTestGVR = schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clusterprofiles"}

func sveltosPauseTestServer(t *testing.T, config Config, objs ...runtime.Object) (*Server, *dynamicfake.FakeDynamicClient) {
	t.Helper()
	profileGVR := sveltosClusterProfileTestGVR
	profileGVR.Resource = "profiles"
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		sveltosClusterProfileTestGVR: "ClusterProfileList",
		profileGVR:                   "ProfileList",
	}, objs...)
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
		{Group: profileGVR.Group, Version: profileGVR.Version, Kind: "ClusterProfile", Name: "clusterprofiles", IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: profileGVR.Group, Version: profileGVR.Version, Kind: "Profile", Name: "profiles", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	srv := New(config)
	t.Cleanup(srv.Stop)
	return srv, dyn
}

func TestSveltosProfilePauseAndResume(t *testing.T) {
	for _, scope := range []struct {
		kind, plural, namespace, segment string
	}{
		{kind: "ClusterProfile", plural: "clusterprofiles", segment: "_"},
		{kind: "Profile", plural: "profiles", namespace: "fleet", segment: "fleet"},
	} {
		t.Run(scope.kind, func(t *testing.T) {
			profile := cnpgObj("config.projectsveltos.io/v1beta1", scope.kind, scope.namespace, "platform", nil, map[string]any{
				"matchingClusters": []any{map[string]any{"name": "spoke-a", "namespace": "fleet"}},
			})
			profile.SetResourceVersion("7")
			profile.SetUID("profile-uid")
			profile.SetAnnotations(map[string]string{"example.org/keep": "yes"})
			srv, dyn := sveltosPauseTestServer(t, Config{DevMode: true}, profile)
			path := "/api/sveltos/" + scope.plural + "/" + scope.segment + "/platform/"
			objs := dyn.Resource(sveltosClusterProfileTestGVR.GroupVersion().WithResource(scope.plural)).Namespace(scope.namespace)
			for _, step := range []struct {
				verb       string
				paused     bool
				pauseState sveltos.PauseState
				value      any
			}{
				{
					verb: "pause", paused: true, value: "true",
					pauseState: map[string]sveltos.PauseState{"ClusterProfile": sveltos.PauseRequested, "Profile": sveltos.PausePaused}[scope.kind],
				},
				{verb: "resume", paused: false, pauseState: sveltos.PauseActive, value: nil},
			} {
				dyn.ClearActions()
				rec := serve(srv, http.MethodPost, path+step.verb, sveltosReviewedVersion)
				var resp sveltosProfilePauseResponse
				err := json.Unmarshal(rec.Body.Bytes(), &resp)
				if rec.Code != http.StatusOK || err != nil || resp.Outcome != gitops.SveltosPauseOutcomeApplied || resp.Paused != step.paused || resp.PauseAnnotationPresent != step.paused || resp.PauseState != string(step.pauseState) || resp.ResourceVersion != "7" || resp.UID != "profile-uid" {
					t.Fatalf("%s: %d %s (%v)", step.verb, rec.Code, rec.Body, err)
				}
				actions := dyn.Actions()
				if len(actions) != 2 {
					t.Fatalf("actions = %v, want GET and PATCH", actions)
				}
				patch, ok := actions[1].(k8stesting.PatchAction)
				if !ok || patch.GetPatchType() != types.MergePatchType || patch.GetNamespace() != scope.namespace ||
					patch.GetResource() != sveltosClusterProfileTestGVR.GroupVersion().WithResource(scope.plural) {
					t.Fatalf("unexpected patch: %#v", actions[1])
				}
				wantBody := map[string]any{"metadata": map[string]any{
					"resourceVersion": "7", "annotations": map[string]any{sveltosPauseAnnotation: step.value},
				}}
				if body := patchBody(t, patch); !reflect.DeepEqual(body, wantBody) {
					t.Errorf("patch = %v, want %v", body, wantBody)
				}
				current, err := objs.Get(t.Context(), "platform", metav1.GetOptions{})
				if err != nil {
					t.Fatal(err)
				}
				if got := current.GetAnnotations()["example.org/keep"]; got != "yes" {
					t.Errorf("unrelated annotation = %q", got)
				}
				if !reflect.DeepEqual(current.Object["status"], profile.Object["status"]) {
					t.Errorf("controller status changed: %v", current.Object["status"])
				}
			}
		})
	}
}

func TestSveltosProfilePausePreconditions(t *testing.T) {
	for _, tc := range []struct {
		name, path, body, version string
		paused, terminating       bool
		want                      int
		wantPatch                 bool
		wantBodySubstr            string
	}{
		{name: "requires reviewed version", path: sveltosPausePath, body: "{}", version: "7", want: 400},
		{name: "requires reviewed uid", path: sveltosPausePath, body: `{"resourceVersion":"7"}`, version: "7", want: 400},
		{name: "requires reviewed resourceVersion", path: sveltosPausePath, body: `{"uid":"profile-uid"}`, version: "7", want: 400},
		{name: "changed since review", path: sveltosPausePath, body: sveltosReviewedVersion, version: "8", want: 409, wantBodySubstr: sveltosProfileChanged},
		{name: "mismatched uid rejected with zero patch", path: sveltosPausePath, body: `{"resourceVersion":"7","uid":"other-uid"}`, version: "7", want: 409, wantBodySubstr: sveltosProfileChanged},
		{name: "mismatched uid rejected even when already paused", path: sveltosPausePath, body: `{"resourceVersion":"7","uid":"other-uid"}`, version: "7", paused: true, want: 409, wantBodySubstr: sveltosProfileChanged},
		{name: "matching uid succeeds", path: sveltosResumePath, body: `{"resourceVersion":"7","uid":"profile-uid"}`, version: "7", paused: true, want: 200, wantPatch: true},
		{name: "terminating even when otherwise a no-op", path: sveltosPausePath, body: sveltosReviewedVersion, version: "7", paused: true, terminating: true, want: 409},
		{name: "resume to unblock deletion", path: sveltosResumePath, body: sveltosReviewedVersion, version: "7", paused: true, terminating: true, want: 200, wantPatch: true},
		{name: "resume during deletion still requires current version", path: sveltosResumePath, body: sveltosReviewedVersion, version: "8", paused: true, terminating: true, want: 409},
		{name: "terminating without pause cannot be resumed", path: sveltosResumePath, body: sveltosReviewedVersion, version: "7", terminating: true, want: 409},
		{name: "already paused with current version is no-op", path: sveltosPausePath, body: sveltosReviewedVersion, version: "7", paused: true, want: 200},
		{name: "already resumed with current version is no-op", path: sveltosResumePath, body: sveltosReviewedVersion, version: "7", want: 200},
		{name: "already paused with stale version conflicts", path: sveltosPausePath, body: sveltosReviewedVersion, version: "8", paused: true, want: 409, wantBodySubstr: sveltosProfileChanged},
		{name: "already resumed with stale version conflicts", path: sveltosResumePath, body: sveltosReviewedVersion, version: "8", want: 409, wantBodySubstr: sveltosProfileChanged},
		{name: "cluster profile with a namespace", path: "/api/sveltos/clusterprofiles/fleet/platform/pause", body: sveltosReviewedVersion, version: "7", want: 400},
		{name: "profile without a namespace", path: "/api/sveltos/profiles/_/platform/pause", body: sveltosReviewedVersion, version: "7", want: 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			profile := cnpgObj("config.projectsveltos.io/v1beta1", "ClusterProfile", "", "platform", nil, nil)
			profile.SetResourceVersion(tc.version)
			profile.SetUID("profile-uid")
			if tc.paused {
				profile.SetAnnotations(map[string]string{sveltosPauseAnnotation: ""})
			}
			if tc.terminating {
				now := metav1.Now()
				profile.SetDeletionTimestamp(&now)
			}
			srv, dyn := sveltosPauseTestServer(t, Config{DevMode: true}, profile)
			rec := serve(srv, http.MethodPost, tc.path, tc.body)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.want, rec.Body)
			}
			if tc.wantBodySubstr != "" && !strings.Contains(rec.Body.String(), tc.wantBodySubstr) {
				t.Fatalf("body = %q, want %q", rec.Body.String(), tc.wantBodySubstr)
			}
			if tc.want == http.StatusOK {
				var resp sveltosProfilePauseResponse
				wantOutcome := gitops.SveltosPauseOutcomeAlreadyInDesiredState
				if tc.wantPatch {
					wantOutcome = gitops.SveltosPauseOutcomeApplied
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Outcome != wantOutcome || resp.UID != "profile-uid" || resp.Paused != (tc.paused && !tc.wantPatch) || resp.ResourceVersion != tc.version {
					t.Errorf("response = %+v (%v)", resp, err)
				}
			}
			var patches []k8stesting.PatchAction
			for _, action := range dyn.Actions() {
				if patch, ok := action.(k8stesting.PatchAction); ok {
					patches = append(patches, patch)
				}
			}
			if tc.wantPatch {
				want := map[string]any{"metadata": map[string]any{
					"resourceVersion": tc.version, "annotations": map[string]any{sveltosPauseAnnotation: nil},
				}}
				if len(patches) != 1 || !reflect.DeepEqual(patchBody(t, patches[0]), want) {
					t.Fatalf("patches = %v, want one patch with body %v", patches, want)
				}
			} else if len(patches) != 0 {
				t.Fatalf("unexpected patches: %v", patches)
			}
		})
	}
}

func TestSveltosProfilePauseErrors(t *testing.T) {
	resource := sveltosClusterProfileTestGVR.GroupResource()
	vapErr := apierrors.NewForbidden(resource, "platform", errors.New(`ValidatingAdmissionPolicy 'freeze' with binding 'freeze' denied request: frozen`))
	vapErr.ErrStatus.Reason, vapErr.ErrStatus.Code = metav1.StatusReasonInvalid, http.StatusUnprocessableEntity
	for _, tc := range []struct {
		name, verb string
		err        error
		want       int
		wantCode   string
	}{
		{"gone", "get", apierrors.NewNotFound(resource, "platform"), 404, ""},
		{"rbac forbidden to read", "get", apierrors.NewForbidden(resource, "platform", errors.New(`User "alice" cannot get resource "clusterprofiles" in API group "config.projectsveltos.io" at the cluster scope`)), 403, "rbac_denied"},
		{"rbac forbidden to patch", "patch", apierrors.NewForbidden(resource, "platform", errors.New(`User "alice" cannot patch resource "clusterprofiles" in API group "config.projectsveltos.io" at the cluster scope`)), 403, "rbac_denied"},
		{"admission webhook denial", "patch", apierrors.NewForbidden(resource, "platform", errors.New(`admission webhook "kyverno.svc" denied the request: change freeze`)), 403, "admission_denied"},
		{"validating admission policy 422", "patch", vapErr, 403, "admission_denied"},
		{"non-admission 422 invalid", "patch", apierrors.NewInvalid(schema.GroupKind{Group: gitops.SveltosConfigGroup, Kind: "ClusterProfile"}, "platform", nil), 500, ""},
		{"conflict on read", "get", apierrors.NewConflict(resource, "platform", nil), 409, ""},
		{"connection failed", "get", apierrors.NewServiceUnavailable("apiserver restarting"), 500, ""},
		{"read timed out", "get", apierrors.NewTimeoutError("slow", 1), 500, ""},
		{"unexpected read failure", "get", apierrors.NewInternalError(errors.New("bad response")), 500, ""},
		{"edit racing the patch", "patch", apierrors.NewConflict(resource, "platform", nil), 409, ""},
		{"unexpected patch failure", "patch", errors.New("storage failure"), 500, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			profile := cnpgObj("config.projectsveltos.io/v1beta1", "ClusterProfile", "", "platform", nil, nil)
			profile.SetResourceVersion("7")
			profile.SetUID("profile-uid")
			srv, dyn := sveltosPauseTestServer(t, Config{DevMode: true}, profile)
			dyn.PrependReactor(tc.verb, "clusterprofiles", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, tc.err
			})
			rec := serve(srv, http.MethodPost, sveltosPausePath, sveltosReviewedVersion)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.want, rec.Body)
			}
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("invalid json error body %q: %v", rec.Body.String(), err)
			}
			if tc.wantCode != "" && body["error_code"] != tc.wantCode {
				t.Fatalf("error_code = %v, want %q: %s", body["error_code"], tc.wantCode, rec.Body)
			}
			if tc.wantCode == "rbac_denied" && (body["verb"] != tc.verb || body["resource"] != "clusterprofiles" || body["group"] != gitops.SveltosConfigGroup) {
				t.Fatalf("rbac_denied fields = %v", body)
			}
			if tc.name == "conflict on read" && !strings.Contains(rec.Body.String(), sveltosProfileChanged) {
				t.Fatalf("body = %q, want %q", rec.Body.String(), sveltosProfileChanged)
			}
		})
	}
}

func TestSveltosProfilePauseUsesCallerAccess(t *testing.T) {
	for _, deny := range []bool{false, true} {
		t.Run(map[bool]string{false: "accepted", true: "denied"}[deny], func(t *testing.T) {
			srv, dyn := sveltosPauseTestServer(t, Config{DevMode: true})
			profile := cnpgObj("config.projectsveltos.io/v1beta1", "ClusterProfile", "", "platform", nil, nil)
			profile.SetResourceVersion("7")
			profile.SetUID("profile-uid")
			var mu sync.Mutex
			var requests []string
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				requests = append(requests, r.Method+" as "+r.Header.Get("Impersonate-User"))
				if r.URL.Path != "/apis/config.projectsveltos.io/v1beta1/clusterprofiles/platform" {
					t.Errorf("API path = %s", r.URL.Path)
				}
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodPatch {
					if deny {
						status := apierrors.NewForbidden(sveltosClusterProfileTestGVR.GroupResource(), "platform", errors.New(`User "alice" cannot patch resource "clusterprofiles" in API group "config.projectsveltos.io" at the cluster scope`)).ErrStatus
						status.TypeMeta = metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}
						w.WriteHeader(http.StatusForbidden)
						_ = json.NewEncoder(w).Encode(status)
						return
					}
					profile.SetResourceVersion("8")
					profile.SetAnnotations(map[string]string{sveltosPauseAnnotation: "true"})
				}
				_ = json.NewEncoder(w).Encode(profile)
			}))
			t.Cleanup(api.Close)
			previous := k8s.SetTestConfig(&rest.Config{Host: api.URL})
			t.Cleanup(func() { k8s.SetTestConfig(previous) })

			router := chi.NewRouter()
			router.Post("/api/sveltos/clusterprofiles/{namespace}/{name}/pause", srv.bindWrite(srv.handleSveltosProfilePause("clusterprofiles", true)))
			req := httptest.NewRequest(http.MethodPost, sveltosPausePath, strings.NewReader(sveltosReviewedVersion))
			req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "alice"}))
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			if deny {
				var body map[string]any
				_ = json.Unmarshal(rec.Body.Bytes(), &body)
				if rec.Code != http.StatusForbidden || body["error_code"] != "rbac_denied" || body["verb"] != "patch" {
					t.Fatalf("status = %d, want rbac_denied patch denial: %s", rec.Code, rec.Body)
				}
			} else {
				var resp sveltosProfilePauseResponse
				if err := json.Unmarshal(rec.Body.Bytes(), &resp); rec.Code != http.StatusOK || err != nil || resp.ResourceVersion != "8" || resp.UID != "profile-uid" || !resp.Paused || !resp.PauseAnnotationPresent || resp.PauseState != string(sveltos.PauseRequested) {
					t.Fatalf("status = %d, response = %s (%v)", rec.Code, rec.Body, err)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if want := []string{"GET as alice", "PATCH as alice"}; !reflect.DeepEqual(requests, want) {
				t.Fatalf("API requests = %v, want %v", requests, want)
			}
			if actions := dyn.Actions(); len(actions) != 0 {
				t.Fatalf("requests through Radar's own client: %v", actions)
			}
		})
	}
}

func TestSveltosProfilePauseSharedListener(t *testing.T) {
	profile := cnpgObj("config.projectsveltos.io/v1beta1", "ClusterProfile", "", "platform", nil, nil)
	profile.SetResourceVersion("7")
	profile.SetUID("profile-uid")
	srv, dyn := sveltosPauseTestServer(t, Config{DevMode: true, ListenAddress: "0.0.0.0"}, profile)
	url := "http://localhost" + sveltosPausePath
	req := httptest.NewRequest(http.MethodPost, url, strings.NewReader(sveltosReviewedVersion))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.Header.Set("Origin", "https://other.example")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || len(dyn.Actions()) != 0 {
		t.Fatalf("cross-site status = %d, actions = %v", rec.Code, dyn.Actions())
	}
	if rec := serve(srv, http.MethodPost, url, sveltosReviewedVersion); rec.Code != http.StatusOK {
		t.Fatalf("shared listener status = %d: %s", rec.Code, rec.Body)
	}
}

func TestSveltosProfilePauseWithoutConnection(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	k8s.RetireServingConnection()
	srv := New(Config{DevMode: true})
	t.Cleanup(srv.Stop)
	rec := serve(srv, http.MethodPost, sveltosPausePath, sveltosReviewedVersion)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), errCodeClusterUnavailable) {
		t.Fatalf("status = %d, want cluster_unavailable: %s", rec.Code, rec.Body)
	}
}

func TestSveltosProfilePauseRefusesOutsideNamespacePin(t *testing.T) {
	pinNamespaceScope(t)
	srv, dyn := sveltosPauseTestServer(t, Config{DevMode: true})
	rec := serve(srv, http.MethodPost, "/api/sveltos/profiles/fleet/platform/pause", sveltosReviewedVersion)
	assertOutsidePin(t, rec.Result(), rec.Body.String())
	if len(dyn.Actions()) != 0 {
		t.Fatalf("profile outside the pin reached Kubernetes: %v", dyn.Actions())
	}
}

func TestSveltosProfilePauseUsesDiscoveryServedVersion(t *testing.T) {
	v1GVR := schema.GroupVersionResource{Group: gitops.SveltosConfigGroup, Version: "v1", Resource: "clusterprofiles"}
	profile := cnpgObj("config.projectsveltos.io/v1", "ClusterProfile", "", "platform", nil, nil)
	profile.SetResourceVersion("7")
	profile.SetUID("profile-uid")
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		v1GVR: "ClusterProfileList",
	}, profile)
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
		{Group: v1GVR.Group, Version: "v1", Kind: "ClusterProfile", Name: "clusterprofiles", IsCRD: true, Verbs: []string{"get", "list"}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	srv := New(Config{DevMode: true})
	t.Cleanup(srv.Stop)

	rec := serve(srv, http.MethodPost, sveltosPausePath, sveltosReviewedVersion)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	if len(dyn.Actions()) < 2 {
		t.Fatalf("actions = %v", dyn.Actions())
	}
	for _, a := range dyn.Actions() {
		if a.GetResource().Version != "v1" {
			t.Fatalf("action used version %q, want v1", a.GetResource().Version)
		}
	}
}

func TestSveltosProfilePauseMutatingAdmissionRevertedReturnsConflict(t *testing.T) {
	for _, tc := range []struct {
		name       string
		path       string
		initialAnn map[string]string
		storedAnn  map[string]string
	}{
		{name: "pause stripped by admission", path: sveltosPausePath, initialAnn: nil, storedAnn: nil},
		{name: "resume re-added by admission", path: sveltosResumePath, initialAnn: map[string]string{sveltosPauseAnnotation: "true"}, storedAnn: map[string]string{sveltosPauseAnnotation: "true"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			profile := cnpgObj("config.projectsveltos.io/v1beta1", "ClusterProfile", "", "platform", nil, nil)
			profile.SetResourceVersion("7")
			profile.SetUID("profile-uid")
			if tc.initialAnn != nil {
				profile.SetAnnotations(tc.initialAnn)
			}
			srv, dyn := sveltosPauseTestServer(t, Config{DevMode: true}, profile)
			dyn.PrependReactor("patch", "clusterprofiles", func(k8stesting.Action) (bool, runtime.Object, error) {
				returned := profile.DeepCopy()
				returned.SetResourceVersion("8")
				returned.SetAnnotations(tc.storedAnn)
				return true, returned, nil
			})
			rec := serve(srv, http.MethodPost, tc.path, sveltosReviewedVersion)
			if rec.Code != http.StatusConflict {
				t.Fatalf("status = %d, want 409: %s", rec.Code, rec.Body)
			}
		})
	}
}

func TestSveltosProfileDetailAndOverviewExpectedVersionFallback(t *testing.T) {
	cached := cnpgObj("config.projectsveltos.io/v1beta1", "ClusterProfile", "", "platform", nil, nil)
	cached.SetUID("uid-a")
	cached.SetResourceVersion("rv-7")
	srv, dyn := sveltosPauseTestServer(t, Config{DevMode: true}, cached)

	// Warm the dynamic informer cache at uid-a / rv-7.
	rec := serve(srv, http.MethodGet, "/api/sveltos/profiles/clusterprofiles/_/platform", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("initial detail status = %d: %s", rec.Code, rec.Body)
	}
	var initial sveltos.ProfileDetail
	if err := json.Unmarshal(rec.Body.Bytes(), &initial); err != nil || initial.ResourceVersion != "rv-7" || initial.PauseAnnotationPresent {
		t.Fatalf("initial = %+v (%v)", initial, err)
	}

	// Simulate an API server update to an opaque RV rv-8 that the informer cache hasn't observed yet.
	fresh := cached.DeepCopy()
	fresh.SetResourceVersion("rv-8")
	fresh.SetAnnotations(map[string]string{sveltosPauseAnnotation: "true"})
	directGets := 0
	dyn.PrependReactor("get", "clusterprofiles", func(k8stesting.Action) (bool, runtime.Object, error) {
		directGets++
		return true, fresh.DeepCopy(), nil
	})

	// Matching expectedUid + expectedResourceVersion hits the cache (no direct GET).
	rec = serve(srv, http.MethodGet, "/api/sveltos/profiles/clusterprofiles/_/platform?expectedUid=uid-a&expectedResourceVersion=rv-7", "")
	if rec.Code != http.StatusOK || directGets != 0 {
		t.Fatalf("matching expected status=%d directGets=%d body=%s", rec.Code, directGets, rec.Body)
	}

	// Non-equal expectedResourceVersion falls back to a direct GET and returns fresh pause state.
	rec = serve(srv, http.MethodGet, "/api/sveltos/profiles/clusterprofiles/_/platform?expectedUid=uid-a&expectedResourceVersion=rv-8", "")
	if rec.Code != http.StatusOK || directGets != 1 {
		t.Fatalf("rv mismatch status=%d directGets=%d body=%s", rec.Code, directGets, rec.Body)
	}
	var updated sveltos.ProfileDetail
	if err := json.Unmarshal(rec.Body.Bytes(), &updated); err != nil || updated.ResourceVersion != "rv-8" || !updated.PauseAnnotationPresent || updated.PauseState != sveltos.PauseRequested {
		t.Fatalf("updated detail = %+v (%v)", updated, err)
	}

	// Non-equal expectedUid also falls back to a direct GET even when RV matches.
	rec = serve(srv, http.MethodGet, "/api/sveltos/profiles/clusterprofiles/_/platform?expectedUid=uid-b&expectedResourceVersion=rv-7", "")
	if rec.Code != http.StatusOK || directGets != 2 {
		t.Fatalf("uid mismatch status=%d directGets=%d body=%s", rec.Code, directGets, rec.Body)
	}

	// Numeric RVs are treated as opaque equality (cached "rv-7" vs "1", or cached "10" vs "2" still triggers direct GET when unequal).
	rec = serve(srv, http.MethodGet, "/api/sveltos/overview?expectedProfile=clusterprofiles/_/platform&expectedUid=uid-a&expectedResourceVersion=rv-7", "")
	if rec.Code != http.StatusOK || directGets != 2 {
		t.Fatalf("overview matching expected status=%d directGets=%d body=%s", rec.Code, directGets, rec.Body)
	}

	// Overview with mismatched expectedResourceVersion refreshes that stale profile via direct GET.
	rec = serve(srv, http.MethodGet, "/api/sveltos/overview?expectedProfile=clusterprofiles/_/platform&expectedUid=uid-a&expectedResourceVersion=rv-8", "")
	if rec.Code != http.StatusOK || directGets != 3 {
		t.Fatalf("overview rv mismatch status=%d directGets=%d body=%s", rec.Code, directGets, rec.Body)
	}
	var ov sveltos.Overview
	if err := json.Unmarshal(rec.Body.Bytes(), &ov); err != nil || len(ov.Profiles) != 1 || ov.Profiles[0].ResourceVersion != "rv-8" || !ov.Profiles[0].PauseAnnotationPresent || ov.Profiles[0].PauseState != sveltos.PauseRequested {
		t.Fatalf("overview = %+v (%v)", ov, err)
	}

	// Malformed or incomplete overview expectedProfile returns 400.
	for _, query := range []string{
		"expectedProfile=bad&expectedResourceVersion=rv-8",
		"expectedProfile=clusterprofiles/_/platform",
		"expectedResourceVersion=rv-8",
	} {
		rec = serve(srv, http.MethodGet, "/api/sveltos/overview?"+query, "")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("malformed overview %q status=%d, want 400", query, rec.Code)
		}
	}

	t.Run("numeric RVs use opaque equality and overview direct GET honors caller RBAC without privileged fallback", func(t *testing.T) {
		numCached := cnpgObj("config.projectsveltos.io/v1beta1", "ClusterProfile", "", "platform", nil, nil)
		numCached.SetUID("uid-num")
		numCached.SetResourceVersion("10")
		numSrv, numDyn := sveltosPauseTestServer(t, Config{
			AuthConfig: auth.Config{Mode: "proxy", UserHeader: "X-Forwarded-User"},
		}, numCached)
		// Warm the cache before adding the direct-GET reactor.
		readerPerms := &auth.UserPermissions{}
		readerPerms.SetCanI("list", sveltos.ConfigGroup, "clusterprofiles", "", true)
		readerPerms.SetCanI("get", sveltos.ConfigGroup, "clusterprofiles", "", true)
		numSrv.seedUserPerms("full-reader", nil, readerPerms)
		listOnlyPerms := &auth.UserPermissions{}
		listOnlyPerms.SetCanI("list", sveltos.ConfigGroup, "clusterprofiles", "", true)
		listOnlyPerms.SetCanI("get", sveltos.ConfigGroup, "clusterprofiles", "", false)
		numSrv.seedUserPerms("list-only", nil, listOnlyPerms)

		if w := serveSveltosGet(numSrv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/platform", "full-reader", "", "same-origin"); w.Code != http.StatusOK {
			t.Fatalf("warmup status=%d body=%s", w.Code, w.Body.String())
		}

		privGets := 0
		numDyn.PrependReactor("get", "clusterprofiles", func(k8stesting.Action) (bool, runtime.Object, error) {
			privGets++
			return true, numCached.DeepCopy(), nil
		})

		// When no caller dynamic client is configured, direct GET fails closed
		// without falling back to Radar's privileged collector client.
		wNoClient := serveSveltosGet(numSrv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/platform?expectedUid=uid-num&expectedResourceVersion=2", "full-reader", "", "same-origin")
		if wNoClient.Code != http.StatusOK || privGets != 0 {
			t.Fatalf("unavailable caller client detail status=%d privGets=%d body=%s", wNoClient.Code, privGets, wNoClient.Body.String())
		}
		var noClientDet sveltos.ProfileDetail
		if err := json.Unmarshal(wNoClient.Body.Bytes(), &noClientDet); err != nil || noClientDet.ExpectedSatisfied || noClientDet.ResourceVersion != "10" {
			t.Fatalf("unavailable caller client detail = %+v (%v)", noClientDet, err)
		}

		var mu sync.Mutex
		var callerGets []string
		denyLiveGet := false
		liveObj := numCached.DeepCopy()
		liveObj.SetResourceVersion("11")
		cfg := &rest.Config{
			Host:          "http://k8s.test",
			ContentConfig: rest.ContentConfig{ContentType: "application/json"},
			Dial: func(_ context.Context, _, _ string) (net.Conn, error) {
				clientConn, serverConn := net.Pipe()
				go func() {
					defer serverConn.Close()
					req, err := http.ReadRequest(bufio.NewReader(serverConn))
					if err != nil {
						return
					}
					mu.Lock()
					callerGets = append(callerGets, req.Method+" as "+req.Header.Get("Impersonate-User"))
					deny := denyLiveGet
					objBytes, _ := json.Marshal(liveObj)
					mu.Unlock()
					var statusCode int
					var body string
					if deny {
						statusCode = http.StatusForbidden
						st := apierrors.NewForbidden(sveltosClusterProfileTestGVR.GroupResource(), "platform", errors.New("revoked live get")).ErrStatus
						st.TypeMeta = metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}
						b, _ := json.Marshal(st)
						body = string(b)
					} else {
						statusCode = http.StatusOK
						body = string(objBytes)
					}
					resp := &http.Response{
						StatusCode: statusCode,
						ProtoMajor: 1,
						ProtoMinor: 1,
						Close:      true,
						Header:     http.Header{"Content-Type": {"application/json"}},
						Body:       io.NopCloser(strings.NewReader(body)),
					}
					_ = resp.Write(serverConn)
					_ = resp.Body.Close()
				}()
				return clientConn, nil
			},
		}
		previous := k8s.SetTestConfig(cfg)
		t.Cleanup(func() { k8s.SetTestConfig(previous) })
		// Re-seed permissions after changing the test REST config (which resets client state).
		numSrv.seedUserPerms("full-reader", nil, readerPerms)
		numSrv.seedUserPerms("list-only", nil, listOnlyPerms)

		// Cached "10" vs expected "2": not equal, so opaque equality triggers a caller-impersonated direct GET.
		w := serveSveltosGet(numSrv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/platform?expectedUid=uid-num&expectedResourceVersion=2", "full-reader", "", "same-origin")
		if w.Code != http.StatusOK || privGets != 0 {
			t.Fatalf("numeric unequal RV status=%d privGets=%d body=%s", w.Code, privGets, w.Body.String())
		}
		var det sveltos.ProfileDetail
		if err := json.Unmarshal(w.Body.Bytes(), &det); err != nil || det.ExpectedSatisfied || det.ResourceVersion != "11" {
			t.Fatalf("live unequal RV detail = %+v (%v), want expectedSatisfied=false rv=11", det, err)
		}
		mu.Lock()
		gotCalls := slices.Clone(callerGets)
		mu.Unlock()
		if want := []string{"GET as full-reader"}; !reflect.DeepEqual(gotCalls, want) {
			t.Fatalf("callerGets = %v, want %v", gotCalls, want)
		}

		// Caller with list but without get on clusterprofiles must not trigger a direct GET from overview.
		wListOnly := serveSveltosGet(numSrv.Handler(), "/api/sveltos/overview?expectedProfile=clusterprofiles/_/platform&expectedUid=uid-num&expectedResourceVersion=2", "list-only", "", "same-origin")
		if wListOnly.Code != http.StatusOK || privGets != 0 {
			t.Fatalf("list-only overview status=%d privGets=%d body=%s", wListOnly.Code, privGets, wListOnly.Body.String())
		}
		mu.Lock()
		if len(callerGets) != 1 {
			t.Fatalf("list-only overview triggered unexpected caller GETs: %v", callerGets)
		}
		// Now revoke live GET while warm SAR cache still allows get.
		denyLiveGet = true
		mu.Unlock()

		// Profile detail surfaces 403 and never retries via Radar's privileged client.
		wDeniedDet := serveSveltosGet(numSrv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/platform?expectedUid=uid-num&expectedResourceVersion=11", "full-reader", "", "same-origin")
		if wDeniedDet.Code != http.StatusForbidden || privGets != 0 {
			t.Fatalf("revoked live GET detail status=%d privGets=%d body=%s, want 403 and 0 privGets", wDeniedDet.Code, privGets, wDeniedDet.Body.String())
		}

		// Overview keeps the cached row, marks expectedSatisfied=false, and never retries via Radar's privileged client.
		wDeniedOv := serveSveltosGet(numSrv.Handler(), "/api/sveltos/overview?include=profiles&expectedProfile=clusterprofiles/_/platform&expectedUid=uid-num&expectedResourceVersion=11", "full-reader", "", "same-origin")
		if wDeniedOv.Code != http.StatusOK || privGets != 0 {
			t.Fatalf("revoked live GET overview status=%d privGets=%d body=%s", wDeniedOv.Code, privGets, wDeniedOv.Body.String())
		}
		var deniedOv sveltos.Overview
		if err := json.Unmarshal(wDeniedOv.Body.Bytes(), &deniedOv); err != nil || deniedOv.ExpectedSatisfied || len(deniedOv.Profiles) != 1 || deniedOv.Profiles[0].ResourceVersion != "10" {
			t.Fatalf("revoked live GET overview = %+v (%v), want cached rv=10 expectedSatisfied=false", deniedOv, err)
		}
	})
}
