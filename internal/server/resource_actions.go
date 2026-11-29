package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

const maxResourceActionBodyBytes = 16 << 10

func (s *Server) resourceActionEngine() *resourceactions.Engine {
	if s != nil && s.actionEngine != nil {
		return s.actionEngine
	}
	return resourceactions.DefaultEngine()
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

func (s *Server) writeResourceActionJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func (s *Server) writeResourceActionError(w http.ResponseWriter, err *resourceactions.Error) {
	if err == nil {
		return
	}
	s.writeResourceActionJSON(w, err.Status, err.Response())
}

func (s *Server) resolveResourceActionFromPath(r *http.Request) (resourceactions.ActionDefinition, *resourceactions.Error) {
	group := chi.URLParam(r, "group")
	kind := chi.URLParam(r, "kind")
	verb := chi.URLParam(r, "verb")
	key, ok := pkgactions.ActionKeyFromPath(group, kind, verb)
	if !ok {
		return resourceactions.ActionDefinition{}, resourceactions.ErrActionNotFound(pkgactions.ActionID(group + "/" + kind + "/" + verb))
	}
	def, found := s.resourceActionEngine().Lookup(key.ID())
	if !found {
		return resourceactions.ActionDefinition{}, resourceactions.ErrActionNotFound(key.ID())
	}
	return def, nil
}

func (s *Server) readResourceActionBody(w http.ResponseWriter, r *http.Request) ([]byte, *resourceactions.Error) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxResourceActionBodyBytes))
	if err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			return nil, &resourceactions.Error{
				Status:       http.StatusRequestEntityTooLarge,
				Code:         pkgactions.ErrCodeInvalidRequest,
				Message:      "request body is too large",
				Retry:        pkgactions.RetryNone,
				Dispatch:     pkgactions.DispatchNotDispatched,
				AuditOutcome: "rejected",
			}
		}
		return nil, resourceactions.ErrInvalidRequest("could not read request body")
	}
	return data, nil
}

func (s *Server) requiresAuthenticatedIdentity() bool {
	return s.authConfig.Enabled() || cloudMode() || s.cloudConnectCfg.CloudTunnelConfigured
}

func (s *Server) enforceResourceActionCaller(r *http.Request, execute bool) (pkgactions.CallerIdentity, *resourceactions.Error) {
	user := auth.UserFromContext(r.Context())
	if !s.requiresAuthenticatedIdentity() {
		if user != nil && strings.TrimSpace(user.Username) != "" {
			return callerFromUser(user), nil
		}
		return pkgactions.CallerIdentity{User: "local-kubeconfig", Groups: []string{}}, nil
	}

	if user == nil || strings.TrimSpace(user.Username) == "" {
		return pkgactions.CallerIdentity{}, resourceactions.ErrIdentityRequired(
			http.StatusUnauthorized,
			"an authenticated Kubernetes identity is required",
		)
	}

	if execute {
		if user.System || pkgauth.IsReservedPrincipal(user.Username) || pkgauth.IsBackgroundUsername(user.Username) {
			return pkgactions.CallerIdentity{}, resourceactions.ErrIdentityRequired(
				http.StatusForbidden,
				"executing a resource action requires an authenticated human identity",
			)
		}
		if pkgauth.UserTokenMode() && user.Token == "" {
			return pkgactions.CallerIdentity{}, resourceactions.ErrIdentityRequired(
				http.StatusUnauthorized,
				"a caller Kubernetes bearer token is required to execute this action",
			)
		}
	} else {
		// Read-only stages (access, preview, observe) may run with an authorized
		// read-only background identity under its own Kubernetes permissions.
		if pkgauth.UserTokenMode() && !user.System && user.Token == "" {
			return pkgactions.CallerIdentity{}, resourceactions.ErrIdentityRequired(
				http.StatusUnauthorized,
				"a caller Kubernetes bearer token is required",
			)
		}
	}
	return callerFromUser(user), nil
}

func callerFromUser(user *auth.User) pkgactions.CallerIdentity {
	groups := make([]string, len(user.Groups))
	copy(groups, user.Groups)
	return pkgactions.CallerIdentity{
		User:   user.Username,
		Groups: groups,
	}
}

func (s *Server) checkResourceActionNamespacePin(r *http.Request, scope pkgactions.TargetScope, namespace string) *resourceactions.Error {
	if scope == pkgactions.ScopeCluster {
		return nil
	}
	if failure := outsideNamespacePin(k8s.BoundOrCurrent(r.Context()), namespace); failure != nil {
		return resourceactions.ErrForbidden(failure.message, nil)
	}
	return nil
}

func (s *Server) admitResourceActionWrite(r *http.Request) (*http.Request, *resourceactions.Error) {
	admitted, err := k8s.CaptureServingConnection()
	if err != nil {
		return nil, resourceactions.ErrTemporarilyUnavailable(
			http.StatusServiceUnavailable,
			"Radar has no usable cluster connection right now; try again once connected",
			err,
		)
	}
	want := r.Header.Get(connectionHeader)
	if want == "" {
		want = r.URL.Query().Get(connectionParam)
	}
	if connectionIdentityPublished() && want != "" && want != admitted.ID() {
		return nil, resourceactions.ErrPreviewMismatch("the active cluster connection changed since preview")
	}
	return r.WithContext(admitted.Bind(r.Context())), nil
}

