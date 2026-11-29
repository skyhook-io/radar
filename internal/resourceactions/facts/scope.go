// Package facts computes request-scoped, authorized preview facts
// (autoscaler and GitOps owning-controller context) for the approved
// resource actions from Radar's existing informer caches and ownership/relation
// views.
//
// Facts are informational only and never affect preview digests. Reads stay
// bound to the request's cluster connection, enforce the caller's own access,
// and never fall back to Radar's service-account identity.
package facts

import (
	"slices"
	"strings"

	pkgresourceactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// Scope identifies which preview facts apply to a concrete ActionID.
type Scope struct {
	Autoscaler bool
	GitOps     bool
}

// Any reports whether at least one fact applies.
func (s Scope) Any() bool {
	return s.Autoscaler || s.GitOps
}

type actionSpec struct {
	target resourceid.GroupKind
	scope  Scope
}

var approvedScopes = map[pkgresourceactions.ActionID]actionSpec{
	// Scale actions (autoscaler + gitops).
	"apps/Deployment/scale":       {target: resourceid.GroupKind{Group: "apps", Kind: "Deployment"}, scope: Scope{Autoscaler: true, GitOps: true}},
	"apps/StatefulSet/scale":      {target: resourceid.GroupKind{Group: "apps", Kind: "StatefulSet"}, scope: Scope{Autoscaler: true, GitOps: true}},
	"argoproj.io/Rollout/scale":   {target: resourceid.GroupKind{Group: "argoproj.io", Kind: "Rollout"}, scope: Scope{Autoscaler: true, GitOps: true}},
	"apps/Deployment/pause":       {target: resourceid.GroupKind{Group: "apps", Kind: "Deployment"}, scope: Scope{GitOps: true}},
	"apps/Deployment/resume":      {target: resourceid.GroupKind{Group: "apps", Kind: "Deployment"}, scope: Scope{GitOps: true}},
	"batch/CronJob/suspend":       {target: resourceid.GroupKind{Group: "batch", Kind: "CronJob"}, scope: Scope{GitOps: true}},
	"batch/CronJob/resume":        {target: resourceid.GroupKind{Group: "batch", Kind: "CronJob"}, scope: Scope{GitOps: true}},
	"apps/Deployment/restart":     {target: resourceid.GroupKind{Group: "apps", Kind: "Deployment"}, scope: Scope{GitOps: true}},
	"apps/StatefulSet/restart":    {target: resourceid.GroupKind{Group: "apps", Kind: "StatefulSet"}, scope: Scope{GitOps: true}},
	"apps/DaemonSet/restart":      {target: resourceid.GroupKind{Group: "apps", Kind: "DaemonSet"}, scope: Scope{GitOps: true}},
	"argoproj.io/Rollout/restart": {target: resourceid.GroupKind{Group: "argoproj.io", Kind: "Rollout"}, scope: Scope{GitOps: true}},
	"apps/Deployment/rollback":    {target: resourceid.GroupKind{Group: "apps", Kind: "Deployment"}, scope: Scope{GitOps: true}},
	"batch/CronJob/trigger":       {target: resourceid.GroupKind{Group: "batch", Kind: "CronJob"}, scope: Scope{GitOps: true}},
	// Non-workload action in the approved 14: neither autoscaler nor gitops applies.
	"core/Pod/evict": {target: resourceid.GroupKind{Group: "", Kind: "Pod"}, scope: Scope{}},
}

// ScopeForAction returns which preview facts apply to id.
// Only the 14 approved first-slice actions are recognized; core/Pod/evict and
// any action outside the approved 14 return an empty Scope.
func ScopeForAction(id pkgresourceactions.ActionID) Scope {
	spec, ok := approvedScopes[id]
	if !ok {
		return Scope{}
	}
	return spec.scope
}

// ApprovedActionIDs returns the sorted list of the 14 approved first-slice ActionIDs.
func ApprovedActionIDs() []pkgresourceactions.ActionID {
	ids := make([]pkgresourceactions.ActionID, 0, len(approvedScopes))
	for id := range approvedScopes {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b pkgresourceactions.ActionID) int {
		return strings.Compare(string(a), string(b))
	})
	return ids
}
