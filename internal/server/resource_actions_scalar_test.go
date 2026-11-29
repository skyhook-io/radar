package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

type recordedK8sCall struct {
	Method      string
	Path        string
	ContentType string
	Body        string
}

func setupInProcessK8sStub(t *testing.T, handler func(http.ResponseWriter, *http.Request)) (*Server, *[]recordedK8sCall) {
	t.Helper()
	return setupInProcessK8sStubWithResources(t, []k8s.APIResource{
		{Group: "apps", Version: "v1", Kind: "Deployment", Name: "deployments", Namespaced: true, Verbs: []string{"get", "list", "watch", "patch"}},
		{Group: "apps", Version: "v1", Kind: "StatefulSet", Name: "statefulsets", Namespaced: true, Verbs: []string{"get", "list", "watch", "patch"}},
		{Group: "apps", Version: "v1", Kind: "DaemonSet", Name: "daemonsets", Namespaced: true, Verbs: []string{"get", "list", "watch", "patch"}},
		{Group: "batch", Version: "v1", Kind: "CronJob", Name: "cronjobs", Namespaced: true, Verbs: []string{"get", "list", "watch", "patch"}},
		{Group: "batch", Version: "v1", Kind: "Job", Name: "jobs", Namespaced: true, Verbs: []string{"get", "list", "watch", "create"}},
		{Group: "argoproj.io", Version: "v1alpha1", Kind: "Rollout", Name: "rollouts", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch", "patch"}},
	}, handler)
}

func setupInProcessK8sStubWithResources(t *testing.T, resources []k8s.APIResource, handler func(http.ResponseWriter, *http.Request)) (*Server, *[]recordedK8sCall) {
	t.Helper()
	var (
		mu    sync.Mutex
		calls []recordedK8sCall
	)
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var bodyBytes []byte
		if r.Body != nil {
			bodyBytes, _ = io.ReadAll(r.Body)
			r.Body = io.NopCloser(strings.NewReader(string(bodyBytes)))
		}
		mu.Lock()
		calls = append(calls, recordedK8sCall{
			Method:      r.Method,
			Path:        r.URL.Path,
			ContentType: r.Header.Get("Content-Type"),
			Body:        string(bodyBytes),
		})
		mu.Unlock()
		rec := httptest.NewRecorder()
		rec.Header().Set("Content-Type", "application/json")
		handler(rec, r)
		return rec.Result(), nil
	})
	cfg := &rest.Config{Host: "http://apiserver.test", Transport: rt}
	dynClient, err := dynamic.NewForConfig(cfg)
	if err != nil {
		t.Fatalf("dynamic.NewForConfig: %v", err)
	}

	prevStatus := k8s.GetConnectionStatus()
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
	t.Cleanup(func() { k8s.PublishTestConnectionStatus(prevStatus) })

	// Initialize connection with real HTTP-backed dynamic client so real wire patch shapes are tested.
	if err := k8s.InitTestDynamicResourceCache(dynClient, resources); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	prevCfg := k8s.SetTestConfig(cfg)
	t.Cleanup(func() { k8s.SetTestConfig(prevCfg) })

	return New(Config{DevMode: true}), &calls
}

