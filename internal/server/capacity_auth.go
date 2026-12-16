package server

import (
	"net/http"
	"slices"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/pkg/k8score"
)

func (s *Server) capacityNamespacesForUser(r *http.Request) []string {
	requested := parseNamespaces(r.URL.Query())
	if k8s.ForceNamespaceScope {
		target := k8s.BoundOrCurrent(r.Context()).NamespaceScopeTarget()
		switch {
		case target == "":
			return []string{}
		case requested == nil:
			requested = []string{target}
		case slices.Contains(requested, target):
			requested = []string{target}
		default:
			return []string{}
		}
	}
	return s.getUserNamespaces(r, requested)
}

func (s *Server) capacityNamespacesForSource(r *http.Request, namespaces []string, group, resource string) []string {
	if readscope.NoNamespaceAccess(namespaces) {
		return namespaces
	}
	if namespaces == nil {
		if s.canRead(r, group, resource, "", "list") {
			return nil
		}
		return s.filterNamespacesByCanRead(r, group, resource, "list", namespaceNamesInCache(k8s.BoundOrCurrent(r.Context()).ResourceCache()))
	}
	return s.filterNamespacesByCanRead(r, group, resource, "list", namespaces)
}

type kindReadSource interface {
	AssessKindRead(string, []string) k8score.KindReadAssessment
}
