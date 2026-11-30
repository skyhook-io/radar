package server

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	authv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/strategicpatch"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

const sizingActionPathPrefix = "/api/resource-actions/apps/Deployment/setContainerResources"

func newMountedSizingDeployment() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]any{
			"namespace":       "prod",
			"name":            "web",
			"uid":             "uid-dep-1",
			"resourceVersion": "7",
			"generation":      int64(4),
		},
		"spec": map[string]any{
			"replicas": int64(3),
			"strategy": map[string]any{"type": "RollingUpdate"},
			"template": map[string]any{
				"spec": map[string]any{
					"initContainers": []any{
						map[string]any{"name": "init", "image": "init:1"},
					},
					"containers": []any{
						map[string]any{
							"name":  "proxy",
							"image": "proxy:1",
							"resources": map[string]any{
								"limits": map[string]any{"memory": "64Mi"},
							},
						},
						map[string]any{
							"name":  "api",
							"image": "checkout:1",
							"resources": map[string]any{
								"requests": map[string]any{"cpu": "250m", "memory": "128Mi"},
								"limits":   map[string]any{"cpu": "1", "memory": "256Mi", "example.com/device": "1"},
							},
						},
						map[string]any{
							"name":  "metrics",
							"image": "metrics:1",
						},
					},
				},
			},
		},
	}}
}

func findTestContainer(t *testing.T, obj *unstructured.Unstructured, name string) map[string]any {
	t.Helper()
	raw, _, err := unstructured.NestedFieldNoCopy(obj.Object, "spec", "template", "spec", "containers")
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range raw.([]any) {
		if c, ok := item.(map[string]any); ok && c["name"] == name {
			return c
		}
	}
	t.Fatalf("container %q not found", name)
	return nil
}

type sizingStubState struct {
	mu          sync.Mutex
	obj         *unstructured.Unstructured
	nextRV      string
	onPatch     func(sentPatch []byte, sentRV string) (int, map[string]any)
	admit       func(*unstructured.Unstructured)
	sarChecks   []authv1.ResourceAttributes
	patchCalls  []recordedK8sCall
	totalWrites int
}

func setupMountedSizingStub(t *testing.T, obj *unstructured.Unstructured) (*Server, *sizingStubState) {
	t.Helper()
	st := &sizingStubState{obj: obj.DeepCopy(), nextRV: "8"}
	s, _ := setupInProcessK8sStubWithResources(t, []k8s.APIResource{
		{Group: "apps", Version: "v1", Kind: "Deployment", Name: "deployments", Namespaced: true, Verbs: []string{"get", "list", "watch", "patch"}},
	}, func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		defer st.mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews":
			var ssar authv1.SelfSubjectAccessReview
			if err := json.NewDecoder(r.Body).Decode(&ssar); err != nil || ssar.Spec.ResourceAttributes == nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			st.sarChecks = append(st.sarChecks, *ssar.Spec.ResourceAttributes)
			ssar.APIVersion = authv1.SchemeGroupVersion.String()
			ssar.Kind = "SelfSubjectAccessReview"
			ssar.Status.Allowed = true
			_ = json.NewEncoder(w).Encode(ssar)
		case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/prod/deployments/web":
			_ = json.NewEncoder(w).Encode(st.obj.Object)
		case r.Method == http.MethodPatch && r.URL.Path == "/apis/apps/v1/namespaces/prod/deployments/web":
			body, _ := io.ReadAll(r.Body)
			st.totalWrites++
			st.patchCalls = append(st.patchCalls, recordedK8sCall{
				Method:      r.Method,
				Path:        r.URL.Path,
				ContentType: r.Header.Get("Content-Type"),
				Body:        string(body),
			})
			if r.Header.Get("Content-Type") != string(types.StrategicMergePatchType) {
				t.Errorf("expected strategic merge patch, got %q", r.Header.Get("Content-Type"))
				w.WriteHeader(http.StatusUnsupportedMediaType)
				return
			}
			var guard struct {
				Metadata struct {
					UID             string `json:"uid"`
					ResourceVersion string `json:"resourceVersion"`
				} `json:"metadata"`
			}
			if err := json.Unmarshal(body, &guard); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if st.onPatch != nil {
				if status, resp := st.onPatch(body, guard.Metadata.ResourceVersion); status != 0 {
					w.WriteHeader(status)
					_ = json.NewEncoder(w).Encode(resp)
					return
				}
			}
			if guard.Metadata.UID != string(st.obj.GetUID()) {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"kind": "Status", "apiVersion": "v1", "status": "Failure",
					"reason": "Invalid", "code": 422,
					"details": map[string]any{"causes": []any{map[string]any{
						"reason": "FieldValueInvalid", "field": "metadata.uid", "message": "field is immutable",
					}}},
				})
				return
			}
			if guard.Metadata.ResourceVersion != st.obj.GetResourceVersion() {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"kind": "Status", "apiVersion": "v1", "status": "Failure",
					"reason": "Conflict", "code": 409, "message": "object has been modified",
				})
				return
			}
			rawLive, err := json.Marshal(st.obj.Object)
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			merged, err := strategicpatch.StrategicMergePatch(rawLive, body, appsv1.Deployment{})
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var stored unstructured.Unstructured
			if err := json.Unmarshal(merged, &stored); err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			stored.SetResourceVersion(st.nextRV)
			st.nextRV += "1"
			stored.SetGeneration(st.obj.GetGeneration() + 1)
			if st.admit != nil {
				st.admit(&stored)
			}
			st.obj = stored.DeepCopy()
			_ = json.NewEncoder(w).Encode(stored.Object)
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404,
			})
		}
	})
	return s, st
}

