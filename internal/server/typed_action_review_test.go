package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	clienttesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func typedJSONHTTPResponse(status int, body any, headers ...[2]string) *http.Response {
	b, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	h := http.Header{"Content-Type": []string{"application/json"}}
	for _, kv := range headers {
		h.Set(kv[0], kv[1])
	}
	return &http.Response{
		StatusCode: status,
		Header:     h,
		Body:       io.NopCloser(bytes.NewReader(b)),
	}
}

func typedReviewRouter(t *testing.T, authCfg auth.Config, cfg *rest.Config, typedClient *kubernetes.Clientset, objs ...runtime.Object) (chi.Router, *dynamicfake.FakeDynamicClient, string) {
	t.Helper()
	t.Cleanup(k8s.SnapshotTestConnection())
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		{Group: "apps", Version: "v1", Resource: "deployments"}:  "DeploymentList",
		{Group: "apps", Version: "v1", Resource: "replicasets"}:  "ReplicaSetList",
		{Group: "batch", Version: "v1", Resource: "cronjobs"}:    "CronJobList",
		{Group: "batch", Version: "v1", Resource: "jobs"}:        "JobList",
		{Group: "", Version: "v1", Resource: "pods"}:             "PodList",
	}, objs...)
	connID, err := k8s.InstallTestServingConnectionWithClients("typed-review-test", cfg, typedClient, dyn, appsDiscovery())
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	s := &Server{listenAddress: "0.0.0.0", authConfig: authCfg}
	s.setupAppRoutes(router)
	return router, dyn, connID
}

func requestTypedAction(t *testing.T, router http.Handler, group, kind, ns, name, stage string, body any, opts ...func(*http.Request)) (int, []byte, map[string]any) {
	t.Helper()
	data, ok := body.(string)
	if !ok {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		data = string(b)
	}
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/resource-actions/"+group+"/"+kind+"/"+ns+"/"+name+"/"+stage, strings.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	for _, opt := range opts {
		opt(req)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("status %d non-JSON body: %s", w.Code, w.Body.String())
	}
	return w.Code, w.Body.Bytes(), out
}

func makeRollbackDeployment(uid, rv string, gen int64, image string, annotations map[string]any) *unstructured.Unstructured {
	ann := map[string]any{
		"deployment.kubernetes.io/revision": "2",
	}
	for k, v := range annotations {
		ann[k] = v
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]any{
			"name":            "checkout",
			"namespace":       "shop",
			"uid":             uid,
			"resourceVersion": rv,
			"generation":      gen,
			"annotations":     ann,
		},
		"spec": map[string]any{
			"replicas": int64(3),
			"template": map[string]any{
				"metadata": map[string]any{
					"labels": map[string]any{"app": "checkout"},
				},
				"spec": map[string]any{
					"containers": []any{
						map[string]any{
							"name":  "checkout",
							"image": image,
							"env": []any{
								map[string]any{"name": "API_SECRET", "value": "super-secret-env-value"},
							},
						},
					},
				},
			},
		},
	}}
}

func makeRollbackRS(name, uid, deployUID, rev, image string, annotations map[string]any) *unstructured.Unstructured {
	ann := map[string]any{
		"deployment.kubernetes.io/revision": rev,
	}
	for k, v := range annotations {
		ann[k] = v
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "ReplicaSet",
		"metadata": map[string]any{
			"name":            name,
			"namespace":       "shop",
			"uid":             uid,
			"resourceVersion": "100",
			"labels":          map[string]any{"app": "checkout", "pod-template-hash": "hash-" + rev},
			"annotations":     ann,
			"ownerReferences": []any{
				map[string]any{
					"apiVersion": "apps/v1",
					"kind":       "Deployment",
					"name":       "checkout",
					"uid":        deployUID,
					"controller": true,
				},
			},
		},
		"spec": map[string]any{
			"template": map[string]any{
				"metadata": map[string]any{
					"labels": map[string]any{"app": "checkout", "pod-template-hash": "hash-" + rev},
				},
				"spec": map[string]any{
					"containers": []any{
						map[string]any{
							"name":  "checkout",
							"image": image,
							"env": []any{
								map[string]any{"name": "API_SECRET", "value": "older-secret-env-value"},
							},
						},
					},
				},
			},
		},
	}}
}

func makeCronJob(uid, rv string, gen int64, image string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "batch/v1",
		"kind":       "CronJob",
		"metadata": map[string]any{
			"name":            "nightly",
			"namespace":       "shop",
			"uid":             uid,
			"resourceVersion": rv,
			"generation":      gen,
		},
		"spec": map[string]any{
			"schedule": "0 2 * * *",
			"jobTemplate": map[string]any{
				"metadata": map[string]any{
					"labels": map[string]any{"app": "nightly"},
				},
				"spec": map[string]any{
					"template": map[string]any{
						"spec": map[string]any{
							"restartPolicy": "Never",
							"containers": []any{
								map[string]any{
									"name":  "runner",
									"image": image,
									"env":   []any{map[string]any{"name": "TOKEN", "value": "top-secret-token"}},
								},
							},
						},
					},
				},
			},
		},
	}}
}