func TestMountedD4All7ScalarActionsGuardsAndOutcomes(t *testing.T) {
	objects := map[string]map[string]any{
		"/apis/apps/v1/namespaces/shop/deployments/web": {
			"apiVersion": "apps/v1", "kind": "Deployment",
			"metadata": map[string]any{"namespace": "shop", "name": "web", "uid": "uid-dep", "resourceVersion": "10", "generation": int64(1)},
			"spec":     map[string]any{"replicas": int64(2)},
		},
		"/apis/apps/v1/namespaces/shop/deployments/defaulted": {
			"apiVersion": "apps/v1", "kind": "Deployment",
			"metadata": map[string]any{"namespace": "shop", "name": "defaulted", "uid": "uid-def", "resourceVersion": "20", "generation": int64(1)},
			"spec":     map[string]any{},
		},
		"/apis/apps/v1/namespaces/shop/deployments/paused-dep": {
			"apiVersion": "apps/v1", "kind": "Deployment",
			"metadata": map[string]any{"namespace": "shop", "name": "paused-dep", "uid": "uid-pdep", "resourceVersion": "30", "generation": int64(1)},
			"spec":     map[string]any{"paused": true},
		},
		"/apis/apps/v1/namespaces/shop/statefulsets/db": {
			"apiVersion": "apps/v1", "kind": "StatefulSet",
			"metadata": map[string]any{"namespace": "shop", "name": "db", "uid": "uid-sts", "resourceVersion": "40", "generation": int64(1)},
			"spec":     map[string]any{"replicas": int64(3)},
		},
		"/apis/argoproj.io/v1alpha1/namespaces/shop/rollouts/canary": {
			"apiVersion": "argoproj.io/v1alpha1", "kind": "Rollout",
			"metadata": map[string]any{"namespace": "shop", "name": "canary", "uid": "uid-ro", "resourceVersion": "50", "generation": int64(1)},
			"spec":     map[string]any{"replicas": int64(4)},
		},
		"/apis/batch/v1/namespaces/ops/cronjobs/nightly": {
			"apiVersion": "batch/v1", "kind": "CronJob",
			"metadata": map[string]any{"namespace": "ops", "name": "nightly", "uid": "uid-cj", "resourceVersion": "60", "generation": int64(1)},
			"spec":     map[string]any{"suspend": false},
		},
	}

	var mu sync.Mutex
	stripNextPatch := false
	s, calls := setupInProcessK8sStub(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		obj, ok := objects[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404})
			return
		}
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(obj)
			return
		}
		if r.Method == http.MethodPatch {
			body, _ := io.ReadAll(r.Body)
			if !stripNextPatch {
				switch r.Header.Get("Content-Type") {
				case "application/json-patch+json":
					var ops []map[string]any
					_ = json.Unmarshal(body, &ops)
					spec := obj["spec"].(map[string]any)
					for _, op := range ops {
						if op["op"] == "replace" {
							switch op["path"] {
							case "/spec/replicas":
								spec["replicas"] = int64(op["value"].(float64))
							case "/spec/paused":
								if op["value"].(bool) {
									spec["paused"] = true
								} else {
									// Simulate Kubernetes apps/v1 omitting paused:false on response.
									delete(spec, "paused")
								}
							case "/spec/suspend":
								spec["suspend"] = op["value"].(bool)
							}
						}
					}
				case "application/merge-patch+json":
					var patch map[string]any
					_ = json.Unmarshal(body, &patch)
					if sp, ok := patch["spec"].(map[string]any); ok {
						spec := obj["spec"].(map[string]any)
						for k, v := range sp {
							if f, ok := v.(float64); ok {
								spec[k] = int64(f)
							} else {
								spec[k] = v
							}
						}
					}
				}
			}
			meta := obj["metadata"].(map[string]any)
			meta["resourceVersion"] = meta["resourceVersion"].(string) + "1"
			meta["generation"] = meta["generation"].(int64) + 1
			_ = json.NewEncoder(w).Encode(obj)
			return
		}
		w.WriteHeader(http.StatusMethodNotAllowed)
	})

	// 1. Scale Deployment (present spec.replicas -> atomic JSON Patch field_test).
	rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/preview",
		`{"target":{"namespace":"shop","name":"web"},"parameters":{"replicas":5}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("scale preview = %d: %s", rec.Code, rec.Body.String())
	}
	var scalePrev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &scalePrev)
	if pre := decodeTestPrecondition(t, scalePrev.FromPreview.Preconditions[0]); pre.Strategy != resourceactions.PreconditionFieldTest {
		t.Fatalf("present replicas strategy = %q, want field_test", pre.Strategy)
	}
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: json.RawMessage(`{"replicas":5}`),
		ExecutionID: "exec-scale-1", FromPreview: &scalePrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("scale execute = %d: %s", rec.Code, rec.Body.String())
	}
	lastCall := (*calls)[len(*calls)-1]
	if lastCall.Method != http.MethodPatch || lastCall.ContentType != "application/json-patch+json" || !strings.Contains(lastCall.Body, `"/metadata/uid"`) || !strings.Contains(lastCall.Body, `"/spec/replicas"`) {
		t.Fatalf("expected atomic JSON patch field test, got %+v", lastCall)
	}

	// 2. Scale Deployment with omitted spec.replicas -> defaults to 1 (noop for replicas=1, RV guard for replicas=3).
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/preview",
		`{"target":{"namespace":"shop","name":"defaulted"},"parameters":{"replicas":1}}`, nil)
	var defNoopPrev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &defNoopPrev)
	if pre := decodeTestPrecondition(t, defNoopPrev.FromPreview.Preconditions[0]); pre.Strategy != resourceactions.PreconditionResourceVersion {
		t.Fatalf("absent replicas strategy = %q, want resource_version", pre.Strategy)
	}
	beforeCalls := len(*calls)
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "defaulted"}, Parameters: json.RawMessage(`{"replicas":1}`),
		ExecutionID: "exec-noop-defaulted", FromPreview: &defNoopPrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("defaulted noop execute = %d: %s", rec.Code, rec.Body.String())
	}
	var noopResp pkgactions.ExecuteResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &noopResp)
	if noopResp.Outcome != pkgactions.OutcomeNoop {
		t.Fatalf("outcome = %q, want noop", noopResp.Outcome)
	}
	for _, c := range (*calls)[beforeCalls:] {
		if c.Method == http.MethodPatch {
			t.Fatalf("noop unexpectedly dispatched PATCH: %+v", c)
		}
	}

	// 3. Scale StatefulSet & Argo Rollout (verifies CRD path /apis/argoproj.io/v1alpha1/...).
	for _, tc := range []struct {
		id, ns, name, wantPath string
		replicas               int
	}{
		{"apps/StatefulSet/scale", "shop", "db", "/apis/apps/v1/namespaces/shop/statefulsets/db", 5},
		{"argoproj.io/Rollout/scale", "shop", "canary", "/apis/argoproj.io/v1alpha1/namespaces/shop/rollouts/canary", 6},
	} {
		rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/"+tc.id+"/preview",
			map[string]any{"target": map[string]string{"namespace": tc.ns, "name": tc.name}, "parameters": map[string]int{"replicas": tc.replicas}}, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s preview = %d: %s", tc.id, rec.Code, rec.Body.String())
		}
		var prev pkgactions.PreviewResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &prev)
		rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/"+tc.id+"/execute", pkgactions.ExecuteRequest{
			Target: pkgactions.TargetRef{Namespace: tc.ns, Name: tc.name}, Parameters: json.RawMessage(`{"replicas":` + string(rune('0'+tc.replicas)) + `}`),
			ExecutionID: "exec-" + tc.name, FromPreview: &prev.FromPreview,
		}, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s execute = %d: %s", tc.id, rec.Code, rec.Body.String())
		}
		if gotPath := (*calls)[len(*calls)-1].Path; gotPath != tc.wantPath {
			t.Fatalf("%s patch path = %q, want %q", tc.id, gotPath, tc.wantPath)
		}
	}

	// 4. Deployment pause (always RV guard) & Deployment resume (field_test on present paused:true; handles omitted paused:false response!).
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/pause/preview",
		`{"target":{"namespace":"shop","name":"web"}}`, nil)
	var pausePrev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &pausePrev)
	if pre := decodeTestPrecondition(t, pausePrev.FromPreview.Preconditions[0]); pre.Strategy != resourceactions.PreconditionResourceVersion {
		t.Fatalf("pause strategy = %q, want resource_version", pre.Strategy)
	}
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/pause/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, ExecutionID: "exec-pause-1", FromPreview: &pausePrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("pause execute = %d: %s", rec.Code, rec.Body.String())
	}

	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/resume/preview",
		`{"target":{"namespace":"shop","name":"paused-dep"}}`, nil)
	var resumePrev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resumePrev)
	if pre := decodeTestPrecondition(t, resumePrev.FromPreview.Preconditions[0]); pre.Strategy != resourceactions.PreconditionFieldTest {
		t.Fatalf("resume strategy = %q, want field_test", pre.Strategy)
	}
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/resume/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "paused-dep"}, ExecutionID: "exec-resume-1", FromPreview: &resumePrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("resume execute = %d: %s", rec.Code, rec.Body.String())
	}

	// 5. CronJob suspend & resume.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/batch/CronJob/suspend/preview",
		`{"target":{"namespace":"ops","name":"nightly"}}`, nil)
	var suspPrev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &suspPrev)
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/batch/CronJob/suspend/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "ops", Name: "nightly"}, ExecutionID: "exec-cj-susp", FromPreview: &suspPrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("cronjob suspend execute = %d: %s", rec.Code, rec.Body.String())
	}

	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/batch/CronJob/resume/preview",
		`{"target":{"namespace":"ops","name":"nightly"}}`, nil)
	var cjResPrev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &cjResPrev)
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/batch/CronJob/resume/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "ops", Name: "nightly"}, ExecutionID: "exec-cj-res", FromPreview: &cjResPrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("cronjob resume execute = %d: %s", rec.Code, rec.Body.String())
	}

	// 6. Post-dispatch unconfirmed mutation (admission strips write) -> 503 dispatch_unknown, retry: none.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/preview",
		`{"target":{"namespace":"shop","name":"web"},"parameters":{"replicas":9}}`, nil)
	var stripPrev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &stripPrev)
	mu.Lock()
	stripNextPatch = true
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: json.RawMessage(`{"replicas":9}`),
		ExecutionID: "exec-stripped", FromPreview: &stripPrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("stripped write status = %d, want 503: %s", rec.Code, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeDispatchUnknown || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchUnknown {
		t.Fatalf("stripped write error = %+v", e)
	}
}

func TestMountedD4JSONPatchRealApiserver422TestFailureMapping(t *testing.T) {
	// Kubernetes apiserver reports failed RFC 6902 JSON Patch test ops as HTTP 422
	// StatusReasonInvalid with Details:nil and generic message (no causes).
	// Admission/policy denials can also return cause-less HTTP 422 Invalid; the
	// follow-up GET must prove a changed guard before classifying preview_mismatch.
	var mu sync.Mutex
	uid := "dep-uid-1"
	replicas := int64(2)
	patchCalls := 0
	var patchResp map[string]any

	s, _ := setupInProcessK8sStub(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"apiVersion": "apps/v1", "kind": "Deployment",
				"metadata": map[string]any{"namespace": "shop", "name": "web", "uid": uid, "resourceVersion": "10"},
				"spec":     map[string]any{"replicas": replicas},
			})
		case http.MethodPatch:
			patchCalls++
			// Simulate concurrent cluster state transitions right before PATCH arrives on apiserver:
			if nextReplicas, ok := patchResp["__setReplicas"].(int64); ok {
				replicas = nextReplicas
			}
			if patchResp["__swapUID"] == true {
				uid = "dep-uid-replaced"
			}
			w.WriteHeader(http.StatusUnprocessableEntity)
			_ = json.NewEncoder(w).Encode(patchResp["status"])
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})

	rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/preview",
		`{"target":{"namespace":"shop","name":"web"},"parameters":{"replicas":5}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview = %d: %s", rec.Code, rec.Body.String())
	}
	var prev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &prev)

	// 1. Cause-less 422 when guarded field actually changed in the gap (2 -> 4) -> 409 preview_mismatch (retry: reapprove).
	mu.Lock()
	patchResp = map[string]any{
		"__setReplicas": int64(4),
		"status": map[string]any{
			"kind": "Status", "apiVersion": "v1", "status": "Failure",
			"message": "the server rejected our request due to an error in our request",
			"reason":  "Invalid", "code": 422,
		},
	}
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: json.RawMessage(`{"replicas":5}`),
		ExecutionID: "race-field", FromPreview: &prev.FromPreview,
	}, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("field race status=%d, want 409: %s", rec.Code, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodePreviewMismatch || e.Retry != pkgactions.RetryReapprove || e.Dispatch != pkgactions.DispatchNotDispatched {
		t.Fatalf("field race error = %+v", e)
	}

	// 2. Policy-shaped generic cause-less 422 with unchanged UID and unchanged guarded field -> 422 action_not_applicable (retry: none).
	mu.Lock()
	replicas = 2
	patchResp = map[string]any{
		"status": map[string]any{
			"kind": "Status", "apiVersion": "v1", "status": "Failure",
			"message": "ValidatingAdmissionPolicy 'max-replicas' denied request: replicas must be <= 3",
			"reason":  "Invalid", "code": 422,
		},
	}
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: json.RawMessage(`{"replicas":5}`),
		ExecutionID: "policy-422-unchanged", FromPreview: &prev.FromPreview,
	}, nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("policy 422 status=%d, want 422: %s", rec.Code, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeActionNotApplicable || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchNotDispatched || strings.Contains(rec.Body.String(), "max-replicas") {
		t.Fatalf("policy 422 error = %+v body=%s", e, rec.Body.String())
	}

	// 3. Cause-less 422 when object was replaced in the gap -> 409 target_replaced (retry: reapprove).
	mu.Lock()
	patchResp = map[string]any{
		"__swapUID": true,
		"status": map[string]any{
			"kind": "Status", "apiVersion": "v1", "status": "Failure",
			"message": "the server rejected our request due to an error in our request",
			"reason":  "Invalid", "code": 422,
		},
	}
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: json.RawMessage(`{"replicas":5}`),
		ExecutionID: "race-uid", FromPreview: &prev.FromPreview,
	}, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("uid race status=%d, want 409: %s", rec.Code, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeTargetReplaced || e.Retry != pkgactions.RetryReapprove || e.Dispatch != pkgactions.DispatchNotDispatched {
		t.Fatalf("uid race error = %+v", e)
	}

	// 4. Real 422 with validation Details.Causes stays 422 action_not_applicable (retry: none).
	mu.Lock()
	uid = "dep-uid-1"
	patchResp = map[string]any{
		"status": map[string]any{
			"kind": "Status", "apiVersion": "v1", "status": "Failure",
			"message": "Deployment.apps \"web\" is invalid: spec.replicas: Invalid value",
			"reason":  "Invalid", "code": 422,
			"details": map[string]any{"causes": []any{map[string]any{"reason": "FieldValueInvalid", "message": "Invalid value", "field": "spec.replicas"}}},
		},
	}
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: json.RawMessage(`{"replicas":5}`),
		ExecutionID: "real-invalid", FromPreview: &prev.FromPreview,
	}, nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("real validation error status=%d body=%s", rec.Code, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeActionNotApplicable || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchNotDispatched {
		t.Fatalf("real validation error = %+v", e)
	}
	if patchCalls != 4 {
		t.Fatalf("patchCalls = %d, want 4", patchCalls)
	}
}

