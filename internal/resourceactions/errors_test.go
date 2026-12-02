package resourceactions

import (
	"errors"
	"net/http"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func TestClassifyRVGuardedWriteError(t *testing.T) {
	gr := schema.GroupResource{Group: "apps", Resource: "deployments"}

	immutableUIDErr := &apierrors.StatusError{
		ErrStatus: metav1.Status{
			Status:  metav1.StatusFailure,
			Message: `Deployment.apps "web" is invalid: metadata.uid: Invalid value: "old-uid": field is immutable`,
			Reason:  metav1.StatusReasonInvalid,
			Code:    http.StatusUnprocessableEntity,
			Details: &metav1.StatusDetails{
				Causes: []metav1.StatusCause{{
					Type:    metav1.CauseTypeFieldValueInvalid,
					Field:   "metadata.uid",
					Message: `Invalid value: "old-uid": field is immutable`,
				}},
			},
		},
	}

	causeLess422 := &apierrors.StatusError{
		ErrStatus: metav1.Status{
			Status:  metav1.StatusFailure,
			Message: "ValidatingAdmissionPolicy 'guard' denied request",
			Reason:  metav1.StatusReasonInvalid,
			Code:    http.StatusUnprocessableEntity,
		},
	}

	validation422 := &apierrors.StatusError{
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

	tests := []struct {
		name            string
		err             error
		wantStatus      int
		wantCode        pkgactions.ErrorCode
		wantRetry       pkgactions.RetryPolicy
		wantDispatch    pkgactions.DispatchState
		wantGuardedConf bool
	}{
		{
			name:            "409 conflict tags guardedConflict and maps to temporarily_unavailable/later",
			err:             apierrors.NewConflict(gr, "web", errors.New("object has been modified")),
			wantStatus:      http.StatusServiceUnavailable,
			wantCode:        pkgactions.ErrCodeTemporarilyUnavailable,
			wantRetry:       pkgactions.RetryLater,
			wantDispatch:    pkgactions.DispatchNotDispatched,
			wantGuardedConf: true,
		},
		{
			name:         "422 immutable metadata.uid maps to target_replaced/none",
			err:          immutableUIDErr,
			wantStatus:   http.StatusConflict,
			wantCode:     pkgactions.ErrCodeTargetReplaced,
			wantRetry:    pkgactions.RetryNone,
			wantDispatch: pkgactions.DispatchNotDispatched,
		},
		{
			name:         "cause-less 422 admission denial maps to action_not_applicable/none",
			err:          causeLess422,
			wantStatus:   http.StatusUnprocessableEntity,
			wantCode:     pkgactions.ErrCodeActionNotApplicable,
			wantRetry:    pkgactions.RetryNone,
			wantDispatch: pkgactions.DispatchNotDispatched,
		},
		{
			name:         "structured 422 validation error maps to action_not_applicable/none",
			err:          validation422,
			wantStatus:   http.StatusUnprocessableEntity,
			wantCode:     pkgactions.ErrCodeActionNotApplicable,
			wantRetry:    pkgactions.RetryNone,
			wantDispatch: pkgactions.DispatchNotDispatched,
		},
		{
			name:         "400 bad request maps to action_not_applicable/none",
			err:          apierrors.NewBadRequest("bad patch"),
			wantStatus:   http.StatusUnprocessableEntity,
			wantCode:     pkgactions.ErrCodeActionNotApplicable,
			wantRetry:    pkgactions.RetryNone,
			wantDispatch: pkgactions.DispatchNotDispatched,
		},
		{
			name:         "404 not found maps to target_not_found/none",
			err:          apierrors.NewNotFound(gr, "web"),
			wantStatus:   http.StatusNotFound,
			wantCode:     pkgactions.ErrCodeTargetNotFound,
			wantRetry:    pkgactions.RetryNone,
			wantDispatch: pkgactions.DispatchNotDispatched,
		},
		{
			name:         "403 forbidden maps to forbidden/none",
			err:          apierrors.NewForbidden(gr, "web", errors.New("denied")),
			wantStatus:   http.StatusForbidden,
			wantCode:     pkgactions.ErrCodeForbidden,
			wantRetry:    pkgactions.RetryNone,
			wantDispatch: pkgactions.DispatchNotDispatched,
		},
		{
			name:         "401 unauthorized maps to identity_required/none",
			err:          apierrors.NewUnauthorized("expired token"),
			wantStatus:   http.StatusUnauthorized,
			wantCode:     pkgactions.ErrCodeIdentityRequired,
			wantRetry:    pkgactions.RetryNone,
			wantDispatch: pkgactions.DispatchNotDispatched,
		},
		{
			name:         "409 already exists is not an RV conflict and maps to dispatch_unknown",
			err:          apierrors.NewAlreadyExists(gr, "web"),
			wantStatus:   http.StatusServiceUnavailable,
			wantCode:     pkgactions.ErrCodeDispatchUnknown,
			wantRetry:    pkgactions.RetryNone,
			wantDispatch: pkgactions.DispatchUnknown,
		},
		{
			name:         "500 internal error maps to dispatch_unknown/none",
			err:          apierrors.NewInternalError(errors.New("etcd timeout")),
			wantStatus:   http.StatusServiceUnavailable,
			wantCode:     pkgactions.ErrCodeDispatchUnknown,
			wantRetry:    pkgactions.RetryNone,
			wantDispatch: pkgactions.DispatchUnknown,
		},
		{
			name:            "unexpected non-k8s 409 maps to dispatch_unknown without guardedConflict",
			err:             apierrors.NewGenericServerResponse(http.StatusConflict, http.MethodPatch, gr, "web", "gateway conflict", 0, true),
			wantStatus:      http.StatusServiceUnavailable,
			wantCode:        pkgactions.ErrCodeDispatchUnknown,
			wantRetry:       pkgactions.RetryNone,
			wantDispatch:    pkgactions.DispatchUnknown,
			wantGuardedConf: false,
		},
		{
			name:         "unexpected non-k8s 403 maps to dispatch_unknown/none",
			err:          apierrors.NewGenericServerResponse(http.StatusForbidden, http.MethodPatch, gr, "web", "proxy denied", 0, true),
			wantStatus:   http.StatusServiceUnavailable,
			wantCode:     pkgactions.ErrCodeDispatchUnknown,
			wantRetry:    pkgactions.RetryNone,
			wantDispatch: pkgactions.DispatchUnknown,
		},
		{
			name:         "transport error maps to dispatch_unknown/none",
			err:          errors.New("unexpected EOF"),
			wantStatus:   http.StatusServiceUnavailable,
			wantCode:     pkgactions.ErrCodeDispatchUnknown,
			wantRetry:    pkgactions.RetryNone,
			wantDispatch: pkgactions.DispatchUnknown,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyRVGuardedWriteError(tc.err, "Deployment shop/web")
			if got == nil {
				t.Fatal("got nil error")
			}
			if got.Status != tc.wantStatus || got.Code != tc.wantCode || got.Retry != tc.wantRetry || got.Dispatch != tc.wantDispatch || got.guardedConflict != tc.wantGuardedConf {
				t.Fatalf("got status=%d code=%q retry=%q dispatch=%q guardedConflict=%v, want status=%d code=%q retry=%q dispatch=%q guardedConflict=%v",
					got.Status, got.Code, got.Retry, got.Dispatch, got.guardedConflict,
					tc.wantStatus, tc.wantCode, tc.wantRetry, tc.wantDispatch, tc.wantGuardedConf)
			}
		})
	}
}

func TestClassifyPreconditionedWriteErrorNonRVConflictDoesNotRetry(t *testing.T) {
	gr := schema.GroupResource{Group: "batch", Resource: "jobs"}
	conflictErr := apierrors.NewConflict(gr, "nightly-1", errors.New("admission conflict"))
	got := ClassifyPreconditionedWriteError(conflictErr, "Job ops/nightly-1")
	if got.Status != http.StatusUnprocessableEntity || got.Code != pkgactions.ErrCodeActionNotApplicable || got.Retry != pkgactions.RetryNone || got.Dispatch != pkgactions.DispatchNotDispatched || got.guardedConflict {
		t.Fatalf("non-RV 409 got status=%d code=%q retry=%q dispatch=%q guardedConflict=%v, want 422 action_not_applicable none not_dispatched false",
			got.Status, got.Code, got.Retry, got.Dispatch, got.guardedConflict)
	}
	if !errors.Is(got, conflictErr) {
		t.Fatalf("expected original error as cause, got %v", got.Cause)
	}

	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity} {
		unexpected := apierrors.NewGenericServerResponse(status, http.MethodPost, gr, "nightly-1", "gateway error", 0, true)
		got := ClassifyPreconditionedWriteError(unexpected, "Job ops/nightly-1")
		if got.Status != http.StatusServiceUnavailable || got.Code != pkgactions.ErrCodeDispatchUnknown || got.Retry != pkgactions.RetryNone || got.Dispatch != pkgactions.DispatchUnknown || got.guardedConflict {
			t.Fatalf("unexpected %d got status=%d code=%q retry=%q dispatch=%q guardedConflict=%v, want 503 dispatch_unknown none unknown false",
				status, got.Status, got.Code, got.Retry, got.Dispatch, got.guardedConflict)
		}
	}
}

