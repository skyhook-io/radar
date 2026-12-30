package server

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	cnpgsvc "github.com/skyhook-io/radar/internal/cnpg"
	"github.com/skyhook-io/radar/internal/errorlog"
	"github.com/skyhook-io/radar/internal/portforward"
	prometheuspkg "github.com/skyhook-io/radar/internal/prometheus"
	"github.com/skyhook-io/radar/internal/readscope"
)

// handleCNPGClusterRightsizing answers /api/prometheus/rightsizing's shape for
// one Cluster. It has its own route because the kind alone doesn't say
// CloudNativePG: Cluster API has a Cluster too. The figures are Pod metrics, so
// it needs the grant the other CNPG charts do.
func (s *Server) handleCNPGClusterRightsizing(w http.ResponseWriter, r *http.Request) {
	namespace, name := chi.URLParam(r, "namespace"), chi.URLParam(r, "name")
	if !s.requireConnected(w) {
		return
	}
	if readscope.NoNamespaceAccess(s.getUserNamespaces(r, []string{namespace})) {
		s.writeError(w, http.StatusForbidden, "no access to namespace "+namespace)
		return
	}
	if !s.canRead(r, cnpgsvc.Group, "clusters", namespace, "get") {
		s.writeError(w, http.StatusForbidden, "no access to clusters.postgresql.cnpg.io in namespace "+namespace)
		return
	}
	reader := s.cnpgReader(r)
	cache := reader.Observations.Cache
	if cache == nil {
		s.writeError(w, http.StatusServiceUnavailable, "resource cache not available")
		return
	}
	if !reader.Access.MetricsRead(r.Context(), "", "pods", namespace, "get") {
		s.writeError(w, http.StatusForbidden, "usage needs get pods in namespace "+namespace)
		return
	}
	_, cluster, err := reader.Observations.Cluster(r.Context(), namespace, name)
	if err != nil {
		s.writeCNPGCachedReadError(w, err, namespace, name)
		return
	}
	if reader.promClient == nil {
		s.writeError(w, http.StatusServiceUnavailable, "Radar is not connected to Prometheus")
		return
	}
	pods, podsErr := cnpgsvc.InstancePods(cache, cluster)
	resp, err := reader.promClient.RightsizingForCNPGCluster(r.Context(), cluster, pods, podsErr)
	switch {
	case r.Context().Err() != nil:
	case errors.Is(err, portforward.ErrClosed):
		s.writeError(w, http.StatusServiceUnavailable, prometheuspkg.ConnectionClosedMessage)
	case err != nil:
		errorlog.Record("cnpg", "error", "rightsizing %s/%s: %v", sanitizeForLog(namespace), sanitizeForLog(name), err)
		s.writeError(w, http.StatusInternalServerError, "failed to size this Cluster")
	default:
		s.writeCNPGMetricsResponse(w, reader, resp)
	}
}
