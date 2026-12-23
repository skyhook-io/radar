package server

import (
	"net/http"

	"k8s.io/apimachinery/pkg/runtime/schema"
)

// trivyCountAccess decides where the caller may list a Trivy report kind, for
// count surfaces, which visit every report kind on each load. A Trivy report
// needs the caller's own list permission, as a Secret does: an
// ExposedSecretReport quotes the leaked credential. A caller reading every
// namespace needs the cluster-wide grant: checking each namespace would cost
// one check per namespace per report kind. All fresh checks share one request's
// budget (readscope.MaxAccessChecks); complete is false when a namespace went
// unchecked, so the caller reports the count as unavailable instead of a
// partial number. Later loads reuse the remembered decisions. Sveltos
// ClusterReports are gated the same way.
type trivyCountAccess struct {
	gate func([]string, string, string) ([]string, []string, []string)
}

func (s *Server) newTrivyCountAccess(r *http.Request) *trivyCountAccess {
	return &trivyCountAccess{gate: s.computeSearchKindRBAC(r, requestAccessBudget(r.Context()))}
}

// scope returns namespaces unchanged, nil included, when every one is readable.
func (a *trivyCountAccess) scope(gvr schema.GroupVersionResource, namespaces []string) (allowed, denied []string, complete bool) {
	allowed, denied, unchecked := a.gate(namespaces, gvr.Group, gvr.Resource)
	return allowed, denied, len(unchecked) == 0
}
