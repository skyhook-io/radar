package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/client-go/rest"
	clienttesting "k8s.io/client-go/testing"
)

func requestResourceAction(t *testing.T, router http.Handler, stage string, body any) (int, []byte, map[string]any) {
	t.Helper()
	data, ok := body.(string)
	if !ok {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		data = string(b)
	}
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/resource-actions/"+stage, strings.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	return w.Code, w.Body.Bytes(), out
}

func TestWorkloadActionReviewAndExecute(t *testing.T) {
	for _, tc := range []struct {
		actionID      pkgactions.ActionID
		group         string
		kind, version string
		act, field    string
		spec          map[string]any
		replicas      *int32
		before, after any
	}{
		{pkgactions.ActionDeploymentScale, "apps", "Deployment", "apps/v1", "scale", "spec.replicas", map[string]any{"replicas": int64(3)}, int32Ptr(0), int64(3), int64(0)},
		{pkgactions.ActionStatefulSetScale, "apps", "StatefulSet", "apps/v1", "scale", "spec.replicas", map[string]any{}, int32Ptr(4), nil, int64(4)},
		{pkgactions.ActionRolloutScale, "argoproj.io", "Rollout", "argoproj.io/v1alpha1", "scale", "spec.replicas", map[string]any{"replicas": int64(4)}, int32Ptr(2), int64(4), int64(2)},
		{pkgactions.ActionDeploymentPause, "apps", "Deployment", "apps/v1", "pause", "spec.paused", map[string]any{}, nil, false, true},
		{pkgactions.ActionDeploymentResume, "apps", "Deployment", "apps/v1", "resume", "spec.paused", map[string]any{"paused": true}, nil, true, false},
		{pkgactions.ActionCronJobSuspend, "batch", "CronJob", "batch/v1", "suspend", "spec.suspend", map[string]any{}, nil, false, true},
		{pkgactions.ActionCronJobResume, "batch", "CronJob", "batch/v1", "resume", "spec.suspend", map[string]any{"suspend": true}, nil, true, false},
		{pkgactions.ActionDeploymentRestart, "apps", "Deployment", "apps/v1", "restart", `spec.template.metadata.annotations["kubectl.kubernetes.io/restartedAt"]`, map[string]any{}, nil, nil, nil},
		{pkgactions.ActionStatefulSetRestart, "apps", "StatefulSet", "apps/v1", "restart", `spec.template.metadata.annotations["kubectl.kubernetes.io/restartedAt"]`, map[string]any{}, nil, nil, nil},
		{pkgactions.ActionDaemonSetRestart, "apps", "DaemonSet", "apps/v1", "restart", `spec.template.metadata.annotations["kubectl.kubernetes.io/restartedAt"]`, map[string]any{}, nil, nil, nil},
		{pkgactions.ActionRolloutRestart, "argoproj.io", "Rollout", "argoproj.io/v1alpha1", "restart", "spec.restartAt", map[string]any{}, nil, nil, nil},
	} {
		t.Run(string(tc.actionID), func(t *testing.T) {
			obj := reviewedDeployment()
			obj.SetKind(tc.kind)
			obj.SetAPIVersion(tc.version)
			obj.Object["spec"] = tc.spec
			router, dyn := reviewedRestartRouter(t, obj)

			input := map[string]any{
				"actionId": tc.actionID,
				"target":   map[string]any{"namespace": "prod", "name": "web"},
			}
			if tc.replicas != nil {
				input["parameters"] = map[string]any{"replicas": *tc.replicas}
			}
			status, rawPrev, _ := requestResourceAction(t, router, "preview", input)
			if status != http.StatusOK || len(dyn.Actions()) != 1 || dyn.Actions()[0].GetVerb() != "get" {
				t.Fatalf("preview: status=%d body=%s actions=%v", status, rawPrev, dyn.Actions())
			}
			prevEnv, prevChangeAny, err := pkgactions.DecodeActionPreview(rawPrev)
			if err != nil {
				t.Fatalf("DecodeActionPreview: %v\nbody=%s", err, rawPrev)
			}
			prevChange := prevChangeAny.(pkgactions.FieldChange)
			if prevEnv.ActionID != tc.actionID || prevEnv.Target.Group != tc.group || prevEnv.Target.Kind != tc.kind || prevEnv.Target.Namespace != "prod" || prevEnv.Target.Name != "web" || prevEnv.Target.UID != "uid-1" || prevEnv.Target.ResourceVersion != "7" || prevChange.Field != tc.field || prevChange.Before != tc.before {
				t.Fatalf("unexpected preview: env=%+v change=%+v", prevEnv, prevChange)
			}
			if tc.act == "restart" {
				at, ok := prevChange.After.(string)
				if !ok {
					t.Fatalf("expected string restart marker, got %T", prevChange.After)
				}
				if _, err := time.Parse(time.RFC3339Nano, at); err != nil {
					t.Fatal(at)
				}
				// Preview must supply the exact server-chosen restartAt in parameters.
				if len(prevEnv.Parameters) == 0 {
					t.Fatalf("restart preview omitted parameters")
				}
			} else if prevChange.After != tc.after {
				t.Fatalf("change.after = %#v, want %#v", prevChange.After, tc.after)
			}

			// Forward preview's exact parameters unchanged into execute.
			execBody := map[string]any{
				"actionId": tc.actionID,
				"target":   map[string]any{"namespace": "prod", "name": "web"},
				"review": map[string]any{
					"uid":   prevEnv.Target.UID,
					"token": prevEnv.PreviewToken,
				},
			}
			if len(prevEnv.Parameters) > 0 {
				execBody["parameters"] = json.RawMessage(prevEnv.Parameters)
			}
			status, rawExec, _ := requestResourceAction(t, router, "execute", execBody)
			if status != http.StatusOK || writes(dyn) != 1 {
				t.Fatalf("execute: status=%d body=%s actions=%v", status, rawExec, dyn.Actions())
			}
			execEnv, execResAny, err := pkgactions.DecodeActionExecuteResult(rawExec)
			if err != nil {
				t.Fatalf("DecodeActionExecuteResult: %v\nbody=%s", err, rawExec)
			}
			execRes := execResAny.(pkgactions.FieldChangeResult)
			if execEnv.Outcome != pkgactions.OutcomeStored || execEnv.Target.ResourceVersion != "7" || execRes.Field != prevChange.Field || execRes.Before != prevChange.Before || execRes.After != prevChange.After || execRes.ResourceVersion == "" {
				t.Fatalf("unexpected execute receipt: env=%+v res=%+v", execEnv, execRes)
			}
			var patch map[string]any
			last := dyn.Actions()[len(dyn.Actions())-1].(clienttesting.PatchAction)
			if err := json.Unmarshal(last.GetPatch(), &patch); err != nil {
				t.Fatal(err)
			}
			meta := patch["metadata"].(map[string]any)
			if meta["uid"] != "uid-1" || meta["resourceVersion"] != "7" {
				t.Fatal(patch)
			}
		})
	}
}

