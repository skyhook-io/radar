package resourceactions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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
	hc, err := k8score.SingleAttemptWriteHTTPClientFor(cfg)
	if err != nil {
		t.Fatalf("SingleAttemptWriteHTTPClientFor: %v", err)
	}
	dyn, err := dynamic.NewForConfigAndClient(cfg, hc)
	if err != nil {
		t.Fatalf("dynamic.NewForConfigAndClient: %v", err)
	}
	typed, err := kubernetes.NewForConfigAndClient(cfg, hc)
	if err != nil {
		t.Fatalf("kubernetes.NewForConfigAndClient: %v", err)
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
		Status:   metav1.StatusFailure,
		Code:     code,
		Reason:   reason,
		Message:  msg,
		Details:  details,
	}
}

func testDeploymentObj(rv string, replicas int64, image string) map[string]any {
	return map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]any{
			"name":            "web",
			"namespace":       "shop",
			"uid":             "dep-uid-1",
			"resourceVersion": rv,
			"generation":      int64(2),
			"annotations": map[string]any{
				"deployment.kubernetes.io/revision": "2",
				"kubernetes.io/change-cause":        "deploy v2",
			},
		},
		"spec": map[string]any{
			"replicas": replicas,
			"template": map[string]any{
				"metadata": map[string]any{
					"labels": map[string]any{"app": "web"},
				},
				"spec": map[string]any{
					"containers": []any{
						map[string]any{"name": "app", "image": image},
					},
				},
			},
		},
	}
}

func testReplicaSetListObj() map[string]any {
	return map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "ReplicaSetList",
		"items": []any{
			map[string]any{
				"apiVersion": "apps/v1",
				"kind":       "ReplicaSet",
				"metadata": map[string]any{
					"name":      "web-rev1",
					"namespace": "shop",
					"uid":       "rs-uid-1",
					"annotations": map[string]any{
						"deployment.kubernetes.io/revision": "1",
						"kubernetes.io/change-cause":        "deploy v1",
					},
					"ownerReferences": []any{
						map[string]any{
							"apiVersion": "apps/v1",
							"kind":       "Deployment",
							"name":       "web",
							"uid":        "dep-uid-1",
							"controller": true,
						},
					},
				},
				"spec": map[string]any{
					"template": map[string]any{
						"metadata": map[string]any{
							"labels": map[string]any{"app": "web", "pod-template-hash": "abc123"},
						},
						"spec": map[string]any{
							"containers": []any{
								map[string]any{"name": "app", "image": "app:v1"},
							},
						},
					},
				},
			},
		},
	}
}

func testCronJobObj() map[string]any {
	return map[string]any{
		"apiVersion": "batch/v1",
		"kind":       "CronJob",
		"metadata": map[string]any{
			"name":            "nightly",
			"namespace":       "ops",
			"uid":             "cj-uid-1",
			"resourceVersion": "11",
		},
		"spec": map[string]any{
			"schedule": "0 * * * *",
			"jobTemplate": map[string]any{
				"spec": map[string]any{
					"template": map[string]any{
						"spec": map[string]any{
							"restartPolicy": "Never",
							"containers": []any{
								map[string]any{"name": "job", "image": "busybox:1.36"},
							},
						},
					},
				},
			},
		},
	}
}

func testEvictablePodObj() corev1.Pod {
	isCtrl := true
	return corev1.Pod{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: metav1.ObjectMeta{
			Name:            "web-1",
			Namespace:       "shop",
			UID:             "pod-uid-1",
			ResourceVersion: "21",
			Labels:          map[string]string{"app": "web"},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "ReplicaSet",
				Name:       "web-rs",
				UID:        "rs-uid-1",
				Controller: &isCtrl,
			}},
		},
		Spec:   corev1.PodSpec{NodeName: "node-1"},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
}

