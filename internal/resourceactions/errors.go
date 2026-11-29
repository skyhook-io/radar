package resourceactions

import (
	"context"
	"errors"
	"net/http"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/workloadrestart"
)

// Error is a structured D4 resource-action failure with explicit HTTP status,
// error code, retry guidance, and dispatch certainty.
type Error struct {
	Status       int
	Code         pkgactions.ErrorCode
	Message      string
	Retry        pkgactions.RetryPolicy
	Dispatch     pkgactions.DispatchState
	ExecutionID  string
	AuditOutcome string
	Cause        error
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
	// Never emit retry: later when a write may have been dispatched.
	if dispatch != pkgactions.DispatchNotDispatched && retry == pkgactions.RetryLater {
		retry = pkgactions.RetryNone
	}
	return pkgactions.ErrorResponse{
		Code:        e.Code,
		Message:     e.Message,
		Retry:       retry,
		ExecutionID: e.ExecutionID,
		Dispatch:    dispatch,
	}
}

func (e *Error) WithExecutionID(id string) *Error {
	if e == nil || id == "" || e.ExecutionID != "" {
		return e
	}
	cp := *e
	cp.ExecutionID = id
	return &cp
}

func ErrInvalidRequest(msg string) *Error {
	return &Error{
		Status:       http.StatusBadRequest,
		Code:         pkgactions.ErrCodeInvalidRequest,
		Message:      msg,
		Retry:        pkgactions.RetryNone,
		Dispatch:     pkgactions.DispatchNotDispatched,
		AuditOutcome: "rejected",
	}
}

func ErrPreviewRequired(msg string) *Error {
	return &Error{
		Status:       http.StatusBadRequest,
		Code:         pkgactions.ErrCodePreviewRequired,
		Message:      msg,
		Retry:        pkgactions.RetryNone,
		Dispatch:     pkgactions.DispatchNotDispatched,
		AuditOutcome: "rejected",
	}
}

func ErrIdentityRequired(status int, msg string) *Error {
	if status != http.StatusUnauthorized && status != http.StatusForbidden {
		status = http.StatusForbidden
	}
	return &Error{
		Status:       status,
		Code:         pkgactions.ErrCodeIdentityRequired,
		Message:      msg,
		Retry:        pkgactions.RetryNone,
		Dispatch:     pkgactions.DispatchNotDispatched,
		AuditOutcome: "rejected",
	}
}

func ErrForbidden(msg string, cause error) *Error {
	return &Error{
		Status:       http.StatusForbidden,
		Code:         pkgactions.ErrCodeForbidden,
		Message:      msg,
		Retry:        pkgactions.RetryNone,
		Dispatch:     pkgactions.DispatchNotDispatched,
		AuditOutcome: "rejected",
		Cause:        cause,
	}
}

func ErrActionNotFound(id ActionID) *Error {
	return &Error{
		Status:       http.StatusNotFound,
		Code:         pkgactions.ErrCodeActionNotFound,
		Message:      "unknown resource action " + string(id),
		Retry:        pkgactions.RetryNone,
		Dispatch:     pkgactions.DispatchNotDispatched,
		AuditOutcome: "rejected",
	}
}

func ErrTargetNotFound(msg string, cause error) *Error {
	return &Error{
		Status:       http.StatusNotFound,
		Code:         pkgactions.ErrCodeTargetNotFound,
		Message:      msg,
		Retry:        pkgactions.RetryNone,
		Dispatch:     pkgactions.DispatchNotDispatched,
		AuditOutcome: "rejected",
		Cause:        cause,
	}
}

func ErrPreviewMismatch(msg string) *Error {
	return &Error{
		Status:       http.StatusConflict,
		Code:         pkgactions.ErrCodePreviewMismatch,
		Message:      msg,
		Retry:        pkgactions.RetryReapprove,
		Dispatch:     pkgactions.DispatchNotDispatched,
		AuditOutcome: "rejected",
	}
}

func ErrTargetReplaced(msg string) *Error {
	return &Error{
		Status:       http.StatusConflict,
		Code:         pkgactions.ErrCodeTargetReplaced,
		Message:      msg,
		Retry:        pkgactions.RetryReapprove,
		Dispatch:     pkgactions.DispatchNotDispatched,
		AuditOutcome: "rejected",
	}
}

func ErrActionVersionMismatch(msg string) *Error {
	return &Error{
		Status:       http.StatusConflict,
		Code:         pkgactions.ErrCodeActionVersionMismatch,
		Message:      msg,
		Retry:        pkgactions.RetryReapprove,
		Dispatch:     pkgactions.DispatchNotDispatched,
		AuditOutcome: "rejected",
	}
}

func ErrAPIVersionUnavailable(msg string) *Error {
	return &Error{
		Status:       http.StatusConflict,
		Code:         pkgactions.ErrCodeAPIVersionUnavailable,
		Message:      msg,
		Retry:        pkgactions.RetryReapprove,
		Dispatch:     pkgactions.DispatchNotDispatched,
		AuditOutcome: "rejected",
	}
}

