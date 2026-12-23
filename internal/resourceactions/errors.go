package resourceactions

import (
	"context"
	"errors"
	"net/http"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/gitops"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/workloadrestart"
)

// Error is a structured D4 resource-action failure with explicit HTTP status,
// error code, retry guidance, and dispatch certainty.
type Error struct {
	Status          int
	Code            pkgactions.ErrorCode
	Message         string
	Retry           pkgactions.RetryPolicy
	Dispatch        pkgactions.DispatchState
	ExecutionID     string
	ReasonCode      string
	Ceiling         *pkgauth.CeilingNeed
	AuditOutcome    string
	Cause           error
	Partial         *pkgactions.PartialOutcome
	guardedConflict bool
}

func (e *Error) Error() string { return e.Message }
func (e *Error) Unwrap() error { return e.Cause }

// Response renders e as the public D4 wire ErrorResponse.
func (e *Error) Response() pkgactions.ErrorResponse {
	dispatch := e.Dispatch
	if dispatch == "" {
		dispatch = pkgactions.DispatchNotDispatched
	}
	retry := e.Retry
	if retry == "" {
		retry = pkgactions.RetryNone
	}
	if dispatch != pkgactions.DispatchNotDispatched && retry == pkgactions.RetryLater {
		retry = pkgactions.RetryNone
	}
	return pkgactions.ErrorResponse{
		Code:        e.Code,
		Message:     e.Message,
		Retry:       retry,
		ExecutionID: e.ExecutionID,
		Dispatch:    dispatch,
		ReasonCode:  e.ReasonCode,
		Ceiling:     e.Ceiling,
		Partial:     e.Partial,
	}
}

func (e *Error) WithExecutionID(id string) *Error {
	if e == nil || id == "" || e.ExecutionID != "" || pkgactions.ValidateExecutionID(id) != nil {
		return e
	}
	cp := *e
	cp.ExecutionID = id
	return &cp
}

func newError(status int, code pkgactions.ErrorCode, msg string, retry pkgactions.RetryPolicy, dispatch pkgactions.DispatchState, audit string, cause error) *Error {
	return &Error{
		Status:       status,
		Code:         code,
		Message:      msg,
		Retry:        retry,
		Dispatch:     dispatch,
		AuditOutcome: audit,
		Cause:        cause,
	}
}

func ErrInvalidRequest(msg string) *Error {
	return newError(http.StatusBadRequest, pkgactions.ErrCodeInvalidRequest, msg, pkgactions.RetryNone, pkgactions.DispatchNotDispatched, "rejected", nil)
}

// ErrConnectionChanged reports a stale X-Radar-Connection header across all
// stages (access, preview, execute, observe) as HTTP 409 connection_changed
// with retry none and dispatch not_dispatched.
func ErrConnectionChanged(msg string) *Error {
	return newError(http.StatusConflict, pkgactions.ErrCodeConnectionChanged, msg, pkgactions.RetryNone, pkgactions.DispatchNotDispatched, "rejected", nil)
}

func ErrPreviewRequired(msg string) *Error {
	return newError(http.StatusBadRequest, pkgactions.ErrCodePreviewRequired, msg, pkgactions.RetryNone, pkgactions.DispatchNotDispatched, "rejected", nil)
}

func ErrIdentityRequired(status int, msg string) *Error {
	if status != http.StatusUnauthorized && status != http.StatusForbidden {
		status = http.StatusForbidden
	}
	return newError(status, pkgactions.ErrCodeIdentityRequired, msg, pkgactions.RetryNone, pkgactions.DispatchNotDispatched, "rejected", nil)
}

func ErrForbidden(msg string, cause error) *Error {
	return newError(http.StatusForbidden, pkgactions.ErrCodeForbidden, msg, pkgactions.RetryNone, pkgactions.DispatchNotDispatched, "rejected", cause)
}