func TestWorkloadActionStrictRequest(t *testing.T) {
	router, dyn := reviewedRestartRouter(t, reviewedDeployment())
	token := strings.Repeat("ab", 32)
	validAt := time.Now().UTC().Format(time.RFC3339Nano)
	target := `"target":{"namespace":"prod","name":"web"}`
	for _, body := range []string{
		`{}`,
		`null`,
		`{"actionId":"apps/Deployment/scale"}`,
		`{"actionId":"apps/Deployment/scale","target":null}`,
		`{"actionId":"apps/Deployment/scale","target":{"name":"web"}}`,
		`{"actionId":"apps/Deployment/scale","target":{"namespace":"","name":"web"}}`,
		`{"actionId":"apps/Deployment/scale","target":{"namespace":"prod","name":"web","extra":1}}`,
		`{"actionId":"Deployment/scale",` + target + `,"parameters":{"replicas":5}}`,
		`{"actionId":"apps/deployment/scale",` + target + `,"parameters":{"replicas":5}}`,
		`{"actionId":"apps/Deployment/SCALE",` + target + `,"parameters":{"replicas":5}}`,
		`{"actionId":"apps/Deployment/delete",` + target + `}`,
		`{"actionId":"core/Node/cordon","target":{"name":"node-1"}}`,
		`{"actionId":"apps/Deployment/scale",` + target + `}`,
		`{"actionId":"apps/Deployment/scale",` + target + `,"replicas":5}`,
		`{"actionId":"apps/Deployment/scale",` + target + `,"parameters":null}`,
		`{"actionId":"apps/Deployment/scale",` + target + `,"parameters":[]}`,
		`{"actionId":"apps/Deployment/scale",` + target + `,"parameters":{}}`,
		`{"actionId":"apps/Deployment/scale",` + target + `,"parameters":{"replicas":null}}`,
		`{"actionId":"apps/Deployment/scale",` + target + `,"parameters":{"replicas":-1}}`,
		`{"actionId":"apps/Deployment/scale",` + target + `,"parameters":{"replicas":10001}}`,
		`{"actionId":"apps/Deployment/scale",` + target + `,"parameters":{"replicas":"3"}}`,
		`{"actionId":"apps/Deployment/scale",` + target + `,"parameters":{"replicas":1,"replicas":2}}`,
		`{"actionId":"apps/Deployment/scale",` + target + `,"parameters":{"replicas":1,"extra":true}}`,
		`{"actionId":"apps/Deployment/scale",` + target + `,"parameters":{"Replicas":1}}`,
		`{"actionId":"apps/Deployment/scale",` + target + `,"parameters":{"restartAt":"` + validAt + `"}}`,
		`{"actionId":"apps/Deployment/scale",` + target + `,"parameters":{"replicas":1},"parameters":{"replicas":2}}`,
		`{"actionId":"apps/Deployment/pause",` + target + `,"review":{"uid":"x","token":"` + token + `"}}`,
		`{"actionId":"apps/Deployment/pause",` + target + `,"uid":"x"}`,
		`{"actionId":"apps/Deployment/pause",` + target + `,"parameters":{}}`,
		`{"actionId":"apps/Deployment/pause",` + target + `,"parameters":null}`,
		`{"actionId":"apps/Deployment/pause",` + target + `,"parameters":{"replicas":1}}`,
		`{"actionId":"apps/Deployment/pause",` + target + `}{}`,
		`{"actionId":"apps/Deployment/restart",` + target + `,"parameters":{}}`,
		`{"actionId":"apps/Deployment/restart",` + target + `,"parameters":null}`,
		`{"actionId":"apps/Deployment/restart",` + target + `,"parameters":{"restartAt":"` + validAt + `"}}`,
	} {
		if status, _, out := requestResourceAction(t, router, "preview", body); status != http.StatusBadRequest {
			t.Errorf("preview %s: %d %v", body, status, out)
		}
	}
	if status, _, out := requestResourceAction(t, router, "preview", strings.Repeat(" ", 3000)); status != http.StatusRequestEntityTooLarge {
		t.Errorf("oversize: %d %v", status, out)
	}
	validReview := `"review":{"uid":"uid-1","token":"` + token + `"}`
	for _, body := range []string{
		`{"actionId":"apps/Deployment/pause",` + target + `}`,
		`{"actionId":"apps/Deployment/pause",` + target + `,"parameters":{},` + validReview + `}`,
		`{"actionId":"apps/Deployment/pause",` + target + `,"parameters":null,` + validReview + `}`,
		`{"actionId":"apps/Deployment/scale",` + target + `,"replicas":2,` + validReview + `}`,
		`{"actionId":"apps/Deployment/scale",` + target + `,"parameters":null,` + validReview + `}`,
		`{"actionId":"apps/Deployment/restart",` + target + `,` + validReview + `}`,
		`{"actionId":"apps/Deployment/restart",` + target + `,"parameters":null,` + validReview + `}`,
		`{"actionId":"apps/Deployment/restart",` + target + `,"parameters":{},` + validReview + `}`,
		`{"actionId":"apps/Deployment/restart",` + target + `,"parameters":{"restartAt":null},` + validReview + `}`,
		`{"actionId":"apps/Deployment/restart",` + target + `,"parameters":{"restartAt":"` + validAt + `","extra":true},` + validReview + `}`,
		`{"actionId":"apps/Deployment/restart",` + target + `,"parameters":{"restartAt":"` + validAt + `","restartAt":"` + validAt + `"},` + validReview + `}`,
		`{"actionId":"apps/Deployment/restart",` + target + `,"parameters":{"replicas":2},` + validReview + `}`,
		`{"actionId":"apps/Deployment/pause",` + target + `,"review":{"uid":"uid-1","token":"` + token + `","resourceVersion":""}}`,
		`{"actionId":"apps/Deployment/pause",` + target + `,"review":{"uid":"uid-1","token":"` + token + `","resourceVersion":null}}`,
	} {
		if status, _, out := requestResourceAction(t, router, "execute", body); status != http.StatusBadRequest {
			t.Errorf("execute %s: %d %v", body, status, out)
		}
	}
	if len(dyn.Actions()) != 0 {
		t.Fatal(dyn.Actions())
	}
}

