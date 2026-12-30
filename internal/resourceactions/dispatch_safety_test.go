package resourceactions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newRealSingleAttemptClients(t *testing.T, handler http.Handler) (dynamic.Interface, kubernetes.Interface) {
	t.Helper()
	cfg := &rest.Config{
		Host: "http://apiserver.test",
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, r)
			return rec.Result(), nil
		}),
	}
	cfg.Wrap(k8score.WrapSingleAttemptWrite)
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		t.Fatalf("dynamic.NewForConfig: %v", err)
	}
	typed, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatalf("kubernetes.NewForConfig: %v", err)
	}
	return dyn, typed
}

func writeJSONResponse(w http.ResponseWriter, status int, headers map[string]string, body any) {
	w.Header().Set("Content-Type", "application/json")
	for k, v := range headers {
		w.Header().Set(k, v)
	}
	w.WriteHeader(status)
	if body != nil {
		_ = json.NewEncoder(w).Encode(body)
	}
}

func statusBody(code int32, reason metav1.StatusReason, msg string, details *metav1.StatusDetails) metav1.Status {
	return metav1.Status{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
		Status:   metav1.StatusFailure, Code: code, Reason: reason, Message: msg, Details: details,
	}
}

func testDeploymentObj(rv string, replicas int64) map[string]any {
	return map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment",
		"metadata": map[string]any{
			"name": "web", "namespace": "shop", "uid": "dep-uid-1", "resourceVersion": rv, "generation": int64(2),
			"annotations": map[string]any{"deployment.kubernetes.io/revision": "2", "kubernetes.io/change-cause": "deploy v2"},
		},
		"spec": map[string]any{
			"replicas": replicas,
			"template": map[string]any{
				"metadata": map[string]any{"labels": map[string]any{"app": "web"}},
				"spec":     map[string]any{"containers": []any{map[string]any{"name": "app", "image": "app:v2"}}},
			},
		},
	}
}

func testReplicaSetListObj() map[string]any {
	return map[string]any{
		"apiVersion": "apps/v1", "kind": "ReplicaSetList",
		"items": []any{map[string]any{
			"apiVersion": "apps/v1", "kind": "ReplicaSet",
			"metadata": map[string]any{
				"name": "web-rev1", "namespace": "shop", "uid": "rs-uid-1",
				"annotations":     map[string]any{"deployment.kubernetes.io/revision": "1", "kubernetes.io/change-cause": "deploy v1"},
				"ownerReferences": []any{map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": "web", "uid": "dep-uid-1", "controller": true}},
			},
			"spec": map[string]any{
				"template": map[string]any{
					"metadata": map[string]any{"labels": map[string]any{"app": "web", "pod-template-hash": "abc123"}},
					"spec":     map[string]any{"containers": []any{map[string]any{"name": "app", "image": "app:v1"}}},
				},
			},
		}},
	}
}

func testCronJobObj() map[string]any {
	return map[string]any{
		"apiVersion": "batch/v1", "kind": "CronJob",
		"metadata": map[string]any{"name": "nightly", "namespace": "ops", "uid": "cj-uid-1", "resourceVersion": "11"},
		"spec": map[string]any{
			"schedule": "0 * * * *",
			"jobTemplate": map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{
				"restartPolicy": "Never",
				"containers":    []any{map[string]any{"name": "job", "image": "busybox:1.36"}},
			}}}},
		},
	}
}

func testNodeObj(rv string, unschedulable bool) map[string]any {
	spec := map[string]any{}
	if unschedulable {
		spec["unschedulable"] = true
	}
	return map[string]any{
		"apiVersion": "v1", "kind": "Node",
		"metadata": map[string]any{"name": "worker-1", "uid": "node-uid-1", "resourceVersion": rv},
		"spec":     spec,
	}
}

func testEvictablePodObj() corev1.Pod {
	isCtrl := true
	return corev1.Pod{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: metav1.ObjectMeta{
			Name: "web-1", Namespace: "shop", UID: "pod-uid-1", ResourceVersion: "21", Labels: map[string]string{"app": "web"},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "web-rs", UID: "rs-uid-1", Controller: &isCtrl}},
		},
		Spec: corev1.PodSpec{NodeName: "node-1"}, Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
}

func assertActionErr(t *testing.T, auditOutcome string, got *Error, wantStatus int, wantCode pkgactions.ErrorCode, wantRetry pkgactions.RetryPolicy, wantDispatch pkgactions.DispatchState, wantAudit string) {
	t.Helper()
	if got == nil {
		t.Fatal("expected *Error, got nil")
	}
	if got.Status != wantStatus || got.Code != wantCode || got.Retry != wantRetry || got.Dispatch != wantDispatch || auditOutcome != wantAudit {
		t.Fatalf("got status=%d code=%q retry=%q dispatch=%q audit=%q, want %d %q %q %q %q",
			got.Status, got.Code, got.Retry, got.Dispatch, auditOutcome,
			wantStatus, wantCode, wantRetry, wantDispatch, wantAudit)
	}
}

