// Package resourceactions owns the pure, shared contract for Radar resource
// actions: stable action IDs, canonical (group, kind, action) keys, typed
// parameters, pure validation, portable review results, and capability
// projection.
//
// It is independent of server handlers, Kubernetes clients, and pkg/k8score so
// both Radar and Radar Hub can share trusted action definitions at compile time.
package resourceactions

import (
	"slices"
	"strings"

	"github.com/skyhook-io/radar/pkg/resourceid"
)

// ContractVersion versions the reviewed resource-action wire contract advertised
// by Radar capabilities and consumed by Radar Hub.
const ContractVersion = 1

// ActionID is the stable wire identifier of a concrete resource action,
// formatted as "<group>/<Kind>/<action>" ("core" represents the core API group).
type ActionID string

// ActionKey uniquely identifies a concrete resource action by canonical API
// group, canonical Kind, and action verb. The core API group is "".
type ActionKey struct {
	Group  string
	Kind   string
	Action string
}

// Valid reports whether k has a canonical Kind and action verb.
func (k ActionKey) Valid() bool {
	return k.Kind != "" && k.Action != ""
}

// GroupKind returns the target's canonical GroupKind.
func (k ActionKey) GroupKind() resourceid.GroupKind {
	return resourceid.GroupKind{Group: k.Group, Kind: k.Kind}
}

// ID formats k as a stable ActionID.
func (k ActionKey) ID() ActionID {
	group := k.Group
	if group == "" {
		group = "core"
	}
	return ActionID(group + "/" + k.Kind + "/" + k.Action)
}

// ParseActionID parses "<group>/<Kind>/<action>" into an ActionKey.
// "core" maps to the empty core API group.
func ParseActionID(id ActionID) (ActionKey, bool) {
	parts := strings.Split(string(id), "/")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return ActionKey{}, false
	}
	group := resourceid.NormalizeGroup(parts[0])
	return ActionKey{Group: group, Kind: parts[1], Action: parts[2]}, true
}

// Family groups related concrete actions that share parameter/execution semantics.
type Family string

const (
	FamilyScale                        Family = "scale"
	FamilyDeploymentPause              Family = "deployment-pause"
	FamilyCronJobSuspend               Family = "cronjob-suspend"
	FamilyRestart                      Family = "restart"
	FamilyDeploymentPodTemplateLabel   Family = "deployment-pod-template-label"
	FamilyServiceSelectorLabel         Family = "service-selector-label"
	FamilyDeploymentContainerResources Family = "deployment-container-resources"
	FamilyDeploymentRollback           Family = "deployment-rollback"
	FamilyCronJobTrigger               Family = "cronjob-trigger"
	FamilyPodEvict                     Family = "pod-evict"
)

// Action verbs used across workload, routing, sizing, schedule, and pod families.
const (
	VerbScale                   = "scale"
	VerbPause                   = "pause"
	VerbResume                  = "resume"
	VerbSuspend                 = "suspend"
	VerbRestart                 = "restart"
	VerbSetPodTemplateLabel     = "setPodTemplateLabel"
	VerbSetServiceSelectorLabel = "setServiceSelectorLabel"
	VerbSetContainerResources   = "setContainerResources"
	VerbRollback                = "rollback"
	VerbTrigger                 = "trigger"
	VerbEvict                   = "evict"
)

// Stable concrete ActionIDs for the reviewed action families.
const (
	ActionDeploymentScale  ActionID = "apps/Deployment/scale"
	ActionStatefulSetScale ActionID = "apps/StatefulSet/scale"
	ActionRolloutScale     ActionID = "argoproj.io/Rollout/scale"

	ActionDeploymentPause  ActionID = "apps/Deployment/pause"
	ActionDeploymentResume ActionID = "apps/Deployment/resume"

	ActionCronJobSuspend ActionID = "batch/CronJob/suspend"
	ActionCronJobResume  ActionID = "batch/CronJob/resume"

	ActionDeploymentRestart  ActionID = "apps/Deployment/restart"
	ActionStatefulSetRestart ActionID = "apps/StatefulSet/restart"
	ActionDaemonSetRestart   ActionID = "apps/DaemonSet/restart"
	ActionRolloutRestart     ActionID = "argoproj.io/Rollout/restart"

	ActionDeploymentSetPodTemplateLabel   ActionID = "apps/Deployment/setPodTemplateLabel"
	ActionServiceSetSelectorLabel         ActionID = "core/Service/setServiceSelectorLabel"
	ActionDeploymentSetContainerResources ActionID = "apps/Deployment/setContainerResources"

	ActionDeploymentRollback ActionID = "apps/Deployment/rollback"
	ActionCronJobTrigger     ActionID = "batch/CronJob/trigger"
	ActionPodEvict           ActionID = "core/Pod/evict"
)

