package resourceactions

import (
	"context"
	"errors"
	"net/http"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func TestClassifyJSONPatchWriteError(t *testing.T) {
	deployGVR := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	causeLess422 := &apierrors.StatusError{
		ErrStatus: metav1.Status{
			Status:  metav1.StatusFailure,
			Message: "ValidatingAdmissionPolicy 'guard' denied request",
			Reason:  metav1.StatusReasonInvalid,
			Code:    http.StatusUnprocessableEntity,
		},
	}

	makeDeploy := func(uid string, spec map[string]any) *unstructured.Unstructured {
		return &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "apps/v1",
				"kind":       "Deployment",
				"metadata":   map[string]any{"namespace": "shop", "name": "web", "uid": uid},
				"spec":       spec,
			},
		}
	}

	tests := []struct {
		name         string
		live         *unstructured.Unstructured
		getErr       error
		guard        *JSONPatchFieldGuard
		patchErr     error
		wantStatus   int
		wantCode     pkgactions.ErrorCode
		wantRetry    pkgactions.RetryPolicy
		wantCauseErr bool
	}{
		{
			name:         "scalar unchanged int64 vs float64 guard -> action_not_applicable with cause",
			live:         makeDeploy("uid-1", map[string]any{"replicas": int64(2)}),
			guard:        &JSONPatchFieldGuard{Path: []string{"spec", "replicas"}, Value: float64(2)},
			patchErr:     causeLess422,
			wantStatus:   http.StatusUnprocessableEntity,
			wantCode:     pkgactions.ErrCodeActionNotApplicable,
			wantRetry:    pkgactions.RetryNone,
			wantCauseErr: true,
		},
		{
			name:       "scalar changed replicas -> preview_mismatch",
			live:       makeDeploy("uid-1", map[string]any{"replicas": int64(4)}),
			guard:      &JSONPatchFieldGuard{Path: []string{"spec", "replicas"}, Value: float64(2)},
			patchErr:   causeLess422,
			wantStatus: http.StatusConflict,
			wantCode:   pkgactions.ErrCodePreviewMismatch,
			wantRetry:  pkgactions.RetryReapprove,
		},
		{
			name:       "scalar guarded field removed -> preview_mismatch",
			live:       makeDeploy("uid-1", map[string]any{}),
			guard:      &JSONPatchFieldGuard{Path: []string{"spec", "paused"}, Value: true},
			patchErr:   causeLess422,
			wantStatus: http.StatusConflict,
			wantCode:   pkgactions.ErrCodePreviewMismatch,
			wantRetry:  pkgactions.RetryReapprove,
		},
		{
			name:         "scalar unchanged bool guard -> action_not_applicable with cause",
			live:         makeDeploy("uid-1", map[string]any{"paused": true}),
			guard:        &JSONPatchFieldGuard{Path: []string{"spec", "paused"}, Value: true},
			patchErr:     causeLess422,
			wantStatus:   http.StatusUnprocessableEntity,
			wantCode:     pkgactions.ErrCodeActionNotApplicable,
			wantRetry:    pkgactions.RetryNone,
			wantCauseErr: true,
		},
		{
			name:       "target replaced -> target_replaced",
			live:       makeDeploy("uid-2", map[string]any{"replicas": int64(2)}),
			guard:      &JSONPatchFieldGuard{Path: []string{"spec", "replicas"}, Value: float64(2)},
			patchErr:   causeLess422,
			wantStatus: http.StatusConflict,
			wantCode:   pkgactions.ErrCodeTargetReplaced,
			wantRetry:  pkgactions.RetryReapprove,
		},
		{
			name:       "target deleted before follow-up GET -> target_not_found",
			live:       nil,
			guard:      &JSONPatchFieldGuard{Path: []string{"spec", "replicas"}, Value: float64(2)},
			patchErr:   causeLess422,
			wantStatus: http.StatusNotFound,
			wantCode:   pkgactions.ErrCodeTargetNotFound,
			wantRetry:  pkgactions.RetryNone,
		},
		{
			name:         "rollback (no field guard) unchanged UID + cause-less 422 -> action_not_applicable",
			live:         makeDeploy("uid-1", map[string]any{"replicas": int64(2)}),
			guard:        nil,
			patchErr:     causeLess422,
			wantStatus:   http.StatusUnprocessableEntity,
			wantCode:     pkgactions.ErrCodeActionNotApplicable,
			wantRetry:    pkgactions.RetryNone,
			wantCauseErr: true,
		},
		{
			name:       "rollback (no field guard) replaced UID + cause-less 422 -> target_replaced",
			live:       makeDeploy("uid-2", map[string]any{"replicas": int64(2)}),
			guard:      nil,
			patchErr:   causeLess422,
			wantStatus: http.StatusConflict,
			wantCode:   pkgactions.ErrCodeTargetReplaced,
			wantRetry:  pkgactions.RetryReapprove,
		},
		{
			name:         "follow-up GET transient error preserves no-retry action_not_applicable",
			live:         makeDeploy("uid-1", map[string]any{"replicas": int64(2)}),
			getErr:       apierrors.NewServiceUnavailable("apiserver unavailable"),
			guard:        &JSONPatchFieldGuard{Path: []string{"spec", "replicas"}, Value: float64(2)},
			patchErr:     causeLess422,
			wantStatus:   http.StatusUnprocessableEntity,
			wantCode:     pkgactions.ErrCodeActionNotApplicable,
			wantRetry:    pkgactions.RetryNone,
			wantCauseErr: true,
		},
		{
			name:  "validation cause containing test does not trigger follow-up GET or preview_mismatch",
			live:  makeDeploy("uid-2", map[string]any{"replicas": int64(9)}),
			guard: &JSONPatchFieldGuard{Path: []string{"spec", "replicas"}, Value: float64(2)},
			patchErr: &apierrors.StatusError{
				ErrStatus: metav1.Status{
					Status:  metav1.StatusFailure,
					Message: `Deployment.apps "web" is invalid: spec.template.spec.containers[0].image: Invalid value: "app:latest": must not use latest tag in test env`,
					Reason:  metav1.StatusReasonInvalid,
					Code:    http.StatusUnprocessableEntity,
					Details: &metav1.StatusDetails{
						Causes: []metav1.StatusCause{{
							Type:    metav1.CauseTypeFieldValueInvalid,
							Field:   "spec.template.spec.containers[0].image",
							Message: `Invalid value: "app:latest": must not use latest tag in test env`,
						}},
					},
				},
			},
			wantStatus:   http.StatusUnprocessableEntity,
			wantCode:     pkgactions.ErrCodeActionNotApplicable,
			wantRetry:    pkgactions.RetryNone,
			wantCauseErr: true,
		},
		{
			name:  "cause-less admission refusal mentioning latest and does not match with unchanged guard -> action_not_applicable",
			live:  makeDeploy("uid-1", map[string]any{"replicas": int64(2)}),
			guard: &JSONPatchFieldGuard{Path: []string{"spec", "replicas"}, Value: float64(2)},
			patchErr: &apierrors.StatusError{
				ErrStatus: metav1.Status{
					Status:  metav1.StatusFailure,
					Message: "ValidatingAdmissionPolicy 'guard' denied request: latest image tag does not match policy",
					Reason:  metav1.StatusReasonInvalid,
					Code:    http.StatusUnprocessableEntity,
				},
			},
			wantStatus:   http.StatusUnprocessableEntity,
			wantCode:     pkgactions.ErrCodeActionNotApplicable,
			wantRetry:    pkgactions.RetryNone,
			wantCauseErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			var objs []runtime.Object
			if tc.live != nil {
				objs = append(objs, tc.live)
			}
			client := dynamicfake.NewSimpleDynamicClient(scheme, objs...)
			if tc.getErr != nil {
				client.PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
					return true, nil, tc.getErr
				})
			}

			got := ClassifyJSONPatchWriteError(
				context.Background(),
				client,
				deployGVR,
				"shop",
				"web",
				"uid-1",
				tc.guard,
				tc.patchErr,
				"Deployment shop/web",
			)
			if got == nil {
				t.Fatalf("got nil error")
			}
			if got.Status != tc.wantStatus || got.Code != tc.wantCode || got.Retry != tc.wantRetry || got.Dispatch != pkgactions.DispatchNotDispatched {
				t.Fatalf("got status=%d code=%q retry=%q dispatch=%q, want status=%d code=%q retry=%q dispatch=%q",
					got.Status, got.Code, got.Retry, got.Dispatch,
					tc.wantStatus, tc.wantCode, tc.wantRetry, pkgactions.DispatchNotDispatched)
			}
			if tc.wantCauseErr && !errors.Is(got, tc.patchErr) {
				t.Fatalf("expected original patch error as cause, got %v", got.Cause)
			}
		})
	}
}

func TestClassifyPreconditionedWriteErrorValidationVsTestWord(t *testing.T) {
	errValidation := &apierrors.StatusError{
		ErrStatus: metav1.Status{
			Status:  metav1.StatusFailure,
			Message: `Deployment.apps "web" is invalid: spec.replicas: Invalid value: 5: test environment cap`,
			Reason:  metav1.StatusReasonInvalid,
			Code:    http.StatusUnprocessableEntity,
			Details: &metav1.StatusDetails{
				Causes: []metav1.StatusCause{{
					Type:    metav1.CauseTypeFieldValueInvalid,
					Field:   "spec.replicas",
					Message: "test environment cap",
				}},
			},
		},
	}
	got := ClassifyPreconditionedWriteError(errValidation, "Deployment shop/web")
	if got.Status != http.StatusUnprocessableEntity || got.Code != pkgactions.ErrCodeActionNotApplicable || got.Retry != pkgactions.RetryNone {
		t.Fatalf("got status=%d code=%q retry=%q, want 422 action_not_applicable none", got.Status, got.Code, got.Retry)
	}
	if !errors.Is(got, errValidation) {
		t.Fatalf("expected original validation error as cause, got %v", got.Cause)
	}
}
