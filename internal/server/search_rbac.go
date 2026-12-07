package server

import (
	"net/http"
	"sync/atomic"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/internal/search"
)

// computeSearchKindRBAC narrows sensitive typed namespaced scans using exact
// list permission, first cluster-wide and then through bounded namespace checks.
func (s *Server) computeSearchKindRBAC(r *http.Request) func([]string, string, string) ([]string, []string, []string) {
	budget := new(atomic.Int32)
	budget.Store(readscope.MaxAccessChecks)
	return func(namespaces []string, group, resource string) (allowed, denied, unchecked []string) {
		user := auth.UserFromContext(r.Context())
		if user == nil {
			return namespaces, nil, nil
		}
		perms := k8s.PermissionCacheFor(r.Context(), s.permCache).Get(user.Username, user.Groups)
		checkResource := func(nsList []string, g, res string) ([]string, []string, []string) {
			return readscope.ClusterFirstNamespaceAccess(r.Context(), nsList, budget,
				func(ns string) (bool, bool) {
					if perms == nil {
						return false, false
					}
					return perms.CanI("list", g, res, ns)
				},
				func(ns string) (bool, bool) {
					return s.canReadExactDecision(r, g, res, ns, "list")
				})
		}
		authGroup, authResource := k8s.ReadAuthorizingResource(group, resource, "list")
		if authGroup == group && authResource == resource {
			return checkResource(namespaces, group, resource)
		}
		return readscope.UnionClusterFirstNamespaceAccess(namespaces,
			func(nsList []string) ([]string, []string, []string) {
				return checkResource(nsList, authGroup, authResource)
			},
			func(nsList []string) ([]string, []string, []string) {
				return checkResource(nsList, group, resource)
			})
	}
}

// searchKindAccess authorizes the kinds search gates per kind (Trivy reports)
// by the caller's own list permission. nil when auth is off. Decisions are
// memoized per user; uncached ones are capped per request
// (readscope.MaxAccessChecks), and namespaces past the cap come back unchecked.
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
