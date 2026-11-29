package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	authv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func setupMountedD4TestServer(t *testing.T, cfg Config, engine *resourceactions.Engine, dyn *dynamicfake.FakeDynamicClient, resources []k8s.APIResource) *Server {
	t.Helper()
	prevStatus := k8s.GetConnectionStatus()
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
	t.Cleanup(func() { k8s.PublishTestConnectionStatus(prevStatus) })

	if dyn == nil {
		dyn = dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	}
	if err := k8s.InitTestDynamicResourceCache(dyn, resources); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)

	cfg.DevMode = true
	s := New(cfg)
	if engine != nil {
		s.actionEngine = engine
	}
	return s
}

func doD4Request(t *testing.T, handler http.Handler, method, path string, body any, user *auth.User) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	switch b := body.(type) {
	case nil:
	case string:
		buf.WriteString(b)
	default:
		if err := json.NewEncoder(&buf).Encode(b); err != nil {
			t.Fatalf("encode request body: %v", err)
		}
	}
	req := httptest.NewRequest(method, "http://127.0.0.1"+path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if user != nil {
		req = req.WithContext(auth.ContextWithUser(req.Context(), user))
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func decodeD4Error(t *testing.T, rec *httptest.ResponseRecorder) pkgactions.ErrorResponse {
	t.Helper()
	var out pkgactions.ErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode error response (status=%d body=%s): %v", rec.Code, rec.Body.String(), err)
	}
	return out
}

func newContractTestEngine(t *testing.T) (*resourceactions.Engine, *struct {
	uid           string
	rv            string
	replicas      int64
	notApplicable bool
	dispatchErr   *resourceactions.Error
	dispatchCount int
	landedID      string
	landedDigest  string
	accepted      bool
}) {
	t.Helper()
	state := &struct {
		uid           string
		rv            string
		replicas      int64
		notApplicable bool
		dispatchErr   *resourceactions.Error
		dispatchCount int
		landedID      string
		landedDigest  string
		accepted      bool
	}{
		uid:      "uid-1",
		rv:       "10",
		replicas: 2,
	}

	eng := resourceactions.NewEngine()
	// Namespaced test action (mirrors scale/restart envelope & observe).
	if err := eng.Register(resourceactions.ActionDefinition{
		Key:              resourceactions.ActionKey{Group: "apps", Kind: "Deployment", Action: "scale"},
		ActionVersion:    1,
		Family:           resourceactions.FamilyScale,
		Scope:            pkgactions.ScopeNamespaced,
		Observe:          true,
		ParametersSchema: pkgactions.ScaleParametersSchema,
		PreviewPermissions: []resourceactions.Permission{
			{Group: "apps", Resource: "deployments", Verb: "get"},
		},
		ExecutePermissions: []resourceactions.Permission{
			{Group: "apps", Resource: "deployments", Verb: "patch"},
		},
		DecodeParams: func(raw json.RawMessage) (any, error) {
			return pkgactions.DecodeScaleParams(raw)
		},
		Prepare: func(_ context.Context, call resourceactions.ActionCall, p any) (*resourceactions.PreparedAction, error) {
			if call.ExpectedUID != "" && state.uid != call.ExpectedUID {
				return nil, resourceactions.ErrTargetReplaced("target replaced")
			}
			if state.notApplicable {
				return nil, resourceactions.ErrActionNotApplicable("target is terminating", nil)
			}
			sp := p.(pkgactions.ScaleParams)
			objRef := pkgactions.ObjectRef{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Namespace:  call.Target.Namespace,
				Name:       call.Target.Name,
				UID:        state.uid,
			}
			return &resourceactions.PreparedAction{
				Target: pkgactions.ResolvedTarget{
					Namespace:  call.Target.Namespace,
					Name:       call.Target.Name,
					UID:        state.uid,
					APIVersion: "apps/v1",
				},
				Summary: "Scale deployment",
				Changes: []pkgactions.Change{{
					Object:     objRef,
					ChangeType: pkgactions.ChangeTypeUpdate,
					Deltas:     []pkgactions.Delta{{Path: "/spec/replicas", Before: state.replicas, After: int64(sp.Replicas)}},
				}},
				Preconditions: []pkgactions.Precondition{{
					Object:          objRef,
					Strategy:        pkgactions.PreconditionResourceVersion,
					UID:             state.uid,
					ResourceVersion: state.rv,
				}},
				DigestInput: pkgactions.DigestInput{
					Version:       1,
					ActionID:      "apps/Deployment/scale",
					ActionVersion: 1,
					Target: pkgactions.DigestTarget{
						Group:      "apps",
						Kind:       "Deployment",
						Namespace:  call.Target.Namespace,
						Name:       call.Target.Name,
						UID:        state.uid,
						APIVersion: "apps/v1",
					},
					Parameters: map[string]any{"replicas": int64(sp.Replicas)},
					Changes: []pkgactions.DigestChange{{
						Object:     pkgactions.DigestObject{APIVersion: "apps/v1", Kind: "Deployment", Namespace: call.Target.Namespace, Name: call.Target.Name, UID: state.uid},
						ChangeType: pkgactions.ChangeTypeUpdate,
						Deltas:     []pkgactions.DigestDelta{{Path: "/spec/replicas", Before: state.replicas, After: int64(sp.Replicas)}},
					}},
				},
				Noop: state.replicas == int64(sp.Replicas),
			}, nil
		},
		Replay: func(_ context.Context, call resourceactions.ActionCall, fp pkgactions.FromPreview, executionID string) (*resourceactions.ExecuteResult, bool, error) {
			if state.landedID == "" || state.landedID != executionID {
				return nil, false, nil
			}
			if state.landedDigest != fp.Digest {
				return nil, false, resourceactions.ErrExecutionConflict("executionId already used for a different attempt")
			}
			return &resourceactions.ExecuteResult{
				HTTPStatus: http.StatusOK,
				Outcome:    pkgactions.OutcomeApplied,
				Effects: []pkgactions.Effect{{
					Object:          fp.Preconditions[0].Object,
					ResourceVersion: state.rv,
					Generation:      2,
				}},
			}, true, nil
		},
		Dispatch: func(_ context.Context, _ resourceactions.ActionCall, prepared *resourceactions.PreparedAction, fp pkgactions.FromPreview, executionID string) (*resourceactions.ExecuteResult, error) {
			state.dispatchCount++
			if state.dispatchErr != nil {
				return nil, state.dispatchErr
			}
			if state.accepted {
				return &resourceactions.ExecuteResult{
					HTTPStatus: http.StatusAccepted,
					Outcome:    pkgactions.OutcomeAccepted,
				}, nil
			}
			state.landedID = executionID
			state.landedDigest = fp.Digest
			state.rv = "11"
			return &resourceactions.ExecuteResult{
				HTTPStatus: http.StatusOK,
				Outcome:    pkgactions.OutcomeApplied,
				Effects: []pkgactions.Effect{{
					Object:          prepared.Preconditions[0].Object,
					ResourceVersion: state.rv,
					Generation:      2,
				}},
			}, nil
		},
		ObserveEvidence: func(_ context.Context, _ resourceactions.ActionCall, fp pkgactions.FromPreview, executionID string) (pkgactions.ObserveDispatch, error) {
			if state.landedID == executionID {
				if state.landedDigest != fp.Digest {
					return pkgactions.ObserveDispatch{}, resourceactions.ErrExecutionConflict("executionId mismatch")
				}
				return pkgactions.ObserveDispatch{State: pkgactions.ObserveStateLanded, Terminal: true}, nil
			}
			return pkgactions.ObserveDispatch{State: pkgactions.ObserveStateUnknown, Terminal: false}, nil
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Cluster-scoped test action to verify namespace rejection on cluster scope.
	if err := eng.Register(resourceactions.ActionDefinition{
		Key:           resourceactions.ActionKey{Group: "", Kind: "Node", Action: "cordon"},
		ActionVersion: 1,
		Family:        resourceactions.FamilyNode,
		Scope:         pkgactions.ScopeCluster,
		Observe:       false,
		PreviewPermissions: []resourceactions.Permission{
			{Group: "", Resource: "nodes", Verb: "get"},
		},
		ExecutePermissions: []resourceactions.Permission{
			{Group: "", Resource: "nodes", Verb: "patch"},
		},
		Prepare: func(_ context.Context, call resourceactions.ActionCall, _ any) (*resourceactions.PreparedAction, error) {
			objRef := pkgactions.ObjectRef{APIVersion: "v1", Kind: "Node", Name: call.Target.Name, UID: "node-uid-1"}
			return &resourceactions.PreparedAction{
				Target:        pkgactions.ResolvedTarget{Name: call.Target.Name, UID: "node-uid-1", APIVersion: "v1"},
				Summary:       "Cordon node",
				Changes:       []pkgactions.Change{{Object: objRef, ChangeType: pkgactions.ChangeTypeUpdate, Deltas: []pkgactions.Delta{{Path: "/spec/unschedulable", Before: false, After: true}}}},
				Preconditions: []pkgactions.Precondition{{Object: objRef, Strategy: pkgactions.PreconditionResourceVersion, UID: "node-uid-1", ResourceVersion: "1"}},
				DigestInput: pkgactions.DigestInput{
					Version:       1,
					ActionID:      "core/Node/cordon",
					ActionVersion: 1,
					Target:        pkgactions.DigestTarget{Group: "", Kind: "Node", Name: call.Target.Name, UID: "node-uid-1", APIVersion: "v1"},
				},
			}, nil
		},
		Dispatch: func(_ context.Context, _ resourceactions.ActionCall, prepared *resourceactions.PreparedAction, _ pkgactions.FromPreview, _ string) (*resourceactions.ExecuteResult, error) {
			return &resourceactions.ExecuteResult{HTTPStatus: http.StatusOK, Outcome: pkgactions.OutcomeApplied, Effects: []pkgactions.Effect{{Object: prepared.Preconditions[0].Object, ResourceVersion: "2"}}}, nil
		},
	}); err != nil {
		t.Fatal(err)
	}

	return eng, state
}

func TestMountedD4CatalogEnvelopeErrorsAndStaleRecovery(t *testing.T) {
	eng, state := newContractTestEngine(t)
	s := setupMountedD4TestServer(t, Config{}, eng, nil, nil)

	// 1. Static catalog.
	rec := doD4Request(t, s.router, http.MethodGet, "/api/resource-actions", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/resource-actions = %d: %s", rec.Code, rec.Body.String())
	}
	var cat pkgactions.CatalogResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &cat); err != nil {
		t.Fatalf("decode catalog: %v", err)
	}
	if cat.ContractVersion != 1 || len(cat.Actions) != 2 {
		t.Fatalf("catalog = %+v", cat)
	}
	if cat.Actions[0].ID != "apps/Deployment/scale" || !cat.Actions[0].Observe || cat.Actions[0].EffectClasses == nil || len(cat.Actions[0].EffectClasses) != 0 {
		t.Fatalf("catalog[0] = %+v", cat.Actions[0])
	}

	// 2. Unknown action -> 404 action_not_found.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/nope/preview", `{"target":{"namespace":"shop","name":"web"}}`, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown action status = %d, want 404", rec.Code)
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeActionNotFound || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchNotDispatched {
		t.Fatalf("unknown action error = %+v", e)
	}

	// 3. Closed schema & target scope validation.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/preview", `{"target":{"namespace":"shop","name":"web"},"parameters":{"replicas":5},"extra":1}`, nil)
	if rec.Code != http.StatusBadRequest || decodeD4Error(t, rec).Code != pkgactions.ErrCodeInvalidRequest {
		t.Fatalf("unknown field: status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/preview", `{"target":{"name":"web"},"parameters":{"replicas":5}}`, nil)
	if rec.Code != http.StatusBadRequest || decodeD4Error(t, rec).Code != pkgactions.ErrCodeInvalidRequest {
		t.Fatalf("missing namespace on namespaced action: status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Node/cordon/preview", `{"target":{"namespace":"default","name":"node-1"}}`, nil)
	if rec.Code != http.StatusBadRequest || decodeD4Error(t, rec).Code != pkgactions.ErrCodeInvalidRequest {
		t.Fatalf("namespace on cluster-scoped action: status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Node/cordon/preview", `{"target":{"name":"node-1"}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid cluster-scoped preview: status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 4. Action version mismatch on preview -> 409 action_version_mismatch (reapprove).
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/preview", `{"target":{"namespace":"shop","name":"web"},"parameters":{"replicas":5},"actionVersion":99}`, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("version mismatch status = %d", rec.Code)
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeActionVersionMismatch || e.Retry != pkgactions.RetryReapprove || e.Dispatch != pkgactions.DispatchNotDispatched {
		t.Fatalf("version mismatch error = %+v", e)
	}

	// 5. Missing fromPreview on execute -> 400 preview_required.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", `{"target":{"namespace":"shop","name":"web"},"parameters":{"replicas":5},"executionId":"exec-1"}`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing fromPreview status = %d", rec.Code)
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodePreviewRequired || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchNotDispatched {
		t.Fatalf("missing fromPreview error = %+v", e)
	}

	// 6. Preview -> RV churn -> preview_stale (refresh_preview_if_unchanged) -> re-preview (same digest!) -> execute succeeds.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/preview", `{"target":{"namespace":"shop","name":"web"},"parameters":{"replicas":5}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview status=%d body=%s", rec.Code, rec.Body.String())
	}
	var preview1 pkgactions.PreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &preview1); err != nil {
		t.Fatal(err)
	}
	if preview1.Facts == nil || preview1.Warnings == nil || preview1.PreviewedAs.User != "local-kubeconfig" {
		t.Fatalf("preview1 envelope = %+v", preview1)
	}

	// Simulate status-only RV churn (replicas unchanged at 2).
	state.rv = "11"
	execReq := pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "shop", Name: "web"},
		Parameters:  json.RawMessage(`{"replicas":5}`),
		ExecutionID: "exec-1",
		FromPreview: &preview1.FromPreview,
	}
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", execReq, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale rv status = %d body=%s", rec.Code, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodePreviewStale || e.Retry != pkgactions.RetryRefreshPreviewIfUnchanged || e.Dispatch != pkgactions.DispatchNotDispatched || e.ExecutionID != "exec-1" {
		t.Fatalf("stale rv error = %+v", e)
	}

	// Re-preview after RV churn produces identical digest.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/preview", `{"target":{"namespace":"shop","name":"web"},"parameters":{"replicas":5}}`, nil)
	var preview2 pkgactions.PreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &preview2); err != nil {
		t.Fatal(err)
	}
	if preview2.FromPreview.Digest != preview1.FromPreview.Digest {
		t.Fatalf("digest changed on RV-only churn: %s != %s", preview2.FromPreview.Digest, preview1.FromPreview.Digest)
	}

	// Material change -> preview_mismatch (reapprove).
	state.replicas = 3
	execReq.FromPreview = &preview2.FromPreview
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", execReq, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("mismatch status = %d", rec.Code)
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodePreviewMismatch || e.Retry != pkgactions.RetryReapprove || e.Dispatch != pkgactions.DispatchNotDispatched {
		t.Fatalf("mismatch error = %+v", e)
	}
	state.replicas = 2

	// Target replaced -> target_replaced (reapprove).
	state.uid = "uid-2"
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", execReq, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("target_replaced status = %d", rec.Code)
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeTargetReplaced || e.Retry != pkgactions.RetryReapprove || e.Dispatch != pkgactions.DispatchNotDispatched {
		t.Fatalf("target_replaced error = %+v", e)
	}
	state.uid = "uid-1"

	// API version unavailable -> 409 api_version_unavailable (reapprove).
	badAPIVer := preview2.FromPreview
	badAPIVer.APIVersion = "apps/v1beta1"
	execReq.FromPreview = &badAPIVer
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", execReq, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("api_version_unavailable status = %d", rec.Code)
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeAPIVersionUnavailable || e.Retry != pkgactions.RetryReapprove || e.Dispatch != pkgactions.DispatchNotDispatched {
		t.Fatalf("api_version_unavailable error = %+v", e)
	}

	// Not applicable -> 422 action_not_applicable.
	state.notApplicable = true
	execReq.FromPreview = &preview2.FromPreview
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", execReq, nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("action_not_applicable status = %d", rec.Code)
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeActionNotApplicable || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchNotDispatched {
		t.Fatalf("action_not_applicable error = %+v", e)
	}
	state.notApplicable = false

	// Dispatch unknown -> 503 dispatch_unknown (dispatch: unknown, retry: none).
	state.dispatchErr = resourceactions.ErrDispatchUnknown("timeout after write", nil)
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", execReq, nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("dispatch_unknown status = %d", rec.Code)
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeDispatchUnknown || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchUnknown || e.ExecutionID != "exec-1" {
		t.Fatalf("dispatch_unknown error = %+v", e)
	}
	state.dispatchErr = nil

	// Happy execute -> 200 applied, replay returns 200 without second dispatch, mismatched replay -> 409 execution_conflict, observe -> landed.
	beforeDispatch := state.dispatchCount
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", execReq, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("execute status=%d body=%s", rec.Code, rec.Body.String())
	}
	var execResp pkgactions.ExecuteResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &execResp); err != nil {
		t.Fatal(err)
	}
	if execResp.Outcome != pkgactions.OutcomeApplied || execResp.ExecutionID != "exec-1" || state.dispatchCount != beforeDispatch+1 {
		t.Fatalf("execute resp=%+v dispatchCount=%d", execResp, state.dispatchCount)
	}

	// Replay same executionId + same digest succeeds without incrementing dispatchCount.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", execReq, nil)
	if rec.Code != http.StatusOK || state.dispatchCount != beforeDispatch+1 {
		t.Fatalf("replay status=%d dispatchCount=%d body=%s", rec.Code, state.dispatchCount, rec.Body.String())
	}

	// Replay same executionId + different digest -> 409 execution_conflict.
	conflictFP := preview2.FromPreview
	conflictFP.Digest = "v1:sha256:ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	execReq.FromPreview = &conflictFP
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", execReq, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("conflict status=%d body=%s", rec.Code, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeExecutionConflict || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchNotDispatched {
		t.Fatalf("conflict error = %+v", e)
	}

	// Observe on observable action -> landed; on non-observable action -> 422 action_not_applicable.
	obsReq := pkgactions.ObserveRequest{
		ExecutionID: "exec-1",
		Target:      pkgactions.TargetRef{Namespace: "shop", Name: "web"},
		FromPreview: &preview2.FromPreview,
	}
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/observe", obsReq, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("observe status=%d body=%s", rec.Code, rec.Body.String())
	}
	var obsResp pkgactions.ObserveResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &obsResp); err != nil {
		t.Fatal(err)
	}
	if obsResp.Dispatch.State != pkgactions.ObserveStateLanded || !obsResp.Dispatch.Terminal {
		t.Fatalf("observe resp = %+v", obsResp)
	}
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Node/cordon/observe", pkgactions.ObserveRequest{
		ExecutionID: "exec-node-1",
		Target:      pkgactions.TargetRef{Name: "node-1"},
		FromPreview: &preview2.FromPreview,
	}, nil)
	if rec.Code != http.StatusUnprocessableEntity || decodeD4Error(t, rec).Code != pkgactions.ErrCodeActionNotApplicable {
		t.Fatalf("non-observable action: status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 202 Accepted path.
	state.accepted = true
	state.rv = "11"
	execReq.ExecutionID = "exec-accepted"
	execReq.FromPreview = &preview2.FromPreview
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", execReq, nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("accepted status=%d body=%s", rec.Code, rec.Body.String())
	}
	var accResp pkgactions.ExecuteResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &accResp); err != nil {
		t.Fatal(err)
	}
	if accResp.Outcome != pkgactions.OutcomeAccepted || accResp.ExecutionID != "exec-accepted" {
		t.Fatalf("accepted resp = %+v", accResp)
	}

	// Noop path (replicas already 2) -> 200 noop with zero dispatch.
	state.accepted = false
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/preview", `{"target":{"namespace":"shop","name":"web"},"parameters":{"replicas":2}}`, nil)
	var noopPreview pkgactions.PreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &noopPreview); err != nil {
		t.Fatal(err)
	}
	beforeNoop := state.dispatchCount
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "shop", Name: "web"},
		Parameters:  json.RawMessage(`{"replicas":2}`),
		ExecutionID: "exec-noop",
		FromPreview: &noopPreview.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK || state.dispatchCount != beforeNoop {
		t.Fatalf("noop status=%d dispatchCount=%d body=%s", rec.Code, state.dispatchCount, rec.Body.String())
	}
	var noopResp pkgactions.ExecuteResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &noopResp); err != nil {
		t.Fatal(err)
	}
	if noopResp.Outcome != pkgactions.OutcomeNoop {
		t.Fatalf("noop resp = %+v", noopResp)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestMountedD4IdentityAndAccessEnforcement(t *testing.T) {
	eng, _ := newContractTestEngine(t)

	// Configure server with CloudTunnelConfigured so human identity is enforced at execute without needing proxy middleware headers.
	s := setupMountedD4TestServer(t, Config{
		CloudConnect: CloudConnectConfig{CloudTunnelConfigured: true},
	}, eng, nil, nil)

	// In-process RoundTripper on rest.Config so real client-go impersonation headers are verified without opening sockets.
	sarAllowed := true
	var lastImpersonateUser string
	prevCfg := k8s.SetTestConfig(&rest.Config{
		Host: "http://apiserver.test",
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			lastImpersonateUser = r.Header.Get("Impersonate-User")
			resp := authv1.SelfSubjectAccessReview{}
			resp.APIVersion = authv1.SchemeGroupVersion.String()
			resp.Kind = "SelfSubjectAccessReview"
			resp.Status.Allowed = sarAllowed
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(rec).Encode(resp)
			return rec.Result(), nil
		}),
	})
	t.Cleanup(func() { k8s.SetTestConfig(prevCfg) })

	// Unauthenticated -> 401 identity_required on preview and execute.
	rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/preview", `{"target":{"namespace":"shop","name":"web"},"parameters":{"replicas":5}}`, nil)
	if rec.Code != http.StatusUnauthorized || decodeD4Error(t, rec).Code != pkgactions.ErrCodeIdentityRequired {
		t.Fatalf("unauth preview: status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Read-only background identity CAN preview and access, CANNOT execute (even with no request flag!).
	bgUser := &auth.User{Username: "radar:ai:org-1", Groups: []string{"radar:ai:reader"}, System: true}
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/access", `{"target":{"namespace":"shop","name":"web"}}`, bgUser)
	if rec.Code != http.StatusOK {
		t.Fatalf("bg access status=%d body=%s", rec.Code, rec.Body.String())
	}
	var acc pkgactions.AccessResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &acc); err != nil {
		t.Fatal(err)
	}
	if acc.Access != pkgactions.AccessAllowed || acc.CheckedAs.User != "radar:ai:org-1" || lastImpersonateUser != "radar:ai:org-1" {
		t.Fatalf("bg access = %+v (impersonated=%q)", acc, lastImpersonateUser)
	}

	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/preview", `{"target":{"namespace":"shop","name":"web"},"parameters":{"replicas":5}}`, bgUser)
	if rec.Code != http.StatusOK {
		t.Fatalf("bg preview status=%d body=%s", rec.Code, rec.Body.String())
	}
	var preview pkgactions.PreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.PreviewedAs.User != "radar:ai:org-1" {
		t.Fatalf("previewedAs = %+v", preview.PreviewedAs)
	}

	// Background identity rejected at execute -> 403 identity_required.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "shop", Name: "web"},
		Parameters:  json.RawMessage(`{"replicas":5}`),
		ExecutionID: "exec-bg-denied",
		FromPreview: &preview.FromPreview,
	}, bgUser)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("bg execute status=%d body=%s", rec.Code, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeIdentityRequired || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchNotDispatched || e.ExecutionID != "exec-bg-denied" {
		t.Fatalf("bg execute error = %+v", e)
	}

	// User-token mode without token fails closed with 401 identity_required (never falls back to server identity).
	prevMode := pkgauth.CurrentCredentialMode()
	pkgauth.SetCredentialMode(pkgauth.CredentialsUserToken)
	t.Cleanup(func() { pkgauth.SetCredentialMode(prevMode) })

	humanNoToken := &auth.User{Username: "alice@example.com", Groups: []string{"devs"}}
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "shop", Name: "web"},
		Parameters:  json.RawMessage(`{"replicas":5}`),
		ExecutionID: "exec-no-token",
		FromPreview: &preview.FromPreview,
	}, humanNoToken)
	if rec.Code != http.StatusUnauthorized || decodeD4Error(t, rec).Code != pkgactions.ErrCodeIdentityRequired {
		t.Fatalf("user-token without token execute: status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Human with token succeeds!
	pkgauth.SetCredentialMode(pkgauth.CredentialsImpersonate)
	human := &auth.User{Username: "alice@example.com", Groups: []string{"devs"}}
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "shop", Name: "web"},
		Parameters:  json.RawMessage(`{"replicas":5}`),
		ExecutionID: "exec-human-ok",
		FromPreview: &preview.FromPreview,
	}, human)
	if rec.Code != http.StatusOK {
		t.Fatalf("human execute status=%d body=%s", rec.Code, rec.Body.String())
	}
	var execResp pkgactions.ExecuteResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &execResp); err != nil {
		t.Fatal(err)
	}
	if execResp.ExecutedAs.User != "alice@example.com" {
		t.Fatalf("executedAs = %+v", execResp.ExecutedAs)
	}

	// Access denied verdict.
	sarAllowed = false
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/access", `{"target":{"namespace":"shop","name":"web"}}`, human)
	if rec.Code != http.StatusOK {
		t.Fatalf("denied access status=%d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &acc); err != nil {
		t.Fatal(err)
	}
	if acc.Access != pkgactions.AccessDenied {
		t.Fatalf("access verdict = %q, want denied", acc.Access)
	}
}
