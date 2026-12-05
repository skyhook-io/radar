package server

import (
	"errors"
	"log"
	"net/http"

	"github.com/go-chi/chi/v5"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/integration"
	"github.com/skyhook-io/radar/internal/k8s"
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
	gvr := schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: resource}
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
		profile, err := client.Resource(gvr).Namespace(namespace).Get(r.Context(), name, metav1.GetOptions{})
		if err != nil {
			s.writeSveltosProfilePauseError(w, err, namespace, name, "read")
			return
		}
		_, currentlyPaused := profile.GetAnnotations()[sveltosPauseAnnotation]
		if timestamp := profile.GetDeletionTimestamp(); timestamp != nil && !timestamp.IsZero() && (paused || !currentlyPaused) {
			s.writeError(w, http.StatusConflict, "the profile is being deleted")
			return
		}
		if currentlyPaused == paused {
			s.writeJSON(w, sveltosProfilePauseResponse{ResourceVersion: profile.GetResourceVersion(), Paused: currentlyPaused})
			return
		}
		if profile.GetResourceVersion() != req.ResourceVersion {
			s.writeError(w, http.StatusConflict, sveltosProfileChanged)
			return
		}
		var value any
		if paused {
			value = "true"
		}
		updated, err := integration.ApplyVersionedMergePatch(r.Context(), client, gvr, profile, map[string]any{
			"metadata": map[string]any{"annotations": map[string]any{sveltosPauseAnnotation: value}},
		})
		if err != nil {
			s.writeSveltosProfilePauseError(w, err, namespace, name, "patch")
			return
		}
		_, resultPaused := updated.GetAnnotations()[sveltosPauseAnnotation]
		s.writeJSON(w, sveltosProfilePauseResponse{ResourceVersion: updated.GetResourceVersion(), Paused: resultPaused})
	}
}

func (s *Server) writeSveltosProfilePauseError(w http.ResponseWriter, err error, namespace, name, step string) {
	switch {
	case apierrors.IsNotFound(err):
		s.writeError(w, http.StatusNotFound, "Sveltos profile not found")
	case apierrors.IsForbidden(err) && step == "read":
		s.writeError(w, http.StatusForbidden, "no access to this Sveltos profile")
	case apierrors.IsForbidden(err):
		s.writeError(w, http.StatusForbidden, "no access to change this Sveltos profile")
	case apierrors.IsConflict(err):
		s.writeError(w, http.StatusConflict, sveltosProfileChanged)
	case step == "read":
		log.Printf("[sveltos] Failed to read profile %s/%s: %v", sanitizeForLog(namespace), sanitizeForLog(name), err)
		s.writeError(w, http.StatusServiceUnavailable, "could not read the profile")
	default:
		log.Printf("[sveltos] Failed to patch profile %s/%s: %v", sanitizeForLog(namespace), sanitizeForLog(name), err)
		s.writeError(w, http.StatusInternalServerError, "could not change the profile")
	}
}