func TestExecuteDispatchSafetyAcrossRepresentativeActions(t *testing.T) {
	eng := NewDefaultEngine()
	fixedNow := time.Date(2026, 4, 15, 12, 0, 0, 0, time.UTC)

	type writeFault struct {
		name         string
		status       int
		headers      map[string]string
		body         any
		wantStatus   int
		wantCode     pkgactions.ErrorCode
		wantRetry    pkgactions.RetryPolicy
		wantDispatch pkgactions.DispatchState
		wantAudit    string
	}
	unknownFault := func(name string, status int, headers map[string]string, body any) writeFault {
		return writeFault{
			name: name, status: status, headers: headers, body: body,
			wantStatus: http.StatusServiceUnavailable, wantCode: pkgactions.ErrCodeDispatchUnknown,
			wantRetry: pkgactions.RetryNone, wantDispatch: pkgactions.DispatchUnknown, wantAudit: "unknown",
		}
	}

	redirHeaders := map[string]string{"Location": "http://apiserver.test/redirected"}
	retryHeaders := map[string]string{"Retry-After": "1"}
	baseFaults := []writeFault{
		unknownFault("503_retry_after", http.StatusServiceUnavailable, retryHeaders, statusBody(503, metav1.StatusReasonServiceUnavailable, "unavailable", nil)),
		unknownFault("429_retry_after", http.StatusTooManyRequests, retryHeaders, statusBody(429, metav1.StatusReasonTooManyRequests, "rate limited", nil)),
		unknownFault("307_redirect", http.StatusTemporaryRedirect, redirHeaders, nil),
		unknownFault("308_redirect", http.StatusPermanentRedirect, redirHeaders, nil),
	}
	rewriteFaults := append(append([]writeFault(nil), baseFaults...),
		unknownFault("302_redirect", http.StatusFound, redirHeaders, nil),
		unknownFault("303_redirect", http.StatusSeeOther, redirHeaders, nil),
	)
	pdbCause := &metav1.StatusDetails{Causes: []metav1.StatusCause{{Type: policyv1.DisruptionBudgetCause, Message: "budget blocked"}}}
	evictFaults := append(append([]writeFault(nil), baseFaults...), writeFault{
		name: "pdb_429_retry_after", status: http.StatusTooManyRequests, headers: retryHeaders,
		body:       statusBody(429, metav1.StatusReasonTooManyRequests, "Cannot evict pod as it would violate the pod's disruption budget.", pdbCause),
		wantStatus: http.StatusTooManyRequests, wantCode: pkgactions.ErrCodeTemporarilyUnavailable,
		wantRetry: pkgactions.RetryLater, wantDispatch: pkgactions.DispatchNotDispatched, wantAudit: "no-write",
	})

	cases := []struct {
		name            string
		actionID        ActionID
		target          pkgactions.TargetRef
		params          json.RawMessage
		wantMethod      string
		wantPath        string
		wantContentType string
		faults          []writeFault
	}{
		{"merge_patch_scale", pkgactions.ActionDeploymentScale, pkgactions.TargetRef{Namespace: "shop", Name: "web"}, json.RawMessage(`{"replicas":5}`), http.MethodPatch, "/apis/apps/v1/namespaces/shop/deployments/web", string(types.MergePatchType), rewriteFaults},
		{"merge_patch_node_cordon", pkgactions.ActionNodeCordon, pkgactions.TargetRef{Name: "worker-1"}, nil, http.MethodPatch, "/api/v1/nodes/worker-1", string(types.MergePatchType), rewriteFaults},
		{"strategic_merge_patch_set_images", pkgactions.ActionDeploymentSetImages, pkgactions.TargetRef{Namespace: "shop", Name: "web"}, json.RawMessage(`{"updates":[{"type":"container","name":"app","image":"app:v3"}]}`), http.MethodPatch, "/apis/apps/v1/namespaces/shop/deployments/web", string(types.StrategicMergePatchType), baseFaults},
		{"json_patch_rollback", pkgactions.ActionDeploymentRollback, pkgactions.TargetRef{Namespace: "shop", Name: "web"}, json.RawMessage(`{"revision":1}`), http.MethodPatch, "/apis/apps/v1/namespaces/shop/deployments/web", string(types.JSONPatchType), baseFaults},
		{"cronjob_create_post", pkgactions.ActionCronJobTrigger, pkgactions.TargetRef{Namespace: "ops", Name: "nightly"}, nil, http.MethodPost, "/apis/batch/v1/namespaces/ops/jobs", "", rewriteFaults},
		{"pod_eviction_post", pkgactions.ActionPodEvict, pkgactions.TargetRef{Namespace: "shop", Name: "web-1"}, nil, http.MethodPost, "/api/v1/namespaces/shop/pods/web-1/eviction", "", evictFaults},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			def, ok := eng.Lookup(tc.actionID)
			if !ok {
				t.Fatalf("missing action %s", tc.actionID)
			}
			for _, fault := range tc.faults {
				t.Run(fault.name, func(t *testing.T) {
					var writeCount, redirectCount atomic.Int32
					var gotContentType string

					dyn, typed := newRealSingleAttemptClients(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if r.URL.Path == "/redirected" {
							redirectCount.Add(1)
							writeJSONResponse(w, http.StatusOK, nil, testDeploymentObj("99", 5))
							return
						}
						switch {
						case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/shop/deployments/web":
							writeJSONResponse(w, http.StatusOK, nil, testDeploymentObj("10", 2))
						case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/shop/replicasets":
							writeJSONResponse(w, http.StatusOK, nil, testReplicaSetListObj())
						case r.Method == http.MethodGet && r.URL.Path == "/apis/batch/v1/namespaces/ops/cronjobs/nightly":
							writeJSONResponse(w, http.StatusOK, nil, testCronJobObj())
						case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/apis/batch/v1/namespaces/ops/jobs/"):
							writeJSONResponse(w, http.StatusNotFound, nil, statusBody(404, metav1.StatusReasonNotFound, "not found", nil))
						case r.Method == http.MethodGet && r.URL.Path == "/api/v1/nodes/worker-1":
							writeJSONResponse(w, http.StatusOK, nil, testNodeObj("31", false))
						case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/shop/pods/web-1":
							writeJSONResponse(w, http.StatusOK, nil, testEvictablePodObj())
						case r.Method == http.MethodGet && r.URL.Path == "/apis/policy/v1/namespaces/shop/poddisruptionbudgets":
							writeJSONResponse(w, http.StatusOK, nil, policyv1.PodDisruptionBudgetList{TypeMeta: metav1.TypeMeta{APIVersion: "policy/v1", Kind: "PodDisruptionBudgetList"}})
						case r.Method == tc.wantMethod && r.URL.Path == tc.wantPath:
							writeCount.Add(1)
							gotContentType = r.Header.Get("Content-Type")
							_, _ = io.ReadAll(r.Body)
							writeJSONResponse(w, fault.status, fault.headers, fault.body)
						default:
							t.Errorf("unexpected K8s request: %s %s", r.Method, r.URL.Path)
							w.WriteHeader(http.StatusInternalServerError)
						}
					}))

					call := ActionCall{Client: dyn, TypedClient: typed, Caller: pkgactions.CallerIdentity{User: "alice", Groups: []string{"ops"}}, Now: fixedNow}
					prev, prevErr := eng.Preview(context.Background(), def, call, pkgactions.PreviewRequest{Target: tc.target, Parameters: tc.params})
					if prevErr != nil {
						t.Fatalf("Preview: %+v", prevErr)
					}

					execID := "exec-12345678"
					resp, _, auditOutcome, execErr := eng.Execute(context.Background(), def, call, pkgactions.ExecuteRequest{
						ExecutionID: execID, Target: tc.target, Parameters: tc.params, FromPreview: &prev.FromPreview,
					})
					if resp != nil || execErr == nil {
						t.Fatalf("Execute = (%+v, %+v), want error", resp, execErr)
					}
					if writeCount.Load() != 1 || redirectCount.Load() != 0 {
						t.Fatalf("writeCount=%d redirectCount=%d, want 1/0", writeCount.Load(), redirectCount.Load())
					}
					if tc.wantContentType != "" && !strings.HasPrefix(gotContentType, tc.wantContentType) {
						t.Fatalf("Content-Type = %q, want prefix %q", gotContentType, tc.wantContentType)
					}
					assertActionErr(t, auditOutcome, execErr, fault.wantStatus, fault.wantCode, fault.wantRetry, fault.wantDispatch, fault.wantAudit)
					if execErr.ExecutionID != execID {
						t.Fatalf("ExecutionID = %q, want %q", execErr.ExecutionID, execID)
					}
				})
			}
		})
	}
}

