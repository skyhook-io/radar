package server

import (
	"net/http"

	"github.com/skyhook-io/radar/internal/audit"
	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
)

func (s *Server) auditOptions(r *http.Request) *audit.RunOptions {
	conn := k8s.BoundOrCurrent(r.Context())
	if auth.UserFromContext(r.Context()) == nil {
		return &audit.RunOptions{Connection: conn}
	}
	namespaces := s.getUserNamespaces(r, nil)
	secrets := namespaces
	if secrets == nil && !s.canRead(r, "", "secrets", "", "list") {
		candidates := conn.AllNamespaceNames()
		if len(candidates) == 0 {
			candidates, _ = k8s.GetAccessibleNamespaces(r.Context())
		}
		secrets = append([]string{}, candidates...)
	}
	secrets = s.secretReadableNamespaces(r, secrets)
	var policyCandidates []string
	if namespaces == nil {
		policyCandidates = conn.AllNamespaceNames()
		if len(policyCandidates) == 0 {
			policyCandidates, _ = k8s.GetAccessibleNamespaces(r.Context())
		}
	}
	scope := audit.ResolveReadScope(conn.DynamicResourceCache(), namespaces, secrets, func(group, resource, ns string) bool { return s.canRead(r, group, resource, ns, "list") }, policyCandidates)
	return &audit.RunOptions{Scope: scope, Connection: conn}
}
