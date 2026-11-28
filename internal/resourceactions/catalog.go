package resourceactions

import (
	"fmt"
	"slices"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/rollouts"
)

// Catalog families for all callable current Radar cluster actions.
const (
	FamilyWorkloadRollback  pkgactions.Family = "workload-rollback"
	FamilyWorkloadImages    pkgactions.Family = "workload-images"
	FamilyCronJobTrigger    pkgactions.Family = pkgactions.FamilyCronJobTrigger
	FamilyJobSuspend        pkgactions.Family = "job-suspend"
	FamilyExternalSecrets   pkgactions.Family = "external-secrets"
	FamilyRolloutDelivery   pkgactions.Family = "rollout-delivery"
	FamilyArgoWorkflows     pkgactions.Family = "argo-workflows"
	FamilyArgoCD            pkgactions.Family = "argocd"
	FamilyFluxCD            pkgactions.Family = "fluxcd"
	FamilyCNPG              pkgactions.Family = "cnpg"
	FamilyVelero            pkgactions.Family = "velero"
	FamilyNode              pkgactions.Family = "node"
	FamilyPodSession        pkgactions.Family = "pod-session"
	FamilyGenericResource   pkgactions.Family = "generic-resource"
	FamilyHelm              pkgactions.Family = "helm"
	FamilyCAPI              pkgactions.Family = "capi"
	FamilyOperationalProbes pkgactions.Family = "operational-probes"
)