func TestMountedD4SetContainerResourcesHappyNoopPatchAndFreshActorReceipt(t *testing.T) {
	t.Cleanup(k8s.SetTestLocalMode())
	human := &auth.User{Username: "alice@example.com", Groups: []string{"ops"}}

	for _, tc := range []struct {
		name      string
		container string
		dimension string
		args      map[string]any
		beforeReq any
		beforeLim any
		afterReq  any
		afterLim  any
	}{
		{"cpu_pair", "api", "cpu", map[string]any{"request": ".5", "limit": "2"}, "250m", "1", "500m", "2"},
		{"memory_limit_only", "api", "memory", map[string]any{"limit": "1Gi"}, "128Mi", "256Mi", "128Mi", "1Gi"},
		{"first_cpu_request", "metrics", "cpu", map[string]any{"request": "250m"}, nil, nil, "250m", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			orig := newMountedSizingDeployment()
			s, st := setupMountedSizingStub(t, orig)

			params := map[string]any{"container": tc.container, "resource": tc.dimension}
			maps.Copy(params, tc.args)
			rawParams, _ := json.Marshal(params)

			// Preview does not write and exposes clear before/after, deltas, and rollout note.
			rec := doD4Request(t, s.router, http.MethodPost, sizingActionPathPrefix+"/preview", map[string]any{
				"target":     map[string]string{"namespace": "prod", "name": "web"},
				"parameters": json.RawMessage(rawParams),
			}, human)
			if rec.Code != http.StatusOK {
				t.Fatalf("preview = %d: %s", rec.Code, rec.Body.String())
			}
			var prev pkgactions.PreviewResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &prev); err != nil {
				t.Fatal(err)
			}
			if st.totalWrites != 0 || prev.PreviewedAs.User != "alice@example.com" || len(prev.Changes) != 1 || len(prev.Changes[0].Deltas) == 0 {
				t.Fatalf("preview = %+v writes=%d", prev, st.totalWrites)
			}
			for _, hidden := range []string{"checkout:1", "proxy:1", "init:1"} {
				if strings.Contains(rec.Body.String(), hidden) {
					t.Fatalf("preview leaked pod template value %q: %s", hidden, rec.Body.String())
				}
			}
			detail := prev.Detail.(map[string]any)
			before := detail["before"].(map[string]any)
			after := detail["after"].(map[string]any)
			if detail["container"] != tc.container || detail["resource"] != tc.dimension ||
				before["request"] != tc.beforeReq || before["limit"] != tc.beforeLim ||
				after["request"] != tc.afterReq || after["limit"] != tc.afterLim ||
				!strings.Contains(detail["rollout"].(string), "rollout") {
				t.Fatalf("preview detail = %+v", detail)
			}

			// Simulate status-only RV churn before execute: execute must use fresh live RV "70", not preview RV "7".
			st.mu.Lock()
			st.obj.SetResourceVersion("70")
			st.mu.Unlock()

			rec = doD4Request(t, s.router, http.MethodPost, sizingActionPathPrefix+"/execute", pkgactions.ExecuteRequest{
				Target:      pkgactions.TargetRef{Namespace: "prod", Name: "web"},
				Parameters:  rawParams,
				ExecutionID: "exec-" + tc.name,
				FromPreview: &prev.FromPreview,
			}, human)
			if rec.Code != http.StatusOK {
				t.Fatalf("execute = %d: %s", rec.Code, rec.Body.String())
			}
			var execResp pkgactions.ExecuteResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &execResp); err != nil {
				t.Fatal(err)
			}
			if execResp.Outcome != pkgactions.OutcomeApplied || execResp.ExecutedAs == nil || execResp.ExecutedAs.User != "alice@example.com" ||
				len(execResp.Effects) != 1 || execResp.Effects[0].Generation != 5 || st.totalWrites != 1 {
				t.Fatalf("execute resp = %+v writes=%d", execResp, st.totalWrites)
			}

			// Verify exact named strategic merge patch omits peer containers and omitted requests/limits.
			patchBody := st.patchCalls[0].Body
			for _, forbidden := range []string{"proxy", "init", "image"} {
				if strings.Contains(patchBody, forbidden) {
					t.Fatalf("patch leaked peer/unrelated field %q: %s", forbidden, patchBody)
				}
			}
			if tc.args["request"] == nil && strings.Contains(patchBody, `"requests"`) {
				t.Fatalf("limit-only patch included requests: %s", patchBody)
			}
			if tc.args["limit"] == nil && strings.Contains(patchBody, `"limits"`) {
				t.Fatalf("request-only patch included limits: %s", patchBody)
			}
			if !strings.Contains(patchBody, `"resourceVersion":"70"`) || !strings.Contains(patchBody, `"uid":"uid-dep-1"`) {
				t.Fatalf("patch missing fresh execute-time RV/UID guard: %s", patchBody)
			}

			// Verify peer containers, initContainers, and extended resources survived untouched.
			stored := st.obj
			if initCs, _, _ := unstructured.NestedSlice(stored.Object, "spec", "template", "spec", "initContainers"); len(initCs) != 1 {
				t.Fatalf("initContainers lost: %v", initCs)
			}
			if dev, found, _ := unstructured.NestedString(findTestContainer(t, stored, "api"), "resources", "limits", "example.com/device"); !found || dev != "1" {
				t.Fatalf("extended resource lost: found=%v val=%q", found, dev)
			}
			if proxyLim, found, _ := unstructured.NestedString(findTestContainer(t, stored, "proxy"), "resources", "limits", "memory"); !found || proxyLim != "64Mi" {
				t.Fatalf("peer container proxy mutated: found=%v val=%q", found, proxyLim)
			}

			// Re-executing the stale preview after mutation must fail with 409 preview_mismatch and zero new writes.
			rec = doD4Request(t, s.router, http.MethodPost, sizingActionPathPrefix+"/execute", pkgactions.ExecuteRequest{
				Target:      pkgactions.TargetRef{Namespace: "prod", Name: "web"},
				Parameters:  rawParams,
				ExecutionID: "exec-stale-" + tc.name,
				FromPreview: &prev.FromPreview,
			}, human)
			if rec.Code != http.StatusConflict || st.totalWrites != 1 {
				t.Fatalf("stale execute = %d writes=%d body=%s", rec.Code, st.totalWrites, rec.Body.String())
			}
			if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodePreviewMismatch || e.Retry != pkgactions.RetryReapprove || e.Dispatch != pkgactions.DispatchNotDispatched {
				t.Fatalf("stale execute error = %+v", e)
			}
		})
	}

	// No-op when checked pair already matches requested pair (including equivalent unit spelling 0.25Gi == 256Mi).
	t.Run("unchanged_noop_no_stray_write", func(t *testing.T) {
		s, st := setupMountedSizingStub(t, newMountedSizingDeployment())
		params := json.RawMessage(`{"container":"api","resource":"memory","limit":"0.25Gi"}`)

		rec := doD4Request(t, s.router, http.MethodPost, sizingActionPathPrefix+"/preview", map[string]any{
			"target":     map[string]string{"namespace": "prod", "name": "web"},
			"parameters": params,
		}, human)
		if rec.Code != http.StatusOK {
			t.Fatalf("noop preview = %d: %s", rec.Code, rec.Body.String())
		}
		var prev pkgactions.PreviewResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &prev)
		if len(prev.Changes) != 0 || !strings.Contains(prev.Summary, "no-op") {
			t.Fatalf("noop preview = %+v", prev)
		}

		rec = doD4Request(t, s.router, http.MethodPost, sizingActionPathPrefix+"/execute", pkgactions.ExecuteRequest{
			Target:      pkgactions.TargetRef{Namespace: "prod", Name: "web"},
			Parameters:  params,
			ExecutionID: "exec-noop-1",
			FromPreview: &prev.FromPreview,
		}, human)
		if rec.Code != http.StatusOK || st.totalWrites != 0 {
			t.Fatalf("noop execute = %d writes=%d body=%s", rec.Code, st.totalWrites, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), `"effects":[]`) {
			t.Fatalf("noop response missing empty effects: %s", rec.Body.String())
		}
		var execResp pkgactions.ExecuteResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &execResp)
		if execResp.Outcome != pkgactions.OutcomeNoop || execResp.ExecutedAs == nil || execResp.ExecutedAs.User != "alice@example.com" {
			t.Fatalf("noop resp = %+v", execResp)
		}

		// If live state drifts AFTER a noop preview, execute must refuse with preview_mismatch rather than writing.
		st.mu.Lock()
		_ = unstructured.SetNestedField(findTestContainer(t, st.obj, "api"), "512Mi", "resources", "limits", "memory")
		st.mu.Unlock()
		rec = doD4Request(t, s.router, http.MethodPost, sizingActionPathPrefix+"/execute", pkgactions.ExecuteRequest{
			Target:      pkgactions.TargetRef{Namespace: "prod", Name: "web"},
			Parameters:  params,
			ExecutionID: "exec-noop-drifted",
			FromPreview: &prev.FromPreview,
		}, human)
		if rec.Code != http.StatusConflict || decodeD4Error(t, rec).Code != pkgactions.ErrCodePreviewMismatch || st.totalWrites != 0 {
			t.Fatalf("drifted noop execute = %d writes=%d body=%s", rec.Code, st.totalWrites, rec.Body.String())
		}
	})

	// Missing-request container with an existing limit: unchanged limit is a true no-op, not refused as a defaulting edit.
	t.Run("missing_request_unchanged_limit_noop", func(t *testing.T) {
		s, st := setupMountedSizingStub(t, newMountedSizingDeployment())
		params := json.RawMessage(`{"container":"proxy","resource":"memory","limit":"0.0625Gi"}`)

		rec := doD4Request(t, s.router, http.MethodPost, sizingActionPathPrefix+"/preview", map[string]any{
			"target":     map[string]string{"namespace": "prod", "name": "web"},
			"parameters": params,
		}, human)
		if rec.Code != http.StatusOK {
			t.Fatalf("missing-request noop preview = %d: %s", rec.Code, rec.Body.String())
		}
		var prev pkgactions.PreviewResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &prev)
		detail := prev.Detail.(map[string]any)
		before := detail["before"].(map[string]any)
		after := detail["after"].(map[string]any)
		if len(prev.Changes) != 0 || before["request"] != nil || before["limit"] != "64Mi" || after["request"] != nil || after["limit"] != "64Mi" {
			t.Fatalf("missing-request noop preview = %+v detail=%+v", prev, detail)
		}

		rec = doD4Request(t, s.router, http.MethodPost, sizingActionPathPrefix+"/execute", pkgactions.ExecuteRequest{
			Target:      pkgactions.TargetRef{Namespace: "prod", Name: "web"},
			Parameters:  params,
			ExecutionID: "exec-proxy-noop",
			FromPreview: &prev.FromPreview,
		}, human)
		if rec.Code != http.StatusOK || st.totalWrites != 0 || !strings.Contains(rec.Body.String(), `"outcome":"noop"`) || !strings.Contains(rec.Body.String(), `"effects":[]`) {
			t.Fatalf("missing-request noop execute = %d writes=%d body=%s", rec.Code, st.totalWrites, rec.Body.String())
		}
	})
}

