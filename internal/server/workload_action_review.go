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

// Both endpoints use the captured connection and caller's live Kubernetes
// identity. Preview issues only GET. Execute applies one reviewed field using
// the UID and current resourceVersion at the API server, with no blind retry.
func (s *Server) workloadAction(w http.ResponseWriter, r *http.Request, execute bool) {
	ns, name := chi.URLParam(r, "namespace"), chi.URLParam(r, "name")
	if len(validation.IsDNS1123Label(ns)) != 0 || len(validation.IsDNS1123Subdomain(name)) != 0 {
		s.writeError(w, http.StatusBadRequest, "a valid namespace and resource name are required")
		return
	}
	if failure := outsideNamespacePin(ns); failure != nil {
		s.writeErrorCode(w, readStatusFor(failure.code), string(failure.code), failure.message)
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2048))
	if err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			s.writeError(w, http.StatusRequestEntityTooLarge, "request body is too large")
		} else {
			s.writeError(w, http.StatusBadRequest, "could not read request body")
		}
		return
	}
	var in workloadActionInput
	fieldErrors, err := kjson.UnmarshalStrict(data, &in)
	if err != nil || len(fieldErrors) > 0 {
		s.writeError(w, http.StatusBadRequest, "invalid workload action: "+errors.Join(append(fieldErrors, err)...).Error())
		return
	}
	now := time.Now()
	req := resourceactions.ReviewedRequest{
		Kind:      chi.URLParam(r, "kind"),
		Namespace: ns,
		Name:      name,
		Envelope:  in.ReviewRequest,
		Execute:   execute,
		Now:       now,
	}
	entry, params, err := s.actions().ResolveReviewed(req)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if in.RequireUserIdentity {
		user := auth.UserFromContext(r.Context())
		if !s.authConfig.Enabled() || user == nil || strings.TrimSpace(user.Username) == "" || user.System || pkgauth.IsReservedPrincipal(user.Username) || pkgauth.IsBackgroundUsername(user.Username) || (pkgauth.UserTokenMode() && user.Token == "") {
			s.writeErrorCode(w, http.StatusForbidden, "workload_action_user_required", "this reviewed change requires an authenticated Kubernetes user")
			return
		}
	}
	client := s.getDynamicClientForRequest(r)
	if client == nil {
		s.writeErrorCode(w, http.StatusServiceUnavailable, errCodeClusterUnavailable, "cluster client unavailable")
		return
	}
	audit := auth.AuditActionDetails{
		Action:      entry.Spec.Key.Action,
		Kind:        entry.Spec.Target.Kind,
		Group:       entry.GVR.Group,
		Namespace:   ns,
		Name:        name,
		SelectedUID: in.UID,
		Source:      "reviewed-action",
		Outcome:     "no-write",
	}
	if execute {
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
		var actionErr *resourceactions.Error
		if errors.As(err, &actionErr) {
			if actionErr.AuditOutcome != "" {
				audit.Outcome = actionErr.AuditOutcome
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
		return
	}
	audit.Outcome = outcome.AuditOutcome
	s.writeJSON(w, outcome.View)
}
