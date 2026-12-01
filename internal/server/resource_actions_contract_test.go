package server

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	authv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/cloud"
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

func decodeTestPrecondition(t *testing.T, raw json.RawMessage) resourceactions.Precondition {
	t.Helper()
	var pre resourceactions.Precondition
	if err := resourceactions.UnmarshalStrictObject(raw, &pre); err != nil {
		t.Fatalf("decode precondition %s: %v", raw, err)
	}
	return pre
}

func newContractTestEngine(t *testing.T) (*resourceactions.Engine, *struct {
	uid            string
	rv             string
	replicas       int64
	notApplicable  bool
	replayErr      *resourceactions.Error
	dispatchErr    *resourceactions.Error
	dispatchCount  int
	lastDispatchRV string
	landedID       string
	landedDigest   string
	accepted       bool
}) {
	t.Helper()
	state := &struct {
		uid            string
		rv             string
		replicas       int64
		notApplicable  bool
		replayErr      *resourceactions.Error
		dispatchErr    *resourceactions.Error
		dispatchCount  int
		lastDispatchRV string
		landedID       string
		landedDigest   string
		accepted       bool
	}{
		uid:      "uid-1",
		rv:       "10",
		replicas: 2,
	}

	eng := resourceactions.NewEngine()
	if err := eng.Register(resourceactions.ActionDefinition{
		ID: "apps/Deployment/scale",
		ParametersSchema: func() map[string]any {
			return map[string]any{
				"type":                 "object",
				"properties":           map[string]any{"replicas": map[string]any{"type": "integer", "minimum": 0, "maximum": 10000}},
				"required":             []string{"replicas"},
				"additionalProperties": false,
			}
		},
		Permissions: []resourceactions.Permission{
			{Group: "apps", Resource: "deployments", Verb: "get"},
			{Group: "apps", Resource: "deployments", Verb: "patch"},
		},
		DecodeParams: func(raw json.RawMessage) (any, error) {
			var p pkgactions.ScaleParams
			if err := resourceactions.UnmarshalStrictObject(raw, &p); err != nil {
				return nil, err
			}
			return p, nil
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
				APIVersion: "apps/v1", Kind: "Deployment", Namespace: call.Target.Namespace, Name: call.Target.Name, UID: state.uid,
			}
			changes := []pkgactions.Change{{
				Object:     objRef,
				ChangeType: pkgactions.ChangeTypeUpdate,
				Deltas:     []pkgactions.Delta{{Path: "/spec/replicas", Before: state.replicas, After: int64(sp.Replicas)}},
			}}
			return &resourceactions.PreparedAction{
				Target:        pkgactions.ResolvedTarget{Namespace: call.Target.Namespace, Name: call.Target.Name, UID: state.uid, APIVersion: "apps/v1"},
				Summary:       "Scale deployment",
				Changes:       changes,
				Preconditions: []resourceactions.Precondition{{Object: objRef, Strategy: resourceactions.PreconditionResourceVersion, UID: state.uid, ResourceVersion: state.rv}},
				DigestInput: resourceactions.DigestInput{
					Version:       1,
					ActionID:      "apps/Deployment/scale",
					ActionVersion: 1,
					Target:        resourceactions.DigestTarget{Group: "apps", Kind: "Deployment", Namespace: call.Target.Namespace, Name: call.Target.Name, UID: state.uid, APIVersion: "apps/v1"},
					Parameters:    map[string]any{"replicas": int64(sp.Replicas)},
					Changes:       changes,
				},
				Noop: state.replicas == int64(sp.Replicas),
			}, nil
		},
		Replay: func(_ context.Context, _ resourceactions.ActionCall, digest string, pres []resourceactions.Precondition, executionID string) (resourceactions.EvidenceLookup, error) {
			if state.replayErr != nil {
				return resourceactions.EvidenceLookup{}, state.replayErr
			}
			if state.landedID == "" || state.landedID != executionID {
				return resourceactions.EvidenceLookup{}, nil
			}
			if state.landedDigest != digest {
				return resourceactions.EvidenceLookup{}, resourceactions.ErrExecutionConflict("executionId already used for a different attempt")
			}
			return resourceactions.EvidenceLookup{
				Matched: true,
				Result: &resourceactions.ExecuteResult{
					Outcome: pkgactions.OutcomeApplied,
					Effects: []pkgactions.Effect{{Object: pres[0].Object, ResourceVersion: state.rv, Generation: 2}},
				},
			}, nil
		},
		Dispatch: func(_ context.Context, _ resourceactions.ActionCall, prepared *resourceactions.PreparedAction, digest string, pres []resourceactions.Precondition, executionID string) (*resourceactions.ExecuteResult, error) {
			state.dispatchCount++
			if len(pres) > 0 {
				state.lastDispatchRV = pres[0].ResourceVersion
			}
			if state.dispatchErr != nil {
				return nil, state.dispatchErr
			}
			if state.accepted {
				return &resourceactions.ExecuteResult{Outcome: pkgactions.OutcomeAccepted}, nil
			}
			state.landedID = executionID
			state.landedDigest = digest
			state.rv = "12"
			return &resourceactions.ExecuteResult{
				Outcome: pkgactions.OutcomeApplied,
				Effects: []pkgactions.Effect{{Object: prepared.Preconditions[0].Object, ResourceVersion: state.rv, Generation: 2}},
			}, nil
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Cluster-scoped test action to verify namespace rejection on cluster scope.
	if err := eng.Register(resourceactions.ActionDefinition{
		ID:    "core/Node/cordon",
		Scope: pkgactions.ScopeCluster,
		Permissions: []resourceactions.Permission{
			{Group: "", Resource: "nodes", Verb: "get"},
			{Group: "", Resource: "nodes", Verb: "patch"},
		},
		Prepare: func(_ context.Context, call resourceactions.ActionCall, _ any) (*resourceactions.PreparedAction, error) {
			objRef := pkgactions.ObjectRef{APIVersion: "v1", Kind: "Node", Name: call.Target.Name, UID: "node-uid-1"}
			return &resourceactions.PreparedAction{
				Target:        pkgactions.ResolvedTarget{Name: call.Target.Name, UID: "node-uid-1", APIVersion: "v1"},
				Summary:       "Cordon node",
				Changes:       []pkgactions.Change{{Object: objRef, ChangeType: pkgactions.ChangeTypeUpdate, Deltas: []pkgactions.Delta{{Path: "/spec/unschedulable", Before: false, After: true}}}},
				Preconditions: []resourceactions.Precondition{{Object: objRef, Strategy: resourceactions.PreconditionResourceVersion, UID: "node-uid-1", ResourceVersion: "1"}},
				DigestInput: resourceactions.DigestInput{
					Version:       1,
					ActionID:      "core/Node/cordon",
					ActionVersion: 1,
					Target:        resourceactions.DigestTarget{Group: "", Kind: "Node", Name: call.Target.Name, UID: "node-uid-1", APIVersion: "v1"},
				},
			}, nil
		},
		Dispatch: func(_ context.Context, _ resourceactions.ActionCall, prepared *resourceactions.PreparedAction, _ string, _ []resourceactions.Precondition, _ string) (*resourceactions.ExecuteResult, error) {
			return &resourceactions.ExecuteResult{Outcome: pkgactions.OutcomeApplied, Effects: []pkgactions.Effect{{Object: prepared.Preconditions[0].Object, ResourceVersion: "2"}}}, nil
		},
	}); err != nil {
		t.Fatal(err)
	}

	return eng, state
}

func TestMountedD4CatalogEnvelopeErrorsAndStaleRecovery(t *testing.T) {
	t.Cleanup(k8s.SetTestLocalMode())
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
	if cat.Actions[0].ID != "apps/Deployment/scale" || !cat.Actions[0].Observe {
		t.Fatalf("catalog[0] = %+v", cat.Actions[0])
	}
	if strings.Contains(rec.Body.String(), `"reviewable"`) || strings.Contains(rec.Body.String(), `"effectClasses"`) {
		t.Fatalf("catalog must not emit removed reviewable/effectClasses fields: %s", rec.Body.String())
	}

	// 2. Unknown action -> 404 action_not_found.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/nope/preview", `{"target":{"namespace":"shop","name":"web"}}`, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown action status = %d, want 404", rec.Code)
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeActionNotFound || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchNotDispatched {
		t.Fatalf("unknown action error = %+v", e)
	}

	// 3. Closed schema, trailing JSON, & target scope validation.
	for _, trailing := range []string{
		`{"target":{"namespace":"shop","name":"web"},"parameters":{"replicas":5}}{"x":1}`,
		`{"target":{"namespace":"shop","name":"web"},"parameters":{"replicas":5}} 1`,
		`{"target":{"namespace":"shop","name":"web"},"parameters":{"replicas":5}}}`,
		`{"target":{"namespace":"shop","name":"web"},"parameters":{"replicas":5}} trailing`,
	} {
		rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/preview", trailing, nil)
		if rec.Code != http.StatusBadRequest || decodeD4Error(t, rec).Code != pkgactions.ErrCodeInvalidRequest {
			t.Fatalf("trailing JSON %q: status=%d body=%s", trailing, rec.Code, rec.Body.String())
		}
	}
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/preview", `{"target":{"namespace":"shop","name":"web"},"parameters":{"replicas":5},"extra":1}`, nil)
	if rec.Code != http.StatusBadRequest || decodeD4Error(t, rec).Code != pkgactions.ErrCodeInvalidRequest {
		t.Fatalf("unknown field: status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/preview", `{"target":{"namespace":"shop","name":"web","apiVersion":"apps/v1"},"parameters":{"replicas":5}}`, nil)
	if rec.Code != http.StatusBadRequest || decodeD4Error(t, rec).Code != pkgactions.ErrCodeInvalidRequest {
		t.Fatalf("removed target.apiVersion field must fail strict decoding: status=%d body=%s", rec.Code, rec.Body.String())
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

	// 6. Preview -> status-only RV churn -> re-preview keeps identical digest, and execute with original preview uses fresh live RV guard.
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

	// Target replaced -> target_replaced (retry: none).
	state.uid = "uid-2"
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", execReq, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("target_replaced status = %d", rec.Code)
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeTargetReplaced || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchNotDispatched {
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

	// Happy execute using preview1 (old RV "10") while live RV is "11" -> 200 applied with fresh RV guard "11".
	execReq.FromPreview = &preview1.FromPreview
	beforeDispatch := state.dispatchCount
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", execReq, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("execute status=%d body=%s", rec.Code, rec.Body.String())
	}
	var execResp pkgactions.ExecuteResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &execResp); err != nil {
		t.Fatal(err)
	}
	if execResp.Outcome != pkgactions.OutcomeApplied || execResp.ExecutionID != "exec-1" || state.dispatchCount != beforeDispatch+1 || state.lastDispatchRV != "11" {
		t.Fatalf("execute resp=%+v dispatchCount=%d lastDispatchRV=%q", execResp, state.dispatchCount, state.lastDispatchRV)
	}

	// Replay same executionId + same digest succeeds without incrementing dispatchCount and omits executedAs.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", execReq, nil)
	if rec.Code != http.StatusOK || state.dispatchCount != beforeDispatch+1 {
		t.Fatalf("replay status=%d dispatchCount=%d body=%s", rec.Code, state.dispatchCount, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"executedAs"`) {
		t.Fatalf("replay must not claim executedAs when source actor evidence is absent: %s", rec.Body.String())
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
	if strings.Contains(rec.Body.String(), `"observedAs"`) {
		t.Fatalf("observe must use minimal envelope without observedAs: %s", rec.Body.String())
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
	if accResp.Outcome != pkgactions.OutcomeAccepted || accResp.ExecutionID != "exec-accepted" || accResp.ExecutedAs == nil || accResp.ExecutedAs.User != "local-kubeconfig" {
		t.Fatalf("accepted resp = %+v", accResp)
	}
	if strings.Contains(rec.Body.String(), `"effects"`) {
		t.Fatalf("202 accepted envelope must omit effects: %s", rec.Body.String())
	}

	// Noop path (replicas already 2) -> 200 noop with zero dispatch and explicit empty effects [].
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
	if !strings.Contains(rec.Body.String(), `"effects":[]`) {
		t.Fatalf("noop response must include empty effects array: %s", rec.Body.String())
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
	// Access request is target-only (rejects extra actionVersion).
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/access", `{"target":{"namespace":"shop","name":"web"},"actionVersion":1}`, bgUser)
	if rec.Code != http.StatusBadRequest || decodeD4Error(t, rec).Code != pkgactions.ErrCodeInvalidRequest {
		t.Fatalf("access with extra field: status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/access", `{"target":{"namespace":"shop","name":"web"}}`, bgUser)
	if rec.Code != http.StatusOK {
		t.Fatalf("bg access status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.TrimSpace(rec.Body.String()) != `{"access":"allowed"}` || lastImpersonateUser != "radar:ai:org-1" {
		t.Fatalf("bg access body=%q (impersonated=%q), want minimal verdict", rec.Body.String(), lastImpersonateUser)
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

	// Human executes -> executedAs echoes Alice; Bob replaying the same executionId must NOT claim Bob wrote it.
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
	if execResp.ExecutedAs == nil || execResp.ExecutedAs.User != "alice@example.com" {
		t.Fatalf("executedAs = %+v", execResp.ExecutedAs)
	}

	bob := &auth.User{Username: "bob@example.com", Groups: []string{"ops"}}
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "shop", Name: "web"},
		Parameters:  json.RawMessage(`{"replicas":5}`),
		ExecutionID: "exec-human-ok",
		FromPreview: &preview.FromPreview,
	}, bob)
	if rec.Code != http.StatusOK {
		t.Fatalf("bob replay status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "bob@example.com") || strings.Contains(rec.Body.String(), `"executedAs"`) {
		t.Fatalf("replay falsely attributed old attempt: %s", rec.Body.String())
	}

	// Access denied verdict.
	sarAllowed = false
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/access", `{"target":{"namespace":"shop","name":"web"}}`, human)
	if rec.Code != http.StatusOK {
		t.Fatalf("denied access status=%d", rec.Code)
	}
	var acc pkgactions.AccessResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &acc); err != nil {
		t.Fatal(err)
	}
	if acc.Access != pkgactions.AccessDenied {
		t.Fatalf("access verdict = %q, want denied", acc.Access)
	}
}

func TestMountedD4TrustedTunnelMarkerAndInClusterIdentity(t *testing.T) {
	eng, _ := newContractTestEngine(t)
	// Neither auth.enabled nor CloudTunnelConfigured is set.
	s := setupMountedD4TestServer(t, Config{}, eng, nil, nil)
	prevCfg := k8s.SetTestConfig(&rest.Config{
		Host: "http://apiserver.test",
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			rec.WriteHeader(http.StatusOK)
			return rec.Result(), nil
		}),
	})
	t.Cleanup(func() { k8s.SetTestConfig(prevCfg) })

	// 1. Trusted tunnel request marker alone MUST enforce human identity on execute.
	tunneled := cloud.AuthenticatedTunnelHandler(s.router)
	bgUser := &auth.User{Username: "radar:ai:org-1", Groups: []string{"radar:ai:reader"}, System: true}
	rec := doD4Request(t, tunneled, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/preview",
		`{"target":{"namespace":"shop","name":"web"},"parameters":{"replicas":5}}`, nil)
	if rec.Code != http.StatusUnauthorized || decodeD4Error(t, rec).Code != pkgactions.ErrCodeIdentityRequired {
		t.Fatalf("unauth tunneled preview: status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doD4Request(t, tunneled, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/preview",
		`{"target":{"namespace":"shop","name":"web"},"parameters":{"replicas":5}}`, bgUser)
	if rec.Code != http.StatusOK {
		t.Fatalf("bg tunneled preview: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var prev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &prev)

	rec = doD4Request(t, tunneled, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: json.RawMessage(`{"replicas":5}`),
		ExecutionID: "tunnel-bg", FromPreview: &prev.FromPreview,
	}, bgUser)
	if rec.Code != http.StatusForbidden || decodeD4Error(t, rec).Code != pkgactions.ErrCodeIdentityRequired {
		t.Fatalf("bg tunneled execute: status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Auth-disabled in-cluster mode must NOT report "local-kubeconfig".
	prevInCluster := k8s.ForceInCluster
	k8s.ForceInCluster = true
	t.Cleanup(func() { k8s.ForceInCluster = prevInCluster })

	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/preview",
		`{"target":{"namespace":"shop","name":"web"},"parameters":{"replicas":5}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("in-cluster preview: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var inClusterPrev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &inClusterPrev)
	if inClusterPrev.PreviewedAs.User != "in-cluster-serviceaccount" {
		t.Fatalf("in-cluster previewedAs = %+v, want in-cluster-serviceaccount", inClusterPrev.PreviewedAs)
	}
}

func TestMountedD4ConnectionBindingAcrossContextSwitch(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	t.Cleanup(k8s.SetTestLocalMode())

	a, b := fakeCluster(t), fakeCluster(t)
	idA := install(t, "cluster-a", a)

	eng, _ := newContractTestEngine(t)
	s := New(Config{DevMode: true})
	s.actionEngine = eng

	// Preview on cluster A succeeds with X-Radar-Connection: idA.
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/resource-actions/apps/Deployment/scale/preview",
		strings.NewReader(`{"target":{"namespace":"shop","name":"web"},"parameters":{"replicas":5}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(connectionHeader, idA)
	rec := httptest.NewRecorder()
	s.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview on cluster A: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var prev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &prev)

	// Switch Radar's active connection to cluster B.
	_ = install(t, "cluster-b", b)

	// All four stages (access, preview, observe, execute) carrying stale idA return
	// 409 connection_changed with retry:none, dispatch:not_dispatched, and reload guidance.
	execBody, _ := json.Marshal(pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: json.RawMessage(`{"replicas":5}`),
		ExecutionID: "ctx-switch-1", FromPreview: &prev.FromPreview,
	})
	obsBody, _ := json.Marshal(pkgactions.ObserveRequest{
		ExecutionID: "ctx-switch-1", Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, FromPreview: &prev.FromPreview,
	})
	for _, tc := range []struct {
		stage      string
		body       string
		wantCode   pkgactions.ErrorCode
		wantRetry  pkgactions.RetryPolicy
		wantExecID string
		wantReload bool
	}{
		{"access", `{"target":{"namespace":"shop","name":"web"}}`, pkgactions.ErrCodeConnectionChanged, pkgactions.RetryNone, "", true},
		{"preview", `{"target":{"namespace":"shop","name":"web"},"parameters":{"replicas":5}}`, pkgactions.ErrCodeConnectionChanged, pkgactions.RetryNone, "", true},
		{"observe", string(obsBody), pkgactions.ErrCodeConnectionChanged, pkgactions.RetryNone, "ctx-switch-1", true},
		{"execute", string(execBody), pkgactions.ErrCodeConnectionChanged, pkgactions.RetryNone, "ctx-switch-1", true},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/resource-actions/apps/Deployment/scale/"+tc.stage, strings.NewReader(tc.body))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set(connectionHeader, idA)
			w := httptest.NewRecorder()
			s.router.ServeHTTP(w, r)
			if w.Code != http.StatusConflict {
				t.Fatalf("%s with stale connection: status=%d, want 409: %s", tc.stage, w.Code, w.Body.String())
			}
			e := decodeD4Error(t, w)
			if e.Code != tc.wantCode || e.Retry != tc.wantRetry || e.Dispatch != pkgactions.DispatchNotDispatched || e.ExecutionID != tc.wantExecID {
				t.Fatalf("%s stale connection error = %+v, want code=%q retry=%q execID=%q", tc.stage, e, tc.wantCode, tc.wantRetry, tc.wantExecID)
			}
			if tc.wantReload && !strings.Contains(strings.ToLower(e.Message), "reload") {
				t.Fatalf("%s stale connection message %q should include reload guidance", tc.stage, e.Message)
			}
		})
	}

	// Authenticated caller boundaries must still run before connection mismatch checks:
	// unauthenticated requests get 401 identity_required and background identities on execute get 403 identity_required.
	sAuth := New(Config{
		DevMode:      true,
		CloudConnect: CloudConnectConfig{CloudTunnelConfigured: true},
	})
	sAuth.actionEngine = eng
	bgUser := &auth.User{Username: "radar:ai:org-1", Groups: []string{"radar:ai:reader"}, System: true}
	humanUser := &auth.User{Username: "alice@example.com", Groups: []string{"devs"}}

	for _, tc := range []struct {
		name       string
		stage      string
		body       string
		user       *auth.User
		wantStatus int
		wantCode   pkgactions.ErrorCode
		wantRetry  pkgactions.RetryPolicy
	}{
		{"unauth_access", "access", `{"target":{"namespace":"shop","name":"web"}}`, nil, http.StatusUnauthorized, pkgactions.ErrCodeIdentityRequired, pkgactions.RetryNone},
		{"unauth_preview", "preview", `{"target":{"namespace":"shop","name":"web"},"parameters":{"replicas":5}}`, nil, http.StatusUnauthorized, pkgactions.ErrCodeIdentityRequired, pkgactions.RetryNone},
		{"unauth_observe", "observe", string(obsBody), nil, http.StatusUnauthorized, pkgactions.ErrCodeIdentityRequired, pkgactions.RetryNone},
		{"unauth_execute", "execute", string(execBody), nil, http.StatusUnauthorized, pkgactions.ErrCodeIdentityRequired, pkgactions.RetryNone},
		{"bg_execute", "execute", string(execBody), bgUser, http.StatusForbidden, pkgactions.ErrCodeIdentityRequired, pkgactions.RetryNone},
		{"bg_access", "access", `{"target":{"namespace":"shop","name":"web"}}`, bgUser, http.StatusConflict, pkgactions.ErrCodeConnectionChanged, pkgactions.RetryNone},
		{"bg_preview", "preview", `{"target":{"namespace":"shop","name":"web"},"parameters":{"replicas":5}}`, bgUser, http.StatusConflict, pkgactions.ErrCodeConnectionChanged, pkgactions.RetryNone},
		{"bg_observe", "observe", string(obsBody), bgUser, http.StatusConflict, pkgactions.ErrCodeConnectionChanged, pkgactions.RetryNone},
		{"human_execute", "execute", string(execBody), humanUser, http.StatusConflict, pkgactions.ErrCodeConnectionChanged, pkgactions.RetryNone},
		{"human_preview", "preview", `{"target":{"namespace":"shop","name":"web"},"parameters":{"replicas":5}}`, humanUser, http.StatusConflict, pkgactions.ErrCodeConnectionChanged, pkgactions.RetryNone},
	} {
		t.Run("auth_"+tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/resource-actions/apps/Deployment/scale/"+tc.stage, strings.NewReader(tc.body))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set(connectionHeader, idA)
			if tc.user != nil {
				r = r.WithContext(auth.ContextWithUser(r.Context(), tc.user))
			}
			w := httptest.NewRecorder()
			sAuth.router.ServeHTTP(w, r)
			if w.Code != tc.wantStatus {
				t.Fatalf("%s status=%d, want %d: %s", tc.name, w.Code, tc.wantStatus, w.Body.String())
			}
			if e := decodeD4Error(t, w); e.Code != tc.wantCode || e.Retry != tc.wantRetry || e.Dispatch != pkgactions.DispatchNotDispatched {
				t.Fatalf("%s error = %+v, want code=%q retry=%q", tc.name, e, tc.wantCode, tc.wantRetry)
			}
		})
	}
	if len(b.Actions()) != 0 {
		t.Fatalf("stale connection calls touched cluster B: %v", b.Actions())
	}
}

func TestMountedD4GuardDowngradeRejectedAndFactsSeamReusesPreparedObject(t *testing.T) {
	dep := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment",
		"metadata": map[string]any{"namespace": "shop", "name": "web", "uid": "dep-uid-1", "resourceVersion": "10"},
		"spec":     map[string]any{"replicas": int64(2)},
	}}
	getCount := 0
	s, _ := setupInProcessK8sStub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/shop/deployments/web" {
			getCount++
			_ = json.NewEncoder(w).Encode(dep.Object)
			return
		}
		w.WriteHeader(http.StatusMethodNotAllowed)
	})

	// 1. PR3 facts seam: Engine.Preview passes live UID-verified TargetObject to CollectFacts with zero extra GETs.
	def, ok := resourceactions.DefaultEngine().Lookup("apps/Deployment/scale")
	if !ok {
		t.Fatal("scale action missing")
	}
	var seenObj any
	prevResp, actErr := resourceactions.DefaultEngine().Preview(t.Context(), def, resourceactions.ActionCall{
		Client: s.getDynamicClientForRequest(httptest.NewRequest(http.MethodPost, "/", nil)),
		Caller: pkgactions.CallerIdentity{User: "alice", Groups: []string{"devs"}},
		CollectFacts: func(_ context.Context, _ resourceactions.ActionDefinition, _ pkgactions.ResolvedTarget, targetObj any) map[string]pkgactions.Fact {
			seenObj = targetObj
			return map[string]pkgactions.Fact{
				pkgactions.FactAutoscaler: {State: pkgactions.FactStateKnown, Value: nil},
				pkgactions.FactGitOps:     {State: pkgactions.FactStateIncomplete, Reason: "user_forbidden"},
			}
		},
	}, pkgactions.PreviewRequest{
		Target:     pkgactions.TargetRef{Namespace: "shop", Name: "web"},
		Parameters: json.RawMessage(`{"replicas":5}`),
	})
	if actErr != nil {
		t.Fatalf("Preview failed: %v", actErr)
	}
	if getCount != 1 {
		t.Fatalf("GET count = %d, want 1 (no extra GET for facts)", getCount)
	}
	liveObj, ok := seenObj.(*unstructured.Unstructured)
	if !ok || string(liveObj.GetUID()) != "dep-uid-1" {
		t.Fatalf("CollectFacts received %T (%v), want live UID-verified *unstructured.Unstructured", seenObj, seenObj)
	}
	rawPreview, _ := json.Marshal(prevResp)
	if !strings.Contains(string(rawPreview), `"autoscaler":{"state":"known","value":null}`) ||
		!strings.Contains(string(rawPreview), `"gitops":{"state":"incomplete","reason":"user_forbidden"}`) {
		t.Fatalf("facts JSON = %s", rawPreview)
	}

	// 2. Guard strategy downgrade/tampering with identical digest is rejected before any write.
	for _, tc := range []struct {
		name       string
		action     string
		params     string
		tamperPre  string
		wantStatus int
		wantCode   pkgactions.ErrorCode
	}{
		{
			name:       "scale_downgrade_to_uid_only",
			action:     "apps/Deployment/scale",
			params:     `{"replicas":5}`,
			tamperPre:  `{"object":{"apiVersion":"apps/v1","kind":"Deployment","namespace":"shop","name":"web","uid":"dep-uid-1"},"strategy":"uid_only","uid":"dep-uid-1"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   pkgactions.ErrCodeInvalidRequest,
		},
		{
			name:       "scale_reject_removed_field_test",
			action:     "apps/Deployment/scale",
			params:     `{"replicas":5}`,
			tamperPre:  `{"object":{"apiVersion":"apps/v1","kind":"Deployment","namespace":"shop","name":"web","uid":"dep-uid-1"},"strategy":"field_test","uid":"dep-uid-1"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   pkgactions.ErrCodeInvalidRequest,
		},
		{
			name:       "scale_missing_rv_in_precondition",
			action:     "apps/Deployment/scale",
			params:     `{"replicas":5}`,
			tamperPre:  `{"object":{"apiVersion":"apps/v1","kind":"Deployment","namespace":"shop","name":"web","uid":"dep-uid-1"},"strategy":"resource_version","uid":"dep-uid-1"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   pkgactions.ErrCodeInvalidRequest,
		},
		{
			name:       "scale_unknown_field_in_opaque_precondition",
			action:     "apps/Deployment/scale",
			params:     `{"replicas":5}`,
			tamperPre:  `{"object":{"apiVersion":"apps/v1","kind":"Deployment","namespace":"shop","name":"web","uid":"dep-uid-1"},"strategy":"resource_version","uid":"dep-uid-1","resourceVersion":"10","extra":1}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   pkgactions.ErrCodeInvalidRequest,
		},
		{
			name:       "pause_swap_rv_to_field_test",
			action:     "apps/Deployment/pause",
			params:     `{}`,
			tamperPre:  `{"object":{"apiVersion":"apps/v1","kind":"Deployment","namespace":"shop","name":"web","uid":"dep-uid-1"},"strategy":"field_test","uid":"dep-uid-1"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   pkgactions.ErrCodeInvalidRequest,
		},
		{
			name:       "scale_wrong_object_name",
			action:     "apps/Deployment/scale",
			params:     `{"replicas":5}`,
			tamperPre:  `{"object":{"apiVersion":"apps/v1","kind":"Deployment","namespace":"shop","name":"other-web","uid":"dep-uid-1"},"strategy":"resource_version","uid":"dep-uid-1","resourceVersion":"10"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   pkgactions.ErrCodeInvalidRequest,
		},
		{
			name:       "scale_wrong_object_namespace",
			action:     "apps/Deployment/scale",
			params:     `{"replicas":5}`,
			tamperPre:  `{"object":{"apiVersion":"apps/v1","kind":"Deployment","namespace":"other-ns","name":"web","uid":"dep-uid-1"},"strategy":"resource_version","uid":"dep-uid-1","resourceVersion":"10"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   pkgactions.ErrCodeInvalidRequest,
		},
		{
			name:       "scale_wrong_object_kind",
			action:     "apps/Deployment/scale",
			params:     `{"replicas":5}`,
			tamperPre:  `{"object":{"apiVersion":"apps/v1","kind":"StatefulSet","namespace":"shop","name":"web","uid":"dep-uid-1"},"strategy":"resource_version","uid":"dep-uid-1","resourceVersion":"10"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   pkgactions.ErrCodeInvalidRequest,
		},
		{
			name:       "scale_wrong_object_api_version",
			action:     "apps/Deployment/scale",
			params:     `{"replicas":5}`,
			tamperPre:  `{"object":{"apiVersion":"apps/v1beta1","kind":"Deployment","namespace":"shop","name":"web","uid":"dep-uid-1"},"strategy":"resource_version","uid":"dep-uid-1","resourceVersion":"10"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   pkgactions.ErrCodeInvalidRequest,
		},
		{
			name:       "scale_mismatched_object_uid",
			action:     "apps/Deployment/scale",
			params:     `{"replicas":5}`,
			tamperPre:  `{"object":{"apiVersion":"apps/v1","kind":"Deployment","namespace":"shop","name":"web","uid":"other-uid"},"strategy":"resource_version","uid":"dep-uid-1","resourceVersion":"10"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   pkgactions.ErrCodeInvalidRequest,
		},
		{
			name:       "execute_body_trailing_json",
			action:     "apps/Deployment/scale",
			params:     `{"replicas":5}`,
			tamperPre:  `{"object":{"apiVersion":"apps/v1","kind":"Deployment","namespace":"shop","name":"web","uid":"dep-uid-1"},"strategy":"resource_version","uid":"dep-uid-1","resourceVersion":"10"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   pkgactions.ErrCodeInvalidRequest,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/"+tc.action+"/preview",
				map[string]any{"target": map[string]string{"namespace": "shop", "name": "web"}, "parameters": json.RawMessage(tc.params)}, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("preview = %d: %s", rec.Code, rec.Body.String())
			}
			var p pkgactions.PreviewResponse
			_ = json.Unmarshal(rec.Body.Bytes(), &p)
			fp := p.FromPreview
			fp.Preconditions = []json.RawMessage{json.RawMessage(tc.tamperPre)}

			getsBefore := getCount
			if tc.name == "execute_body_trailing_json" {
				rawBody := `{"target":{"namespace":"shop","name":"web"},"parameters":{"replicas":5},"executionId":"tamper-trailing","fromPreview":{"digest":"` + fp.Digest + `","actionVersion":1,"apiVersion":"apps/v1","preconditions":[` + tc.tamperPre + `]}} trailing`
				rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/"+tc.action+"/execute", rawBody, nil)
			} else {
				rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/"+tc.action+"/execute", pkgactions.ExecuteRequest{
					Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: json.RawMessage(tc.params),
					ExecutionID: "tamper-" + tc.name, FromPreview: &fp,
				}, nil)
			}
			if rec.Code != tc.wantStatus || decodeD4Error(t, rec).Code != tc.wantCode {
				t.Fatalf("%s: status=%d (want %d) body=%s", tc.name, rec.Code, tc.wantStatus, rec.Body.String())
			}
			if strings.Contains(tc.name, "_object_") && !strings.Contains(decodeD4Error(t, rec).Message, "preconditions[0].object") {
				t.Fatalf("%s: expected object-binding rejection message, got %q", tc.name, decodeD4Error(t, rec).Message)
			}
			if getCount != getsBefore {
				t.Fatalf("%s triggered %d cluster GETs before rejecting tampered precondition", tc.name, getCount-getsBefore)
			}
		})
	}
}

func TestMountedD4EarlyExecutionIDValidationInErrorsAndAudit(t *testing.T) {
	eng, state := newContractTestEngine(t)
	s := setupMountedD4TestServer(t, Config{
		CloudConnect: CloudConnectConfig{CloudTunnelConfigured: true},
	}, eng, nil, nil)
	prevCfg := k8s.SetTestConfig(&rest.Config{
		Host: "http://apiserver.test",
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			rec.WriteHeader(http.StatusOK)
			return rec.Result(), nil
		}),
	})
	t.Cleanup(func() { k8s.SetTestConfig(prevCfg) })

	var auditBuf bytes.Buffer
	prevOut := log.Writer()
	log.SetOutput(&auditBuf)
	t.Cleanup(func() { log.SetOutput(prevOut) })

	bgUser := &auth.User{Username: "radar:ai:org-1", Groups: []string{"radar:ai:reader"}, System: true}
	humanUser := &auth.User{Username: "alice@example.com", Groups: []string{"devs"}}

	// 1. Invalid executionId during early execute rejections preserves error precedence,
	// omits executionId from JSON error envelope, and omits invocationID from audit log.
	for _, tc := range []struct {
		name       string
		path       string
		body       string
		user       *auth.User
		wantStatus int
		wantCode   pkgactions.ErrorCode
		expectAud  bool
	}{
		{
			name:       "execute_unauth_invalid_id",
			path:       "/api/resource-actions/apps/Deployment/scale/execute",
			body:       `{"target":{"namespace":"shop","name":"web"},"parameters":{"replicas":5},"executionId":"bad/exec\nid"}`,
			user:       nil,
			wantStatus: http.StatusUnauthorized,
			wantCode:   pkgactions.ErrCodeIdentityRequired,
			expectAud:  true,
		},
		{
			name:       "execute_bg_invalid_id",
			path:       "/api/resource-actions/apps/Deployment/scale/execute",
			body:       `{"target":{"namespace":"shop","name":"web"},"parameters":{"replicas":5},"executionId":"bad id"}`,
			user:       bgUser,
			wantStatus: http.StatusForbidden,
			wantCode:   pkgactions.ErrCodeIdentityRequired,
			expectAud:  true,
		},
		{
			name:       "execute_missing_preview_invalid_id",
			path:       "/api/resource-actions/apps/Deployment/scale/execute",
			body:       `{"target":{"namespace":"shop","name":"web"},"parameters":{"replicas":5},"executionId":"bad/id"}`,
			user:       humanUser,
			wantStatus: http.StatusBadRequest,
			wantCode:   pkgactions.ErrCodePreviewRequired,
			expectAud:  true,
		},
		{
			name:       "observe_unauth_invalid_id",
			path:       "/api/resource-actions/apps/Deployment/scale/observe",
			body:       `{"target":{"namespace":"shop","name":"web"},"executionId":"bad/id"}`,
			user:       nil,
			wantStatus: http.StatusUnauthorized,
			wantCode:   pkgactions.ErrCodeIdentityRequired,
		},
		{
			name:       "observe_non_observable_invalid_id",
			path:       "/api/resource-actions/core/Node/cordon/observe",
			body:       `{"target":{"name":"node-1"},"executionId":"bad/id"}`,
			user:       humanUser,
			wantStatus: http.StatusUnprocessableEntity,
			wantCode:   pkgactions.ErrCodeActionNotApplicable,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			auditBuf.Reset()
			rec := doD4Request(t, s.router, http.MethodPost, tc.path, tc.body, tc.user)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status=%d, want %d: %s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			e := decodeD4Error(t, rec)
			if e.Code != tc.wantCode {
				t.Fatalf("code=%q, want %q", e.Code, tc.wantCode)
			}
			if e.ExecutionID != "" || strings.Contains(rec.Body.String(), `"executionId"`) {
				t.Fatalf("invalid executionId leaked in error response: %s", rec.Body.String())
			}
			if tc.expectAud {
				logged := auditBuf.String()
				if !strings.Contains(logged, "[audit]") {
					t.Fatalf("expected audit line, got %q", logged)
				}
				if strings.Contains(logged, "invocationID=") {
					t.Fatalf("invalid executionId recorded in audit log: %s", logged)
				}
			}
		})
	}

	// 2. Valid executionId during early rejection is echoed in error JSON and recorded in audit log.
	auditBuf.Reset()
	rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute",
		`{"target":{"namespace":"shop","name":"web"},"parameters":{"replicas":5},"executionId":"valid-exec_1:2.3"}`, bgUser)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("bg valid id status=%d body=%s", rec.Code, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeIdentityRequired || e.ExecutionID != "valid-exec_1:2.3" {
		t.Fatalf("valid executionId not echoed: %+v", e)
	}
	if logged := auditBuf.String(); !strings.Contains(logged, `invocationID="valid-exec_1:2.3"`) {
		t.Fatalf("valid executionId missing from audit log: %s", logged)
	}

	// 2b. Transient replay lookup failure records typed outcome="no-write" in audit log instead of "rejected".
	prevRec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/preview",
		`{"target":{"namespace":"shop","name":"web"},"parameters":{"replicas":5}}`, humanUser)
	if prevRec.Code != http.StatusOK {
		t.Fatalf("preview for replay audit = %d: %s", prevRec.Code, prevRec.Body.String())
	}
	var auditPrev pkgactions.PreviewResponse
	_ = json.Unmarshal(prevRec.Body.Bytes(), &auditPrev)
	state.replayErr = resourceactions.ErrTemporarilyUnavailable(http.StatusServiceUnavailable, "replay read hiccup", nil)
	auditBuf.Reset()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute", pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "shop", Name: "web"},
		Parameters:  json.RawMessage(`{"replicas":5}`),
		ExecutionID: "transient-replay-1",
		FromPreview: &auditPrev.FromPreview,
	}, humanUser)
	state.replayErr = nil
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("transient replay status=%d body=%s", rec.Code, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeTemporarilyUnavailable || e.Retry != pkgactions.RetryLater || e.Dispatch != pkgactions.DispatchNotDispatched {
		t.Fatalf("transient replay error = %+v", e)
	}
	if logged := auditBuf.String(); !strings.Contains(logged, `outcome="no-write"`) || !strings.Contains(logged, `invocationID="transient-replay-1"`) {
		t.Fatalf("transient replay audit log = %q, want outcome=\"no-write\" and invocationID", logged)
	}

	// 3. Invalid client-go path segments return 400 invalid_request across all four stages without touching Kubernetes.
	dummyFP := &pkgactions.FromPreview{
		Digest:        "v1:sha256:" + strings.Repeat("a", 64),
		ActionVersion: 1,
		APIVersion:    "apps/v1",
		Preconditions: []json.RawMessage{json.RawMessage(`{"object":{"apiVersion":"apps/v1","kind":"Deployment","namespace":"shop","name":"web/scale","uid":"u1"},"strategy":"resource_version","uid":"u1","resourceVersion":"1"}`)},
	}
	for _, tc := range []struct {
		stage string
		body  any
	}{
		{"access", pkgactions.AccessRequest{Target: pkgactions.TargetRef{Namespace: "shop", Name: "web/scale"}}},
		{"preview", pkgactions.PreviewRequest{Target: pkgactions.TargetRef{Namespace: "shop", Name: "web/scale"}, Parameters: json.RawMessage(`{"replicas":2}`)}},
		{"execute", pkgactions.ExecuteRequest{Target: pkgactions.TargetRef{Namespace: "shop", Name: "web/scale"}, Parameters: json.RawMessage(`{"replicas":2}`), ExecutionID: "bad-path-1", FromPreview: dummyFP}},
		{"observe", pkgactions.ObserveRequest{Target: pkgactions.TargetRef{Namespace: "shop", Name: "web/scale"}, ExecutionID: "bad-path-1", FromPreview: dummyFP}},
	} {
		rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/"+tc.stage, tc.body, humanUser)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bad path segment on %s: status=%d body=%s", tc.stage, rec.Code, rec.Body.String())
		}
		if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeInvalidRequest || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchNotDispatched {
			t.Fatalf("bad path segment on %s: error = %+v", tc.stage, e)
		}
	}
}
