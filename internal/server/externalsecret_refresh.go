package server

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

const (
	errCodeExternalSecretNotInstalled         = "externalsecret_not_installed"
	errCodeExternalSecretDiscoveryUnavailable = "externalsecret_discovery_unavailable"
	errCodeExternalSecretUnsupportedVersion   = "externalsecret_unsupported_version"
	errCodeExternalSecretNotFound             = "externalsecret_not_found"
	errCodeExternalSecretReplaced             = "externalsecret_replaced"
	errCodeExternalSecretChanged              = "externalsecret_changed"
	errCodeExternalSecretTerminating          = "externalsecret_terminating"
	errCodeExternalSecretRefreshUnsupported   = "externalsecret_refresh_unsupported"
	errCodeExternalSecretRefreshNotStored     = "externalsecret_refresh_not_stored"
)

type externalSecretRefreshResponse struct {
	ActionID           pkgactions.ActionID              `json:"actionId"`
	Message            string                           `json:"message"`
	APIVersion         string                           `json:"apiVersion"`
	Namespace          string                           `json:"namespace"`
	Name               string                           `json:"name"`
	UID                types.UID                        `json:"uid"`
	ResourceVersion    string                           `json:"resourceVersion"`
	PatchAdmitted      bool                             `json:"patchAdmitted"`
	ObservedSyncStatus k8score.ExternalSecretSyncStatus `json:"observedSyncStatus"`
}

type externalSecretDiscoveryState int

const (
	externalSecretDiscovered externalSecretDiscoveryState = iota
	externalSecretAbsent
	externalSecretDiscoveryUnavailable
)

// handleRefreshExternalSecret requests an asynchronous refresh on a discovered
// external-secrets.io ExternalSecret using the caller's request-local dynamic
// client and UID/resourceVersion preconditions. Target Secret data is never read.
func (s *Server) handleRefreshExternalSecret(w http.ResponseWriter, r *http.Request) {
	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")
	if len(validation.IsDNS1123Label(namespace)) != 0 || len(validation.IsDNS1123Subdomain(name)) != 0 {
		s.writeError(w, http.StatusBadRequest, "a valid namespace and resource name are required")
		return
	}
	if failure := outsideNamespacePin(k8s.BoundOrCurrent(r.Context()), namespace); failure != nil {
		s.writeErrorCode(w, readStatusFor(failure.code), string(failure.code), failure.message)
		return
	}

	preconditions, statusCode, errMsg := parseDirectResourceUIDRequest(w, r)
	if statusCode != 0 {
		s.writeError(w, statusCode, errMsg)
		return
	}

	if user := auth.UserFromContext(r.Context()); user != nil && pkgauth.UserTokenMode() && !user.System && user.Token == "" {
		s.writeError(w, http.StatusForbidden, k8s.UserTokenRequiredMessage)
		return
	}

	actionID := resourceactions.ActionExternalSecretRefresh
	actionKey, _ := pkgactions.ParseActionID(actionID)

	audit := auth.AuditActionDetails{
		Action:      actionKey.Action,
		Kind:        actionKey.Kind,
		Group:       actionKey.Group,
		Namespace:   namespace,
		Name:        name,
		SelectedUID: string(preconditions.UID),
		Source:      "direct-action",
		Outcome:     "no-write",
	}
	defer func() { auth.AuditLogAction(r, audit) }()

	client := s.getDynamicClientForRequest(r)
	if client == nil {
		audit.Outcome = "unavailable"
		s.writeErrorCode(w, http.StatusServiceUnavailable, errCodeClusterUnavailable, "cluster client not available — check cluster connection")
		return
	}

	conn := k8s.BoundOrCurrent(r.Context())
	gvr, state := resolveExternalSecretGVR(conn.Discovery())
	switch state {
	case externalSecretDiscoveryUnavailable:
		audit.Outcome = "unavailable"
		s.writeErrorCode(w, http.StatusServiceUnavailable, errCodeExternalSecretDiscoveryUnavailable, "ExternalSecret API discovery is unavailable; try again shortly.")
		return
	case externalSecretAbsent:
		audit.Outcome = "not-installed"
		s.writeErrorCode(w, http.StatusNotFound, errCodeExternalSecretNotInstalled, "ExternalSecret is not served by this cluster.")
		return
	}

	result, err := k8score.RefreshExternalSecret(r.Context(), client, k8score.ExternalSecretRefreshRequest{
		GVR:             gvr,
		Namespace:       namespace,
		Name:            name,
		UID:             preconditions.UID,
		ResourceVersion: preconditions.ResourceVersion,
	})
	if err != nil {
		audit.Outcome = s.writeExternalSecretRefreshError(w, namespace, name, err)
		return
	}

	audit.Outcome = "patched"
	s.writeJSON(w, externalSecretRefreshResponse{
		ActionID:           actionID,
		Message:            "Refresh requested",
		APIVersion:         result.APIVersion,
		Namespace:          result.Namespace,
		Name:               result.Name,
		UID:                result.UID,
		ResourceVersion:    result.ResourceVersion,
		PatchAdmitted:      result.PatchAdmitted,
		ObservedSyncStatus: result.ObservedSyncStatus,
	})
}