func makeControlledPod(uid, rv, nodeName string) *corev1.Pod {
	yes := true
	return &corev1.Pod{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: metav1.ObjectMeta{
			Name:            "checkout-0",
			Namespace:       "shop",
			UID:             types.UID(uid),
			ResourceVersion: rv,
			Labels:          map[string]string{"app": "checkout"},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "ReplicaSet",
				Name:       "checkout-6f8b9c7d5",
				UID:        "rs-uid-5",
				Controller: &yes,
			}},
		},
		Spec: corev1.PodSpec{
			NodeName: nodeName,
			Containers: []corev1.Container{{
				Name:  "checkout",
				Image: "shop/checkout:v2",
				Env:   []corev1.EnvVar{{Name: "DB_PASS", Value: "pod-secret-pass"}},
			}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
}

func TestTypedResourceActionBoundaryAndRouteDisjointness(t *testing.T) {
	t.Cleanup(k8s.SetTestLocalMode())
	router, dyn, connID := typedReviewRouter(t, auth.Config{}, nil, nil,
		makeRollbackDeployment("deploy-uid-1", "7", 2, "shop/checkout:v2", nil),
		makeCronJob("cj-uid-1", "3", 1, "shop/nightly:v1"),
	)

	// 1. Disjointness: legacy scalar route refuses typed actions; typed route refuses scalar actions.
	for _, tc := range []struct {
		kind string
		body string
	}{
		{"Deployment", `{"action":"rollback","parameters":{"revision":1}}`},
		{"CronJob", `{"action":"trigger"}`},
		{"Pod", `{"action":"evict"}`},
	} {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/workloads/"+tc.kind+"/shop/checkout/actions/preview", strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("legacy scalar route accepted typed %s %s: status=%d body=%s", tc.kind, tc.body, w.Code, w.Body.String())
		}
	}

	for _, tc := range []struct {
		group, kind, body string
	}{
		{"apps", "Deployment", `{"action":"scale","parameters":{"replicas":2}}`},
		{"apps", "Deployment", `{"action":"pause"}`},
		{"apps", "Deployment", `{"action":"restart"}`},
		{"extensions", "Deployment", `{"action":"rollback","parameters":{"revision":1}}`},
		{"CORE", "Pod", `{"action":"evict"}`},
		{"apps", "Pod", `{"action":"evict"}`},
		{"core", "Deployment", `{"action":"rollback","parameters":{"revision":1}}`},
		{"apps", "deployments", `{"action":"rollback","parameters":{"revision":1}}`},
		{"core", "Pod", `{"action":"evict","parameters":{}}`},
		{"batch", "CronJob", `{"action":"trigger","parameters":null}`},
		{"apps", "Deployment", `{"action":"rollback","parameters":{"revision":1},"extra":true}`},
	} {
		code, _, out := requestTypedAction(t, router, tc.group, tc.kind, "shop", "checkout", "preview", tc.body)
		if code != http.StatusBadRequest {
			t.Errorf("typed route %s/%s %s: status=%d want 400 (body=%v)", tc.group, tc.kind, tc.body, code, out)
		}
	}

	// Oversized body -> 413.
	if code, _, _ := requestTypedAction(t, router, "core", "Pod", "shop", "checkout", "preview", strings.Repeat(" ", 3000)); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize status = %d, want 413", code)
	}

	// Wrong connection header -> 409 context_changed without touching K8s.
	code, _, out := requestTypedAction(t, router, "apps", "Deployment", "shop", "checkout", "preview",
		`{"action":"rollback","parameters":{"revision":1}}`,
		func(r *http.Request) { r.Header.Set(connectionHeader, connID+"-stale") },
	)
	if code != http.StatusConflict || out["error_code"] != errCodeContextChanged {
		t.Fatalf("connection mismatch = %d %v, want 409 %s", code, out, errCodeContextChanged)
	}

	// requireUserIdentity with auth disabled -> 403 workload_action_user_required.
	code, _, out = requestTypedAction(t, router, "apps", "Deployment", "shop", "checkout", "preview",
		`{"action":"rollback","parameters":{"revision":1},"requireUserIdentity":true}`,
	)
	if code != http.StatusForbidden || out["error_code"] != "workload_action_user_required" {
		t.Fatalf("requireUserIdentity disabled auth = %d %v, want 403 workload_action_user_required", code, out)
	}

	// Capabilities response advertises all 14 live callable reviewed actions (11 scalar + 3 typed).
	capReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/capabilities", nil)
	capW := httptest.NewRecorder()
	router.ServeHTTP(capW, capReq)
	if capW.Code != http.StatusOK {
		t.Fatalf("capabilities status=%d body=%s", capW.Code, capW.Body.String())
	}
	var caps k8s.Capabilities
	if err := json.Unmarshal(capW.Body.Bytes(), &caps); err != nil {
		t.Fatalf("decode capabilities: %v", err)
	}
	if !caps.Features.ReviewedWorkloadActions || caps.ReviewedActions == nil || caps.ReviewedActions.ContractVersion != pkgactions.ContractVersion || len(caps.ReviewedActions.Actions) != 14 {
		t.Fatalf("unexpected capabilities reviewedActions: %+v (legacy=%v)", caps.ReviewedActions, caps.Features.ReviewedWorkloadActions)
	}
	for _, wantID := range []pkgactions.ActionID{
		pkgactions.ActionDeploymentRollback,
		pkgactions.ActionCronJobTrigger,
		pkgactions.ActionPodEvict,
	} {
		if !slices.Contains(caps.ReviewedActions.Actions, wantID) {
			t.Errorf("capabilities reviewedActions missing %q: %v", wantID, caps.ReviewedActions.Actions)
		}
	}

	if len(dyn.Actions()) != 0 {
		t.Fatalf("rejected boundary requests touched Kubernetes: %v", dyn.Actions())
	}
}