func TestExecuteKeepsGuardedConflictRetryAndReadRetryDuringDispatch(t *testing.T) {
	eng := NewDefaultEngine()
	fixedNow := time.Date(2026, 4, 15, 12, 0, 0, 0, time.UTC)

	t.Run("engine still performs single guarded conflict retry with fresh RV", func(t *testing.T) {
		var patchCount, getCount atomic.Int32
		var seenRVs []string

		dyn, typed := newRealSingleAttemptClients(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/shop/deployments/web":
				rv := "10"
				if getCount.Add(1) >= 3 {
					rv = "11"
				}
				writeJSONResponse(w, http.StatusOK, nil, testDeploymentObj(rv, 2))
			case r.Method == http.MethodPatch && r.URL.Path == "/apis/apps/v1/namespaces/shop/deployments/web":
				var patch map[string]any
				_ = json.NewDecoder(r.Body).Decode(&patch)
				if meta, ok := patch["metadata"].(map[string]any); ok {
					if rv, ok := meta["resourceVersion"].(string); ok {
						seenRVs = append(seenRVs, rv)
					}
				}
				if patchCount.Add(1) == 1 {
					writeJSONResponse(w, http.StatusConflict, nil, statusBody(409, metav1.StatusReasonConflict, "rv mismatch", nil))
					return
				}
				writeJSONResponse(w, http.StatusOK, nil, testDeploymentObj("12", 5))
			default:
				t.Errorf("unexpected K8s request: %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusInternalServerError)
			}
		}))

		def, _ := eng.Lookup(pkgactions.ActionDeploymentScale)
		call := ActionCall{Client: dyn, TypedClient: typed, Caller: pkgactions.CallerIdentity{User: "alice"}, Now: fixedNow}
		target := pkgactions.TargetRef{Namespace: "shop", Name: "web"}
		params := json.RawMessage(`{"replicas":5}`)

		prev, prevErr := eng.Preview(context.Background(), def, call, pkgactions.PreviewRequest{Target: target, Parameters: params})
		if prevErr != nil {
			t.Fatalf("Preview: %+v", prevErr)
		}
		resp, status, auditOutcome, execErr := eng.Execute(context.Background(), def, call, pkgactions.ExecuteRequest{
			ExecutionID: "exec-conflict-1", Target: target, Parameters: params, FromPreview: &prev.FromPreview,
		})
		if execErr != nil || status != http.StatusOK || resp == nil || resp.Outcome != pkgactions.OutcomeApplied || auditOutcome != "applied" {
			t.Fatalf("Execute = (%+v, %d, %q, %+v), want applied", resp, status, auditOutcome, execErr)
		}
		if patchCount.Load() != 2 || len(seenRVs) != 2 || seenRVs[0] != "10" || seenRVs[1] != "11" {
			t.Fatalf("patchCount=%d seenRVs=%v, want 2 / [10 11]", patchCount.Load(), seenRVs)
		}
	})

	t.Run("CronJob AlreadyExists recovery GET inside Dispatch still uses normal read retry", func(t *testing.T) {
		def, _ := eng.Lookup(pkgactions.ActionCronJobTrigger)
		target := pkgactions.TargetRef{Namespace: "ops", Name: "nightly"}
		execID := "exec-cj-replay-1"
		jobName := k8score.DeriveCronJobTriggerJobName("ops", "nightly", execID)
		jobPath := "/apis/batch/v1/namespaces/ops/jobs/" + jobName

		var postCount, jobGetCount atomic.Int32
		var provenance string

		dyn, typed := newRealSingleAttemptClients(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/apis/batch/v1/namespaces/ops/cronjobs/nightly":
				writeJSONResponse(w, http.StatusOK, nil, testCronJobObj())
			case r.Method == http.MethodGet && r.URL.Path == jobPath:
				switch jobGetCount.Add(1) {
				case 1:
					writeJSONResponse(w, http.StatusNotFound, nil, statusBody(404, metav1.StatusReasonNotFound, "not found", nil))
				case 2:
					writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"Retry-After": "0"},
						statusBody(503, metav1.StatusReasonServiceUnavailable, "transient", nil))
				default:
					writeJSONResponse(w, http.StatusOK, nil, map[string]any{
						"apiVersion": "batch/v1", "kind": "Job",
						"metadata": map[string]any{
							"name": jobName, "namespace": "ops", "uid": "job-uid-1", "resourceVersion": "33",
							"annotations":     map[string]any{ExecutionIDAnnotation: execID, ActionProvenanceAnnotation: provenance},
							"ownerReferences": []any{map[string]any{"apiVersion": "batch/v1", "kind": "CronJob", "name": "nightly", "uid": "cj-uid-1", "controller": true}},
						},
					})
				}
			case r.Method == http.MethodPost && r.URL.Path == "/apis/batch/v1/namespaces/ops/jobs":
				postCount.Add(1)
				writeJSONResponse(w, http.StatusConflict, nil, statusBody(409, metav1.StatusReasonAlreadyExists, "already exists", nil))
			default:
				t.Errorf("unexpected K8s request: %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusInternalServerError)
			}
		}))

		call := ActionCall{Client: dyn, TypedClient: typed, Caller: pkgactions.CallerIdentity{User: "alice"}, Now: fixedNow}
		prev, prevErr := eng.Preview(context.Background(), def, call, pkgactions.PreviewRequest{Target: target})
		if prevErr != nil {
			t.Fatalf("Preview: %+v", prevErr)
		}
		provenance = ActionProvenance(def.ID, "cj-uid-1", prev.FromPreview.Digest)

		resp, status, auditOutcome, execErr := eng.Execute(context.Background(), def, call, pkgactions.ExecuteRequest{
			ExecutionID: execID, Target: target, FromPreview: &prev.FromPreview,
		})
		if execErr != nil || status != http.StatusOK || resp == nil || resp.Outcome != pkgactions.OutcomeApplied || auditOutcome != "replayed" {
			t.Fatalf("Execute = (%+v, %d, %q, %+v), want replayed applied", resp, status, auditOutcome, execErr)
		}
		if postCount.Load() != 1 || jobGetCount.Load() != 3 {
			t.Fatalf("postCount=%d jobGetCount=%d, want 1/3", postCount.Load(), jobGetCount.Load())
		}
	})
}

