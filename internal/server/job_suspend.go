package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	kjson "sigs.k8s.io/json"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

const (
	errCodeJobNotFound             = "job_not_found"
	errCodeJobReplaced             = "job_replaced"
	errCodeJobChanged              = "job_changed"
	errCodeJobTerminating          = "job_terminating"
	errCodeJobTerminal             = "job_terminal"
	errCodeJobJobSetManaged        = "job_jobset_managed"
	errCodeJobKueueManaged         = "job_kueue_managed"
	errCodeJobKueueCheckIncomplete = "job_kueue_check_incomplete"
	errCodeJobSuspendNotStored     = "job_suspend_not_stored"
)

type directResourceUIDPreconditions struct {
	UID             types.UID
	ResourceVersion string
}

func parseDirectResourceUIDRequest(w http.ResponseWriter, r *http.Request) (directResourceUIDPreconditions, int, string) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<10))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return directResourceUIDPreconditions{}, http.StatusRequestEntityTooLarge, "request body is too large"
		}
		return directResourceUIDPreconditions{}, http.StatusBadRequest, "invalid request body: " + err.Error()
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return directResourceUIDPreconditions{}, http.StatusBadRequest, "invalid request body: uid is required"
	}
	var fields struct {
		UID             types.UID       `json:"uid"`
		ResourceVersion json.RawMessage `json:"resourceVersion"`
	}
	strictErrors, err := kjson.UnmarshalStrict(body, &fields)
	if err != nil {
		return directResourceUIDPreconditions{}, http.StatusBadRequest, "invalid request body: " + err.Error()
	}
	if len(strictErrors) > 0 {
		return directResourceUIDPreconditions{}, http.StatusBadRequest, "invalid request body: " + errors.Join(strictErrors...).Error()
	}
	uid := types.UID(strings.TrimSpace(string(fields.UID)))
	if uid == "" {
		return directResourceUIDPreconditions{}, http.StatusBadRequest, "uid is required"
	}
	out := directResourceUIDPreconditions{UID: uid}
	if fields.ResourceVersion != nil {
		var rv string
		if err := json.Unmarshal(fields.ResourceVersion, &rv); err != nil || strings.TrimSpace(rv) == "" {
			return directResourceUIDPreconditions{}, http.StatusBadRequest, "resourceVersion must be a nonempty string"
		}
		out.ResourceVersion = rv
	}
	return out, 0, ""
}

type jobSuspendResponse struct {
	ActionID pkgactions.ActionID `json:"actionId"`
	Message  string              `json:"message"`
	k8score.JobSuspendResult
}

func (s *Server) handleSuspendJob(w http.ResponseWriter, r *http.Request) {
	s.setJobSuspended(w, r, true)
}

func (s *Server) handleResumeJob(w http.ResponseWriter, r *http.Request) {
	s.setJobSuspended(w, r, false)
}

// setJobSuspended patches spec.suspend on a live batch/v1 Job using the
// caller's request-local dynamic client, UID/resourceVersion preconditions,
// and fail-closed Kueue ownership verification.
func (s *Server) setJobSuspended(w http.ResponseWriter, r *http.Request, suspend bool) {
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

	actionID := resourceactions.ActionJobResume
	if suspend {
		actionID = resourceactions.ActionJobSuspend
	}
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
	kueueAPI := resolveKueueWorkloadAPI(conn.Discovery())

	result, err := k8score.SetJobSuspended(r.Context(), client, k8score.JobSuspendRequest{
		Namespace:       namespace,
		Name:            name,
		Suspend:         suspend,
		UID:             preconditions.UID,
		ResourceVersion: preconditions.ResourceVersion,
		Kueue:           kueueAPI,
	})
	if err != nil {
		audit.Outcome = s.writeJobSuspendError(w, namespace, name, suspend, err)
		return
	}

	if result.Changed {
		audit.Outcome = "patched"
	} else {
		audit.Outcome = "already-satisfied"
	}

	message := jobSuspendSuccessMessage(suspend, result.Changed)
	s.writeJSON(w, jobSuspendResponse{
		ActionID:         actionID,
		Message:          message,
		JobSuspendResult: result,
	})
}