// radarRefusal keeps a refusal Radar's constrained impersonation made, with
// its own message and reason: saying the caller lacks permission would
// mislead a cluster admin. An unsupported identity and a failed startup check
// are refused before anything is sent, and the ceiling's refusal is the API
// server's, so none of them wrote anything.
func radarRefusal(err error) *Error {
	code, _, ok := k8s.RadarRefusal(err)
	if !ok {
		return nil
	}
	var status apierrors.APIStatus
	errors.As(err, &status)
	var out *Error
	if code == k8s.ErrorCodeImpersonationUnavailable {
		out = ErrTemporarilyUnavailable(http.StatusServiceUnavailable, status.Status().Message, err)
	} else {
		out = ErrForbidden(status.Status().Message, err)
	}
	out.ReasonCode = string(k8s.AccessReasonForCode(code))
	if n, ok := k8s.RadarCeilingNeed(err); ok {
		out.Ceiling = &n
	}
	return out
}

func ErrActionNotFound(id ActionID) *Error {
	return newError(http.StatusNotFound, pkgactions.ErrCodeActionNotFound, "unknown resource action "+string(id), pkgactions.RetryNone, pkgactions.DispatchNotDispatched, "rejected", nil)
}

func ErrTargetNotFound(msg string, cause error) *Error {
	return newError(http.StatusNotFound, pkgactions.ErrCodeTargetNotFound, msg, pkgactions.RetryNone, pkgactions.DispatchNotDispatched, "rejected", cause)
}

func ErrPreviewMismatch(msg string) *Error {
	return newError(http.StatusConflict, pkgactions.ErrCodePreviewMismatch, msg, pkgactions.RetryReapprove, pkgactions.DispatchNotDispatched, "rejected", nil)
}

func ErrTargetReplaced(msg string) *Error {
	return newError(http.StatusConflict, pkgactions.ErrCodeTargetReplaced, msg, pkgactions.RetryNone, pkgactions.DispatchNotDispatched, "rejected", nil)
}

func ErrActionVersionMismatch(msg string) *Error {
	return newError(http.StatusConflict, pkgactions.ErrCodeActionVersionMismatch, msg, pkgactions.RetryReapprove, pkgactions.DispatchNotDispatched, "rejected", nil)
}

func ErrAPIVersionUnavailable(msg string) *Error {
	return newError(http.StatusConflict, pkgactions.ErrCodeAPIVersionUnavailable, msg, pkgactions.RetryReapprove, pkgactions.DispatchNotDispatched, "rejected", nil)
}

func ErrExecutionConflict(msg string) *Error {
	return newError(http.StatusConflict, pkgactions.ErrCodeExecutionConflict, msg, pkgactions.RetryNone, pkgactions.DispatchNotDispatched, "rejected", nil)
}

func ErrActionNotApplicable(msg string, cause error) *Error {
	return newError(http.StatusUnprocessableEntity, pkgactions.ErrCodeActionNotApplicable, msg, pkgactions.RetryNone, pkgactions.DispatchNotDispatched, "rejected", cause)
}

func ErrTemporarilyUnavailable(status int, msg string, cause error) *Error {
	if status != http.StatusTooManyRequests && status != http.StatusServiceUnavailable {
		status = http.StatusServiceUnavailable
	}
	return newError(status, pkgactions.ErrCodeTemporarilyUnavailable, msg, pkgactions.RetryLater, pkgactions.DispatchNotDispatched, "no-write", cause)
}

func ErrDispatchUnknown(msg string, cause error) *Error {
	return newError(http.StatusServiceUnavailable, pkgactions.ErrCodeDispatchUnknown, msg, pkgactions.RetryNone, pkgactions.DispatchUnknown, "unknown", cause)
}

// ErrPartiallyApplied reports dispatched writes that left some objects
// unchanged, every one of them accounted for in partial. retry: reapprove means
// a fresh preview and approval, never a resend.
func ErrPartiallyApplied(msg string, partial *pkgactions.PartialOutcome) *Error {
	e := newError(http.StatusServiceUnavailable, pkgactions.ErrCodePartiallyApplied, msg, pkgactions.RetryReapprove, pkgactions.DispatchPartial, "partial", nil)
	e.Partial = partial
	return e
}