func ErrPreviewStale(msg string) *Error {
	return &Error{
		Status:       http.StatusConflict,
		Code:         pkgactions.ErrCodePreviewStale,
		Message:      msg,
		Retry:        pkgactions.RetryRefreshPreviewIfUnchanged,
		Dispatch:     pkgactions.DispatchNotDispatched,
		AuditOutcome: "rejected",
	}
}

func ErrExecutionConflict(msg string) *Error {
	return &Error{
		Status:       http.StatusConflict,
		Code:         pkgactions.ErrCodeExecutionConflict,
		Message:      msg,
		Retry:        pkgactions.RetryNone,
		Dispatch:     pkgactions.DispatchNotDispatched,
		AuditOutcome: "rejected",
	}
}

func ErrActionNotApplicable(msg string, cause error) *Error {
	return &Error{
		Status:       http.StatusUnprocessableEntity,
		Code:         pkgactions.ErrCodeActionNotApplicable,
		Message:      msg,
		Retry:        pkgactions.RetryNone,
		Dispatch:     pkgactions.DispatchNotDispatched,
		AuditOutcome: "rejected",
		Cause:        cause,
	}
}

func ErrTemporarilyUnavailable(status int, msg string, cause error) *Error {
	if status != http.StatusTooManyRequests && status != http.StatusServiceUnavailable {
		status = http.StatusServiceUnavailable
	}
	return &Error{
		Status:       status,
		Code:         pkgactions.ErrCodeTemporarilyUnavailable,
		Message:      msg,
		Retry:        pkgactions.RetryLater,
		Dispatch:     pkgactions.DispatchNotDispatched,
		AuditOutcome: "no-write",
		Cause:        cause,
	}
}

func ErrDispatchUnknown(msg string, cause error) *Error {
	return &Error{
		Status:       http.StatusServiceUnavailable,
		Code:         pkgactions.ErrCodeDispatchUnknown,
		Message:      msg,
		Retry:        pkgactions.RetryNone,
		Dispatch:     pkgactions.DispatchUnknown,
		AuditOutcome: "unknown",
		Cause:        cause,
	}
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

// ClassifyPreconditionedWriteError maps a Kubernetes write error for a normal
// preconditioned PATCH/CREATE where definitive pre-persistence rejections are
// distinguishable from ambiguous post-dispatch failures. Never returns retry:later.
func ClassifyPreconditionedWriteError(err error, targetDesc string) *Error {
	if err == nil {
		return nil
	}
	var actionErr *Error
	if errors.As(err, &actionErr) {
		return actionErr
	}
	switch {
	case apierrors.IsNotFound(err):
		return ErrTargetNotFound(targetDesc+" was not found", err)
	case apierrors.IsForbidden(err):
		return ErrForbidden("caller is not permitted to modify "+targetDesc, err)
	case apierrors.IsUnauthorized(err):
		return ErrIdentityRequired(http.StatusUnauthorized, "Kubernetes rejected caller credentials")
	case workloadrestart.IsImmutableUID(err) || IsJSONPatchUIDTestFailure(err):
		return ErrTargetReplaced(targetDesc + " was replaced after preview")
	case IsJSONPatchTestFailure(err):
		return ErrPreviewMismatch(targetDesc + " changed after preview")
	case apierrors.IsConflict(err):
		return ErrPreviewStale(targetDesc + " changed version after preview; refresh preview if unchanged")
	case apierrors.IsInvalid(err), apierrors.IsBadRequest(err):
		return ErrActionNotApplicable("Kubernetes rejected the change for "+targetDesc, err)
	default:
		// Any 429, 5xx, timeout, or transport failure after sending the write
		// cannot prove whether Kubernetes persisted it.
		return ErrDispatchUnknown("write outcome is unknown; inspect "+targetDesc+" before retrying", err)
	}
}

// IsJSONPatchUIDTestFailure reports whether a Kubernetes JSON Patch error
// specifically indicates a failed test operation on /metadata/uid.
func IsJSONPatchUIDTestFailure(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "/metadata/uid") && (strings.Contains(msg, "test") || strings.Contains(msg, "does not match"))
}

// IsJSONPatchTestFailure reports whether a Kubernetes error indicates a failed
// RFC 6902 JSON Patch test operation (typically HTTP 422 / StatusReasonInvalid
// or 409 / StatusReasonConflict with test failure details).
func IsJSONPatchTestFailure(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "test operation") || (strings.Contains(msg, "test") && strings.Contains(msg, "does not match")) {
		return true
	}
	var status apierrors.APIStatus
	if errors.As(err, &status) && status.Status().Details != nil {
		for _, c := range status.Status().Details.Causes {
			if c.Type == metav1.CauseTypeFieldValueInvalid && strings.Contains(strings.ToLower(c.Message), "test") {
				return true
			}
		}
	}
	return false
}
