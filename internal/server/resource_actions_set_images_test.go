package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	authv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/pkg/readreason"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func deepCopyJSONMap(t *testing.T, src map[string]any) map[string]any {
	t.Helper()
	return runtime.DeepCopyJSON(src)
}

func applySMPContainerImages(obj map[string]any, patch map[string]any, rewrite func(cType, name, image string) string) {
	specPatch, _ := patch["spec"].(map[string]any)
	tmplPatch, _ := specPatch["template"].(map[string]any)
	podSpecPatch, _ := tmplPatch["spec"].(map[string]any)
	if podSpecPatch == nil {
		return
	}
	spec := obj["spec"].(map[string]any)
	tmpl := spec["template"].(map[string]any)
	podSpec := tmpl["spec"].(map[string]any)

	for _, pair := range []struct {
		field string
		cType string
	}{
		{"containers", pkgactions.WorkloadContainerTypeRegular},
		{"initContainers", pkgactions.WorkloadContainerTypeInit},
	} {
		patchList, _ := podSpecPatch[pair.field].([]any)
		if len(patchList) == 0 {
			continue
		}
		liveList, _ := podSpec[pair.field].([]any)
		for _, rawP := range patchList {
			pItem, _ := rawP.(map[string]any)
			pName, _ := pItem["name"].(string)
			pImage, _ := pItem["image"].(string)
			if rewrite != nil {
				pImage = rewrite(pair.cType, pName, pImage)
			}
			for _, rawL := range liveList {
				lItem, _ := rawL.(map[string]any)
				if lItem["name"] == pName {
					lItem["image"] = pImage
					break
				}
			}
		}
	}
}

