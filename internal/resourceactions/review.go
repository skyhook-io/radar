package resourceactions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/workloadrestart"
)

// Internal-only error codes returned by the scalar restart and routing review
// lifecycles. Shared refusal codes consumed by Hub live in pkg/resourceactions.
const (
	ErrCodeRestartNotApplicable          = "restart_not_applicable"
	ErrCodeRoutingInvalidLabel           = "routing_invalid_label"
	ErrCodeRoutingActionNotApplicable    = "routing_action_not_applicable"
	ErrCodeRoutingEvidenceIncomplete     = "routing_evidence_incomplete"
	ErrCodeRoutingEvidenceDenied         = "routing_evidence_denied"
	ErrCodeRoutingEvidenceUnavailable    = "routing_evidence_unavailable"
	ErrCodeRoutingNoReadyPods            = "routing_no_ready_pods"
	ErrCodeRoutingReviewChanged          = "routing_review_changed"
	ErrCodeRoutingDeploymentDropServices = "routing_deployment_would_drop_services"
)

// ErrUnsupportedAction reports that an action key or ID is not registered or
// does not support preview and execute.
var ErrUnsupportedAction = errors.New("unsupported resource action")

// Error is a typed refusal or failure from the resource action lifecycle,
// carrying HTTP status, stable wire error_code, optional structured refusal
// details, and audit outcome.
type Error struct {
	Status       int
	Code         string
	Message      string
	Details      map[string]any
	AuditOutcome string
	Err          error
}

func (e *Error) Error() string { return e.Message }

func (e *Error) Unwrap() error { return e.Err }

func newError(status int, code, message, auditOutcome string, cause error) *Error {
	return &Error{
		Status:       status,
		Code:         code,
		Message:      message,
		AuditOutcome: auditOutcome,
		Err:          cause,
	}
}

// ActionCall carries a validated request and request-local Kubernetes clients
// for POST /api/resource-actions/{access,preview,execute}.
type ActionCall struct {
	Client       dynamic.Interface
	TypedClient  kubernetes.Interface
	ResolveGVR   GVRResolver
	ConnectionID string
	Request      pkgactions.ActionRequest
	Stage        pkgactions.ActionStage
	Now          time.Time
}

// ResolveAction validates actionId, target scope, stage-specific review binding,
// and action parameters without touching Kubernetes.
func (r *Registry) ResolveAction(call ActionCall) (Entry, any, error) {
	now := call.Now
	if now.IsZero() {
		now = time.Now()
	}
	entry, ok := r.LookupByID(call.Request.ActionID)
	if !ok || !entry.Spec.Reviewable || entry.Review == nil {
		msg := fmt.Sprintf("action %q is not supported", call.Request.ActionID)
		return Entry{}, nil, newError(http.StatusBadRequest, "", msg, "no-write", ErrUnsupportedAction)
	}
	if err := pkgactions.ValidateActionRequest(call.Request, entry.Spec, call.Stage); err != nil {
		return Entry{}, nil, newError(http.StatusBadRequest, "", err.Error(), "no-write", err)
	}
	decodeParams := entry.DecodeParams
	if decodeParams == nil {
		decodeParams = pkgactions.DecodeActionParameters
	}
	params, err := decodeParams(entry.Spec, call.Request.Parameters, call.Stage, now)
	if err != nil {
		return Entry{}, nil, newError(http.StatusBadRequest, "", err.Error(), "no-write", err)
	}
	return entry, params, nil
}

