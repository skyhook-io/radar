package server

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/integration"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/kargo"
)

// Kargo write actions. Each runs as the caller through the impersonated
// dynamic client, so Kubernetes RBAC and Kargo's own admission webhooks judge
// the caller; Radar's ServiceAccount stays read-only for kargo.akuity.io. The
// checks before a write are in pkg/kargo, shared with any other host.

var (
	kargoGrantCreatePromotions = Grant{Verb: "create", Group: kargo.Group, Resource: "promotions"}
	// Kargo's Promotion webhook asks for the custom verb promote on the Stage
	// by name, so a Role naming one Stage is enough for that Stage.
	kargoGrantPromoteStage = Grant{Verb: "promote", Group: kargo.Group, Resource: "stages"}
)

// KargoCapabilitiesResponse is GET /api/kargo/projects/{project}/capabilities.
type KargoCapabilitiesResponse struct {
	Context string                 `json:"context"`
	Stages  []KargoStageCapability `json:"stages"`
}

// KargoStageCapability is one Stage: the facts a confirmation sends back
// unchanged, and whether each action is offered.
type KargoStageCapability struct {
	Name    string            `json:"name"`
	Context string            `json:"context"`
	UID     string            `json:"uid"`
	Facts   kargo.StageFacts  `json:"facts"`
	Actions KargoStageActions `json:"actions"`
}

type KargoStageActions struct {
	Promote integration.ActionCapability `json:"promote"`
}

// KargoPromoteParams is the params of POST .../stages/{stage}/promote: the
// Freight the confirmation showed.
type KargoPromoteParams struct {
	Freight string `json:"freight"`
}

// kargoTarget validates the project (a namespace) and refuses one outside the
// --namespace-scope pin, which bindWrite does not check. The answer is
// written when ok is false.
func (s *Server) kargoTarget(w http.ResponseWriter, r *http.Request) (string, bool) {
	project := chi.URLParam(r, "project")
	if len(validation.IsDNS1123Label(project)) > 0 {
		s.writeError(w, http.StatusBadRequest, "invalid project name")
		return "", false
	}
	if outsideNamespacePin(k8s.BoundOrCurrent(r.Context()), project) != nil {
		s.writeError(w, http.StatusForbidden, "project is outside Radar's namespace scope")
		return "", false
	}
	return project, true
}

// handleKargoCapabilities serves GET /api/kargo/projects/{project}/capabilities:
// per Stage, its uid and the facts a Promote confirmation binds, read live as
// the caller, and whether the caller may promote to it. Permission comes from
// SubjectAccessReviews as the caller (create promotions in the project, and
// promote on the Stage by name), or the kubeconfig identity with auth off.
func (s *Server) handleKargoCapabilities(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	project, ok := s.kargoTarget(w, r)
	if !ok {
		return
	}
	dyn, contextName := s.getDynamicClientSnapshotForRequest(r)
	if dyn == nil {
		s.writeError(w, http.StatusServiceUnavailable, "Radar has no client for this cluster right now. Check the cluster connection.")
		return
	}
	snap, err := kargo.ReadProject(r.Context(), dyn, project, time.Now())
	if err != nil {
		s.writeActionError(w, "kargo", err, "read capabilities of", project, "")
		return
	}
	create := kargoGrantCreatePromotions.In(project)
	createPermission := s.grantPermission(r, create)
	resp := KargoCapabilitiesResponse{Context: contextName, Stages: []KargoStageCapability{}}
	for _, name := range snap.StageNames() {
		target, _ := snap.Stage(name)
		promote := kargoGrantPromoteStage.In(project).Named(name)
		grants := []Grant{create, promote}
		verdict := integration.CapabilityVerdict(target.Guard, []string{createPermission, s.grantPermission(r, promote)}, grants)
		if verdict.Permission == integration.PermissionDenied {
			verdict.Reason = fmt.Sprintf("The account Radar uses can't promote to %s (needs %s).", name, verdict.Grant)
		}
		resp.Stages = append(resp.Stages, KargoStageCapability{
			Name: name, Context: contextName, UID: target.UID, Facts: target.Facts,
			Actions: KargoStageActions{Promote: verdict},
		})
	}
	s.writeJSON(w, resp)
}

// handleKargoPromote serves POST /api/kargo/projects/{project}/stages/{stage}/promote
// with an ActionRequest: uid and facts from the capabilities entry the
// confirmation froze, params {freight}. It creates a Promotion as the caller
// and answers its name and whether Kargo will pause auto-promotion for it.
func (s *Server) handleKargoPromote(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnectedForAction(w) {
		return
	}
	project, ok := s.kargoTarget(w, r)
	if !ok {
		return
	}
	stage := chi.URLParam(r, "stage")
	if len(validation.IsDNS1123Subdomain(stage)) > 0 {
		s.writeError(w, http.StatusBadRequest, "invalid stage name")
		return
	}
	req, dyn, ok := s.decodeActionRequest(w, r)
	if !ok {
		return
	}
	review, err := kargo.DecodePromoteReview(req.Facts)
	if err != nil {
		s.writeKargoActionError(w, err, "promote", project, stage)
		return
	}
	var params KargoPromoteParams
	if err := integration.DecodeActionParams(req.Params, &params); err != nil {
		s.writeKargoActionError(w, err, "promote", project, stage)
		return
	}
	auth.AuditLog(r, project, stage)
	res, err := kargo.Promote(r.Context(), dyn, project, stage, req.UID, review, params.Freight, time.Now())
	if err != nil {
		s.writeKargoActionError(w, err, "promote", project, stage)
		return
	}
	log.Printf("[kargo] Promotion %s/%s of %s to Stage %s created", sanitizeForLog(project), sanitizeForLog(res.Promotion), sanitizeForLog(res.Freight), sanitizeForLog(stage))
	s.writeJSON(w, res)
}

// writeKargoActionError turns a pkg/kargo refusal into the shared action
// answer. A denial from Kargo's webhook arrives from Kubernetes as a 500; it
// is answered 403 because nothing was stored.
func (s *Server) writeKargoActionError(w http.ResponseWriter, err error, action, project, stage string) {
	var refusal *kargo.Refusal
	if errors.As(err, &refusal) {
		switch refusal.Code {
		case kargo.RefusalChanged:
			var current any
			if refusal.Current != nil {
				current = refusal.Current
			}
			err = integration.ChangedAction(current, "%s", refusal.Message)
		case kargo.RefusalBlocked:
			err = integration.BlockedAction(refusal.Message)
		case kargo.RefusalInvalid:
			err = integration.RefuseAction(http.StatusBadRequest, "", "%s", refusal.Message)
		case kargo.RefusalDenied:
			err = integration.RefuseAction(http.StatusForbidden, refusal.Code, "%s", refusal.Message)
		case kargo.RefusalNotAvailable:
			err = integration.RefuseAction(http.StatusUnprocessableEntity, refusal.Code, "%s", refusal.Message)
		case kargo.RefusalWebhookUnavailable:
			err = integration.RefuseAction(http.StatusServiceUnavailable, refusal.Code, "%s", refusal.Message)
		case kargo.RefusalUnavailable:
			err = integration.RefuseAction(http.StatusServiceUnavailable, integration.ActionCodeUnavailable, "%s", refusal.Message)
		}
	}
	s.writeActionError(w, "kargo", err, action, project, stage)
}
