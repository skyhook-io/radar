package server

import (
	"context"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/skyhook-io/radar/internal/resourceactions"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/resourceid"
	authv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"
)

// handleWorkloadActionAccess only asks about the caller's own effective RBAC
// for scalar reviewed workload actions. The Kubernetes authorizer still checks
// the actual preview and mutation.
func (s *Server) handleWorkloadActionAccess(w http.ResponseWriter, r *http.Request) {
	s.handleReviewedActionAccessRoute(w, r, pkgactions.ReviewRouteScalar, "", false, chi.URLParam(r, "kind"))
}

// handleServiceActionAccess only asks about the caller's own effective RBAC
// for Service routing reviewed actions. The Kubernetes authorizer still checks
// the actual preview and mutation.
func (s *Server) handleServiceActionAccess(w http.ResponseWriter, r *http.Request) {
	s.handleReviewedActionAccessRoute(w, r, pkgactions.ReviewRouteService, "", true, "Service")
}

func (s *Server) handleReviewedActionAccessRoute(w http.ResponseWriter, r *http.Request, route pkgactions.ReviewRoute, group string, hasGroup bool, kind string) {
	w.Header().Set("Cache-Control", "private, no-store")
	if !s.enforceReviewedUserIdentity(w, r, true) {
		return
	}
	ns, name, ok := s.workloadActionScope(w, r)
	if !ok {
		return
	}
	var in struct {
		Action string `json:"action"`
	}
	if !s.readWorkloadActionInput(w, r, &in) {
		return
	}
	entry, ok := resolveReviewedActionAccessEntry(s.actions(), route, group, hasGroup, kind, in.Action)
	if !ok {
		s.writeError(w, http.StatusBadRequest, "unsupported reviewed operation or target")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	access := reviewedActionAccess(ctx, s.getDynamicClientForRequest(r), entry, ns, name)
	s.writeJSON(w, map[string]string{"access": access})
}

func resolveReviewedActionAccessEntry(reg *resourceactions.Registry, route pkgactions.ReviewRoute, group string, hasGroup bool, kind, action string) (resourceactions.Entry, bool) {
	if reg == nil || action == "" {
		return resourceactions.Entry{}, false
	}
	var (
		entry resourceactions.Entry
		ok    bool
	)
	switch route {
	case pkgactions.ReviewRouteScalar:
		if hasGroup {
			entry, ok = reg.Resolve(group, kind, action)
		} else {
			entry, ok = reg.ResolveUnqualified(kind, action)
		}
		if !ok || !entry.Spec.Reviewable || entry.Review == nil || (entry.Spec.ReviewRoute != "" && entry.Spec.ReviewRoute != pkgactions.ReviewRouteScalar) {
			return resourceactions.Entry{}, false
		}
	case pkgactions.ReviewRouteService:
		if !hasGroup {
			return resourceactions.Entry{}, false
		}
		entry, ok = reg.Resolve(group, kind, action)
		if !ok || !entry.Spec.Reviewable || entry.Review == nil || entry.Spec.ReviewRoute != pkgactions.ReviewRouteService {
			return resourceactions.Entry{}, false
		}
	default:
		return resourceactions.Entry{}, false
	}
	if entry.Spec.Key.Action != action {
		return resourceactions.Entry{}, false
	}
	return entry, true
}

func reviewedActionAccessChecks(entry resourceactions.Entry, ns, name string) ([]authv1.ResourceAttributes, bool) {
	targetGVR, err := entry.ResolveGVR(nil)
	if err != nil {
		return nil, false
	}

	seen := make(map[pkgactions.Permission]struct{}, len(entry.Spec.PreviewPermissions)+len(entry.Spec.ExecutePermissions))
	var targetChecks, auxChecks []authv1.ResourceAttributes

	add := func(perm pkgactions.Permission) bool {
		if perm.Resource == "" || perm.Verb == "" {
			return false
		}
		if _, dup := seen[perm]; dup {
			return true
		}
		seen[perm] = struct{}{}

		isTarget := perm.Group == targetGVR.Group && perm.Resource == targetGVR.Resource
		var (
			version    string
			namespaced bool
		)
		if isTarget {
			version = targetGVR.Version
			namespaced = entry.Spec.Target.Scope != pkgactions.ScopeCluster
		} else {
			var ok bool
			version, namespaced, ok = builtinResourceVersion(perm.Group, perm.Resource)
			if !ok {
				return false
			}
		}

		attr := authv1.ResourceAttributes{
			Group:       perm.Group,
			Version:     version,
			Resource:    perm.Resource,
			Subresource: perm.Subresource,
			Verb:        perm.Verb,
		}
		if namespaced {
			attr.Namespace = ns
		}
		if isTarget && perm.Verb != "list" && perm.Verb != "watch" && perm.Verb != "deletecollection" && (perm.Verb != "create" || perm.Subresource != "") {
			attr.Name = name
		}
		if isTarget {
			targetChecks = append(targetChecks, attr)
		} else {
			auxChecks = append(auxChecks, attr)
		}
		return true
	}

	for _, perm := range entry.Spec.PreviewPermissions {
		if !add(perm) {
			return nil, false
		}
	}
	for _, perm := range entry.Spec.ExecutePermissions {
		if !add(perm) {
			return nil, false
		}
	}
	if len(targetChecks)+len(auxChecks) == 0 {
		return nil, false
	}
	return append(targetChecks, auxChecks...), true
}

func builtinResourceVersion(group, resource string) (version string, namespaced bool, ok bool) {
	for _, b := range resourceid.Builtins {
		if b.Group == group && b.Resource == resource && b.Version != "" {
			return b.Version, b.Namespaced, true
		}
	}
	return "", false, false
}

func reviewedActionAccess(ctx context.Context, client dynamic.Interface, entry resourceactions.Entry, ns, name string) string {
	if client == nil {
		return "unknown"
	}
	checks, ok := reviewedActionAccessChecks(entry, ns, name)
	if !ok {
		return "unknown"
	}

	access := "allowed"
	reviews := client.Resource(authv1.SchemeGroupVersion.WithResource("selfsubjectaccessreviews"))
	for _, check := range checks {
		attributes, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&check)
		if err != nil {
			return "unknown"
		}
		// Decode allowed as an explicitly present boolean. The typed API's zero
		// value can't distinguish a malformed response from an actual denial.
		request := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": authv1.SchemeGroupVersion.String(), "kind": "SelfSubjectAccessReview",
			"spec": map[string]any{"resourceAttributes": attributes},
		}}
		result, err := reviews.Create(ctx, request, metav1.CreateOptions{})
		if err != nil || result == nil || result.GetAPIVersion() != authv1.SchemeGroupVersion.String() || result.GetKind() != "SelfSubjectAccessReview" {
			access = "unknown"
			continue
		}
		allowed, present, allowedErr := unstructured.NestedBool(result.Object, "status", "allowed")
		denied, _, deniedErr := unstructured.NestedBool(result.Object, "status", "denied")
		evaluationErr, _, statusErr := unstructured.NestedString(result.Object, "status", "evaluationError")
		if !present || allowedErr != nil || deniedErr != nil || statusErr != nil || evaluationErr != "" || (allowed && denied) {
			access = "unknown"
			continue
		}
		// With a complete result, no authorizer allowing the request is a denial.
		if !allowed {
			// Service routing lists only matching Pods and EndpointSlices. A
			// selector-aware authorizer may allow that narrower request even
			// when this namespace-wide list was denied. This preflight
			// does not read the live Service or its routing evidence.
			if entry.Spec.ID == pkgactions.ActionServiceSetSelectorLabel && check.Verb == "list" {
				access = "unknown"
				continue
			}
			return "denied"
		}
	}
	return access
}
