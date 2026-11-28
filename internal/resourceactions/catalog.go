package resourceactions

import (
	"fmt"
	"slices"

	"k8s.io/apimachinery/pkg/runtime/schema"

	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/rollouts"
)

// Catalog families for all callable current Radar cluster actions.
const (
	FamilyWorkloadRollback   pkgactions.Family = "workload-rollback"
	FamilyWorkloadImages     pkgactions.Family = "workload-images"
	FamilyCronJobTrigger     pkgactions.Family = "cronjob-trigger"
	FamilyRolloutDelivery    pkgactions.Family = "rollout-delivery"
	FamilyArgoWorkflows      pkgactions.Family = "argo-workflows"
	FamilyArgoCD             pkgactions.Family = "argocd"
	FamilyFluxCD             pkgactions.Family = "fluxcd"
	FamilyCNPG               pkgactions.Family = "cnpg"
	FamilyVelero             pkgactions.Family = "velero"
	FamilyNode               pkgactions.Family = "node"
	FamilyPodSession         pkgactions.Family = "pod-session"
	FamilyGenericResource    pkgactions.Family = "generic-resource"
	FamilyHelm               pkgactions.Family = "helm"
	FamilyCAPI               pkgactions.Family = "capi"
	FamilyOperationalProbes  pkgactions.Family = "operational-probes"
)

// Stable ActionIDs for all callable non-reviewed cluster actions currently
// exposed across Radar HTTP routes and MCP tools.
// Reviewed workload ActionIDs live in pkg/resourceactions.
const (
	// Workload rollback & image updates + CronJob trigger.
	ActionDeploymentRollback  pkgactions.ActionID = "apps/Deployment/rollback"
	ActionStatefulSetRollback pkgactions.ActionID = "apps/StatefulSet/rollback"
	ActionDaemonSetRollback   pkgactions.ActionID = "apps/DaemonSet/rollback"
	ActionRolloutRollback     pkgactions.ActionID = "argoproj.io/Rollout/rollback"

	ActionDeploymentSetImages  pkgactions.ActionID = "apps/Deployment/set-images"
	ActionStatefulSetSetImages pkgactions.ActionID = "apps/StatefulSet/set-images"
	ActionDaemonSetSetImages   pkgactions.ActionID = "apps/DaemonSet/set-images"
	ActionRolloutSetImages     pkgactions.ActionID = "argoproj.io/Rollout/set-images"

	ActionCronJobTrigger pkgactions.ActionID = "batch/CronJob/trigger"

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
	ActionTraceProbeInCluster      pkgactions.ActionID = "network.radar.skyhook.io/Trace/probe-in-cluster"
	ActionServiceCurl              pkgactions.ActionID = "core/Service/curl"
	ActionApplicationEvidence      pkgactions.ActionID = "runtime.radar.skyhook.io/ApplicationEvidence/collect"
	ActionAgentSelfUpgrade         pkgactions.ActionID = "apps/Deployment/self-upgrade"
	ActionCloudInstallStart        pkgactions.ActionID = "cloud.radar.skyhook.io/Install/start"
)

type fluxCatalogTarget struct {
	target         pkgactions.TargetResource
	syncWithSource bool
}

