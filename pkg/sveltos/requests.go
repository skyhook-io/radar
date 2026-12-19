package sveltos

import "github.com/skyhook-io/radar/pkg/resourceapi"

// PageRequest asks for one page of a section. Limit 0 uses the route's default.
type PageRequest struct {
	Limit  int    `json:"limit,omitempty"`
	Cursor string `json:"cursor,omitempty"`
}

// OverviewRequest is the body of POST /api/sveltos/overview. Targets are
// TargetAPIKey values; without any, the answer covers every target the
// caller can see.
type OverviewRequest struct {
	Namespaces        []string     `json:"namespaces,omitempty"`
	Include           []string     `json:"include,omitempty"`
	Targets           []string     `json:"targets,omitempty"`
	ProfilesPage      *PageRequest `json:"profilesPage,omitempty"`
	RegistrationsPage *PageRequest `json:"registrationsPage,omitempty"`
}

// JoinInventoryRequest is the body of POST /api/sveltos/join-inventory.
// Targets work as in OverviewRequest.
type JoinInventoryRequest struct {
	Namespaces []string `json:"namespaces,omitempty"`
	Targets    []string `json:"targets,omitempty"`
	Limit      int      `json:"limit,omitempty"`
	Cursor     string   `json:"cursor,omitempty"`
}

// AppliedBatchRequest is the body of POST /api/sveltos/applied.
type AppliedBatchRequest struct {
	Targets []AppliedTargetRequest `json:"targets"`
	Limit   int                    `json:"limit,omitempty"`
	Cursor  string                 `json:"cursor,omitempty"`
}

// AppliedTargetRequest names one target and the profiles to read evidence for.
// UID is the registration's; evidence applied before that registration existed
// is reported as such.
type AppliedTargetRequest struct {
	Key      string `json:"key"`
	UID      string `json:"uid,omitempty"`
	Profiles []Ref  `json:"profiles"`
}

// AppliedBatchResponse answers POST /api/sveltos/applied. SessionGen identifies
// Radar's cluster connection, so pages can be checked to describe the same one.
type AppliedBatchResponse struct {
	Page[AppliedBatchItem]
	Context    string                           `json:"context"`
	SessionGen string                           `json:"sessionGen,omitempty"`
	Coverage   map[string]*resourceapi.Coverage `json:"coverage"`
}
