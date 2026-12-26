package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	authv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	"github.com/skyhook-io/radar/pkg/k8score"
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
	cfg := &rest.Config{Host: "http://apiserver.test", Transport: rt, QPS: 50, Burst: 100}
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

func TestMountedD4NodeCordonUncordonAndLegacyParity(t *testing.T) {
	var (
		mu              sync.Mutex
		nodeUID         = "node-uid-1"
		nodeRV          = "10"
		unschedPresent  = false
		unschedValue    = false
		deleting        = false
		omitFalseOnSave = true
		stripNextPatch  = false
		denyPatchSAR    = false
		denyAllGets     = false
		getCount        = 0
		patchRVs        []string
		onPatch         func(sentRV string) (int, map[string]any)
		sarChecks       []map[string]any
	)

	makeNode := func() map[string]any {
		meta := map[string]any{
			"name":            "worker-1",
			"uid":             nodeUID,
			"resourceVersion": nodeRV,
			"generation":      int64(1),
		}
		if deleting {
			meta["deletionTimestamp"] = "2026-04-15T12:00:00Z"
		}
		spec := map[string]any{}
		if unschedPresent {
			spec["unschedulable"] = unschedValue
		}
		return map[string]any{
			"apiVersion": "v1",
			"kind":       "Node",
			"metadata":   meta,
			"spec":       spec,
		}
	}

	s, calls := setupInProcessK8sStubWithResources(t, []k8s.APIResource{
		{Group: "", Version: "v1", Kind: "Node", Name: "nodes", Namespaced: false, Verbs: []string{"get", "list", "watch", "patch"}},
	}, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		if r.Method == http.MethodPost && r.URL.Path == "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews" {
			var sar map[string]any
			_ = json.NewDecoder(r.Body).Decode(&sar)
			spec, _ := sar["spec"].(map[string]any)
			ra, _ := spec["resourceAttributes"].(map[string]any)
			sarChecks = append(sarChecks, ra)
			allowed := true
			if denyPatchSAR && ra["verb"] == "patch" {
				allowed = false
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"apiVersion": "authorization.k8s.io/v1",
				"kind":       "SelfSubjectAccessReview",
				"status":     map[string]any{"allowed": allowed},
			})
			return
		}

		if r.URL.Path != "/api/v1/nodes/worker-1" {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404})
			return
		}

		switch r.Method {
		case http.MethodGet:
			getCount++
			if denyAllGets {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Forbidden", "code": 403})
				return
			}
			_ = json.NewEncoder(w).Encode(makeNode())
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

			if !stripNextPatch {
				if sp, ok := patch["spec"].(map[string]any); ok {
					if raw, has := sp["unschedulable"]; has {
						switch v := raw.(type) {
						case bool:
							if !v && omitFalseOnSave {
								unschedPresent = false
								unschedValue = false
							} else {
								unschedPresent = true
								unschedValue = v
							}
						case nil:
							unschedPresent = false
							unschedValue = false
						}
					}
				}
			}
			nodeRV = nodeRV + "1"
			_ = json.NewEncoder(w).Encode(makeNode())
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})

	// Also wire a typed client backed by the same in-process RoundTripper for legacy /api/nodes/{name}/{cordon,uncordon}.
	typedClient, err := kubernetes.NewForConfig(k8s.GetConfig())
	if err != nil {
		t.Fatalf("kubernetes.NewForConfig: %v", err)
	}
	prevTyped := k8s.SetTestClient(typedClient)
	t.Cleanup(func() { k8s.SetTestClient(prevTyped) })

	// 1. Namespace target rejection across access/preview/execute and /observe refusal with zero K8s calls.
	beforeCalls := len(*calls)
	dummyFP := &pkgactions.FromPreview{
		Digest:        "v1:sha256:" + strings.Repeat("a", 64),
		ActionVersion: 1,
		APIVersion:    "v1",
		Preconditions: []json.RawMessage{json.RawMessage(`{"object":{"apiVersion":"v1","kind":"Node","name":"worker-1","uid":"node-uid-1"},"strategy":"resource_version","uid":"node-uid-1","resourceVersion":"10"}`)},
	}
	for _, verb := range []string{"cordon", "uncordon"} {
		for _, tc := range []struct {
			stage string
			body  any
		}{
			{"access", `{"target":{"namespace":"default","name":"worker-1"}}`},
			{"preview", `{"target":{"namespace":"default","name":"worker-1"}}`},
			{"execute", pkgactions.ExecuteRequest{Target: pkgactions.TargetRef{Namespace: "default", Name: "worker-1"}, ExecutionID: "exec-ns-reject", FromPreview: dummyFP}},
		} {
			rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Node/"+verb+"/"+tc.stage, tc.body, nil)
			if rec.Code != http.StatusBadRequest || decodeD4Error(t, rec).Code != pkgactions.ErrCodeInvalidRequest {
				t.Fatalf("%s/%s with namespace: status=%d body=%s", verb, tc.stage, rec.Code, rec.Body.String())
			}
		}
		obsRec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Node/"+verb+"/observe",
			pkgactions.ObserveRequest{ExecutionID: "exec-obs-node", Target: pkgactions.TargetRef{Name: "worker-1"}, FromPreview: dummyFP}, nil)
		if obsRec.Code != http.StatusUnprocessableEntity || decodeD4Error(t, obsRec).Code != pkgactions.ErrCodeActionNotApplicable {
			t.Fatalf("%s/observe: status=%d body=%s", verb, obsRec.Code, obsRec.Body.String())
		}
	}
	if len(*calls) != beforeCalls {
		t.Fatalf("rejected cluster-scope / observe calls unexpectedly hit Kubernetes: %+v", (*calls)[beforeCalls:])
	}

	// 2. Named cluster-scoped SSAR (/access): get + patch on nodes/worker-1 with empty namespace.
	for _, verb := range []string{"cordon", "uncordon"} {
		mu.Lock()
		sarChecks = nil
		denyPatchSAR = false
		mu.Unlock()
		rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Node/"+verb+"/access", `{"target":{"name":"worker-1"}}`, nil)
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"access":"allowed"}` {
			t.Fatalf("%s/access allowed: status=%d body=%s", verb, rec.Code, rec.Body.String())
		}
		mu.Lock()
		gotChecks := append([]map[string]any(nil), sarChecks...)
		mu.Unlock()
		if len(gotChecks) != 2 {
			t.Fatalf("%s/access SAR count = %d, want 2 (%+v)", verb, len(gotChecks), gotChecks)
		}
		wantVerbs := []string{"get", "patch"}
		for i, wantVerb := range wantVerbs {
			ra := gotChecks[i]
			ns, _ := ra["namespace"].(string)
			grp, _ := ra["group"].(string)
			if grp != "" || ra["version"] != "v1" || ra["resource"] != "nodes" || ns != "" || ra["name"] != "worker-1" || ra["verb"] != wantVerb {
				t.Fatalf("%s/access SAR[%d] = %+v, want group=\"\" version=v1 resource=nodes namespace=\"\" name=worker-1 verb=%s", verb, i, ra, wantVerb)
			}
		}

		mu.Lock()
		denyPatchSAR = true
		mu.Unlock()
		rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Node/"+verb+"/access", `{"target":{"name":"worker-1"}}`, nil)
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"access":"denied"}` {
			t.Fatalf("%s/access denied: status=%d body=%s", verb, rec.Code, rec.Body.String())
		}
	}

	// 3. Successful cordon (omitted spec.unschedulable -> true) + noop when already cordoned.
	rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Node/cordon/preview", `{"target":{"name":"worker-1"}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("cordon preview = %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"namespace"`) {
		t.Fatalf("cluster-scoped cordon preview must omit namespace: %s", rec.Body.String())
	}
	var cordonPrev pkgactions.PreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &cordonPrev); err != nil {
		t.Fatal(err)
	}
	if cordonPrev.Target.Namespace != "" || cordonPrev.Target.Name != "worker-1" || cordonPrev.Target.UID != "node-uid-1" || cordonPrev.Target.APIVersion != "v1" {
		t.Fatalf("cordon preview target = %+v", cordonPrev.Target)
	}
	if !strings.Contains(cordonPrev.Summary, "Node worker-1") || !strings.Contains(strings.ToLower(cordonPrev.Summary), "unschedulable") || strings.Contains(cordonPrev.Summary, "/worker-1") {
		t.Fatalf("cordon summary should explain scheduling change without slash: %q", cordonPrev.Summary)
	}
	if len(cordonPrev.Facts) != 0 {
		t.Fatalf("cluster-scoped node cordon facts = %+v, want empty", cordonPrev.Facts)
	}
	if len(cordonPrev.Changes) != 1 || len(cordonPrev.Changes[0].Deltas) != 1 ||
		cordonPrev.Changes[0].Deltas[0].Path != "/spec/unschedulable" ||
		cordonPrev.Changes[0].Deltas[0].Before != false || cordonPrev.Changes[0].Deltas[0].After != true {
		t.Fatalf("cordon preview changes = %+v", cordonPrev.Changes)
	}
	if pre := decodeTestPrecondition(t, cordonPrev.FromPreview.Preconditions[0]); pre.Strategy != resourceactions.PreconditionResourceVersion || pre.UID != "node-uid-1" || pre.ResourceVersion != "10" || pre.Object.Namespace != "" {
		t.Fatalf("cordon precondition = %+v", pre)
	}

	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Node/cordon/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Name: "worker-1"}, ExecutionID: "exec-cordon-1", FromPreview: &cordonPrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("cordon execute = %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"namespace"`) {
		t.Fatalf("cluster-scoped cordon execute must omit namespace: %s", rec.Body.String())
	}
	var cordonExec pkgactions.ExecuteResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &cordonExec)
	if cordonExec.Outcome != pkgactions.OutcomeApplied || len(cordonExec.Effects) != 1 || cordonExec.Effects[0].Object.Kind != "Node" || cordonExec.Effects[0].Object.Name != "worker-1" {
		t.Fatalf("cordon execute resp = %+v", cordonExec)
	}
	lastCall := (*calls)[len(*calls)-1]
	if lastCall.Method != http.MethodPatch || lastCall.Path != "/api/v1/nodes/worker-1" || lastCall.ContentType != "application/merge-patch+json" ||
		!strings.Contains(lastCall.Body, `"uid":"node-uid-1"`) || !strings.Contains(lastCall.Body, `"resourceVersion":"10"`) || !strings.Contains(lastCall.Body, `"unschedulable":true`) {
		t.Fatalf("cordon PATCH = %+v", lastCall)
	}

	// Already cordoned -> noop with zero PATCHes.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Node/cordon/preview", `{"target":{"name":"worker-1"}}`, nil)
	var cordonNoopPrev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &cordonNoopPrev)
	if strings.Contains(cordonNoopPrev.Summary, "/worker-1") || !strings.Contains(cordonNoopPrev.Summary, "Node worker-1") {
		t.Fatalf("cordon noop summary = %q", cordonNoopPrev.Summary)
	}
	beforeNoop := len(*calls)
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Node/cordon/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Name: "worker-1"}, ExecutionID: "exec-cordon-noop", FromPreview: &cordonNoopPrev.FromPreview,
	}, nil)
	var cordonNoopExec pkgactions.ExecuteResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &cordonNoopExec)
	if rec.Code != http.StatusOK || cordonNoopExec.Outcome != pkgactions.OutcomeNoop {
		t.Fatalf("cordon noop = (%d, %+v)", rec.Code, cordonNoopExec)
	}
	for _, c := range (*calls)[beforeNoop:] {
		if c.Method == http.MethodPatch {
			t.Fatalf("cordon noop unexpectedly dispatched PATCH: %+v", c)
		}
	}

	// 4. Successful uncordon: reviewed API sends spec.unschedulable=false and accepts BOTH
	// typed storage omitting the zero-value field and storage retaining explicit false.
	for _, tc := range []struct {
		name            string
		omitFalseOnSave bool
	}{
		{"typed_storage_omits_false", true},
		{"storage_retains_explicit_false", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			unschedPresent = true
			unschedValue = true
			omitFalseOnSave = tc.omitFalseOnSave
			mu.Unlock()

			rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Node/uncordon/preview", `{"target":{"name":"worker-1"}}`, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("uncordon preview = %d: %s", rec.Code, rec.Body.String())
			}
			var uncPrev pkgactions.PreviewResponse
			_ = json.Unmarshal(rec.Body.Bytes(), &uncPrev)
			if !strings.Contains(uncPrev.Summary, "Node worker-1") || !strings.Contains(strings.ToLower(uncPrev.Summary), "schedulable") || strings.Contains(uncPrev.Summary, "/worker-1") {
				t.Fatalf("uncordon summary should explain scheduling change without slash: %q", uncPrev.Summary)
			}
			if uncPrev.Changes[0].Deltas[0].Before != true || uncPrev.Changes[0].Deltas[0].After != false {
				t.Fatalf("uncordon delta = %+v", uncPrev.Changes[0].Deltas[0])
			}

			rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Node/uncordon/execute", pkgactions.ExecuteRequest{
				Target: pkgactions.TargetRef{Name: "worker-1"}, ExecutionID: "exec-uncordon-" + tc.name, FromPreview: &uncPrev.FromPreview,
			}, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("uncordon execute = %d: %s", rec.Code, rec.Body.String())
			}
			var uncExec pkgactions.ExecuteResponse
			_ = json.Unmarshal(rec.Body.Bytes(), &uncExec)
			if uncExec.Outcome != pkgactions.OutcomeApplied {
				t.Fatalf("uncordon outcome = %q, want applied", uncExec.Outcome)
			}
			lastPatch := (*calls)[len(*calls)-1]
			if lastPatch.Method != http.MethodPatch || lastPatch.ContentType != "application/merge-patch+json" || !strings.Contains(lastPatch.Body, `"unschedulable":false`) {
				t.Fatalf("uncordon PATCH = %+v, want merge-patch with unschedulable:false", lastPatch)
			}

			// Resulting stored state (omitted or explicit false) is read as schedulable:
			// uncordon becomes noop and cordon sees before:false -> after:true.
			rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Node/uncordon/preview", `{"target":{"name":"worker-1"}}`, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("post-uncordon preview = %d: %s", rec.Code, rec.Body.String())
			}
			var afterUncPrev pkgactions.PreviewResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &afterUncPrev); err != nil {
				t.Fatalf("decode post-uncordon preview: %v", err)
			}
			if afterUncPrev.Changes == nil || len(afterUncPrev.Changes) != 0 {
				t.Fatalf("post-uncordon changes = %#v, want empty array", afterUncPrev.Changes)
			}
			beforeNoopCalls := len(*calls)
			rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Node/uncordon/execute", pkgactions.ExecuteRequest{
				Target: pkgactions.TargetRef{Name: "worker-1"}, ExecutionID: "exec-uncordon-noop-" + tc.name, FromPreview: &afterUncPrev.FromPreview,
			}, nil)
			var afterUncExec pkgactions.ExecuteResponse
			_ = json.Unmarshal(rec.Body.Bytes(), &afterUncExec)
			if rec.Code != http.StatusOK || afterUncExec.Outcome != pkgactions.OutcomeNoop {
				t.Fatalf("post-uncordon noop = (%d, %+v)", rec.Code, afterUncExec)
			}
			for _, c := range (*calls)[beforeNoopCalls:] {
				if c.Method == http.MethodPatch {
					t.Fatalf("post-uncordon noop dispatched PATCH: %+v", c)
				}
			}
		})
	}

	// 5. Status churn: RV moves between preview and execute and conflicts once on status churn,
	// keeping digest unchanged and succeeding on the single guarded retry with the fresh RV.
	mu.Lock()
	nodeRV = "20"
	unschedPresent = false
	unschedValue = false
	omitFalseOnSave = true
	mu.Unlock()

	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Node/cordon/preview", `{"target":{"name":"worker-1"}}`, nil)
	var churnPrev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &churnPrev)

	mu.Lock()
	nodeRV = "21" // status churn after preview
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Node/cordon/preview", `{"target":{"name":"worker-1"}}`, nil)
	var churnPrev2 pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &churnPrev2)
	if churnPrev2.FromPreview.Digest != churnPrev.FromPreview.Digest {
		t.Fatalf("digest changed on status-only RV churn: %s != %s", churnPrev2.FromPreview.Digest, churnPrev.FromPreview.Digest)
	}

	mu.Lock()
	patchRVs = nil
	attempt := 0
	onPatch = func(string) (int, map[string]any) {
		attempt++
		if attempt == 1 {
			nodeRV = "22"
			return http.StatusConflict, map[string]any{
				"kind": "Status", "apiVersion": "v1", "status": "Failure",
				"message": `Operation cannot be fulfilled on nodes "worker-1": the object has been modified`,
				"reason":  "Conflict", "code": 409,
			}
		}
		return 0, nil
	}
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Node/cordon/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Name: "worker-1"}, ExecutionID: "exec-node-churn-retry", FromPreview: &churnPrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status churn retry status=%d body=%s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	gotRVs := append([]string(nil), patchRVs...)
	onPatch = nil
	mu.Unlock()
	if len(gotRVs) != 2 || gotRVs[0] != "21" || gotRVs[1] != "22" {
		t.Fatalf("node churn patchRVs = %v, want [21 22]", gotRVs)
	}

	// 6. Digest mismatch (concurrent scheduling state change) and target replacement (UID change).
	// churnPrev expected before:false -> after:true, while node is now cordoned (unschedulable:true).
	mu.Lock()
	patchRVs = nil
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Node/cordon/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Name: "worker-1"}, ExecutionID: "exec-node-mismatch", FromPreview: &churnPrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("digest mismatch status=%d, want 409: %s", rec.Code, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodePreviewMismatch || e.Retry != pkgactions.RetryReapprove || e.Dispatch != pkgactions.DispatchNotDispatched {
		t.Fatalf("digest mismatch err = %+v", e)
	}
	if len(patchRVs) != 0 {
		t.Fatalf("digest mismatch dispatched %d PATCHes, want 0", len(patchRVs))
	}

	mu.Lock()
	nodeUID = "node-uid-2"
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Node/cordon/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Name: "worker-1"}, ExecutionID: "exec-node-replaced", FromPreview: &churnPrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusConflict || decodeD4Error(t, rec).Code != pkgactions.ErrCodeTargetReplaced {
		t.Fatalf("replaced node: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "/worker-1") {
		t.Fatalf("replaced node message has stray slash: %s", rec.Body.String())
	}

	// 7. Terminating node & unconfirmed (stripped) write error formatting.
	mu.Lock()
	nodeUID = "node-uid-1"
	unschedPresent = false
	unschedValue = false
	deleting = true
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Node/cordon/preview", `{"target":{"name":"worker-1"}}`, nil)
	if rec.Code != http.StatusUnprocessableEntity || decodeD4Error(t, rec).Code != pkgactions.ErrCodeActionNotApplicable ||
		!strings.Contains(rec.Body.String(), "Node worker-1 is terminating") {
		t.Fatalf("terminating node: status=%d body=%s", rec.Code, rec.Body.String())
	}

	mu.Lock()
	deleting = false
	stripNextPatch = true
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Node/cordon/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Name: "worker-1"}, ExecutionID: "exec-node-stripped", FromPreview: &churnPrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("stripped node write status=%d, want 503: %s", rec.Code, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeDispatchUnknown || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchUnknown || strings.Contains(e.Message, "/worker-1") {
		t.Fatalf("stripped node write err = %+v", e)
	}

	// 8. Legacy HTTP /api/nodes/{name}/{cordon,uncordon}: PATCH-only (zero GETs), strategic merge patch, true/null wire payloads.
	mu.Lock()
	stripNextPatch = false
	denyAllGets = true
	getCount = 0
	mu.Unlock()
	beforeLegacy := len(*calls)

	for _, tc := range []struct {
		path     string
		wantMsg  string
		wantBody string
	}{
		{"/api/nodes/worker-1/cordon", `"Node cordoned"`, `{"spec":{"unschedulable":true}}`},
		{"/api/nodes/worker-1/uncordon", `"Node uncordoned"`, `{"spec":{"unschedulable":null}}`},
	} {
		rec := doD4Request(t, s.router, http.MethodPost, tc.path, ``, nil)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), tc.wantMsg) {
			t.Fatalf("legacy POST %s = (%d, %s), want 200 with %s", tc.path, rec.Code, rec.Body.String(), tc.wantMsg)
		}
		gotCall := (*calls)[len(*calls)-1]
		if gotCall.Method != http.MethodPatch || gotCall.Path != "/api/v1/nodes/worker-1" ||
			gotCall.ContentType != "application/strategic-merge-patch+json" || gotCall.Body != tc.wantBody {
			t.Fatalf("legacy POST %s sent %+v, want SMP %s", tc.path, gotCall, tc.wantBody)
		}
	}
	mu.Lock()
	legacyGets := getCount
	mu.Unlock()
	if legacyGets != 0 || len(*calls)-beforeLegacy != 2 {
		t.Fatalf("legacy node routes issued gets=%d totalCalls=%d, want 0/2", legacyGets, len(*calls)-beforeLegacy)
	}
}