func TestWorkloadActionReviewDrift(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*unstructured.Unstructured, map[string]any)
		want   int
	}{
		{"status churn", func(o *unstructured.Unstructured, _ map[string]any) {
			o.Object["status"] = map[string]any{"readyReplicas": int64(1)}
			o.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: "deployment-controller", Subresource: "status"}})
		}, 200},
		{"intervening generation", func(o *unstructured.Unstructured, _ map[string]any) { o.SetGeneration(o.GetGeneration() + 1) }, 409},
		{"replaced", func(o *unstructured.Unstructured, _ map[string]any) { o.SetUID("replacement") }, 409},
		{"replicas changed", func(o *unstructured.Unstructured, _ map[string]any) {
			o.Object["spec"].(map[string]any)["replicas"] = int64(8)
		}, 409},
		{"new owner", func(o *unstructured.Unstructured, _ map[string]any) {
			o.SetOwnerReferences([]metav1.OwnerReference{{Name: "controller", UID: "owner-2"}})
		}, 409},
		{"arguments changed", func(_ *unstructured.Unstructured, q map[string]any) { q["parameters"] = map[string]any{"replicas": 4} }, 409},
		{"uid changed", func(_ *unstructured.Unstructured, q map[string]any) {
			q["review"].(map[string]any)["uid"] = "different"
		}, 409},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj := reviewedDeployment()
			router, dyn := reviewedRestartRouter(t, obj)
			body := map[string]any{
				"actionId":   pkgactions.ActionDeploymentScale,
				"target":     map[string]any{"namespace": "prod", "name": "web"},
				"parameters": map[string]any{"replicas": 2},
			}
			status, rawPrev, _ := requestResourceAction(t, router, "preview", body)
			if status != http.StatusOK {
				t.Fatalf("preview: %d %s", status, rawPrev)
			}
			prevEnv, _, err := pkgactions.DecodeActionPreview(rawPrev)
			if err != nil {
				t.Fatal(err)
			}
			body["review"] = map[string]any{
				"uid":   prevEnv.Target.UID,
				"token": prevEnv.PreviewToken,
			}
			obj.SetResourceVersion("8")
			tc.mutate(obj, body)
			if err := dyn.Tracker().Update(deploymentsGVR, obj, "prod"); err != nil {
				t.Fatal(err)
			}
			status, _, out := requestResourceAction(t, router, "execute", body)
			if status != tc.want {
				t.Fatal(status, out)
			}
			if tc.want == http.StatusConflict {
				if out["error_code"] != pkgactions.ErrCodeWorkloadChanged || writes(dyn) != 0 {
					t.Fatal(out, dyn.Actions())
				}
			} else {
				last := dyn.Actions()[len(dyn.Actions())-1].(clienttesting.PatchAction)
				if !strings.Contains(string(last.GetPatch()), `"resourceVersion":"8"`) {
					t.Fatal(string(last.GetPatch()))
				}
			}
		})
	}
}

