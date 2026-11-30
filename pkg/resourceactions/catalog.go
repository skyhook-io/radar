package resourceactions

import "fmt"

// Shared catalog families for v1 reviewable actions.
const (
	FamilyRestart                      Family = "restart"
	FamilyScale                        Family = "scale"
	FamilyDeploymentPause              Family = "deployment-pause"
	FamilyDeploymentContainerResources Family = "deployment-container-resources"
	FamilyWorkloadRollback             Family = "workload-rollback"
	FamilyCronJob                      Family = "cronjob"
	FamilyPodEvict                     Family = "pod-evict"
)

// Stable v1 reviewable resource-action identifiers.
const (
	ActionDaemonSetRestart                ActionID = "apps/DaemonSet/restart"
	ActionDeploymentPause                 ActionID = "apps/Deployment/pause"
	ActionDeploymentRestart               ActionID = "apps/Deployment/restart"
	ActionDeploymentResume                ActionID = "apps/Deployment/resume"
	ActionDeploymentRollback              ActionID = "apps/Deployment/rollback"
	ActionDeploymentScale                 ActionID = "apps/Deployment/scale"
	ActionDeploymentSetContainerResources ActionID = "apps/Deployment/setContainerResources"
	ActionStatefulSetRestart              ActionID = "apps/StatefulSet/restart"
	ActionStatefulSetScale                ActionID = "apps/StatefulSet/scale"
	ActionRolloutRestart                  ActionID = "argoproj.io/Rollout/restart"
	ActionRolloutScale                    ActionID = "argoproj.io/Rollout/scale"
	ActionCronJobResume                   ActionID = "batch/CronJob/resume"
	ActionCronJobSuspend                  ActionID = "batch/CronJob/suspend"
	ActionCronJobTrigger                  ActionID = "batch/CronJob/trigger"
	ActionPodEvict                        ActionID = "core/Pod/evict"
)

type parameterSchemaKind uint8

const (
	paramSchemaEmpty parameterSchemaKind = iota
	paramSchemaScale
	paramSchemaRollback
	paramSchemaSetContainerResources
)

type catalogSpec struct {
	id            ActionID
	actionVersion int
	family        Family
	scope         TargetScope
	schema        parameterSchemaKind
	observe       bool
}

func (s catalogSpec) entry() CatalogEntry {
	key, _ := ParseActionID(s.id)
	return CatalogEntry{
		ID:               s.id,
		ActionVersion:    s.actionVersion,
		Family:           s.family,
		Verb:             key.Verb,
		Scope:            s.scope,
		ParametersSchema: buildParametersSchema(s.schema),
		Observe:          s.observe,
	}
}

var v1CatalogSpecs = []catalogSpec{
	{id: ActionDaemonSetRestart, actionVersion: 1, family: FamilyRestart, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: true},
	{id: ActionDeploymentPause, actionVersion: 1, family: FamilyDeploymentPause, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionDeploymentRestart, actionVersion: 1, family: FamilyRestart, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: true},
	{id: ActionDeploymentResume, actionVersion: 1, family: FamilyDeploymentPause, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionDeploymentRollback, actionVersion: 1, family: FamilyWorkloadRollback, scope: ScopeNamespaced, schema: paramSchemaRollback, observe: false},
	{id: ActionDeploymentScale, actionVersion: 1, family: FamilyScale, scope: ScopeNamespaced, schema: paramSchemaScale, observe: false},
	{id: ActionDeploymentSetContainerResources, actionVersion: 1, family: FamilyDeploymentContainerResources, scope: ScopeNamespaced, schema: paramSchemaSetContainerResources, observe: false},
	{id: ActionStatefulSetRestart, actionVersion: 1, family: FamilyRestart, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: true},
	{id: ActionStatefulSetScale, actionVersion: 1, family: FamilyScale, scope: ScopeNamespaced, schema: paramSchemaScale, observe: false},
	{id: ActionRolloutRestart, actionVersion: 1, family: FamilyRestart, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionRolloutScale, actionVersion: 1, family: FamilyScale, scope: ScopeNamespaced, schema: paramSchemaScale, observe: false},
	{id: ActionCronJobResume, actionVersion: 1, family: FamilyCronJob, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionCronJobSuspend, actionVersion: 1, family: FamilyCronJob, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionCronJobTrigger, actionVersion: 1, family: FamilyCronJob, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: true},
	{id: ActionPodEvict, actionVersion: 1, family: FamilyPodEvict, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
}

var catalogByID map[ActionID]catalogSpec

func init() {
	catalogByID = make(map[ActionID]catalogSpec, len(v1CatalogSpecs))
	for i, spec := range v1CatalogSpecs {
		if _, ok := ParseActionID(spec.id); !ok {
			panic(fmt.Sprintf("resourceactions: invalid catalog spec %q", spec.id))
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
	actions := make([]CatalogEntry, len(v1CatalogSpecs))
	for i, spec := range v1CatalogSpecs {
		actions[i] = spec.entry()
	}
	return CatalogResponse{
		ContractVersion: ContractVersion,
		Actions:         actions,
	}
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
					"minimum": minRollbackRevision,
					"maximum": maxRollbackRevision,
				},
			},
			"required":             []string{"revision"},
			"additionalProperties": false,
		}
	case paramSchemaSetContainerResources:
		return map[string]any{
			"type": "object",
			"properties": map[string]any{
				"container": map[string]any{
					"type":      "string",
					"minLength": 1,
					"maxLength": 63,
					"pattern":   dns1123LabelPattern,
				},
				"resource": map[string]any{
					"type": "string",
					"enum": []string{"cpu", "memory"},
				},
				"request": map[string]any{
					"type":      "string",
					"minLength": 1,
					"maxLength": maxResourceQuantityLen,
					"pattern":   anyQuantityPattern,
				},
				"limit": map[string]any{
					"type":      "string",
					"minLength": 1,
					"maxLength": maxResourceQuantityLen,
					"pattern":   anyQuantityPattern,
				},
			},
			"required": []string{"container", "resource"},
			"anyOf": []map[string]any{
				{"required": []string{"request"}},
				{"required": []string{"limit"}},
			},
			"allOf": []map[string]any{
				{
					"if": map[string]any{
						"properties": map[string]any{
							"resource": map[string]any{"const": "cpu"},
						},
						"required": []string{"resource"},
					},
					"then": map[string]any{
						"properties": map[string]any{
							"request": map[string]any{"pattern": cpuQuantityPattern},
							"limit":   map[string]any{"pattern": cpuQuantityPattern},
						},
					},
				},
				{
					"if": map[string]any{
						"properties": map[string]any{
							"resource": map[string]any{"const": "memory"},
						},
						"required": []string{"resource"},
					},
					"then": map[string]any{
						"properties": map[string]any{
							"request": map[string]any{"pattern": memoryQuantityPattern},
							"limit":   map[string]any{"pattern": memoryQuantityPattern},
						},
					},
				},
			},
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
