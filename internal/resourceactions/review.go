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
	ErrCodeResourceContainerMissing      = "resource_container_missing"
	ErrCodeResourceQuantityUnsupported   = "resource_quantity_unsupported"
	ErrCodeResourcePodBudget             = "resource_pod_budget"
	ErrCodeResourceRequestRequired       = "resource_request_required"
	ErrCodeResourceRequestExceedsLimit   = "resource_request_exceeds_limit"
)

// ErrUnsupportedAction reports that an action key is not registered or not reviewable.
var ErrUnsupportedAction = errors.New("unsupported resource action")

// Error is a typed refusal or failure from the reviewed action lifecycle,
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

// ReviewedRequest carries the caller's validated reviewed preview/execute input
// and injected cluster client and connection identity.
type ReviewedRequest struct {
	Client       dynamic.Interface
	TypedClient  kubernetes.Interface
	ResolveGVR   GVRResolver
	ConnectionID string
	Route        pkgactions.ReviewRoute // Optional review route; defaults to ReviewRouteScalar for ResolveReviewed/RunReviewed.
	Kind         string
	Group        string // Optional explicit API group; when HasGroup is true, exact group matching is enforced.
	HasGroup     bool
	Namespace    string
	Name         string
	Envelope     pkgactions.ReviewRequest
	Execute      bool
	Now          time.Time
}

// ReviewedOutcome carries the response view, optional action-specific response
// facts kept separate from ReviewView, and audit details of a reviewed call.
type ReviewedOutcome struct {
	Entry        Entry
	View         pkgactions.ReviewView
	Facts        any
	AuditOutcome string
}

func matchesReviewRoute(entryRoute, wantRoute pkgactions.ReviewRoute) bool {
	if wantRoute == "" || wantRoute == pkgactions.ReviewRouteScalar {
		return entryRoute == "" || entryRoute == pkgactions.ReviewRouteScalar
	}
	return entryRoute == wantRoute
}

// ResolveReviewedEntry resolves a registered scalar or Service reviewed entry
// for route without validating review preconditions or decoding parameters.
// Typed reviewed actions are intentionally excluded.
func (r *Registry) ResolveReviewedEntry(route pkgactions.ReviewRoute, group string, hasGroup bool, kind, action string) (Entry, bool) {
	if r == nil {
		return Entry{}, false
	}
	switch route {
	case pkgactions.ReviewRouteScalar:
	case pkgactions.ReviewRouteService:
		if !hasGroup {
			return Entry{}, false
		}
	default:
		return Entry{}, false
	}
	var (
		entry Entry
		ok    bool
	)
	if hasGroup {
		entry, ok = r.Resolve(group, kind, action)
	} else {
		entry, ok = r.ResolveUnqualified(kind, action)
	}
	if !ok || !entry.Spec.Reviewable || entry.Review == nil || !matchesReviewRoute(entry.Spec.ReviewRoute, route) {
		return Entry{}, false
	}
	return entry, true
}

// ResolveReviewed validates the request envelope, resolves the registered
// reviewable entry for req.Route (defaulting to ReviewRouteScalar), and decodes
// its typed parameters without touching Kubernetes.
func (r *Registry) ResolveReviewed(req ReviewedRequest) (Entry, any, error) {
	now := req.Now
	if now.IsZero() {
		now = time.Now()
	}
	wantRoute := req.Route
	if wantRoute == "" {
		wantRoute = pkgactions.ReviewRouteScalar
	}
	if err := pkgactions.ValidateReviewPreconditions(req.Envelope, req.Execute); err != nil {
		return Entry{}, nil, newError(http.StatusBadRequest, "", err.Error(), "no-write", err)
	}
	entry, ok := r.ResolveReviewedEntry(wantRoute, req.Group, req.HasGroup, req.Kind, req.Envelope.Action)
	if !ok {
		if wantRoute == pkgactions.ReviewRouteScalar && !req.HasGroup {
			if svcEntry, svcOK := r.Resolve("", req.Kind, req.Envelope.Action); svcOK && svcEntry.Spec.ReviewRoute == pkgactions.ReviewRouteService {
				return Entry{}, nil, newError(http.StatusBadRequest, "", "use the Service action endpoint for a Service selector change", "no-write", ErrUnsupportedAction)
			}
		}
		msg := fmt.Sprintf("action %q is not supported on %q", req.Envelope.Action, req.Kind)
		return Entry{}, nil, newError(http.StatusBadRequest, "", msg, "no-write", ErrUnsupportedAction)
	}
	params, err := pkgactions.DecodeReviewedParameters(entry.Spec, req.Envelope.Parameters, req.Execute, now)
	if err != nil {
		return Entry{}, nil, newError(http.StatusBadRequest, "", err.Error(), "no-write", err)
	}
	return entry, params, nil
}