func assertDispatchUnknown(t *testing.T, auditOutcome string, actionErr *Error) {
	t.Helper()
	if actionErr == nil {
		t.Fatal("expected *Error, got nil")
	}
	if actionErr.Status != http.StatusServiceUnavailable ||
		actionErr.Code != pkgactions.ErrCodeDispatchUnknown ||
		actionErr.Retry != pkgactions.RetryNone ||
		actionErr.Dispatch != pkgactions.DispatchUnknown ||
		auditOutcome != "unknown" {
		t.Fatalf("got status=%d code=%q retry=%q dispatch=%q audit=%q, want 503 dispatch_unknown none unknown unknown",
			actionErr.Status, actionErr.Code, actionErr.Retry, actionErr.Dispatch, auditOutcome)
	}
}

func TestExecuteDispatchSafetyAcrossRepresentativeActions(t *testing.T) {
	eng := NewDefaultEngine()
	fixedNow := time.Date(2026, 4, 15, 12, 0, 0, 0, time.UTC)

	type writeFault struct {
		name             string
		status           int
		headers          map[string]string
		body             any
		wantStatus       int
		wantCode         pkgactions.ErrorCode
		wantRetry        pkgactions.RetryPolicy
		wantDispatch     pkgactions.DispatchState
		wantAuditOutcome string
	}

	standardFaults := []writeFault{
		{
			name:             "503_retry_after",
			status:           http.StatusServiceUnavailable,
			headers:          map[string]string{"Retry-After": "1"},
			body:             statusBody(503, metav1.StatusReasonServiceUnavailable, "backend unavailable", nil),
			wantStatus:       http.StatusServiceUnavailable,
			wantCode:         pkgactions.ErrCodeDispatchUnknown,
			wantRetry:        pkgactions.RetryNone,
			wantDispatch:     pkgactions.DispatchUnknown,
			wantAuditOutcome: "unknown",
		},
		{
			name:             "429_retry_after",
			status:           http.StatusTooManyRequests,
			headers:          map[string]string{"Retry-After": "1"},
			body:             statusBody(429, metav1.StatusReasonTooManyRequests, "rate limited", nil),
			wantStatus:       http.StatusServiceUnavailable,
			wantCode:         pkgactions.ErrCodeDispatchUnknown,
			wantRetry:        pkgactions.RetryNone,
			wantDispatch:     pkgactions.DispatchUnknown,
			wantAuditOutcome: "unknown",
		},
		{
			name:             "307_redirect",
			status:           http.StatusTemporaryRedirect,
			headers:          map[string]string{"Location": "http://apiserver.test/redirected"},
			wantStatus:       http.StatusServiceUnavailable,
			wantCode:         pkgactions.ErrCodeDispatchUnknown,
			wantRetry:        pkgactions.RetryNone,
			wantDispatch:     pkgactions.DispatchUnknown,
			wantAuditOutcome: "unknown",
		},
		{
			name:             "308_redirect",
			status:           http.StatusPermanentRedirect,
			headers:          map[string]string{"Location": "http://apiserver.test/redirected"},
			wantStatus:       http.StatusServiceUnavailable,
			wantCode:         pkgactions.ErrCodeDispatchUnknown,
			wantRetry:        pkgactions.RetryNone,
			wantDispatch:     pkgactions.DispatchUnknown,
			wantAuditOutcome: "unknown",
		},
	}

	pdbCause := &metav1.StatusDetails{Causes: []metav1.StatusCause{{Type: policyv1.DisruptionBudgetCause, Message: "budget blocked"}}}
	evictFaults := append(append([]writeFault(nil), standardFaults...), writeFault{
		name:             "pdb_429_retry_after",
		status:           http.StatusTooManyRequests,
		headers:          map[string]string{"Retry-After": "1"},
		body:             statusBody(429, metav1.StatusReasonTooManyRequests, "Cannot evict pod as it would violate the pod's disruption budget.", pdbCause),
		wantStatus:       http.StatusTooManyRequests,
		wantCode:         pkgactions.ErrCodeTemporarilyUnavailable,
		wantRetry:        pkgactions.RetryLater,
		wantDispatch:     pkgactions.DispatchNotDispatched,
		wantAuditOutcome: "no-write",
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
		{
			name:            "merge_patch_scale",
			actionID:        pkgactions.ActionDeploymentScale,
			target:          pkgactions.TargetRef{Namespace: "shop", Name: "web"},
			params:          json.RawMessage(`{"replicas":5}`),
			wantMethod:      http.MethodPatch,
			wantPath:        "/apis/apps/v1/namespaces/shop/deployments/web",
			wantContentType: string(types.MergePatchType),
			faults:          standardFaults,
		},
		{
			name:            "merge_patch_restart",
			actionID:        pkgactions.ActionDeploymentRestart,
			target:          pkgactions.TargetRef{Namespace: "shop", Name: "web"},
			wantMethod:      http.MethodPatch,
			wantPath:        "/apis/apps/v1/namespaces/shop/deployments/web",
			wantContentType: string(types.MergePatchType),
			faults:          standardFaults,
		},
		{
			name:            "json_patch_rollback",
			actionID:        pkgactions.ActionDeploymentRollback,
			target:          pkgactions.TargetRef{Namespace: "shop", Name: "web"},
			params:          json.RawMessage(`{"revision":1}`),
			wantMethod:      http.MethodPatch,
			wantPath:        "/apis/apps/v1/namespaces/shop/deployments/web",
			wantContentType: string(types.JSONPatchType),
			faults:          standardFaults,
		},
		{
			name:       "cronjob_create_post",
			actionID:   pkgactions.ActionCronJobTrigger,
			target:     pkgactions.TargetRef{Namespace: "ops", Name: "nightly"},
			wantMethod: http.MethodPost,
			wantPath:   "/apis/batch/v1/namespaces/ops/jobs",
			faults:     standardFaults,
		},
		{
			name:       "pod_eviction_post",
			actionID:   pkgactions.ActionPodEvict,
			target:     pkgactions.TargetRef{Namespace: "shop", Name: "web-1"},
			wantMethod: http.MethodPost,
			wantPath:   "/api/v1/namespaces/shop/pods/web-1/eviction",
			faults:     evictFaults,
		},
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

					handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if r.URL.Path == "/redirected" {
							redirectCount.Add(1)
							writeJSONResponse(w, http.StatusOK, nil, testDeploymentObj("99", 5, "app:v2"))
							return
						}
						switch {
						case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/shop/deployments/web":
							writeJSONResponse(w, http.StatusOK, nil, testDeploymentObj("10", 2, "app:v2"))
						case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/shop/replicasets":
							writeJSONResponse(w, http.StatusOK, nil, testReplicaSetListObj())
						case r.Method == http.MethodGet && r.URL.Path == "/apis/batch/v1/namespaces/ops/cronjobs/nightly":
							writeJSONResponse(w, http.StatusOK, nil, testCronJobObj())
						case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/apis/batch/v1/namespaces/ops/jobs/"):
							writeJSONResponse(w, http.StatusNotFound, nil, statusBody(404, metav1.StatusReasonNotFound, "not found", nil))
						case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/shop/pods/web-1":
							writeJSONResponse(w, http.StatusOK, nil, testEvictablePodObj())
						case r.Method == http.MethodGet && r.URL.Path == "/apis/policy/v1/namespaces/shop/poddisruptionbudgets":
							writeJSONResponse(w, http.StatusOK, nil, policyv1.PodDisruptionBudgetList{
								TypeMeta: metav1.TypeMeta{APIVersion: "policy/v1", Kind: "PodDisruptionBudgetList"},
							})
						case r.Method == tc.wantMethod && r.URL.Path == tc.wantPath:
							writeCount.Add(1)
							gotContentType = r.Header.Get("Content-Type")
							_, _ = io.ReadAll(r.Body)
							writeJSONResponse(w, fault.status, fault.headers, fault.body)
						default:
							t.Errorf("unexpected K8s request: %s %s", r.Method, r.URL.Path)
							w.WriteHeader(http.StatusInternalServerError)
						}
					})

					dyn, typed := newRealSingleAttemptClients(t, handler)
					call := ActionCall{
						Client:      dyn,
						TypedClient: typed,
						Caller:      pkgactions.CallerIdentity{User: "alice", Groups: []string{"ops"}},
						Now:         fixedNow,
					}

					prev, prevErr := eng.Preview(context.Background(), def, call, pkgactions.PreviewRequest{
						Target:     tc.target,
						Parameters: tc.params,
					})
					if prevErr != nil {
						t.Fatalf("Preview failed: %+v", prevErr)
					}

					execID := "exec-12345678"
					resp, _, auditOutcome, execErr := eng.Execute(context.Background(), def, call, pkgactions.ExecuteRequest{
						ExecutionID: execID,
						Target:      tc.target,
						Parameters:  tc.params,
						FromPreview: &prev.FromPreview,
					})
					if resp != nil || execErr == nil {
						t.Fatalf("Execute = (%+v, %+v), want error", resp, execErr)
					}
					if writeCount.Load() != 1 {
						t.Fatalf("write attempts = %d, want 1", writeCount.Load())
					}
					if redirectCount.Load() != 0 {
						t.Fatalf("redirect target hits = %d, want 0", redirectCount.Load())
					}
					if tc.wantContentType != "" && !strings.HasPrefix(gotContentType, tc.wantContentType) {
						t.Fatalf("Content-Type = %q, want prefix %q", gotContentType, tc.wantContentType)
					}
					if execErr.Status != fault.wantStatus ||
						execErr.Code != fault.wantCode ||
						execErr.Retry != fault.wantRetry ||
						execErr.Dispatch != fault.wantDispatch ||
						auditOutcome != fault.wantAuditOutcome ||
						execErr.ExecutionID != execID {
						t.Fatalf("got status=%d code=%q retry=%q dispatch=%q audit=%q execID=%q, want %d %q %q %q %q %q",
							execErr.Status, execErr.Code, execErr.Retry, execErr.Dispatch, auditOutcome, execErr.ExecutionID,
							fault.wantStatus, fault.wantCode, fault.wantRetry, fault.wantDispatch, fault.wantAuditOutcome, execID)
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

		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/shop/deployments/web":
				rv := "10"
				if getCount.Add(1) >= 3 {
					rv = "11"
				}
				writeJSONResponse(w, http.StatusOK, nil, testDeploymentObj(rv, 2, "app:v2"))
			case r.Method == http.MethodPatch && r.URL.Path == "/apis/apps/v1/namespaces/shop/deployments/web":
				body, _ := io.ReadAll(r.Body)
				var patch map[string]any
				_ = json.Unmarshal(body, &patch)
				if meta, ok := patch["metadata"].(map[string]any); ok {
					if rv, ok := meta["resourceVersion"].(string); ok {
						seenRVs = append(seenRVs, rv)
					}
				}
				if patchCount.Add(1) == 1 {
					writeJSONResponse(w, http.StatusConflict, nil, statusBody(409, metav1.StatusReasonConflict, "rv mismatch", nil))
					return
				}
				writeJSONResponse(w, http.StatusOK, nil, testDeploymentObj("12", 5, "app:v2"))
			default:
				t.Errorf("unexpected K8s request: %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusInternalServerError)
			}
		})

		dyn, typed := newRealSingleAttemptClients(t, handler)
		def, _ := eng.Lookup(pkgactions.ActionDeploymentScale)
		call := ActionCall{Client: dyn, TypedClient: typed, Caller: pkgactions.CallerIdentity{User: "alice"}, Now: fixedNow}
		target := pkgactions.TargetRef{Namespace: "shop", Name: "web"}
		params := json.RawMessage(`{"replicas":5}`)

		prev, prevErr := eng.Preview(context.Background(), def, call, pkgactions.PreviewRequest{Target: target, Parameters: params})
		if prevErr != nil {
			t.Fatalf("Preview: %+v", prevErr)
		}
		resp, status, auditOutcome, execErr := eng.Execute(context.Background(), def, call, pkgactions.ExecuteRequest{
			ExecutionID: "exec-conflict-1",
			Target:      target,
			Parameters:  params,
			FromPreview: &prev.FromPreview,
		})
		if execErr != nil || status != http.StatusOK || resp == nil || resp.Outcome != pkgactions.OutcomeApplied || auditOutcome != "applied" {
			t.Fatalf("Execute = (%+v, %d, %q, %+v), want applied", resp, status, auditOutcome, execErr)
		}
		if patchCount.Load() != 2 {
			t.Fatalf("patchCount = %d, want 2 (1 initial + 1 guarded retry)", patchCount.Load())
		}
		if len(seenRVs) != 2 || seenRVs[0] != "10" || seenRVs[1] != "11" {
			t.Fatalf("seenRVs = %v, want [10 11]", seenRVs)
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

		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/apis/batch/v1/namespaces/ops/cronjobs/nightly":
				writeJSONResponse(w, http.StatusOK, nil, testCronJobObj())
			case r.Method == http.MethodGet && r.URL.Path == jobPath:
				n := jobGetCount.Add(1)
				if n == 1 {
					// Initial Replay check before Prepare: not found yet.
					writeJSONResponse(w, http.StatusNotFound, nil, statusBody(404, metav1.StatusReasonNotFound, "not found", nil))
					return
				}
				if n == 2 {
					// First GET inside Dispatch after AlreadyExists receives 503 + Retry-After: 0;
					// reads must remain unaffected by the dispatch write scope and retry.
					writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"Retry-After": "0"},
						statusBody(503, metav1.StatusReasonServiceUnavailable, "transient", nil))
					return
				}
				writeJSONResponse(w, http.StatusOK, nil, map[string]any{
					"apiVersion": "batch/v1",
					"kind":       "Job",
					"metadata": map[string]any{
						"name":            jobName,
						"namespace":       "ops",
						"uid":             "job-uid-1",
						"resourceVersion": "33",
						"annotations": map[string]any{
							ExecutionIDAnnotation:      execID,
							ActionProvenanceAnnotation: provenance,
						},
						"ownerReferences": []any{
							map[string]any{
								"apiVersion": "batch/v1",
								"kind":       "CronJob",
								"name":       "nightly",
								"uid":        "cj-uid-1",
								"controller": true,
							},
						},
					},
				})
			case r.Method == http.MethodPost && r.URL.Path == "/apis/batch/v1/namespaces/ops/jobs":
				postCount.Add(1)
				writeJSONResponse(w, http.StatusConflict, nil, statusBody(409, metav1.StatusReasonAlreadyExists, "already exists", nil))
			default:
				t.Errorf("unexpected K8s request: %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusInternalServerError)
			}
		})

		dyn, typed := newRealSingleAttemptClients(t, handler)
		call := ActionCall{Client: dyn, TypedClient: typed, Caller: pkgactions.CallerIdentity{User: "alice"}, Now: fixedNow}
		prev, prevErr := eng.Preview(context.Background(), def, call, pkgactions.PreviewRequest{Target: target})
		if prevErr != nil {
			t.Fatalf("Preview: %+v", prevErr)
		}
		provenance = ActionProvenance(def.ID, "cj-uid-1", prev.FromPreview.Digest)

		resp, status, auditOutcome, execErr := eng.Execute(context.Background(), def, call, pkgactions.ExecuteRequest{
			ExecutionID: execID,
			Target:      target,
			FromPreview: &prev.FromPreview,
		})
		if execErr != nil || status != http.StatusOK || resp == nil || resp.Outcome != pkgactions.OutcomeApplied || auditOutcome != "replayed" {
			t.Fatalf("Execute = (%+v, %d, %q, %+v), want replayed applied", resp, status, auditOutcome, execErr)
		}
		if postCount.Load() != 1 || jobGetCount.Load() != 3 {
			t.Fatalf("postCount=%d jobGetCount=%d, want 1/3 (initial replay miss + 503 read + retried read)", postCount.Load(), jobGetCount.Load())
		}
	})
}

