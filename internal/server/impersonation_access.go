package server

import (
	"context"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	authv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
)

// accessAnswer is one advisory permission check: allowed true or false, or
// null when the check couldn't be made (the UI then permits an attempt), with
// the reason when not allowed.
type accessAnswer struct {
	Allowed    *bool            `json:"allowed"`
	ReasonCode k8s.AccessReason `json:"reasonCode,omitempty"`
}

func allowedAnswer() accessAnswer { yes := true; return accessAnswer{Allowed: &yes} }

func deniedAnswer(reason k8s.AccessReason) accessAnswer {
	no := false
	return accessAnswer{Allowed: &no, ReasonCode: reason}
}

// reviewThroughRadar asks, with a SelfSubjectAccessReview on the caller's
// own client, whether the caller may do attrs through Radar. In constrained
// mode that client applies the ceiling to the answer and refuses unsupported
// identities, so the reason says which check refused.
func reviewThroughRadar(ctx context.Context, client kubernetes.Interface, attrs authv1.ResourceAttributes) accessAnswer {
	result, err := client.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, &authv1.SelfSubjectAccessReview{
		Spec: authv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &attrs},
	}, metav1.CreateOptions{})
	if err != nil {
		reason := k8s.AccessReasonForError(err)
		if reason == k8s.ReasonCheckFailed {
			return accessAnswer{ReasonCode: reason}
		}
		return deniedAnswer(reason)
	}
	switch reason := k8s.ReviewStatusReason(result.Status); reason {
	case "":
		return allowedAnswer()
	case k8s.ReasonCheckFailed:
		return accessAnswer{ReasonCode: reason}
	default:
		return deniedAnswer(reason)
	}
}

// bothAllowed is the answer for an action that needs both a and b.
func bothAllowed(a, b accessAnswer) accessAnswer {
	for _, x := range []accessAnswer{a, b} {
		if x.Allowed != nil && !*x.Allowed {
			return x
		}
	}
	for _, x := range []accessAnswer{a, b} {
		if x.Allowed == nil {
			return x
		}
	}
	return a
}

type deleteAccessResponse struct {
	Delete      accessAnswer `json:"delete"`
	ForceDelete accessAnswer `json:"forceDelete"`
}

// handleDeleteAccess answers whether the caller may delete one object
// through Radar, and force-delete it (which also patches its finalizers
// away). It asks as the caller, so in constrained mode the ceiling applies;
// with sign-in off it answers for Radar's own identity. The answer is
// advisory: the delete itself is authorized by Kubernetes.
func (s *Server) handleDeleteAccess(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	r = r.WithContext(k8s.CaptureConnection(r.Context()))
	kind := chi.URLParam(r, "kind")
	namespace := normalizeNamespaceParam(chi.URLParam(r, "namespace"))
	name := chi.URLParam(r, "name")
	gvr, ok := k8s.BoundOrCurrent(r.Context()).Discovery().GetGVRWithGroup(kind, r.URL.Query().Get("group"))
	if !ok {
		s.writeError(w, http.StatusBadRequest, "unknown resource kind: "+kind)
		return
	}
	client := s.getClientForRequest(r)
	if client == nil {
		s.writeError(w, http.StatusServiceUnavailable, "cluster client not available — check cluster connection")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	attrs := authv1.ResourceAttributes{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Namespace: namespace, Name: name}
	del, patch := attrs, attrs
	del.Verb, patch.Verb = "delete", "patch"
	deleteAnswer := reviewThroughRadar(ctx, client, del)
	s.writeJSON(w, deleteAccessResponse{Delete: deleteAnswer, ForceDelete: bothAllowed(deleteAnswer, reviewThroughRadar(ctx, client, patch))})
}

// ceilingGatedDecision ANDs constrained impersonation into a user's verdict
// for an action Radar would take as that user. Reads stay as they are: these
// helpers gate reads of Radar's own cache, which the ceiling doesn't cover.
func ceilingGatedDecision(ctx context.Context, user *auth.User, group, resource, subresource, namespace, verb string, allowed, authoritative bool) (bool, bool) {
	if !allowed || verb == "get" || verb == "list" || verb == "watch" {
		return allowed, authoritative
	}
	ok, reason := ceilingVerdict(ctx, user, authv1.ResourceAttributes{Group: group, Resource: resource, Subresource: subresource, Namespace: namespace, Verb: verb})
	return ok, reason != k8s.ReasonCheckFailed && reason != k8s.ReasonImpersonationUnavailable
}

// ceilingVerdict is whether constrained impersonation lets Radar do attrs as
// user, apart from the user's own permissions: refused for an unsupported
// identity or a failed startup check, otherwise the ceiling's answer. Always
// allowed outside constrained mode.
func ceilingVerdict(ctx context.Context, user *auth.User, attrs authv1.ResourceAttributes) (bool, k8s.AccessReason) {
	if user == nil || !pkgauth.ConstrainedImpersonation() {
		return true, ""
	}
	if reason := k8s.ImpersonationBlockReason(ctx, user); reason != "" {
		return false, reason
	}
	return k8s.CeilingDecision(ctx, attrs)
}