// ReviewRoute identifies which Radar HTTP review endpoint pair serves a
// reviewable action.
type ReviewRoute string

const (
	// ReviewRouteScalar is the established scalar workload review route pair:
	// POST /api/workloads/{kind}/{namespace}/{name}/actions/{preview|execute}.
	ReviewRouteScalar ReviewRoute = "scalar"
	// ReviewRouteService is the established Service routing review route pair:
	// POST /api/services/{namespace}/{name}/actions/{preview|execute}.
	ReviewRouteService ReviewRoute = "service"
	// ReviewRouteTyped is the group-qualified typed action review route pair:
	// POST /api/resource-actions/{group}/{kind}/{namespace}/{name}/{preview|execute}.
	ReviewRouteTyped ReviewRoute = "typed"
)

// Scope describes whether a resource action targets a namespaced or cluster-scoped object.
type Scope string

const (
	ScopeNamespaced Scope = "namespaced"
	ScopeCluster    Scope = "cluster"
)

// Permission describes one Kubernetes RBAC requirement for an action stage.
// Subresource is empty for main-resource access, or the exact Kubernetes
// subresource name (for example "eviction" for pods/eviction or "status" for
// rollouts/status).
type Permission struct {
	Group       string
	Resource    string
	Subresource string
	Verb        string
}

// ResourceWithSubresource formats the Kubernetes RBAC resource string
// ("<resource>/<subresource>" when Subresource is set, otherwise "<resource>").
func (p Permission) ResourceWithSubresource() string {
	if p.Subresource != "" {
		return p.Resource + "/" + p.Subresource
	}
	return p.Resource
}

// TargetResource describes the canonical Kubernetes resource addressed by a concrete action.
type TargetResource struct {
	Group    string
	Version  string
	Kind     string
	Resource string
	Scope    Scope
}

// GroupKind returns the target's canonical GroupKind.
func (t TargetResource) GroupKind() resourceid.GroupKind {
	return resourceid.GroupKind{Group: t.Group, Kind: t.Kind}
}

// ReviewedActionsCapability is the capability projection published by Radar so
// consumers such as Radar Hub know which reviewed action IDs and contract
// version a live Radar instance supports.
type ReviewedActionsCapability struct {
	ContractVersion int        `json:"contractVersion"`
	Actions         []ActionID `json:"actions"`
}

// Spec describes one concrete action in the shared contract.
type Spec struct {
	ID                 ActionID
	Key                ActionKey
	Family             Family
	Target             TargetResource
	Reviewable         bool
	ReviewRoute        ReviewRoute
	DirectPermissions  []Permission
	PreviewPermissions []Permission
	ExecutePermissions []Permission
}

const (
	rolloutGroup    = "argoproj.io"
	rolloutVersion  = "v1alpha1"
	rolloutKind     = "Rollout"
	rolloutResource = "rollouts"
)

var (
	targetDeployment  = builtinTarget("Deployment")
	targetStatefulSet = builtinTarget("StatefulSet")
	targetDaemonSet   = builtinTarget("DaemonSet")
	targetCronJob     = builtinTarget("CronJob")
	targetPod         = builtinTarget("Pod")
	targetService     = builtinTarget("Service")
	targetRollout     = TargetResource{
		Group:    rolloutGroup,
		Version:  rolloutVersion,
		Kind:     rolloutKind,
		Resource: rolloutResource,
		Scope:    ScopeNamespaced,
	}
)

func builtinTarget(kind string) TargetResource {
	b, ok := resourceid.BuiltinForKind(kind)
	if !ok {
		panic("resourceactions: missing builtin kind " + kind)
	}
	scope := ScopeCluster
	if b.Namespaced {
		scope = ScopeNamespaced
	}
	return TargetResource{
		Group:    b.Group,
		Version:  b.Version,
		Kind:     b.Kind,
		Resource: b.Resource,
		Scope:    scope,
	}
}

func patchOnlySpec(family Family, target TargetResource, action string) Spec {
	key := ActionKey{Group: target.Group, Kind: target.Kind, Action: action}
	return Spec{
		ID:                 key.ID(),
		Key:                key,
		Family:             family,
		Target:             target,
		Reviewable:         true,
		ReviewRoute:        ReviewRouteScalar,
		DirectPermissions:  []Permission{{Group: target.Group, Resource: target.Resource, Verb: "patch"}},
		PreviewPermissions: []Permission{{Group: target.Group, Resource: target.Resource, Verb: "get"}},
		ExecutePermissions: []Permission{
			{Group: target.Group, Resource: target.Resource, Verb: "get"},
			{Group: target.Group, Resource: target.Resource, Verb: "patch"},
		},
	}
}