func TestExecuteDispatchUntypedErrorClassification(t *testing.T) {
	target := pkgactions.TargetRef{Namespace: "shop", Name: "web"}
	caller := ActionCall{Caller: pkgactions.CallerIdentity{User: "alice"}}
	conflict := apierrors.NewConflict(schema.GroupResource{Group: "apps", Resource: "deployments"}, "web", errors.New("rv moved"))

	makePrepared := func(rv string) *PreparedAction {
		objRef := targetObjectRef("apps/v1", "Deployment", "shop", "web", "uid-1")
		changes := []pkgactions.Change{{Object: objRef, ChangeType: pkgactions.ChangeTypeUpdate, Deltas: []pkgactions.Delta{}}}
		return &PreparedAction{
			Target:        pkgactions.ResolvedTarget{Namespace: "shop", Name: "web", UID: "uid-1", APIVersion: "apps/v1"},
			Summary:       "scale web",
			Changes:       changes,
			Preconditions: []Precondition{{Object: objRef, Strategy: PreconditionResourceVersion, UID: "uid-1", ResourceVersion: rv}},
			DigestInput: DigestInput{
				Version: pkgactions.ContractVersion, ActionID: pkgactions.ActionDeploymentScale, ActionVersion: 1,
				Target:  DigestTarget{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "web", UID: "uid-1", APIVersion: "apps/v1"},
				Changes: changes,
			},
		}
	}

	setup := func(
		prepareFn func() (*PreparedAction, error),
		replayFn func() (EvidenceLookup, error),
		dispatchFn func(attempt int) (*ExecuteResult, error),
	) (*Engine, ActionDefinition, pkgactions.FromPreview, *int) {
		t.Helper()
		var dispatches int
		eng := NewEngine()
		if err := eng.Register(ActionDefinition{
			ID: pkgactions.ActionDeploymentScale, ActionVersion: 1, Scope: pkgactions.ScopeNamespaced,
			ValidateGuard: requireStrategyGuard(pkgactions.ActionDeploymentScale, PreconditionResourceVersion),
			Prepare:       func(context.Context, ActionCall, any) (*PreparedAction, error) { return prepareFn() },
			Replay: func(context.Context, ActionCall, string, []Precondition, string) (EvidenceLookup, error) {
				if replayFn == nil {
					return EvidenceLookup{}, nil
				}
				return replayFn()
			},
			Dispatch: func(context.Context, ActionCall, *PreparedAction, string, []Precondition, string) (*ExecuteResult, error) {
				dispatches++
				return dispatchFn(dispatches)
			},
		}); err != nil {
			t.Fatalf("Register: %v", err)
		}
		def, _ := eng.Lookup(pkgactions.ActionDeploymentScale)
		prev, prevErr := eng.Preview(context.Background(), def, caller, pkgactions.PreviewRequest{Target: target})
		if prevErr != nil {
			t.Fatalf("Preview: %+v", prevErr)
		}
		return eng, def, prev.FromPreview, &dispatches
	}

	t.Run("first dispatch untyped errors become dispatch_unknown without retry", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			err  error
		}{
			{"plain_error", errors.New("connection reset mid-write")},
			{"unwrapped_k8s_conflict", conflict},
		} {
			t.Run(tc.name, func(t *testing.T) {
				eng, def, fp, dispatches := setup(
					func() (*PreparedAction, error) { return makePrepared("10"), nil },
					nil,
					func(int) (*ExecuteResult, error) { return nil, tc.err },
				)
				resp, _, auditOutcome, execErr := eng.Execute(context.Background(), def, caller, pkgactions.ExecuteRequest{
					ExecutionID: "exec-a2-first", Target: target, FromPreview: &fp,
				})
				if resp != nil || *dispatches != 1 {
					t.Fatalf("resp=%+v dispatches=%d, want nil/1", resp, *dispatches)
				}
				assertActionErr(t, auditOutcome, execErr, http.StatusServiceUnavailable, pkgactions.ErrCodeDispatchUnknown, pkgactions.RetryNone, pkgactions.DispatchUnknown, "unknown")
				if execErr.ExecutionID != "exec-a2-first" || !errors.Is(execErr, tc.err) {
					t.Fatalf("execID=%q cause=%v", execErr.ExecutionID, execErr.Cause)
				}
			})
		}
	})

	t.Run("second dispatch untyped error becomes dispatch_unknown without extra retry", func(t *testing.T) {
		var prepares int
		secondErr := errors.New("broken pipe on retry")
		eng, def, fp, dispatches := setup(
			func() (*PreparedAction, error) {
				prepares++
				if prepares >= 3 {
					return makePrepared("11"), nil
				}
				return makePrepared("10"), nil
			},
			nil,
			func(attempt int) (*ExecuteResult, error) {
				if attempt == 1 {
					return nil, ClassifyRVGuardedWriteError(conflict, "Deployment shop/web")
				}
				return nil, secondErr
			},
		)
		resp, _, auditOutcome, execErr := eng.Execute(context.Background(), def, caller, pkgactions.ExecuteRequest{
			ExecutionID: "exec-a2-second", Target: target, FromPreview: &fp,
		})
		if resp != nil || *dispatches != 2 {
			t.Fatalf("resp=%+v dispatches=%d, want nil/2", resp, *dispatches)
		}
		assertActionErr(t, auditOutcome, execErr, http.StatusServiceUnavailable, pkgactions.ErrCodeDispatchUnknown, pkgactions.RetryNone, pkgactions.DispatchUnknown, "unknown")
		if execErr.ExecutionID != "exec-a2-second" || !errors.Is(execErr, secondErr) {
			t.Fatalf("execID=%q cause=%v", execErr.ExecutionID, execErr.Cause)
		}
	})

	t.Run("wrapped typed *Error preserved on both dispatch attempts", func(t *testing.T) {
		eng, def, fp, _ := setup(
			func() (*PreparedAction, error) { return makePrepared("10"), nil },
			nil,
			func(int) (*ExecuteResult, error) { return nil, fmt.Errorf("wrap: %w", ErrForbidden("denied", nil)) },
		)
		_, _, audit1, err1 := eng.Execute(context.Background(), def, caller, pkgactions.ExecuteRequest{
			ExecutionID: "exec-a2-typed-1", Target: target, FromPreview: &fp,
		})
		assertActionErr(t, audit1, err1, http.StatusForbidden, pkgactions.ErrCodeForbidden, pkgactions.RetryNone, pkgactions.DispatchNotDispatched, "rejected")

		var prepares int
		eng2, def2, fp2, dispatches2 := setup(
			func() (*PreparedAction, error) {
				prepares++
				if prepares >= 3 {
					return makePrepared("11"), nil
				}
				return makePrepared("10"), nil
			},
			nil,
			func(attempt int) (*ExecuteResult, error) {
				if attempt == 1 {
					return nil, fmt.Errorf("attempt 1: %w", ClassifyRVGuardedWriteError(conflict, "Deployment shop/web"))
				}
				return nil, fmt.Errorf("attempt 2: %w", ErrTargetNotFound("gone", nil))
			},
		)
		_, _, audit2, err2 := eng2.Execute(context.Background(), def2, caller, pkgactions.ExecuteRequest{
			ExecutionID: "exec-a2-typed-2", Target: target, FromPreview: &fp2,
		})
		if *dispatches2 != 2 {
			t.Fatalf("dispatches = %d, want 2", *dispatches2)
		}
		assertActionErr(t, audit2, err2, http.StatusNotFound, pkgactions.ErrCodeTargetNotFound, pkgactions.RetryNone, pkgactions.DispatchNotDispatched, "rejected")
	})

	t.Run("read, prepare, and observe keep asActionError temporarily_unavailable", func(t *testing.T) {
		var failPrepare, failReplay bool
		eng, def, fp, _ := setup(
			func() (*PreparedAction, error) {
				if failPrepare {
					return nil, errors.New("prepare hiccup")
				}
				return makePrepared("10"), nil
			},
			func() (EvidenceLookup, error) {
				if failReplay {
					return EvidenceLookup{}, errors.New("replay hiccup")
				}
				return EvidenceLookup{}, nil
			},
			func(int) (*ExecuteResult, error) { return &ExecuteResult{Outcome: pkgactions.OutcomeApplied}, nil },
		)

		failPrepare = true
		_, prevErr := eng.Preview(context.Background(), def, ActionCall{}, pkgactions.PreviewRequest{Target: target})
		assertActionErr(t, prevErr.AuditOutcome, prevErr, http.StatusServiceUnavailable, pkgactions.ErrCodeTemporarilyUnavailable, pkgactions.RetryLater, pkgactions.DispatchNotDispatched, "no-write")

		_, _, execAudit, execErr := eng.Execute(context.Background(), def, ActionCall{}, pkgactions.ExecuteRequest{
			ExecutionID: "exec-prep-err", Target: target, FromPreview: &fp,
		})
		assertActionErr(t, execAudit, execErr, http.StatusServiceUnavailable, pkgactions.ErrCodeTemporarilyUnavailable, pkgactions.RetryLater, pkgactions.DispatchNotDispatched, "no-write")

		failPrepare = false
		failReplay = true
		_, _, replayAudit, replayErr := eng.Execute(context.Background(), def, ActionCall{}, pkgactions.ExecuteRequest{
			ExecutionID: "exec-replay-err", Target: target, FromPreview: &fp,
		})
		assertActionErr(t, replayAudit, replayErr, http.StatusServiceUnavailable, pkgactions.ErrCodeTemporarilyUnavailable, pkgactions.RetryLater, pkgactions.DispatchNotDispatched, "no-write")

		_, obsErr := eng.Observe(context.Background(), def, ActionCall{}, pkgactions.ObserveRequest{
			ExecutionID: "exec-obs-err", Target: target, FromPreview: &fp,
		})
		assertActionErr(t, obsErr.AuditOutcome, obsErr, http.StatusServiceUnavailable, pkgactions.ErrCodeTemporarilyUnavailable, pkgactions.RetryLater, pkgactions.DispatchNotDispatched, "no-write")
	})
}

