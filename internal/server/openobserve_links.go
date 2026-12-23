package server

import (
	"log"
	"net/http"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/skyhook-io/radar/internal/config"
	"github.com/skyhook-io/radar/internal/openobserve"
	"github.com/skyhook-io/radar/pkg/prom"
	oo "github.com/skyhook-io/radar/pkg/prom/openobserve"
)

// handleOpenObserveLinks answers with one workload's addresses in OpenObserve's
// web app. Gated like the setup view: only local Radar holds the connection,
// and a shared listener may read this. It carries no token, and a link's
// presence tells only that the cluster sends logs or the workload traces, less
// than the metrics Radar shows there from the same connection. Whoever opens a
// link signs in to OpenObserve as themselves.
func (s *Server) handleOpenObserveLinks(w http.ResponseWriter, r *http.Request) {
	if !s.requireOpenObserveLocal(w) {
		return
	}
	q := r.URL.Query()
	workload := oo.LinkWorkload{Kind: q.Get("kind"), Namespace: q.Get("namespace"), Name: q.Get("name")}
	if !oo.SupportsLinks(workload.Kind) {
		s.writeError(w, http.StatusBadRequest, "OpenObserve links cover Pods and the built-in workload kinds.")
		return
	}
	if len(validation.IsDNS1123Label(workload.Namespace)) > 0 || len(validation.IsDNS1123Subdomain(workload.Name)) > 0 {
		s.writeError(w, http.StatusBadRequest, "A valid namespace and name are required.")
		return
	}
	cfg := config.Load().OpenObserve
	if cfg == nil || len(cfg.Matches) == 0 {
		s.writeJSON(w, openobserve.WorkloadLinks{})
		return
	}
	_, target, err := currentOpenObserveTarget(r.Context())
	if err != nil {
		s.writeError(w, http.StatusServiceUnavailable, openObserveTargetError(err).Error())
		return
	}
	uid, err := s.openObserveClusterUID(r.Context(), target)
	if err != nil {
		s.writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	match, ok := cfg.Matches[uid]
	if !ok {
		s.writeJSON(w, openobserve.WorkloadLinks{})
		return
	}
	links, err := openobserve.Links(r.Context(), *cfg, uid, match, workload)
	if err != nil {
		message := prom.RedactURLs(err.Error())
		log.Printf("[openobserve] Failed to build links for %s %s/%s: %s", workload.Kind, workload.Namespace, workload.Name, sanitizeForLog(message))
		s.writeError(w, http.StatusServiceUnavailable, "Radar couldn't read OpenObserve's streams: "+message)
		return
	}
	s.writeJSON(w, links)
}