func TestMountedD4SetContainerResourcesValidationRefusalsAndAccess(t *testing.T) {
	t.Cleanup(k8s.SetTestLocalMode())

	// 1. Closed schema & strict parameter decoding -> 400 invalid_request, zero K8s writes.
	s, st := setupMountedSizingStub(t, newMountedSizingDeployment())
	for _, rawBody := range []string{
		`{"target":{"namespace":"prod","name":"web"}}`,
		`{"target":{"namespace":"prod","name":"web"},"parameters":null}`,
		`{"target":{"namespace":"prod","name":"web"},"parameters":{}}`,
		`{"target":{"namespace":"prod","name":"web"},"parameters":{"container":"api","resource":"memory"}}`,
		`{"target":{"namespace":"prod","name":"web"},"parameters":{"container":"api","resource":"gpu","limit":"1"}}`,
		`{"target":{"namespace":"prod","name":"web"},"parameters":{"container":"API","resource":"cpu","request":"250m"}}`,
		`{"target":{"namespace":"prod","name":"web"},"parameters":{"container":null,"resource":"memory","limit":"512Mi"}}`,
		`{"target":{"namespace":"prod","name":"web"},"parameters":{"container":"api","resource":"memory","request":"256Mi","limit":null}}`,
		`{"target":{"namespace":"prod","name":"web"},"parameters":{"container":"api","resource":"memory","limit":""}}`,
		`{"target":{"namespace":"prod","name":"web"},"parameters":{"container":"api","resource":"cpu","request":"100.1m"}}`,
		`{"target":{"namespace":"prod","name":"web"},"parameters":{"container":"api","resource":"memory","limit":"8Ei"}}`,
		`{"target":{"namespace":"prod","name":"web"},"parameters":{"container":"api","resource":"memory","limit":"512Mi","extra":true}}`,
		`{"target":{"namespace":"prod","name":"web"},"parameters":{"container":"api","container":"proxy","resource":"memory","limit":"512Mi"}}`,
	} {
		rec := doD4Request(t, s.router, http.MethodPost, sizingActionPathPrefix+"/preview", rawBody, nil)
		if rec.Code != http.StatusBadRequest || decodeD4Error(t, rec).Code != pkgactions.ErrCodeInvalidRequest || st.totalWrites != 0 {
			t.Errorf("bad body %s: status=%d writes=%d body=%s", rawBody, rec.Code, st.totalWrites, rec.Body.String())
		}
	}

	// 2. Live target applicability refusals -> 422 action_not_applicable, zero writes.
	for _, tc := range []struct {
		name   string
		params map[string]any
		mutate func(*unstructured.Unstructured)
	}{
		{"missing_container", map[string]any{"container": "absent", "resource": "memory", "limit": "512Mi"}, nil},
		{"init_container", map[string]any{"container": "init", "resource": "memory", "limit": "512Mi"}, nil},
		{"limit_without_explicit_request", map[string]any{"container": "metrics", "resource": "memory", "limit": "512Mi"}, nil},
		{"existing_limit_without_request", map[string]any{"container": "proxy", "resource": "memory", "limit": "512Mi"}, nil},
		{"limit_below_retained_request", map[string]any{"container": "api", "resource": "memory", "limit": "64Mi"}, nil},
		{"request_exceeds_limit_pair", map[string]any{"container": "api", "resource": "cpu", "request": "2", "limit": "1"}, nil},
		{"pod_level_budget", map[string]any{"container": "api", "resource": "memory", "limit": "512Mi"}, func(o *unstructured.Unstructured) {
			_ = unstructured.SetNestedField(o.Object, "2Gi", "spec", "template", "spec", "resources", "requests", "memory")
		}},
		{"paused_deployment", map[string]any{"container": "api", "resource": "memory", "limit": "512Mi"}, func(o *unstructured.Unstructured) {
			_ = unstructured.SetNestedField(o.Object, true, "spec", "paused")
		}},
		{"terminating_deployment", map[string]any{"container": "api", "resource": "memory", "limit": "512Mi"}, func(o *unstructured.Unstructured) {
			_ = unstructured.SetNestedField(o.Object, "2026-11-30T10:00:00Z", "metadata", "deletionTimestamp")
		}},
		{"unsupported_live_quantity", map[string]any{"container": "api", "resource": "memory", "limit": "512Mi"}, func(o *unstructured.Unstructured) {
			_ = unstructured.SetNestedField(findTestContainer(t, o, "api"), "400m", "resources", "requests", "memory")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj := newMountedSizingDeployment()
			if tc.mutate != nil {
				tc.mutate(obj)
			}
			srv, state := setupMountedSizingStub(t, obj)
			rec := doD4Request(t, srv.router, http.MethodPost, sizingActionPathPrefix+"/preview", map[string]any{
				"target":     map[string]string{"namespace": "prod", "name": "web"},
				"parameters": tc.params,
			}, nil)
			if rec.Code != http.StatusUnprocessableEntity || state.totalWrites != 0 {
				t.Fatalf("%s: status=%d writes=%d body=%s", tc.name, rec.Code, state.totalWrites, rec.Body.String())
			}
			if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeActionNotApplicable || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchNotDispatched {
				t.Fatalf("%s error = %+v", tc.name, e)
			}
		})
	}

	// 3. /access checks Deployment get and patch only; /observe returns 422 action_not_applicable.
	t.Run("access_and_observe", func(t *testing.T) {
		srv, state := setupMountedSizingStub(t, newMountedSizingDeployment())
		rec := doD4Request(t, srv.router, http.MethodPost, sizingActionPathPrefix+"/access", `{"target":{"namespace":"prod","name":"web"}}`, nil)
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"access":"allowed"}` {
			t.Fatalf("access = %d %s", rec.Code, rec.Body.String())
		}
		if len(state.sarChecks) != 2 ||
			state.sarChecks[0].Group != "apps" || state.sarChecks[0].Resource != "deployments" || state.sarChecks[0].Verb != "get" || state.sarChecks[0].Name != "web" ||
			state.sarChecks[1].Group != "apps" || state.sarChecks[1].Resource != "deployments" || state.sarChecks[1].Verb != "patch" || state.sarChecks[1].Name != "web" {
			t.Fatalf("access SAR checks = %+v, want Deployment get+patch only", state.sarChecks)
		}

		obsRec := doD4Request(t, srv.router, http.MethodPost, sizingActionPathPrefix+"/observe", `{"executionId":"obs-1","target":{"namespace":"prod","name":"web"},"fromPreview":{"digest":"v1:sha256:0000000000000000000000000000000000000000000000000000000000000000","actionVersion":1,"apiVersion":"apps/v1","preconditions":[{"object":{"apiVersion":"apps/v1","kind":"Deployment","namespace":"prod","name":"web","uid":"uid-dep-1"},"strategy":"resource_version","uid":"uid-dep-1","resourceVersion":"7"}]}}`, nil)
		if obsRec.Code != http.StatusUnprocessableEntity || decodeD4Error(t, obsRec).Code != pkgactions.ErrCodeActionNotApplicable {
			t.Fatalf("observe = %d %s", obsRec.Code, obsRec.Body.String())
		}
	})
}

func TestMountedD4SetContainerResourcesDriftRetryAndAdmissionReceipts(t *testing.T) {
	t.Cleanup(k8s.SetTestLocalMode())

	// 1. Drift cases between preview and execute produce zero writes.
	for _, tc := range []struct {
		name       string
		mutateObj  func(*unstructured.Unstructured)
		execParams string
		wantStatus int
		wantCode   pkgactions.ErrorCode
		wantRetry  pkgactions.RetryPolicy
	}{
		{
			name: "target_replaced_with_no_containers",
			mutateObj: func(o *unstructured.Unstructured) {
				o.SetUID("uid-replacement")
				_ = unstructured.SetNestedSlice(o.Object, []any{}, "spec", "template", "spec", "containers")
			},
			wantStatus: http.StatusConflict, wantCode: pkgactions.ErrCodeTargetReplaced, wantRetry: pkgactions.RetryNone,
		},
		{
			name: "retained_request_drifted_and_limit_already_applied",
			mutateObj: func(o *unstructured.Unstructured) {
				c := findTestContainer(t, o, "api")
				_ = unstructured.SetNestedField(c, "256Mi", "resources", "requests", "memory")
				_ = unstructured.SetNestedField(c, "512Mi", "resources", "limits", "memory")
			},
			wantStatus: http.StatusConflict, wantCode: pkgactions.ErrCodePreviewMismatch, wantRetry: pkgactions.RetryReapprove,
		},
		{
			name: "replicas_drifted",
			mutateObj: func(o *unstructured.Unstructured) {
				_ = unstructured.SetNestedField(o.Object, int64(5), "spec", "replicas")
			},
			wantStatus: http.StatusConflict, wantCode: pkgactions.ErrCodePreviewMismatch, wantRetry: pkgactions.RetryReapprove,
		},
		{
			name: "container_image_drifted",
			mutateObj: func(o *unstructured.Unstructured) {
				findTestContainer(t, o, "api")["image"] = "checkout:2"
			},
			wantStatus: http.StatusConflict, wantCode: pkgactions.ErrCodePreviewMismatch, wantRetry: pkgactions.RetryReapprove,
		},
		{
			name: "pod_template_drifted",
			mutateObj: func(o *unstructured.Unstructured) {
				_ = unstructured.SetNestedField(o.Object, "release-2", "spec", "template", "metadata", "annotations", "deploy.example.com/version")
			},
			wantStatus: http.StatusConflict, wantCode: pkgactions.ErrCodePreviewMismatch, wantRetry: pkgactions.RetryReapprove,
		},
		{
			name:       "execute_drops_explicit_request_param",
			execParams: `{"container":"api","resource":"memory","limit":"512Mi"}`,
			wantStatus: http.StatusConflict, wantCode: pkgactions.ErrCodePreviewMismatch, wantRetry: pkgactions.RetryReapprove,
		},
		{
			name:       "paused_after_preview",
			mutateObj:  func(o *unstructured.Unstructured) { _ = unstructured.SetNestedField(o.Object, true, "spec", "paused") },
			wantStatus: http.StatusUnprocessableEntity, wantCode: pkgactions.ErrCodeActionNotApplicable, wantRetry: pkgactions.RetryNone,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, st := setupMountedSizingStub(t, newMountedSizingDeployment())
			previewParams := json.RawMessage(`{"container":"api","resource":"memory","request":"128Mi","limit":"512Mi"}`)
			rec := doD4Request(t, s.router, http.MethodPost, sizingActionPathPrefix+"/preview", map[string]any{
				"target":     map[string]string{"namespace": "prod", "name": "web"},
				"parameters": previewParams,
			}, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("preview = %d: %s", rec.Code, rec.Body.String())
			}
			var prev pkgactions.PreviewResponse
			_ = json.Unmarshal(rec.Body.Bytes(), &prev)

			if tc.mutateObj != nil {
				st.mu.Lock()
				tc.mutateObj(st.obj)
				st.mu.Unlock()
			}
			execParams := previewParams
			if tc.execParams != "" {
				execParams = json.RawMessage(tc.execParams)
			}
			rec = doD4Request(t, s.router, http.MethodPost, sizingActionPathPrefix+"/execute", pkgactions.ExecuteRequest{
				Target:      pkgactions.TargetRef{Namespace: "prod", Name: "web"},
				Parameters:  execParams,
				ExecutionID: "exec-" + tc.name,
				FromPreview: &prev.FromPreview,
			}, nil)
			if rec.Code != tc.wantStatus || st.totalWrites != 0 {
				t.Fatalf("%s: status=%d writes=%d body=%s", tc.name, rec.Code, st.totalWrites, rec.Body.String())
			}
			if e := decodeD4Error(t, rec); e.Code != tc.wantCode || e.Retry != tc.wantRetry || e.Dispatch != pkgactions.DispatchNotDispatched {
				t.Fatalf("%s error = %+v", tc.name, e)
			}
		})
	}

	// 2. Single guarded retry after status-only RV conflict succeeds on attempt 2.
	t.Run("single_guarded_retry_on_rv_conflict", func(t *testing.T) {
		s, st := setupMountedSizingStub(t, newMountedSizingDeployment())
		params := json.RawMessage(`{"container":"api","resource":"memory","limit":"512Mi"}`)
		rec := doD4Request(t, s.router, http.MethodPost, sizingActionPathPrefix+"/preview", map[string]any{
			"target":     map[string]string{"namespace": "prod", "name": "web"},
			"parameters": params,
		}, nil)
		var prev pkgactions.PreviewResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &prev)

		attempt := 0
		st.onPatch = func(_ []byte, _ string) (int, map[string]any) {
			attempt++
			if attempt == 1 {
				st.obj.SetResourceVersion("9")
				return http.StatusConflict, map[string]any{
					"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Conflict", "code": 409,
				}
			}
			return 0, nil
		}
		rec = doD4Request(t, s.router, http.MethodPost, sizingActionPathPrefix+"/execute", pkgactions.ExecuteRequest{
			Target:      pkgactions.TargetRef{Namespace: "prod", Name: "web"},
			Parameters:  params,
			ExecutionID: "exec-retry-1",
			FromPreview: &prev.FromPreview,
		}, nil)
		if rec.Code != http.StatusOK || st.totalWrites != 2 {
			t.Fatalf("retry execute = %d writes=%d body=%s", rec.Code, st.totalWrites, rec.Body.String())
		}
		if !strings.Contains(st.patchCalls[0].Body, `"resourceVersion":"7"`) || !strings.Contains(st.patchCalls[1].Body, `"resourceVersion":"9"`) {
			t.Fatalf("retry RVs = (%s, %s), want 7 then 9", st.patchCalls[0].Body, st.patchCalls[1].Body)
		}
	})

	// 3. Admission receipts: quantity alias succeeds; rewritten value, peer mutation, unchanged RV, or non-advancing generation -> 503 dispatch_unknown.
	for _, tc := range []struct {
		name       string
		admit      func(*unstructured.Unstructured)
		wantStatus int
		wantCode   pkgactions.ErrorCode
	}{
		{
			name: "quantity_alias_accepted",
			admit: func(o *unstructured.Unstructured) {
				_ = unstructured.SetNestedField(findTestContainer(t, o, "api"), "536870912", "resources", "limits", "memory")
			},
			wantStatus: http.StatusOK,
		},
		{
			name: "admission_rewrote_intended_limit",
			admit: func(o *unstructured.Unstructured) {
				_ = unstructured.SetNestedField(findTestContainer(t, o, "api"), "384Mi", "resources", "limits", "memory")
			},
			wantStatus: http.StatusServiceUnavailable, wantCode: pkgactions.ErrCodeDispatchUnknown,
		},
		{
			name: "admission_mutated_peer_container",
			admit: func(o *unstructured.Unstructured) {
				findTestContainer(t, o, "proxy")["image"] = "rewritten:2"
			},
			wantStatus: http.StatusServiceUnavailable, wantCode: pkgactions.ErrCodeDispatchUnknown,
		},
		{
			name: "admission_mutated_other_spec_field",
			admit: func(o *unstructured.Unstructured) {
				_ = unstructured.SetNestedField(o.Object, int64(9), "spec", "replicas")
			},
			wantStatus: http.StatusServiceUnavailable, wantCode: pkgactions.ErrCodeDispatchUnknown,
		},
		{
			name:       "version_missing",
			admit:      func(o *unstructured.Unstructured) { o.SetResourceVersion("") },
			wantStatus: http.StatusServiceUnavailable, wantCode: pkgactions.ErrCodeDispatchUnknown,
		},
		{
			name:       "version_unchanged",
			admit:      func(o *unstructured.Unstructured) { o.SetResourceVersion("7") },
			wantStatus: http.StatusServiceUnavailable, wantCode: pkgactions.ErrCodeDispatchUnknown,
		},
		{
			name:       "generation_did_not_advance",
			admit:      func(o *unstructured.Unstructured) { o.SetGeneration(4) },
			wantStatus: http.StatusServiceUnavailable, wantCode: pkgactions.ErrCodeDispatchUnknown,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			orig := newMountedSizingDeployment()
			s, st := setupMountedSizingStub(t, orig)
			st.admit = tc.admit
			params := json.RawMessage(`{"container":"api","resource":"memory","limit":"512Mi"}`)

			rec := doD4Request(t, s.router, http.MethodPost, sizingActionPathPrefix+"/preview", map[string]any{
				"target":     map[string]string{"namespace": "prod", "name": "web"},
				"parameters": params,
			}, nil)
			var prev pkgactions.PreviewResponse
			_ = json.Unmarshal(rec.Body.Bytes(), &prev)

			rec = doD4Request(t, s.router, http.MethodPost, sizingActionPathPrefix+"/execute", pkgactions.ExecuteRequest{
				Target:      pkgactions.TargetRef{Namespace: "prod", Name: "web"},
				Parameters:  params,
				ExecutionID: "exec-" + tc.name,
				FromPreview: &prev.FromPreview,
			}, nil)
			if rec.Code != tc.wantStatus || st.totalWrites != 1 {
				t.Fatalf("%s: status=%d writes=%d body=%s", tc.name, rec.Code, st.totalWrites, rec.Body.String())
			}
			if tc.wantStatus != http.StatusOK {
				if e := decodeD4Error(t, rec); e.Code != tc.wantCode || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchUnknown {
					t.Fatalf("%s error = %+v", tc.name, e)
				}
			} else {
				expected := orig.DeepCopy()
				_ = unstructured.SetNestedField(findTestContainer(t, expected, "api"), "536870912", "resources", "limits", "memory")
				if !reflect.DeepEqual(expected.Object["spec"], st.obj.Object["spec"]) {
					t.Fatal("stored spec differs from intended edit")
				}
			}
		})
	}
}

func TestMountedD4SetContainerResourcesPreviewRolloutAndSizingGuidance(t *testing.T) {
	t.Cleanup(k8s.SetTestLocalMode())

	for _, tc := range []struct {
		name     string
		strategy string
		replicas int64
		params   string
		want     []string
	}{
		{"raise_cpu", "RollingUpdate", 3, `{"container":"api","resource":"cpu","request":"500m"}`, []string{"750m more CPU", "lowers measured utilization"}},
		{"lower_cpu", "RollingUpdate", 4, `{"container":"api","resource":"cpu","request":"100m"}`, []string{"600m less CPU", "raises measured utilization"}},
		{"zero_replicas", "", 0, `{"container":"api","resource":"cpu","request":"500m"}`, []string{"zero replicas", "Future Pods"}},
		{"recreate_strategy", "Recreate", 1, `{"container":"api","resource":"cpu","request":"500m"}`, []string{"service interruption"}},
		{"inherited_limit_and_qos", "Recreate", 1, `{"container":"proxy","resource":"memory","request":"32Mi","limit":"2Gi"}`, []string{"inherited", "raises measured utilization", "Guaranteed QoS", "OOM-kill"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj := newMountedSizingDeployment()
			_ = unstructured.SetNestedField(obj.Object, tc.replicas, "spec", "replicas")
			_ = unstructured.SetNestedField(obj.Object, tc.strategy, "spec", "strategy", "type")
			s, st := setupMountedSizingStub(t, obj)

			rec := doD4Request(t, s.router, http.MethodPost, sizingActionPathPrefix+"/preview", map[string]any{
				"target":     map[string]string{"namespace": "prod", "name": "web"},
				"parameters": json.RawMessage(tc.params),
			}, nil)
			if rec.Code != http.StatusOK || st.totalWrites != 0 {
				t.Fatalf("%s: status=%d writes=%d body=%s", tc.name, rec.Code, st.totalWrites, rec.Body.String())
			}
			body := rec.Body.String()
			for _, needle := range tc.want {
				if !strings.Contains(body, needle) {
					t.Errorf("%s: missing %q in %s", tc.name, needle, body)
				}
			}
		})
	}
}
