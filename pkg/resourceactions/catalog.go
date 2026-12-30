package resourceactions

import "fmt"

// Shared catalog families for v1 reviewable actions.
const (
	FamilyRestart          Family = "restart"
	FamilyRouting          Family = "routing"
	FamilyScale            Family = "scale"
	FamilyDeploymentPause  Family = "deployment-pause"
	FamilyWorkloadRollback Family = "workload-rollback"
	FamilyWorkloadImages   Family = "workload-images"
	FamilyCronJob          Family = "cronjob"
	FamilyJob              Family = "job"
	FamilyRolloutDelivery  Family = "rollout-delivery"
	FamilyArgoWorkflows    Family = "argo-workflows"
	FamilyCertManager      Family = "cert-manager"
	FamilyFluxCD           Family = "fluxcd"
	FamilySveltos          Family = "sveltos"
	FamilyKEDA             Family = "keda"
	FamilyKueue            Family = "kueue"
	FamilyExternalSecrets  Family = "external-secrets"
	FamilyNode             Family = "node"
	FamilyPodEvict         Family = "pod-evict"
)

// Stable v1 reviewable resource-action identifiers.
const (
	ActionDaemonSetRestart            ActionID = "apps/DaemonSet/restart"
	ActionDaemonSetRollback           ActionID = "apps/DaemonSet/rollback"
	ActionDaemonSetSetImages          ActionID = "apps/DaemonSet/set-images"
	ActionDeploymentPause             ActionID = "apps/Deployment/pause"
	ActionDeploymentRestart           ActionID = "apps/Deployment/restart"
	ActionDeploymentResume            ActionID = "apps/Deployment/resume"
	ActionDeploymentRollback          ActionID = "apps/Deployment/rollback"
	ActionDeploymentScale             ActionID = "apps/Deployment/scale"
	ActionDeploymentSetImages         ActionID = "apps/Deployment/set-images"
	ActionStatefulSetRestart          ActionID = "apps/StatefulSet/restart"
	ActionStatefulSetRollback         ActionID = "apps/StatefulSet/rollback"
	ActionStatefulSetScale            ActionID = "apps/StatefulSet/scale"
	ActionStatefulSetSetImages        ActionID = "apps/StatefulSet/set-images"
	ActionRolloutAbort                ActionID = "argoproj.io/Rollout/abort"
	ActionRolloutRestart              ActionID = "argoproj.io/Rollout/restart"
	ActionRolloutRetry                ActionID = "argoproj.io/Rollout/retry"
	ActionRolloutRollback             ActionID = "argoproj.io/Rollout/rollback"
	ActionRolloutScale                ActionID = "argoproj.io/Rollout/scale"
	ActionWorkflowStop                ActionID = "argoproj.io/Workflow/stop"
	ActionCronJobResume               ActionID = "batch/CronJob/resume"
	ActionCronJobSuspend              ActionID = "batch/CronJob/suspend"
	ActionCronJobTrigger              ActionID = "batch/CronJob/trigger"
	ActionJobResume                   ActionID = "batch/Job/resume"
	ActionJobSuspend                  ActionID = "batch/Job/suspend"
	ActionCertificateRenew            ActionID = "cert-manager.io/Certificate/renew"
	ActionNodeCordon                  ActionID = "core/Node/cordon"
	ActionNodeDrain                   ActionID = "core/Node/drain"
	ActionNodeUncordon                ActionID = "core/Node/uncordon"
	ActionPodEvict                    ActionID = "core/Pod/evict"
	ActionServiceRouteToDeployment    ActionID = "core/Service/route-to-deployment"
	ActionExternalSecretSync          ActionID = "external-secrets.io/ExternalSecret/sync"
	ActionPushSecretSync              ActionID = "external-secrets.io/PushSecret/sync"
	ActionFluxHelmReleaseReconcile    ActionID = "helm.toolkit.fluxcd.io/HelmRelease/reconcile"
	ActionFluxHelmReleaseResume       ActionID = "helm.toolkit.fluxcd.io/HelmRelease/resume"
	ActionFluxHelmReleaseSuspend      ActionID = "helm.toolkit.fluxcd.io/HelmRelease/suspend"
	ActionSveltosClusterProfilePause  ActionID = "config.projectsveltos.io/ClusterProfile/pause"
	ActionSveltosClusterProfileResume ActionID = "config.projectsveltos.io/ClusterProfile/resume"
	ActionSveltosProfilePause         ActionID = "config.projectsveltos.io/Profile/pause"
	ActionSveltosProfileResume        ActionID = "config.projectsveltos.io/Profile/resume"
	ActionScaledJobPause              ActionID = "keda.sh/ScaledJob/pause"
	ActionScaledJobResume             ActionID = "keda.sh/ScaledJob/resume"
	ActionScaledObjectPause           ActionID = "keda.sh/ScaledObject/pause"
	ActionScaledObjectResume          ActionID = "keda.sh/ScaledObject/resume"
	ActionKueueWorkloadResume         ActionID = "kueue.x-k8s.io/Workload/resume"
	ActionKueueWorkloadStop           ActionID = "kueue.x-k8s.io/Workload/stop"
	ActionFluxKustomizationReconcile  ActionID = "kustomize.toolkit.fluxcd.io/Kustomization/reconcile"
	ActionFluxKustomizationResume     ActionID = "kustomize.toolkit.fluxcd.io/Kustomization/resume"
	ActionFluxKustomizationSuspend    ActionID = "kustomize.toolkit.fluxcd.io/Kustomization/suspend"
	ActionFluxAlertResume             ActionID = "notification.toolkit.fluxcd.io/Alert/resume"
	ActionFluxAlertSuspend            ActionID = "notification.toolkit.fluxcd.io/Alert/suspend"
	ActionFluxBucketReconcile         ActionID = "source.toolkit.fluxcd.io/Bucket/reconcile"
	ActionFluxBucketResume            ActionID = "source.toolkit.fluxcd.io/Bucket/resume"
	ActionFluxBucketSuspend           ActionID = "source.toolkit.fluxcd.io/Bucket/suspend"
	ActionFluxGitRepositoryReconcile  ActionID = "source.toolkit.fluxcd.io/GitRepository/reconcile"
	ActionFluxGitRepositoryResume     ActionID = "source.toolkit.fluxcd.io/GitRepository/resume"
	ActionFluxGitRepositorySuspend    ActionID = "source.toolkit.fluxcd.io/GitRepository/suspend"
	ActionFluxHelmChartReconcile      ActionID = "source.toolkit.fluxcd.io/HelmChart/reconcile"
	ActionFluxHelmChartResume         ActionID = "source.toolkit.fluxcd.io/HelmChart/resume"
	ActionFluxHelmChartSuspend        ActionID = "source.toolkit.fluxcd.io/HelmChart/suspend"
	ActionFluxHelmRepositoryReconcile ActionID = "source.toolkit.fluxcd.io/HelmRepository/reconcile"
	ActionFluxHelmRepositoryResume    ActionID = "source.toolkit.fluxcd.io/HelmRepository/resume"
	ActionFluxHelmRepositorySuspend   ActionID = "source.toolkit.fluxcd.io/HelmRepository/suspend"
	ActionFluxOCIRepositoryReconcile  ActionID = "source.toolkit.fluxcd.io/OCIRepository/reconcile"
	ActionFluxOCIRepositoryResume     ActionID = "source.toolkit.fluxcd.io/OCIRepository/resume"
	ActionFluxOCIRepositorySuspend    ActionID = "source.toolkit.fluxcd.io/OCIRepository/suspend"
)