func (s *Server) buildResourceActionCall(r *http.Request, def resourceactions.ActionDefinition, caller pkgactions.CallerIdentity) (resourceactions.ActionCall, *resourceactions.Error) {
	dynClient := s.getDynamicClientForRequest(r)
	typedClient := s.getClientForRequest(r)
	if def.NeedsTypedClient {
		if typedClient == nil {
			return resourceactions.ActionCall{}, s.missingClientError(r)
		}
	} else if dynClient == nil {
		return resourceactions.ActionCall{}, s.missingClientError(r)
	}
	conn := k8s.BoundOrCurrent(r.Context())
	return resourceactions.ActionCall{
		Client:      dynClient,
		TypedClient: typedClient,
		ResolveGVR:  discoveryGVRResolver(conn.Discovery()),
		Caller:      caller,
		Now:         time.Now(),
	}, nil
}

func (s *Server) missingClientError(r *http.Request) *resourceactions.Error {
	if s.requiresAuthenticatedIdentity() && pkgauth.UserTokenMode() {
		if user := auth.UserFromContext(r.Context()); user == nil || (!user.System && user.Token == "") {
			return resourceactions.ErrIdentityRequired(http.StatusUnauthorized, "a caller Kubernetes bearer token is required")
		}
	}
	return resourceactions.ErrTemporarilyUnavailable(
		http.StatusServiceUnavailable,
		"cluster client is not available right now",
		nil,
	)
}

// handleResourceActionCatalog serves GET /api/resource-actions with the static,
// caller-independent catalog of D4 reviewable actions.
func (s *Server) handleResourceActionCatalog(w http.ResponseWriter, r *http.Request) {
	s.writeResourceActionJSON(w, http.StatusOK, s.resourceActionEngine().Catalog())
}

// handleResourceActionAccess serves POST /api/resource-actions/{group}/{kind}/{verb}/access.
func (s *Server) handleResourceActionAccess(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	def, actionErr := s.resolveResourceActionFromPath(r)
	if actionErr != nil {
		s.writeResourceActionError(w, actionErr)
		return
	}
	body, actionErr := s.readResourceActionBody(w, r)
	if actionErr != nil {
		s.writeResourceActionError(w, actionErr)
		return
	}
	var req pkgactions.AccessRequest
	if err := pkgactions.UnmarshalStrictObject(body, &req); err != nil {
		s.writeResourceActionError(w, resourceactions.ErrInvalidRequest(err.Error()))
		return
	}
	if req.ActionVersion != nil && *req.ActionVersion != def.ActionVersion {
		s.writeResourceActionError(w, resourceactions.ErrActionVersionMismatch(
			fmt.Sprintf("action %s is at version %d, requested %d", def.ID, def.ActionVersion, *req.ActionVersion),
		))
		return
	}
	if err := pkgactions.ValidateTargetRef(req.Target, def.Scope); err != nil {
		s.writeResourceActionError(w, resourceactions.ErrInvalidRequest(err.Error()))
		return
	}
	caller, actionErr := s.enforceResourceActionCaller(r, false)
	if actionErr != nil {
		s.writeResourceActionError(w, actionErr)
		return
	}
	if pinErr := s.checkResourceActionNamespacePin(r, def.Scope, req.Target.Namespace); pinErr != nil {
		s.writeResourceActionError(w, pinErr)
		return
	}

	conn := k8s.BoundOrCurrent(r.Context())
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	verdict := checkResourceActionAccess(
		ctx,
		s.getDynamicClientForRequest(r),
		conn.Discovery(),
		def,
		req.Target.Namespace,
		req.Target.Name,
	)
	s.writeResourceActionJSON(w, http.StatusOK, pkgactions.AccessResponse{
		ActionID:      def.ID,
		ActionVersion: def.ActionVersion,
		Access:        verdict,
		CheckedAs:     caller,
	})
}

// handleResourceActionPreview serves POST /api/resource-actions/{group}/{kind}/{verb}/preview.
func (s *Server) handleResourceActionPreview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	def, actionErr := s.resolveResourceActionFromPath(r)
	if actionErr != nil {
		s.writeResourceActionError(w, actionErr)
		return
	}
	body, actionErr := s.readResourceActionBody(w, r)
	if actionErr != nil {
		s.writeResourceActionError(w, actionErr)
		return
	}
	var req pkgactions.PreviewRequest
	if err := pkgactions.UnmarshalStrictObject(body, &req); err != nil {
		s.writeResourceActionError(w, resourceactions.ErrInvalidRequest(err.Error()))
		return
	}
	caller, actionErr := s.enforceResourceActionCaller(r, false)
	if actionErr != nil {
		s.writeResourceActionError(w, actionErr)
		return
	}
	if pinErr := s.checkResourceActionNamespacePin(r, def.Scope, req.Target.Namespace); pinErr != nil {
		s.writeResourceActionError(w, pinErr)
		return
	}
	call, actionErr := s.buildResourceActionCall(r, def, caller)
	if actionErr != nil {
		s.writeResourceActionError(w, actionErr)
		return
	}
	resp, actionErr := s.resourceActionEngine().Preview(r.Context(), def, call, req)
	if actionErr != nil {
		s.writeResourceActionError(w, actionErr)
		return
	}
	s.writeResourceActionJSON(w, http.StatusOK, resp)
}

