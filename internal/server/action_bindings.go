package server

import (
	"net/http"
	"slices"

	"github.com/go-chi/chi/v5"

	cnpgsvc "github.com/skyhook-io/radar/internal/cnpg"
	"github.com/skyhook-io/radar/internal/resourceactions"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func (s *Server) bindAction(r chi.Router, method, pattern string, id pkgactions.ActionID, handler http.HandlerFunc) {
	r.Method(method, pattern, resourceactions.BindHTTPHandler(handler, id))
}

func (s *Server) bindActions(r chi.Router, method, pattern string, actionIDs []pkgactions.ActionID, handler http.HandlerFunc) {
	r.Method(method, pattern, resourceactions.BindHTTPHandler(handler, actionIDs...))
}

func (s *Server) reviewedWorkloadActionIDs() []pkgactions.ActionID {
	return s.actions().ReviewedActionIDs(pkgactions.ReviewRouteScalar)
}

func (s *Server) reviewedServiceActionIDs() []pkgactions.ActionID {
	return s.actions().ReviewedActionIDs(pkgactions.ReviewRouteService)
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

func rolloutOperationActionIDs() []pkgactions.ActionID {
	ids := make([]pkgactions.ActionID, 0, len(rolloutOperations))
	for action := range rolloutOperations {
		ids = append(ids, pkgactions.ActionKey{Group: "argoproj.io", Kind: "Rollout", Action: action}.ID())
	}
	slices.Sort(ids)
	return ids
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

func cnpgScheduleActionIDs() []pkgactions.ActionID {
	actions := cnpgsvc.ScheduleActions()
	ids := make([]pkgactions.ActionID, 0, len(actions))
	for _, action := range actions {
		ids = append(ids, pkgactions.ActionKey{Group: "postgresql.cnpg.io", Kind: "ScheduledBackup", Action: action}.ID())
	}
	slices.Sort(ids)
	return ids
}

func cnpgPoolerActionIDs() []pkgactions.ActionID {
	ids := make([]pkgactions.ActionID, 0, len(poolerActions))
	for _, action := range poolerActions {
		ids = append(ids, pkgactions.ActionKey{Group: "postgresql.cnpg.io", Kind: "Pooler", Action: action}.ID())
	}
	slices.Sort(ids)
	return ids
}

func veleroRunArtifactActionIDs(verb string) []pkgactions.ActionID {
	ids := make([]pkgactions.ActionID, 0, len(veleroRunKinds))
	for _, kind := range veleroRunKinds {
		ids = append(ids, pkgactions.ActionKey{Group: veleroGroup, Kind: kind, Action: verb}.ID())
	}
	slices.Sort(ids)
	return ids
}