func TestMountedD4SetImagesKindsNarrowPatchNoopAndObserve(t *testing.T) {
	objects := map[string]map[string]any{
		"/apis/apps/v1/namespaces/shop/deployments/web": {
			"apiVersion": "apps/v1", "kind": "Deployment",
			"metadata": map[string]any{
				"namespace": "shop", "name": "web", "uid": "uid-dep-1", "resourceVersion": "10", "generation": int64(1),
				"labels":      map[string]any{"app": "web"},
				"annotations": map[string]any{"owner": "team-a"},
			},
			"spec": map[string]any{
				"replicas": int64(2),
				"strategy": map[string]any{"type": "RollingUpdate"},
				"template": map[string]any{
					"metadata": map[string]any{"labels": map[string]any{"app": "web"}},
					"spec": map[string]any{
						"containers": []any{
							map[string]any{"name": "app", "image": "repo/app:v1", "env": []any{map[string]any{"name": "SECRET_KEY", "value": "do-not-leak"}}},
							map[string]any{"name": "sidecar", "image": "repo/sidecar:v1"},
						},
						"initContainers": []any{
							map[string]any{"name": "migrate", "image": "repo/migrate:v1"},
						},
					},
				},
			},
		},
		"/apis/apps/v1/namespaces/shop/statefulsets/db": {
			"apiVersion": "apps/v1", "kind": "StatefulSet",
			"metadata": map[string]any{"namespace": "shop", "name": "db", "uid": "uid-sts-1", "resourceVersion": "20", "generation": int64(1)},
			"spec": map[string]any{
				"replicas":       int64(3),
				"updateStrategy": map[string]any{"type": "RollingUpdate", "rollingUpdate": map[string]any{"partition": int64(1)}},
				"template": map[string]any{
					"spec": map[string]any{
						"containers": []any{map[string]any{"name": "db", "image": "postgres:16"}},
					},
				},
			},
		},
		"/apis/apps/v1/namespaces/ops/daemonsets/agent": {
			"apiVersion": "apps/v1", "kind": "DaemonSet",
			"metadata": map[string]any{"namespace": "ops", "name": "agent", "uid": "uid-ds-1", "resourceVersion": "30", "generation": int64(1)},
			"spec": map[string]any{
				"updateStrategy": map[string]any{"type": "OnDelete"},
				"template": map[string]any{
					"spec": map[string]any{
						"containers": []any{map[string]any{"name": "agent", "image": "agent:v1"}},
					},
				},
			},
		},
	}

	var mu sync.Mutex
	s, calls := setupInProcessK8sStub(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		obj, ok := objects[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404})
			return
		}
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(obj)
		case http.MethodPatch:
			body, _ := io.ReadAll(r.Body)
			var patch map[string]any
			_ = json.Unmarshal(body, &patch)
			applySMPContainerImages(obj, patch, nil)
			meta := obj["metadata"].(map[string]any)
			meta["resourceVersion"] = meta["resourceVersion"].(string) + "1"
			meta["generation"] = meta["generation"].(int64) + 1
			_ = json.NewEncoder(w).Encode(obj)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})

	// 1. Rollout set-images is NOT in the public D4 API -> 404 action_not_found.
	rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/set-images/preview",
		`{"target":{"namespace":"shop","name":"canary"},"parameters":{"updates":[{"type":"container","name":"app","image":"app:v2"}]}}`, nil)
	if rec.Code != http.StatusNotFound || decodeD4Error(t, rec).Code != pkgactions.ErrCodeActionNotFound {
		t.Fatalf("Rollout set-images preview: status=%d body=%s, want 404 action_not_found", rec.Code, rec.Body.String())
	}

	// 2. Deployment preview + execute with parameter reorder, exact/narrow SMP, no replay marker, and redaction.
	previewParams := `{"updates":[{"type":"initContainer","name":"migrate","image":"repo/migrate:v2"},{"type":"container","name":"app","image":"repo/app:v2"},{"type":"container","name":"sidecar","image":"repo/sidecar:v1"}]}`
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/set-images/preview",
		fmt.Sprintf(`{"target":{"namespace":"shop","name":"web"},"parameters":%s}`, previewParams), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("deployment set-images preview = %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "do-not-leak") || strings.Contains(rec.Body.String(), "SECRET_KEY") {
		t.Fatalf("preview leaked pod template env/secret: %s", rec.Body.String())
	}
	var depPrev pkgactions.PreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &depPrev); err != nil {
		t.Fatal(err)
	}
	// Execute with parameters in a different order (harmless parameter reorder).
	execParams := json.RawMessage(`{"updates":[{"type":"container","name":"sidecar","image":"repo/sidecar:v1"},{"type":"container","name":"app","image":"repo/app:v2"},{"type":"initContainer","name":"migrate","image":"repo/migrate:v2"}]}`)
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/set-images/execute", pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "shop", Name: "web"},
		Parameters:  execParams,
		ExecutionID: "exec-img-dep-1",
		FromPreview: &depPrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("deployment set-images execute = %d: %s", rec.Code, rec.Body.String())
	}
	var depExec pkgactions.ExecuteResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &depExec); err != nil {
		t.Fatal(err)
	}
	if depExec.Outcome != pkgactions.OutcomeApplied || len(depExec.Effects) != 1 || depExec.Effects[0].ResourceVersion != "101" {
		t.Fatalf("deployment execute resp = %+v", depExec)
	}

	// Verify exact/narrow Strategic Merge Patch: ONLY uid, resourceVersion, and changed containers (sidecar omitted, no annotations/markers).
	lastCall := (*calls)[len(*calls)-1]
	if lastCall.Method != http.MethodPatch || lastCall.ContentType != string(types.StrategicMergePatchType) {
		t.Fatalf("expected StrategicMergePatchType, got %+v", lastCall)
	}
	var sentPatch map[string]any
	if err := json.Unmarshal([]byte(lastCall.Body), &sentPatch); err != nil {
		t.Fatal(err)
	}
	wantPatch := map[string]any{
		"metadata": map[string]any{"uid": "uid-dep-1", "resourceVersion": "10"},
		"spec": map[string]any{
			"template": map[string]any{
				"spec": map[string]any{
					"containers":     []any{map[string]any{"name": "app", "image": "repo/app:v2"}},
					"initContainers": []any{map[string]any{"name": "migrate", "image": "repo/migrate:v2"}},
				},
			},
		},
	}
	if !reflect.DeepEqual(sentPatch, wantPatch) {
		t.Fatalf("narrow SMP mismatch:\n got: %#v\nwant: %#v", sentPatch, wantPatch)
	}
	if strings.Contains(lastCall.Body, "execution-id") || strings.Contains(lastCall.Body, "action-provenance") || strings.Contains(lastCall.Body, "sidecar") {
		t.Fatalf("SMP must not include replay markers or unchanged containers: %s", lastCall.Body)
	}

	// /observe is not applicable (no replay marker).
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/set-images/observe", pkgactions.ObserveRequest{
		ExecutionID: "exec-img-dep-1",
		Target:      pkgactions.TargetRef{Namespace: "shop", Name: "web"},
		FromPreview: &depPrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusUnprocessableEntity || decodeD4Error(t, rec).Code != pkgactions.ErrCodeActionNotApplicable {
		t.Fatalf("observe on set-images: status=%d body=%s, want 422 action_not_applicable", rec.Code, rec.Body.String())
	}

	// 3. No-op after images already match -> 200 noop with effects: [] and zero PATCHes.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/set-images/preview",
		`{"target":{"namespace":"shop","name":"web"},"parameters":{"updates":[{"type":"container","name":"app","image":"repo/app:v2"}]}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("noop preview = %d: %s", rec.Code, rec.Body.String())
	}
	var noopPrev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &noopPrev)
	beforeNoopCalls := len(*calls)
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/set-images/execute", pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "shop", Name: "web"},
		Parameters:  json.RawMessage(`{"updates":[{"type":"container","name":"app","image":"repo/app:v2"}]}`),
		ExecutionID: "exec-img-noop",
		FromPreview: &noopPrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("noop execute = %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"outcome":"noop"`) || !strings.Contains(rec.Body.String(), `"effects":[]`) {
		t.Fatalf("noop execute body = %s", rec.Body.String())
	}
	for _, c := range (*calls)[beforeNoopCalls:] {
		if c.Method == http.MethodPatch {
			t.Fatalf("noop execute issued PATCH: %+v", c)
		}
	}

	// 4. StatefulSet (partitioned warning) and DaemonSet (OnDelete warning) preview + execute.
	for _, tc := range []struct {
		id, ns, name, container, image, wantWarn, wantPath string
	}{
		{"apps/StatefulSet/set-images", "shop", "db", "db", "postgres:17", "partitioned_rollout", "/apis/apps/v1/namespaces/shop/statefulsets/db"},
		{"apps/DaemonSet/set-images", "ops", "agent", "agent", "agent:v2", "on_delete_strategy", "/apis/apps/v1/namespaces/ops/daemonsets/agent"},
	} {
		params := json.RawMessage(fmt.Sprintf(`{"updates":[{"type":"container","name":%q,"image":%q}]}`, tc.container, tc.image))
		rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/"+tc.id+"/preview",
			pkgactions.PreviewRequest{Target: pkgactions.TargetRef{Namespace: tc.ns, Name: tc.name}, Parameters: params}, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s preview = %d: %s", tc.id, rec.Code, rec.Body.String())
		}
		var prev pkgactions.PreviewResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &prev)
		if len(prev.Warnings) != 1 || prev.Warnings[0].Code != tc.wantWarn {
			t.Fatalf("%s warnings = %+v, want %q", tc.id, prev.Warnings, tc.wantWarn)
		}
		rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/"+tc.id+"/execute", pkgactions.ExecuteRequest{
			Target: pkgactions.TargetRef{Namespace: tc.ns, Name: tc.name}, Parameters: params,
			ExecutionID: "exec-" + tc.name, FromPreview: &prev.FromPreview,
		}, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s execute = %d: %s", tc.id, rec.Code, rec.Body.String())
		}
		last := (*calls)[len(*calls)-1]
		if last.Path != tc.wantPath || last.ContentType != string(types.StrategicMergePatchType) {
			t.Fatalf("%s patch = %+v, want path %q SMP", tc.id, last, tc.wantPath)
		}
	}
}