var fluxCatalogTargets = []fluxCatalogTarget{
	{target: pkgactions.TargetResource{Group: "source.toolkit.fluxcd.io", Version: "v1", Kind: "GitRepository", Resource: "gitrepositories", Scope: pkgactions.ScopeNamespaced}, syncWithSource: true},
	{target: pkgactions.TargetResource{Group: "source.toolkit.fluxcd.io", Version: "v1", Kind: "OCIRepository", Resource: "ocirepositories", Scope: pkgactions.ScopeNamespaced}, syncWithSource: true},
	{target: pkgactions.TargetResource{Group: "source.toolkit.fluxcd.io", Version: "v1", Kind: "HelmRepository", Resource: "helmrepositories", Scope: pkgactions.ScopeNamespaced}, syncWithSource: true},
	{target: pkgactions.TargetResource{Group: "source.toolkit.fluxcd.io", Version: "v1", Kind: "HelmChart", Resource: "helmcharts", Scope: pkgactions.ScopeNamespaced}, syncWithSource: true},
	{target: pkgactions.TargetResource{Group: "source.toolkit.fluxcd.io", Version: "v1", Kind: "Bucket", Resource: "buckets", Scope: pkgactions.ScopeNamespaced}, syncWithSource: true},
	{target: pkgactions.TargetResource{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Kind: "Kustomization", Resource: "kustomizations", Scope: pkgactions.ScopeNamespaced}, syncWithSource: true},
	{target: pkgactions.TargetResource{Group: "helm.toolkit.fluxcd.io", Version: "v2", Kind: "HelmRelease", Resource: "helmreleases", Scope: pkgactions.ScopeNamespaced}, syncWithSource: true},
	{target: pkgactions.TargetResource{Group: "notification.toolkit.fluxcd.io", Version: "v1beta3", Kind: "Alert", Resource: "alerts", Scope: pkgactions.ScopeNamespaced}, syncWithSource: false},
}

