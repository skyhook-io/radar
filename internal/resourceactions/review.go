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

	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/workloadrestart"
)

// Error codes returned by the reviewed action lifecycle.
const (
	ErrCodeWorkloadChanged      = "workload_changed"
	ErrCodeWorkloadTerminating  = "workload_terminating"
	ErrCodeWorkloadNotFound     = "workload_not_found"
	ErrCodeWorkloadPaused       = "workload_paused"
	ErrCodeRestartNotApplicable = "restart_not_applicable"
	ErrCodeActionUnchanged      = "workload_action_unchanged"
	ErrCodeActionNotStored      = "workload_action_not_stored"
	ErrCodeActionUnconfirmed    = "workload_action_unconfirmed"
)

// ErrUnsupportedAction reports that an action key is not registered or not reviewable.
var ErrUnsupportedAction = errors.New("unsupported resource action")

// Error is a typed refusal or failure from the reviewed action lifecycle,
// carrying HTTP status, stable wire error_code, and audit outcome.
type Error struct {
	Status       int
	Code         string
	Message      string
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

// ReviewedRequest carries the caller's validated reviewed preview/execute input
// and injected cluster client and connection identity.
type ReviewedRequest struct {
	Client       dynamic.Interface
	ConnectionID string
	Kind         string
	Group        string // Optional explicit API group; when HasGroup is true, exact group matching is enforced.
	HasGroup     bool
	Namespace    string
	Name         string
	Envelope     pkgactions.ReviewRequest
	Execute      bool
	Now          time.Time
}

// ReviewedOutcome carries the response view and audit details of a reviewed call.
type ReviewedOutcome struct {
	Entry        Entry
	View         pkgactions.ReviewView
	AuditOutcome string
}

// ResolveReviewed validates the request envelope, resolves the registered
// reviewable entry, and decodes its typed parameters without touching Kubernetes.
func (r *Registry) ResolveReviewed(req ReviewedRequest) (Entry, any, error) {
	now := req.Now
	if now.IsZero() {
		now = time.Now()
	}
	if err := pkgactions.ValidateReviewPreconditions(req.Envelope, req.Execute); err != nil {
		return Entry{}, nil, newError(http.StatusBadRequest, "", err.Error(), "no-write", err)
	}
	var (
		entry Entry
		ok    bool
	)
	if req.HasGroup {
		entry, ok = r.Resolve(req.Group, req.Kind, req.Envelope.Action)
	} else {
		entry, ok = r.ResolveUnqualified(req.Kind, req.Envelope.Action)
	}
	if !ok || !entry.Spec.Reviewable || entry.Review == nil {
		msg := fmt.Sprintf("action %q is not supported on %q", req.Envelope.Action, req.Kind)
		return Entry{}, nil, newError(http.StatusBadRequest, "", msg, "no-write", ErrUnsupportedAction)
	}
	params, err := pkgactions.DecodeReviewedParameters(entry.Spec, req.Envelope.Parameters, req.Execute, now)
	if err != nil {
		return Entry{}, nil, newError(http.StatusBadRequest, "", err.Error(), "no-write", err)
	}
	return entry, params, nil
}

// RunReviewed runs preview (req.Execute=false) or execute (req.Execute=true)
// for a resolved entry using the caller's injected dynamic client.
func (r *Registry) RunReviewed(ctx context.Context, entry Entry, params any, req ReviewedRequest) (ReviewedOutcome, error) {
	now := req.Now
	if now.IsZero() {
		now = time.Now()
	}
	if req.Client == nil {
		return ReviewedOutcome{}, newError(http.StatusServiceUnavailable, "cluster_unavailable", "cluster client unavailable", "no-write", nil)
	}
	obj, err := req.Client.Resource(entry.GVR).Namespace(req.Namespace).Get(ctx, req.Name, metav1.GetOptions{})
	if err != nil {
		return ReviewedOutcome{}, classifyKubernetesError(err, false)
	}
	if obj.GetUID() == "" || obj.GetResourceVersion() == "" || obj.GetName() != req.Name || obj.GetNamespace() != req.Namespace || obj.GetKind() != entry.Spec.Target.Kind {
		return ReviewedOutcome{}, newError(http.StatusBadGateway, "", "Kubernetes returned a resource without the requested identity or version", "no-write", nil)
	}
	if !obj.GetDeletionTimestamp().IsZero() {
		return ReviewedOutcome{}, newError(http.StatusConflict, ErrCodeWorkloadTerminating, "the workload is being deleted", "no-write", nil)
	}
	prepared, err := entry.Review(entry, obj, ReviewInput{
		Namespace: req.Namespace,
		Name:      req.Name,
		Execute:   req.Execute,
		Now:       now,
		Params:    params,
	})
	if err != nil {
		var actionErr *Error
		if errors.As(err, &actionErr) {
			return ReviewedOutcome{}, actionErr
		}
		return ReviewedOutcome{}, newError(http.StatusBadGateway, "", err.Error(), "no-write", err)
	}
	view, err := buildReviewView(entry, obj, req.ConnectionID, prepared)
	if err != nil {
		return ReviewedOutcome{}, newError(http.StatusBadGateway, "", err.Error(), "no-write", err)
	}
	if req.Execute && (view.UID != req.Envelope.UID || view.ReviewToken != req.Envelope.ReviewToken || (req.Envelope.ExpectedResourceVersion != "" && string(req.Envelope.ExpectedResourceVersion) != view.ResourceVersion)) {
		if view.UID == req.Envelope.UID && view.Before == view.After {
			return ReviewedOutcome{}, newError(http.StatusConflict, ErrCodeActionUnchanged, "the reviewed value is already present; no new write was sent. Check the live workload for its outcome", "no-write", nil)
		}
		return ReviewedOutcome{}, newError(http.StatusConflict, ErrCodeWorkloadChanged, "the target or proposed change differs from the reviewed action; inspect the live workload before considering another change", "no-write", nil)
	}
	if prepared.CheckLive != nil {
		if err := prepared.CheckLive(obj); err != nil {
			var actionErr *Error
			if errors.As(err, &actionErr) {
				return ReviewedOutcome{}, actionErr
			}
			return ReviewedOutcome{}, newError(http.StatusConflict, ErrCodeWorkloadChanged, err.Error(), "no-write", err)
		}
	}
	if !req.Execute {
		return ReviewedOutcome{Entry: entry, View: view, AuditOutcome: "no-write"}, nil
	}
	if prepared.Apply == nil {
		return ReviewedOutcome{}, newError(http.StatusInternalServerError, "", "action has no reviewed apply handler", "no-write", nil)
	}
	stored, err := prepared.Apply(ctx, req.Client, entry.GVR, obj)
	if err != nil {
		var actionErr *Error
		if errors.As(err, &actionErr) {
			return ReviewedOutcome{}, actionErr
		}
		return ReviewedOutcome{}, classifyKubernetesError(err, true)
	}
	if prepared.Verify != nil {
		if err := prepared.Verify(obj, stored); err != nil {
			var actionErr *Error
			if errors.As(err, &actionErr) {
				return ReviewedOutcome{}, actionErr
			}
			return ReviewedOutcome{}, newError(http.StatusConflict, ErrCodeActionNotStored, err.Error(), "reviewed-value-not-confirmed", err)
		}
	}
	view.Generation = max(stored.GetGeneration(), 0)
	view.ResourceVersion = stored.GetResourceVersion()
	return ReviewedOutcome{Entry: entry, View: view, AuditOutcome: "stored"}, nil
}

// The digest is a stale-review check, not an authorization credential. Hub owns
// the human decision. Exclude observed status so a rollout progressing during
// review does not itself invalidate the intended write. Keep the spec and its
// ownership: a target can be adopted between preview and execution.
func buildReviewView(entry Entry, obj *unstructured.Unstructured, connectionID string, prepared PreparedReview) (pkgactions.ReviewView, error) {
	var materialOwners []metav1.ManagedFieldsEntry
	for _, owner := range obj.GetManagedFields() {
		if owner.Subresource == "status" {
			continue
		}
		owner.Time = nil
		materialOwners = append(materialOwners, owner)
	}
	payload := make([]any, 0, 12+len(prepared.DigestMaterial))
	payload = append(payload,
		connectionID, entry.GVR, obj.GetNamespace(), obj.GetName(), obj.GetUID(),
		obj.GetGeneration(), obj.Object["spec"], obj.GetLabels(), obj.GetAnnotations(),
		obj.GetOwnerReferences(), materialOwners, entry.Spec.Key.Action,
	)
	payload = append(payload, prepared.DigestMaterial...)
	digest, err := json.Marshal(payload)
	if err != nil {
		return pkgactions.ReviewView{}, err
	}
	sum := sha256.Sum256(digest)
	return pkgactions.ReviewView{
		Action:          entry.Spec.Key.Action,
		Kind:            entry.Spec.Target.Kind,
		Namespace:       obj.GetNamespace(),
		Name:            obj.GetName(),
		UID:             string(obj.GetUID()),
		ResourceVersion: obj.GetResourceVersion(),
		Generation:      max(obj.GetGeneration(), 0),
		ReviewToken:     hex.EncodeToString(sum[:]),
		Field:           prepared.Field,
		Before:          prepared.Before,
		After:           prepared.After,
		Effect:          prepared.Effect,
	}, nil
}

func classifyKubernetesError(err error, attemptedWrite bool) *Error {
	var status apierrors.APIStatus
	switch {
	case apierrors.IsNotFound(err):
		return newError(http.StatusNotFound, ErrCodeWorkloadNotFound, "the workload was not found", "rejected", err)
	case apierrors.IsConflict(err) || workloadrestart.IsImmutableUID(err):
		return newError(http.StatusConflict, ErrCodeWorkloadChanged, "Kubernetes rejected the change as conflicting; refresh the preview", "rejected", err)
	case errors.As(err, &status) && status.Status().Code >= 400 && status.Status().Code < 500 && status.Status().Code != http.StatusRequestTimeout:
		return newError(int(status.Status().Code), "", err.Error(), "rejected", err)
	case attemptedWrite:
		code := http.StatusBadGateway
		if errors.Is(err, context.DeadlineExceeded) || apierrors.IsTimeout(err) || apierrors.IsServerTimeout(err) {
			code = http.StatusGatewayTimeout
		}
		return newError(code, ErrCodeActionUnconfirmed, "Kubernetes did not confirm whether it applied the change. Inspect the live workload before taking further action: "+err.Error(), "unconfirmed", err)
	default:
		return newError(http.StatusBadGateway, "", "the live workload could not be read: "+err.Error(), "rejected", err)
	}
}

func gvrForTarget(target pkgactions.TargetResource) schema.GroupVersionResource {
	return schema.GroupVersionResource{
		Group:    target.Group,
		Version:  target.Version,
		Resource: target.Resource,
	}
}

func displayFieldPath(path []string) string {
	return strings.Join(path, ".")
}
