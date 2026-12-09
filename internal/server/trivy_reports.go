package server

import (
	"net/http"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

// trivyCountAccess decides where the caller may list exact-access CRD kinds
// (Trivy reports, Sveltos ClusterReports, etc.) for count and dashboard surfaces.
// Fresh SARs across every kind — including cluster-wide probes — share one
// per-request StagedBudget(MaxAccessChecks). For Sveltos ClusterReports,
// Tiers 1–3 all authorize object existence/identity, so admitted identities are
// counted and only unchecked namespaces mark the count unavailable.
type trivyCountAccess struct {
	s      *Server
	r      *http.Request
	budget *readscope.StagedBudget
}

func (s *Server) newTrivyCountAccess(r *http.Request) *trivyCountAccess {
	return &trivyCountAccess{
		s:      s,
		r:      r,
		budget: readscope.NewStagedBudget(readscope.MaxAccessChecks),
	}
}

func (a *trivyCountAccess) scope(gvr schema.GroupVersionResource, namespaces []string) (allowed, denied []string, all, complete bool) {
	if gvr.Group == sveltos.ConfigGroup && gvr.Resource == "clusterreports" {
		access := k8s.EvaluateClusterReportAccessNamespaces(a.r.Context(), a.s.sveltosReportAccessChecker(a.r, a.budget), namespaces, "list")
		if namespaces == nil {
			if access.Allowed == nil {
				return nil, nil, true, true
			}
			return []string{}, access.Denied, false, len(access.Unchecked) == 0
		}
		if access.Allowed == nil {
			access.Allowed = []string{}
		}
		return access.Allowed, access.Denied, false, len(access.Unchecked) == 0
	}

	user := auth.UserFromContext(a.r.Context())
	if user == nil || a.s.permCache == nil {
		return namespaces, nil, namespaces == nil, true
	}
	perms := k8s.PermissionCacheFor(a.r.Context(), a.s.permCache).Get(user.Username, user.Groups)
	cached := func(ns string) (bool, bool) {
		if perms == nil {
			return false, false
		}
		return perms.CanI("list", gvr.Group, gvr.Resource, ns)
	}
	check := func(ns string) (bool, bool) {
		return a.s.canReadExactDecision(a.r, gvr.Group, gvr.Resource, ns, "list")
	}
	allowed, denied, unchecked := readscope.ClusterFirstNamespaceAccessWith(
		a.r.Context(),
		namespaces,
		a.budget.StageConsumer(readscope.StagePrimaryInventory),
		cached,
		check,
	)
	if namespaces == nil && allowed == nil && len(denied) == 0 && len(unchecked) == 0 {
		return nil, nil, true, true
	}
	if allowed == nil {
		allowed = []string{}
	}
	return allowed, denied, false, len(unchecked) == 0
}