// ClassifyReadError maps a Kubernetes read error (before any write is sent) to
// a redacted D4 error.
func ClassifyReadError(err error, targetDesc string) *Error {
	if err == nil {
		return nil
	}
	var actionErr *Error
	if errors.As(err, &actionErr) {
		return actionErr
	}
	if refusal := radarRefusal(err); refusal != nil {
		return refusal
	}
	switch {
	case apierrors.IsNotFound(err):
		return ErrTargetNotFound(targetDesc+" was not found", err)
	case apierrors.IsForbidden(err):
		return ErrForbidden("caller is not permitted to read "+targetDesc, err)
	case apierrors.IsUnauthorized(err):
		return ErrIdentityRequired(http.StatusUnauthorized, "Kubernetes rejected caller credentials while reading "+targetDesc)
	case apierrors.IsTooManyRequests(err):
		return ErrTemporarilyUnavailable(http.StatusTooManyRequests, "Kubernetes API server is temporarily throttling requests", err)
	case apierrors.IsServiceUnavailable(err), apierrors.IsTimeout(err), apierrors.IsServerTimeout(err), errors.Is(err, context.DeadlineExceeded):
		return ErrTemporarilyUnavailable(http.StatusServiceUnavailable, "Kubernetes API server is temporarily unavailable", err)
	default:
		return ErrTemporarilyUnavailable(http.StatusServiceUnavailable, "failed to read "+targetDesc+" from Kubernetes", err)
	}
}

// ClassifyPreconditionedWriteError maps a Kubernetes write error for a
// non-RV-guarded write where definitive pre-persistence rejections are
// distinguishable from ambiguous post-dispatch failures. Never returns retry:later.
func ClassifyPreconditionedWriteError(err error, targetDesc string) *Error {
	if err == nil {
		return nil
	}
	var actionErr *Error
	if errors.As(err, &actionErr) {
		return actionErr
	}
	if refusal := radarRefusal(err); refusal != nil {
		return refusal
	}
	// client-go synthesizes Kubernetes-shaped 4xx StatusErrors for plain-text,
	// empty, or unrecognized proxy/gateway responses; those do not prove the
	// API server rejected the write before persistence.
	if apierrors.IsUnexpectedServerError(err) {
		return ErrDispatchUnknown("write outcome is unknown; inspect "+targetDesc+" before retrying", err)
	}
	// Admission refusals usually arrive as 403, like a missing permission.
	var admission *gitops.AdmissionDenied
	if errors.As(gitops.ClassifyPermissionError(err, "patch", schema.GroupVersionResource{}, "", ""), &admission) {
		return ErrActionNotApplicable("An admission webhook or policy rejected the change for "+targetDesc, err)
	}
	switch {
	case apierrors.IsNotFound(err):
		return ErrTargetNotFound(targetDesc+" was not found", err)
	case apierrors.IsForbidden(err):
		return ErrForbidden("caller is not permitted to modify "+targetDesc, err)
	case apierrors.IsUnauthorized(err):
		return ErrIdentityRequired(http.StatusUnauthorized, "Kubernetes rejected caller credentials")
	case workloadrestart.IsImmutableUID(err):
		return ErrTargetReplaced(targetDesc + " was replaced after preview")
	case apierrors.IsInvalid(err), apierrors.IsBadRequest(err), apierrors.IsConflict(err):
		return ErrActionNotApplicable("Kubernetes rejected the change for "+targetDesc, err)
	default:
		return ErrDispatchUnknown("write outcome is unknown; inspect "+targetDesc+" before retrying", err)
	}
}

// ClassifyRVGuardedWriteError maps a Kubernetes write error for a write guarded
// by metadata.uid and metadata.resourceVersion. A Kubernetes 409 Conflict is
// tagged as a guarded conflict so Engine.Execute can perform its single bounded
// re-prepare and retry; if a second conflict occurs, it surfaces as
// temporarily_unavailable (not_dispatched, retry: later).
func ClassifyRVGuardedWriteError(err error, targetDesc string) *Error {
	if err == nil {
		return nil
	}
	var actionErr *Error
	if errors.As(err, &actionErr) {
		return actionErr
	}
	if refusal := radarRefusal(err); refusal != nil {
		return refusal
	}
	if apierrors.IsUnexpectedServerError(err) {
		return ErrDispatchUnknown("write outcome is unknown; inspect "+targetDesc+" before retrying", err)
	}
	if apierrors.IsConflict(err) {
		out := ErrTemporarilyUnavailable(http.StatusServiceUnavailable, targetDesc+" changed concurrently; retry later", err)
		out.guardedConflict = true
		return out
	}
	return ClassifyPreconditionedWriteError(err, targetDesc)
}
