package server

import (
	"net/http"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/cloud"
	"github.com/skyhook-io/radar/internal/customrelations"
	"github.com/skyhook-io/radar/internal/k8s"
)

// handleCustomRelationsRefresh is Hub's nudge after an owner changed the
// org's relationship rules: the agent asks Hub for them again now. Tunnel-only
// like the metrics-source nudge; it carries no data.
func (s *Server) handleCustomRelationsRefresh(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !cloud.IsAuthenticatedTunnelRequest(r.Context()) || auth.UserFromContext(r.Context()) == nil {
		http.NotFound(w, r)
		return
	}
	cloud.RequestCustomRelationsRefresh()
	w.WriteHeader(http.StatusNoContent)
}

// customRelationsStatus is the rules in effect plus whether Radar holds the
// objects of each kind they read: a rule over a kind Radar can't watch is in
// effect and still links nothing.
type customRelationsStatus struct {
	customrelations.Status
	Kinds []k8s.CustomRelationKindState `json:"kinds"`
}

// handleCustomRelationsStatus reports the relationship rules in effect, where
// each came from, any document that was rejected, and the watch state of each
// kind they read. It names rules and kinds, never objects, so it needs no
// per-namespace filtering.
func (s *Server) handleCustomRelationsStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, customRelationsStatus{Status: customrelations.Default.Status(), Kinds: k8s.CustomRelationKindStates()})
}

// RefreshTopology asks every connected browser for a new topology, after
// something the graph is drawn from changed outside the cluster.
func (s *Server) RefreshTopology() {
	if s.broadcaster != nil {
		s.broadcaster.requestTopologyBroadcast()
	}
}
