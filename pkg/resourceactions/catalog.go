package resourceactions

import (
	"fmt"
	"slices"
)

// Shared catalog families for v1 reviewable actions.
const (
	FamilyRestart          Family = "restart"
	FamilyScale            Family = "scale"
	FamilyDeploymentPause  Family = "deployment-pause"
	FamilyWorkloadRollback Family = "workload-rollback"
	FamilyCronJob          Family = "cronjob"
	FamilyPodEvict         Family = "pod-evict"
)

// Stable v1 reviewable resource-action identifiers.
const (
	ActionDaemonSetRestart   ActionID = "apps/DaemonSet/restart"
	ActionDeploymentPause    ActionID = "apps/Deployment/pause"
	ActionDeploymentRestart  ActionID = "apps/Deployment/restart"
	ActionDeploymentResume   ActionID = "apps/Deployment/resume"
	ActionDeploymentRollback ActionID = "apps/Deployment/rollback"
	ActionDeploymentScale    ActionID = "apps/Deployment/scale"
	ActionStatefulSetRestart ActionID = "apps/StatefulSet/restart"
	ActionStatefulSetScale   ActionID = "apps/StatefulSet/scale"
	ActionRolloutRestart     ActionID = "argoproj.io/Rollout/restart"
	ActionRolloutScale       ActionID = "argoproj.io/Rollout/scale"
	ActionCronJobResume      ActionID = "batch/CronJob/resume"
	ActionCronJobSuspend     ActionID = "batch/CronJob/suspend"
	ActionCronJobTrigger     ActionID = "batch/CronJob/trigger"
	ActionPodEvict           ActionID = "core/Pod/evict"
)

type parameterSchemaKind uint8

const (
	paramSchemaEmpty parameterSchemaKind = iota
	paramSchemaScale
	paramSchemaRollback
)

type catalogSpec struct {
	id            ActionID
	actionVersion int
	family        Family
	verb          string
	scope         TargetScope
	schema        parameterSchemaKind
	observe       bool
}

func (s catalogSpec) entry() CatalogEntry {
	return CatalogEntry{
		ID:               s.id,
		ActionVersion:    s.actionVersion,
		Family:           s.family,
		Verb:             s.verb,
		Scope:            s.scope,
		ParametersSchema: buildParametersSchema(s.schema),
		Observe:          s.observe,
	}
}

var v1CatalogSpecs = []catalogSpec{
	{id: ActionDaemonSetRestart, actionVersion: 1, family: FamilyRestart, verb: "restart", scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: true},
	{id: ActionDeploymentPause, actionVersion: 1, family: FamilyDeploymentPause, verb: "pause", scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionDeploymentRestart, actionVersion: 1, family: FamilyRestart, verb: "restart", scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: true},
	{id: ActionDeploymentResume, actionVersion: 1, family: FamilyDeploymentPause, verb: "resume", scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionDeploymentRollback, actionVersion: 1, family: FamilyWorkloadRollback, verb: "rollback", scope: ScopeNamespaced, schema: paramSchemaRollback, observe: false},
	{id: ActionDeploymentScale, actionVersion: 1, family: FamilyScale, verb: "scale", scope: ScopeNamespaced, schema: paramSchemaScale, observe: false},
	{id: ActionStatefulSetRestart, actionVersion: 1, family: FamilyRestart, verb: "restart", scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: true},
	{id: ActionStatefulSetScale, actionVersion: 1, family: FamilyScale, verb: "scale", scope: ScopeNamespaced, schema: paramSchemaScale, observe: false},
	{id: ActionRolloutRestart, actionVersion: 1, family: FamilyRestart, verb: "restart", scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionRolloutScale, actionVersion: 1, family: FamilyScale, verb: "scale", scope: ScopeNamespaced, schema: paramSchemaScale, observe: false},
	{id: ActionCronJobResume, actionVersion: 1, family: FamilyCronJob, verb: "resume", scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionCronJobSuspend, actionVersion: 1, family: FamilyCronJob, verb: "suspend", scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionCronJobTrigger, actionVersion: 1, family: FamilyCronJob, verb: "trigger", scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: true},
	{id: ActionPodEvict, actionVersion: 1, family: FamilyPodEvict, verb: "evict", scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
}

var catalogByID map[ActionID]catalogSpec

func init() {
	catalogByID = make(map[ActionID]catalogSpec, len(v1CatalogSpecs))
	for i, spec := range v1CatalogSpecs {
		key, ok := ParseActionID(spec.id)
		if !ok || key.Verb != spec.verb {
			panic(fmt.Sprintf("resourceactions: invalid catalog spec %q (verb=%q)", spec.id, spec.verb))
		}
		if _, dup := catalogByID[spec.id]; dup {
			panic(fmt.Sprintf("resourceactions: duplicate catalog spec %q", spec.id))
		}
		if i > 0 && v1CatalogSpecs[i-1].id >= spec.id {
			panic(fmt.Sprintf("resourceactions: catalog specs must be sorted (%q >= %q)", v1CatalogSpecs[i-1].id, spec.id))
		}
		catalogByID[spec.id] = spec
	}
}

// Catalog returns a fresh, caller-owned copy of the static v1 resource-action
// catalog sorted by ActionID. Mutating the returned value cannot affect the
// package's canonical catalog.
func Catalog() CatalogResponse {
	return CatalogResponse{
		ContractVersion: ContractVersion,
		Actions:         CatalogEntries(),
	}
}

// CatalogEntries returns a fresh, caller-owned slice of all static v1
// resource-action catalog entries sorted by ActionID.
func CatalogEntries() []CatalogEntry {
	out := make([]CatalogEntry, len(v1CatalogSpecs))
	for i, spec := range v1CatalogSpecs {
		out[i] = spec.entry()
	}
	return out
}

// LookupCatalogEntry returns a fresh, caller-owned CatalogEntry for id if it is
// one of Radar's v1 reviewable resource actions.
func LookupCatalogEntry(id ActionID) (CatalogEntry, bool) {
	spec, ok := catalogByID[id]
	if !ok {
		return CatalogEntry{}, false
	}
	return spec.entry(), true
}

// ActionIDs returns a fresh sorted slice of all v1 reviewable ActionIDs.
func ActionIDs() []ActionID {
	out := make([]ActionID, len(v1CatalogSpecs))
	for i, spec := range v1CatalogSpecs {
		out[i] = spec.id
	}
	slices.Sort(out)
	return out
}

func buildParametersSchema(kind parameterSchemaKind) map[string]any {
	switch kind {
	case paramSchemaScale:
		return map[string]any{
			"type": "object",
			"properties": map[string]any{
				"replicas": map[string]any{
					"type":    "integer",
					"minimum": minScaleReplicas,
					"maximum": maxScaleReplicas,
				},
			},
			"required":             []string{"replicas"},
			"additionalProperties": false,
		}
	case paramSchemaRollback:
		return map[string]any{
			"type": "object",
			"properties": map[string]any{
				"revision": map[string]any{
					"type":    "integer",
					"minimum": 1,
				},
			},
			"required":             []string{"revision"},
			"additionalProperties": false,
		}
	default:
		return map[string]any{
			"type":                 "object",
			"properties":           map[string]any{},
			"additionalProperties": false,
		}
	}
}