func TestWorkloadActionStoreResult(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		code   string
		reply  func(*unstructured.Unstructured) (runtime.Object, error)
	}{
		{"RBAC denial", 403, "", func(*unstructured.Unstructured) (runtime.Object, error) {
			return nil, apierrors.NewForbidden(deploymentsGVR.GroupResource(), "web", nil)
		}},
		{"atomic conflict", 409, pkgactions.ErrCodeWorkloadChanged, func(*unstructured.Unstructured) (runtime.Object, error) {
			return nil, apierrors.NewConflict(deploymentsGVR.GroupResource(), "web", nil)
		}},
		{"recreated during write", 409, pkgactions.ErrCodeWorkloadChanged, func(*unstructured.Unstructured) (runtime.Object, error) {
			return nil, apierrors.NewInvalid(schema.GroupKind{Group: "apps", Kind: "Deployment"}, "web", field.ErrorList{field.Invalid(field.NewPath("metadata", "uid"), "uid-1", "field is immutable")})
		}},
		{"admission removed true", 409, "workload_action_not_stored", func(obj *unstructured.Unstructured) (runtime.Object, error) { return obj, nil }},
		{"API server error", 502, "workload_action_unconfirmed", func(*unstructured.Unstructured) (runtime.Object, error) {
			return nil, apierrors.NewInternalError(errors.New("upstream connection closed"))
		}},
		{"timeout", 504, "workload_action_unconfirmed", func(*unstructured.Unstructured) (runtime.Object, error) {
			return nil, apierrors.NewTimeoutError("request expired", 0)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj := reviewedDeployment()
			router, dyn := reviewedRestartRouter(t, obj)
			status, rawPrev, _ := requestResourceAction(t, router, "preview", map[string]any{
				"actionId": pkgactions.ActionDeploymentPause,
				"target":   map[string]any{"namespace": "prod", "name": "web"},
			})
			if status != http.StatusOK {
				t.Fatalf("preview: %d %s", status, rawPrev)
			}
			prevEnv, _, err := pkgactions.DecodeActionPreview(rawPrev)
			if err != nil {
				t.Fatal(err)
			}
			dyn.PrependReactor("patch", "deployments", func(clienttesting.Action) (bool, runtime.Object, error) { v, err := tc.reply(obj); return true, v, err })
			status, _, out := requestResourceAction(t, router, "execute", map[string]any{
				"actionId": pkgactions.ActionDeploymentPause,
				"target":   map[string]any{"namespace": "prod", "name": "web"},
				"review":   map[string]any{"uid": prevEnv.Target.UID, "token": prevEnv.PreviewToken},
			})
			if status != tc.status || (tc.code != "" && out["error_code"] != tc.code) || writes(dyn) != 1 {
				t.Fatal(status, out, dyn.Actions())
			}
		})
	}
}

