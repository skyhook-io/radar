package server

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"k8s.io/apimachinery/pkg/util/validation"
	kjson "sigs.k8s.io/json"
)

// workloadActionInput extends the portable ReviewRequest with HTTP-only
// hosted caller policy (requireUserIdentity).
type workloadActionInput struct {
	pkgactions.ReviewRequest
	RequireUserIdentity bool `json:"requireUserIdentity,omitempty"`
}

func (s *Server) actions() *resourceactions.Registry {
	if s != nil && s.actionRegistry != nil {
		return s.actionRegistry
	}
	return resourceactions.Default()
}

func resolveWorkloadAction(kind string, in workloadActionInput, execute bool, now time.Time) (resourceactions.Entry, error) {
	entry, _, err := resourceactions.Default().ResolveReviewed(resourceactions.ReviewedRequest{
		Route:    pkgactions.ReviewRouteScalar,
		Kind:     kind,
		Envelope: in.ReviewRequest,
		Execute:  execute,
		Now:      now,
	})
	return entry, err
}

func (s *Server) handleWorkloadActionPreview(w http.ResponseWriter, r *http.Request) {
	s.workloadAction(w, r, false)
}

func (s *Server) handleWorkloadActionExecute(w http.ResponseWriter, r *http.Request) {
	s.workloadAction(w, r, true)
}

func (s *Server) handleTypedResourceActionPreview(w http.ResponseWriter, r *http.Request) {
	s.typedResourceAction(w, r, false)
}

func (s *Server) handleTypedResourceActionExecute(w http.ResponseWriter, r *http.Request) {
	s.typedResourceAction(w, r, true)
}

func (s *Server) workloadActionScope(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	ns, name := chi.URLParam(r, "namespace"), chi.URLParam(r, "name")
	if len(validation.IsDNS1123Label(ns)) != 0 || len(validation.IsDNS1123Subdomain(name)) != 0 {
		s.writeError(w, http.StatusBadRequest, "a valid namespace and resource name are required")
		return "", "", false
	}
	if failure := outsideNamespacePin(k8s.BoundOrCurrent(r.Context()), ns); failure != nil {
		s.writeErrorCode(w, readStatusFor(failure.code), string(failure.code), failure.message)
		return "", "", false
	}
	return ns, name, true
}

func (s *Server) readWorkloadActionInput(w http.ResponseWriter, r *http.Request, in any) bool {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2048))
	if err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			s.writeError(w, http.StatusRequestEntityTooLarge, "request body is too large")
		} else {
			s.writeError(w, http.StatusBadRequest, "could not read request body")
		}
		return false
	}
	fieldErrors, err := kjson.UnmarshalStrict(data, in)
	if err != nil || len(fieldErrors) > 0 {
		s.writeError(w, http.StatusBadRequest, "invalid workload action: "+errors.Join(append(fieldErrors, err)...).Error())
		return false
	}
	return true
}

func (s *Server) parseReviewedActionRequest(w http.ResponseWriter, r *http.Request) (ns, name string, in workloadActionInput, ok bool) {
	ns, name, ok = s.workloadActionScope(w, r)
	if !ok {
		return "", "", workloadActionInput{}, false
	}
	if !s.readWorkloadActionInput(w, r, &in) {
		return "", "", workloadActionInput{}, false
	}
	return ns, name, in, true
}

func (s *Server) enforceReviewedUserIdentity(w http.ResponseWriter, r *http.Request, requireUser bool) bool {
	if !requireUser {
		return true
	}
	user := auth.UserFromContext(r.Context())
	if !s.authConfig.Enabled() || user == nil || strings.TrimSpace(user.Username) == "" || user.System || pkgauth.IsReservedPrincipal(user.Username) || pkgauth.IsBackgroundUsername(user.Username) || (pkgauth.UserTokenMode() && user.Token == "") {
		s.writeErrorCode(w, http.StatusForbidden, "workload_action_user_required", "this reviewed change requires an authenticated Kubernetes user")
		return false
	}
	return true
}

