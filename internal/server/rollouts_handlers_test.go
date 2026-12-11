package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/rollouts"
)

// A sentinel falling through to 500 reads as "Radar broke" when the real answer
// is "that revision is already live".
func TestWriteRolloutErrorStatusMapping(t *testing.T) {
	rolloutGR := schema.GroupResource{Group: "argoproj.io", Resource: "rollouts"}

	tests := []struct {
		name string
		err  error
		want int
	}{
		{"revision not found", fmt.Errorf("wrapped: %w", rollouts.ErrRevisionNotFound), http.StatusNotFound},
		{"apierror not found", apierrors.NewNotFound(rolloutGR, "web"), http.StatusNotFound},
		{"forbidden", apierrors.NewForbidden(rolloutGR, "web", errors.New("nope")), http.StatusForbidden},
		{"terminating", fmt.Errorf("wrapped: %w", rollouts.ErrResourceTerminating), http.StatusConflict},
		{"template unchanged", fmt.Errorf("wrapped: %w", rollouts.ErrTemplateUnchanged), http.StatusConflict},
		{"already at last step", fmt.Errorf("wrapped: %w", rollouts.ErrAlreadyAtLastStep), http.StatusConflict},
		{"no steps", fmt.Errorf("wrapped: %w", rollouts.ErrNoSteps), http.StatusBadRequest},
		{"unsupported workloadRef", fmt.Errorf("wrapped: %w", rollouts.ErrWorkloadRefUnsupported), http.StatusBadRequest},
		{"deadline exceeded", fmt.Errorf("wrapped: %w", context.DeadlineExceeded), http.StatusGatewayTimeout},
		{"controller not caught up", fmt.Errorf("wrapped: %w", rollouts.ErrControllerNotCaughtUp), http.StatusServiceUnavailable},
		{"unknown", errors.New("boom"), http.StatusInternalServerError},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			(&Server{}).writeRolloutError(w, tc.err, "abort", "prod", "web")

			if w.Code != tc.want {
				t.Errorf("status = %d, want %d", w.Code, tc.want)
			}
			var body map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatalf("response not JSON: %v (%s)", err, w.Body.String())
			}
			if body["error"] == nil || body["error"] == "" {
				t.Errorf("response has no error message: %s", w.Body.String())
			}
		})
	}
}

func seedRolloutDynamicCache(t *testing.T, objs ...runtime.Object) *dynamicfake.FakeDynamicClient {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{rollouts.GVR: "RolloutList"},
		objs...,
	)
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
		{Group: "argoproj.io", Version: "v1alpha1", Kind: "Rollout", Name: "rollouts", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch", "patch"}},
	}); err != nil {
		t.Fatalf("seed rollout: %v", err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	return dyn
}

// {action} is a route wildcard, so lookup gates reachability — verify
// excluded/case-mismatched verbs are rejected without touching Kubernetes
// and a valid verb dispatches through handleRolloutOperation.
func TestRolloutOperationsAllowlist(t *testing.T) {
	previousStatus := k8s.GetConnectionStatus()
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
	t.Cleanup(func() { k8s.PublishTestConnectionStatus(previousStatus) })

	dyn := seedRolloutDynamicCache(t, &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Rollout",
		"metadata":   map[string]any{"name": "web", "namespace": "prod"},
	}})

	s := &Server{}
	router := chi.NewRouter()
	router.Post("/api/rollouts/{namespace}/{name}/{action}", s.handleRolloutOperation)

	for _, excluded := range []string{"rollback", "ABORT"} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/rollouts/prod/web/"+excluded, nil))
		if w.Code != http.StatusBadRequest {
			t.Errorf("POST /api/rollouts/prod/web/%s status = %d, want 400 (body %s)", excluded, w.Code, w.Body.String())
		}
	}
	if len(dyn.Actions()) != 0 {
		t.Fatalf("excluded actions reached Kubernetes: %v", dyn.Actions())
	}

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/rollouts/prod/web/abort", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/rollouts/prod/web/abort status = %d, want 200 (body %s)", w.Code, w.Body.String())
	}
	var res rollouts.OperationResult
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if res.Operation != "abort" {
		t.Errorf("operation = %q, want abort", res.Operation)
	}
}