func TestWorkloadActionCallerIdentity(t *testing.T) {
	obj := reviewedDeployment()
	_, dyn := reviewedRestartRouter(t, obj)
	router := chi.NewRouter()
	(&Server{listenAddress: "0.0.0.0", authConfig: auth.Config{Mode: "proxy", Secret: "test-secret"}}).setupAppRoutes(router)
	var calls []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/apis/apps/v1/namespaces/prod/deployments/web" {
			t.Errorf("unexpected Kubernetes path: %s", r.URL.Path)
		}
		calls = append(calls, r.Method+" "+r.Header.Get("Impersonate-User"))
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPatch {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			if !strings.Contains(string(body), `"uid":"uid-1"`) {
				t.Error(string(body))
			}
			if r.Header.Get("Impersonate-User") != "reviewer" {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}, Status: "Failure", Code: 403, Reason: "Forbidden", Message: "reviewer has no write permission"})
				return
			}
			obj.Object["spec"].(map[string]any)["paused"] = true
		}
		_ = json.NewEncoder(w).Encode(obj)
	}))
	t.Cleanup(api.Close)
	if _, err := k8s.InstallTestServingConnection("workload-review", &rest.Config{Host: api.URL}, dyn, appsDiscovery()); err != nil {
		t.Fatal(err)
	}
	as := func(user string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Header.Set("X-Forwarded-User", user)
			r.Header.Set("X-Forwarded-Groups", "operators")
			router.ServeHTTP(w, r)
		})
	}
	for _, background := range []string{"radar:ai:org", "radar:system:alerts:org"} {
		code, _, out := requestResourceAction(t, as(background), "preview", map[string]any{
			"actionId":            pkgactions.ActionDeploymentPause,
			"target":              map[string]any{"namespace": "prod", "name": "web"},
			"requireUserIdentity": true,
		})
		if code != http.StatusForbidden || out["error_code"] != "workload_action_user_required" || len(calls) != 0 {
			t.Fatal(code, out, calls)
		}
	}
	status, rawPrev, _ := requestResourceAction(t, as("proposer"), "preview", map[string]any{
		"actionId":            pkgactions.ActionDeploymentPause,
		"target":              map[string]any{"namespace": "prod", "name": "web"},
		"requireUserIdentity": true,
	})
	if status != http.StatusOK {
		t.Fatalf("preview: %d %s", status, rawPrev)
	}
	prevEnv, _, err := pkgactions.DecodeActionPreview(rawPrev)
	if err != nil {
		t.Fatal(err)
	}
	body := map[string]any{
		"actionId":            pkgactions.ActionDeploymentPause,
		"target":              map[string]any{"namespace": "prod", "name": "web"},
		"review":              map[string]any{"uid": prevEnv.Target.UID, "token": prevEnv.PreviewToken},
		"requireUserIdentity": true,
	}
	if code, _, out := requestResourceAction(t, as("proposer"), "execute", body); code != http.StatusForbidden {
		t.Fatalf("%d %v", code, out)
	}
	if code, _, out := requestResourceAction(t, as("reviewer"), "execute", body); code != http.StatusOK {
		t.Fatalf("%d %v", code, out)
	}
	if got := strings.Join(calls, ","); got != "GET proposer,GET proposer,PATCH proposer,GET reviewer,PATCH reviewer" || len(dyn.Actions()) != 0 {
		t.Fatalf("caller calls %v, shared-client calls %v", calls, dyn.Actions())
	}
}

