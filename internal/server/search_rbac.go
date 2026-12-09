package server

import (
	"net/http"
	"strconv"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/internal/search"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

// computeSearchKindRBAC narrows sensitive typed/dynamic namespaced scans using
// exact list permission, first cluster-wide and then through bounded namespace
// checks sharing one per-request SAR budget.
func (s *Server) computeSearchKindRBAC(r *http.Request) func([]string, string, string) ([]string, []string, []string) {
	budget := requestAccessBudget(r.Context())
	if budget == nil {
		budget = readscope.NewAccessBudget(readscope.MaxAccessChecks)
	}
	return func(namespaces []string, group, resource string) (allowed, denied, unchecked []string) {
		user := auth.UserFromContext(r.Context())
		if user == nil || s.permCache == nil {
			return namespaces, nil, nil
		}
		if group == sveltos.ConfigGroup && resource == "clusterreports" {
			access := k8s.EvaluateClusterReportAccessNamespaces(r.Context(), s.sveltosReportAccessChecker(r, budget), namespaces, "list")
			return access.Allowed, access.Denied, access.Unchecked
		}
		genStr := strconv.FormatUint(k8s.BoundOrCurrent(r.Context()).ClientGeneration(), 10)
		return readscope.ClusterFirstNamespaceAccess(r.Context(), namespaces, budget,
			func(ns string) (bool, bool) {
				perms := k8s.PermissionCacheFor(r.Context(), s.permCache).Get(user.Username, user.Groups)
				if perms == nil {
					return false, false
				}
				return s.accessReviews.Cached(perms, genStr, pkgauth.AccessReviewQuestion{
					Verb: "list", Group: group, Resource: resource, Namespace: ns,
				})
			},
			func(ns string) (bool, bool) {
				return s.canReadDecisionModeBudgeted(r, group, resource, ns, "list", false, false)
			})
	}
}

// searchKindAccess authorizes the kinds search gates per kind (Trivy reports,
// Sveltos exact kinds, etc.) by the caller's own list permission. nil when auth
// is off. Decisions are memoized per user; uncached ones share one per-request
// cap (readscope.MaxAccessChecks), and namespaces past the cap come back unchecked.
func (s *Server) searchKindAccess(r *http.Request, gate func([]string, string, string) ([]string, []string, []string)) *search.DynamicKindAccess {
	if auth.UserFromContext(r.Context()) == nil {
		return nil
	}
	return &search.DynamicKindAccess{
		ClusterWide: func(group, resource string) (bool, bool) {
			_, denied, unchecked := gate(nil, group, resource)
			return len(denied) == 0 && len(unchecked) == 0, len(unchecked) == 0
		},
		InNamespaces: func(group, resource string, namespaces []string) ([]string, []string) {
			allowed, _, unchecked := gate(namespaces, group, resource)
			return allowed, unchecked
		},
	}
}