// Without rollouts in this map the shared /workloads route 400s before k8score
// is consulted.
func TestRollbackableWorkloadKindsIncludesRollouts(t *testing.T) {
	for _, kind := range []string{"deployments", "statefulsets", "daemonsets", "rollouts"} {
		if !k8score.SupportsWorkloadRollback(kind) {
			t.Errorf("rollbackableWorkloadKinds[%q] = false, want true", kind)
		}
	}
	if k8score.SupportsWorkloadRollback("replicasets") {
		t.Error("replicasets should not be rollbackable")
	}
}

// Restart shares the generic /workloads route, so a terminating Rollout there has
// to read 409 like rollback does rather than 500.
func TestRestartTerminatingRolloutReturns409(t *testing.T) {
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{rollouts.GVR: "RolloutList"},
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "Rollout",
			"metadata": map[string]any{
				"name":              "web",
				"namespace":         "prod",
				"deletionTimestamp": "2026-01-01T00:00:00Z",
				"finalizers":        []any{"argoproj.io/finalizer"},
			},
		}},
	)
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
		{Group: "argoproj.io", Version: "v1alpha1", Kind: "Rollout", Name: "rollouts", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch", "patch"}},
	}); err != nil {
		t.Fatalf("seed rollout: %v", err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)

	s := &Server{}
	router := chi.NewRouter()
	router.Post("/api/workloads/{kind}/{namespace}/{name}/restart", s.handleRestartWorkload)

	for _, kind := range []string{"rollouts", "rollout"} {
		t.Run(kind, func(t *testing.T) {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodPost,
				"/api/workloads/"+kind+"/prod/web/restart", nil))

			if w.Code != http.StatusConflict {
				t.Fatalf("status = %d, want %d (body %s)", w.Code, http.StatusConflict, w.Body.String())
			}
		})
	}
}

// Gating Rollback on `patch rollouts` shows the button to operators who cannot
// write the referenced workload, and hides it from those who can.
func TestRollbackAuthTargetFollowsTheObjectUndoPatches(t *testing.T) {
	ref := func(kind string) *unstructured.Unstructured {
		apiVersion := "apps/v1"
		if kind == "PodTemplate" {
			apiVersion = "v1"
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"spec": map[string]any{
				"workloadRef": map[string]any{"apiVersion": apiVersion, "kind": kind, "name": "target"},
			},
		}}
	}

	tests := []struct {
		name         string
		ro           *unstructured.Unstructured
		wantGroup    string
		wantResource string
		wantOK       bool
	}{
		{"inline template authorizes the Rollout", &unstructured.Unstructured{Object: map[string]any{
			"spec": map[string]any{"template": map[string]any{}},
		}}, "argoproj.io", "rollouts", true},
		{"Deployment ref", ref("Deployment"), "apps", "deployments", true},
		{"ReplicaSet ref", ref("ReplicaSet"), "apps", "replicasets", true},
		{"PodTemplate ref is core group", ref("PodTemplate"), "", "podtemplates", true},
		{"unsupported ref denies rather than falling back", ref("StatefulSet"), "", "", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			group, resource, ok := rollbackAuthTarget(tc.ro)
			if group != tc.wantGroup || resource != tc.wantResource || ok != tc.wantOK {
				t.Errorf("rollbackAuthTarget() = (%q, %q, %v), want (%q, %q, %v)",
					group, resource, ok, tc.wantGroup, tc.wantResource, tc.wantOK)
			}
		})
	}
}

// Promoting a workloadRef Rollout reads the referenced workload, so the capability has
// to depend on that read — otherwise the button is offered and then denied.
func TestCanReadWorkloadRefSourceCoversTheTemplateSource(t *testing.T) {
	ref := func(kind string) *unstructured.Unstructured {
		apiVersion := "apps/v1"
		if kind == "PodTemplate" {
			apiVersion = "v1"
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"spec": map[string]any{
				"workloadRef": map[string]any{"apiVersion": apiVersion, "kind": kind, "name": "target"},
			},
		}}
	}
	inline := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{"template": map[string]any{}},
	}}
	// A ref that cannot be resolved has no readable template source to gate on, so the
	// capability is left alone and the operation reports the problem itself.
	unresolvable := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{
			"workloadRef": map[string]any{"kind": "Deployment", "name": "target"},
		},
	}}

	tests := []struct {
		name string
		ro   *unstructured.Unstructured
		want bool
	}{
		{"inline template needs no extra read", inline, true},
		{"Deployment ref is readable without a permission cache", ref("Deployment"), true},
		{"unsupported ref is not gated on a read it never makes", ref("StatefulSet"), true},
		{"unresolvable ref is not gated on a read it never makes", unresolvable, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			if got := (&Server{}).canReadWorkloadRefSource(req, tc.ro, "prod"); got != tc.want {
				t.Errorf("canReadWorkloadRefSource() = %v, want %v", got, tc.want)
			}
		})
	}
}