// RunAction executes preview (StagePreview) or execute (StageExecute) for a
// resolved entry using the caller's request-local clients.
func (r *Registry) RunAction(ctx context.Context, entry Entry, params any, call ActionCall) (ActionOutcome, error) {
	now := call.Now
	if now.IsZero() {
		now = time.Now()
	}
	if !entry.Spec.Reviewable || entry.Review == nil {
		return ActionOutcome{}, newError(http.StatusBadRequest, "", fmt.Sprintf("action %q does not support preview and execute", entry.Spec.ID), "no-write", ErrUnsupportedAction)
	}
	execute := call.Stage == pkgactions.StageExecute
	var uid, token, expectedRV string
	if call.Request.Review != nil {
		uid = call.Request.Review.UID
		token = call.Request.Review.Token
		expectedRV = string(call.Request.Review.ResourceVersion)
	}
	var ns, name string
	if call.Request.Target != nil {
		ns = call.Request.Target.Namespace
		name = call.Request.Target.Name
	}

	outcome, err := entry.Review(ctx, entry, ActionInput{
		Client:                  call.Client,
		TypedClient:             call.TypedClient,
		ResolveGVR:              call.ResolveGVR,
		ConnectionID:            call.ConnectionID,
		Namespace:               ns,
		Name:                    name,
		Execute:                 execute,
		Now:                     now,
		Params:                  params,
		UID:                     uid,
		PreviewToken:            token,
		ExpectedResourceVersion: expectedRV,
	})
	if err != nil {
		var actionErr *Error
		if errors.As(err, &actionErr) {
			return ActionOutcome{}, actionErr
		}
		return ActionOutcome{}, newError(http.StatusInternalServerError, "", err.Error(), "no-write", err)
	}
	outcome.Entry = entry
	if execute {
		if outcome.Execute == nil || outcome.Execute.ActionID != entry.Spec.ID {
			return ActionOutcome{}, newError(http.StatusInternalServerError, "", "execute handler returned an invalid result envelope", "unconfirmed", nil)
		}
		if outcome.AuditOutcome == "" {
			outcome.AuditOutcome = string(outcome.Execute.Outcome)
		}
	} else {
		if outcome.Preview == nil || outcome.Preview.ActionID != entry.Spec.ID {
			return ActionOutcome{}, newError(http.StatusInternalServerError, "", "preview handler returned an invalid preview envelope", "no-write", nil)
		}
		if outcome.AuditOutcome == "" {
			outcome.AuditOutcome = "no-write"
		}
	}
	return outcome, nil
}

