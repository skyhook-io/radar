// Package resourceactions owns the pure, shared contract for Radar resource
// actions: stable action IDs, canonical (group, kind, action) keys, target
// resolution, typed parameters, pure validation, and capability projection.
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
	FamilyScale           Family = "scale"
	FamilyDeploymentPause Family = "deployment-pause"
	FamilyCronJobSuspend  Family = "cronjob-suspend"
	FamilyRestart         Family = "restart"
)

// Action verbs used across workload and schedule families.
const (
	VerbScale   = "scale"
	VerbPause   = "pause"
	VerbResume  = "resume"
	VerbSuspend = "suspend"
	VerbRestart = "restart"
)

// Stable concrete ActionIDs for the reviewed workload families.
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
)

// Scope describes whether a resource action targets a namespaced or cluster-scoped object.
type Scope string

const (
	ScopeNamespaced Scope = "namespaced"
	ScopeCluster    Scope = "cluster"
)

// Permission describes one Kubernetes RBAC requirement for an action stage.
type Permission struct {
	Group    string `json:"group"`
	Resource string `json:"resource"`
	Verb     string `json:"verb"`
}

// TargetResource describes the canonical Kubernetes resource addressed by a concrete action.
type TargetResource struct {
	Group    string `json:"group"`
	Version  string `json:"version,omitempty"`
	Kind     string `json:"kind"`
	Resource string `json:"resource"`
	Scope    Scope  `json:"scope"`
}

// GroupKind returns the target's canonical GroupKind.
func (t TargetResource) GroupKind() resourceid.GroupKind {
	return resourceid.GroupKind{Group: t.Group, Kind: t.Kind}
}

// TargetRef identifies a specific Kubernetes object for an action call.
type TargetRef struct {
	Group     string `json:"group"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
}

// Ref converts t into Radar's canonical resource identity model.
func (t TargetRef) Ref() resourceid.Ref {
	return resourceid.NewRef(t.Group, t.Kind, t.Namespace, t.Name)
}

// ReviewedActionsCapability is the capability projection published by Radar so
// consumers such as Radar Hub know which reviewed action IDs and contract
// version a live Radar instance supports.
type ReviewedActionsCapability struct {
	ContractVersion int        `json:"contractVersion"`
	Actions         []ActionID `json:"actions"`
}

// Spec describes one concrete action in the shared reviewed contract.
type Spec struct {
	ID                 ActionID       `json:"id"`
	Key                ActionKey      `json:"-"`
	Family             Family         `json:"family"`
	Target             TargetResource `json:"target"`
	Reviewable         bool           `json:"reviewable"`
	DirectPermissions  []Permission   `json:"directPermissions,omitempty"`
	PreviewPermissions []Permission   `json:"previewPermissions,omitempty"`
	ExecutePermissions []Permission   `json:"executePermissions,omitempty"`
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

// ResolveTargetByName resolves an unqualified Kubernetes kind, plural, or alias
// (case-insensitive) to a canonical target resource supported by the shared
// contract: built-ins via pkg/resourceid and Argo Rollouts (argoproj.io).
func ResolveTargetByName(name string) (TargetResource, bool) {
	normalized := strings.ToLower(strings.TrimSpace(name))
	if normalized == "" {
		return TargetResource{}, false
	}
	if b, ok := resourceid.BuiltinForName(normalized); ok {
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
		}, true
	}
	switch normalized {
	case "rollout", "rollouts", "ro":
		return targetRollout, true
	}
	return TargetResource{}, false
}

// ResolveTargetWithGroup resolves a kind/plural/alias only when its canonical
// API group equals group. An empty group means the core API group, never
// "any group", so equal kind names in different API groups cannot collide.
func ResolveTargetWithGroup(group, name string) (TargetResource, bool) {
	target, ok := ResolveTargetByName(name)
	if !ok {
		return TargetResource{}, false
	}
	if target.Group != strings.TrimSpace(group) {
		return TargetResource{}, false
	}
	return target, true
}

// Resolve looks up a concrete action using an explicit API group, kind/plural/alias,
// and action verb. The group must match the target's exact canonical API group.
func Resolve(group, kind, action string) (Spec, bool) {
	target, ok := ResolveTargetWithGroup(group, kind)
	if !ok {
		return Spec{}, false
	}
	return Lookup(ActionKey{
		Group:  target.Group,
		Kind:   target.Kind,
		Action: strings.ToLower(strings.TrimSpace(action)),
	})
}

// ResolveUnqualified looks up a concrete action from an unqualified kind spelling
// (such as a URL path parameter or MCP kind argument) and action verb.
func ResolveUnqualified(kind, action string) (Spec, bool) {
	target, ok := ResolveTargetByName(kind)
	if !ok {
		return Spec{}, false
	}
	return Lookup(ActionKey{
		Group:  target.Group,
		Kind:   target.Kind,
		Action: strings.ToLower(strings.TrimSpace(action)),
	})
}
