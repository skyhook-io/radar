package server

import (
	"encoding/json"
	"fmt"
	"io"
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

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/rollouts"
)

func TestMountedD4ControllerRevisionRollback(t *testing.T) {
	v1Template := map[string]any{
		"metadata": map[string]any{"labels": map[string]any{"app": "svc"}},
		"spec": map[string]any{
			"containers": []any{map[string]any{"name": "app", "image": "svc:v1"}},
		},
	}
	v2Template := map[string]any{
		"metadata": map[string]any{
			"labels":      map[string]any{"app": "svc"},
			"annotations": map[string]any{"stale-annotation": "remove-me"},
		},
		"spec": map[string]any{
			"containers": []any{
				map[string]any{
					"name":  "app",
					"image": "svc:v2",
					"env":   []any{map[string]any{"name": "SECRET_TOKEN", "value": "DO_NOT_LEAK_CR"}},
				},
				map[string]any{"name": "stale-sidecar", "image": "sidecar:v2"},
			},
			"volumes": []any{map[string]any{"name": "stale-vol", "emptyDir": map[string]any{}}},
		},
	}

	cases := []struct {
		name           string
		kind           string
		resource       string
		actionPath     string
		ns             string
		objName        string
		uid            string
		updateStrategy map[string]any
		wantWarning    string
		typedTarget    func() any
	}{
		{
			name:           "StatefulSet partitioned SMP rollback",
			kind:           "StatefulSet",
			resource:       "statefulsets",
			actionPath:     "/api/resource-actions/apps/StatefulSet/rollback",
			ns:             "shop",
			objName:        "db",
			uid:            "uid-sts-1",
			updateStrategy: map[string]any{"type": "RollingUpdate", "rollingUpdate": map[string]any{"partition": int64(1)}},
			wantWarning:    "partitioned_rollout",
			typedTarget:    func() any { return &appsv1.StatefulSet{} },
		},
		{
			name:           "DaemonSet OnDelete SMP rollback",
			kind:           "DaemonSet",
			resource:       "daemonsets",
			actionPath:     "/api/resource-actions/apps/DaemonSet/rollback",
			ns:             "ops",
			objName:        "agent",
			uid:            "uid-ds-1",
			updateStrategy: map[string]any{"type": "OnDelete"},
			wantWarning:    "on_delete_strategy",
			typedTarget:    func() any { return &appsv1.DaemonSet{} },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			live := map[string]any{
				"apiVersion": "apps/v1", "kind": tc.kind,
				"metadata": map[string]any{"namespace": tc.ns, "name": tc.objName, "uid": tc.uid, "resourceVersion": "10", "generation": int64(2)},
				"spec": map[string]any{
					"updateStrategy": tc.updateStrategy,
					"template":       deepCopyJSONMap(t, v2Template),
				},
			}
			if tc.kind == "StatefulSet" {
				live["spec"].(map[string]any)["replicas"] = int64(3)
			}

			crV1Template := deepCopyJSONMap(t, v1Template)
			crV1Template["$patch"] = "replace"
			rev1CR := map[string]any{
				"apiVersion": "apps/v1", "kind": "ControllerRevision",
				"metadata": map[string]any{
					"namespace": tc.ns, "name": tc.objName + "-rev1", "uid": "uid-cr-1",
					"ownerReferences": []any{map[string]any{"apiVersion": "apps/v1", "kind": tc.kind, "name": tc.objName, "uid": tc.uid, "controller": true}},
				},
				"revision": int64(1),
				"data":     map[string]any{"spec": map[string]any{"template": crV1Template}},
			}
			badCR := map[string]any{
				"apiVersion": "apps/v1", "kind": "ControllerRevision",
				"metadata": map[string]any{
					"namespace": tc.ns, "name": tc.objName + "-rev9", "uid": "uid-cr-9",
					"ownerReferences": []any{map[string]any{"apiVersion": "apps/v1", "kind": tc.kind, "name": tc.objName, "uid": tc.uid, "controller": true}},
				},
				"revision": int64(9),
				"data":     map[string]any{"spec": map[string]any{"replicas": int64(5), "template": crV1Template}},
			}

			var (
				mu         sync.Mutex
				ssarChecks []authv1.ResourceAttributes
				targetPath = fmt.Sprintf("/apis/apps/v1/namespaces/%s/%s/%s", tc.ns, tc.resource, tc.objName)
				crListPath = fmt.Sprintf("/apis/apps/v1/namespaces/%s/controllerrevisions", tc.ns)
			)

			s, calls := setupInProcessK8sStub(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews":
					var sar authv1.SelfSubjectAccessReview
					_ = json.NewDecoder(r.Body).Decode(&sar)
					if sar.Spec.ResourceAttributes != nil {
						ssarChecks = append(ssarChecks, *sar.Spec.ResourceAttributes)
					}
					sar.Status.Allowed = true
					_ = json.NewEncoder(w).Encode(sar)
				case r.Method == http.MethodGet && r.URL.Path == targetPath:
					_ = json.NewEncoder(w).Encode(live)
				case r.Method == http.MethodGet && r.URL.Path == crListPath:
					_ = json.NewEncoder(w).Encode(map[string]any{
						"apiVersion": "apps/v1", "kind": "ControllerRevisionList",
						"items": []any{rev1CR, badCR},
					})
				case r.Method == http.MethodPatch && r.URL.Path == targetPath:
					patchBytes, _ := io.ReadAll(r.Body)
					liveBytes, _ := json.Marshal(live)
					merged, err := strategicpatch.StrategicMergePatch(liveBytes, patchBytes, tc.typedTarget())
					if err != nil {
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					var next map[string]any
					_ = json.Unmarshal(merged, &next)
					meta := next["metadata"].(map[string]any)
					meta["resourceVersion"] = "11"
					meta["generation"] = int64(3)
					live = next
					_ = json.NewEncoder(w).Encode(live)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			})

			// 1. /access checks named target get+patch and namespace controllerrevisions list.
			rec := doD4Request(t, s.router, http.MethodPost, tc.actionPath+"/access",
				fmt.Sprintf(`{"target":{"namespace":%q,"name":%q}}`, tc.ns, tc.objName), nil)
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"allowed"`) {
				t.Fatalf("access = %d: %s", rec.Code, rec.Body.String())
			}
			wantChecks := []authv1.ResourceAttributes{
				{Group: "apps", Version: "v1", Resource: tc.resource, Namespace: tc.ns, Name: tc.objName, Verb: "get"},
				{Group: "apps", Version: "v1", Resource: tc.resource, Namespace: tc.ns, Name: tc.objName, Verb: "patch"},
				{Group: "apps", Version: "v1", Resource: "controllerrevisions", Namespace: tc.ns, Verb: "list"},
			}
			if !reflect.DeepEqual(ssarChecks, wantChecks) {
				t.Fatalf("SSAR checks = %+v, want %+v", ssarChecks, wantChecks)
			}

			// 2. /preview redacts secrets, emits strategy warning, preserves ControllerRevision identity, and attaches gitops fact.
			rec = doD4Request(t, s.router, http.MethodPost, tc.actionPath+"/preview",
				fmt.Sprintf(`{"target":{"namespace":%q,"name":%q},"parameters":{"revision":1}}`, tc.ns, tc.objName), nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("preview = %d: %s", rec.Code, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "DO_NOT_LEAK_CR") || strings.Contains(rec.Body.String(), "SECRET_TOKEN") {
				t.Fatalf("preview leaked template secret: %s", rec.Body.String())
			}
			var prev pkgactions.PreviewResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &prev); err != nil {
				t.Fatal(err)
			}
			if _, hasGitOps := prev.Facts[pkgactions.FactGitOps]; !hasGitOps {
				t.Fatalf("preview missing gitops fact scope: %+v", prev.Facts)
			}
			if len(prev.Warnings) != 1 || prev.Warnings[0].Code != tc.wantWarning {
				t.Fatalf("warnings = %+v, want [%s]", prev.Warnings, tc.wantWarning)
			}
			rawDetail, err := json.Marshal(prev.Detail)
			if err != nil {
				t.Fatalf("marshal detail: %v", err)
			}
			var detail struct {
				Revision               int64                          `json:"revision"`
				ControllerRevisionName string                         `json:"controllerRevisionName"`
				ControllerRevisionUID  string                         `json:"controllerRevisionUid"`
				Behavior               k8score.WorkloadUpdateBehavior `json:"behavior"`
			}
			if err := json.Unmarshal(rawDetail, &detail); err != nil {
				t.Fatalf("decode detail: %v", err)
			}
			if detail.Revision != 1 || detail.ControllerRevisionName != tc.objName+"-rev1" || detail.ControllerRevisionUID != "uid-cr-1" {
				t.Fatalf("detail = %+v", detail)
			}

			// 3. Revision drift between preview and execute -> 409 preview_mismatch.
			mu.Lock()
			rev1CR["metadata"].(map[string]any)["uid"] = "uid-cr-drifted"
			mu.Unlock()
			rec = doD4Request(t, s.router, http.MethodPost, tc.actionPath+"/execute", pkgactions.ExecuteRequest{
				Target:      pkgactions.TargetRef{Namespace: tc.ns, Name: tc.objName},
				Parameters:  json.RawMessage(`{"revision":1}`),
				ExecutionID: "exec-cr-drift",
				FromPreview: &prev.FromPreview,
			}, nil)
			if rec.Code != http.StatusConflict || decodeD4Error(t, rec).Code != pkgactions.ErrCodePreviewMismatch {
				t.Fatalf("revision drift = %d %s, want 409 preview_mismatch", rec.Code, rec.Body.String())
			}
			mu.Lock()
			rev1CR["metadata"].(map[string]any)["uid"] = "uid-cr-1"
			mu.Unlock()

			// 4. /execute dispatches UID+RV-guarded SMP with $patch=replace that deletes stale v2 fields.
			rec = doD4Request(t, s.router, http.MethodPost, tc.actionPath+"/execute", pkgactions.ExecuteRequest{
				Target:      pkgactions.TargetRef{Namespace: tc.ns, Name: tc.objName},
				Parameters:  json.RawMessage(`{"revision":1}`),
				ExecutionID: "exec-cr-apply",
				FromPreview: &prev.FromPreview,
			}, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("execute = %d: %s", rec.Code, rec.Body.String())
			}
			var execResp pkgactions.ExecuteResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &execResp); err != nil {
				t.Fatal(err)
			}
			if execResp.Outcome != pkgactions.OutcomeApplied || len(execResp.Effects) != 1 || execResp.Effects[0].ResourceVersion != "11" {
				t.Fatalf("execute resp = %+v", execResp)
			}
			lastPatch := (*calls)[len(*calls)-1]
			if lastPatch.Method != http.MethodPatch || lastPatch.ContentType != string(types.StrategicMergePatchType) {
				t.Fatalf("expected StrategicMergePatchType, got %+v", lastPatch)
			}
			gotStoredTpl, _, _ := unstructured.NestedMap(live, "spec", "template")
			if !reflect.DeepEqual(gotStoredTpl, v1Template) {
				t.Fatalf("stored template after SMP still has stale fields:\n got: %#v\nwant: %#v", gotStoredTpl, v1Template)
			}

			// 5. Re-preview + execute is now a no-op with normalized copy.
			rec = doD4Request(t, s.router, http.MethodPost, tc.actionPath+"/preview",
				fmt.Sprintf(`{"target":{"namespace":%q,"name":%q},"parameters":{"revision":1}}`, tc.ns, tc.objName), nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("noop preview = %d: %s", rec.Code, rec.Body.String())
			}
			var noopPrev pkgactions.PreviewResponse
			_ = json.Unmarshal(rec.Body.Bytes(), &noopPrev)
			if !strings.Contains(noopPrev.Summary, "already uses the pod template") {
				t.Fatalf("noop summary = %q, want normalized copy", noopPrev.Summary)
			}
			rec = doD4Request(t, s.router, http.MethodPost, tc.actionPath+"/execute", pkgactions.ExecuteRequest{
				Target:      pkgactions.TargetRef{Namespace: tc.ns, Name: tc.objName},
				Parameters:  json.RawMessage(`{"revision":1}`),
				ExecutionID: "exec-cr-noop",
				FromPreview: &noopPrev.FromPreview,
			}, nil)
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"noop"`) {
				t.Fatalf("noop execute = %d: %s", rec.Code, rec.Body.String())
			}

			// 6. Negative: malformed ControllerRevision data (extra key outside spec.template) -> 422 action_not_applicable.
			rec = doD4Request(t, s.router, http.MethodPost, tc.actionPath+"/preview",
				fmt.Sprintf(`{"target":{"namespace":%q,"name":%q},"parameters":{"revision":9}}`, tc.ns, tc.objName), nil)
			if rec.Code != http.StatusUnprocessableEntity || decodeD4Error(t, rec).Code != pkgactions.ErrCodeActionNotApplicable {
				t.Fatalf("malformed CR preview = %d %s, want 422 action_not_applicable", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestMountedD4RolloutRollback(t *testing.T) {
	v1Template := map[string]any{
		"metadata": map[string]any{"labels": map[string]any{"app": "canary"}},
		"spec":     map[string]any{"containers": []any{map[string]any{"name": "app", "image": "app:v1"}}},
	}
	v2Template := map[string]any{
		"metadata": map[string]any{
			"labels":      map[string]any{"app": "canary"},
			"annotations": map[string]any{"stale-key": "stale-val"},
		},
		"spec": map[string]any{
			"containers": []any{
				map[string]any{"name": "app", "image": "app:v2", "env": []any{map[string]any{"name": "RO_SECRET", "value": "DO_NOT_LEAK_RO"}}},
				map[string]any{"name": "stale-sidecar", "image": "sidecar:v2"},
			},
		},
	}

	inlineRO := map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Rollout",
		"metadata": map[string]any{"namespace": "shop", "name": "canary", "uid": "uid-ro-1", "resourceVersion": "20", "generation": int64(2)},
		"spec": map[string]any{
			"replicas": int64(3),
			"strategy": map[string]any{"canary": map[string]any{"steps": []any{map[string]any{"setWeight": int64(20)}, map[string]any{"pause": map[string]any{}}}}},
			"template": deepCopyJSONMap(t, v2Template),
		},
	}
	workloadRefRO := map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Rollout",
		"metadata": map[string]any{"namespace": "shop", "name": "ref-ro", "uid": "uid-ro-ref", "resourceVersion": "21", "generation": int64(1)},
		"spec": map[string]any{
			"replicas":    int64(2),
			"workloadRef": map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": "checkout"},
		},
	}
	rsV1Template := deepCopyJSONMap(t, v1Template)
	rsV1Template["metadata"].(map[string]any)["labels"].(map[string]any)[rollouts.PodTemplateHashLabel] = "hash-v1"
	rev1RS := map[string]any{
		"apiVersion": "apps/v1", "kind": "ReplicaSet",
		"metadata": map[string]any{
			"namespace": "shop", "name": "canary-rs-1", "uid": "uid-rs-1",
			"annotations":     map[string]any{rollouts.RevisionAnnotation: "1"},
			"ownerReferences": []any{map[string]any{"apiVersion": "argoproj.io/v1alpha1", "kind": "Rollout", "name": "canary", "uid": "uid-ro-1", "controller": true}},
		},
		"spec": map[string]any{"template": rsV1Template},
	}

	var (
		mu         sync.Mutex
		ssarChecks []authv1.ResourceAttributes
	)
	s, calls := setupInProcessK8sStub(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews":
			var sar authv1.SelfSubjectAccessReview
			_ = json.NewDecoder(r.Body).Decode(&sar)
			if sar.Spec.ResourceAttributes != nil {
				ssarChecks = append(ssarChecks, *sar.Spec.ResourceAttributes)
			}
			sar.Status.Allowed = true
			_ = json.NewEncoder(w).Encode(sar)
		case r.Method == http.MethodGet && r.URL.Path == "/apis/argoproj.io/v1alpha1/namespaces/shop/rollouts/canary":
			_ = json.NewEncoder(w).Encode(inlineRO)
		case r.Method == http.MethodGet && r.URL.Path == "/apis/argoproj.io/v1alpha1/namespaces/shop/rollouts/ref-ro":
			_ = json.NewEncoder(w).Encode(workloadRefRO)
		case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/shop/replicasets":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"apiVersion": "apps/v1", "kind": "ReplicaSetList",
				"items": []any{rev1RS},
			})
		case r.Method == http.MethodPatch && r.URL.Path == "/apis/argoproj.io/v1alpha1/namespaces/shop/rollouts/canary":
			var ops []map[string]any
			_ = json.NewDecoder(r.Body).Decode(&ops)
			for _, op := range ops {
				if op["op"] == "replace" && op["path"] == "/spec/template" {
					inlineRO["spec"].(map[string]any)["template"] = op["value"]
				}
			}
			meta := inlineRO["metadata"].(map[string]any)
			meta["resourceVersion"] = "21"
			meta["generation"] = int64(3)
			_ = json.NewEncoder(w).Encode(inlineRO)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	const basePath = "/api/resource-actions/argoproj.io/Rollout/rollback"

	// 1. /access checks named rollouts get+patch and namespace replicasets list (no workloadRef permissions).
	rec := doD4Request(t, s.router, http.MethodPost, basePath+"/access", `{"target":{"namespace":"shop","name":"canary"}}`, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"allowed"`) {
		t.Fatalf("access = %d: %s", rec.Code, rec.Body.String())
	}
	wantChecks := []authv1.ResourceAttributes{
		{Group: "argoproj.io", Version: "v1alpha1", Resource: "rollouts", Namespace: "shop", Name: "canary", Verb: "get"},
		{Group: "argoproj.io", Version: "v1alpha1", Resource: "rollouts", Namespace: "shop", Name: "canary", Verb: "patch"},
		{Group: "apps", Version: "v1", Resource: "replicasets", Namespace: "shop", Verb: "list"},
	}
	if !reflect.DeepEqual(ssarChecks, wantChecks) {
		t.Fatalf("SSAR checks = %+v, want %+v", ssarChecks, wantChecks)
	}

	// 2. /preview on inline canary Rollout emits canary_gated, preserves ReplicaSet identity, and redacts secrets.
	rec = doD4Request(t, s.router, http.MethodPost, basePath+"/preview", `{"target":{"namespace":"shop","name":"canary"},"parameters":{"revision":1}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview = %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "DO_NOT_LEAK_RO") || strings.Contains(rec.Body.String(), "RO_SECRET") {
		t.Fatalf("preview leaked template secret: %s", rec.Body.String())
	}
	var prev pkgactions.PreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &prev); err != nil {
		t.Fatal(err)
	}
	if _, hasGitOps := prev.Facts[pkgactions.FactGitOps]; !hasGitOps {
		t.Fatalf("preview missing gitops fact scope: %+v", prev.Facts)
	}
	if len(prev.Warnings) != 1 || prev.Warnings[0].Code != "canary_gated" {
		t.Fatalf("warnings = %+v, want [canary_gated]", prev.Warnings)
	}
	rawDetail, err := json.Marshal(prev.Detail)
	if err != nil {
		t.Fatal(err)
	}
	var detail struct {
		Revision       int64                          `json:"revision"`
		ReplicaSetName string                         `json:"replicaSetName"`
		ReplicaSetUID  string                         `json:"replicaSetUid"`
		Behavior       k8score.WorkloadUpdateBehavior `json:"behavior"`
	}
	if err := json.Unmarshal(rawDetail, &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Revision != 1 || detail.ReplicaSetName != "canary-rs-1" || detail.ReplicaSetUID != "uid-rs-1" || detail.Behavior.Type != "canary" {
		t.Fatalf("detail = %+v", detail)
	}

	// 3. Revision drift between preview and execute -> 409 preview_mismatch.
	mu.Lock()
	rev1RS["metadata"].(map[string]any)["uid"] = "uid-rs-drifted"
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, basePath+"/execute", pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "shop", Name: "canary"},
		Parameters:  json.RawMessage(`{"revision":1}`),
		ExecutionID: "exec-ro-drift",
		FromPreview: &prev.FromPreview,
	}, nil)
	if rec.Code != http.StatusConflict || decodeD4Error(t, rec).Code != pkgactions.ErrCodePreviewMismatch {
		t.Fatalf("revision drift = %d %s, want 409 preview_mismatch", rec.Code, rec.Body.String())
	}
	mu.Lock()
	rev1RS["metadata"].(map[string]any)["uid"] = "uid-rs-1"
	mu.Unlock()

	// 4. /execute sends JSON Patch with replace ops on RV, UID, and /spec/template (no test ops, hash stripped, stale fields removed).
	rec = doD4Request(t, s.router, http.MethodPost, basePath+"/execute", pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "shop", Name: "canary"},
		Parameters:  json.RawMessage(`{"revision":1}`),
		ExecutionID: "exec-ro-apply",
		FromPreview: &prev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("execute = %d: %s", rec.Code, rec.Body.String())
	}
	lastPatch := (*calls)[len(*calls)-1]
	if lastPatch.Method != http.MethodPatch || lastPatch.ContentType != string(types.JSONPatchType) {
		t.Fatalf("expected JSONPatchType, got %+v", lastPatch)
	}
	if strings.Contains(lastPatch.Body, rollouts.PodTemplateHashLabel) || strings.Contains(lastPatch.Body, `"test"`) {
		t.Fatalf("Rollout JSON Patch carried hash or test op: %s", lastPatch.Body)
	}
	gotStoredTpl, _, _ := unstructured.NestedMap(inlineRO, "spec", "template")
	if !reflect.DeepEqual(gotStoredTpl, v1Template) {
		t.Fatalf("stored Rollout template mismatch:\n got: %#v\nwant: %#v", gotStoredTpl, v1Template)
	}

	// 5. Negative: workloadRef Rollout refused with 422 directing to existing Rollout rollback control.
	rec = doD4Request(t, s.router, http.MethodPost, basePath+"/preview", `{"target":{"namespace":"shop","name":"ref-ro"},"parameters":{"revision":1}}`, nil)
	errBody := decodeD4Error(t, rec)
	if rec.Code != http.StatusUnprocessableEntity || errBody.Code != pkgactions.ErrCodeActionNotApplicable || !strings.Contains(errBody.Message, "existing Rollout rollback control") {
		t.Fatalf("workloadRef preview = %d %+v, want 422 action_not_applicable with control guidance", rec.Code, errBody)
	}

	// 6. Negative: CRD absent -> 409 api_version_unavailable.
	noCRDSrv, _ := setupInProcessK8sStubWithResources(t, []k8s.APIResource{
		{Group: "apps", Version: "v1", Kind: "Deployment", Name: "deployments", Namespaced: true, Verbs: []string{"get", "list"}},
	}, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) })
	rec = doD4Request(t, noCRDSrv.router, http.MethodPost, basePath+"/preview", `{"target":{"namespace":"shop","name":"canary"},"parameters":{"revision":1}}`, nil)
	if rec.Code != http.StatusConflict || decodeD4Error(t, rec).Code != pkgactions.ErrCodeAPIVersionUnavailable {
		t.Fatalf("CRD absent preview = %d %s, want 409 api_version_unavailable", rec.Code, rec.Body.String())
	}
}