// NewScalarActionHandler adapts a field-change ReviewHandler onto the unified
// ActionPreview / ActionExecuteResult lifecycle, preserving pre-write observed
// target identity, previewToken freshness, before-write evidence binding, and
// child preview/result extension seams.
func NewScalarActionHandler(prepare ReviewHandler) ActionHandler {
	return func(ctx context.Context, entry Entry, in ActionInput) (ActionOutcome, error) {
		if in.Client == nil {
			return ActionOutcome{}, newError(http.StatusServiceUnavailable, "cluster_unavailable", "cluster client unavailable", "no-write", nil)
		}
		gvr, err := entry.ResolveGVR(in.ResolveGVR)
		if err != nil {
			return ActionOutcome{}, newError(http.StatusNotFound, pkgactions.ErrCodeWorkloadNotFound, err.Error(), "no-write", err)
		}
		var resource dynamic.ResourceInterface
		expectedNS := in.Namespace
		if entry.Spec.Target.Scope == pkgactions.ScopeCluster {
			resource = in.Client.Resource(gvr)
			expectedNS = ""
		} else {
			resource = in.Client.Resource(gvr).Namespace(in.Namespace)
		}
		obj, err := resource.Get(ctx, in.Name, metav1.GetOptions{})
		if err != nil {
			return ActionOutcome{}, classifyKubernetesError(err, false)
		}
		if obj.GetUID() == "" || obj.GetResourceVersion() == "" || obj.GetName() != in.Name || obj.GetNamespace() != expectedNS || obj.GetKind() != entry.Spec.Target.Kind {
			return ActionOutcome{}, newError(http.StatusBadGateway, "", "Kubernetes returned a resource without the requested identity or version", "no-write", nil)
		}
		if !obj.GetDeletionTimestamp().IsZero() {
			return ActionOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeWorkloadTerminating, "the workload is being deleted", "no-write", nil)
		}
		prepared, err := prepare(entry, obj, ReviewInput{
			Namespace: in.Namespace,
			Name:      in.Name,
			Execute:   in.Execute,
			Now:       in.Now,
			Params:    in.Params,
		})
		if err != nil {
			var actionErr *Error
			if errors.As(err, &actionErr) {
				return ActionOutcome{}, actionErr
			}
			return ActionOutcome{}, newError(http.StatusBadGateway, "", err.Error(), "no-write", err)
		}
		previewToken, err := buildScalarPreviewToken(entry, gvr, obj, in.ConnectionID, prepared)
		if err != nil {
			return ActionOutcome{}, newError(http.StatusBadGateway, "", err.Error(), "no-write", err)
		}
		target := observedTargetFromUnstructured(entry.Spec.Target, obj)
		alreadySatisfied := prepared.AlreadySatisfied != nil && prepared.AlreadySatisfied(obj)

		if in.Execute && target.UID == in.UID && alreadySatisfied {
			return ActionOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeActionUnchanged, "the reviewed value is already present; no new write was sent. Check the live workload for its outcome", "no-write", nil)
		}
		if in.Execute && (target.UID != in.UID || (in.ExpectedResourceVersion != "" && in.ExpectedResourceVersion != target.ResourceVersion)) {
			return ActionOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeWorkloadChanged, "the target or proposed change differs from the reviewed action; inspect the live workload before considering another change", "no-write", nil)
		}

		var evidence ReviewEvidence
		if prepared.BindEvidence != nil && !alreadySatisfied {
			evidence, err = prepared.BindEvidence(ctx, in.Client, obj, previewToken)
			if err != nil {
				var actionErr *Error
				if errors.As(err, &actionErr) {
					return ActionOutcome{}, actionErr
				}
				return ActionOutcome{}, newError(http.StatusServiceUnavailable, ErrCodeRoutingEvidenceUnavailable, err.Error(), "no-write", err)
			}
			if evidence.PreviewToken != "" {
				previewToken = evidence.PreviewToken
			}
			if evidence.PreviewChange != nil {
				prepared.PreviewChange = evidence.PreviewChange(pkgactions.FieldChange{
					Field:  prepared.Field,
					Before: prepared.Before,
					After:  prepared.After,
					Effect: prepared.Effect,
				})
			}
			if evidence.ExecuteResult != nil {
				prepared.ExecuteResult = evidence.ExecuteResult
			}
		}

		if in.Execute && previewToken != in.PreviewToken {
			code := pkgactions.ErrCodeWorkloadChanged
			msg := "the target or proposed change differs from the reviewed action; inspect the live workload before considering another change"
			if prepared.TokenMismatchMessage != "" {
				msg = prepared.TokenMismatchMessage
			}
			if evidence.TokenMismatchCode != "" {
				code = evidence.TokenMismatchCode
				msg = evidence.TokenMismatchMessage
			}
			return ActionOutcome{}, newError(http.StatusConflict, code, msg, "no-write", nil)
		}
		if prepared.Plan != nil {
			if err := prepared.Plan(obj, &prepared); err != nil {
				var actionErr *Error
				if errors.As(err, &actionErr) {
					return ActionOutcome{}, actionErr
				}
				return ActionOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeWorkloadChanged, err.Error(), "no-write", err)
			}
		}
		if prepared.CheckLive != nil {
			if err := prepared.CheckLive(obj); err != nil {
				var actionErr *Error
				if errors.As(err, &actionErr) {
					return ActionOutcome{}, actionErr
				}
				return ActionOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeWorkloadChanged, err.Error(), "no-write", err)
			}
		}

		if !in.Execute {
			preview, err := buildScalarPreview(entry.Spec, target, previewToken, prepared)
			if err != nil {
				return ActionOutcome{}, newError(http.StatusBadGateway, "", err.Error(), "no-write", err)
			}
			return ActionOutcome{Entry: entry, Preview: &preview, AuditOutcome: "no-write"}, nil
		}

		if prepared.Execute == nil {
			return ActionOutcome{}, newError(http.StatusInternalServerError, "", "action has no execute handler", "no-write", nil)
		}
		stored, auditOutcome, err := prepared.Execute(ctx, in.Client, gvr, obj)
		if err != nil {
			var actionErr *Error
			if errors.As(err, &actionErr) {
				return ActionOutcome{}, actionErr
			}
			return ActionOutcome{}, classifyKubernetesError(err, true)
		}
		execRes, err := buildScalarExecuteResult(entry.Spec, target, stored, prepared)
		if err != nil {
			return ActionOutcome{}, newError(http.StatusBadGateway, pkgactions.ErrCodeActionUnconfirmed, err.Error(), "unconfirmed", err)
		}
		if auditOutcome == "" {
			auditOutcome = string(execRes.Outcome)
		}
		return ActionOutcome{Entry: entry, Execute: &execRes, AuditOutcome: auditOutcome}, nil
	}
}

func buildScalarPreview(spec pkgactions.Spec, target pkgactions.ObservedTarget, previewToken string, prepared PreparedReview) (pkgactions.ActionPreview, error) {
	changePayload := prepared.PreviewChange
	if changePayload == nil {
		changePayload = pkgactions.FieldChange{
			Field:  prepared.Field,
			Before: prepared.Before,
			After:  prepared.After,
			Effect: prepared.Effect,
		}
	}
	if _, known := pkgactions.LookupByID(spec.ID); known {
		return pkgactions.NewActionPreview(spec.ID, target, prepared.ExecuteParameters, previewToken, changePayload)
	}
	// Custom test registrations do not have a portable spec.
	if err := pkgactions.ValidateObservedTarget(spec, target); err != nil {
		return pkgactions.ActionPreview{}, err
	}
	if err := pkgactions.ValidatePreviewToken(previewToken); err != nil {
		return pkgactions.ActionPreview{}, err
	}
	rawParams, err := pkgactions.MarshalRawJSON(prepared.ExecuteParameters)
	if err != nil {
		return pkgactions.ActionPreview{}, err
	}
	rawChange, err := json.Marshal(changePayload)
	if err != nil {
		return pkgactions.ActionPreview{}, err
	}
	return pkgactions.ActionPreview{
		ActionID:     spec.ID,
		Target:       target,
		Parameters:   rawParams,
		PreviewToken: previewToken,
		Change:       rawChange,
	}, nil
}