// Stable ActionIDs for all callable non-reviewed cluster actions currently
// exposed across Radar HTTP routes and MCP tools.
// Reviewed workload ActionIDs live in pkg/resourceactions.
const (
	// Workload rollback & image updates + CronJob trigger + Pod evict.
	// ActionDeploymentRollback, ActionCronJobTrigger, and ActionPodEvict are
	// promoted to typed reviewed specs in pkg/resourceactions and aliased here
	// for existing direct HTTP and MCP callers.
	ActionDeploymentRollback  pkgactions.ActionID = pkgactions.ActionDeploymentRollback
	ActionStatefulSetRollback pkgactions.ActionID = "apps/StatefulSet/rollback"
	ActionDaemonSetRollback   pkgactions.ActionID = "apps/DaemonSet/rollback"
	ActionRolloutRollback     pkgactions.ActionID = "argoproj.io/Rollout/rollback"

	ActionDeploymentSetImages  pkgactions.ActionID = "apps/Deployment/set-images"
	ActionStatefulSetSetImages pkgactions.ActionID = "apps/StatefulSet/set-images"
	ActionDaemonSetSetImages   pkgactions.ActionID = "apps/DaemonSet/set-images"
	ActionRolloutSetImages     pkgactions.ActionID = "argoproj.io/Rollout/set-images"

	ActionCronJobTrigger pkgactions.ActionID = pkgactions.ActionCronJobTrigger
	ActionPodEvict       pkgactions.ActionID = pkgactions.ActionPodEvict

	// Job operations.
	ActionJobSuspend pkgactions.ActionID = "batch/Job/suspend"
	ActionJobResume  pkgactions.ActionID = "batch/Job/resume"

	// External Secrets Operator.
	ActionExternalSecretRefresh pkgactions.ActionID = "external-secrets.io/ExternalSecret/refresh"

	// Argo Rollouts progressive delivery.
	ActionRolloutAbort       pkgactions.ActionID = "argoproj.io/Rollout/abort"
	ActionRolloutRetry       pkgactions.ActionID = "argoproj.io/Rollout/retry"
	ActionRolloutPromote     pkgactions.ActionID = "argoproj.io/Rollout/promote"
	ActionRolloutPromoteFull pkgactions.ActionID = "argoproj.io/Rollout/promote-full"
	ActionRolloutSkipStep    pkgactions.ActionID = "argoproj.io/Rollout/skip-step"

	// Argo Workflows.
	ActionWorkflowStop           pkgactions.ActionID = "argoproj.io/Workflow/stop"
	ActionWorkflowTemplateSubmit pkgactions.ActionID = "argoproj.io/WorkflowTemplate/submit"

	// Argo CD Applications.
	ActionArgoAppSync             pkgactions.ActionID = "argoproj.io/Application/sync"
	ActionArgoAppValidateResource pkgactions.ActionID = "argoproj.io/Application/validate-resource"
	ActionArgoAppRefresh          pkgactions.ActionID = "argoproj.io/Application/refresh"
	ActionArgoAppRollback         pkgactions.ActionID = "argoproj.io/Application/rollback"
	ActionArgoAppTerminate        pkgactions.ActionID = "argoproj.io/Application/terminate"
	ActionArgoAppSuspend          pkgactions.ActionID = "argoproj.io/Application/suspend"
	ActionArgoAppResume           pkgactions.ActionID = "argoproj.io/Application/resume"

	// CloudNativePG Cluster, ScheduledBackup, and Pooler actions.
	ActionCNPGClusterBackup             pkgactions.ActionID = "postgresql.cnpg.io/Cluster/backup"
	ActionCNPGClusterSwitchover         pkgactions.ActionID = "postgresql.cnpg.io/Cluster/switchover"
	ActionCNPGClusterRestart            pkgactions.ActionID = "postgresql.cnpg.io/Cluster/restart"
	ActionCNPGClusterRestartInstance    pkgactions.ActionID = "postgresql.cnpg.io/Cluster/restartInstance"
	ActionCNPGClusterReload             pkgactions.ActionID = "postgresql.cnpg.io/Cluster/reload"
	ActionCNPGClusterFence              pkgactions.ActionID = "postgresql.cnpg.io/Cluster/fence"
	ActionCNPGClusterUnfence            pkgactions.ActionID = "postgresql.cnpg.io/Cluster/unfence"
	ActionCNPGClusterHibernate          pkgactions.ActionID = "postgresql.cnpg.io/Cluster/hibernate"
	ActionCNPGClusterRehydrate          pkgactions.ActionID = "postgresql.cnpg.io/Cluster/rehydrate"
	ActionCNPGClusterCancelBackend      pkgactions.ActionID = "postgresql.cnpg.io/Cluster/cancelBackend"
	ActionCNPGClusterTerminateBackend   pkgactions.ActionID = "postgresql.cnpg.io/Cluster/terminateBackend"
	ActionCNPGClusterDestroyInstance    pkgactions.ActionID = "postgresql.cnpg.io/Cluster/destroyInstance"
	ActionCNPGClusterSetMaintenance     pkgactions.ActionID = "postgresql.cnpg.io/Cluster/setMaintenance"
	ActionCNPGClusterUnsetMaintenance   pkgactions.ActionID = "postgresql.cnpg.io/Cluster/unsetMaintenance"
	ActionCNPGClusterConfigureArchiving pkgactions.ActionID = "postgresql.cnpg.io/Cluster/configureArchiving"
	ActionCNPGClusterRestoreValidation  pkgactions.ActionID = "postgresql.cnpg.io/Cluster/restore-validation"

	ActionCNPGScheduleSuspend      pkgactions.ActionID = "postgresql.cnpg.io/ScheduledBackup/suspend"
	ActionCNPGScheduleResume       pkgactions.ActionID = "postgresql.cnpg.io/ScheduledBackup/resume"
	ActionCNPGScheduleRun          pkgactions.ActionID = "postgresql.cnpg.io/ScheduledBackup/run"
	ActionCNPGScheduleSetSchedule  pkgactions.ActionID = "postgresql.cnpg.io/ScheduledBackup/setSchedule"
	ActionCNPGScheduleRepairMethod pkgactions.ActionID = "postgresql.cnpg.io/ScheduledBackup/repairMethod"

	ActionCNPGPoolerPause  pkgactions.ActionID = "postgresql.cnpg.io/Pooler/pause"
	ActionCNPGPoolerResume pkgactions.ActionID = "postgresql.cnpg.io/Pooler/resume"

	// Velero Schedule, Backup, and Restore actions.
	ActionVeleroScheduleBackup  pkgactions.ActionID = "velero.io/Schedule/backup"
	ActionVeleroSchedulePause   pkgactions.ActionID = "velero.io/Schedule/pause"
	ActionVeleroScheduleResume  pkgactions.ActionID = "velero.io/Schedule/resume"
	ActionVeleroBackupDelete    pkgactions.ActionID = "velero.io/Backup/delete"
	ActionVeleroBackupMessages  pkgactions.ActionID = "velero.io/Backup/messages"
	ActionVeleroBackupContents  pkgactions.ActionID = "velero.io/Backup/contents"
	ActionVeleroBackupLog       pkgactions.ActionID = "velero.io/Backup/log"
	ActionVeleroBackupVolumes   pkgactions.ActionID = "velero.io/Backup/volumes"
	ActionVeleroRestoreMessages pkgactions.ActionID = "velero.io/Restore/messages"
	ActionVeleroRestoreContents pkgactions.ActionID = "velero.io/Restore/contents"
	ActionVeleroRestoreLog      pkgactions.ActionID = "velero.io/Restore/log"
	ActionVeleroRestoreVolumes  pkgactions.ActionID = "velero.io/Restore/volumes"

	// Node operations.
	ActionNodeCordon       pkgactions.ActionID = "core/Node/cordon"
	ActionNodeUncordon     pkgactions.ActionID = "core/Node/uncordon"
	ActionNodeDrain        pkgactions.ActionID = "core/Node/drain"
	ActionNodeDebug        pkgactions.ActionID = "core/Node/debug"
	ActionNodeDebugCleanup pkgactions.ActionID = "core/Node/debug-cleanup"

	// Pod interactive, debug, file, env, and port-forward sessions.
	ActionPodExec              pkgactions.ActionID = "core/Pod/exec"
	ActionPodDebug             pkgactions.ActionID = "core/Pod/debug"
	ActionPodUploadFile        pkgactions.ActionID = "core/Pod/upload-file"
	ActionPodSaveFile          pkgactions.ActionID = "core/Pod/save-file"
	ActionPodRevealEnvironment pkgactions.ActionID = "core/Pod/reveal-environment"
	ActionPodPortForward       pkgactions.ActionID = "core/Pod/port-forward"
	ActionPodPortForwardStop   pkgactions.ActionID = "core/Pod/port-forward-stop"

	// Generic Kubernetes resource mutations.
	ActionResourceApply  pkgactions.ActionID = "k8s/Resource/apply"
	ActionResourceUpdate pkgactions.ActionID = "k8s/Resource/update"
	ActionResourcePatch  pkgactions.ActionID = "k8s/Resource/patch"
	ActionResourceDelete pkgactions.ActionID = "k8s/Resource/delete"

	// Native Helm release operations (streaming and source-upgrade endpoints bind as transport aliases).
	ActionHelmInstall     pkgactions.ActionID = "helm.radar.skyhook.io/Release/install"
	ActionHelmUpgrade     pkgactions.ActionID = "helm.radar.skyhook.io/Release/upgrade"
	ActionHelmRollback    pkgactions.ActionID = "helm.radar.skyhook.io/Release/rollback"
	ActionHelmUninstall   pkgactions.ActionID = "helm.radar.skyhook.io/Release/uninstall"
	ActionHelmApplyValues pkgactions.ActionID = "helm.radar.skyhook.io/Release/apply-values"
	ActionHelmSetSource   pkgactions.ActionID = "helm.radar.skyhook.io/Release/set-source"

	// Cluster API session connect.
	ActionCAPIClusterConnect pkgactions.ActionID = "cluster.x-k8s.io/Cluster/connect"

	// Operational probes, service curl, runtime evidence, self-upgrade, and cloud install.
	ActionTraceProbeInCluster pkgactions.ActionID = "network.radar.skyhook.io/Trace/probe-in-cluster"
	ActionServiceCurl         pkgactions.ActionID = "core/Service/curl"
	ActionApplicationEvidence pkgactions.ActionID = "runtime.radar.skyhook.io/ApplicationEvidence/collect"
	ActionAgentSelfUpgrade    pkgactions.ActionID = "apps/Deployment/self-upgrade"
	ActionCloudInstallStart   pkgactions.ActionID = "cloud.radar.skyhook.io/Install/start"
)