func (s *Server) writeReviewedActionError(w http.ResponseWriter, err error, audit *auth.AuditActionDetails) {
	var actionErr *resourceactions.Error
	if errors.As(err, &actionErr) {
		if actionErr.AuditOutcome != "" {
			audit.Outcome = actionErr.AuditOutcome
		}
		if len(actionErr.Details) > 0 {
			payload := make(map[string]any, len(actionErr.Details)+2)
			payload["error"] = actionErr.Message
			if actionErr.Code != "" {
				payload["error_code"] = actionErr.Code
			}
			for k, v := range actionErr.Details {
				payload[k] = v
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(actionErr.Status)
			s.writeJSON(w, payload)
			return
		}
		if actionErr.Code != "" {
			s.writeErrorCode(w, actionErr.Status, actionErr.Code, actionErr.Message)
		} else {
			s.writeError(w, actionErr.Status, actionErr.Message)
		}
		return
	}
	audit.Outcome = "rejected"
	s.writeError(w, http.StatusInternalServerError, err.Error())
}

// Both endpoints use the captured connection and caller's live Kubernetes
// identity. Preview issues only read-only checks. Execute applies one reviewed
// field using the UID and current resourceVersion at the API server, with no
// blind retry.
func (s *Server) workloadAction(w http.ResponseWriter, r *http.Request, execute bool) {
	s.reviewedAction(w, r, resourceactions.ReviewedRequest{
		Route: pkgactions.ReviewRouteScalar,
		Kind:  chi.URLParam(r, "kind"),
	}, execute)
}

func (s *Server) reviewedAction(w http.ResponseWriter, r *http.Request, base resourceactions.ReviewedRequest, execute bool) {
	ns, name, in, ok := s.parseReviewedActionRequest(w, r)
	if !ok {
		return
	}
	req := base
	req.Namespace = ns
	req.Name = name
	req.Envelope = in.ReviewRequest
	req.Execute = execute
	req.Now = time.Now()

	entry, params, err := s.actions().ResolveReviewed(req)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !s.enforceReviewedUserIdentity(w, r, in.RequireUserIdentity) {
		return
	}
	client := s.getDynamicClientForRequest(r)
	if client == nil {
		s.writeErrorCode(w, http.StatusServiceUnavailable, errCodeClusterUnavailable, "cluster client unavailable")
		return
	}
	audit := auth.AuditActionDetails{
		Action:      entry.Spec.Key.Action,
		Kind:        entry.Spec.Target.Kind,
		Group:       entry.Spec.Target.Group,
		Namespace:   ns,
		Name:        name,
		SelectedUID: in.UID,
		Source:      "reviewed-action",
		Outcome:     "no-write",
	}
	if execute {
		if crParams, ok := params.(pkgactions.ContainerResourcesParams); ok {
			audit.Container = crParams.Container
			audit.ResourceDimension = crParams.Resource
		}
		defer func() { auth.AuditLogAction(r, audit) }()
	}
	// In-cluster replicas can serve the same Hub-bound cluster. The Hub binds
	// the cluster ID to its approval. Desktop connections can switch locally.
	if connectionIdentityPublished() {
		req.ConnectionID = k8s.ConnectionFrom(r.Context()).ID()
	}
	req.Client = client

	outcome, err := s.actions().RunReviewed(r.Context(), entry, params, req)
	if err != nil {
		s.writeReviewedActionError(w, err, &audit)
		return
	}
	audit.Outcome = outcome.AuditOutcome
	s.writeReviewedActionOutcome(w, outcome)
}

// typedResourceAction serves POST /api/resource-actions/{group}/{kind}/{namespace}/{name}/{preview|execute}
// using the same connection binding, namespace enforcement, request-local
// Kubernetes identity, body limits, strict JSON decode, and audit rules as
// workloadAction. Only registered typed reviewed actions are served here.
func (s *Server) typedResourceAction(w http.ResponseWriter, r *http.Request, execute bool) {
	rawGroup := chi.URLParam(r, "group")
	if rawGroup == "" || strings.TrimSpace(rawGroup) != rawGroup {
		s.writeError(w, http.StatusBadRequest, "target API group is required")
		return
	}
	ns, name, in, ok := s.parseReviewedActionRequest(w, r)
	if !ok {
		return
	}
	group := resourceid.NormalizeGroup(rawGroup)
	now := time.Now()
	req := resourceactions.ReviewedRequest{
		Group:     group,
		HasGroup:  true,
		Kind:      chi.URLParam(r, "kind"),
		Namespace: ns,
		Name:      name,
		Envelope:  in.ReviewRequest,
		Execute:   execute,
		Now:       now,
	}
	entry, params, err := s.actions().ResolveTypedReviewed(req)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !s.enforceReviewedUserIdentity(w, r, in.RequireUserIdentity) {
		return
	}
	dynClient := s.getDynamicClientForRequest(r)
	typedClient := s.getClientForRequest(r)
	if entry.Spec.Family == pkgactions.FamilyPodEvict {
		if typedClient == nil {
			s.writeErrorCode(w, http.StatusServiceUnavailable, errCodeClusterUnavailable, "cluster client unavailable")
			return
		}
	} else if dynClient == nil {
		s.writeErrorCode(w, http.StatusServiceUnavailable, errCodeClusterUnavailable, "cluster client unavailable")
		return
	}
	audit := auth.AuditActionDetails{
		Action:      entry.Spec.Key.Action,
		Kind:        entry.Spec.Target.Kind,
		Group:       entry.Spec.Target.Group,
		Namespace:   ns,
		Name:        name,
		SelectedUID: in.UID,
		Source:      "reviewed-action",
		Outcome:     "no-write",
	}
	if execute {
		defer func() { auth.AuditLogAction(r, audit) }()
	}
	if connectionIdentityPublished() {
		req.ConnectionID = k8s.ConnectionFrom(r.Context()).ID()
	}
	req.Client = dynClient
	req.TypedClient = typedClient

	outcome, err := s.actions().RunTypedReviewed(r.Context(), entry, params, req)
	if err != nil {
		s.writeReviewedActionError(w, err, &audit)
		return
	}
	audit.Outcome = outcome.AuditOutcome
	if execute {
		s.writeJSON(w, outcome.Result)
		return
	}
	s.writeJSON(w, outcome.Preview)
}