func TestTypedDeploymentRollbackEndToEndAndEdgeCases(t *testing.T) {
	deployGVR := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	rsGVR := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "replicasets"}

	t.Run("happy path + status-only churn allowed + pre/post target versions + redacted preview", func(t *testing.T) {
		dep := makeRollbackDeployment("deploy-uid-1", "10", 5, "shop/checkout:v2", map[string]any{"kubernetes.io/change-cause": "deploy v2 secret-val"})
		rs1 := makeRollbackRS("checkout-rev1", "rs-uid-1", "deploy-uid-1", "1", "shop/checkout:v1", map[string]any{"kubernetes.io/change-cause": "deploy v1 secret-val"})
		router, dyn, _ := typedReviewRouter(t, auth.Config{}, nil, nil, dep, rs1)

		// Intercept JSON Patch on fake dynamic client to simulate real apiserver storing
		// the rolled-back template, advancing RV and generation.
		var patchCount int
		var lastPatch []byte
		dyn.PrependReactor("patch", "deployments", func(action clienttesting.Action) (bool, runtime.Object, error) {
			patchCount++
			pa := action.(clienttesting.PatchAction)
			lastPatch = pa.GetPatch()
			var ops []map[string]any
			if err := json.Unmarshal(lastPatch, &ops); err != nil {
				return true, nil, err
			}
			stored := dep.DeepCopy()
			for _, op := range ops {
				switch op["path"] {
				case "/spec/template":
					stored.Object["spec"].(map[string]any)["template"] = op["value"]
				case "/metadata/annotations":
					stored.Object["metadata"].(map[string]any)["annotations"] = op["value"]
				}
			}
			stored.SetResourceVersion("15")
			stored.SetGeneration(6)
			return true, stored, nil
		})

		code, rawPrev, _ := requestTypedAction(t, router, "apps", "Deployment", "shop", "checkout", "preview",
			map[string]any{"action": "rollback", "parameters": map[string]any{"revision": 1}},
		)
		if code != http.StatusOK {
			t.Fatalf("preview status=%d body=%s", code, rawPrev)
		}
		// Never expose raw env values or annotation values in preview!
		if strings.Contains(string(rawPrev), "secret-env-value") || strings.Contains(string(rawPrev), "secret-val") {
			t.Fatalf("preview leaked raw env or annotation value: %s", rawPrev)
		}
		prevEnv, prevChangeAny, err := pkgactions.DecodeTypedReviewPreview(rawPrev)
		if err != nil {
			t.Fatalf("DecodeTypedReviewPreview: %v\nbody: %s", err, rawPrev)
		}
		prevChange := prevChangeAny.(pkgactions.DeploymentRollbackPreviewChange)
		if prevChange.Revision != 1 || prevChange.ReplicaSetUID != "rs-uid-1" || prevEnv.Target.ResourceVersion != "10" || prevEnv.Target.Generation != 5 {
			t.Fatalf("unexpected rollback preview: env=%+v change=%+v", prevEnv, prevChange)
		}

		// Mutate status & RV & status managedFields without changing material state.
		dep.Object["status"] = map[string]any{"readyReplicas": int64(2)}
		dep.SetResourceVersion("12")
		dep.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: "deployment-controller", Subresource: "status"}})
		if err := dyn.Tracker().Update(deployGVR, dep, "shop"); err != nil {
			t.Fatal(err)
		}

		// With explicit expectedResourceVersion="10", status churn is rejected.
		code, _, out := requestTypedAction(t, router, "apps", "Deployment", "shop", "checkout", "execute", map[string]any{
			"action":                  "rollback",
			"parameters":              map[string]any{"revision": 1},
			"uid":                     prevEnv.Target.UID,
			"reviewToken":             prevEnv.ReviewToken,
			"expectedResourceVersion": "10",
		})
		if code != http.StatusConflict || out["error_code"] != pkgactions.ErrCodeWorkloadChanged || patchCount != 0 {
			t.Fatalf("expectedRV mismatch: code=%d out=%v patches=%d", code, out, patchCount)
		}

		// Without expectedResourceVersion, newer status without material change succeeds!
		code, rawExec, _ := requestTypedAction(t, router, "apps", "Deployment", "shop", "checkout", "execute", map[string]any{
			"action":      "rollback",
			"parameters":  map[string]any{"revision": 1},
			"uid":         prevEnv.Target.UID,
			"reviewToken": prevEnv.ReviewToken,
		})
		if code != http.StatusOK || patchCount != 1 {
			t.Fatalf("execute status=%d patches=%d body=%s", code, patchCount, rawExec)
		}
		execEnv, execResAny, err := pkgactions.DecodeTypedReviewExecuteResult(rawExec)
		if err != nil {
			t.Fatalf("DecodeTypedReviewExecuteResult: %v\nbody: %s", err, rawExec)
		}
		execRes := execResAny.(pkgactions.DeploymentRollbackResult)
		if execEnv.Target.ResourceVersion != "12" || execEnv.Target.Generation != 5 {
			t.Fatalf("execute target should retain pre-write version/gen, got %+v", execEnv.Target)
		}
		if execRes.ResourceVersion != "15" || execRes.Generation != 6 || execRes.Revision != 1 || execRes.TemplateDigest != prevChange.TemplateDigest {
			t.Fatalf("unexpected rollback result: %+v", execRes)
		}
		if !strings.Contains(string(lastPatch), `"path":"/metadata/uid"`) || !strings.Contains(string(lastPatch), `"deploy-uid-1"`) {
			t.Fatalf("rollback patch missing UID pin: %s", lastPatch)
		}
	})

	t.Run("wrong revision, wrong UID, changed RS, denied permission, admission mutation, and lost receipt", func(t *testing.T) {
		dep := makeRollbackDeployment("deploy-uid-1", "10", 5, "shop/checkout:v2", nil)
		rs1 := makeRollbackRS("checkout-rev1", "rs-uid-1", "deploy-uid-1", "1", "shop/checkout:v1", nil)
		router, dyn, _ := typedReviewRouter(t, auth.Config{}, nil, nil, dep, rs1)

		// Wrong revision on preview -> 404 rollback_revision_not_found.
		code, _, out := requestTypedAction(t, router, "apps", "Deployment", "shop", "checkout", "preview",
			map[string]any{"action": "rollback", "parameters": map[string]any{"revision": 99}},
		)
		if code != http.StatusNotFound || out["error_code"] != pkgactions.ErrCodeRollbackRevisionNotFound {
			t.Fatalf("wrong revision preview = %d %v", code, out)
		}

		// Valid preview for rev 1.
		code, rawPrev, _ := requestTypedAction(t, router, "apps", "Deployment", "shop", "checkout", "preview",
			map[string]any{"action": "rollback", "parameters": map[string]any{"revision": 1}},
		)
		if code != http.StatusOK {
			t.Fatalf("preview = %d %s", code, rawPrev)
		}
		prevEnv, _, err := pkgactions.DecodeTypedReviewPreview(rawPrev)
		if err != nil {
			t.Fatal(err)
		}

		// Wrong UID -> 409 workload_changed.
		code, _, out = requestTypedAction(t, router, "apps", "Deployment", "shop", "checkout", "execute", map[string]any{
			"action":      "rollback",
			"parameters":  map[string]any{"revision": 1},
			"uid":         "wrong-uid",
			"reviewToken": prevEnv.ReviewToken,
		})
		if code != http.StatusConflict || out["error_code"] != pkgactions.ErrCodeWorkloadChanged {
			t.Fatalf("wrong UID = %d %v", code, out)
		}

		// RS annotations mutated between preview and execute -> 409 workload_changed.
		rsMut := rs1.DeepCopy()
		rsMut.SetAnnotations(map[string]string{"deployment.kubernetes.io/revision": "1", "kubernetes.io/change-cause": "tampered"})
		if err := dyn.Tracker().Update(rsGVR, rsMut, "shop"); err != nil {
			t.Fatal(err)
		}
		code, _, out = requestTypedAction(t, router, "apps", "Deployment", "shop", "checkout", "execute", map[string]any{
			"action":      "rollback",
			"parameters":  map[string]any{"revision": 1},
			"uid":         prevEnv.Target.UID,
			"reviewToken": prevEnv.ReviewToken,
		})
		if code != http.StatusConflict || out["error_code"] != pkgactions.ErrCodeWorkloadChanged {
			t.Fatalf("RS mutated = %d %v", code, out)
		}
		// Restore RS.
		if err := dyn.Tracker().Update(rsGVR, rs1, "shop"); err != nil {
			t.Fatal(err)
		}

		// Denied permission -> 403.
		var patchErr error
		var patchReply runtime.Object
		var patchCalls int
		dyn.PrependReactor("patch", "deployments", func(clienttesting.Action) (bool, runtime.Object, error) {
			patchCalls++
			return true, patchReply, patchErr
		})
		patchErr = apierrors.NewForbidden(deployGVR.GroupResource(), "checkout", errors.New("denied"))
		code, _, _ = requestTypedAction(t, router, "apps", "Deployment", "shop", "checkout", "execute", map[string]any{
			"action":      "rollback",
			"parameters":  map[string]any{"revision": 1},
			"uid":         prevEnv.Target.UID,
			"reviewToken": prevEnv.ReviewToken,
		})
		if code != http.StatusForbidden {
			t.Fatalf("denied permission = %d, want 403", code)
		}

		// Admission changed data (mutating webhook altered stored image) -> 409 workload_action_not_stored.
		patchErr = nil
		mutated := dep.DeepCopy()
		mutated.Object["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)["image"] = "shop/checkout:injected"
		mutated.SetResourceVersion("16")
		mutated.SetGeneration(6)
		patchReply = mutated
		code, _, out = requestTypedAction(t, router, "apps", "Deployment", "shop", "checkout", "execute", map[string]any{
			"action":      "rollback",
			"parameters":  map[string]any{"revision": 1},
			"uid":         prevEnv.Target.UID,
			"reviewToken": prevEnv.ReviewToken,
		})
		if code != http.StatusConflict || out["error_code"] != pkgactions.ErrCodeActionNotStored {
			t.Fatalf("admission mutated = %d %v, want 409 %s", code, out, pkgactions.ErrCodeActionNotStored)
		}

		// Lost receipt (timeout) -> 504 workload_action_unconfirmed, single patch attempt!
		patchCalls = 0
		patchReply = nil
		patchErr = context.DeadlineExceeded
		code, _, out = requestTypedAction(t, router, "apps", "Deployment", "shop", "checkout", "execute", map[string]any{
			"action":      "rollback",
			"parameters":  map[string]any{"revision": 1},
			"uid":         prevEnv.Target.UID,
			"reviewToken": prevEnv.ReviewToken,
		})
		if code != http.StatusGatewayTimeout || out["error_code"] != pkgactions.ErrCodeActionUnconfirmed || patchCalls != 1 {
			t.Fatalf("lost receipt = %d %v patches=%d, want 504 %s with 1 patch", code, out, patchCalls, pkgactions.ErrCodeActionUnconfirmed)
		}
	})

	t.Run("annotation-only rollback allowed and already-current template+annotations refused unchanged", func(t *testing.T) {
		dep := makeRollbackDeployment("deploy-uid-ann", "20", 5, "shop/checkout:v1", map[string]any{"kubernetes.io/change-cause": "v2"})
		rs1 := makeRollbackRS("checkout-rev1", "rs-uid-1", "deploy-uid-ann", "1", "shop/checkout:v1", map[string]any{"kubernetes.io/change-cause": "v1"})
		// Match Deployment's exact pod template so only non-kept annotations differ.
		rs1.Object["spec"].(map[string]any)["template"] = runtime.DeepCopyJSON(dep.Object["spec"].(map[string]any)["template"].(map[string]any))
		router, dyn, _ := typedReviewRouter(t, auth.Config{}, nil, nil, dep, rs1)

		dyn.PrependReactor("patch", "deployments", func(action clienttesting.Action) (bool, runtime.Object, error) {
			pa := action.(clienttesting.PatchAction)
			var ops []map[string]any
			_ = json.Unmarshal(pa.GetPatch(), &ops)
			stored := dep.DeepCopy()
			for _, op := range ops {
				switch op["path"] {
				case "/spec/template":
					stored.Object["spec"].(map[string]any)["template"] = op["value"]
				case "/metadata/annotations":
					stored.Object["metadata"].(map[string]any)["annotations"] = op["value"]
				}
			}
			stored.SetResourceVersion("21")
			// Annotation-only patch does not increment spec generation in Kubernetes.
			return true, stored, nil
		})

		code, rawPrev, _ := requestTypedAction(t, router, "apps", "Deployment", "shop", "checkout", "preview",
			map[string]any{"action": "rollback", "parameters": map[string]any{"revision": 1}},
		)
		if code != http.StatusOK {
			t.Fatalf("annotation-only preview = %d %s", code, rawPrev)
		}
		prevEnv, prevChangeAny, err := pkgactions.DecodeTypedReviewPreview(rawPrev)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(prevChangeAny.(pkgactions.DeploymentRollbackPreviewChange).ChangedPaths, `metadata.annotations["kubernetes.io/change-cause"]`) {
			t.Fatalf("expected annotation path in %+v", prevChangeAny)
		}
		code, rawExec, _ := requestTypedAction(t, router, "apps", "Deployment", "shop", "checkout", "execute", map[string]any{
			"action":      "rollback",
			"parameters":  map[string]any{"revision": 1},
			"uid":         prevEnv.Target.UID,
			"reviewToken": prevEnv.ReviewToken,
		})
		if code != http.StatusOK {
			t.Fatalf("annotation-only execute = %d %s", code, rawExec)
		}

		// When both template and non-kept annotations match, rollback is refused as unchanged.
		depSame := makeRollbackDeployment("deploy-uid-same", "20", 5, "shop/checkout:v1", map[string]any{"kubernetes.io/change-cause": "v1"})
		rsSame := makeRollbackRS("checkout-rev1", "rs-uid-1", "deploy-uid-same", "1", "shop/checkout:v1", map[string]any{"kubernetes.io/change-cause": "v1"})
		rsSame.Object["spec"].(map[string]any)["template"] = runtime.DeepCopyJSON(depSame.Object["spec"].(map[string]any)["template"].(map[string]any))
		routerSame, _, _ := typedReviewRouter(t, auth.Config{}, nil, nil, depSame, rsSame)
		code, _, out := requestTypedAction(t, routerSame, "apps", "Deployment", "shop", "checkout", "preview",
			map[string]any{"action": "rollback", "parameters": map[string]any{"revision": 1}},
		)
		if code != http.StatusConflict || out["error_code"] != pkgactions.ErrCodeActionUnchanged {
			t.Fatalf("already-current rollback = %d %v, want 409 %s", code, out, pkgactions.ErrCodeActionUnchanged)
		}
	})
}