// The whole point of the helper is the denied case: without it the UI offers Promote
// full and the operation then fails on a read the caller was never allowed to make.
func TestCanReadWorkloadRefSourceFollowsTheDeniedRead(t *testing.T) {
	workloadRef := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{
			"workloadRef": map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": "target"},
		},
	}}

	for _, tc := range []struct {
		name    string
		allowed bool
	}{
		{"denied read hides the action", false},
		{"allowed read keeps it", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := &Server{permCache: auth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)}
			perms := &auth.UserPermissions{AllowedNamespaces: []string{"prod"}}
			perms.SetCanI("get", "apps", "deployments", "prod", tc.allowed)
			srv.seedUserPerms("alice", nil, perms)

			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "alice"}))

			if got := srv.canReadWorkloadRefSource(req, workloadRef, "prod"); got != tc.allowed {
				t.Errorf("canReadWorkloadRefSource() = %v, want %v", got, tc.allowed)
			}
		})
	}
}

// The UI keys its "use Resume rollout" message off the code, so a paused refusal
// must carry it and other refusals must not.
func TestWriteWorkloadRollbackErrorCode(t *testing.T) {
	s := &Server{}
	tests := []struct {
		name     string
		err      error
		wantCode string
	}{
		{"paused", fmt.Errorf("Deployment ns/web: %w", k8score.ErrWorkloadPaused), errCodeWorkloadPaused},
		{"already at the revision", fmt.Errorf("revision 2 of Deployment ns/web: %w", rollouts.ErrTemplateUnchanged), ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			s.writeWorkloadRollbackError(rec, http.StatusConflict, tc.err)
			var body map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode body: %v", err)
			}
			if rec.Code != http.StatusConflict || body["error_code"] != tc.wantCode || body["error"] != tc.err.Error() {
				t.Fatalf("got %d %v, want 409 with error_code %q and the error text", rec.Code, body, tc.wantCode)
			}
		})
	}
}

func TestWorkloadRollbackErrorStatus(t *testing.T) {
	conflict := apierrors.NewConflict(schema.GroupResource{Group: "apps", Resource: "deployments"}, "web", errors.New("the object has been modified"))
	tests := []struct {
		name string
		err  error
		want int
	}{
		{"workload changed mid-rollback", fmt.Errorf("Deployment ns/web changed while rolling back: %w", conflict), http.StatusConflict},
		{"already at the revision", fmt.Errorf("revision 2 of Deployment ns/web: %w", rollouts.ErrTemplateUnchanged), http.StatusConflict},
		{"paused", fmt.Errorf("Deployment ns/web: %w", k8score.ErrWorkloadPaused), http.StatusConflict},
		{"missing revision", errors.New("revision 9 not found"), http.StatusNotFound},
		{"unexpected", errors.New("boom"), http.StatusInternalServerError},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := workloadRollbackErrorStatus(tc.err); got != tc.want {
				t.Errorf("status = %d, want %d", got, tc.want)
			}
		})
	}
}

// A promote confirmed from a graph card names its pause; the UI reads the code
// to say the Rollout moved on and nothing changed.
func TestWriteRolloutErrorPauseChanged(t *testing.T) {
	rolloutGR := schema.GroupResource{Group: "argoproj.io", Resource: "rollouts"}
	for name, err := range map[string]error{
		"pause changed":             fmt.Errorf("wrapped: %w", rollouts.ErrPauseChanged),
		"moved while being written": apierrors.NewConflict(rolloutGR, "web", errors.New("object was modified")),
	} {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			(&Server{}).writeRolloutError(w, err, "promote", "prod", "web")
			var body map[string]any
			_ = json.Unmarshal(w.Body.Bytes(), &body)
			if w.Code != http.StatusConflict || body["error_code"] != "pause_changed" {
				t.Fatalf("status %d, body %s; want 409 pause_changed", w.Code, w.Body.String())
			}
		})
	}
}