func restartSpec(target TargetResource, directNeedsGet bool) Spec {
	spec := patchOnlySpec(FamilyRestart, target, VerbRestart)
	if directNeedsGet {
		spec.DirectPermissions = []Permission{
			{Group: target.Group, Resource: target.Resource, Verb: "get"},
			{Group: target.Group, Resource: target.Resource, Verb: "patch"},
		}
	}
	return spec
}

func deploymentPodTemplateLabelSpec() Spec {
	key := ActionKey{Group: targetDeployment.Group, Kind: targetDeployment.Kind, Action: VerbSetPodTemplateLabel}
	return Spec{
		ID:          key.ID(),
		Key:         key,
		Family:      FamilyDeploymentPodTemplateLabel,
		Target:      targetDeployment,
		Reviewable:  true,
		ReviewRoute: ReviewRouteScalar,
		// Reviewed-only operation (no direct unreviewed endpoint):
		// preview gathers target + namespace Service evidence; execute adds the target patch.
		PreviewPermissions: []Permission{
			{Group: "apps", Resource: "deployments", Verb: "get"},
			{Group: "", Resource: "services", Verb: "list"},
		},
		ExecutePermissions: []Permission{
			{Group: "apps", Resource: "deployments", Verb: "get"},
			{Group: "", Resource: "services", Verb: "list"},
			{Group: "apps", Resource: "deployments", Verb: "patch"},
		},
	}
}

func serviceSelectorLabelSpec() Spec {
	key := ActionKey{Group: targetService.Group, Kind: targetService.Kind, Action: VerbSetServiceSelectorLabel}
	return Spec{
		ID:          key.ID(),
		Key:         key,
		Family:      FamilyServiceSelectorLabel,
		Target:      targetService,
		Reviewable:  true,
		ReviewRoute: ReviewRouteService,
		// Reviewed-only operation served on /api/services/{namespace}/{name}/actions/{preview|execute}:
		// preview gathers target + Pod/EndpointSlice evidence; execute adds the Service patch.
		PreviewPermissions: []Permission{
			{Group: "", Resource: "services", Verb: "get"},
			{Group: "", Resource: "pods", Verb: "list"},
			{Group: "discovery.k8s.io", Resource: "endpointslices", Verb: "list"},
		},
		ExecutePermissions: []Permission{
			{Group: "", Resource: "services", Verb: "get"},
			{Group: "", Resource: "pods", Verb: "list"},
			{Group: "discovery.k8s.io", Resource: "endpointslices", Verb: "list"},
			{Group: "", Resource: "services", Verb: "patch"},
		},
	}
}

func deploymentContainerResourcesSpec() Spec {
	key := ActionKey{Group: targetDeployment.Group, Kind: targetDeployment.Kind, Action: VerbSetContainerResources}
	return Spec{
		ID:          key.ID(),
		Key:         key,
		Family:      FamilyDeploymentContainerResources,
		Target:      targetDeployment,
		Reviewable:  true,
		ReviewRoute: ReviewRouteScalar,
		// Reviewed-only operation (no direct unreviewed endpoint):
		// preview reads only the Deployment; execute adds the strategic merge patch.
		PreviewPermissions: []Permission{
			{Group: "apps", Resource: "deployments", Verb: "get"},
		},
		ExecutePermissions: []Permission{
			{Group: "apps", Resource: "deployments", Verb: "get"},
			{Group: "apps", Resource: "deployments", Verb: "patch"},
		},
	}
}

func deploymentRollbackSpec() Spec {
	key := ActionKey{Group: targetDeployment.Group, Kind: targetDeployment.Kind, Action: VerbRollback}
	return Spec{
		ID:          key.ID(),
		Key:         key,
		Family:      FamilyDeploymentRollback,
		Target:      targetDeployment,
		Reviewable:  true,
		ReviewRoute: ReviewRouteTyped,
		DirectPermissions: []Permission{
			{Group: "apps", Resource: "deployments", Verb: "get"},
			{Group: "apps", Resource: "deployments", Verb: "patch"},
			{Group: "apps", Resource: "replicasets", Verb: "list"},
		},
		PreviewPermissions: []Permission{
			{Group: "apps", Resource: "deployments", Verb: "get"},
			{Group: "apps", Resource: "replicasets", Verb: "list"},
		},
		ExecutePermissions: []Permission{
			{Group: "apps", Resource: "deployments", Verb: "get"},
			{Group: "apps", Resource: "replicasets", Verb: "list"},
			{Group: "apps", Resource: "deployments", Verb: "patch"},
		},
	}
}