func TestTypedCronJobTriggerEndToEndAndEdgeCases(t *testing.T) {
	cronGVR := schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "cronjobs"}
	jobGVR := schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "jobs"}

	t.Run("happy path + status churn allowed + distinct Job UID + no secret leak", func(t *testing.T) {
		cj := makeCronJob("cj-uid-2", "88", 3, "shop/nightly:v1")
		router, dyn, _ := typedReviewRouter(t, auth.Config{}, nil, nil, cj)
		dyn.PrependReactor("create", "jobs", func(action clienttesting.Action) (bool, runtime.Object, error) {
			ca := action.(clienttesting.CreateAction)
			job := ca.GetObject().(*unstructured.Unstructured).DeepCopy()
			job.SetUID("job-uid-99")
			job.SetResourceVersion("501")
			if err := dyn.Tracker().Add(job); err != nil {
				return true, nil, err
			}
			return true, job, nil
		})

		code, rawPrev, _ := requestTypedAction(t, router, "batch", "CronJob", "shop", "nightly", "preview", `{"action":"trigger"}`)
		if code != http.StatusOK {
			t.Fatalf("preview = %d %s", code, rawPrev)
		}
		if strings.Contains(string(rawPrev), "top-secret-token") {
			t.Fatalf("trigger preview leaked env value: %s", rawPrev)
		}
		if len(dyn.Actions()) != 1 || dyn.Actions()[0].GetVerb() != "get" {
			t.Fatalf("trigger preview should issue only GET cronjob, got %v", dyn.Actions())
		}
		prevEnv, prevChangeAny, err := pkgactions.DecodeTypedReviewPreview(rawPrev)
		if err != nil {
			t.Fatalf("DecodeTypedReviewPreview: %v", err)
		}
		prevChange := prevChangeAny.(pkgactions.CronJobTriggerPreviewChange)

		// Status-only update on CronJob (e.g. lastScheduleTime) keeps reviewToken valid.
		cj.Object["status"] = map[string]any{"lastScheduleTime": "2026-11-28T02:00:00Z"}
		cj.SetResourceVersion("89")
		cj.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: "cronjob-controller", Subresource: "status"}})
		if err := dyn.Tracker().Update(cronGVR, cj, "shop"); err != nil {
			t.Fatal(err)
		}

		code, rawExec, _ := requestTypedAction(t, router, "batch", "CronJob", "shop", "nightly", "execute", map[string]any{
			"action":      "trigger",
			"parameters":  map[string]any{"jobName": prevChange.JobName},
			"uid":         prevEnv.Target.UID,
			"reviewToken": prevEnv.ReviewToken,
		})
		if code != http.StatusOK {
			t.Fatalf("execute = %d %s", code, rawExec)
		}
		execEnv, execResAny, err := pkgactions.DecodeTypedReviewExecuteResult(rawExec)
		if err != nil {
			t.Fatalf("DecodeTypedReviewExecuteResult: %v", err)
		}
		execRes := execResAny.(pkgactions.CronJobTriggerResult)
		if execEnv.Target.UID != "cj-uid-2" || execRes.JobUID != "job-uid-99" || execRes.JobName != prevChange.JobName || execRes.PayloadDigest != prevChange.PayloadDigest {
			t.Fatalf("unexpected trigger result: env=%+v res=%+v", execEnv, execRes)
		}
		created, err := dyn.Tracker().Get(jobGVR, "shop", prevChange.JobName)
		if err != nil {
			t.Fatalf("expected created Job in tracker: %v", err)
		}
		if created.(*unstructured.Unstructured).GetAnnotations()["radar.skyhook.io/submission"] == "" {
			t.Fatalf("created Job missing provenance annotation")
		}
	})

	t.Run("name collision, denied permission, admission altered provenance, and lost receipt recovery vs unconfirmed", func(t *testing.T) {
		cj := makeCronJob("cj-uid-2", "88", 3, "shop/nightly:v1")
		router, dyn, _ := typedReviewRouter(t, auth.Config{}, nil, nil, cj)

		code, rawPrev, _ := requestTypedAction(t, router, "batch", "CronJob", "shop", "nightly", "preview", `{"action":"trigger"}`)
		if code != http.StatusOK {
			t.Fatalf("preview = %d %s", code, rawPrev)
		}
		prevEnv, prevChangeAny, err := pkgactions.DecodeTypedReviewPreview(rawPrev)
		if err != nil {
			t.Fatal(err)
		}
		prevChange := prevChangeAny.(pkgactions.CronJobTriggerPreviewChange)

		// Name collision with unrelated Job -> 409 job_name_occupied.
		stranger := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "batch/v1", "kind": "Job",
			"metadata": map[string]any{"name": prevChange.JobName, "namespace": "shop", "uid": "other-job-uid"},
		}}
		if err := dyn.Tracker().Add(stranger); err != nil {
			t.Fatal(err)
		}
		code, _, out := requestTypedAction(t, router, "batch", "CronJob", "shop", "nightly", "execute", map[string]any{
			"action":      "trigger",
			"parameters":  map[string]any{"jobName": prevChange.JobName},
			"uid":         prevEnv.Target.UID,
			"reviewToken": prevEnv.ReviewToken,
		})
		if code != http.StatusConflict || out["error_code"] != pkgactions.ErrCodeJobNameOccupied {
			t.Fatalf("name collision = %d %v, want 409 %s", code, out, pkgactions.ErrCodeJobNameOccupied)
		}
		if err := dyn.Tracker().Delete(jobGVR, "shop", prevChange.JobName); err != nil {
			t.Fatal(err)
		}

		// Denied permission -> 403.
		var mode string
		var createCalls int
		dyn.PrependReactor("create", "jobs", func(action clienttesting.Action) (bool, runtime.Object, error) {
			createCalls++
			ca := action.(clienttesting.CreateAction)
			job := ca.GetObject().(*unstructured.Unstructured).DeepCopy()
			switch mode {
			case "forbidden":
				return true, nil, apierrors.NewForbidden(jobGVR.GroupResource(), job.GetName(), errors.New("denied"))
			case "admission-stripped":
				job.SetUID("job-uid-bad")
				job.SetAnnotations(map[string]string{"cronjob.kubernetes.io/instantiate": "manual"}) // stripped provenance
				return true, job, nil
			case "lost-receipt-landed":
				job.SetUID("job-uid-recovered")
				_ = dyn.Tracker().Add(job)
				return true, nil, context.DeadlineExceeded
			case "lost-receipt-missing":
				return true, nil, context.DeadlineExceeded
			default:
				return false, nil, nil
			}
		})

		mode = "forbidden"
		code, _, _ = requestTypedAction(t, router, "batch", "CronJob", "shop", "nightly", "execute", map[string]any{
			"action":      "trigger",
			"parameters":  map[string]any{"jobName": prevChange.JobName},
			"uid":         prevEnv.Target.UID,
			"reviewToken": prevEnv.ReviewToken,
		})
		if code != http.StatusForbidden {
			t.Fatalf("denied permission = %d, want 403", code)
		}

		// Admission changed/stripped provenance -> 409 workload_action_not_stored.
		mode = "admission-stripped"
		code, _, out = requestTypedAction(t, router, "batch", "CronJob", "shop", "nightly", "execute", map[string]any{
			"action":      "trigger",
			"parameters":  map[string]any{"jobName": prevChange.JobName},
			"uid":         prevEnv.Target.UID,
			"reviewToken": prevEnv.ReviewToken,
		})
		if code != http.StatusConflict || out["error_code"] != pkgactions.ErrCodeActionNotStored {
			t.Fatalf("admission stripped provenance = %d %v, want 409 %s", code, out, pkgactions.ErrCodeActionNotStored)
		}

		// Lost receipt where Job did NOT land -> 504 workload_action_unconfirmed, single Create!
		mode = "lost-receipt-missing"
		createCalls = 0
		code, _, out = requestTypedAction(t, router, "batch", "CronJob", "shop", "nightly", "execute", map[string]any{
			"action":      "trigger",
			"parameters":  map[string]any{"jobName": prevChange.JobName},
			"uid":         prevEnv.Target.UID,
			"reviewToken": prevEnv.ReviewToken,
		})
		if code != http.StatusGatewayTimeout || out["error_code"] != pkgactions.ErrCodeActionUnconfirmed || createCalls != 1 {
			t.Fatalf("lost receipt missing = %d %v creates=%d", code, out, createCalls)
		}

		// Lost receipt where Job DID land with matching provenance -> read-only recovery confirms 200 with jobUID, single Create!
		mode = "lost-receipt-landed"
		createCalls = 0
		code, rawExec, _ := requestTypedAction(t, router, "batch", "CronJob", "shop", "nightly", "execute", map[string]any{
			"action":      "trigger",
			"parameters":  map[string]any{"jobName": prevChange.JobName},
			"uid":         prevEnv.Target.UID,
			"reviewToken": prevEnv.ReviewToken,
		})
		if code != http.StatusOK || createCalls != 1 {
			t.Fatalf("lost receipt recovery = %d creates=%d body=%s", code, createCalls, rawExec)
		}
		_, execResAny, err := pkgactions.DecodeTypedReviewExecuteResult(rawExec)
		if err != nil {
			t.Fatalf("DecodeTypedReviewExecuteResult(recovered): %v", err)
		}
		if execResAny.(pkgactions.CronJobTriggerResult).JobUID != "job-uid-recovered" {
			t.Fatalf("recovered result = %+v, want job-uid-recovered", execResAny)
		}
	})
}