func resolveKueueWorkloadAPI(disc *k8s.ResourceDiscovery) k8score.KueueWorkloadAPI {
	if disc == nil {
		return k8score.KueueWorkloadAPI{State: k8score.KueueWorkloadAPIUnknown}
	}
	if gvr, found := disc.GetGVRWithGroup("Workload", kueueGroup); found &&
		gvr.Group == kueueGroup && gvr.Resource == "workloads" && gvr.Version != "" {
		return k8score.KueueWorkloadAPI{State: k8score.KueueWorkloadAPIServed, GVR: gvr}
	}
	if disc.LastRefreshFailed() || disc.GroupHadPartialDiscovery(kueueGroup) || (!disc.Complete() && !disc.HasPartialDiscovery()) {
		disc.RetryFailedRefresh()
		return k8score.KueueWorkloadAPI{State: k8score.KueueWorkloadAPIUnknown}
	}
	return k8score.KueueWorkloadAPI{State: k8score.KueueWorkloadAPIAbsent}
}

func jobSuspendSuccessMessage(suspend, changed bool) string {
	if suspend {
		if changed {
			return "Job suspend requested"
		}
		return "Job is already suspended"
	}
	if changed {
		return "Job resume requested"
	}
	return "Job is already running"
}

func (s *Server) writeJobSuspendError(w http.ResponseWriter, namespace, name string, suspend bool, err error) string {
	switch {
	case errors.Is(err, k8score.ErrJobUIDMismatch):
		s.writeErrorCode(w, http.StatusConflict, errCodeJobReplaced, "A different Job now has this name, so nothing was changed. Reopen it to review the current Job.")
		return "conflict"
	case apierrors.IsConflict(err):
		s.writeErrorCode(w, http.StatusConflict, errCodeJobChanged, "The Job changed before the update could be applied. Refresh and try again.")
		return "conflict"
	case errors.Is(err, k8score.ErrWorkloadTerminating):
		s.writeErrorCode(w, http.StatusConflict, errCodeJobTerminating, "This Job is terminating and cannot be suspended or resumed.")
		return "refused"
	case errors.Is(err, k8score.ErrJobTerminal):
		s.writeErrorCode(w, http.StatusConflict, errCodeJobTerminal, "This Job has already finished and cannot be suspended or resumed.")
		return "refused"
	case errors.Is(err, k8score.ErrJobJobSetManaged):
		s.writeErrorCode(w, http.StatusConflict, errCodeJobJobSetManaged, "This Job is managed by a JobSet, which controls its suspension state. Manage the JobSet instead.")
		return "refused"
	case errors.Is(err, k8score.ErrJobKueueManaged):
		s.writeErrorCode(w, http.StatusConflict, errCodeJobKueueManaged, "This Job is managed by Kueue, which controls its suspension state. Manage it through Kueue instead.")
		return "refused"
	case errors.Is(err, k8score.ErrJobKueueCheckIncomplete):
		switch {
		case apierrors.IsUnauthorized(err):
			s.writeError(w, http.StatusForbidden, "Kubernetes rejected the credentials for this request")
			return "forbidden"
		case apierrors.IsForbidden(err):
			s.writeErrorCode(w, http.StatusForbidden, errCodeJobKueueCheckIncomplete, "Cannot verify whether Kueue manages this Job because listing Kueue Workloads in this namespace is forbidden.")
			return "forbidden"
		case errors.Is(err, context.DeadlineExceeded), apierrors.IsTimeout(err), apierrors.IsServerTimeout(err):
			s.writeErrorCode(w, http.StatusGatewayTimeout, errCodeJobKueueCheckIncomplete, "Kubernetes timed out while checking whether Kueue manages this Job. Nothing was changed.")
			return "timeout"
		default:
			s.writeErrorCode(w, http.StatusServiceUnavailable, errCodeJobKueueCheckIncomplete, "Could not verify whether Kueue manages this Job, so nothing was changed. Try again shortly.")
			return "unavailable"
		}
	case errors.Is(err, k8score.ErrJobSuspendNotStored):
		s.writeErrorCode(w, http.StatusConflict, errCodeJobSuspendNotStored, "Kubernetes accepted the update, but the Job did not keep the requested suspend state. An admission policy or controller may have overridden it.")
		return "not-stored"
	case apierrors.IsNotFound(err):
		s.writeErrorCode(w, http.StatusNotFound, errCodeJobNotFound, "Job not found")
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
		s.writeError(w, http.StatusGatewayTimeout, "Kubernetes timed out; check the Job's current state before retrying")
		return "timeout"
	default:
		log.Printf("[jobs] Failed to set suspend=%t on Job %s/%s: %v", suspend, sanitizeForLog(namespace), sanitizeForLog(name), err)
		s.writeError(w, http.StatusInternalServerError, "could not update the Job")
		return "error"
	}
}