func TestWorkloadActionGuards(t *testing.T) {
	for _, tc := range []struct {
		actionID     pkgactions.ActionID
		kind, reason string
		mutate       func(*unstructured.Unstructured)
	}{
		{pkgactions.ActionDeploymentResume, "Deployment", "workload_action_unchanged", func(*unstructured.Unstructured) {}},
		{pkgactions.ActionDeploymentRestart, "Deployment", pkgactions.ErrCodeWorkloadPaused, func(o *unstructured.Unstructured) { o.Object["spec"].(map[string]any)["paused"] = true }},
		{pkgactions.ActionDaemonSetRestart, "DaemonSet", resourceactions.ErrCodeRestartNotApplicable, func(o *unstructured.Unstructured) {
			o.Object["spec"].(map[string]any)["updateStrategy"] = map[string]any{"type": "OnDelete"}
		}},
		{pkgactions.ActionStatefulSetRestart, "StatefulSet", resourceactions.ErrCodeRestartNotApplicable, func(o *unstructured.Unstructured) {
			o.Object["spec"].(map[string]any)["updateStrategy"] = map[string]any{"rollingUpdate": map[string]any{"partition": int64(1)}}
		}},
		{pkgactions.ActionRolloutRestart, "Rollout", "workload_action_unchanged", func(o *unstructured.Unstructured) {
			o.SetAPIVersion("argoproj.io/v1alpha1")
			o.Object["spec"].(map[string]any)["restartAt"] = time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
		}},
		{pkgactions.ActionDeploymentPause, "Deployment", pkgactions.ErrCodeWorkloadTerminating, func(o *unstructured.Unstructured) { now := metav1.Now(); o.SetDeletionTimestamp(&now) }},
	} {
		t.Run(string(tc.actionID)+"/"+tc.reason, func(t *testing.T) {
			obj := reviewedDeployment()
			obj.SetKind(tc.kind)
			tc.mutate(obj)
			router, dyn := reviewedRestartRouter(t, obj)
			code, _, out := requestResourceAction(t, router, "preview", map[string]any{
				"actionId": tc.actionID,
				"target":   map[string]any{"namespace": "prod", "name": "web"},
			})
			if code != http.StatusConflict || out["error_code"] != tc.reason || writes(dyn) != 0 {
				t.Fatal(code, out, dyn.Actions())
			}
		})
	}
}

