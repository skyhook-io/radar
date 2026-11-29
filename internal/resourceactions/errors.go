package resourceactions

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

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
	return newError(http.StatusConflict, pkgactions.ErrCodeTargetReplaced, msg, pkgactions.RetryReapprove, pkgactions.DispatchNotDispatched, "rejected", nil)
}

func ErrActionVersionMismatch(msg string) *Error {
	return newError(http.StatusConflict, pkgactions.ErrCodeActionVersionMismatch, msg, pkgactions.RetryReapprove, pkgactions.DispatchNotDispatched, "rejected", nil)
}

func ErrAPIVersionUnavailable(msg string) *Error {
	return newError(http.StatusConflict, pkgactions.ErrCodeAPIVersionUnavailable, msg, pkgactions.RetryReapprove, pkgactions.DispatchNotDispatched, "rejected", nil)
}

func ErrPreviewStale(msg string) *Error {
	return newError(http.StatusConflict, pkgactions.ErrCodePreviewStale, msg, pkgactions.RetryRefreshPreviewIfUnchanged, pkgactions.DispatchNotDispatched, "rejected", nil)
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
		return ErrDispatchUnknown("write outcome is unknown; inspect "+targetDesc+" before retrying", err)
	}
}

// JSONPatchFieldGuard names one known field path and its previewed before-value
// asserted by a Radar-built RFC 6902 JSON Patch test op.
type JSONPatchFieldGuard struct {
	Path  []string
	Value any
}

// ClassifyJSONPatchWriteError classifies errors from Radar-built RFC 6902 JSON
// Patches carrying /metadata/uid and/or field test ops. Kubernetes apiserver
// reports failed JSON Patch test ops as HTTP 422 Invalid with no Details.Causes
// and a generic message, so a cause-less 422 triggers a caller-bound read-only
// GET to prove whether the target disappeared, was replaced, or its guarded
// field changed; unchanged guards fall through as validation/admission refusals.
func ClassifyJSONPatchWriteError(
	ctx context.Context,
	client dynamic.Interface,
	gvr schema.GroupVersionResource,
	namespace, name, expectedUID string,
	fieldGuard *JSONPatchFieldGuard,
	err error,
	targetDesc string,
) *Error {
	if err == nil {
		return nil
	}
	if IsJSONPatchUIDTestFailure(err) {
		return ErrTargetReplaced(targetDesc + " was replaced after preview")
	}
	if (apierrors.IsInvalid(err) && hasNoValidationCauses(err)) || IsJSONPatchTestFailure(err) {
		if client != nil && expectedUID != "" {
			live, getErr := client.Resource(gvr).Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
			if apierrors.IsNotFound(getErr) {
				return ErrTargetNotFound(targetDesc+" was not found", getErr)
			}
			if getErr == nil && live != nil {
				if string(live.GetUID()) != expectedUID {
					return ErrTargetReplaced(targetDesc + " was replaced after preview")
				}
				if fieldGuard != nil && len(fieldGuard.Path) > 0 && !liveFieldMatches(live.Object, fieldGuard.Path, fieldGuard.Value) {
					return ErrPreviewMismatch(targetDesc + " changed after preview")
				}
			}
		}
	}
	return ClassifyPreconditionedWriteError(err, targetDesc)
}

func liveFieldMatches(obj map[string]any, path []string, expected any) bool {
	liveVal, found, err := unstructured.NestedFieldNoCopy(obj, path...)
	if err != nil || !found {
		return false
	}
	gotCanonical, errGot := CanonicalJSON(liveVal)
	wantCanonical, errWant := CanonicalJSON(expected)
	return errGot == nil && errWant == nil && bytes.Equal(gotCanonical, wantCanonical)
}

func hasNoValidationCauses(err error) bool {
	var status apierrors.APIStatus
	if !errors.As(err, &status) {
		return false
	}
	details := status.Status().Details
	return details == nil || len(details.Causes) == 0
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
// RFC 6902 JSON Patch test operation.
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