func TestErrorConstructorsAndExecutionIDValidation(t *testing.T) {
	connErr := ErrConnectionChanged("connection changed")
	if connErr.Status != http.StatusConflict || connErr.Code != pkgactions.ErrCodeConnectionChanged ||
		connErr.Retry != pkgactions.RetryNone || connErr.Dispatch != pkgactions.DispatchNotDispatched {
		t.Fatalf("ErrConnectionChanged = %+v, want 409 connection_changed none not_dispatched", connErr)
	}

	replacedErr := ErrTargetReplaced("replaced")
	if replacedErr.Status != http.StatusConflict || replacedErr.Code != pkgactions.ErrCodeTargetReplaced ||
		replacedErr.Retry != pkgactions.RetryNone || replacedErr.Dispatch != pkgactions.DispatchNotDispatched {
		t.Fatalf("ErrTargetReplaced = %+v, want 409 target_replaced none not_dispatched", replacedErr)
	}

	// WithExecutionID echoes only syntactically valid execution IDs.
	for _, bad := range []string{"", "bad id", "bad/id", "bad\nid", "a" + string(make([]byte, 128))} {
		if got := ErrIdentityRequired(http.StatusUnauthorized, "unauth").WithExecutionID(bad); got.ExecutionID != "" {
			t.Errorf("WithExecutionID(%q) echoed invalid executionId %q", bad, got.ExecutionID)
		}
	}
	if got := ErrIdentityRequired(http.StatusUnauthorized, "unauth").WithExecutionID("exec-valid_1.2:3"); got.ExecutionID != "exec-valid_1.2:3" {
		t.Fatalf("WithExecutionID(valid) = %q, want exec-valid_1.2:3", got.ExecutionID)
	}
}

