package server

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	authv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/skyhook-io/radar/internal/auth"
	integration "github.com/skyhook-io/radar/internal/integration"
	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/k8score"
)

// The action contract shared by integrations that write to the cluster on the
// caller's behalf. A capability says whether an action is offered and why
// not; a POST binds the context and facts the caller reviewed and is refused
// with a stable code when they no longer hold. Writes are made with the
// caller's impersonated client and are never retried automatically.

// Grant lives in auth because Prometheus-backed reads report the grant they
// lacked too.
type Grant = auth.Grant

// decodeActionRequest reads the body and checks the reviewed context. The
// dynamic client is the caller's, snapshotted with the context it belongs to.
// The error is already written when ok is false.
func (s *Server) decodeActionRequest(w http.ResponseWriter, r *http.Request) (integration.ActionRequest, dynamic.Interface, bool) {
	var req integration.ActionRequest
	if err := decodeBoundedJSONBody(w, r, integration.ActionBodyLimit, &req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			s.writeError(w, http.StatusRequestEntityTooLarge, "request body is too large")
			return req, nil, false
		}
		s.writeError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return req, nil, false
	}
	if req.ReviewedContext == "" || req.UID == "" {
		s.writeError(w, http.StatusBadRequest, "reviewedContext and uid are required")
		return req, nil, false
	}
	dyn, contextName := s.getDynamicClientSnapshotForRequest(r)
	if dyn == nil {
		writeActionUnavailable(w, "cluster client not available — check cluster connection")
		return req, nil, false
	}
	if err := integration.CheckReviewedContext(req.ReviewedContext, contextName); err != nil {
		s.writeActionError(w, "actions", err, "context", "", "")
		return req, nil, false
	}
	return req, dyn, true
}

// requireConnectedForAction is requireConnected for a write handler: its 503
// says Radar refused before writing, so the client can retry it.
func (s *Server) requireConnectedForAction(w http.ResponseWriter) bool {
	if k8s.IsConnected() {
		return true
	}
	markClusterNotConnected(w)
	writeActionUnavailable(w, "Not connected to cluster")
	return false
}

func writeActionUnavailable(w http.ResponseWriter, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	if err := json.NewEncoder(w).Encode(map[string]string{"error": message, "code": integration.ActionCodeUnavailable}); err != nil {
		log.Printf("Failed to encode error response: %v", err)
	}
}

// writeActionError answers a failed action. A refusal keeps its status, code,
// current facts and completed steps; an apiserver error maps to its status,
// and a Forbidden one retains the apiserver's exact denial: a multi-resource
// action can fail on a prerequisite read rather than its write. tag prefixes logs.
func (s *Server) writeActionError(w http.ResponseWriter, tag string, err error, action, namespace, name string) {
	var ae *integration.ActionError
	if errors.As(err, &ae) {
		if ae.Status >= http.StatusInternalServerError {
			log.Printf("[%s] Failed to %s %s/%s: %v", tag, sanitizeForLog(action), sanitizeForLog(namespace), sanitizeForLog(name), ae)
		} else {
			log.Printf("[%s] %q %s/%s refused %d: %s", tag, sanitizeForLog(action), sanitizeForLog(namespace), sanitizeForLog(name), ae.Status, ae.Message)
		}
		body := map[string]any{"error": ae.Message}
		if ae.Code != "" {
			body["code"] = ae.Code
		}
		if ae.Current != nil {
			body["current"] = ae.Current
		}
		if len(ae.Completed) > 0 {
			body["completed"] = ae.Completed
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(ae.Status)
		if encErr := json.NewEncoder(w).Encode(body); encErr != nil {
			log.Printf("Failed to encode error response: %v", encErr)
		}
		return
	}
	msg := err.Error()
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, context.DeadlineExceeded) || apierrors.IsTimeout(err) || apierrors.IsServerTimeout(err):
		status = http.StatusGatewayTimeout
	case apierrors.IsNotFound(err):
		status = http.StatusNotFound
	case apierrors.IsForbidden(err):
		status = http.StatusForbidden
	case apierrors.IsAlreadyExists(err), apierrors.IsConflict(err):
		status = http.StatusConflict
	case apierrors.IsInvalid(err):
		status = http.StatusUnprocessableEntity
	}
	log.Printf("[%s] Failed to %s %s/%s: %v", tag, sanitizeForLog(action), sanitizeForLog(namespace), sanitizeForLog(name), err)
	s.writeError(w, status, msg)
}

// grantPermission answers one grant for the caller: allowed, denied, or
// unknown when the SubjectAccessReview itself failed.
func (s *Server) grantPermission(r *http.Request, g Grant) string {
	allowed, authoritative := s.grantDecision(r, g)
	switch {
	case !authoritative:
		return integration.PermissionUnknown
	case allowed:
		return integration.PermissionAllowed
	default:
		return integration.PermissionDenied
	}
}

