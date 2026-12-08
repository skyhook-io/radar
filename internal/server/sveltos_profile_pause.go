package server

import (
	"errors"
	"log"
	"net"
	"net/http"

	"github.com/go-chi/chi/v5"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	utilnet "k8s.io/apimachinery/pkg/util/net"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/sveltosaction"
)

const sveltosPauseAnnotation = "profile.projectsveltos.io/paused"
const sveltosProfileChanged = "the profile changed since you opened it; review it again"

type sveltosProfilePauseResponse struct {
	ResourceVersion string `json:"resourceVersion"`
	Paused          bool   `json:"paused"`
}

// handleSveltosProfilePause changes only the pause annotation. Both the read
// and the version-bound patch run as the caller. A terminating profile can
// only be resumed while paused, so Sveltos can finish deletion and cleanup.
// On a shared listener without authentication both operations use Radar's
// Kubernetes identity, behind the same browser origin guard as other writes.
func (s *Server) handleSveltosProfilePause(resource string, paused bool) http.HandlerFunc {
	kind := sveltosaction.KindProfile
	if resource == "clusterprofiles" {
		kind = sveltosaction.KindClusterProfile
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.requireConnected(w) {
			return
		}
		namespace := chi.URLParam(r, "namespace")
		name := chi.URLParam(r, "name")
		if resource == "clusterprofiles" {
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

		auth.AuditLog(r, namespace, name)
		client := s.getDynamicClientForRequest(r)
		if client == nil {
			s.writeError(w, http.StatusServiceUnavailable, "cluster client not available — check cluster connection")
			return
		}
		res, err := sveltosaction.SetProfilePaused(r.Context(), client, kind, namespace, name, req.ResourceVersion, req.UID, paused)
		if err != nil {
			s.writeSveltosProfilePauseError(w, err, namespace, name)
			return
		}
		s.writeJSON(w, sveltosProfilePauseResponse{ResourceVersion: res.ResourceVersion, Paused: res.Paused})
	}
}

func (s *Server) writeSveltosProfilePauseError(w http.ResponseWriter, err error, namespace, name string) {
	switch {
	case errors.Is(err, sveltosaction.ErrNotFound):
		s.writeError(w, http.StatusNotFound, "Sveltos profile not found")
	case errors.Is(err, sveltosaction.ErrReadForbidden):
		s.writeError(w, http.StatusForbidden, "no access to this Sveltos profile")
	case errors.Is(err, sveltosaction.ErrPatchForbidden):
		s.writeError(w, http.StatusForbidden, "no access to change this Sveltos profile")
	case errors.Is(err, sveltosaction.ErrTerminating):
		s.writeError(w, http.StatusConflict, "the profile is being deleted")
	case errors.Is(err, sveltosaction.ErrVersionChanged):
		s.writeError(w, http.StatusConflict, sveltosProfileChanged)
	case errors.Is(err, sveltosaction.ErrReadFailed):
		log.Printf("[sveltos] Failed to read profile %s/%s: %v", sanitizeForLog(namespace), sanitizeForLog(name), err)
		if sveltosReadUnavailable(err) {
			s.writeError(w, http.StatusServiceUnavailable, "could not read the profile")
			return
		}
		s.writeError(w, http.StatusInternalServerError, "could not read the profile")
	default:
		log.Printf("[sveltos] Failed to patch profile %s/%s: %v", sanitizeForLog(namespace), sanitizeForLog(name), err)
		s.writeError(w, http.StatusInternalServerError, "could not change the profile")
	}
}

// sveltosReadUnavailable reports a read that failed because the API server
// was unreachable or overloaded, which a retry can clear.
func sveltosReadUnavailable(err error) bool {
	if apierrors.IsServiceUnavailable(err) || apierrors.IsTimeout(err) || apierrors.IsServerTimeout(err) || apierrors.IsTooManyRequests(err) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) || utilnet.IsConnectionRefused(err) || utilnet.IsConnectionReset(err)
}