func resolveExternalSecretGVR(disc *k8s.ResourceDiscovery) (schema.GroupVersionResource, externalSecretDiscoveryState) {
	if disc == nil {
		return schema.GroupVersionResource{}, externalSecretDiscoveryUnavailable
	}
	gvr, found := disc.LookupRefreshingOnMiss(func(d *k8s.ResourceDiscovery) (schema.GroupVersionResource, bool) {
		return d.GetGVRWithGroup("ExternalSecret", k8score.ExternalSecretAPIGroup)
	})
	if found && gvr.Group == k8score.ExternalSecretAPIGroup && gvr.Resource == k8score.ExternalSecretResource && gvr.Version != "" {
		return gvr, externalSecretDiscovered
	}
	if disc.LastRefreshFailed() || disc.GroupHadPartialDiscovery(k8score.ExternalSecretAPIGroup) || (!disc.Complete() && !disc.HasPartialDiscovery()) {
		return schema.GroupVersionResource{}, externalSecretDiscoveryUnavailable
	}
	return schema.GroupVersionResource{}, externalSecretAbsent
}

func externalSecretRefreshUnsupportedMessage(err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "CreatedOnce"):
		return "This ExternalSecret only syncs once on creation and does not support manual refresh."
	case strings.Contains(msg, "Periodic"):
		return "This ExternalSecret has periodic refreshes disabled and does not support manual refresh."
	default:
		return "This ExternalSecret's refresh policy does not support manual refresh."
	}
}

func (s *Server) writeExternalSecretRefreshError(w http.ResponseWriter, namespace, name string, err error) string {
	switch {
	case errors.Is(err, k8score.ErrExternalSecretUIDMismatch):
		s.writeErrorCode(w, http.StatusConflict, errCodeExternalSecretReplaced, "A different ExternalSecret now has this name, so no refresh was requested. Reopen it to review the current resource.")
		return "conflict"
	case apierrors.IsConflict(err):
		s.writeErrorCode(w, http.StatusConflict, errCodeExternalSecretChanged, "The ExternalSecret changed before the refresh could be requested. Refresh and try again.")
		return "conflict"
	case errors.Is(err, k8score.ErrExternalSecretTerminating):
		s.writeErrorCode(w, http.StatusConflict, errCodeExternalSecretTerminating, "This ExternalSecret is terminating and cannot be refreshed.")
		return "refused"
	case errors.Is(err, k8score.ErrExternalSecretRefreshUnsupported):
		s.writeErrorCode(w, http.StatusConflict, errCodeExternalSecretRefreshUnsupported, externalSecretRefreshUnsupportedMessage(err))
		return "refused"
	case errors.Is(err, k8score.ErrExternalSecretUnsupportedGVR):
		s.writeErrorCode(w, http.StatusConflict, errCodeExternalSecretUnsupportedVersion, "This cluster's ExternalSecret API version is not supported for manual refresh.")
		return "refused"
	case errors.Is(err, k8score.ErrExternalSecretMarkerNotStored):
		s.writeErrorCode(w, http.StatusConflict, errCodeExternalSecretRefreshNotStored, "Kubernetes accepted the update, but did not record the refresh request. An admission policy or controller may have overridden it.")
		return "not-stored"
	case apierrors.IsNotFound(err):
		s.writeErrorCode(w, http.StatusNotFound, errCodeExternalSecretNotFound, "ExternalSecret not found")
		return "not-found"
	case apierrors.IsUnauthorized(err):
		s.writeError(w, http.StatusForbidden, "Kubernetes rejected the credentials for this request")
		return "forbidden"
	case apierrors.IsForbidden(err):
		s.writeError(w, http.StatusForbidden, err.Error())
		return "forbidden"
	case apierrors.IsInvalid(err):
		s.writeError(w, http.StatusUnprocessableEntity, err.Error())
		return "invalid"
	case apierrors.IsBadRequest(err):
		s.writeError(w, http.StatusBadRequest, err.Error())
		return "invalid"
	case errors.Is(err, context.DeadlineExceeded), apierrors.IsTimeout(err), apierrors.IsServerTimeout(err):
		s.writeError(w, http.StatusGatewayTimeout, "Kubernetes timed out; check the ExternalSecret's status before retrying")
		return "timeout"
	default:
		log.Printf("[externalsecrets] Failed to request refresh for ExternalSecret %s/%s: %v", sanitizeForLog(namespace), sanitizeForLog(name), err)
		s.writeError(w, http.StatusInternalServerError, "could not request an ExternalSecret refresh")
		return "error"
	}
}
