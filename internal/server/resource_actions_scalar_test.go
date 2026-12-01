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
							if k == "paused" && v == false {
								// Simulate Kubernetes apps/v1 omitting paused:false on response.
								delete(spec, "paused")
								continue
							}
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

	// 1. Scale Deployment (fresh UID + RV merge patch).
	rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/preview",
		`{"target":{"namespace":"shop","name":"web"},"parameters":{"replicas":5}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("scale preview = %d: %s", rec.Code, rec.Body.String())
	}
	var scalePrev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &scalePrev)
	if pre := decodeTestPrecondition(t, scalePrev.FromPreview.Preconditions[0]); pre.Strategy != resourceactions.PreconditionResourceVersion || pre.ResourceVersion != "10" {
		t.Fatalf("present replicas precondition = %+v, want resource_version 10", pre)
	}
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: json.RawMessage(`{"replicas":5}`),
		ExecutionID: "exec-scale-1", FromPreview: &scalePrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("scale execute = %d: %s", rec.Code, rec.Body.String())
	}
	lastCall := (*calls)[len(*calls)-1]
	if lastCall.Method != http.MethodPatch || lastCall.ContentType != "application/merge-patch+json" ||
		!strings.Contains(lastCall.Body, `"uid":"uid-dep"`) || !strings.Contains(lastCall.Body, `"resourceVersion":"10"`) {
		t.Fatalf("expected UID+RV merge patch, got %+v", lastCall)
	}

	// 2. Scale Deployment with omitted spec.replicas -> defaults to 1 (noop for replicas=1, singular/plural summaries,
	// raw empty wire changes, legacy equal-delta approval digest compatibility, zero writes, and stale no-op rejection on drift).
	assertRawEmptyChanges := func(label string, body []byte) {
		t.Helper()
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(body, &raw); err != nil {
			t.Fatalf("%s decode raw preview JSON: %v", label, err)
		}
		if got := strings.TrimSpace(string(raw["changes"])); got != "[]" {
			t.Fatalf("%s raw changes = %s, want [] (body=%s)", label, got, string(body))
		}
	}
	assertNoPatchesSince := func(label string, since int) {
		t.Helper()
		for _, c := range (*calls)[since:] {
			if c.Method == http.MethodPatch {
				t.Fatalf("%s unexpectedly dispatched PATCH: %+v", label, c)
			}
		}
	}

	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/preview",
		`{"target":{"namespace":"shop","name":"defaulted"},"parameters":{"replicas":1}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("defaulted noop preview = %d: %s", rec.Code, rec.Body.String())
	}
	assertRawEmptyChanges("defaulted scale-to-1 noop", rec.Body.Bytes())
	var defNoopPrev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &defNoopPrev)
	if defNoopPrev.Summary != "Deployment shop/defaulted is already at 1 replica (no-op)" {
		t.Fatalf("scale-to-1 noop summary = %q", defNoopPrev.Summary)
	}
	if pre := decodeTestPrecondition(t, defNoopPrev.FromPreview.Preconditions[0]); pre.Strategy != resourceactions.PreconditionResourceVersion {
		t.Fatalf("absent replicas strategy = %q, want resource_version", pre.Strategy)
	}
	wantLegacyScaleDigest, err := resourceactions.ComputeDigest(resourceactions.DigestInput{
		Version:       pkgactions.ContractVersion,
		ActionID:      pkgactions.ActionDeploymentScale,
		ActionVersion: 1,
		Target: resourceactions.DigestTarget{
			Group:      "apps",
			Kind:       "Deployment",
			Namespace:  "shop",
			Name:       "defaulted",
			UID:        "uid-def",
			APIVersion: "apps/v1",
		},
		Parameters: map[string]any{"replicas": int64(1)},
		Changes: []pkgactions.Change{{
			Object: pkgactions.ObjectRef{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Namespace:  "shop",
				Name:       "defaulted",
				UID:        "uid-def",
			},
			ChangeType: pkgactions.ChangeTypeUpdate,
			Deltas: []pkgactions.Delta{{
				Path:   "/spec/replicas",
				Before: int64(1),
				After:  int64(1),
			}},
		}},
	})
	if err != nil {
		t.Fatalf("ComputeDigest legacy scale noop: %v", err)
	}
	if defNoopPrev.FromPreview.Digest != wantLegacyScaleDigest {
		t.Fatalf("scale noop digest = %q, want legacy equal-delta digest %q", defNoopPrev.FromPreview.Digest, wantLegacyScaleDigest)
	}
	legacyScaleApproval := defNoopPrev.FromPreview
	legacyScaleApproval.Digest = wantLegacyScaleDigest
	beforeCalls := len(*calls)
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "defaulted"}, Parameters: json.RawMessage(`{"replicas":1}`),
		ExecutionID: "exec-noop-defaulted", FromPreview: &legacyScaleApproval,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("defaulted noop execute = %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"effects":[]`) {
		t.Fatalf("defaulted noop execute missing empty effects: %s", rec.Body.String())
	}
	var noopResp pkgactions.ExecuteResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &noopResp)
	if noopResp.Outcome != pkgactions.OutcomeNoop {
		t.Fatalf("outcome = %q, want noop", noopResp.Outcome)
	}
	assertNoPatchesSince("defaulted scale-to-1 noop", beforeCalls)

	// Drift live spec.replicas to 3 -> stale no-op approval must fail closed with 409 preview_mismatch and zero writes.
	mu.Lock()
	objects["/apis/apps/v1/namespaces/shop/deployments/defaulted"]["spec"].(map[string]any)["replicas"] = int64(3)
	objects["/apis/apps/v1/namespaces/shop/deployments/defaulted"]["metadata"].(map[string]any)["resourceVersion"] = "21"
	mu.Unlock()
	beforeCalls = len(*calls)
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "defaulted"}, Parameters: json.RawMessage(`{"replicas":1}`),
		ExecutionID: "exec-stale-noop-defaulted", FromPreview: &legacyScaleApproval,
	}, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale scale noop status = %d, want 409: %s", rec.Code, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodePreviewMismatch || e.Retry != pkgactions.RetryReapprove || e.Dispatch != pkgactions.DispatchNotDispatched {
		t.Fatalf("stale scale noop error = %+v", e)
	}
	assertNoPatchesSince("stale scale noop after drift", beforeCalls)

	// Plural scale no-op summaries (3 replicas and 0 replicas) also emit raw "changes":[].
	for _, tc := range []struct {
		replicas int64
		wantSum  string
	}{
		{3, "Deployment shop/defaulted is already at 3 replicas (no-op)"},
		{0, "Deployment shop/defaulted is already at 0 replicas (no-op)"},
	} {
		mu.Lock()
		objects["/apis/apps/v1/namespaces/shop/deployments/defaulted"]["spec"].(map[string]any)["replicas"] = tc.replicas
		mu.Unlock()
		rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/preview",
			map[string]any{"target": map[string]string{"namespace": "shop", "name": "defaulted"}, "parameters": map[string]int64{"replicas": tc.replicas}}, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("plural scale noop (%d) preview = %d: %s", tc.replicas, rec.Code, rec.Body.String())
		}
		assertRawEmptyChanges("plural scale noop", rec.Body.Bytes())
		var p pkgactions.PreviewResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &p)
		if p.Summary != tc.wantSum {
			t.Fatalf("scale noop (%d) summary = %q, want %q", tc.replicas, p.Summary, tc.wantSum)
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

	// 4. Deployment pause & Deployment resume (both UID + RV merge patch; handles omitted paused:false response).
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

	// Already-paused Deployment pause preview emits raw "changes":[] with legacy equal-delta digest;
	// execute returns 200 noop with no writes, and becomes 409 preview_mismatch after resume drifts paused -> false.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/pause/preview",
		`{"target":{"namespace":"shop","name":"paused-dep"}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("pause noop preview = %d: %s", rec.Code, rec.Body.String())
	}
	assertRawEmptyChanges("pause noop", rec.Body.Bytes())
	var pauseNoopPrev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &pauseNoopPrev)
	wantLegacyPauseDigest, err := resourceactions.ComputeDigest(resourceactions.DigestInput{
		Version:       pkgactions.ContractVersion,
		ActionID:      pkgactions.ActionDeploymentPause,
		ActionVersion: 1,
		Target: resourceactions.DigestTarget{
			Group:      "apps",
			Kind:       "Deployment",
			Namespace:  "shop",
			Name:       "paused-dep",
			UID:        "uid-pdep",
			APIVersion: "apps/v1",
		},
		Parameters: map[string]any{},
		Changes: []pkgactions.Change{{
			Object: pkgactions.ObjectRef{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Namespace:  "shop",
				Name:       "paused-dep",
				UID:        "uid-pdep",
			},
			ChangeType: pkgactions.ChangeTypeUpdate,
			Deltas: []pkgactions.Delta{{
				Path:   "/spec/paused",
				Before: true,
				After:  true,
			}},
		}},
	})
	if err != nil {
		t.Fatalf("ComputeDigest legacy pause noop: %v", err)
	}
	if pauseNoopPrev.FromPreview.Digest != wantLegacyPauseDigest {
		t.Fatalf("pause noop digest = %q, want legacy equal-delta digest %q", pauseNoopPrev.FromPreview.Digest, wantLegacyPauseDigest)
	}
	beforeCalls = len(*calls)
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/pause/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "paused-dep"}, ExecutionID: "exec-pause-noop", FromPreview: &pauseNoopPrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("pause noop execute = %d: %s", rec.Code, rec.Body.String())
	}
	assertNoPatchesSince("pause noop", beforeCalls)

	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/resume/preview",
		`{"target":{"namespace":"shop","name":"paused-dep"}}`, nil)
	var resumePrev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resumePrev)
	if pre := decodeTestPrecondition(t, resumePrev.FromPreview.Preconditions[0]); pre.Strategy != resourceactions.PreconditionResourceVersion {
		t.Fatalf("resume strategy = %q, want resource_version", pre.Strategy)
	}
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/resume/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "paused-dep"}, ExecutionID: "exec-resume-1", FromPreview: &resumePrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("resume execute = %d: %s", rec.Code, rec.Body.String())
	}

	beforeCalls = len(*calls)
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/pause/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "paused-dep"}, ExecutionID: "exec-pause-stale-noop", FromPreview: &pauseNoopPrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale pause noop status = %d, want 409: %s", rec.Code, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodePreviewMismatch || e.Retry != pkgactions.RetryReapprove || e.Dispatch != pkgactions.DispatchNotDispatched {
		t.Fatalf("stale pause noop error = %+v", e)
	}
	assertNoPatchesSince("stale pause noop after drift", beforeCalls)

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

func TestMountedD4RVGuardFreshExecuteBoundedRetryAndRefusals(t *testing.T) {
	var mu sync.Mutex
	uid := "dep-uid-1"
	rv := "10"
	replicas := int64(2)
	var patchRVs []string
	var onPatch func(sentRV string) (int, map[string]any)

	s, _ := setupInProcessK8sStub(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"apiVersion": "apps/v1", "kind": "Deployment",
				"metadata": map[string]any{"namespace": "shop", "name": "web", "uid": uid, "resourceVersion": rv, "generation": int64(1)},
				"spec":     map[string]any{"replicas": replicas},
			})
		case http.MethodPatch:
			body, _ := io.ReadAll(r.Body)
			var patch map[string]any
			_ = json.Unmarshal(body, &patch)
			meta, _ := patch["metadata"].(map[string]any)
			sentRV, _ := meta["resourceVersion"].(string)
			patchRVs = append(patchRVs, sentRV)
			if onPatch != nil {
				status, resp := onPatch(sentRV)
				if status != 0 {
					w.WriteHeader(status)
					_ = json.NewEncoder(w).Encode(resp)
					return
				}
			}
			if sp, ok := patch["spec"].(map[string]any); ok {
				if f, ok := sp["replicas"].(float64); ok {
					replicas = int64(f)
				}
			}
			rv = rv + "1"
			_ = json.NewEncoder(w).Encode(map[string]any{
				"apiVersion": "apps/v1", "kind": "Deployment",
				"metadata": map[string]any{"namespace": "shop", "name": "web", "uid": uid, "resourceVersion": rv, "generation": int64(2)},
				"spec":     map[string]any{"replicas": replicas},
			})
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

	conflictStatus := map[string]any{
		"kind": "Status", "apiVersion": "v1", "status": "Failure",
		"message": "Operation cannot be fulfilled on deployments.apps \"web\": the object has been modified",
		"reason":  "Conflict", "code": 409,
	}

	// 1. One successful retry after status-only RV churn: preview RV was 10, execute prepares at 11,
	// first PATCH conflicts after status churn bumps RV to 12, re-prepare verifies UID+digest, second PATCH with RV 12 succeeds.
	mu.Lock()
	rv = "11"
	replicas = 2
	patchRVs = nil
	attempt := 0
	onPatch = func(string) (int, map[string]any) {
		attempt++
		if attempt == 1 {
			rv = "12"
			return http.StatusConflict, conflictStatus
		}
		return 0, nil
	}
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: json.RawMessage(`{"replicas":5}`),
		ExecutionID: "retry-ok", FromPreview: &prev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("single retry status=%d, want 200: %s", rec.Code, rec.Body.String())
	}
	if len(patchRVs) != 2 || patchRVs[0] != "11" || patchRVs[1] != "12" {
		t.Fatalf("patchRVs = %v, want [11 12] (fresh prepared guard, never old preview RV 10)", patchRVs)
	}

	// 2. Persistent guarded conflict (both attempt 1 and retry conflict) -> 503 temporarily_unavailable, not_dispatched, retry: later.
	mu.Lock()
	rv = "20"
	replicas = 2
	patchRVs = nil
	onPatch = func(sent string) (int, map[string]any) {
		rv = sent + "-next"
		return http.StatusConflict, conflictStatus
	}
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: json.RawMessage(`{"replicas":5}`),
		ExecutionID: "persistent-conflict", FromPreview: &prev.FromPreview,
	}, nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("persistent conflict status=%d, want 503: %s", rec.Code, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeTemporarilyUnavailable || e.Retry != pkgactions.RetryLater || e.Dispatch != pkgactions.DispatchNotDispatched {
		t.Fatalf("persistent conflict error = %+v", e)
	}
	if len(patchRVs) != 2 {
		t.Fatalf("persistent conflict patch calls = %d, want 2 (1 initial + 1 retry)", len(patchRVs))
	}

	// 3. Conflict caused by material change (replicas 2 -> 4) -> 409 preview_mismatch, reapprove, no retry.
	mu.Lock()
	rv = "30"
	replicas = 2
	patchRVs = nil
	onPatch = func(string) (int, map[string]any) {
		rv = "31"
		replicas = 4
		return http.StatusConflict, conflictStatus
	}
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: json.RawMessage(`{"replicas":5}`),
		ExecutionID: "conflict-material", FromPreview: &prev.FromPreview,
	}, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("material conflict status=%d, want 409: %s", rec.Code, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodePreviewMismatch || e.Retry != pkgactions.RetryReapprove || e.Dispatch != pkgactions.DispatchNotDispatched {
		t.Fatalf("material conflict error = %+v", e)
	}
	if len(patchRVs) != 1 {
		t.Fatalf("material conflict must not retry: patch calls = %d, want 1", len(patchRVs))
	}

	// 4. Admission 409 with unchanged RV -> non-retryable refusal (422 action_not_applicable, retry: none, not_dispatched), no retry, redacted.
	mu.Lock()
	rv = "40"
	replicas = 2
	patchRVs = nil
	onPatch = func(string) (int, map[string]any) {
		return http.StatusConflict, map[string]any{
			"kind": "Status", "apiVersion": "v1", "status": "Failure",
			"message": "admission webhook 'secret-policy' returned 409 conflict",
			"reason":  "Conflict", "code": 409,
		}
	}
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: json.RawMessage(`{"replicas":5}`),
		ExecutionID: "admission-409-same-rv", FromPreview: &prev.FromPreview,
	}, nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("admission 409 unchanged RV status=%d, want 422: %s", rec.Code, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeActionNotApplicable || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchNotDispatched || strings.Contains(rec.Body.String(), "secret-policy") {
		t.Fatalf("admission 409 unchanged RV error = %+v body=%s", e, rec.Body.String())
	}
	if len(patchRVs) != 1 {
		t.Fatalf("admission 409 with unchanged RV must not retry: patch calls = %d, want 1", len(patchRVs))
	}

	// 5. Immutable UID 422 -> 409 target_replaced, retry none, no retry.
	mu.Lock()
	rv = "50"
	replicas = 2
	patchRVs = nil
	onPatch = func(string) (int, map[string]any) {
		return http.StatusUnprocessableEntity, map[string]any{
			"kind": "Status", "apiVersion": "v1", "status": "Failure",
			"message": `Deployment.apps "web" is invalid: metadata.uid: Invalid value: "dep-uid-1": field is immutable`,
			"reason":  "Invalid", "code": 422,
			"details": map[string]any{"causes": []any{map[string]any{
				"reason":  "FieldValueInvalid",
				"field":   "metadata.uid",
				"message": `Invalid value: "dep-uid-1": field is immutable`,
			}}},
		}
	}
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: json.RawMessage(`{"replicas":5}`),
		ExecutionID: "immutable-uid", FromPreview: &prev.FromPreview,
	}, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("immutable UID status=%d, want 409: %s", rec.Code, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeTargetReplaced || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchNotDispatched {
		t.Fatalf("immutable UID error = %+v", e)
	}
	if len(patchRVs) != 1 {
		t.Fatalf("immutable UID must not retry: patch calls = %d, want 1", len(patchRVs))
	}

	// 6. Non-conflict 422 admission refusal & 500 unknown dispatch must never retry.
	for _, tc := range []struct {
		name         string
		status       int
		resp         map[string]any
		wantStatus   int
		wantCode     pkgactions.ErrorCode
		wantDispatch pkgactions.DispatchState
	}{
		{
			name:   "admission_422",
			status: http.StatusUnprocessableEntity,
			resp: map[string]any{
				"kind": "Status", "apiVersion": "v1", "status": "Failure",
				"message": "ValidatingAdmissionPolicy 'max-replicas' denied request",
				"reason":  "Invalid", "code": 422,
			},
			wantStatus:   http.StatusUnprocessableEntity,
			wantCode:     pkgactions.ErrCodeActionNotApplicable,
			wantDispatch: pkgactions.DispatchNotDispatched,
		},
		{
			name:   "internal_500",
			status: http.StatusInternalServerError,
			resp: map[string]any{
				"kind": "Status", "apiVersion": "v1", "status": "Failure",
				"message": "etcd timeout",
				"reason":  "InternalError", "code": 500,
			},
			wantStatus:   http.StatusServiceUnavailable,
			wantCode:     pkgactions.ErrCodeDispatchUnknown,
			wantDispatch: pkgactions.DispatchUnknown,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			rv = "60"
			replicas = 2
			patchRVs = nil
			onPatch = func(string) (int, map[string]any) { return tc.status, tc.resp }
			mu.Unlock()
			rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", pkgactions.ExecuteRequest{
				Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: json.RawMessage(`{"replicas":5}`),
				ExecutionID: "no-retry-" + tc.name, FromPreview: &prev.FromPreview,
			}, nil)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status=%d, want %d: %s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if e := decodeD4Error(t, rec); e.Code != tc.wantCode || e.Retry != pkgactions.RetryNone || e.Dispatch != tc.wantDispatch {
				t.Fatalf("error = %+v", e)
			}
			if len(patchRVs) != 1 {
				t.Fatalf("must not retry on %s: patch calls = %d, want 1", tc.name, len(patchRVs))
			}
		})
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