// handleResourceActionExecute serves POST /api/resource-actions/{group}/{kind}/{verb}/execute.
func (s *Server) handleResourceActionExecute(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	def, actionErr := s.resolveResourceActionFromPath(r)
	if actionErr != nil {
		s.writeResourceActionError(w, actionErr)
		return
	}
	body, actionErr := s.readResourceActionBody(w, r)
	if actionErr != nil {
		s.writeResourceActionError(w, actionErr)
		return
	}
	var req pkgactions.ExecuteRequest
	if err := pkgactions.UnmarshalStrictObject(body, &req); err != nil {
		s.writeResourceActionError(w, resourceactions.ErrInvalidRequest(err.Error()))
		return
	}

	var selectedUID string
	if req.FromPreview != nil && len(req.FromPreview.Preconditions) > 0 {
		selectedUID = req.FromPreview.Preconditions[0].UID
	}
	audit := auth.AuditActionDetails{
		Action:       string(def.ID),
		Kind:         def.Key.Kind,
		Group:        def.Key.Group,
		Namespace:    req.Target.Namespace,
		Name:         req.Target.Name,
		SelectedUID:  selectedUID,
		InvocationID: req.ExecutionID,
		Source:       "resource-action",
		Outcome:      "rejected",
	}
	defer func() { auth.AuditLogAction(r, audit) }()

	caller, actionErr := s.enforceResourceActionCaller(r, true)
	if actionErr != nil {
		s.writeResourceActionError(w, actionErr.WithExecutionID(req.ExecutionID))
		return
	}
	admittedReq, actionErr := s.admitResourceActionWrite(r)
	if actionErr != nil {
		audit.Outcome = actionErr.AuditOutcome
		s.writeResourceActionError(w, actionErr.WithExecutionID(req.ExecutionID))
		return
	}
	r = admittedReq

	if pinErr := s.checkResourceActionNamespacePin(r, def.Scope, req.Target.Namespace); pinErr != nil {
		s.writeResourceActionError(w, pinErr.WithExecutionID(req.ExecutionID))
		return
	}
	call, actionErr := s.buildResourceActionCall(r, def, caller)
	if actionErr != nil {
		audit.Outcome = actionErr.AuditOutcome
		s.writeResourceActionError(w, actionErr.WithExecutionID(req.ExecutionID))
		return
	}

	resp, status, auditOutcome, actionErr := s.resourceActionEngine().Execute(r.Context(), def, call, req)
	if auditOutcome != "" {
		audit.Outcome = auditOutcome
	}
	if actionErr != nil {
		s.writeResourceActionError(w, actionErr)
		return
	}
	s.writeResourceActionJSON(w, status, resp)
}

// handleResourceActionObserve serves POST /api/resource-actions/{group}/{kind}/{verb}/observe.
func (s *Server) handleResourceActionObserve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	def, actionErr := s.resolveResourceActionFromPath(r)
	if actionErr != nil {
		s.writeResourceActionError(w, actionErr)
		return
	}
	body, actionErr := s.readResourceActionBody(w, r)
	if actionErr != nil {
		s.writeResourceActionError(w, actionErr)
		return
	}
	var req pkgactions.ObserveRequest
	if err := pkgactions.UnmarshalStrictObject(body, &req); err != nil {
		s.writeResourceActionError(w, resourceactions.ErrInvalidRequest(err.Error()))
		return
	}
	caller, actionErr := s.enforceResourceActionCaller(r, false)
	if actionErr != nil {
		s.writeResourceActionError(w, actionErr.WithExecutionID(req.ExecutionID))
		return
	}
	if pinErr := s.checkResourceActionNamespacePin(r, def.Scope, req.Target.Namespace); pinErr != nil {
		s.writeResourceActionError(w, pinErr.WithExecutionID(req.ExecutionID))
		return
	}
	call, actionErr := s.buildResourceActionCall(r, def, caller)
	if actionErr != nil {
		s.writeResourceActionError(w, actionErr.WithExecutionID(req.ExecutionID))
		return
	}
	resp, actionErr := s.resourceActionEngine().Observe(r.Context(), def, call, req)
	if actionErr != nil {
		s.writeResourceActionError(w, actionErr)
		return
	}
	s.writeResourceActionJSON(w, http.StatusOK, resp)
}