// ResolveTypedReviewed validates the request envelope, resolves an exact
// group-qualified typed reviewed entry, and decodes its typed parameters without
// touching Kubernetes.
func (r *Registry) ResolveTypedReviewed(req ReviewedRequest) (Entry, any, error) {
	now := req.Now
	if now.IsZero() {
		now = time.Now()
	}
	if !req.HasGroup {
		return Entry{}, nil, newError(http.StatusBadRequest, "", "explicit API group is required", "no-write", ErrUnsupportedAction)
	}
	if err := pkgactions.ValidateReviewPreconditions(req.Envelope, req.Execute); err != nil {
		return Entry{}, nil, newError(http.StatusBadRequest, "", err.Error(), "no-write", err)
	}
	entry, ok := r.Lookup(pkgactions.ActionKey{
		Group:  req.Group,
		Kind:   req.Kind,
		Action: req.Envelope.Action,
	})
	if !ok || !entry.Spec.Reviewable || entry.Spec.ReviewRoute != pkgactions.ReviewRouteTyped || entry.TypedReview == nil {
		groupLabel := req.Group
		if groupLabel == "" {
			groupLabel = "core"
		}
		msg := fmt.Sprintf("action %q is not supported on %s/%s", req.Envelope.Action, groupLabel, req.Kind)
		return Entry{}, nil, newError(http.StatusBadRequest, "", msg, "no-write", ErrUnsupportedAction)
	}
	params, err := pkgactions.DecodeReviewedParameters(entry.Spec, req.Envelope.Parameters, req.Execute, now)
	if err != nil {
		return Entry{}, nil, newError(http.StatusBadRequest, "", err.Error(), "no-write", err)
	}
	return entry, params, nil
}

// RunTypedReviewed runs preview (req.Execute=false) or execute (req.Execute=true)
// for a resolved typed reviewed entry using the caller's request-local clients.
func (r *Registry) RunTypedReviewed(ctx context.Context, entry Entry, params any, req ReviewedRequest) (TypedReviewedOutcome, error) {
	now := req.Now
	if now.IsZero() {
		now = time.Now()
	}
	if entry.TypedReview == nil || !entry.Spec.Reviewable || entry.Spec.ReviewRoute != pkgactions.ReviewRouteTyped {
		return TypedReviewedOutcome{}, newError(http.StatusBadRequest, "", fmt.Sprintf("action %q does not support typed review", entry.Spec.ID), "no-write", ErrUnsupportedAction)
	}
	outcome, err := entry.TypedReview(ctx, entry, TypedReviewInput{
		Client:                  req.Client,
		TypedClient:             req.TypedClient,
		ResolveGVR:              req.ResolveGVR,
		ConnectionID:            req.ConnectionID,
		Namespace:               req.Namespace,
		Name:                    req.Name,
		Execute:                 req.Execute,
		Now:                     now,
		Params:                  params,
		UID:                     req.Envelope.UID,
		ReviewToken:             req.Envelope.ReviewToken,
		ExpectedResourceVersion: string(req.Envelope.ExpectedResourceVersion),
	})
	if err != nil {
		var actionErr *Error
		if errors.As(err, &actionErr) {
			return TypedReviewedOutcome{}, actionErr
		}
		return TypedReviewedOutcome{}, newError(http.StatusInternalServerError, "", err.Error(), "no-write", err)
	}
	outcome.Entry = entry
	if req.Execute {
		if outcome.Result == nil || outcome.Result.ActionID != entry.Spec.ID {
			return TypedReviewedOutcome{}, newError(http.StatusInternalServerError, "", "typed execute handler returned an invalid result envelope", "unconfirmed", nil)
		}
		if outcome.AuditOutcome == "" {
			outcome.AuditOutcome = "stored"
		}
	} else {
		if outcome.Preview == nil || outcome.Preview.ActionID != entry.Spec.ID {
			return TypedReviewedOutcome{}, newError(http.StatusInternalServerError, "", "typed preview handler returned an invalid preview envelope", "no-write", nil)
		}
		if outcome.AuditOutcome == "" {
			outcome.AuditOutcome = "no-write"
		}
	}
	return outcome, nil
}