func TestMountedD4SetImagesNamesakeReplacementDriftConflictRetryAndStoredRewrite(t *testing.T) {
	var mu sync.Mutex
	uid := "uid-dep-1"
	rv := "10"
	appImage := "repo/app:v1"
	sidecarImage := "repo/sidecar:v1"
	containersOrder := []string{"app", "sidecar"}
	strategyType := "RollingUpdate"
	paused := false
	var patchRVs []string
	var onPatch func(sentRV string) (int, map[string]any, func(string, string, string) string)

	buildDep := func() map[string]any {
		containers := make([]any, 0, len(containersOrder))
		for _, name := range containersOrder {
			img := appImage
			if name == "sidecar" {
				img = sidecarImage
			}
			containers = append(containers, map[string]any{"name": name, "image": img})
		}
		return map[string]any{
			"apiVersion": "apps/v1", "kind": "Deployment",
			"metadata": map[string]any{"namespace": "shop", "name": "web", "uid": uid, "resourceVersion": rv, "generation": int64(1)},
			"spec": map[string]any{
				"replicas": int64(2),
				"paused":   paused,
				"strategy": map[string]any{"type": strategyType},
				"template": map[string]any{
					"spec": map[string]any{"containers": containers},
				},
			},
		}
	}

	s, _ := setupInProcessK8sStub(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(buildDep())
		case http.MethodPatch:
			body, _ := io.ReadAll(r.Body)
			var patch map[string]any
			_ = json.Unmarshal(body, &patch)
			meta, _ := patch["metadata"].(map[string]any)
			sentRV, _ := meta["resourceVersion"].(string)
			patchRVs = append(patchRVs, sentRV)
			var rewrite func(string, string, string) string
			if onPatch != nil {
				status, resp, rw := onPatch(sentRV)
				if status != 0 {
					w.WriteHeader(status)
					_ = json.NewEncoder(w).Encode(resp)
					return
				}
				rewrite = rw
			}
			obj := buildDep()
			applySMPContainerImages(obj, patch, rewrite)
			obj["metadata"].(map[string]any)["resourceVersion"] = rv + "1"
			obj["metadata"].(map[string]any)["generation"] = int64(2)
			_ = json.NewEncoder(w).Encode(obj)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})

	params := json.RawMessage(`{"updates":[{"type":"container","name":"app","image":"repo/app:v2"}]}`)
	rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/set-images/preview",
		pkgactions.PreviewRequest{Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: params}, nil)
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

	// 1. Namesake replacement before execute -> 409 target_replaced, retry: none, 0 patches.
	mu.Lock()
	uid = "uid-dep-replacement"
	patchRVs = nil
	onPatch = nil
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/set-images/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: params,
		ExecutionID: "exec-replaced-pre", FromPreview: &prev.FromPreview,
	}, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("namesake pre-dispatch status=%d, want 409: %s", rec.Code, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeTargetReplaced || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchNotDispatched {
		t.Fatalf("namesake pre-dispatch error = %+v", e)
	}
	if len(patchRVs) != 0 {
		t.Fatalf("namesake pre-dispatch issued patches: %v", patchRVs)
	}

	// 2. Namesake replacement mid-flight (immutable UID 422 on PATCH) -> 409 target_replaced, retry: none, 1 patch (no retry).
	mu.Lock()
	uid = "uid-dep-1"
	rv = "10"
	patchRVs = nil
	onPatch = func(string) (int, map[string]any, func(string, string, string) string) {
		return http.StatusUnprocessableEntity, map[string]any{
			"kind": "Status", "apiVersion": "v1", "status": "Failure",
			"message": `Deployment.apps "web" is invalid: metadata.uid: Invalid value: "uid-dep-1": field is immutable`,
			"reason":  "Invalid", "code": 422,
			"details": map[string]any{"causes": []any{map[string]any{
				"reason":  "FieldValueInvalid",
				"field":   "metadata.uid",
				"message": `Invalid value: "uid-dep-1": field is immutable`,
			}}},
		}, nil
	}
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/set-images/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: params,
		ExecutionID: "exec-replaced-patch", FromPreview: &prev.FromPreview,
	}, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("namesake patch status=%d, want 409: %s", rec.Code, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeTargetReplaced || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchNotDispatched {
		t.Fatalf("namesake patch error = %+v", e)
	}
	if len(patchRVs) != 1 {
		t.Fatalf("namesake patch must not retry: %v", patchRVs)
	}

	// 3. Changed live image, changed strategy, changed paused, and live container reorder -> 409 preview_mismatch (retry: reapprove), 0 patches.
	for _, tc := range []struct {
		name  string
		setup func()
		reset func()
	}{
		{"changed_image", func() { appImage = "repo/app:v1.5" }, func() { appImage = "repo/app:v1" }},
		{"changed_strategy", func() { strategyType = "Recreate" }, func() { strategyType = "RollingUpdate" }},
		{"changed_paused", func() { paused = true }, func() { paused = false }},
		{"reordered_live_containers", func() { containersOrder = []string{"sidecar", "app"} }, func() { containersOrder = []string{"app", "sidecar"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			uid = "uid-dep-1"
			rv = "15"
			patchRVs = nil
			onPatch = nil
			tc.setup()
			mu.Unlock()
			t.Cleanup(func() {
				mu.Lock()
				tc.reset()
				mu.Unlock()
			})

			rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/set-images/execute", pkgactions.ExecuteRequest{
				Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: params,
				ExecutionID: "exec-drift-" + tc.name, FromPreview: &prev.FromPreview,
			}, nil)
			if rec.Code != http.StatusConflict {
				t.Fatalf("%s status=%d, want 409: %s", tc.name, rec.Code, rec.Body.String())
			}
			if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodePreviewMismatch || e.Retry != pkgactions.RetryReapprove || e.Dispatch != pkgactions.DispatchNotDispatched {
				t.Fatalf("%s error = %+v", tc.name, e)
			}
			if len(patchRVs) != 0 {
				t.Fatalf("%s issued patches: %v", tc.name, patchRVs)
			}
		})
	}

	// 4. Status-only 409 conflict: preview RV was 10, execute prepares at 11, first PATCH gets 409 after status bump to 12, single guarded retry with RV 12 succeeds.
	mu.Lock()
	uid = "uid-dep-1"
	rv = "11"
	patchRVs = nil
	attempt := 0
	onPatch = func(string) (int, map[string]any, func(string, string, string) string) {
		attempt++
		if attempt == 1 {
			rv = "12"
			return http.StatusConflict, conflictStatus, nil
		}
		return 0, nil, nil
	}
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/set-images/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: params,
		ExecutionID: "exec-status-conflict-ok", FromPreview: &prev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status-only conflict retry status=%d, want 200: %s", rec.Code, rec.Body.String())
	}
	if !reflect.DeepEqual(patchRVs, []string{"11", "12"}) {
		t.Fatalf("status-only conflict patchRVs = %v, want [11 12]", patchRVs)
	}

	// 5. Persistent 409 conflict -> 503 temporarily_unavailable (retry: later), exactly 2 patches.
	mu.Lock()
	rv = "20"
	patchRVs = nil
	onPatch = func(sent string) (int, map[string]any, func(string, string, string) string) {
		rv = sent + "-next"
		return http.StatusConflict, conflictStatus, nil
	}
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/set-images/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: params,
		ExecutionID: "exec-persistent-409", FromPreview: &prev.FromPreview,
	}, nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("persistent 409 status=%d, want 503: %s", rec.Code, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeTemporarilyUnavailable || e.Retry != pkgactions.RetryLater || e.Dispatch != pkgactions.DispatchNotDispatched {
		t.Fatalf("persistent 409 error = %+v", e)
	}
	if len(patchRVs) != 2 {
		t.Fatalf("persistent 409 patch count = %d, want 2", len(patchRVs))
	}

	// 6. Stored rewrite by mutating admission webhook -> 503 dispatch_unknown, dispatch: unknown, retry: none (no retry).
	mu.Lock()
	rv = "30"
	patchRVs = nil
	onPatch = func(string) (int, map[string]any, func(string, string, string) string) {
		return 0, nil, func(_, _, image string) string {
			return "mirror.internal/" + image
		}
	}
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/set-images/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: params,
		ExecutionID: "exec-admission-rewrite", FromPreview: &prev.FromPreview,
	}, nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("stored rewrite status=%d, want 503: %s", rec.Code, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeDispatchUnknown || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchUnknown || e.ExecutionID != "exec-admission-rewrite" {
		t.Fatalf("stored rewrite error = %+v", e)
	}
	if len(patchRVs) != 1 {
		t.Fatalf("stored rewrite must not retry: %v", patchRVs)
	}
}

