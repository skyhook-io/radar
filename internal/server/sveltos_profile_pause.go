package server

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

const sveltosPauseAnnotation = gitops.SveltosPauseAnnotation

type sveltosProfilePauseResponse struct {
	UID                    string             `json:"uid,omitempty"`
	ResourceVersion        string             `json:"resourceVersion"`
	Paused                 bool               `json:"paused"`
	PauseAnnotationPresent bool               `json:"pauseAnnotationPresent"`
	PauseState             sveltos.PauseState `json:"pauseState"`
	ReconciliationLabel    string             `json:"reconciliationLabel,omitempty"`
}

// handleSveltosProfilePause changes only the pause annotation. Both the read
// and the version-bound patch run as the caller. A terminating profile can
// only be resumed while paused, so Sveltos can finish deletion and cleanup.
// On a shared listener without authentication both operations use Radar's
// Kubernetes identity, behind the same browser origin guard as other writes.
func (s *Server) handleSveltosProfilePause(resource string, paused bool) http.HandlerFunc {
	action := "resume"
	if paused {
		action = "pause"
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.requireConnected(w) {
			return
		}
		entry, err := gitops.ResolveSveltosKind(resource)
		if err != nil {
			s.writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		namespace := chi.URLParam(r, "namespace")
		name := chi.URLParam(r, "name")
		if !entry.Namespaced {
			if namespace != "_" {
				s.writeError(w, http.StatusBadRequest, "use _ for the namespace of a ClusterProfile")
				return
			}
			namespace = ""
		} else if namespace == "_" {
			s.writeError(w, http.StatusBadRequest, "a Profile needs a namespace")
			return
		}
		if outsideNamespacePin(k8s.BoundOrCurrent(r.Context()), namespace) != nil {
			s.writeError(w, http.StatusForbidden, "namespace is outside Radar's namespace scope")
			return
		}
		var req struct {
			ResourceVersion string `json:"resourceVersion"`
			UID             string `json:"uid"`
		}
		if err := decodeBoundedJSONBody(w, r, 4<<10, &req); err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				s.writeError(w, http.StatusRequestEntityTooLarge, "request body is too large")
				return
			}
			s.writeError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
			return
		}
		if req.ResourceVersion == "" {
			s.writeError(w, http.StatusBadRequest, "resourceVersion of the reviewed profile is required")
			return
		}

		entry = entry.Served(k8s.ServedGVRFor(r.Context()))
		auth.AuditLog(r, namespace, name)
		client := s.getDynamicClientForRequest(r)
		if client == nil {
			s.writeError(w, http.StatusServiceUnavailable, "cluster client not available — check cluster connection")
			return
		}
		res, err := gitops.SetSveltosProfilePaused(r.Context(), client, entry, namespace, name, paused, gitops.SveltosPauseOptions{
			ExpectedResourceVersion: req.ResourceVersion,
			ExpectedUID:             req.UID,
		})
		if err != nil {
			s.writeGitOpsError(w, err, "sveltos", action, namespace, name)
			return
		}
		resp := sveltosProfilePauseResponse{
			ResourceVersion:        res.ResourceVersion,
			Paused:                 res.PauseAnnotationPresent,
			PauseAnnotationPresent: res.PauseAnnotationPresent,
		}
		if res.Profile != nil {
			resp.UID = string(res.Profile.GetUID())
		}
		if facts := sveltos.DescribeObject(res.Profile); facts != nil && facts.Profile != nil {
			resp.Paused = facts.Profile.Paused
			resp.PauseAnnotationPresent = facts.Profile.PauseAnnotationPresent
			resp.PauseState = facts.Profile.PauseState
			resp.ReconciliationLabel = facts.Profile.ReconciliationLabel
		}
		s.writeJSON(w, resp)
	}
}