func TestWorkloadActionStrictVersion(t *testing.T) {
	obj := reviewedDeployment()
	router, dyn := reviewedRestartRouter(t, obj)
	code, rawPrev, _ := requestResourceAction(t, router, "preview", map[string]any{
		"actionId": pkgactions.ActionDeploymentPause,
		"target":   map[string]any{"namespace": "prod", "name": "web"},
	})
	if code != http.StatusOK {
		t.Fatalf("preview: %d %s", code, rawPrev)
	}
	prevEnv, _, err := pkgactions.DecodeActionPreview(rawPrev)
	if err != nil {
		t.Fatal(err)
	}
	input := map[string]any{
		"actionId": pkgactions.ActionDeploymentPause,
		"target":   map[string]any{"namespace": "prod", "name": "web"},
		"review": map[string]any{
			"uid":             prevEnv.Target.UID,
			"token":           prevEnv.PreviewToken,
			"resourceVersion": prevEnv.Target.ResourceVersion,
		},
	}
	code, _, out := requestResourceAction(t, router, "execute", input)
	if code != http.StatusOK || writes(dyn) != 1 {
		t.Fatal(code, out)
	}
	obj.SetResourceVersion("9")
	obj.Object["status"] = map[string]any{"readyReplicas": int64(2)}
	if err := dyn.Tracker().Update(deploymentsGVR, obj, "prod"); err != nil {
		t.Fatal(err)
	}
	code, _, out = requestResourceAction(t, router, "execute", input)
	if code != http.StatusConflict || out["error_code"] != pkgactions.ErrCodeWorkloadChanged || writes(dyn) != 1 {
		t.Fatal(code, out, dyn.Actions())
	}
	for _, bad := range []any{"", nil, 42} {
		input["review"].(map[string]any)["resourceVersion"] = bad
		code, _, out = requestResourceAction(t, router, "execute", input)
		if code != http.StatusBadRequest || writes(dyn) != 1 {
			t.Fatal(code, out, dyn.Actions())
		}
	}
}

func TestWorkloadActionRestartAlreadyStored(t *testing.T) {
	obj := reviewedDeployment()
	router, dyn := reviewedRestartRouter(t, obj)
	code, rawPrev, _ := requestResourceAction(t, router, "preview", map[string]any{
		"actionId": pkgactions.ActionDeploymentRestart,
		"target":   map[string]any{"namespace": "prod", "name": "web"},
	})
	if code != http.StatusOK {
		t.Fatalf("preview: %d %s", code, rawPrev)
	}
	prevEnv, _, err := pkgactions.DecodeActionPreview(rawPrev)
	if err != nil {
		t.Fatal(err)
	}
	body := map[string]any{
		"actionId":   pkgactions.ActionDeploymentRestart,
		"target":     map[string]any{"namespace": "prod", "name": "web"},
		"parameters": json.RawMessage(prevEnv.Parameters),
		"review": map[string]any{
			"uid":             prevEnv.Target.UID,
			"token":           prevEnv.PreviewToken,
			"resourceVersion": prevEnv.Target.ResourceVersion,
		},
	}
	code, _, receipt := requestResourceAction(t, router, "execute", body)
	if code != http.StatusOK {
		t.Fatal(code, receipt)
	}
	code, _, out := requestResourceAction(t, router, "execute", body)
	if code != http.StatusConflict || out["error_code"] != "workload_action_unchanged" || writes(dyn) != 1 {
		t.Fatal(code, out, dyn.Actions())
	}
}