// FluxActionIDs returns all registered FluxCD catalog ActionIDs for a given verb
// ("reconcile", "sync-with-source", "suspend", or "resume").
func FluxActionIDs(verb string) []pkgactions.ActionID {
	var out []pkgactions.ActionID
	for _, ft := range fluxCatalogTargets {
		if verb == "sync-with-source" && !ft.syncWithSource {
			continue
		}
		out = append(out, pkgactions.ActionKey{Group: ft.target.Group, Kind: ft.target.Kind, Action: verb}.ID())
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

func catalogEntry(family pkgactions.Family, target pkgactions.TargetResource, action string, perms []pkgactions.Permission, allowUnqualified bool, aliases ...string) Entry {
	key := pkgactions.ActionKey{Group: target.Group, Kind: target.Kind, Action: action}
	return Entry{
		Spec: pkgactions.Spec{
			ID:                key.ID(),
			Key:               key,
			Family:            family,
			Target:            target,
			Reviewable:        false,
			DirectPermissions: perms,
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
	cronTarget := builtinCatalogTarget("CronJob")
	nodeTarget := builtinCatalogTarget("Node")
	podTarget := builtinCatalogTarget("Pod")
	svcTarget := builtinCatalogTarget("Service")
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
		// Workload rollback (4).
		catalogEntry(FamilyWorkloadRollback, deployTarget, "rollback", []pkgactions.Permission{
			{Group: "apps", Resource: "deployments", Verb: "get"},
			{Group: "apps", Resource: "deployments", Verb: "patch"},
			{Group: "apps", Resource: "replicasets", Verb: "list"},
		}, true),
		catalogEntry(FamilyWorkloadRollback, stsTarget, "rollback", []pkgactions.Permission{
			{Group: "apps", Resource: "statefulsets", Verb: "get"},
			{Group: "apps", Resource: "statefulsets", Verb: "patch"},
			{Group: "apps", Resource: "controllerrevisions", Verb: "list"},
		}, true),
		catalogEntry(FamilyWorkloadRollback, dsTarget, "rollback", []pkgactions.Permission{
			{Group: "apps", Resource: "daemonsets", Verb: "get"},
			{Group: "apps", Resource: "daemonsets", Verb: "patch"},
			{Group: "apps", Resource: "controllerrevisions", Verb: "list"},
		}, true),
		catalogEntry(FamilyWorkloadRollback, rolloutTarget, "rollback", []pkgactions.Permission{
			{Group: "argoproj.io", Resource: "rollouts", Verb: "get"},
			{Group: "argoproj.io", Resource: "rollouts", Verb: "patch"},
			{Group: "apps", Resource: "replicasets", Verb: "list"},
		}, true, "ro"),

		// Workload set-images (4).
		catalogEntry(FamilyWorkloadImages, deployTarget, "set-images", []pkgactions.Permission{
			{Group: "apps", Resource: "deployments", Verb: "get"},
			{Group: "apps", Resource: "deployments", Verb: "patch"},
		}, true),
		catalogEntry(FamilyWorkloadImages, stsTarget, "set-images", []pkgactions.Permission{
			{Group: "apps", Resource: "statefulsets", Verb: "get"},
			{Group: "apps", Resource: "statefulsets", Verb: "patch"},
		}, true),
		catalogEntry(FamilyWorkloadImages, dsTarget, "set-images", []pkgactions.Permission{
			{Group: "apps", Resource: "daemonsets", Verb: "get"},
			{Group: "apps", Resource: "daemonsets", Verb: "patch"},
		}, true),
		catalogEntry(FamilyWorkloadImages, rolloutTarget, "set-images", []pkgactions.Permission{
			{Group: "argoproj.io", Resource: "rollouts", Verb: "get"},
			{Group: "argoproj.io", Resource: "rollouts", Verb: "patch"},
		}, true, "ro"),

		// CronJob trigger (1).
		catalogEntry(FamilyCronJobTrigger, cronTarget, "trigger", []pkgactions.Permission{
			{Group: "batch", Resource: "cronjobs", Verb: "get"},
			{Group: "batch", Resource: "jobs", Verb: "create"},
		}, true),

		// Argo Rollouts progressive delivery (5).
		catalogEntry(FamilyRolloutDelivery, rolloutTarget, "abort", []pkgactions.Permission{
			{Group: "argoproj.io", Resource: "rollouts", Verb: "get"},
			{Group: "argoproj.io", Resource: "rollouts", Subresource: "status", Verb: "patch"},
		}, true, "ro"),
		catalogEntry(FamilyRolloutDelivery, rolloutTarget, "retry", []pkgactions.Permission{
			{Group: "argoproj.io", Resource: "rollouts", Verb: "get"},
			{Group: "argoproj.io", Resource: "rollouts", Subresource: "status", Verb: "patch"},
		}, true, "ro"),
		catalogEntry(FamilyRolloutDelivery, rolloutTarget, "promote", []pkgactions.Permission{
			{Group: "argoproj.io", Resource: "rollouts", Verb: "get"},
			{Group: "argoproj.io", Resource: "rollouts", Subresource: "status", Verb: "patch"},
		}, true, "ro"),
		catalogEntry(FamilyRolloutDelivery, rolloutTarget, "promote-full", []pkgactions.Permission{
			{Group: "argoproj.io", Resource: "rollouts", Verb: "get"},
			{Group: "argoproj.io", Resource: "rollouts", Subresource: "status", Verb: "patch"},
		}, true, "ro"),
		catalogEntry(FamilyRolloutDelivery, rolloutTarget, "skip-step", []pkgactions.Permission{
			{Group: "argoproj.io", Resource: "rollouts", Verb: "get"},
			{Group: "argoproj.io", Resource: "rollouts", Subresource: "status", Verb: "patch"},
		}, true, "ro"),

		// Argo Workflows (2).
		catalogEntry(FamilyArgoWorkflows, workflowTarget, "stop", []pkgactions.Permission{
			{Group: "argoproj.io", Resource: "workflows", Verb: "get"},
			{Group: "argoproj.io", Resource: "workflows", Verb: "patch"},
		}, false),
		catalogEntry(FamilyArgoWorkflows, workflowTemplateTarget, "submit", []pkgactions.Permission{
			{Group: "argoproj.io", Resource: "workflowtemplates", Verb: "get"},
			{Group: "argoproj.io", Resource: "workflows", Verb: "create"},
		}, false),

		// Argo CD (7).
		catalogEntry(FamilyArgoCD, argoAppTarget, "sync", []pkgactions.Permission{{Group: "argoproj.io", Resource: "applications", Verb: "get"}, {Group: "argoproj.io", Resource: "applications", Verb: "patch"}}, false),
		catalogEntry(FamilyArgoCD, argoAppTarget, "validate-resource", []pkgactions.Permission{{Group: "argoproj.io", Resource: "applications", Verb: "get"}, {Group: "argoproj.io", Resource: "applications", Verb: "patch"}}, false),
		catalogEntry(FamilyArgoCD, argoAppTarget, "refresh", []pkgactions.Permission{{Group: "argoproj.io", Resource: "applications", Verb: "get"}, {Group: "argoproj.io", Resource: "applications", Verb: "patch"}}, false),
		catalogEntry(FamilyArgoCD, argoAppTarget, "rollback", []pkgactions.Permission{{Group: "argoproj.io", Resource: "applications", Verb: "get"}, {Group: "argoproj.io", Resource: "applications", Verb: "patch"}}, false),
		catalogEntry(FamilyArgoCD, argoAppTarget, "terminate", []pkgactions.Permission{{Group: "argoproj.io", Resource: "applications", Verb: "get"}, {Group: "argoproj.io", Resource: "applications", Verb: "patch"}}, false),
		catalogEntry(FamilyArgoCD, argoAppTarget, "suspend", []pkgactions.Permission{{Group: "argoproj.io", Resource: "applications", Verb: "get"}, {Group: "argoproj.io", Resource: "applications", Verb: "patch"}}, false),
		catalogEntry(FamilyArgoCD, argoAppTarget, "resume", []pkgactions.Permission{{Group: "argoproj.io", Resource: "applications", Verb: "get"}, {Group: "argoproj.io", Resource: "applications", Verb: "patch"}}, false),

		// CNPG Cluster actions (15) + restore-validation (1).
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "backup", []pkgactions.Permission{{Group: "postgresql.cnpg.io", Resource: "clusters", Verb: "get"}, {Group: "postgresql.cnpg.io", Resource: "backups", Verb: "create"}}, false),
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "switchover", []pkgactions.Permission{{Group: "postgresql.cnpg.io", Resource: "clusters", Verb: "get"}, {Group: "postgresql.cnpg.io", Resource: "clusters", Subresource: "status", Verb: "patch"}}, false),
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "restart", []pkgactions.Permission{{Group: "postgresql.cnpg.io", Resource: "clusters", Verb: "get"}, {Group: "postgresql.cnpg.io", Resource: "clusters", Verb: "patch"}}, false),
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "restartInstance", []pkgactions.Permission{{Group: "postgresql.cnpg.io", Resource: "clusters", Verb: "get"}, {Group: "postgresql.cnpg.io", Resource: "clusters", Subresource: "status", Verb: "patch"}, {Group: "", Resource: "pods", Verb: "delete"}}, false),
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "reload", []pkgactions.Permission{{Group: "postgresql.cnpg.io", Resource: "clusters", Verb: "get"}, {Group: "postgresql.cnpg.io", Resource: "clusters", Verb: "patch"}}, false),
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "fence", []pkgactions.Permission{{Group: "postgresql.cnpg.io", Resource: "clusters", Verb: "get"}, {Group: "postgresql.cnpg.io", Resource: "clusters", Verb: "patch"}}, false),
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "unfence", []pkgactions.Permission{{Group: "postgresql.cnpg.io", Resource: "clusters", Verb: "get"}, {Group: "postgresql.cnpg.io", Resource: "clusters", Verb: "patch"}}, false),
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "hibernate", []pkgactions.Permission{{Group: "postgresql.cnpg.io", Resource: "clusters", Verb: "get"}, {Group: "postgresql.cnpg.io", Resource: "clusters", Verb: "patch"}}, false),
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "rehydrate", []pkgactions.Permission{{Group: "postgresql.cnpg.io", Resource: "clusters", Verb: "get"}, {Group: "postgresql.cnpg.io", Resource: "clusters", Verb: "patch"}}, false),
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "cancelBackend", []pkgactions.Permission{{Group: "postgresql.cnpg.io", Resource: "clusters", Verb: "get"}, {Group: "", Resource: "pods", Subresource: "exec", Verb: "create"}}, false),
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "terminateBackend", []pkgactions.Permission{{Group: "postgresql.cnpg.io", Resource: "clusters", Verb: "get"}, {Group: "", Resource: "pods", Subresource: "exec", Verb: "create"}}, false),
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "destroyInstance", []pkgactions.Permission{{Group: "postgresql.cnpg.io", Resource: "clusters", Verb: "get"}, {Group: "postgresql.cnpg.io", Resource: "clusters", Verb: "patch"}, {Group: "", Resource: "pods", Verb: "delete"}, {Group: "", Resource: "persistentvolumeclaims", Verb: "delete"}}, false),
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "setMaintenance", []pkgactions.Permission{{Group: "postgresql.cnpg.io", Resource: "clusters", Verb: "get"}, {Group: "postgresql.cnpg.io", Resource: "clusters", Verb: "patch"}}, false),
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "unsetMaintenance", []pkgactions.Permission{{Group: "postgresql.cnpg.io", Resource: "clusters", Verb: "get"}, {Group: "postgresql.cnpg.io", Resource: "clusters", Verb: "patch"}}, false),
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "configureArchiving", []pkgactions.Permission{{Group: "postgresql.cnpg.io", Resource: "clusters", Verb: "get"}, {Group: "postgresql.cnpg.io", Resource: "clusters", Verb: "patch"}}, false),
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "restore-validation", []pkgactions.Permission{{Group: "postgresql.cnpg.io", Resource: "clusters", Verb: "get"}, {Group: "postgresql.cnpg.io", Resource: "clusters", Verb: "patch"}}, false),

		// CNPG ScheduledBackup actions (5).
		catalogEntry(FamilyCNPG, cnpgScheduleTarget, "suspend", []pkgactions.Permission{{Group: "postgresql.cnpg.io", Resource: "scheduledbackups", Verb: "get"}, {Group: "postgresql.cnpg.io", Resource: "scheduledbackups", Verb: "patch"}}, false),
		catalogEntry(FamilyCNPG, cnpgScheduleTarget, "resume", []pkgactions.Permission{{Group: "postgresql.cnpg.io", Resource: "scheduledbackups", Verb: "get"}, {Group: "postgresql.cnpg.io", Resource: "scheduledbackups", Verb: "patch"}}, false),
		catalogEntry(FamilyCNPG, cnpgScheduleTarget, "run", []pkgactions.Permission{{Group: "postgresql.cnpg.io", Resource: "scheduledbackups", Verb: "get"}, {Group: "postgresql.cnpg.io", Resource: "backups", Verb: "create"}}, false),
		catalogEntry(FamilyCNPG, cnpgScheduleTarget, "setSchedule", []pkgactions.Permission{{Group: "postgresql.cnpg.io", Resource: "scheduledbackups", Verb: "get"}, {Group: "postgresql.cnpg.io", Resource: "scheduledbackups", Verb: "patch"}}, false),
		catalogEntry(FamilyCNPG, cnpgScheduleTarget, "repairMethod", []pkgactions.Permission{{Group: "postgresql.cnpg.io", Resource: "scheduledbackups", Verb: "get"}, {Group: "postgresql.cnpg.io", Resource: "scheduledbackups", Verb: "patch"}}, false),

		// CNPG Pooler actions (2).
		catalogEntry(FamilyCNPG, cnpgPoolerTarget, "pause", []pkgactions.Permission{{Group: "postgresql.cnpg.io", Resource: "poolers", Verb: "get"}, {Group: "postgresql.cnpg.io", Resource: "poolers", Verb: "patch"}}, false),
		catalogEntry(FamilyCNPG, cnpgPoolerTarget, "resume", []pkgactions.Permission{{Group: "postgresql.cnpg.io", Resource: "poolers", Verb: "get"}, {Group: "postgresql.cnpg.io", Resource: "poolers", Verb: "patch"}}, false),

		// Velero Schedule, Backup, and Restore actions (12).
		catalogEntry(FamilyVelero, veleroScheduleTarget, "backup", []pkgactions.Permission{{Group: "velero.io", Resource: "schedules", Verb: "get"}, {Group: "velero.io", Resource: "backups", Verb: "create"}}, false),
		catalogEntry(FamilyVelero, veleroScheduleTarget, "pause", []pkgactions.Permission{{Group: "velero.io", Resource: "schedules", Verb: "get"}, {Group: "velero.io", Resource: "schedules", Verb: "patch"}}, false),
		catalogEntry(FamilyVelero, veleroScheduleTarget, "resume", []pkgactions.Permission{{Group: "velero.io", Resource: "schedules", Verb: "get"}, {Group: "velero.io", Resource: "schedules", Verb: "patch"}}, false),
		catalogEntry(FamilyVelero, veleroBackupTarget, "delete", []pkgactions.Permission{{Group: "velero.io", Resource: "backups", Verb: "get"}, {Group: "velero.io", Resource: "deletebackuprequests", Verb: "create"}}, false),
		catalogEntry(FamilyVelero, veleroBackupTarget, "messages", []pkgactions.Permission{{Group: "velero.io", Resource: "backups", Verb: "get"}, {Group: "velero.io", Resource: "downloadrequests", Verb: "create"}}, false),
		catalogEntry(FamilyVelero, veleroBackupTarget, "contents", []pkgactions.Permission{{Group: "velero.io", Resource: "backups", Verb: "get"}, {Group: "velero.io", Resource: "downloadrequests", Verb: "create"}}, false),
		catalogEntry(FamilyVelero, veleroBackupTarget, "log", []pkgactions.Permission{{Group: "velero.io", Resource: "backups", Verb: "get"}, {Group: "velero.io", Resource: "downloadrequests", Verb: "create"}}, false),
		catalogEntry(FamilyVelero, veleroBackupTarget, "volumes", []pkgactions.Permission{{Group: "velero.io", Resource: "backups", Verb: "get"}, {Group: "velero.io", Resource: "downloadrequests", Verb: "create"}}, false),
		catalogEntry(FamilyVelero, veleroRestoreTarget, "messages", []pkgactions.Permission{{Group: "velero.io", Resource: "restores", Verb: "get"}, {Group: "velero.io", Resource: "downloadrequests", Verb: "create"}}, false),
		catalogEntry(FamilyVelero, veleroRestoreTarget, "contents", []pkgactions.Permission{{Group: "velero.io", Resource: "restores", Verb: "get"}, {Group: "velero.io", Resource: "downloadrequests", Verb: "create"}}, false),
		catalogEntry(FamilyVelero, veleroRestoreTarget, "log", []pkgactions.Permission{{Group: "velero.io", Resource: "restores", Verb: "get"}, {Group: "velero.io", Resource: "downloadrequests", Verb: "create"}}, false),
		catalogEntry(FamilyVelero, veleroRestoreTarget, "volumes", []pkgactions.Permission{{Group: "velero.io", Resource: "restores", Verb: "get"}, {Group: "velero.io", Resource: "downloadrequests", Verb: "create"}}, false),

		// Node operations (5).
		catalogEntry(FamilyNode, nodeTarget, "cordon", []pkgactions.Permission{{Group: "", Resource: "nodes", Verb: "patch"}}, true),
		catalogEntry(FamilyNode, nodeTarget, "uncordon", []pkgactions.Permission{{Group: "", Resource: "nodes", Verb: "patch"}}, true),
		catalogEntry(FamilyNode, nodeTarget, "drain", []pkgactions.Permission{{Group: "", Resource: "nodes", Verb: "patch"}, {Group: "", Resource: "pods", Subresource: "eviction", Verb: "create"}}, true),
		catalogEntry(FamilyNode, nodeTarget, "debug", []pkgactions.Permission{{Group: "", Resource: "pods", Verb: "create"}}, true),
		catalogEntry(FamilyNode, nodeTarget, "debug-cleanup", []pkgactions.Permission{{Group: "", Resource: "pods", Verb: "delete"}}, true),

		// Pod interactive, debug, file, env, and port-forward sessions (6).
		catalogEntry(FamilyPodSession, podTarget, "exec", []pkgactions.Permission{{Group: "", Resource: "pods", Subresource: "exec", Verb: "create"}}, true),
		catalogEntry(FamilyPodSession, podTarget, "debug", []pkgactions.Permission{{Group: "", Resource: "pods", Subresource: "ephemeralcontainers", Verb: "update"}}, true),
		catalogEntry(FamilyPodSession, podTarget, "upload-file", []pkgactions.Permission{{Group: "", Resource: "pods", Subresource: "exec", Verb: "create"}}, true),
		catalogEntry(FamilyPodSession, podTarget, "save-file", []pkgactions.Permission{{Group: "", Resource: "pods", Subresource: "exec", Verb: "create"}}, true),
		catalogEntry(FamilyPodSession, podTarget, "reveal-environment", []pkgactions.Permission{{Group: "", Resource: "pods", Verb: "get"}, {Group: "", Resource: "secrets", Verb: "get"}}, true),
		catalogEntry(FamilyPodSession, podTarget, "port-forward", []pkgactions.Permission{{Group: "", Resource: "pods", Subresource: "portforward", Verb: "create"}}, true),

		// Generic Kubernetes resource mutations (4).
		catalogEntry(FamilyGenericResource, genericTarget, "apply", nil, false),
		catalogEntry(FamilyGenericResource, genericTarget, "update", nil, false),
		catalogEntry(FamilyGenericResource, genericTarget, "patch", nil, false),
		catalogEntry(FamilyGenericResource, genericTarget, "delete", nil, false),

		// Native Helm release operations (6).
		catalogEntry(FamilyHelm, helmTarget, "install", []pkgactions.Permission{{Group: "", Resource: "secrets", Verb: "create"}}, false),
		catalogEntry(FamilyHelm, helmTarget, "upgrade", []pkgactions.Permission{{Group: "", Resource: "secrets", Verb: "create"}}, false),
		catalogEntry(FamilyHelm, helmTarget, "rollback", []pkgactions.Permission{{Group: "", Resource: "secrets", Verb: "create"}}, false),
		catalogEntry(FamilyHelm, helmTarget, "uninstall", []pkgactions.Permission{{Group: "", Resource: "secrets", Verb: "delete"}}, false),
		catalogEntry(FamilyHelm, helmTarget, "apply-values", []pkgactions.Permission{{Group: "", Resource: "secrets", Verb: "create"}}, false),
		catalogEntry(FamilyHelm, helmTarget, "set-source", []pkgactions.Permission{{Group: "", Resource: "secrets", Verb: "patch"}}, false),

		// Cluster API session connect (1).
		catalogEntry(FamilyCAPI, capiTarget, "connect", []pkgactions.Permission{{Group: "cluster.x-k8s.io", Resource: "clusters", Verb: "get"}, {Group: "", Resource: "secrets", Verb: "get"}}, false),

		// Operational probes, service curl, runtime evidence, self-upgrade, cloud install (5).
		catalogEntry(FamilyOperationalProbes, traceTarget, "probe-in-cluster", []pkgactions.Permission{{Group: "", Resource: "pods", Verb: "create"}}, false),
		catalogEntry(FamilyOperationalProbes, svcTarget, "curl", []pkgactions.Permission{{Group: "", Resource: "services", Verb: "get"}}, false),
		catalogEntry(FamilyOperationalProbes, appEvidenceTarget, "collect", []pkgactions.Permission{{Group: "", Resource: "pods", Subresource: "portforward", Verb: "create"}}, false),
		catalogEntry(FamilyOperationalProbes, deployTarget, "self-upgrade", []pkgactions.Permission{{Group: "apps", Resource: "deployments", Verb: "patch"}}, false),
		catalogEntry(FamilyOperationalProbes, cloudInstallTarget, "start", []pkgactions.Permission{{Group: "", Resource: "secrets", Verb: "create"}}, false),
	}

	// FluxCD actions across all 8 Flux kinds (31).
	for _, ft := range fluxCatalogTargets {
		verbs := []string{"reconcile", "suspend", "resume"}
		if ft.syncWithSource {
			verbs = append(verbs, "sync-with-source")
		}
		for _, verb := range verbs {
			entries = append(entries, catalogEntry(
				FamilyFluxCD,
				ft.target,
				verb,
				[]pkgactions.Permission{
					{Group: ft.target.Group, Resource: ft.target.Resource, Verb: "get"},
					{Group: ft.target.Group, Resource: ft.target.Resource, Verb: "patch"},
				},
				true,
			))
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
