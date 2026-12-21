package server

import (
	"net/http"

	"k8s.io/apimachinery/pkg/runtime/schema"
)

// trivyCountAccess decides where the caller may list exact-access CRD kinds
// (Trivy reports, Sveltos ClusterReports, etc.) for count and dashboard surfaces.
// Fresh SARs across every kind share one per-request cap of MaxAccessChecks.
type trivyCountAccess struct {
	gate func([]string, string, string) ([]string, []string, []string)
}

func (s *Server) newTrivyCountAccess(r *http.Request) *trivyCountAccess {
	return &trivyCountAccess{gate: s.computeSearchKindRBAC(r, requestAccessBudget(r.Context()))}
}

func (a *trivyCountAccess) scope(gvr schema.GroupVersionResource, namespaces []string) (allowed, denied []string, all, complete bool) {
	allowed, denied, unchecked := a.gate(namespaces, gvr.Group, gvr.Resource)
	if namespaces == nil && allowed == nil && len(denied) == 0 && len(unchecked) == 0 {
		return nil, nil, true, true
	}
	if allowed == nil {
		allowed = []string{}
	}
	return allowed, denied, false, len(unchecked) == 0
}