func buildScalarExecuteResult(spec pkgactions.Spec, target pkgactions.ObservedTarget, stored *unstructured.Unstructured, prepared PreparedReview) (pkgactions.ActionExecuteResult, error) {
	outcome := prepared.Outcome
	if outcome == "" {
		outcome = pkgactions.OutcomeStored
	}
	var storedRV string
	var storedGen int64
	if stored != nil {
		storedRV = stored.GetResourceVersion()
		storedGen = max(stored.GetGeneration(), 0)
	}
	baseResult := pkgactions.FieldChangeResult{
		Field:           prepared.Field,
		Before:          prepared.Before,
		After:           prepared.After,
		Effect:          prepared.Effect,
		ResourceVersion: storedRV,
		Generation:      storedGen,
	}
	resultPayload := any(baseResult)
	if prepared.ExecuteResult != nil {
		resultPayload = prepared.ExecuteResult(stored, baseResult)
	}
	if _, known := pkgactions.LookupByID(spec.ID); known {
		return pkgactions.NewActionExecuteResult(spec.ID, target, outcome, resultPayload)
	}
	if err := pkgactions.ValidateObservedTarget(spec, target); err != nil {
		return pkgactions.ActionExecuteResult{}, err
	}
	rawResult, err := json.Marshal(resultPayload)
	if err != nil {
		return pkgactions.ActionExecuteResult{}, err
	}
	return pkgactions.ActionExecuteResult{
		ActionID: spec.ID,
		Target:   target,
		Outcome:  outcome,
		Result:   rawResult,
	}, nil
}

// The digest is a stale-preview check, not an authorization credential. Hub owns
// the human decision. Exclude observed status so a rollout progressing during
// review does not itself invalidate the intended write. Keep the spec and its
// ownership: a target can be adopted between preview and execution.
func buildScalarPreviewToken(entry Entry, gvr schema.GroupVersionResource, obj *unstructured.Unstructured, connectionID string, prepared PreparedReview) (string, error) {
	payload := make([]any, 0, 13+len(prepared.DigestMaterial))
	payload = append(payload,
		connectionID, entry.Spec.ID, gvr, obj.GetNamespace(), obj.GetName(), obj.GetUID(),
		obj.GetGeneration(), obj.Object["spec"], obj.GetLabels(), obj.GetAnnotations(),
		obj.GetOwnerReferences(), materialManagedFields(obj.GetManagedFields()), entry.Spec.Key.Action,
	)
	payload = append(payload, prepared.DigestMaterial...)
	digest, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(digest)
	return hex.EncodeToString(sum[:]), nil
}

// classifyKubernetesError maps Kubernetes API errors to resource action errors.
// When attemptedWrite is false (an unsuccessful initial GET), the audit outcome
// stays "no-write" so audit logs accurately record that no write was attempted.
func classifyKubernetesError(err error, attemptedWrite bool) *Error {
	outcome := "no-write"
	if attemptedWrite {
		outcome = "rejected"
	}
	var status apierrors.APIStatus
	switch {
	case apierrors.IsNotFound(err):
		return newError(http.StatusNotFound, pkgactions.ErrCodeWorkloadNotFound, "the workload was not found", outcome, err)
	case apierrors.IsConflict(err) || workloadrestart.IsImmutableUID(err):
		return newError(http.StatusConflict, pkgactions.ErrCodeWorkloadChanged, "Kubernetes rejected the change as conflicting; refresh the preview", outcome, err)
	case errors.As(err, &status) && status.Status().Code >= 400 && status.Status().Code < 500 && status.Status().Code != http.StatusRequestTimeout:
		return newError(int(status.Status().Code), "", err.Error(), outcome, err)
	case attemptedWrite:
		code := http.StatusBadGateway
		if errors.Is(err, context.DeadlineExceeded) || apierrors.IsTimeout(err) || apierrors.IsServerTimeout(err) {
			code = http.StatusGatewayTimeout
		}
		return newError(code, pkgactions.ErrCodeActionUnconfirmed, "Kubernetes did not confirm whether it applied the change. Inspect the live workload before taking further action: "+err.Error(), "unconfirmed", err)
	default:
		return newError(http.StatusBadGateway, "", "the live workload could not be read: "+err.Error(), outcome, err)
	}
}

func displayFieldPath(path []string) string {
	return strings.Join(path, ".")
}
