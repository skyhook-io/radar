package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func (s *Server) actions() *resourceactions.Registry {
	if s != nil && s.actionRegistry != nil {
		return s.actionRegistry
	}
	return resourceactions.Default()
}

func discoveryGVRResolver(disc *k8s.ResourceDiscovery) resourceactions.GVRResolver {
	if disc == nil {
		return nil
	}
	return func(group, kind, resource string) (schema.GroupVersionResource, bool) {
		lookup := kind
		if lookup == "" {
			lookup = resource
		}
		if lookup == "" {
			return schema.GroupVersionResource{}, false
		}
		if gvr, ok := disc.GetGVRWithGroup(lookup, group); ok {
			return gvr, true
		}
		if resource != "" && resource != lookup {
			return disc.GetGVRWithGroup(resource, group)
		}
		return schema.GroupVersionResource{}, false
	}
}

func (s *Server) handleResourceActionAccess(w http.ResponseWriter, r *http.Request) {
	entry, _, req, _, ok := s.parseAndResolveResourceAction(w, r, pkgactions.StageAccess)
	if !ok {
		return
	}
	conn := k8s.BoundOrCurrent(r.Context())
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	verdict := checkResourceActionAccess(
		ctx,
		s.getDynamicClientForRequest(r),
		conn.Discovery(),
		entry,
		req.Target.Namespace,
		req.Target.Name,
	)
	s.writeJSON(w, pkgactions.ActionAccessResponse{
		ActionID: entry.Spec.ID,
		Access:   verdict,
	})
}

func (s *Server) handleResourceActionPreview(w http.ResponseWriter, r *http.Request) {
	s.runResourceAction(w, r, pkgactions.StagePreview)
}

func (s *Server) handleResourceActionExecute(w http.ResponseWriter, r *http.Request) {
	s.runResourceAction(w, r, pkgactions.StageExecute)
}

func (s *Server) parseAndResolveResourceAction(w http.ResponseWriter, r *http.Request, stage pkgactions.ActionStage) (resourceactions.Entry, any, pkgactions.ActionRequest, time.Time, bool) {
	w.Header().Set("Cache-Control", "private, no-store")
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2048))
	if err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			s.writeError(w, http.StatusRequestEntityTooLarge, "request body is too large")
		} else {
			s.writeError(w, http.StatusBadRequest, "could not read request body")
		}
		return resourceactions.Entry{}, nil, pkgactions.ActionRequest{}, time.Time{}, false
	}
	req, err := pkgactions.DecodeActionRequest(data)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return resourceactions.Entry{}, nil, pkgactions.ActionRequest{}, time.Time{}, false
	}

	now := time.Now()
	entry, params, err := s.actions().ResolveAction(resourceactions.ActionCall{
		Request: req,
		Stage:   stage,
		Now:     now,
	})
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return resourceactions.Entry{}, nil, pkgactions.ActionRequest{}, time.Time{}, false
	}

	if entry.Spec.Target.Scope != pkgactions.ScopeCluster {
		if failure := outsideNamespacePin(k8s.BoundOrCurrent(r.Context()), req.Target.Namespace); failure != nil {
			s.writeErrorCode(w, readStatusFor(failure.code), string(failure.code), failure.message)
			return resourceactions.Entry{}, nil, pkgactions.ActionRequest{}, time.Time{}, false
		}
	}

	if !s.enforceReviewedUserIdentity(w, r, req.RequireUserIdentity) {
		return resourceactions.Entry{}, nil, pkgactions.ActionRequest{}, time.Time{}, false
	}

	return entry, params, req, now, true
}

func (s *Server) enforceReviewedUserIdentity(w http.ResponseWriter, r *http.Request, requireUser bool) bool {
	if !requireUser {
		return true
	}
	user := auth.UserFromContext(r.Context())
	if !s.authConfig.Enabled() || user == nil || strings.TrimSpace(user.Username) == "" || user.System || pkgauth.IsReservedPrincipal(user.Username) || pkgauth.IsBackgroundUsername(user.Username) || (pkgauth.UserTokenMode() && user.Token == "") {
		s.writeErrorCode(w, http.StatusForbidden, "workload_action_user_required", "this resource action requires an authenticated Kubernetes user")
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

// runResourceAction serves POST /api/resource-actions/{preview,execute} using
// the captured cluster connection, request-local caller identity, strict JSON
// admission, and audit logging.
func (s *Server) runResourceAction(w http.ResponseWriter, r *http.Request, stage pkgactions.ActionStage) {
	entry, params, req, now, ok := s.parseAndResolveResourceAction(w, r, stage)
	if !ok {
		return
	}
	execute := stage == pkgactions.StageExecute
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

	var selectedUID string
	if req.Review != nil {
		selectedUID = req.Review.UID
	}
	audit := auth.AuditActionDetails{
		Action:      entry.Spec.Key.Action,
		Kind:        entry.Spec.Target.Kind,
		Group:       entry.Spec.Target.Group,
		Namespace:   req.Target.Namespace,
		Name:        req.Target.Name,
		SelectedUID: selectedUID,
		Source:      "resource-action",
		Outcome:     "no-write",
	}
	if execute {
		if crParams, ok := params.(pkgactions.ContainerResourcesParams); ok {
			audit.Container = crParams.Container
			audit.ResourceDimension = crParams.Resource
		}
		defer func() { auth.AuditLogAction(r, audit) }()
	}

	conn := k8s.BoundOrCurrent(r.Context())
	call := resourceactions.ActionCall{
		Client:      dynClient,
		TypedClient: typedClient,
		ResolveGVR:  discoveryGVRResolver(conn.Discovery()),
		Request:     req,
		Stage:       stage,
		Now:         now,
	}
	// In-cluster replicas can serve the same Hub-bound cluster. The Hub binds
	// the cluster ID to its approval. Desktop connections can switch locally.
	if connectionIdentityPublished() {
		call.ConnectionID = k8s.ConnectionFrom(r.Context()).ID()
	}

	outcome, err := s.actions().RunAction(r.Context(), entry, params, call)
	if err != nil {
		s.writeReviewedActionError(w, err, &audit)
		return
	}
	audit.Outcome = outcome.AuditOutcome
	if execute {
		s.writeJSON(w, outcome.Execute)
		return
	}
	s.writeJSON(w, outcome.Preview)
}