// A drain retries refused evictions until its deadline, so it is checked apart from
// the single-write actions above. Only refusals proven by a PodDisruptionBudget
// cause make the drain partial; every other eviction failure stays unknown.
func TestExecuteNodeDrainEvictionFaultsOverRealHTTP(t *testing.T) {
	shortenNodeDrainTimeout(t)
	eng := NewDefaultEngine()
	def, ok := eng.Lookup(pkgactions.ActionNodeDrain)
	if !ok {
		t.Fatalf("missing action %s", pkgactions.ActionNodeDrain)
	}
	retryHeaders := map[string]string{"Retry-After": "1"}
	pdbCause := &metav1.StatusDetails{Causes: []metav1.StatusCause{{Type: policyv1.DisruptionBudgetCause, Message: "secret-budget needs 2 healthy pods"}}}
	for _, fault := range []struct {
		name         string
		status       int
		headers      map[string]string
		body         any
		wantCode     pkgactions.ErrorCode
		wantRetry    pkgactions.RetryPolicy
		wantDispatch pkgactions.DispatchState
		wantAudit    string
	}{
		{"503", http.StatusServiceUnavailable, retryHeaders, statusBody(503, metav1.StatusReasonServiceUnavailable, "unavailable", nil),
			pkgactions.ErrCodeDispatchUnknown, pkgactions.RetryNone, pkgactions.DispatchUnknown, "unknown"},
		{"429_without_budget_cause", http.StatusTooManyRequests, retryHeaders, statusBody(429, metav1.StatusReasonTooManyRequests, "rate limited", nil),
			pkgactions.ErrCodeDispatchUnknown, pkgactions.RetryNone, pkgactions.DispatchUnknown, "unknown"},
		{"403_with_budget_cause", http.StatusForbidden, nil, statusBody(403, metav1.StatusReasonForbidden, "denied", pdbCause),
			pkgactions.ErrCodeDispatchUnknown, pkgactions.RetryNone, pkgactions.DispatchUnknown, "unknown"},
		{"503_with_pdb_429_body", http.StatusServiceUnavailable, retryHeaders, statusBody(429, metav1.StatusReasonTooManyRequests, "Cannot evict pod as it would violate the pod's disruption budget.", pdbCause),
			pkgactions.ErrCodeDispatchUnknown, pkgactions.RetryNone, pkgactions.DispatchUnknown, "unknown"},
		{"200_without_status_success", http.StatusOK, nil, map[string]any{},
			pkgactions.ErrCodeDispatchUnknown, pkgactions.RetryNone, pkgactions.DispatchUnknown, "unknown"},
		{"307_redirect", http.StatusTemporaryRedirect, map[string]string{"Location": "http://apiserver.test/redirected"}, nil,
			pkgactions.ErrCodeDispatchUnknown, pkgactions.RetryNone, pkgactions.DispatchUnknown, "unknown"},
		{"pdb_429", http.StatusTooManyRequests, retryHeaders, statusBody(429, metav1.StatusReasonTooManyRequests, "Cannot evict pod as it would violate the pod's disruption budget.", pdbCause),
			pkgactions.ErrCodePartiallyApplied, pkgactions.RetryReapprove, pkgactions.DispatchPartial, "partial"},
	} {
		t.Run(fault.name, func(t *testing.T) {
			var evictions, redirects atomic.Int32
			dyn, typed := newRealSingleAttemptClients(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/redirected":
					redirects.Add(1)
					writeJSONResponse(w, http.StatusOK, nil, statusBody(201, "", "", nil))
				case r.Method == http.MethodGet && r.URL.Path == "/api/v1/nodes/worker-1":
					writeJSONResponse(w, http.StatusOK, nil, testNodeObj("31", false))
				case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/nodes/worker-1":
					writeJSONResponse(w, http.StatusOK, nil, testNodeObj("32", true))
				case r.Method == http.MethodGet && r.URL.Path == "/api/v1/pods":
					writeJSONResponse(w, http.StatusOK, nil, corev1.PodList{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PodList"}, Items: []corev1.Pod{testEvictablePodObj()}})
				case r.Method == http.MethodGet && r.URL.Path == "/apis/policy/v1/namespaces/shop/poddisruptionbudgets":
					writeJSONResponse(w, http.StatusOK, nil, policyv1.PodDisruptionBudgetList{TypeMeta: metav1.TypeMeta{APIVersion: "policy/v1", Kind: "PodDisruptionBudgetList"}})
				case r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces/shop/pods/web-1/eviction":
					evictions.Add(1)
					_, _ = io.ReadAll(r.Body)
					writeJSONResponse(w, fault.status, fault.headers, fault.body)
				default:
					t.Errorf("unexpected K8s request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusInternalServerError)
				}
			}))
			call := ActionCall{Client: dyn, TypedClient: typed, Caller: pkgactions.CallerIdentity{User: "alice"}}
			target := pkgactions.TargetRef{Name: "worker-1"}
			prev, prevErr := eng.Preview(context.Background(), def, call, pkgactions.PreviewRequest{Target: target})
			if prevErr != nil {
				t.Fatalf("Preview: %+v", prevErr)
			}
			resp, _, auditOutcome, execErr := eng.Execute(context.Background(), def, call, pkgactions.ExecuteRequest{
				ExecutionID: "exec-12345678", Target: target, FromPreview: &prev.FromPreview,
			})
			if resp != nil {
				t.Fatalf("Execute = %+v, want error", resp)
			}
			if evictions.Load() == 0 || redirects.Load() != 0 {
				t.Fatalf("evictions=%d redirects=%d, want at least one eviction and no redirect", evictions.Load(), redirects.Load())
			}
			assertActionErr(t, auditOutcome, execErr, http.StatusServiceUnavailable, fault.wantCode, fault.wantRetry, fault.wantDispatch, fault.wantAudit)
			wire := execErr.Response()
			if wire.Retry != fault.wantRetry || wire.ExecutionID != "exec-12345678" {
				t.Fatalf("wire envelope = %+v", wire)
			}
			if fault.wantDispatch != pkgactions.DispatchPartial {
				if wire.Partial != nil {
					t.Fatalf("an unknown result must not carry a partial block: %+v", wire.Partial)
				}
				return
			}
			want := &pkgactions.PartialOutcome{
				Remaining:      []pkgactions.RemainingObject{{Object: pkgactions.ObjectRef{APIVersion: "v1", Kind: "Pod", Namespace: "shop", Name: "web-1", UID: "pod-uid-1"}, State: pkgactions.RemainingPDBBlocked}},
				RemainingTotal: 1,
			}
			if !reflect.DeepEqual(wire.Partial, want) {
				t.Fatalf("partial = %+v, want %+v", wire.Partial, want)
			}
			if encoded, _ := json.Marshal(wire); strings.Contains(string(encoded), "secret-budget") {
				t.Fatalf("envelope exposes the Kubernetes error: %s", encoded)
			}
		})
	}
}