func fluxSupportsSyncWithSource(fk gitops.FluxKindEntry) bool {
	return fk.Kind != "Alert"
}

// FluxActionIDs returns all registered FluxCD catalog ActionIDs for a given verb
// ("reconcile", "sync-with-source", "suspend", or "resume"), derived from
// pkg/gitops's authoritative Flux kind table.
func FluxActionIDs(verb string) []pkgactions.ActionID {
	var out []pkgactions.ActionID
	for _, fk := range gitops.FluxKinds() {
		if verb == "sync-with-source" && !fluxSupportsSyncWithSource(fk) {
			continue
		}
		out = append(out, pkgactions.ActionKey{Group: fk.GVR.Group, Kind: fk.Kind, Action: verb}.ID())
	}
	slices.Sort(out)
	return out
}

func builtinCatalogTarget(kind string) pkgactions.TargetResource {
	b, ok := resourceid.BuiltinForKind(kind)
	if !ok {
		panic("resourceactions: missing builtin kind " + kind)
	}
	scope := pkgactions.ScopeCluster
	if b.Namespaced {
		scope = pkgactions.ScopeNamespaced
	}
	return pkgactions.TargetResource{
		Group:    b.Group,
		Version:  b.Version,
		Kind:     b.Kind,
		Resource: b.Resource,
		Scope:    scope,
	}
}

