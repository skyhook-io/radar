package server

import (
	"net/http"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/internal/search"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

// computeSearchKindRBAC narrows sensitive typed/dynamic namespaced scans using
// exact list permission, first cluster-wide and then through bounded namespace
// checks sharing one per-request StagedBudget.
func (s *Server) computeSearchKindRBAC(r *http.Request) func([]string, string, string) ([]string, []string, []string) {
	return s.computeSearchKindRBACWith(r, readscope.NewStagedBudget(readscope.MaxAccessChecks), nil)
}

func (s *Server) computeSearchKindRBACWith(
	r *http.Request,
	budget *readscope.StagedBudget,
	projector *k8s.SveltosReportProjector,
) func([]string, string, string) ([]string, []string, []string) {
	if budget == nil {
		budget = readscope.NewStagedBudget(readscope.MaxAccessChecks)
	}
	return func(namespaces []string, group, resource string) (allowed, denied, unchecked []string) {
		user := auth.UserFromContext(r.Context())
		if user == nil || s.permCache == nil {
			markRequestAuthNonReusable(r.Context())
			return namespaces, nil, nil
		}
		if group == sveltos.ConfigGroup && resource == "clusterreports" {
			access := k8s.EvaluateClusterReportAccessNamespaces(r.Context(), s.sveltosReportAccessChecker(r, budget), namespaces, "list")
			if projector != nil {
				projector.SeedAccess(access)
			}
			return access.Allowed, access.Denied, access.Unchecked
		}
		perms := k8s.PermissionCacheFor(r.Context(), s.permCache).Get(user.Username, user.Groups)
		return readscope.ClusterFirstNamespaceAccessWith(r.Context(), namespaces, budget.StageConsumer(readscope.StagePrimaryInventory),
			func(ns string) (bool, bool) {
				if perms == nil {
					return false, false
				}
				return perms.CanI("list", group, resource, ns)
			},
			func(ns string) (bool, bool) {
				return s.canReadExactDecision(r, group, resource, ns, "list")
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
