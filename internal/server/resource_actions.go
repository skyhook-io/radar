package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/cloud"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/k8score"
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

func (s *Server) decodeResourceActionRequest(w http.ResponseWriter, r *http.Request, dst any) (resourceactions.ActionDefinition, *resourceactions.Error) {
	w.Header().Set("Cache-Control", "private, no-store")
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
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxResourceActionBodyBytes))
	if err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			return resourceactions.ActionDefinition{}, &resourceactions.Error{
				Status:       http.StatusRequestEntityTooLarge,
				Code:         pkgactions.ErrCodeInvalidRequest,
				Message:      "request body is too large",
				Retry:        pkgactions.RetryNone,
				Dispatch:     pkgactions.DispatchNotDispatched,
				AuditOutcome: "rejected",
			}
		}
		return resourceactions.ActionDefinition{}, resourceactions.ErrInvalidRequest("could not read request body")
	}
	if err := resourceactions.UnmarshalStrictObject(body, dst); err != nil {
		return resourceactions.ActionDefinition{}, resourceactions.ErrInvalidRequest(err.Error())
	}
	return def, nil
}

func (s *Server) requiresAuthenticatedIdentity(r *http.Request) bool {
	return s.authConfig.Enabled() ||
		cloudMode() ||
		s.cloudConnectCfg.CloudTunnelConfigured ||
		cloud.IsAuthenticatedTunnelRequest(r.Context())
}

func (s *Server) resourceActionNeedsSignIn(r *http.Request, def resourceactions.ActionDefinition) bool {
	return def.SignInWhenShared && s.sharedListener() && !s.requiresAuthenticatedIdentity(r)
}

// offeredResourceActionIDs lists the actions this Radar carries out for the
// request, so a UI doesn't offer one that every call would refuse.
func (s *Server) offeredResourceActionIDs(r *http.Request) []pkgactions.ActionID {
	engine := s.resourceActionEngine()
	return slices.DeleteFunc(engine.ActionIDs(), func(id pkgactions.ActionID) bool {
		def, ok := engine.Lookup(id)
		return !ok || s.resourceActionNeedsSignIn(r, def)
	})
}

func (s *Server) enforceResourceActionCaller(r *http.Request, def resourceactions.ActionDefinition, execute bool) (pkgactions.CallerIdentity, *resourceactions.Error) {
	return ResourceActionCaller(r.Context(), s.resourceActionNeedsSignIn(r, def), s.requiresAuthenticatedIdentity(r), execute)
}