func TestLegacyHTTPPatchOnlyParityForScalarRoutes(t *testing.T) {
	// API server denies ALL GETs (403 Forbidden) to prove legacy PATCH-only callers
	// never add a GET and retain exact legacy request/response shapes.
	var mu sync.Mutex
	var patchPaths []string
	var getCount int

	s, _ := setupInProcessK8sStub(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodGet {
			getCount++
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Forbidden", "code": 403})
			return
		}
		if r.Method == http.MethodPatch {
			patchPaths = append(patchPaths, r.URL.Path)
			_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": "x", "namespace": "shop"}})
			return
		}
		w.WriteHeader(http.StatusMethodNotAllowed)
	})

	// Suppress unused fake import lint if needed.
	_ = dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())

	user := &auth.User{Username: "patch-only-user", Groups: []string{"ops"}}
	cases := []struct {
		path string
		body string
		want string
	}{
		{"/api/workloads/deployments/shop/web/scale", `{"replicas":4}`, `"replicas":4`},
		{"/api/workloads/statefulsets/shop/db/scale", `{"replicas":2}`, `"replicas":2`},
		{"/api/workloads/rollouts/shop/canary/scale", `{"replicas":3}`, `"replicas":3`},
		{"/api/workloads/deployments/shop/web/pause", ``, `"Deployment paused"`},
		{"/api/workloads/deployments/shop/web/resume", ``, `"Deployment resumed"`},
		{"/api/cronjobs/ops/nightly/suspend", ``, `"CronJob suspended"`},
		{"/api/cronjobs/ops/nightly/resume", ``, `"CronJob resumed"`},
	}

	for _, tc := range cases {
		rec := doD4Request(t, s.router, http.MethodPost, tc.path, tc.body, user)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %s status=%d body=%s", tc.path, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), tc.want) {
			t.Fatalf("POST %s body=%s, want substring %s", tc.path, rec.Body.String(), tc.want)
		}
	}

	if getCount != 0 {
		t.Fatalf("legacy PATCH-only scalar routes issued %d GET requests, want 0", getCount)
	}
	if len(patchPaths) != len(cases) {
		t.Fatalf("patch count = %d, want %d (%v)", len(patchPaths), len(cases), patchPaths)
	}
}
