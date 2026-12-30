package server

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/skyhook-io/radar/internal/connectionruntime"

	"github.com/go-chi/chi/v5"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/portforward"
	prometheuspkg "github.com/skyhook-io/radar/internal/prometheus"
	"github.com/skyhook-io/radar/internal/readscope"
)

const rightsizingScanTimeout = 45 * time.Second

func (s *Server) handleRightsizingScan(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), rightsizingScanTimeout)
	defer cancel()
	r = r.WithContext(ctx)
	set := connectionruntime.Capture(ctx)
	id := chi.URLParam(r, "scanId")
	var namespaces []string
	if id == "" {
		namespaces = s.parseNamespacesForUser(r)
		if readscope.NoNamespaceAccess(namespaces) && hasExplicitNamespaceFilter(r) {
			s.writeError(w, http.StatusForbidden, "no access to the requested namespace(s)")
			return
		}
	}
	manager := set.RightsizingScans()
	if manager == nil {
		_, err := set.MetricsClient()
		s.writeRightsizingScanError(w, ctx, err)
		return
	}
	if id != "" {
		original, err := manager.Namespaces(ctx, id)
		if err != nil {
			s.writeRightsizingScanError(w, ctx, err)
			return
		}
		namespaces = s.getUserNamespaces(r, original)
		if readscope.NoNamespaceAccess(namespaces) {
			s.writeError(w, http.StatusForbidden, "no access to the requested namespace(s)")
			return
		}
	}
	request := prometheuspkg.RightsizingScanRequest{
		Namespaces: namespaces, Scope: s.resolveRightsizingScanScope(r, namespaces),
		ID: id, Start: r.Method == http.MethodPost, Refresh: r.Method == http.MethodPost, Cancel: r.Method == http.MethodDelete,
	}
	if request.Cancel {
		request.Wait = 5 * time.Second
	}
	result, err := manager.Resolve(ctx, request)
	if err != nil {
		s.writeRightsizingScanError(w, ctx, err)
		return
	}
	s.writeJSON(w, result)
}

func (s *Server) writeRightsizingScanError(w http.ResponseWriter, ctx context.Context, err error) {
	status := http.StatusServiceUnavailable
	switch {
	case portforward.IsMemberClosed(ctx, err):
		s.writeError(w, status, prometheuspkg.ConnectionClosedMessage)
		return
	case errors.Is(err, prometheuspkg.ErrRightsizingScanNotFound):
		status = http.StatusNotFound
	case errors.Is(err, prometheuspkg.ErrRightsizingScanScopeChanged):
		status = http.StatusConflict
	case errors.Is(err, prometheuspkg.ErrRightsizingScanBusy):
		w.Header().Set("Retry-After", "5")
	}
	s.writeError(w, status, err.Error())
}

// serverScanAuthorizer answers scope questions for the requesting user.
type serverScanAuthorizer struct {
	server  *Server
	request *http.Request
}

func (a serverScanAuthorizer) CanInAllNamespaces(group, resource, verb string) bool {
	return a.server.canRead(a.request, group, resource, "", verb)
}

func (a serverScanAuthorizer) FilterNamespaces(group, resource, verb string, namespaces []string) []string {
	return a.server.filterNamespacesByCanRead(a.request, group, resource, verb, namespaces)
}

func (s *Server) resolveRightsizingScanScope(r *http.Request, namespaces []string) prometheuspkg.RightsizingScanScope {
	kinds := prometheuspkg.RightsizingScanKinds(k8s.BoundOrCurrent(r.Context()).Discovery())
	// No readable namespace at all is reported as every kind restricted rather
	// than an empty scan, so the response carries why it found nothing.
	if readscope.NoNamespaceAccess(namespaces) {
		scope := prometheuspkg.RightsizingScanScope{
			NamespacesByKind: make(map[string][]string, len(kinds)),
		}
		for _, workloadKind := range kinds {
			scope.RestrictedKinds = append(scope.RestrictedKinds, workloadKind.Kind)
		}
		return scope
	}
	return prometheuspkg.ResolveScanScope(kinds, namespaces, serverScanAuthorizer{server: s, request: r})
}

func hasExplicitNamespaceFilter(r *http.Request) bool {
	return len(parseNamespaces(r.URL.Query())) > 0
}