func TestTypedPodEvictEndToEndAndEdgeCases(t *testing.T) {
	var (
		livePod        *corev1.Pod
		pdbListResp    *policyv1.PodDisruptionBudgetList
		pdbListErr     int
		evictHandler   func(*http.Request, []byte) (*http.Response, error)
		evictPostCount atomic.Int32
		seenUsers      []string
	)

	cfg := &rest.Config{
		Host: "http://fake.k8s.local",
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if u := r.Header.Get("Impersonate-User"); u != "" {
				seenUsers = append(seenUsers, r.Method+" "+r.URL.Path+" as "+u)
			}
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/shop/pods/checkout-0":
				if livePod == nil {
					return typedJSONHTTPResponse(http.StatusNotFound, apierrors.NewNotFound(schema.GroupResource{Resource: "pods"}, "checkout-0").Status()), nil
				}
				return typedJSONHTTPResponse(http.StatusOK, livePod), nil
			case r.Method == http.MethodGet && r.URL.Path == "/apis/policy/v1/namespaces/shop/poddisruptionbudgets":
				if pdbListErr != 0 {
					return typedJSONHTTPResponse(pdbListErr, apierrors.NewForbidden(schema.GroupResource{Group: "policy", Resource: "poddisruptionbudgets"}, "", errors.New("denied")).Status()), nil
				}
				return typedJSONHTTPResponse(http.StatusOK, pdbListResp), nil
			case r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces/shop/pods/checkout-0/eviction":
				evictPostCount.Add(1)
				body, _ := io.ReadAll(r.Body)
				return evictHandler(r, body)
			default:
				return typedJSONHTTPResponse(http.StatusNotFound, metav1.Status{Status: metav1.StatusFailure, Code: 404, Message: "unexpected path " + r.URL.Path}), nil
			}
		}),
	}
	typedClient, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	router, _, _ := typedReviewRouter(t, auth.Config{Mode: "proxy", Secret: "test-secret"}, cfg, typedClient)

	minAvail := intstr.FromInt32(1)
	pdbListResp = &policyv1.PodDisruptionBudgetList{
		TypeMeta: metav1.TypeMeta{APIVersion: "policy/v1", Kind: "PodDisruptionBudgetList"},
		Items: []policyv1.PodDisruptionBudget{{
			ObjectMeta: metav1.ObjectMeta{Name: "checkout-pdb", Namespace: "shop"},
			Spec: policyv1.PodDisruptionBudgetSpec{
				MinAvailable: &minAvail,
				Selector:     &metav1.LabelSelector{MatchLabels: map[string]string{"app": "checkout"}},
			},
			Status: policyv1.PodDisruptionBudgetStatus{DisruptionsAllowed: 1, ExpectedPods: 2, CurrentHealthy: 2},
		}},
	}

	asAlice := func(r *http.Request) {
		r.Header.Set("X-Forwarded-User", "alice")
		r.Header.Set("X-Forwarded-Groups", "operators")
	}

	t.Run("happy path + impersonated caller + status churn allowed + UID precondition", func(t *testing.T) {
		livePod = makeControlledPod("pod-uid-3", "1205", "node-a")
		seenUsers = nil
		evictPostCount.Store(0)
		var capturedEviction policyv1.Eviction
		evictHandler = func(_ *http.Request, body []byte) (*http.Response, error) {
			if err := json.Unmarshal(body, &capturedEviction); err != nil {
				return nil, err
			}
			return typedJSONHTTPResponse(http.StatusCreated, metav1.Status{Status: metav1.StatusSuccess, Code: 201}), nil
		}

		// Background principal refused when requireUserIdentity=true.
		code, _, out := requestTypedAction(t, router, "core", "Pod", "shop", "checkout-0", "preview", `{"action":"evict","requireUserIdentity":true}`, func(r *http.Request) {
			r.Header.Set("X-Forwarded-User", "radar:ai:org")
		})
		if code != http.StatusForbidden || out["error_code"] != "workload_action_user_required" {
			t.Fatalf("background requireUserIdentity = %d %v, want 403 workload_action_user_required", code, out)
		}

		code, rawPrev, _ := requestTypedAction(t, router, "core", "Pod", "shop", "checkout-0", "preview", `{"action":"evict","requireUserIdentity":true}`, asAlice)
		if code != http.StatusOK {
			t.Fatalf("evict preview = %d %s", code, rawPrev)
		}
		if strings.Contains(string(rawPrev), "pod-secret-pass") {
			t.Fatalf("evict preview leaked pod env value: %s", rawPrev)
		}
		prevEnv, prevChangeAny, err := pkgactions.DecodeTypedReviewPreview(rawPrev)
		if err != nil {
			t.Fatalf("DecodeTypedReviewPreview: %v\nbody: %s", err, rawPrev)
		}
		prevChange := prevChangeAny.(pkgactions.PodEvictPreviewChange)
		if prevChange.Controller != (pkgactions.PodControllerRef{Kind: "ReplicaSet", Name: "checkout-6f8b9c7d5"}) ||
			prevChange.NodeName != "node-a" ||
			prevChange.Disruption == nil || !slices.Equal(prevChange.Disruption.PodDisruptionBudgets, []string{"checkout-pdb"}) {
			t.Fatalf("unexpected evict preview change: %+v", prevChange)
		}

		// Status-only Pod update keeps reviewToken valid.
		livePod.ResourceVersion = "1209"
		livePod.Status.PodIP = "10.0.0.5"
		livePod.ManagedFields = []metav1.ManagedFieldsEntry{{Manager: "kubelet", Subresource: "status"}}

		var auditBuf bytes.Buffer
		prevLog := log.Writer()
		log.SetOutput(&auditBuf)
		t.Cleanup(func() { log.SetOutput(prevLog) })

		code, rawExec, _ := requestTypedAction(t, router, "core", "Pod", "shop", "checkout-0", "execute", map[string]any{
			"action":              "evict",
			"uid":                 prevEnv.Target.UID,
			"reviewToken":         prevEnv.ReviewToken,
			"requireUserIdentity": true,
		}, asAlice)
		if code != http.StatusOK || evictPostCount.Load() != 1 {
			t.Fatalf("evict execute = %d posts=%d body=%s", code, evictPostCount.Load(), rawExec)
		}
		execEnv, execResAny, err := pkgactions.DecodeTypedReviewExecuteResult(rawExec)
		if err != nil {
			t.Fatalf("DecodeTypedReviewExecuteResult: %v\nbody: %s", err, rawExec)
		}
		if execEnv.Target.UID != "pod-uid-3" || !execResAny.(pkgactions.PodEvictResult).Accepted {
			t.Fatalf("unexpected evict result: env=%+v res=%+v", execEnv, execResAny)
		}
		if strings.Contains(string(rawExec), `"podUID"`) {
			t.Fatalf("evict execute response must not duplicate podUID: %s", rawExec)
		}
		if capturedEviction.DeleteOptions == nil || capturedEviction.DeleteOptions.Preconditions == nil ||
			capturedEviction.DeleteOptions.Preconditions.UID == nil || *capturedEviction.DeleteOptions.Preconditions.UID != "pod-uid-3" ||
			capturedEviction.DeleteOptions.Preconditions.ResourceVersion == nil || *capturedEviction.DeleteOptions.Preconditions.ResourceVersion != "1209" {
			t.Fatalf("eviction missing UID/latest ResourceVersion preconditions: %+v", capturedEviction)
		}
		if !slices.Contains(seenUsers, "POST /api/v1/namespaces/shop/pods/checkout-0/eviction as alice") {
			t.Fatalf("expected caller impersonation on eviction POST, saw %v", seenUsers)
		}
		if !strings.Contains(auditBuf.String(), `outcome="accepted"`) {
			t.Fatalf("expected accepted audit outcome, got %q", auditBuf.String())
		}

		// Caller requesting an exact earlier expectedResourceVersion still refuses status churn before POST.
		evictPostCount.Store(0)
		code, _, out = requestTypedAction(t, router, "core", "Pod", "shop", "checkout-0", "execute", map[string]any{
			"action":                  "evict",
			"uid":                     prevEnv.Target.UID,
			"reviewToken":             prevEnv.ReviewToken,
			"expectedResourceVersion": "1205",
		}, asAlice)
		if code != http.StatusConflict || out["error_code"] != pkgactions.ErrCodeWorkloadChanged || evictPostCount.Load() != 0 {
			t.Fatalf("expectedResourceVersion mismatch = %d %v posts=%d, want 409 %s with 0 POSTs", code, out, evictPostCount.Load(), pkgactions.ErrCodeWorkloadChanged)
		}
	})

	t.Run("PDB 429 vs throttle 429, denied, replaced, gone, unmanaged, forbidden PDB preview, and lost receipt", func(t *testing.T) {
		livePod = makeControlledPod("pod-uid-3", "1205", "node-a")
		pdbListErr = http.StatusForbidden

		// Preview with forbidden PDB list succeeds with disruption omitted (never claiming zero PDBs).
		code, rawPrev, _ := requestTypedAction(t, router, "core", "Pod", "shop", "checkout-0", "preview", `{"action":"evict"}`, asAlice)
		if code != http.StatusOK {
			t.Fatalf("preview with forbidden PDB = %d %s", code, rawPrev)
		}
		prevEnv, prevChangeAny, err := pkgactions.DecodeTypedReviewPreview(rawPrev)
		if err != nil {
			t.Fatal(err)
		}
		if prevChangeAny.(pkgactions.PodEvictPreviewChange).Disruption != nil {
			t.Fatalf("forbidden PDB list must omit disruption, got %+v", prevChangeAny)
		}
		pdbListErr = 0

		// 1. PDB denial (429 with DisruptionBudget cause + Retry-After): single POST, distinct code!
		evictPostCount.Store(0)
		evictHandler = func(*http.Request, []byte) (*http.Response, error) {
			return typedJSONHTTPResponse(http.StatusTooManyRequests, metav1.Status{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
				Status:   metav1.StatusFailure,
				Reason:   metav1.StatusReasonTooManyRequests,
				Code:     http.StatusTooManyRequests,
				Message:  "Cannot evict pod as it would violate the pod's disruption budget.",
				Details: &metav1.StatusDetails{
					Causes: []metav1.StatusCause{{Type: "DisruptionBudget", Message: "The disruption budget checkout-pdb is still being processed"}},
				},
			}, [2]string{"Retry-After", "1"}), nil
		}
		code, _, out := requestTypedAction(t, router, "core", "Pod", "shop", "checkout-0", "execute", map[string]any{
			"action": "evict", "uid": prevEnv.Target.UID, "reviewToken": prevEnv.ReviewToken,
		}, asAlice)
		if code != http.StatusTooManyRequests || out["error_code"] != pkgactions.ErrCodePodEvictionPDBBlocked || evictPostCount.Load() != 1 {
			t.Fatalf("PDB denial = %d %v posts=%d, want 429 %s with 1 POST", code, out, evictPostCount.Load(), pkgactions.ErrCodePodEvictionPDBBlocked)
		}

		// 2. API throttle (429 WITHOUT DisruptionBudget cause + Retry-After): single POST, distinct code!
		evictPostCount.Store(0)
		evictHandler = func(*http.Request, []byte) (*http.Response, error) {
			return typedJSONHTTPResponse(http.StatusTooManyRequests, metav1.Status{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
				Status:   metav1.StatusFailure,
				Reason:   metav1.StatusReasonTooManyRequests,
				Code:     http.StatusTooManyRequests,
				Message:  "Too Many Requests",
			}, [2]string{"Retry-After", "1"}), nil
		}
		code, _, out = requestTypedAction(t, router, "core", "Pod", "shop", "checkout-0", "execute", map[string]any{
			"action": "evict", "uid": prevEnv.Target.UID, "reviewToken": prevEnv.ReviewToken,
		}, asAlice)
		if code != http.StatusTooManyRequests || out["error_code"] != pkgactions.ErrCodePodEvictionThrottled || evictPostCount.Load() != 1 {
			t.Fatalf("throttle = %d %v posts=%d, want 429 %s with 1 POST", code, out, evictPostCount.Load(), pkgactions.ErrCodePodEvictionThrottled)
		}

		// 3. Denied permission (403).
		evictHandler = func(*http.Request, []byte) (*http.Response, error) {
			return typedJSONHTTPResponse(http.StatusForbidden, apierrors.NewForbidden(schema.GroupResource{Resource: "pods/eviction"}, "checkout-0", errors.New("denied")).Status()), nil
		}
		code, _, _ = requestTypedAction(t, router, "core", "Pod", "shop", "checkout-0", "execute", map[string]any{
			"action": "evict", "uid": prevEnv.Target.UID, "reviewToken": prevEnv.ReviewToken,
		}, asAlice)
		if code != http.StatusForbidden {
			t.Fatalf("denied evict = %d, want 403", code)
		}

		// 4. Lost receipt (transport reset) -> 502 workload_action_unconfirmed, single POST!
		evictPostCount.Store(0)
		evictHandler = func(*http.Request, []byte) (*http.Response, error) {
			return nil, errors.New("connection reset by peer")
		}
		code, _, out = requestTypedAction(t, router, "core", "Pod", "shop", "checkout-0", "execute", map[string]any{
			"action": "evict", "uid": prevEnv.Target.UID, "reviewToken": prevEnv.ReviewToken,
		}, asAlice)
		if code != http.StatusBadGateway || out["error_code"] != pkgactions.ErrCodeActionUnconfirmed || evictPostCount.Load() != 1 {
			t.Fatalf("lost receipt = %d %v posts=%d, want 502 %s with 1 POST", code, out, evictPostCount.Load(), pkgactions.ErrCodeActionUnconfirmed)
		}

		// 4b. Precondition conflict at eviction POST (changed or replaced Pod after final verified GET) -> 409 workload_changed, 1 POST!
		evictPostCount.Store(0)
		evictHandler = func(*http.Request, []byte) (*http.Response, error) {
			return typedJSONHTTPResponse(http.StatusConflict, metav1.Status{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
				Status:   metav1.StatusFailure,
				Reason:   metav1.StatusReasonConflict,
				Code:     http.StatusConflict,
				Message:  "Operation cannot be fulfilled on pods \"checkout-0\": the ResourceVersion in the precondition (1205) does not match the ResourceVersion in record (1210)",
			}), nil
		}
		code, _, out = requestTypedAction(t, router, "core", "Pod", "shop", "checkout-0", "execute", map[string]any{
			"action": "evict", "uid": prevEnv.Target.UID, "reviewToken": prevEnv.ReviewToken,
		}, asAlice)
		if code != http.StatusConflict || out["error_code"] != pkgactions.ErrCodeWorkloadChanged || evictPostCount.Load() != 1 {
			t.Fatalf("evict POST conflict = %d %v posts=%d, want 409 %s with 1 POST", code, out, evictPostCount.Load(), pkgactions.ErrCodeWorkloadChanged)
		}
		if errMsg, _ := out["error"].(string); !strings.Contains(errMsg, "changed or was replaced") {
			t.Fatalf("evict POST conflict error = %q, want message covering changed or replaced pod", errMsg)
		}

		// 5. Replaced Pod (live UID changed) -> 409 workload_changed, zero eviction POSTs!
		evictPostCount.Store(0)
		livePod = makeControlledPod("pod-uid-replacement", "1210", "node-a")
		code, _, out = requestTypedAction(t, router, "core", "Pod", "shop", "checkout-0", "execute", map[string]any{
			"action": "evict", "uid": prevEnv.Target.UID, "reviewToken": prevEnv.ReviewToken,
		}, asAlice)
		if code != http.StatusConflict || out["error_code"] != pkgactions.ErrCodeWorkloadChanged || evictPostCount.Load() != 0 {
			t.Fatalf("replaced pod = %d %v posts=%d, want 409 %s with 0 POSTs", code, out, evictPostCount.Load(), pkgactions.ErrCodeWorkloadChanged)
		}

		// 6. Already gone Pod -> 404 workload_not_found, zero eviction POSTs!
		livePod = nil
		code, _, out = requestTypedAction(t, router, "core", "Pod", "shop", "checkout-0", "execute", map[string]any{
			"action": "evict", "uid": prevEnv.Target.UID, "reviewToken": prevEnv.ReviewToken,
		}, asAlice)
		if code != http.StatusNotFound || out["error_code"] != pkgactions.ErrCodeWorkloadNotFound || evictPostCount.Load() != 0 {
			t.Fatalf("gone pod = %d %v posts=%d, want 404 %s with 0 POSTs", code, out, evictPostCount.Load(), pkgactions.ErrCodeWorkloadNotFound)
		}

		// 7. Unmanaged Pod refused on preview -> 409 pod_evict_not_applicable.
		unmanaged := makeControlledPod("pod-uid-bare", "1300", "node-a")
		unmanaged.OwnerReferences = nil
		livePod = unmanaged
		code, _, out = requestTypedAction(t, router, "core", "Pod", "shop", "checkout-0", "preview", `{"action":"evict"}`, asAlice)
		if code != http.StatusConflict || out["error_code"] != pkgactions.ErrCodePodEvictNotApplicable {
			t.Fatalf("unmanaged pod preview = %d %v, want 409 %s", code, out, pkgactions.ErrCodePodEvictNotApplicable)
		}
	})
}