func TestForbiddenKeepsRadarRefusalMessage(t *testing.T) {
	gr := schema.GroupResource{Group: "apps", Resource: "deployments"}
	refusal := func(reason, message string) error {
		return &apierrors.StatusError{ErrStatus: metav1.Status{
			Status:  metav1.StatusFailure,
			Message: message,
			Reason:  metav1.StatusReason(reason),
			Code:    http.StatusForbidden,
		}}
	}
	ceiling := `Not enabled for Radar on this cluster: Radar isn't allowed to patch deployments.apps "web" in namespace "other".`
	identity := "Radar can't act for members of system:masters"

	for _, tc := range []struct {
		name string
		got  *Error
		want string
	}{
		{"write refused by the ceiling", ClassifyPreconditionedWriteError(refusal("radar_ceiling", ceiling), "Deployment other/web"), ceiling},
		{"guarded write refused by the ceiling", ClassifyRVGuardedWriteError(refusal("radar_ceiling", ceiling), "Deployment other/web"), ceiling},
		{"read refused by the ceiling", ClassifyReadError(refusal("radar_ceiling", ceiling), "Deployment other/web"), ceiling},
		{"unsupported identity", ClassifyPreconditionedWriteError(refusal("impersonation_identity_unsupported", identity), "Deployment other/web"), identity},
		{"the caller's own denial", ClassifyPreconditionedWriteError(apierrors.NewForbidden(gr, "web", errors.New("denied")), "Deployment other/web"), "caller is not permitted to modify Deployment other/web"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.got.Code != pkgactions.ErrCodeForbidden || tc.got.Status != http.StatusForbidden {
				t.Fatalf("got %d %s, want 403 forbidden", tc.got.Status, tc.got.Code)
			}
			if tc.got.Message != tc.want {
				t.Fatalf("message = %q, want %q", tc.got.Message, tc.want)
			}
		})
	}
}
