package server

import (
	"net/http"

	"github.com/skyhook-io/radar/internal/resourceactions"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

// reviewedRoutingResponse attaches routing-specific pre-write evidence facts
// to the established ReviewView without coupling pkg/resourceactions.ReviewView
// or the typed review contract to routing-only fields.
type reviewedRoutingResponse struct {
	pkgactions.ReviewView
	RoutingImpact           *resourceactions.ServiceRoutingImpact    `json:"routingImpact,omitempty"`
	DeploymentServiceImpact *resourceactions.DeploymentServiceImpact `json:"deploymentServiceImpact,omitempty"`
}

func (s *Server) handleServiceActionPreview(w http.ResponseWriter, r *http.Request) {
	s.reviewedAction(w, r, resourceactions.ReviewedRequest{
		Route:    pkgactions.ReviewRouteService,
		Group:    "",
		HasGroup: true,
		Kind:     "Service",
	}, false)
}

func (s *Server) handleServiceActionExecute(w http.ResponseWriter, r *http.Request) {
	s.reviewedAction(w, r, resourceactions.ReviewedRequest{
		Route:    pkgactions.ReviewRouteService,
		Group:    "",
		HasGroup: true,
		Kind:     "Service",
	}, true)
}

func (s *Server) writeReviewedActionOutcome(w http.ResponseWriter, outcome resourceactions.ReviewedOutcome) {
	switch facts := outcome.Facts.(type) {
	case *resourceactions.ServiceRoutingImpact:
		s.writeJSON(w, reviewedRoutingResponse{
			ReviewView:    outcome.View,
			RoutingImpact: facts,
		})
	case *resourceactions.DeploymentServiceImpact:
		s.writeJSON(w, reviewedRoutingResponse{
			ReviewView:              outcome.View,
			DeploymentServiceImpact: facts,
		})
	case *resourceactions.ContainerResourcesFacts:
		s.writeJSON(w, reviewedContainerResourcesResponse{
			Container:  facts.Container,
			Resource:   facts.Resource,
			ReviewView: outcome.View,
		})
	default:
		s.writeJSON(w, outcome.View)
	}
}
