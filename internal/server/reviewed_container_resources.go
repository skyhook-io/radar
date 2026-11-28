package server

import (
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

// reviewedContainerResourcesResponse attaches container and resource dimension
// metadata to the established ReviewView without coupling
// pkg/resourceactions.ReviewView to sizing-only fields.
type reviewedContainerResourcesResponse struct {
	Container string `json:"container"`
	Resource  string `json:"resource"`
	pkgactions.ReviewView
}