func TestMountedD4JobSuspendResume(t *testing.T) {
	const path = "/apis/batch/v1/namespaces/shop/jobs/import"
	job := resourceActionFluxObject("batch/v1", "Job", "shop", "import", "uid-job", "10", nil)
	stub := newMountedFluxStub(t, nil, map[string]map[string]any{path: job})
	stub.server.listenAddress = "0.0.0.0"
	cache := k8s.GetDynamicResourceCache()
	cache.DiscoverAllCRDs()
	waitFor(t, 5*time.Second, func() bool { return cache.GetDiscoveryStatus() == k8score.CRDDiscoveryComplete })
	target := pkgactions.TargetRef{Namespace: "shop", Name: "import"}
	for _, tc := range []struct {
		verb, effect string
		want         bool
	}{
		{"suspend", "unfinished work", true},
		{"resume", "deadline", false},
	} {
		base := "/api/resource-actions/batch/Job/" + tc.verb
		req := pkgactions.PreviewRequest{Target: target}
		rec := doD4Request(t, stub.server.router, http.MethodPost, base+"/preview", req, nil)
		if rec.Code != 200 {
			t.Fatalf("%s preview = %d: %s", tc.verb, rec.Code, rec.Body.String())
		}
		var prev pkgactions.PreviewResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &prev); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(prev.Summary, tc.effect) || !strings.Contains(prev.Summary, "Pods") || len(prev.Changes) != 1 {
			t.Fatalf("preview = %+v", prev)
		}
		if delta := prev.Changes[0].Deltas[0]; delta.Path != "/spec/suspend" || delta.Before != !tc.want || delta.After != tc.want {
			t.Fatalf("delta = %+v", delta)
		}
		rec = doD4Request(t, stub.server.router, http.MethodPost, base+"/execute", pkgactions.ExecuteRequest{
			Target: target, ExecutionID: "job-" + tc.verb, FromPreview: &prev.FromPreview,
		}, nil)
		if rec.Code != 200 || job["spec"].(map[string]any)["suspend"] != tc.want {
			t.Fatalf("%s execute = %d: %s", tc.verb, rec.Code, rec.Body.String())
		}
		rec = doD4Request(t, stub.server.router, http.MethodPost, base+"/preview", req, nil)
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"changes":[]`) {
			t.Fatalf("noop = %d: %s", rec.Code, rec.Body.String())
		}
	}
}

func TestMountedD4JobGuards(t *testing.T) {
	const path = "/apis/batch/v1/namespaces/shop/jobs/import"
	target := pkgactions.TargetRef{Namespace: "shop", Name: "import"}
	job := &unstructured.Unstructured{Object: resourceActionFluxObject("batch/v1", "Job", "shop", "import", "uid-job", "10", map[string]any{"suspend": false, "managedBy": "kubernetes.io/job-controller"})}
	stub := newMountedFluxStub(t, nil, map[string]map[string]any{path: job.Object})
	cache := k8s.GetDynamicResourceCache()
	cache.DiscoverAllCRDs()
	waitFor(t, 5*time.Second, func() bool { return cache.GetDiscoveryStatus() == k8score.CRDDiscoveryComplete })
	const base = "/api/resource-actions/batch/Job/"
	preview := func(verb string) *httptest.ResponseRecorder {
		return doD4Request(t, stub.server.router, http.MethodPost, base+verb+"/preview", pkgactions.PreviewRequest{Target: target}, nil)
	}
	rec := preview("suspend")
	var prev pkgactions.PreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &prev); err != nil || rec.Code != 200 {
		t.Fatalf("preview = %d: %s", rec.Code, rec.Body.String())
	}
	if _, ok := prev.Facts["gitops"]; !ok {
		t.Fatal("missing GitOps fact")
	}
	execute := func() *httptest.ResponseRecorder {
		return doD4Request(t, stub.server.router, http.MethodPost, base+"suspend/execute", pkgactions.ExecuteRequest{Target: target, ExecutionID: "exec-job-stale", FromPreview: &prev.FromPreview}, nil)
	}
	for _, tc := range []struct{ name, field, value string }{
		{"finished", "status", `{"conditions":[{"type":"Complete","status":"True"}]}`},
		{"failed", "status", `{"conditions":[{"type":"Failed","status":"True"}]}`},
		{"failing", "status", `{"conditions":[{"type":"FailureTarget","status":"True"}]}`},
		{"finishing", "status", `{"conditions":[{"type":"SuccessCriteriaMet","status":"True"}]}`},
		{"deleting", "metadata", `{"deletionTimestamp":"2026-01-01T00:00:00Z"}`},
		{"queued", "metadata", `{"labels":{"kueue.x-k8s.io/queue-name":"ml"}}`},
		{"prebuilt", "metadata", `{"annotations":{"kueue.x-k8s.io/prebuilt-workload-name":"training"}}`},
		{"JobSet", "metadata", `{"ownerReferences":[{"controller":true,"kind":"JobSet","apiVersion":"jobset.x-k8s.io/v1alpha2"}]}`},
		{"Workflow", "metadata", `{"ownerReferences":[{"controller":true,"kind":"Workflow","apiVersion":"argoproj.io/v1alpha1"}]}`},
		{"collision", "metadata", `{"ownerReferences":[{"controller":true,"kind":"CronJob","apiVersion":"other.io/v1"}]}`},
		{"external", "spec", `{"managedBy":"example.org/controller"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			updated := job.DeepCopy()
			values, _ := updated.Object[tc.field].(map[string]any)
			if err := json.Unmarshal([]byte(tc.value), &values); err != nil {
				t.Fatal(err)
			}
			updated.Object[tc.field] = values
			stub.objects[path] = updated.Object
			for _, resp := range []*httptest.ResponseRecorder{preview("suspend"), preview("resume"), execute()} {
				assertD4ErrorResponse(t, resp, 422, pkgactions.ErrCodeActionNotApplicable, pkgactions.RetryNone, pkgactions.DispatchNotDispatched)
			}
		})
	}
	updated := job.DeepCopy()
	updated.Object["metadata"].(map[string]any)["ownerReferences"] = []any{map[string]any{"controller": true, "kind": "CronJob", "apiVersion": "batch/v1", "uid": "uid-cron"}}
	stub.objects[path] = updated.Object
	if rec := preview("suspend"); rec.Code != 200 || !strings.Contains(rec.Body.String(), "Forbid") || !strings.Contains(rec.Body.String(), "Replace") {
		t.Fatalf("CronJob run: %s", rec.Body.String())
	}
	assertD4ErrorResponse(t, execute(), 409, pkgactions.ErrCodePreviewMismatch, pkgactions.RetryReapprove, pkgactions.DispatchNotDispatched)
	for _, call := range *stub.calls {
		if call.Method == http.MethodPatch {
			t.Fatalf("unexpected patch: %+v", call)
		}
	}
}