func TestMountedD4SetImagesRequestBoundsAndWireCap(t *testing.T) {
	containers := make([]any, 16)
	maxUpdates := make([]pkgactions.SetImageUpdate, 16)
	for i := range 16 {
		prefix := fmt.Sprintf("c%02d-", i)
		name := prefix + strings.Repeat("a", 63-len(prefix))
		containers[i] = map[string]any{"name": name, "image": "repo/base:v1"}
		maxUpdates[i] = pkgactions.SetImageUpdate{
			Type:  pkgactions.WorkloadContainerTypeRegular,
			Name:  name,
			Image: strings.Repeat("r", 512),
		}
	}

	dep := map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment",
		"metadata": map[string]any{"namespace": "shop", "name": "wide", "uid": "uid-wide-1", "resourceVersion": "5", "generation": int64(1)},
		"spec": map[string]any{
			"replicas": int64(1),
			"template": map[string]any{"spec": map[string]any{"containers": containers}},
		},
	}

	var mu sync.Mutex
	s, _ := setupInProcessK8sStub(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(dep)
		case http.MethodPatch:
			body, _ := io.ReadAll(r.Body)
			var patch map[string]any
			_ = json.Unmarshal(body, &patch)
			updated := deepCopyJSONMap(t, dep)
			applySMPContainerImages(updated, patch, nil)
			updated["metadata"].(map[string]any)["resourceVersion"] = "6"
			_ = json.NewEncoder(w).Encode(updated)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})

	// 1. Max-bounds valid request (16 updates, 63-char names, 512-char images, 128-char executionId) fits 16 KiB and succeeds.
	maxParamsBytes, _ := json.Marshal(pkgactions.SetImagesParams{Updates: maxUpdates})
	rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/set-images/preview",
		pkgactions.PreviewRequest{Target: pkgactions.TargetRef{Namespace: "shop", Name: "wide"}, Parameters: maxParamsBytes}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("max-bounds preview status=%d body=%s", rec.Code, rec.Body.String())
	}
	var maxPrev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &maxPrev)

	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/set-images/execute", pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "shop", Name: "wide"},
		Parameters:  maxParamsBytes,
		ExecutionID: strings.Repeat("e", 128),
		FromPreview: &maxPrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("max-bounds execute status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Strict schema & bound rejections -> 400 invalid_request.
	tooMany := append(append([]pkgactions.SetImageUpdate(nil), maxUpdates...), pkgactions.SetImageUpdate{
		Type: pkgactions.WorkloadContainerTypeRegular, Name: "extra", Image: "repo/extra:v2",
	})
	tooManyParams, _ := json.Marshal(pkgactions.SetImagesParams{Updates: tooMany})
	for _, tc := range []struct {
		name string
		body string
	}{
		{"previousImage_forbidden", `{"target":{"namespace":"shop","name":"wide"},"parameters":{"updates":[{"type":"container","name":"c00-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","previousImage":"repo/base:v1","image":"repo/base:v2"}]}}`},
		{"empty_updates", `{"target":{"namespace":"shop","name":"wide"},"parameters":{"updates":[]}}`},
		{"too_many_updates_17", fmt.Sprintf(`{"target":{"namespace":"shop","name":"wide"},"parameters":%s}`, tooManyParams)},
		{"name_over_63", fmt.Sprintf(`{"target":{"namespace":"shop","name":"wide"},"parameters":{"updates":[{"type":"container","name":%q,"image":"a:1"}]}}`, strings.Repeat("a", 64))},
		{"image_over_512", fmt.Sprintf(`{"target":{"namespace":"shop","name":"wide"},"parameters":{"updates":[{"type":"container","name":"app","image":%q}]}}`, strings.Repeat("b", 513))},
		{"duplicate_container", `{"target":{"namespace":"shop","name":"wide"},"parameters":{"updates":[{"type":"container","name":"app","image":"a:1"},{"type":"container","name":"app","image":"a:2"}]}}`},
		{"invalid_type", `{"target":{"namespace":"shop","name":"wide"},"parameters":{"updates":[{"type":"ephemeralContainer","name":"debug","image":"a:1"}]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/set-images/preview", tc.body, nil)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s status=%d, want 400: %s", tc.name, rec.Code, rec.Body.String())
			}
			if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeInvalidRequest || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchNotDispatched {
				t.Fatalf("%s error = %+v", tc.name, e)
			}
		})
	}

	// 3. Request body exceeding 16 KiB wire cap -> 413 invalid_request.
	oversized := `{"target":{"namespace":"shop","name":"wide"},"parameters":{"updates":[{"type":"container","name":"app","image":"` + strings.Repeat("x", maxResourceActionBodyBytes) + `"}]}}`
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/set-images/preview", oversized, nil)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body status=%d, want 413: %s", rec.Code, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeInvalidRequest || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchNotDispatched {
		t.Fatalf("oversized body error = %+v", e)
	}
}

func TestMountedD4SetImagesGitOpsPreviewFactsAndRBAC(t *testing.T) {
	// 1. Unrestricted preview on Argo-managed Deployment: emits gitops fact, omits autoscaler, issues single target GET.
	s, deployGets := setupMountedPreviewFactsCluster(t, true, false, nil)
	deployGets.Store(0)
	params := `{"target":{"namespace":"prod","name":"web"},"parameters":{"updates":[{"type":"container","name":"app","image":"nginx:1.28"}]}}`
	rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/set-images/preview", params, nil)
	prev, rawFacts := decodeRawPreview(t, rec)
	if got := deployGets.Load(); got != 1 {
		t.Fatalf("target Deployment GET count = %d, want 1", got)
	}
	if _, hasAuto := rawFacts[pkgactions.FactAutoscaler]; hasAuto {
		t.Fatalf("set-images must omit autoscaler fact, got %+v", rawFacts)
	}
	gitVal, err := prev.Facts[pkgactions.FactGitOps].GitOps()
	if err != nil {
		t.Fatalf("GitOps(): %v", err)
	}
	if gitVal == nil || len(gitVal.Controllers) != 1 || gitVal.Controllers[0].Name != "web-app" || gitVal.Controllers[0].Namespace != "argocd" {
		t.Fatalf("set-images gitops fact = %+v, want argocd/web-app", gitVal)
	}

	// 2. Denied caller on GitOps secondary reads: preview still returns 200 with incomplete/user_forbidden and zero leaked names.
	sDenied, _ := setupMountedPreviewFactsCluster(t, true, false, func(a authv1.ResourceAttributes) bool {
		return a.Group == "apps" && a.Resource == "deployments" && a.Namespace == "prod" && a.Verb == "get"
	})
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/resource-actions/apps/Deployment/set-images/preview", strings.NewReader(params))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-User", "alice")
	req.Header.Set("X-Forwarded-Groups", "devs")
	deniedRec := httptest.NewRecorder()
	sDenied.Handler().ServeHTTP(deniedRec, req)
	deniedPrev, deniedFacts := decodeRawPreview(t, deniedRec)
	if strings.Contains(deniedRec.Body.String(), "web-app") {
		t.Fatalf("denied preview leaked GitOps controller name: %s", deniedRec.Body.String())
	}
	f := deniedFacts[pkgactions.FactGitOps]
	if string(f["state"]) != `"incomplete"` || string(f["reason"]) != `"`+string(readreason.UserForbidden)+`"` {
		t.Fatalf("denied gitops fact = %v, want incomplete/user_forbidden", f)
	}
	if deniedPrev.FromPreview.Digest != prev.FromPreview.Digest {
		t.Fatalf("set-images digest changed with facts: %s != %s", deniedPrev.FromPreview.Digest, prev.FromPreview.Digest)
	}
}