// catalogEntry constructs a non-reviewed catalog registration. Authorization
// requirements for these operations remain owned by their live native handlers
// and exact requirement helpers rather than duplicated into speculative
// catalog-only permission lists.
func catalogEntry(family pkgactions.Family, target pkgactions.TargetResource, action string, allowUnqualified bool, aliases ...string) Entry {
	key := pkgactions.ActionKey{Group: target.Group, Kind: target.Kind, Action: action}
	return Entry{
		Spec: pkgactions.Spec{
			ID:         key.ID(),
			Key:        key,
			Family:     family,
			Target:     target,
			Reviewable: false,
		},
		GVR:              gvrForTarget(target),
		Aliases:          aliases,
		AllowUnqualified: allowUnqualified,
	}
}

func registerExistingCatalog(r *Registry) error {
	deployTarget := builtinCatalogTarget("Deployment")
	stsTarget := builtinCatalogTarget("StatefulSet")
	dsTarget := builtinCatalogTarget("DaemonSet")
	jobTarget := builtinCatalogTarget("Job")
	nodeTarget := builtinCatalogTarget("Node")
	podTarget := builtinCatalogTarget("Pod")
	svcTarget := builtinCatalogTarget("Service")
	externalSecretTarget := pkgactions.TargetResource{
		Group:    k8score.ExternalSecretAPIGroup,
		Kind:     "ExternalSecret",
		Resource: k8score.ExternalSecretResource,
		Scope:    pkgactions.ScopeNamespaced,
	}
	rolloutTarget := pkgactions.TargetResource{
		Group:    rollouts.GVR.Group,
		Version:  rollouts.GVR.Version,
		Kind:     "Rollout",
		Resource: rollouts.GVR.Resource,
		Scope:    pkgactions.ScopeNamespaced,
	}
	workflowTarget := pkgactions.TargetResource{Group: "argoproj.io", Version: "v1alpha1", Kind: "Workflow", Resource: "workflows", Scope: pkgactions.ScopeNamespaced}
	workflowTemplateTarget := pkgactions.TargetResource{Group: "argoproj.io", Version: "v1alpha1", Kind: "WorkflowTemplate", Resource: "workflowtemplates", Scope: pkgactions.ScopeNamespaced}
	argoAppTarget := pkgactions.TargetResource{Group: "argoproj.io", Version: "v1alpha1", Kind: "Application", Resource: "applications", Scope: pkgactions.ScopeNamespaced}
	cnpgClusterTarget := pkgactions.TargetResource{Group: "postgresql.cnpg.io", Version: "v1", Kind: "Cluster", Resource: "clusters", Scope: pkgactions.ScopeNamespaced}
	cnpgScheduleTarget := pkgactions.TargetResource{Group: "postgresql.cnpg.io", Version: "v1", Kind: "ScheduledBackup", Resource: "scheduledbackups", Scope: pkgactions.ScopeNamespaced}
	cnpgPoolerTarget := pkgactions.TargetResource{Group: "postgresql.cnpg.io", Version: "v1", Kind: "Pooler", Resource: "poolers", Scope: pkgactions.ScopeNamespaced}
	veleroScheduleTarget := pkgactions.TargetResource{Group: "velero.io", Version: "v1", Kind: "Schedule", Resource: "schedules", Scope: pkgactions.ScopeNamespaced}
	veleroBackupTarget := pkgactions.TargetResource{Group: "velero.io", Version: "v1", Kind: "Backup", Resource: "backups", Scope: pkgactions.ScopeNamespaced}
	veleroRestoreTarget := pkgactions.TargetResource{Group: "velero.io", Version: "v1", Kind: "Restore", Resource: "restores", Scope: pkgactions.ScopeNamespaced}
	genericTarget := pkgactions.TargetResource{Group: "k8s", Kind: "Resource", Resource: "resources", Scope: pkgactions.ScopeNamespaced}
	helmTarget := pkgactions.TargetResource{Group: "helm.radar.skyhook.io", Kind: "Release", Resource: "releases", Scope: pkgactions.ScopeNamespaced}
	capiTarget := pkgactions.TargetResource{Group: "cluster.x-k8s.io", Kind: "Cluster", Resource: "clusters", Scope: pkgactions.ScopeNamespaced}
	traceTarget := pkgactions.TargetResource{Group: "network.radar.skyhook.io", Kind: "Trace", Resource: "traces", Scope: pkgactions.ScopeNamespaced}
	appEvidenceTarget := pkgactions.TargetResource{Group: "runtime.radar.skyhook.io", Kind: "ApplicationEvidence", Resource: "application-evidence", Scope: pkgactions.ScopeNamespaced}
	cloudInstallTarget := pkgactions.TargetResource{Group: "cloud.radar.skyhook.io", Kind: "Install", Resource: "installs", Scope: pkgactions.ScopeCluster}

	entries := []Entry{
		// Workload rollback (3 direct-only; Deployment rollback is promoted in registerTypedReviewedActions).
		catalogEntry(FamilyWorkloadRollback, stsTarget, "rollback", true),
		catalogEntry(FamilyWorkloadRollback, dsTarget, "rollback", true),
		catalogEntry(FamilyWorkloadRollback, rolloutTarget, "rollback", true),

		// Workload set-images (4).
		catalogEntry(FamilyWorkloadImages, deployTarget, "set-images", true),
		catalogEntry(FamilyWorkloadImages, stsTarget, "set-images", true),
		catalogEntry(FamilyWorkloadImages, dsTarget, "set-images", true),
		catalogEntry(FamilyWorkloadImages, rolloutTarget, "set-images", true),

		// Job suspend/resume (2).
		catalogEntry(FamilyJobSuspend, jobTarget, pkgactions.VerbSuspend, false),
		catalogEntry(FamilyJobSuspend, jobTarget, pkgactions.VerbResume, false),

		// External Secrets Operator (1).
		catalogEntry(FamilyExternalSecrets, externalSecretTarget, "refresh", false),
		// Argo Rollouts progressive delivery (5).
		catalogEntry(FamilyRolloutDelivery, rolloutTarget, "abort", true),
		catalogEntry(FamilyRolloutDelivery, rolloutTarget, "retry", true),
		catalogEntry(FamilyRolloutDelivery, rolloutTarget, "promote", true),
		catalogEntry(FamilyRolloutDelivery, rolloutTarget, "promote-full", true),
		catalogEntry(FamilyRolloutDelivery, rolloutTarget, "skip-step", true),

		// Argo Workflows (2).
		catalogEntry(FamilyArgoWorkflows, workflowTarget, "stop", false),
		catalogEntry(FamilyArgoWorkflows, workflowTemplateTarget, "submit", false),

		// Argo CD (7).
		catalogEntry(FamilyArgoCD, argoAppTarget, "sync", false),
		catalogEntry(FamilyArgoCD, argoAppTarget, "validate-resource", false),
		catalogEntry(FamilyArgoCD, argoAppTarget, "refresh", false),
		catalogEntry(FamilyArgoCD, argoAppTarget, "rollback", false),
		catalogEntry(FamilyArgoCD, argoAppTarget, "terminate", false),
		catalogEntry(FamilyArgoCD, argoAppTarget, "suspend", false),
		catalogEntry(FamilyArgoCD, argoAppTarget, "resume", false),

		// CNPG Cluster actions (15) + restore-validation (1).
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "backup", false),
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "switchover", false),
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "restart", false),
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "restartInstance", false),
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "reload", false),
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "fence", false),
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "unfence", false),
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "hibernate", false),
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "rehydrate", false),
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "cancelBackend", false),
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "terminateBackend", false),
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "destroyInstance", false),
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "setMaintenance", false),
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "unsetMaintenance", false),
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "configureArchiving", false),
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "restore-validation", false),

		// CNPG ScheduledBackup actions (5).
		catalogEntry(FamilyCNPG, cnpgScheduleTarget, "suspend", false),
		catalogEntry(FamilyCNPG, cnpgScheduleTarget, "resume", false),
		catalogEntry(FamilyCNPG, cnpgScheduleTarget, "run", false),
		catalogEntry(FamilyCNPG, cnpgScheduleTarget, "setSchedule", false),
		catalogEntry(FamilyCNPG, cnpgScheduleTarget, "repairMethod", false),

		// CNPG Pooler actions (2).
		catalogEntry(FamilyCNPG, cnpgPoolerTarget, "pause", false),
		catalogEntry(FamilyCNPG, cnpgPoolerTarget, "resume", false),

		// Velero Schedule, Backup, and Restore actions (12).
		catalogEntry(FamilyVelero, veleroScheduleTarget, "backup", false),
		catalogEntry(FamilyVelero, veleroScheduleTarget, "pause", false),
		catalogEntry(FamilyVelero, veleroScheduleTarget, "resume", false),
		catalogEntry(FamilyVelero, veleroBackupTarget, "delete", false),
		catalogEntry(FamilyVelero, veleroBackupTarget, "messages", false),
		catalogEntry(FamilyVelero, veleroBackupTarget, "contents", false),
		catalogEntry(FamilyVelero, veleroBackupTarget, "log", false),
		catalogEntry(FamilyVelero, veleroBackupTarget, "volumes", false),
		catalogEntry(FamilyVelero, veleroRestoreTarget, "messages", false),
		catalogEntry(FamilyVelero, veleroRestoreTarget, "contents", false),
		catalogEntry(FamilyVelero, veleroRestoreTarget, "log", false),
		catalogEntry(FamilyVelero, veleroRestoreTarget, "volumes", false),

		// Node operations (5).
		catalogEntry(FamilyNode, nodeTarget, "cordon", true),
		catalogEntry(FamilyNode, nodeTarget, "uncordon", true),
		catalogEntry(FamilyNode, nodeTarget, "drain", true),
		catalogEntry(FamilyNode, nodeTarget, "debug", true),
		catalogEntry(FamilyNode, nodeTarget, "debug-cleanup", true),

		// Pod interactive, debug, file, env, and port-forward sessions (7).
		catalogEntry(FamilyPodSession, podTarget, "exec", true),
		catalogEntry(FamilyPodSession, podTarget, "debug", true),
		catalogEntry(FamilyPodSession, podTarget, "upload-file", true),
		catalogEntry(FamilyPodSession, podTarget, "save-file", true),
		catalogEntry(FamilyPodSession, podTarget, "reveal-environment", true),
		catalogEntry(FamilyPodSession, podTarget, "port-forward", true),
		catalogEntry(FamilyPodSession, podTarget, "port-forward-stop", true),

		// Generic Kubernetes resource mutations (4).
		catalogEntry(FamilyGenericResource, genericTarget, "apply", false),
		catalogEntry(FamilyGenericResource, genericTarget, "update", false),
		catalogEntry(FamilyGenericResource, genericTarget, "patch", false),
		catalogEntry(FamilyGenericResource, genericTarget, "delete", false),

		// Native Helm release operations (6).
		catalogEntry(FamilyHelm, helmTarget, "install", false),
		catalogEntry(FamilyHelm, helmTarget, "upgrade", false),
		catalogEntry(FamilyHelm, helmTarget, "rollback", false),
		catalogEntry(FamilyHelm, helmTarget, "uninstall", false),
		catalogEntry(FamilyHelm, helmTarget, "apply-values", false),
		catalogEntry(FamilyHelm, helmTarget, "set-source", false),

		// Cluster API session connect (1).
		catalogEntry(FamilyCAPI, capiTarget, "connect", false),

		// Operational probes, service curl, runtime evidence, self-upgrade, cloud install (5).
		catalogEntry(FamilyOperationalProbes, traceTarget, "probe-in-cluster", false),
		catalogEntry(FamilyOperationalProbes, svcTarget, "curl", false),
		catalogEntry(FamilyOperationalProbes, appEvidenceTarget, "collect", false),
		catalogEntry(FamilyOperationalProbes, deployTarget, "self-upgrade", false),
		catalogEntry(FamilyOperationalProbes, cloudInstallTarget, "start", false),
	}

	// FluxCD actions across all Flux kinds in pkg/gitops (31).
	for _, fk := range gitops.FluxKinds() {
		target := pkgactions.TargetResource{
			Group:    fk.GVR.Group,
			Version:  fk.GVR.Version,
			Kind:     fk.Kind,
			Resource: fk.GVR.Resource,
			Scope:    pkgactions.ScopeNamespaced,
		}
		verbs := []string{"reconcile", "suspend", "resume"}
		if fluxSupportsSyncWithSource(fk) {
			verbs = append(verbs, "sync-with-source")
		}
		for _, verb := range verbs {
			entries = append(entries, catalogEntry(FamilyFluxCD, target, verb, true))
		}
	}

	for _, e := range entries {
		if e.GVR.Group == "" && e.GVR.Resource == "" {
			e.GVR = schema.GroupVersionResource{Group: e.Spec.Target.Group, Version: e.Spec.Target.Version, Resource: e.Spec.Target.Resource}
		}
		if err := r.Register(e); err != nil {
			return fmt.Errorf("register catalog action %s: %w", e.Spec.ID, err)
		}
	}
	return nil
}