// RunReviewed runs preview (req.Execute=false) or execute (req.Execute=true)
// for a resolved entry using the caller's injected dynamic client.
func (r *Registry) RunReviewed(ctx context.Context, entry Entry, params any, req ReviewedRequest) (ReviewedOutcome, error) {
	now := req.Now
	if now.IsZero() {
		now = time.Now()
	}
	if entry.Review == nil || !entry.Spec.Reviewable || (req.Route != "" && !matchesReviewRoute(entry.Spec.ReviewRoute, req.Route)) {
		return ReviewedOutcome{}, newError(http.StatusBadRequest, "", fmt.Sprintf("action %q is not supported on this review route", entry.Spec.ID), "no-write", ErrUnsupportedAction)
	}
	if req.Client == nil {
		return ReviewedOutcome{}, newError(http.StatusServiceUnavailable, "cluster_unavailable", "cluster client unavailable", "no-write", nil)
	}
	gvr, err := entry.ResolveGVR(req.ResolveGVR)
	if err != nil {
		return ReviewedOutcome{}, newError(http.StatusNotFound, pkgactions.ErrCodeWorkloadNotFound, err.Error(), "no-write", err)
	}
	var resource dynamic.ResourceInterface
	if entry.Spec.Target.Scope == pkgactions.ScopeCluster {
		resource = req.Client.Resource(gvr)
	} else {
		resource = req.Client.Resource(gvr).Namespace(req.Namespace)
	}
	obj, err := resource.Get(ctx, req.Name, metav1.GetOptions{})
	if err != nil {
		return ReviewedOutcome{}, classifyKubernetesError(err, false)
	}
	expectedNS := req.Namespace
	if entry.Spec.Target.Scope == pkgactions.ScopeCluster {
		expectedNS = ""
	}
	if obj.GetUID() == "" || obj.GetResourceVersion() == "" || obj.GetName() != req.Name || obj.GetNamespace() != expectedNS || obj.GetKind() != entry.Spec.Target.Kind {
		return ReviewedOutcome{}, newError(http.StatusBadGateway, "", "Kubernetes returned a resource without the requested identity or version", "no-write", nil)
	}
	if !obj.GetDeletionTimestamp().IsZero() {
		return ReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeWorkloadTerminating, "the workload is being deleted", "no-write", nil)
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
	view, err := buildReviewView(entry, gvr, obj, req.ConnectionID, prepared)
	if err != nil {
		return ReviewedOutcome{}, newError(http.StatusBadGateway, "", err.Error(), "no-write", err)
	}
	var evidence ReviewEvidence
	if prepared.Plan != nil {
		// Actions that supply Plan verify stale-review identity, version, and
		// token before interpreting the replacement spec or checking whether
		// one desired key was already applied.
		if req.Execute && (view.UID != req.Envelope.UID || (req.Envelope.ExpectedResourceVersion != "" && string(req.Envelope.ExpectedResourceVersion) != view.ResourceVersion) || view.ReviewToken != req.Envelope.ReviewToken) {
			msg := prepared.TokenMismatchMessage
			if msg == "" {
				msg = "the target or proposed change differs from the reviewed action; inspect the live workload before considering another change"
			}
			return ReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeWorkloadChanged, msg, "no-write", nil)
		}
		if err := prepared.Plan(obj, &view); err != nil {
			var actionErr *Error
			if errors.As(err, &actionErr) {
				return ReviewedOutcome{}, actionErr
			}
			return ReviewedOutcome{}, newError(http.StatusBadGateway, "", err.Error(), "no-write", err)
		}
		if view.Before == view.After {
			msg := "the target is already in the requested state"
			if req.Execute {
				msg = "the reviewed value is already present; no new write was sent. Check the live resource for its outcome"
			}
			return ReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeActionUnchanged, msg, "no-write", nil)
		}
	} else {
		alreadySatisfied := prepared.AlreadySatisfied != nil && prepared.AlreadySatisfied(obj)
		if req.Execute && view.UID == req.Envelope.UID && alreadySatisfied {
			return ReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeActionUnchanged, "the reviewed value is already present; no new write was sent. Check the live workload for its outcome", "no-write", nil)
		}
		if req.Execute && (view.UID != req.Envelope.UID || (req.Envelope.ExpectedResourceVersion != "" && string(req.Envelope.ExpectedResourceVersion) != view.ResourceVersion)) {
			return ReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeWorkloadChanged, "the target or proposed change differs from the reviewed action; inspect the live workload before considering another change", "no-write", nil)
		}
		if prepared.BindEvidence != nil && !alreadySatisfied {
			evidence, err = prepared.BindEvidence(ctx, req.Client, obj, view.ReviewToken)
			if err != nil {
				var actionErr *Error
				if errors.As(err, &actionErr) {
					return ReviewedOutcome{}, actionErr
				}
				return ReviewedOutcome{}, newError(http.StatusServiceUnavailable, ErrCodeRoutingEvidenceUnavailable, err.Error(), "no-write", err)
			}
			if evidence.ReviewToken != "" {
				view.ReviewToken = evidence.ReviewToken
			}
		}
		if req.Execute && view.ReviewToken != req.Envelope.ReviewToken {
			code := pkgactions.ErrCodeWorkloadChanged
			msg := "the target or proposed change differs from the reviewed action; inspect the live workload before considering another change"
			if evidence.TokenMismatchCode != "" {
				code = evidence.TokenMismatchCode
				msg = evidence.TokenMismatchMessage
			}
			return ReviewedOutcome{}, newError(http.StatusConflict, code, msg, "no-write", nil)
		}
	}
	if prepared.CheckLive != nil {
		if err := prepared.CheckLive(obj); err != nil {
			var actionErr *Error
			if errors.As(err, &actionErr) {
				return ReviewedOutcome{}, actionErr
			}
			return ReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeWorkloadChanged, err.Error(), "no-write", err)
		}
	}
	facts := prepared.Facts
	if evidence.Facts != nil {
		facts = evidence.Facts
	}
	if !req.Execute {
		return ReviewedOutcome{Entry: entry, View: view, Facts: facts, AuditOutcome: "no-write"}, nil
	}
	if prepared.Execute == nil {
		return ReviewedOutcome{}, newError(http.StatusInternalServerError, "", "action has no reviewed execute handler", "no-write", nil)
	}
	auditOutcome, err := prepared.Execute(ctx, req.Client, gvr, obj, &view)
	if err != nil {
		var actionErr *Error
		if errors.As(err, &actionErr) {
			return ReviewedOutcome{}, actionErr
		}
		return ReviewedOutcome{}, classifyKubernetesError(err, true)
	}
	if auditOutcome == "" {
		auditOutcome = "stored"
	}
	return ReviewedOutcome{Entry: entry, View: view, Facts: facts, AuditOutcome: auditOutcome}, nil
}

// The digest is a stale-review check, not an authorization credential. Hub owns
// the human decision. Exclude observed status so a rollout progressing during
// review does not itself invalidate the intended write. Keep the spec and its
// ownership: a target can be adopted between preview and execution.
func buildReviewView(entry Entry, gvr schema.GroupVersionResource, obj *unstructured.Unstructured, connectionID string, prepared PreparedReview) (pkgactions.ReviewView, error) {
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
		connectionID, gvr, obj.GetNamespace(), obj.GetName(), obj.GetUID(),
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

// classifyKubernetesError maps Kubernetes API errors to reviewed action errors.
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