func TestExecuteDispatchUntypedErrorClassification(t *testing.T) {
	newTestDef := func(
		prepareFn func(ctx context.Context, call ActionCall, params any) (*PreparedAction, error),
		replayFn func(ctx context.Context, call ActionCall, digest string, pres []Precondition, executionID string) (EvidenceLookup, error),
		dispatchFn func(ctx context.Context, call ActionCall, prepared *PreparedAction, digest string, pres []Precondition, executionID string) (*ExecuteResult, error),
	) (*Engine, ActionDefinition, pkgactions.PreviewResponse) {
		t.Helper()
		eng := NewEngine()
		def := ActionDefinition{
			ID:            pkgactions.ActionDeploymentScale,
			ActionVersion: 1,
			Scope:         pkgactions.ScopeNamespaced,
			ValidateGuard: requireStrategyGuard(pkgactions.ActionDeploymentScale, PreconditionResourceVersion),
			Prepare:       prepareFn,
			Replay:        replayFn,
			Dispatch:      dispatchFn,
		}
		if err := eng.Register(def); err != nil {
			t.Fatalf("Register: %v", err)
		}
		regDef, _ := eng.Lookup(pkgactions.ActionDeploymentScale)
		prev, prevErr := eng.Preview(context.Background(), regDef, ActionCall{Caller: pkgactions.CallerIdentity{User: "alice"}}, pkgactions.PreviewRequest{
			Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"},
		})
		if prevErr != nil {
			t.Fatalf("Preview: %+v", prevErr)
		}
		return eng, regDef, *prev
	}

	makePrepared := func(rv string) *PreparedAction {
		target := pkgactions.ResolvedTarget{Namespace: "shop", Name: "web", UID: "uid-1", APIVersion: "apps/v1"}
		objRef := targetObjectRef("apps/v1", "Deployment", "shop", "web", "uid-1")
		changes := []pkgactions.Change{{Object: objRef, ChangeType: pkgactions.ChangeTypeUpdate, Deltas: []pkgactions.Delta{}}}
		return &PreparedAction{
			Target:  target,
			Summary: "scale web",
			Changes: changes,
			Preconditions: []Precondition{{
				Object:          objRef,
				Strategy:        PreconditionResourceVersion,
				UID:             "uid-1",
				ResourceVersion: rv,
			}},
			DigestInput: DigestInput{
				Version:       pkgactions.ContractVersion,
				ActionID:      pkgactions.ActionDeploymentScale,
				ActionVersion: 1,
				Target:        DigestTarget{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "web", UID: "uid-1", APIVersion: "apps/v1"},
				Changes:       changes,
			},
		}
	}

	t.Run("first dispatch attempt untyped error becomes dispatch_unknown without retry", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			err  error
		}{
			{"plain_error", errors.New("connection reset mid-write")},
			{"unwrapped_k8s_conflict", apierrors.NewConflict(schema.GroupResource{Group: "apps", Resource: "deployments"}, "web", errors.New("rv conflict"))},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var dispatches int
				eng, def, prev := newTestDef(
					func(context.Context, ActionCall, any) (*PreparedAction, error) { return makePrepared("10"), nil },
					nil,
					func(context.Context, ActionCall, *PreparedAction, string, []Precondition, string) (*ExecuteResult, error) {
						dispatches++
						return nil, tc.err
					},
				)

				resp, _, auditOutcome, execErr := eng.Execute(context.Background(), def, ActionCall{Caller: pkgactions.CallerIdentity{User: "alice"}}, pkgactions.ExecuteRequest{
					ExecutionID: "exec-a2-first",
					Target:      pkgactions.TargetRef{Namespace: "shop", Name: "web"},
					FromPreview: &prev.FromPreview,
				})
				if resp != nil || dispatches != 1 {
					t.Fatalf("resp=%+v dispatches=%d, want nil/1", resp, dispatches)
				}
				assertDispatchUnknown(t, auditOutcome, execErr)
				if execErr.ExecutionID != "exec-a2-first" {
					t.Fatalf("ExecutionID = %q, want exec-a2-first", execErr.ExecutionID)
				}
				if !errors.Is(execErr, tc.err) {
					t.Fatalf("expected original error in cause chain, got %v", execErr.Cause)
				}
			})
		}
	})

	t.Run("second dispatch attempt untyped error becomes dispatch_unknown without extra retry", func(t *testing.T) {
		var prepares, dispatches int
		secondErr := errors.New("broken pipe on retry")
		eng, def, prev := newTestDef(
			func(context.Context, ActionCall, any) (*PreparedAction, error) {
				prepares++
				if prepares >= 3 {
					return makePrepared("11"), nil
				}
				return makePrepared("10"), nil
			},
			nil,
			func(context.Context, ActionCall, *PreparedAction, string, []Precondition, string) (*ExecuteResult, error) {
				dispatches++
				if dispatches == 1 {
					conflict := apierrors.NewConflict(schema.GroupResource{Group: "apps", Resource: "deployments"}, "web", errors.New("rv moved"))
					return nil, ClassifyRVGuardedWriteError(conflict, "Deployment shop/web")
				}
				return nil, secondErr
			},
		)

		resp, _, auditOutcome, execErr := eng.Execute(context.Background(), def, ActionCall{Caller: pkgactions.CallerIdentity{User: "alice"}}, pkgactions.ExecuteRequest{
			ExecutionID: "exec-a2-second",
			Target:      pkgactions.TargetRef{Namespace: "shop", Name: "web"},
			FromPreview: &prev.FromPreview,
		})
		if resp != nil || dispatches != 2 {
			t.Fatalf("resp=%+v dispatches=%d, want nil/2", resp, dispatches)
		}
		assertDispatchUnknown(t, auditOutcome, execErr)
		if execErr.ExecutionID != "exec-a2-second" || !errors.Is(execErr, secondErr) {
			t.Fatalf("execID=%q cause=%v", execErr.ExecutionID, execErr.Cause)
		}
	})

	t.Run("typed and wrapped *Error are preserved on both dispatch attempts", func(t *testing.T) {
		wrappedForbidden := fmt.Errorf("dispatch wrapper: %w", ErrForbidden("denied", nil))
		eng, def, prev := newTestDef(
			func(context.Context, ActionCall, any) (*PreparedAction, error) { return makePrepared("10"), nil },
			nil,
			func(context.Context, ActionCall, *PreparedAction, string, []Precondition, string) (*ExecuteResult, error) {
				return nil, wrappedForbidden
			},
		)

		_, _, auditOutcome, execErr := eng.Execute(context.Background(), def, ActionCall{Caller: pkgactions.CallerIdentity{User: "alice"}}, pkgactions.ExecuteRequest{
			ExecutionID: "exec-a2-typed",
			Target:      pkgactions.TargetRef{Namespace: "shop", Name: "web"},
			FromPreview: &prev.FromPreview,
		})
		if execErr == nil || execErr.Status != http.StatusForbidden || execErr.Code != pkgactions.ErrCodeForbidden || auditOutcome != "rejected" {
			t.Fatalf("got (%+v, audit=%q), want 403 forbidden rejected", execErr, auditOutcome)
		}

		// Wrapped guarded conflict on attempt 1 still triggers attempt 2 and preserves wrapped typed error on attempt 2.
		var prepares, dispatches int
		eng2, def2, prev2 := newTestDef(
			func(context.Context, ActionCall, any) (*PreparedAction, error) {
				prepares++
				if prepares >= 3 {
					return makePrepared("11"), nil
				}
				return makePrepared("10"), nil
			},
			nil,
			func(context.Context, ActionCall, *PreparedAction, string, []Precondition, string) (*ExecuteResult, error) {
				dispatches++
				if dispatches == 1 {
					conflict := apierrors.NewConflict(schema.GroupResource{Group: "apps", Resource: "deployments"}, "web", errors.New("rv moved"))
					return nil, fmt.Errorf("attempt 1: %w", ClassifyRVGuardedWriteError(conflict, "Deployment shop/web"))
				}
				return nil, fmt.Errorf("attempt 2: %w", ErrTargetNotFound("gone", nil))
			},
		)
		_, _, auditOutcome2, execErr2 := eng2.Execute(context.Background(), def2, ActionCall{Caller: pkgactions.CallerIdentity{User: "alice"}}, pkgactions.ExecuteRequest{
			ExecutionID: "exec-a2-typed-2",
			Target:      pkgactions.TargetRef{Namespace: "shop", Name: "web"},
			FromPreview: &prev2.FromPreview,
		})
		if dispatches != 2 || execErr2 == nil || execErr2.Status != http.StatusNotFound || execErr2.Code != pkgactions.ErrCodeTargetNotFound || auditOutcome2 != "rejected" {
			t.Fatalf("dispatches=%d err=%+v audit=%q, want 2 / 404 target_not_found / rejected", dispatches, execErr2, auditOutcome2)
		}
	})

	t.Run("read, prepare, replay, and observe keep asActionError temporarily_unavailable classification", func(t *testing.T) {
		var failPrepare, failReplay bool
		eng, def, prev := newTestDef(
			func(context.Context, ActionCall, any) (*PreparedAction, error) {
				if failPrepare {
					return nil, errors.New("prepare backend hiccup")
				}
				return makePrepared("10"), nil
			},
			func(context.Context, ActionCall, string, []Precondition, string) (EvidenceLookup, error) {
				if failReplay {
					return EvidenceLookup{}, errors.New("replay backend hiccup")
				}
				return EvidenceLookup{}, nil
			},
			func(context.Context, ActionCall, *PreparedAction, string, []Precondition, string) (*ExecuteResult, error) {
				return &ExecuteResult{Outcome: pkgactions.OutcomeApplied}, nil
			},
		)

		failPrepare = true
		if _, prevErr := eng.Preview(context.Background(), def, ActionCall{}, pkgactions.PreviewRequest{
			Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"},
		}); prevErr == nil || prevErr.Code != pkgactions.ErrCodeTemporarilyUnavailable || prevErr.Retry != pkgactions.RetryLater || prevErr.Dispatch != pkgactions.DispatchNotDispatched {
			t.Fatalf("Preview untyped error = %+v, want temporarily_unavailable/later/not_dispatched", prevErr)
		}

		if _, _, _, execErr := eng.Execute(context.Background(), def, ActionCall{}, pkgactions.ExecuteRequest{
			ExecutionID: "exec-prep-err",
			Target:      pkgactions.TargetRef{Namespace: "shop", Name: "web"},
			FromPreview: &prev.FromPreview,
		}); execErr == nil || execErr.Code != pkgactions.ErrCodeTemporarilyUnavailable || execErr.Retry != pkgactions.RetryLater || execErr.Dispatch != pkgactions.DispatchNotDispatched {
			t.Fatalf("Execute Prepare untyped error = %+v, want temporarily_unavailable/later/not_dispatched", execErr)
		}

		failPrepare = false
		failReplay = true
		if _, obsErr := eng.Observe(context.Background(), def, ActionCall{}, pkgactions.ObserveRequest{
			ExecutionID: "exec-obs-err",
			Target:      pkgactions.TargetRef{Namespace: "shop", Name: "web"},
			FromPreview: &prev.FromPreview,
		}); obsErr == nil || obsErr.Code != pkgactions.ErrCodeTemporarilyUnavailable || obsErr.Retry != pkgactions.RetryLater || obsErr.Dispatch != pkgactions.DispatchNotDispatched {
			t.Fatalf("Observe untyped error = %+v, want temporarily_unavailable/later/not_dispatched", obsErr)
		}
	})
}