// grantDecision asks for g as the caller. Answers for a subresource or a
// named object are memoized on the same per-user cache as canRead, keyed by
// grantCacheResource, so a grant for one object never answers for another.
// Namespace protection is checked first because the cache holds only Kubernetes
// permission decisions.
func (s *Server) grantDecision(r *http.Request, g Grant) (bool, bool) {
	// --disable-exec is a definite no for every feature that runs commands in
	// Pods through this grant (database sessions and inspection, for example).
	if k8s.ForceDisableExec && g.Group == "" && g.Resource == "pods" && g.Subresource == "exec" {
		return false, true
	}
	user := auth.UserFromContext(r.Context())
	if user == nil {
		return localCanI(r.Context(), g)
	}
	if g.Subresource == "" && g.Name == "" {
		return s.canReadDecision(r, g.Group, g.Resource, g.Namespace, g.Verb)
	}
	if _, refused := k8s.BlockedRefusal(user, g.Namespace, g.Verb, g.Group, g.Resource, g.Subresource, g.Name); refused {
		return false, true
	}
	key := grantCacheResource(g)
	var perms *auth.UserPermissions
	if s.permCache != nil {
		perms = k8s.PermissionCacheFor(r.Context(), s.permCache).Get(user.Username, user.Groups)
	}
	if perms != nil {
		if v, ok := perms.CanI(g.Verb, g.Group, key, g.Namespace); ok {
			return v, true
		}
	}
	var allowed, authoritative bool
	if g.Name != "" {
		allowed, authoritative = namedGrantReview(r.Context(), user, g)
	} else {
		allowed, authoritative = s.canReadSubresourceDecision(r, g.Group, g.Resource, g.Subresource, g.Namespace, g.Verb)
	}
	if authoritative && perms != nil {
		perms.SetCanI(g.Verb, g.Group, key, g.Namespace, allowed)
	}
	return allowed, authoritative
}

// grantCacheResource is the resource part of g's cache key: resource,
// "/subresource" and "#name". Resource and subresource names never contain
// "#", so the first one always starts the object name.
func grantCacheResource(g Grant) string {
	key := g.Resource
	if g.Subresource != "" {
		key += "/" + g.Subresource
	}
	if g.Name != "" {
		key += "#" + g.Name
	}
	return key
}

// namedGrantReview runs one SubjectAccessReview for g as user, including the
// object name. authoritative is false when the apiserver could not be asked.
// Named grants are for verbs an operator's webhook checks on the user, such as
// Kargo's promote. Radar never sends those itself, so constrained
// impersonation doesn't apply; it gates the grant for the write Radar sends.
func namedGrantReview(ctx context.Context, user *auth.User, g Grant) (bool, bool) {
	client := k8s.BoundOrCurrent(ctx).Client()
	if client == nil {
		return false, false
	}
	ctx, cancel := context.WithTimeout(ctx, accessReviewTimeout)
	defer cancel()
	status, err := pkgauth.ReviewSubjectAccess(ctx, client, user.Username, user.Groups, authv1.ResourceAttributes{
		Verb: g.Verb, Group: g.Group, Resource: g.Resource, Subresource: g.Subresource, Namespace: g.Namespace, Name: g.Name,
	})
	if err != nil {
		log.Printf("[actions] access review failed for %s: %v", sanitizeForLog(g.String()), err)
		return false, false
	}
	// No authorizer decided: an evaluation error without an explicit denial
	// says nothing about the grant, so it is not cached as a no.
	if !status.Allowed && !status.Denied && status.EvaluationError != "" {
		log.Printf("[actions] access review for %s was not decided: %s", sanitizeForLog(g.String()), sanitizeForLog(status.EvaluationError))
		return false, false
	}
	return status.Allowed, true
}

// Without auth the apiserver still enforces the kubeconfig identity's RBAC on
// every write and proxy read; asking it first lets capabilities name a missing
// grant instead of offering an action that will fail.
var (
	localCanIMu   sync.Mutex
	localCanIMemo = map[string]localCanIEntry{}
	localCanITTL  = 30 * time.Second
)

type localCanIEntry struct {
	client  *kubernetes.Clientset
	allowed bool
	expires time.Time
}

func localCanI(ctx context.Context, g Grant) (bool, bool) {
	resource := g.Resource
	if g.Subresource != "" {
		resource += "/" + g.Subresource
	}
	conn := k8s.BoundOrCurrent(ctx)
	client := conn.Client()
	if client == nil {
		return false, false
	}
	key := strings.Join([]string{conn.ContextName(), g.Verb, g.Group, resource, g.Namespace, g.Name}, "\x00")
	now := time.Now()
	localCanIMu.Lock()
	if e, ok := localCanIMemo[key]; ok && e.client == client && now.Before(e.expires) {
		localCanIMu.Unlock()
		return e.allowed, true
	}
	localCanIMu.Unlock()
	var allowed, apiErr bool
	if g.Name != "" {
		allowed, apiErr = k8score.CanIName(ctx, client, g.Namespace, g.Group, resource, g.Name, g.Verb)
	} else {
		allowed, apiErr = k8score.CanI(ctx, client, g.Namespace, g.Group, resource, g.Verb)
	}
	if apiErr {
		return false, false
	}
	localCanIMu.Lock()
	localCanIMemo[key] = localCanIEntry{client: client, allowed: allowed, expires: now.Add(localCanITTL)}
	localCanIMu.Unlock()
	return allowed, true
}