func TestMountedD4JobWithUnlabelledKueueWorkload(t *testing.T) {
	job := &unstructured.Unstructured{Object: resourceActionFluxObject("batch/v1", "Job", "shop", "import", "uid-job", "10", map[string]any{"suspend": true})}
	gvr := schema.GroupVersionResource{Group: kueueGroup, Version: "v1beta2", Resource: "workloads"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{gvr: "WorkloadList"}, job, admissionWorkload(job, "owned"))
	s := setupMountedD4TestServer(t, Config{}, nil, dyn, kueueTestAPIResources())
	cache := k8s.GetDynamicResourceCache()
	cache.DiscoverAllCRDs()
	waitFor(t, 5*time.Second, func() bool { return cache.GetDiscoveryStatus() == k8score.CRDDiscoveryComplete })
	rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/batch/Job/resume/preview", `{"target":{"namespace":"shop","name":"import"}}`, nil)
	assertD4ErrorResponse(t, rec, 422, pkgactions.ErrCodeActionNotApplicable, pkgactions.RetryNone, pkgactions.DispatchNotDispatched)
}

func TestMountedD4JobQueueAccess(t *testing.T) {
	s, _ := setupInProcessK8sStubWithResources(t, kueueTestAPIResources(), func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/workloads") {
			_, _ = io.WriteString(w, `{"apiVersion":"kueue.x-k8s.io/v1beta2","kind":"WorkloadList","items":[]}`)
			return
		}
		if r.URL.Path != "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews" {
			http.NotFound(w, r)
			return
		}
		var review authv1.SelfSubjectAccessReview
		_ = json.NewDecoder(r.Body).Decode(&review)
		review.Status.Allowed = true
		_ = json.NewEncoder(w).Encode(review)
	})
	s.permCache = auth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)
	cache := k8s.GetDynamicResourceCache()
	cache.DiscoverAllCRDs()
	waitFor(t, 5*time.Second, func() bool { return cache.GetDiscoveryStatus() == k8score.CRDDiscoveryComplete })
	job := &unstructured.Unstructured{Object: resourceActionFluxObject("batch/v1", "Job", "shop", "import", "uid-job", "10", nil)}
	for _, tc := range []struct {
		access string
		status int
		retry  pkgactions.RetryPolicy
	}{
		{"allowed", 200, pkgactions.RetryNone},
		{"denied", 403, pkgactions.RetryNone},
		{"unknown", 503, pkgactions.RetryLater},
	} {
		user := &auth.User{Username: tc.access}
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"shop"}}
		if tc.access != "unknown" {
			perms.SetCanI("list", kueueGroup, "workloads", "shop", tc.access == "allowed")
		}
		s.seedUserPerms(user.Username, nil, perms)
		rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/batch/Job/resume/access", `{"target":{"namespace":"shop","name":"import"}}`, user)
		if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"access":"`+tc.access+`"}` {
			t.Fatalf("want %s, got %d: %s", tc.access, rec.Code, rec.Body.String())
		}
		if tc.access == "allowed" {
			continue
		}
		r := requestWithUser(http.MethodPost, "/", user)
		err, ok := s.checkJobQueue(r, job).(*resourceactions.Error)
		if !ok || err.Status != tc.status || err.Retry != tc.retry {
			t.Fatalf("%s: got %+v, want %d with retry %s", tc.access, err, tc.status, tc.retry)
		}
	}
}

func TestMountedD4JobQueueDeniedToRadar(t *testing.T) {
	s, _ := setupInProcessK8sStubWithResources(t, kueueTestAPIResources(), func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews"):
			var review authv1.SelfSubjectAccessReview
			_ = json.NewDecoder(r.Body).Decode(&review)
			review.Status.Allowed = review.Spec.ResourceAttributes.Resource == "jobs"
			_ = json.NewEncoder(w).Encode(review)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/jobs/import"):
			_ = json.NewEncoder(w).Encode(resourceActionFluxObject("batch/v1", "Job", "shop", "import", "uid-job", "10", nil))
		default:
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"Status","status":"Failure","reason":"Forbidden","code":403}`)
		}
	})
	cache := k8s.GetDynamicResourceCache()
	cache.DiscoverAllCRDs()
	waitFor(t, 5*time.Second, func() bool { return cache.GetDiscoveryStatus() == k8score.CRDDiscoveryComplete })
	s.permCache = auth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"shop"}}
	perms.SetCanI("list", kueueGroup, "workloads", "shop", true)
	s.seedUserPerms("operator", nil, perms)
	for _, user := range []*auth.User{nil, {Username: "operator"}} {
		const base = "/api/resource-actions/batch/Job/suspend/"
		const body = `{"target":{"namespace":"shop","name":"import"}}`
		rec := doD4Request(t, s.router, http.MethodPost, base+"access", body, user)
		if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"access":"denied"}` {
			t.Fatalf("access = %d: %s", rec.Code, rec.Body.String())
		}
		rec = doD4Request(t, s.router, http.MethodPost, base+"preview", body, user)
		assertD4ErrorResponse(t, rec, 403, pkgactions.ErrCodeForbidden, pkgactions.RetryNone, pkgactions.DispatchNotDispatched)
	}
}

func TestMountedD4JobReadOnly(t *testing.T) {
	s, _ := setupInProcessK8sStub(t, func(w http.ResponseWriter, r *http.Request) {
		var review authv1.SelfSubjectAccessReview
		_ = json.NewDecoder(r.Body).Decode(&review)
		a := review.Spec.ResourceAttributes
		if a == nil || a.Group != "batch" || a.Resource != "jobs" || a.Namespace != "shop" || a.Name != "import" || (a.Verb != "get" && a.Verb != "patch") {
			t.Fatalf("unexpected access check: %+v", a)
		}
		review.Status.Allowed = a.Verb == "get"
		_ = json.NewEncoder(w).Encode(review)
	})
	for _, verb := range []string{"suspend", "resume"} {
		rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/batch/Job/"+verb+"/access", `{"target":{"namespace":"shop","name":"import"}}`, nil)
		if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"access":"denied"}` {
			t.Fatalf("access = %d: %s", rec.Code, rec.Body.String())
		}
	}
}