func TestWorkloadActionRestartClockSkew(t *testing.T) {
	now := time.Now().UTC()
	reg := resourceactions.Default()
	validCall := resourceactions.ActionCall{
		Stage: pkgactions.StageExecute,
		Now:   now,
		Request: pkgactions.ActionRequest{
			ActionID:   pkgactions.ActionDeploymentRestart,
			Target:     &pkgactions.TargetRef{Namespace: "prod", Name: "web"},
			Parameters: json.RawMessage(`{"restartAt":"` + now.Add(time.Second).Format(time.RFC3339Nano) + `"}`),
			Review:     &pkgactions.ActionReview{UID: "uid-1", Token: strings.Repeat("ab", 32)},
		},
	}
	if _, _, err := reg.ResolveAction(validCall); err != nil {
		t.Fatal(err)
	}
	validCall.Request.Parameters = json.RawMessage(`{"restartAt":"` + now.Add(time.Hour).Format(time.RFC3339Nano) + `"}`)
	if _, _, err := reg.ResolveAction(validCall); err == nil {
		t.Fatal("accepted a scheduled restart")
	}
}

func TestWorkloadActionRequiresActualUser(t *testing.T) {
	router, dyn := reviewedRestartRouter(t, reviewedDeployment())
	headerOnly := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("X-Forwarded-User", "alice")
		router.ServeHTTP(w, r)
	})
	for _, stage := range []string{"access", "preview", "execute"} {
		body := map[string]any{
			"actionId":            pkgactions.ActionDeploymentPause,
			"target":              map[string]any{"namespace": "prod", "name": "web"},
			"requireUserIdentity": true,
		}
		if stage == "execute" {
			body["review"] = map[string]any{"uid": "uid-1", "token": strings.Repeat("ab", 32)}
		}
		code, _, out := requestResourceAction(t, headerOnly, stage, body)
		if code != http.StatusForbidden || out["error_code"] != "workload_action_user_required" || len(dyn.Actions()) != 0 {
			t.Fatalf("%s: status=%d out=%v actions=%v", stage, code, out, dyn.Actions())
		}
	}
}

func TestWorkloadActionStoredGeneration(t *testing.T) {
	for _, storedGeneration := range []int64{2, 3} {
		obj := reviewedDeployment()
		obj.SetGeneration(2)
		router, dyn := reviewedRestartRouter(t, obj)
		code, rawPrev, _ := requestResourceAction(t, router, "preview", map[string]any{
			"actionId": pkgactions.ActionDeploymentPause,
			"target":   map[string]any{"namespace": "prod", "name": "web"},
		})
		if code != http.StatusOK {
			t.Fatalf("preview: %d %s", code, rawPrev)
		}
		prevEnv, _, err := pkgactions.DecodeActionPreview(rawPrev)
		if err != nil || prevEnv.Target.Generation != 2 {
			t.Fatalf("preview env=%+v err=%v", prevEnv, err)
		}
		dyn.PrependReactor("patch", "deployments", func(clienttesting.Action) (bool, runtime.Object, error) {
			stored := obj.DeepCopy()
			stored.SetGeneration(storedGeneration)
			stored.SetResourceVersion("8")
			_ = unstructured.SetNestedField(stored.Object, true, "spec", "paused")
			return true, stored, nil
		})
		code, rawExec, out := requestResourceAction(t, router, "execute", map[string]any{
			"actionId": pkgactions.ActionDeploymentPause,
			"target":   map[string]any{"namespace": "prod", "name": "web"},
			"review": map[string]any{
				"uid":             prevEnv.Target.UID,
				"token":           prevEnv.PreviewToken,
				"resourceVersion": prevEnv.Target.ResourceVersion,
			},
		})
		if storedGeneration == 2 {
			if code != http.StatusBadGateway || out["error_code"] != "workload_action_unconfirmed" {
				t.Fatal(code, out)
			}
		} else {
			if code != http.StatusOK {
				t.Fatalf("execute: %d %s", code, rawExec)
			}
			execEnv, execResAny, err := pkgactions.DecodeActionExecuteResult(rawExec)
			if err != nil {
				t.Fatalf("DecodeActionExecuteResult: %v", err)
			}
			execRes := execResAny.(pkgactions.FieldChangeResult)
			// Pre-write observed target retains RV=7/gen=2; post-write receipt lives in result.
			if execEnv.Target.ResourceVersion != "7" || execEnv.Target.Generation != 2 || execRes.ResourceVersion != "8" || execRes.Generation != 3 {
				t.Fatalf("target=%+v result=%+v", execEnv.Target, execRes)
			}
		}
	}
}