type parameterSchemaKind uint8

const (
	paramSchemaEmpty parameterSchemaKind = iota
	paramSchemaServiceSelector
	paramSchemaScale
	paramSchemaRollback
	paramSchemaSetImages
	paramSchemaDrain
	paramSchemaKEDAPause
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
	{id: ActionDaemonSetRollback, actionVersion: 1, family: FamilyWorkloadRollback, scope: ScopeNamespaced, schema: paramSchemaRollback, observe: false},
	{id: ActionDaemonSetSetImages, actionVersion: 1, family: FamilyWorkloadImages, scope: ScopeNamespaced, schema: paramSchemaSetImages, observe: false},
	{id: ActionDeploymentPause, actionVersion: 1, family: FamilyDeploymentPause, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionDeploymentRestart, actionVersion: 1, family: FamilyRestart, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: true},
	{id: ActionDeploymentResume, actionVersion: 1, family: FamilyDeploymentPause, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionDeploymentRollback, actionVersion: 1, family: FamilyWorkloadRollback, scope: ScopeNamespaced, schema: paramSchemaRollback, observe: false},
	{id: ActionDeploymentScale, actionVersion: 1, family: FamilyScale, scope: ScopeNamespaced, schema: paramSchemaScale, observe: false},
	{id: ActionDeploymentSetImages, actionVersion: 1, family: FamilyWorkloadImages, scope: ScopeNamespaced, schema: paramSchemaSetImages, observe: false},
	{id: ActionStatefulSetRestart, actionVersion: 1, family: FamilyRestart, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: true},
	{id: ActionStatefulSetRollback, actionVersion: 1, family: FamilyWorkloadRollback, scope: ScopeNamespaced, schema: paramSchemaRollback, observe: false},
	{id: ActionStatefulSetScale, actionVersion: 1, family: FamilyScale, scope: ScopeNamespaced, schema: paramSchemaScale, observe: false},
	{id: ActionStatefulSetSetImages, actionVersion: 1, family: FamilyWorkloadImages, scope: ScopeNamespaced, schema: paramSchemaSetImages, observe: false},
	{id: ActionRolloutAbort, actionVersion: 1, family: FamilyRolloutDelivery, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionRolloutRestart, actionVersion: 1, family: FamilyRestart, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionRolloutRetry, actionVersion: 1, family: FamilyRolloutDelivery, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionRolloutRollback, actionVersion: 1, family: FamilyWorkloadRollback, scope: ScopeNamespaced, schema: paramSchemaRollback, observe: false},
	{id: ActionRolloutScale, actionVersion: 1, family: FamilyScale, scope: ScopeNamespaced, schema: paramSchemaScale, observe: false},
	{id: ActionWorkflowStop, actionVersion: 1, family: FamilyArgoWorkflows, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionCronJobResume, actionVersion: 1, family: FamilyCronJob, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionCronJobSuspend, actionVersion: 1, family: FamilyCronJob, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionCronJobTrigger, actionVersion: 1, family: FamilyCronJob, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: true},
	{id: ActionJobResume, actionVersion: 1, family: FamilyJob, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionJobSuspend, actionVersion: 1, family: FamilyJob, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionCertificateRenew, actionVersion: 1, family: FamilyCertManager, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionSveltosClusterProfilePause, actionVersion: 1, family: FamilySveltos, scope: ScopeCluster, schema: paramSchemaEmpty, observe: false},
	{id: ActionSveltosClusterProfileResume, actionVersion: 1, family: FamilySveltos, scope: ScopeCluster, schema: paramSchemaEmpty, observe: false},
	{id: ActionSveltosProfilePause, actionVersion: 1, family: FamilySveltos, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionSveltosProfileResume, actionVersion: 1, family: FamilySveltos, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionNodeCordon, actionVersion: 1, family: FamilyNode, scope: ScopeCluster, schema: paramSchemaEmpty, observe: false},
	{id: ActionNodeDrain, actionVersion: 1, family: FamilyNode, scope: ScopeCluster, schema: paramSchemaDrain, observe: false},
	{id: ActionNodeUncordon, actionVersion: 1, family: FamilyNode, scope: ScopeCluster, schema: paramSchemaEmpty, observe: false},
	{id: ActionPodEvict, actionVersion: 1, family: FamilyPodEvict, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionServiceRouteToDeployment, actionVersion: 1, family: FamilyRouting, scope: ScopeNamespaced, schema: paramSchemaServiceSelector, observe: false},
	{id: ActionExternalSecretSync, actionVersion: 1, family: FamilyExternalSecrets, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionPushSecretSync, actionVersion: 1, family: FamilyExternalSecrets, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionFluxHelmReleaseReconcile, actionVersion: 1, family: FamilyFluxCD, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionFluxHelmReleaseResume, actionVersion: 1, family: FamilyFluxCD, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionFluxHelmReleaseSuspend, actionVersion: 1, family: FamilyFluxCD, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionScaledJobPause, actionVersion: 1, family: FamilyKEDA, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionScaledJobResume, actionVersion: 1, family: FamilyKEDA, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionScaledObjectPause, actionVersion: 1, family: FamilyKEDA, scope: ScopeNamespaced, schema: paramSchemaKEDAPause, observe: false},
	{id: ActionScaledObjectResume, actionVersion: 1, family: FamilyKEDA, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionKueueWorkloadResume, actionVersion: 1, family: FamilyKueue, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionKueueWorkloadStop, actionVersion: 1, family: FamilyKueue, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionFluxKustomizationReconcile, actionVersion: 1, family: FamilyFluxCD, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionFluxKustomizationResume, actionVersion: 1, family: FamilyFluxCD, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionFluxKustomizationSuspend, actionVersion: 1, family: FamilyFluxCD, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionFluxAlertResume, actionVersion: 1, family: FamilyFluxCD, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionFluxAlertSuspend, actionVersion: 1, family: FamilyFluxCD, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionFluxBucketReconcile, actionVersion: 1, family: FamilyFluxCD, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionFluxBucketResume, actionVersion: 1, family: FamilyFluxCD, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionFluxBucketSuspend, actionVersion: 1, family: FamilyFluxCD, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionFluxGitRepositoryReconcile, actionVersion: 1, family: FamilyFluxCD, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionFluxGitRepositoryResume, actionVersion: 1, family: FamilyFluxCD, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionFluxGitRepositorySuspend, actionVersion: 1, family: FamilyFluxCD, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionFluxHelmChartReconcile, actionVersion: 1, family: FamilyFluxCD, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionFluxHelmChartResume, actionVersion: 1, family: FamilyFluxCD, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionFluxHelmChartSuspend, actionVersion: 1, family: FamilyFluxCD, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionFluxHelmRepositoryReconcile, actionVersion: 1, family: FamilyFluxCD, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionFluxHelmRepositoryResume, actionVersion: 1, family: FamilyFluxCD, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionFluxHelmRepositorySuspend, actionVersion: 1, family: FamilyFluxCD, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionFluxOCIRepositoryReconcile, actionVersion: 1, family: FamilyFluxCD, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionFluxOCIRepositoryResume, actionVersion: 1, family: FamilyFluxCD, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
	{id: ActionFluxOCIRepositorySuspend, actionVersion: 1, family: FamilyFluxCD, scope: ScopeNamespaced, schema: paramSchemaEmpty, observe: false},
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
	case paramSchemaServiceSelector:
		return map[string]any{
			"type": "object", "additionalProperties": false,
			"required": []string{"key", "value", "deployment"},
			"properties": map[string]any{
				"key": map[string]any{
					"type": "string", "minLength": 1, "maxLength": 317,
					"pattern":     "^([a-z0-9]([-a-z0-9]*[a-z0-9])?([.][a-z0-9]([-a-z0-9]*[a-z0-9])?)*/)?[a-zA-Z0-9]([-a-zA-Z0-9_.]{0,61}[a-zA-Z0-9])?$",
					"not":         map[string]any{"anyOf": []any{map[string]any{"enum": []string{"pod-template-hash", "rollouts-pod-template-hash"}}, map[string]any{"pattern": "^[^/]{254,}/"}}},
					"description": "Existing Kubernetes Service selector key. Revision selectors are unsupported.",
				},
				"value":      map[string]any{"type": "string", "maxLength": 63, "pattern": "^([a-zA-Z0-9]([-a-zA-Z0-9_.]*[a-zA-Z0-9])?)?$"},
				"deployment": map[string]any{"type": "string", "maxLength": 253, "pattern": "^[a-z0-9]([-a-z0-9]*[a-z0-9])?([.][a-z0-9]([-a-z0-9]*[a-z0-9])?)*$", "description": "Intended destination Deployment in the Service namespace."},
			},
		}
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
	case paramSchemaSetImages:
		return map[string]any{
			"type": "object",
			"properties": map[string]any{
				"updates": map[string]any{
					"type":     "array",
					"minItems": minSetImageUpdates,
					"maxItems": maxSetImageUpdates,
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"type": map[string]any{
								"type": "string",
								"enum": []string{
									WorkloadContainerTypeRegular,
									WorkloadContainerTypeInit,
								},
							},
							"name": map[string]any{
								"type":      "string",
								"minLength": 1,
								"maxLength": maxSetImageContainerNameLen,
								"pattern":   setImagePrintableASCIIPattern,
							},
							"image": map[string]any{
								"type":      "string",
								"minLength": 1,
								"maxLength": maxSetImageRefLen,
								"pattern":   setImagePrintableASCIIPattern,
							},
						},
						"required":             []string{"type", "name", "image"},
						"additionalProperties": false,
					},
				},
			},
			"required":             []string{"updates"},
			"additionalProperties": false,
		}
	case paramSchemaDrain:
		return map[string]any{
			"type": "object",
			"properties": map[string]any{
				"force":              map[string]any{"type": "boolean"},
				"deleteEmptyDirData": map[string]any{"type": "boolean"},
			},
			"additionalProperties": false,
		}
	case paramSchemaKEDAPause:
		return map[string]any{
			"type": "object",
			"properties": map[string]any{
				"replicas": map[string]any{
					"type":        "integer",
					"minimum":     minScaleReplicas,
					"maximum":     maxScaleReplicas,
					"description": "Replicas to hold while paused. Omit to hold no fixed count: the workload keeps the replicas it has when KEDA pauses it. 0 stops every Pod.",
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
