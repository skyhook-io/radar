package server

import (
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	cnpgsvc "github.com/skyhook-io/radar/internal/cnpg"
	"github.com/skyhook-io/radar/internal/resourceactions"
	"github.com/skyhook-io/radar/pkg/gitops"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func (s *Server) bindAction(r chi.Router, method, pattern string, id pkgactions.ActionID, handler http.HandlerFunc) {
	r.Method(method, pattern, resourceactions.BindHTTPHandler(s.actions(), id, handler))
}

func (s *Server) bindDynamicAction(
	r chi.Router,
	method, pattern string,
	actionIDs []pkgactions.ActionID,
	resolve func(*http.Request) (resourceactions.Entry, bool),
	handler http.HandlerFunc,
) {
	r.Method(method, pattern, resourceactions.BindDynamicHTTPHandler(actionIDs, resolve, handler))
}

func (s *Server) reviewedWorkloadActionIDs() []pkgactions.ActionID {
	return s.actions().ReviewedActionIDs(pkgactions.ReviewRouteScalar)
}

func (s *Server) typedReviewedActionIDs() []pkgactions.ActionID {
	return s.actions().ReviewedActionIDs(pkgactions.ReviewRouteTyped)
}

func workloadKindActionIDs(verb string, includeDaemonSet bool) []pkgactions.ActionID {
	ids := []pkgactions.ActionID{
		pkgactions.ActionKey{Group: "apps", Kind: "Deployment", Action: verb}.ID(),
		pkgactions.ActionKey{Group: "apps", Kind: "StatefulSet", Action: verb}.ID(),
		pkgactions.ActionKey{Group: "argoproj.io", Kind: "Rollout", Action: verb}.ID(),
	}
	if includeDaemonSet {
		ids = append(ids, pkgactions.ActionKey{Group: "apps", Kind: "DaemonSet", Action: verb}.ID())
	}
	slices.Sort(ids)
	return ids
}

func (s *Server) resolveWorkloadKindVerb(verb string) func(*http.Request) (resourceactions.Entry, bool) {
	return func(r *http.Request) (resourceactions.Entry, bool) {
		return s.actions().ResolveUnqualified(chi.URLParam(r, "kind"), verb)
	}
}

func rolloutOperationActionIDs() []pkgactions.ActionID {
	ids := make([]pkgactions.ActionID, 0, len(rolloutOperations))
	for action := range rolloutOperations {
		ids = append(ids, pkgactions.ActionKey{Group: "argoproj.io", Kind: "Rollout", Action: action}.ID())
	}
	slices.Sort(ids)
	return ids
}

func (s *Server) resolveRolloutAction(r *http.Request) (resourceactions.Entry, bool) {
	action := chi.URLParam(r, "action")
	if _, ok := rolloutOperations[action]; !ok {
		return resourceactions.Entry{}, false
	}
	return s.actions().Resolve("argoproj.io", "Rollout", action)
}

func (s *Server) resolveFluxAction(verb string) func(*http.Request) (resourceactions.Entry, bool) {
	return func(r *http.Request) (resourceactions.Entry, bool) {
		kindEntry, err := gitops.ResolveFluxKind(chi.URLParam(r, "kind"))
		if err != nil {
			return resourceactions.Entry{}, false
		}
		return s.actions().Resolve(kindEntry.GVR.Group, kindEntry.Kind, verb)
	}
}

func cnpgClusterActionIDs() []pkgactions.ActionID {
	actions := cnpgsvc.ClusterActions()
	ids := make([]pkgactions.ActionID, 0, len(actions))
	for _, action := range actions {
		ids = append(ids, pkgactions.ActionKey{Group: "postgresql.cnpg.io", Kind: "Cluster", Action: action}.ID())
	}
	slices.Sort(ids)
	return ids
}

func (s *Server) resolveCNPGClusterAction(r *http.Request) (resourceactions.Entry, bool) {
	action := chi.URLParam(r, "action")
	if !cnpgsvc.IsClusterAction(action) {
		return resourceactions.Entry{}, false
	}
	return s.actions().Resolve("postgresql.cnpg.io", "Cluster", action)
}

func cnpgScheduleActionIDs() []pkgactions.ActionID {
	actions := cnpgsvc.ScheduleActions()
	ids := make([]pkgactions.ActionID, 0, len(actions))
	for _, action := range actions {
		ids = append(ids, pkgactions.ActionKey{Group: "postgresql.cnpg.io", Kind: "ScheduledBackup", Action: action}.ID())
	}
	slices.Sort(ids)
	return ids
}

func (s *Server) resolveCNPGScheduleAction(r *http.Request) (resourceactions.Entry, bool) {
	action := chi.URLParam(r, "action")
	if !cnpgsvc.IsScheduleAction(action) {
		return resourceactions.Entry{}, false
	}
	return s.actions().Resolve("postgresql.cnpg.io", "ScheduledBackup", action)
}

func cnpgPoolerActionIDs() []pkgactions.ActionID {
	ids := make([]pkgactions.ActionID, 0, len(poolerActions))
	for _, action := range poolerActions {
		ids = append(ids, pkgactions.ActionKey{Group: "postgresql.cnpg.io", Kind: "Pooler", Action: action}.ID())
	}
	slices.Sort(ids)
	return ids
}

func (s *Server) resolveCNPGPoolerAction(r *http.Request) (resourceactions.Entry, bool) {
	action := chi.URLParam(r, "action")
	if !slices.Contains(poolerActions, action) {
		return resourceactions.Entry{}, false
	}
	return s.actions().Resolve("postgresql.cnpg.io", "Pooler", action)
}

func veleroRunArtifactActionIDs(verb string) []pkgactions.ActionID {
	return []pkgactions.ActionID{
		pkgactions.ActionKey{Group: "velero.io", Kind: "Backup", Action: verb}.ID(),
		pkgactions.ActionKey{Group: "velero.io", Kind: "Restore", Action: verb}.ID(),
	}
}

func (s *Server) resolveVeleroRunArtifactAction(verb string) func(*http.Request) (resourceactions.Entry, bool) {
	return func(r *http.Request) (resourceactions.Entry, bool) {
		kind := strings.ToLower(strings.TrimSpace(chi.URLParam(r, "kind")))
		switch kind {
		case "backup", "backups":
			return s.actions().Resolve("velero.io", "Backup", verb)
		case "restore", "restores":
			return s.actions().Resolve("velero.io", "Restore", verb)
		default:
			return resourceactions.Entry{}, false
		}
	}
}