func ResourceActionCaller(ctx context.Context, needsSignIn, requiresIdentity, execute bool) (pkgactions.CallerIdentity, *resourceactions.Error) {
	if needsSignIn {
		return pkgactions.CallerIdentity{}, resourceactions.ErrIdentityRequired(
			http.StatusForbidden,
			"This Radar has no sign-in, so it can't tell who is asking. Turn on sign-in to use this action.",
		)
	}
	user := auth.UserFromContext(ctx)
	if !requiresIdentity {
		if user != nil && strings.TrimSpace(user.Username) != "" {
			return callerFromUser(user), nil
		}
		if k8s.IsInCluster() {
			return pkgactions.CallerIdentity{User: "in-cluster-serviceaccount", Groups: []string{}}, nil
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
	} else if pkgauth.UserTokenMode() && !user.System && user.Token == "" {
		return pkgactions.CallerIdentity{}, resourceactions.ErrIdentityRequired(
			http.StatusUnauthorized,
			"a caller Kubernetes bearer token is required",
		)
	}
	return callerFromUser(user), nil
}

func callerFromUser(user *auth.User) pkgactions.CallerIdentity {
	groups := make([]string, len(user.Groups))
	copy(groups, user.Groups)
	return pkgactions.CallerIdentity{User: user.Username, Groups: groups}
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

func validatedExecutionID(id string) string {
	if pkgactions.ValidateExecutionID(id) != nil {
		return ""
	}
	return id
}

func (s *Server) admitResourceAction(r *http.Request) (*http.Request, *resourceactions.Error) {
	admitted, state, err := admitConnection(r)
	switch state {
	case admissionUnavailable:
		message := "Radar has no usable cluster connection right now; try again once connected"
		if errors.Is(err, k8s.ErrClusterUnreachable) {
			message = "Radar can't reach the cluster's API server right now; try again once it answers"
		}
		return nil, resourceactions.ErrTemporarilyUnavailable(http.StatusServiceUnavailable, message, err)
	case admissionContextChanged:
		return nil, resourceactions.ErrConnectionChanged("the active cluster connection changed since this view loaded; reload the page and try again")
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

		CheckJobQueue: func(job *unstructured.Unstructured) error { return s.checkJobQueue(r, job) },
	}, nil
}

// Kueue can manage Jobs without a queue-name label.
func (s *Server) jobQueueAccess(r *http.Request, ns string) (schema.GroupVersionResource, pkgactions.AccessVerdict) {
	conn := k8s.BoundOrCurrent(r.Context())
	disc, cache := conn.Discovery(), conn.DynamicResourceCache()
	if disc == nil || cache == nil || disc.LastRefreshFailed() || disc.GroupHadPartialDiscovery(kueueGroup) || cache.GetDiscoveryStatus() != k8score.CRDDiscoveryComplete {
		return schema.GroupVersionResource{}, pkgactions.AccessUnknown
	}
	gvr, installed := disc.GetGVRWithGroup("Workload", kueueGroup)
	if !installed {
		return gvr, pkgactions.AccessAllowed
	}
	if s.permCache == nil && s.requiresAuthenticatedIdentity(r) {
		return gvr, pkgactions.AccessUnknown
	}
	allowed, authoritative := s.canReadDecision(r, kueueGroup, "workloads", ns, "list")
	if !authoritative {
		return gvr, pkgactions.AccessUnknown
	}
	if !allowed {
		return gvr, pkgactions.AccessDenied
	}
	if !cache.IsNamespaceSynced(gvr, ns) {
		ctx, cancel := context.WithTimeout(r.Context(), dynamicSyncWait)
		defer cancel()
		err := cache.EnsureWatchingContext(ctx, gvr, ns)
		if apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) {
			return gvr, pkgactions.AccessDenied
		}
		if err != nil || !cache.WaitForSyncContext(ctx, gvr, ns) {
			return gvr, pkgactions.AccessUnknown
		}
	}
	return gvr, pkgactions.AccessAllowed
}

func (s *Server) checkJobQueue(r *http.Request, job *unstructured.Unstructured) error {
	ns := job.GetNamespace()
	gvr, access := s.jobQueueAccess(r, ns)
	if access == pkgactions.AccessDenied {
		return resourceactions.ErrForbidden("Cannot check whether Kueue manages this Job without permission to list Kueue Workloads", nil)
	}
	if access != pkgactions.AccessAllowed {
		return resourceactions.ErrTemporarilyUnavailable(http.StatusServiceUnavailable, "Cannot check for Kueue Workloads right now", nil)
	}
	if gvr.Empty() {
		return nil
	}
	cache := k8s.BoundOrCurrent(r.Context()).DynamicResourceCache()
	owned, ready := cache.ReadableIndexed(gvr, ns, k8score.OwnerUIDIndex, string(job.GetUID()))
	if !ready {
		return resourceactions.ErrTemporarilyUnavailable(http.StatusServiceUnavailable, "Cannot check whether Kueue manages this Job until Workloads have synced", nil)
	}
	for _, workload := range owned {
		if admissionRootControls(job, workload) {
			return resourceactions.ErrActionNotApplicable("This Job is managed by Kueue. Check its Workload instead.", nil)
		}
	}
	return nil
}

func (s *Server) missingClientError(r *http.Request) *resourceactions.Error {
	if s.requiresAuthenticatedIdentity(r) && pkgauth.UserTokenMode() {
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
	var req pkgactions.AccessRequest
	def, actionErr := s.decodeResourceActionRequest(w, r, &req)
	if actionErr != nil {
		s.writeResourceActionError(w, actionErr)
		return
	}
	if err := pkgactions.ValidateTargetRef(req.Target, def.Scope); err != nil {
		s.writeResourceActionError(w, resourceactions.ErrInvalidRequest(err.Error()))
		return
	}
	if _, actionErr = s.enforceResourceActionCaller(r, def, false); actionErr != nil {
		s.writeResourceActionError(w, actionErr)
		return
	}
	admittedReq, actionErr := s.admitResourceAction(r)
	if actionErr != nil {
		s.writeResourceActionError(w, actionErr)
		return
	}
	r = admittedReq
	if pinErr := s.checkResourceActionNamespacePin(r, def.Scope, req.Target.Namespace); pinErr != nil {
		s.writeResourceActionError(w, pinErr)
		return
	}

	conn := k8s.BoundOrCurrent(r.Context())
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	verdict, reason := checkResourceActionAccess(
		ctx,
		s.getDynamicClientForRequest(r),
		conn.Discovery(),
		def,
		req.Target.Namespace,
		req.Target.Name,
	)
	if verdict == pkgactions.AccessAllowed && def.Family == resourceactions.FamilyJob {
		_, verdict = s.jobQueueAccess(r.WithContext(ctx), req.Target.Namespace)
	}
	s.writeResourceActionJSON(w, http.StatusOK, pkgactions.AccessResponse{Access: verdict, ReasonCode: string(reason)})
}

// blockedNamespaceActionRefusal refuses to preview an action Radar would then
// refuse to run because it changes a blocked namespace.
func blockedNamespaceActionRefusal(r *http.Request, def resourceactions.ActionDefinition, namespace, name string) *resourceactions.Error {
	return BlockedNamespaceActionRefusal(r.Context(), def, namespace, name)
}

func BlockedNamespaceActionRefusal(ctx context.Context, def resourceactions.ActionDefinition, namespace, name string) *resourceactions.Error {
	user := auth.UserFromContext(ctx)
	if user == nil || k8s.ProtectedNamespace() == "" {
		return nil
	}
	checks, ok := resourceActionAccessChecks(def, k8s.BoundOrCurrent(ctx).Discovery(), namespace, name)
	if !ok {
		return nil
	}
	for _, c := range checks {
		if msg, refused := k8s.BlockedRefusal(user, c.Namespace, c.Verb, c.Group, c.Resource, c.Subresource, c.Name); refused {
			return resourceactions.ErrForbidden(msg, nil)
		}
	}
	return nil
}

// handleResourceActionPreview serves POST /api/resource-actions/{group}/{kind}/{verb}/preview.
func (s *Server) handleResourceActionPreview(w http.ResponseWriter, r *http.Request) {
	var req pkgactions.PreviewRequest
	def, actionErr := s.decodeResourceActionRequest(w, r, &req)
	if actionErr != nil {
		s.writeResourceActionError(w, actionErr)
		return
	}
	caller, actionErr := s.enforceResourceActionCaller(r, def, false)
	if actionErr != nil {
		s.writeResourceActionError(w, actionErr)
		return
	}
	admittedReq, actionErr := s.admitResourceAction(r)
	if actionErr != nil {
		s.writeResourceActionError(w, actionErr)
		return
	}
	r = admittedReq
	if pinErr := s.checkResourceActionNamespacePin(r, def.Scope, req.Target.Namespace); pinErr != nil {
		s.writeResourceActionError(w, pinErr)
		return
	}
	if refusal := blockedNamespaceActionRefusal(r, def, req.Target.Namespace, req.Target.Name); refusal != nil {
		s.writeResourceActionError(w, refusal)
		return
	}
	call, actionErr := s.buildResourceActionCall(r, def, caller)
	if actionErr != nil {
		s.writeResourceActionError(w, actionErr)
		return
	}
	call.CollectFacts = s.previewFactsCollector(r)
	resp, actionErr := s.resourceActionEngine().Preview(r.Context(), def, call, req)
	if actionErr != nil {
		s.writeResourceActionError(w, actionErr)
		return
	}
	s.writeResourceActionJSON(w, http.StatusOK, resp)
}

// handleResourceActionExecute serves POST /api/resource-actions/{group}/{kind}/{verb}/execute.
func (s *Server) handleResourceActionExecute(w http.ResponseWriter, r *http.Request) {
	var req pkgactions.ExecuteRequest
	def, actionErr := s.decodeResourceActionRequest(w, r, &req)
	if actionErr != nil {
		s.writeResourceActionError(w, actionErr)
		return
	}

	audit := auth.AuditActionDetails{
		Action:       string(def.ID),
		Kind:         def.Key.Kind,
		Group:        def.Key.Group,
		Namespace:    req.Target.Namespace,
		Name:         req.Target.Name,
		SelectedUID:  resourceactions.PreviewTargetUID(req.FromPreview),
		InvocationID: validatedExecutionID(req.ExecutionID),
		Source:       "resource-action",
		Outcome:      "rejected",
	}
	defer func() { auth.AuditLogAction(r, audit) }()

	caller, actionErr := s.enforceResourceActionCaller(r, def, true)
	if actionErr != nil {
		s.writeResourceActionError(w, actionErr.WithExecutionID(req.ExecutionID))
		return
	}
	admittedReq, actionErr := s.admitResourceAction(r)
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
	var req pkgactions.ObserveRequest
	def, actionErr := s.decodeResourceActionRequest(w, r, &req)
	if actionErr != nil {
		s.writeResourceActionError(w, actionErr)
		return
	}
	caller, actionErr := s.enforceResourceActionCaller(r, def, false)
	if actionErr != nil {
		s.writeResourceActionError(w, actionErr.WithExecutionID(req.ExecutionID))
		return
	}
	admittedReq, actionErr := s.admitResourceAction(r)
	if actionErr != nil {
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