func cronJobTriggerSpec() Spec {
	key := ActionKey{Group: targetCronJob.Group, Kind: targetCronJob.Kind, Action: VerbTrigger}
	return Spec{
		ID:          key.ID(),
		Key:         key,
		Family:      FamilyCronJobTrigger,
		Target:      targetCronJob,
		Reviewable:  true,
		ReviewRoute: ReviewRouteTyped,
		DirectPermissions: []Permission{
			{Group: "batch", Resource: "cronjobs", Verb: "get"},
			{Group: "batch", Resource: "jobs", Verb: "create"},
		},
		PreviewPermissions: []Permission{
			{Group: "batch", Resource: "cronjobs", Verb: "get"},
		},
		ExecutePermissions: []Permission{
			{Group: "batch", Resource: "cronjobs", Verb: "get"},
			{Group: "batch", Resource: "jobs", Verb: "create"},
		},
	}
}

func podEvictSpec() Spec {
	key := ActionKey{Group: targetPod.Group, Kind: targetPod.Kind, Action: VerbEvict}
	return Spec{
		ID:          key.ID(),
		Key:         key,
		Family:      FamilyPodEvict,
		Target:      targetPod,
		Reviewable:  true,
		ReviewRoute: ReviewRouteTyped,
		DirectPermissions: []Permission{
			{Group: "", Resource: "pods", Subresource: "eviction", Verb: "create"},
		},
		PreviewPermissions: []Permission{
			{Group: "", Resource: "pods", Verb: "get"},
		},
		ExecutePermissions: []Permission{
			{Group: "", Resource: "pods", Verb: "get"},
			{Group: "", Resource: "pods", Subresource: "eviction", Verb: "create"},
		},
	}
}

var (
	trustedSpecs = func() []Spec {
		specs := []Spec{
			patchOnlySpec(FamilyScale, targetDeployment, VerbScale),
			patchOnlySpec(FamilyScale, targetStatefulSet, VerbScale),
			patchOnlySpec(FamilyScale, targetRollout, VerbScale),

			patchOnlySpec(FamilyDeploymentPause, targetDeployment, VerbPause),
			patchOnlySpec(FamilyDeploymentPause, targetDeployment, VerbResume),

			patchOnlySpec(FamilyCronJobSuspend, targetCronJob, VerbSuspend),
			patchOnlySpec(FamilyCronJobSuspend, targetCronJob, VerbResume),

			restartSpec(targetDeployment, true),
			restartSpec(targetStatefulSet, false),
			restartSpec(targetDaemonSet, false),
			restartSpec(targetRollout, true),

			deploymentPodTemplateLabelSpec(),
			serviceSelectorLabelSpec(),
			deploymentContainerResourcesSpec(),

			deploymentRollbackSpec(),
			cronJobTriggerSpec(),
			podEvictSpec(),
		}
		slices.SortFunc(specs, func(a, b Spec) int {
			return strings.Compare(string(a.ID), string(b.ID))
		})
		return specs
	}()

	specsByKey = func() map[ActionKey]Spec {
		m := make(map[ActionKey]Spec, len(trustedSpecs))
		for _, s := range trustedSpecs {
			m[s.Key] = s
		}
		return m
	}()

	specsByID = func() map[ActionID]Spec {
		m := make(map[ActionID]Spec, len(trustedSpecs))
		for _, s := range trustedSpecs {
			m[s.ID] = s
		}
		return m
	}()
)

func cloneSpec(s Spec) Spec {
	s.DirectPermissions = slices.Clone(s.DirectPermissions)
	s.PreviewPermissions = slices.Clone(s.PreviewPermissions)
	s.ExecutePermissions = slices.Clone(s.ExecutePermissions)
	return s
}

// Specs returns all trusted action specifications sorted by ActionID.
func Specs() []Spec {
	out := make([]Spec, len(trustedSpecs))
	for i, s := range trustedSpecs {
		out[i] = cloneSpec(s)
	}
	return out
}

// Lookup returns the specification for an exact canonical ActionKey.
func Lookup(key ActionKey) (Spec, bool) {
	s, ok := specsByKey[key]
	if !ok {
		return Spec{}, false
	}
	return cloneSpec(s), true
}

// LookupByID returns the specification for a stable ActionID.
func LookupByID(id ActionID) (Spec, bool) {
	s, ok := specsByID[id]
	if !ok {
		return Spec{}, false
	}
	return cloneSpec(s), true
}

// UsesTypedReviewRoute reports whether id is a trusted reviewable action
// served by the group-qualified typed route (/api/resource-actions/...).
func UsesTypedReviewRoute(id ActionID) bool {
	s, ok := specsByID[id]
	return ok && s.Reviewable && s.ReviewRoute == ReviewRouteTyped
}
