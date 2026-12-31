package resourceactions

import (
	"fmt"
	"slices"

	cnpgsvc "github.com/skyhook-io/radar/internal/cnpg"
	velerosvc "github.com/skyhook-io/radar/internal/velero"
	"github.com/skyhook-io/radar/pkg/configrefs"
	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/k8score"
	kargopkg "github.com/skyhook-io/radar/pkg/kargo"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/rollouts"
	"github.com/skyhook-io/radar/pkg/sveltos"
	veleropkg "github.com/skyhook-io/radar/pkg/velero"
)

// Catalog families for existing callable Radar Kubernetes actions.
const (
	FamilyRestart           Family = pkgactions.FamilyRestart
	FamilyRouting           Family = pkgactions.FamilyRouting
	FamilyScale             Family = pkgactions.FamilyScale
	FamilyDeploymentPause   Family = pkgactions.FamilyDeploymentPause
	FamilyWorkloadRollback  Family = pkgactions.FamilyWorkloadRollback
	FamilyWorkloadImages    Family = pkgactions.FamilyWorkloadImages
	FamilyCronJob           Family = pkgactions.FamilyCronJob
	FamilyJob               Family = pkgactions.FamilyJob
	FamilyRolloutDelivery   Family = pkgactions.FamilyRolloutDelivery
	FamilyArgoWorkflows     Family = pkgactions.FamilyArgoWorkflows
	FamilyCertManager       Family = pkgactions.FamilyCertManager
	FamilyArgoCD            Family = "argocd"
	FamilyFluxCD            Family = pkgactions.FamilyFluxCD
	FamilySveltos           Family = pkgactions.FamilySveltos
	FamilyKEDA              Family = pkgactions.FamilyKEDA
	FamilyKueue             Family = pkgactions.FamilyKueue
	FamilyExternalSecrets   Family = pkgactions.FamilyExternalSecrets
	FamilyCNPG              Family = "cnpg"
	FamilyVelero            Family = "velero"
	FamilyKargo             Family = "kargo"
	FamilyNode              Family = pkgactions.FamilyNode
	FamilyPodSession        Family = "pod-session"
	FamilyPodEvict          Family = pkgactions.FamilyPodEvict
	FamilySecret            Family = "secret"
	FamilyGenericResource   Family = "generic-resource"
	FamilyHelm              Family = "helm"
	FamilyCAPI              Family = "capi"
	FamilyOperationalProbes Family = "operational-probes"
)

const helmActionPrefix = "helm.radar.skyhook.io/Release/"

// HelmActionID identifies the operation registered by the Helm adapter.
func HelmActionID(verb string) ActionID { return ActionID(helmActionPrefix + verb) }

// Stable ActionIDs referenced directly by HTTP route and MCP tool bindings.
// Provider-table families (Argo Rollouts, FluxCD, CNPG actions, Velero run
// artifacts) derive their IDs from the provider tables directly.
const (
	// Deployment pause/resume.
	ActionDeploymentPause  ActionID = pkgactions.ActionDeploymentPause
	ActionDeploymentResume ActionID = pkgactions.ActionDeploymentResume

	// CronJob operations.
	ActionCronJobTrigger ActionID = pkgactions.ActionCronJobTrigger
	ActionCronJobSuspend ActionID = pkgactions.ActionCronJobSuspend
	ActionCronJobResume  ActionID = pkgactions.ActionCronJobResume

	ActionJobRerun ActionID = "batch/Job/rerun"

	// Argo Workflows.
	ActionWorkflowStop           ActionID = pkgactions.ActionWorkflowStop
	ActionWorkflowTemplateSubmit ActionID = "argoproj.io/WorkflowTemplate/submit"

	// Argo CD Applications.
	ActionArgoAppSync             ActionID = "argoproj.io/Application/sync"
	ActionArgoAppValidateResource ActionID = "argoproj.io/Application/validate-resource"
	ActionArgoAppRefresh          ActionID = "argoproj.io/Application/refresh"
	ActionArgoAppRollback         ActionID = "argoproj.io/Application/rollback"
	ActionArgoAppTerminate        ActionID = "argoproj.io/Application/terminate"
	ActionArgoAppSuspend          ActionID = "argoproj.io/Application/suspend"
	ActionArgoAppResume           ActionID = "argoproj.io/Application/resume"

	// CloudNativePG restore-validation (cluster/schedule/pooler {action} routes
	// bind via CNPG*ActionIDs).
	ActionCNPGClusterRestoreValidation ActionID = "postgresql.cnpg.io/Cluster/restore-validation"

	// Velero Schedule and Backup mutations (run artifacts bind via
	// VeleroRunArtifactActionIDs).
	ActionVeleroScheduleBackup ActionID = "velero.io/Schedule/backup"
	ActionVeleroSchedulePause  ActionID = "velero.io/Schedule/pause"
	ActionVeleroScheduleResume ActionID = "velero.io/Schedule/resume"
	ActionVeleroBackupDelete   ActionID = "velero.io/Backup/delete"

	// Kargo: promote a version to a Stage (creates a Promotion).
	ActionKargoStagePromote ActionID = "kargo.akuity.io/Stage/promote"

	// Node operations.
	ActionNodeCordon       ActionID = pkgactions.ActionNodeCordon
	ActionNodeUncordon     ActionID = pkgactions.ActionNodeUncordon
	ActionNodeDrain        ActionID = pkgactions.ActionNodeDrain
	ActionNodeDebug        ActionID = "core/Node/debug"
	ActionNodeDebugCleanup ActionID = "core/Node/debug-cleanup"

	// Pod interactive, debug, file, env, and port-forward sessions.
	ActionPodExec              ActionID = "core/Pod/exec"
	ActionPodDebug             ActionID = "core/Pod/debug"
	ActionPodDebugStop         ActionID = "core/Pod/debug-stop"
	ActionPodUploadFile        ActionID = "core/Pod/upload-file"
	ActionPodEditFile          ActionID = "core/Pod/edit-file"
	ActionPodSaveFile          ActionID = "core/Pod/save-file"
	ActionSecretReveal         ActionID = "core/Secret/reveal"
	ActionPodRevealEnvironment ActionID = "core/Pod/reveal-environment"
	ActionPodPortForward       ActionID = "core/Pod/port-forward"
	ActionPodPortForwardStop   ActionID = "core/Pod/port-forward-stop"
	ActionPodEvict             ActionID = pkgactions.ActionPodEvict

	// Generic Kubernetes resource mutations.
	ActionResourceApply  ActionID = "k8s/Resource/apply"
	ActionResourceUpdate ActionID = "k8s/Resource/update"
	ActionResourcePatch  ActionID = "k8s/Resource/patch"
	ActionResourceDelete ActionID = "k8s/Resource/delete"

	// Native Helm release operations (streaming and source-upgrade endpoints bind as transport aliases).
	ActionHelmInstall     ActionID = helmActionPrefix + "install"
	ActionHelmUpgrade     ActionID = helmActionPrefix + "upgrade"
	ActionHelmRollback    ActionID = helmActionPrefix + "rollback"
	ActionHelmUninstall   ActionID = helmActionPrefix + "uninstall"
	ActionHelmApplyValues ActionID = helmActionPrefix + "apply-values"
	ActionHelmSetSource   ActionID = helmActionPrefix + "set-source"

	// Cluster API session connect.
	ActionCAPIClusterConnect ActionID = "cluster.x-k8s.io/Cluster/connect"

	// Operational probes, service curl, runtime evidence, self-upgrade, and cloud install.
	ActionTraceProbeInCluster ActionID = "network.radar.skyhook.io/Trace/probe-in-cluster"
	ActionServiceCurl         ActionID = "core/Service/curl"
	ActionApplicationEvidence ActionID = "runtime.radar.skyhook.io/ApplicationEvidence/collect"
	ActionAgentSelfUpgrade    ActionID = "apps/Deployment/self-upgrade"
	ActionCloudInstallStart   ActionID = "cloud.radar.skyhook.io/Install/start"
)

// FluxActionIDs returns all registered FluxCD ActionIDs for a given verb
// ("reconcile", "sync-with-source", "suspend", or "resume"), derived from
// pkg/gitops's authoritative kind and eligibility definitions.
func FluxActionIDs(verb string) []ActionID {
	var out []ActionID
	for _, fk := range gitops.FluxKinds() {
		if verb == "sync-with-source" && !gitops.SupportsFluxSyncWithSource(fk.Kind) {
			continue
		}
		out = append(out, ActionKey{Group: fk.GVR.Group, Kind: fk.Kind, Verb: verb}.ID())
	}
	slices.Sort(out)
	return out
}

// CNPGClusterActionIDs returns sorted ActionIDs for CNPG Cluster {action} dispatch.
func CNPGClusterActionIDs() []ActionID {
	return actionIDsForVerbs(cnpgsvc.Group, "Cluster", cnpgsvc.ClusterActions())
}

// CNPGScheduleActionIDs returns sorted ActionIDs for CNPG ScheduledBackup {action} dispatch.
func CNPGScheduleActionIDs() []ActionID {
	return actionIDsForVerbs(cnpgsvc.Group, "ScheduledBackup", cnpgsvc.ScheduleActions())
}

// CNPGPoolerActionIDs returns sorted ActionIDs for CNPG Pooler {action} dispatch.
func CNPGPoolerActionIDs() []ActionID {
	return actionIDsForVerbs(cnpgsvc.Group, "Pooler", cnpgsvc.PoolerActions())
}

// VeleroRunArtifactActionIDs returns sorted ActionIDs for a Velero run artifact verb
// ("messages", "contents", "log", or "volumes") across supported run kinds.
func VeleroRunArtifactActionIDs(verb string) []ActionID {
	runKinds := velerosvc.RunKinds()
	ids := make([]ActionID, 0, len(runKinds))
	for _, rk := range runKinds {
		ids = append(ids, ActionKey{Group: veleropkg.Group, Kind: rk.Kind, Verb: verb}.ID())
	}
	slices.Sort(ids)
	return ids
}

func actionIDsForVerbs(group, kind string, verbs []string) []ActionID {
	ids := make([]ActionID, 0, len(verbs))
	for _, verb := range verbs {
		ids = append(ids, ActionKey{Group: group, Kind: kind, Verb: verb}.ID())
	}
	slices.Sort(ids)
	return ids
}

func builtinTarget(kind string) resourceid.GroupKind {
	b, ok := resourceid.BuiltinForKind(kind)
	if !ok {
		panic("resourceactions: missing builtin kind " + kind)
	}
	return resourceid.GroupKind{Group: b.Group, Kind: b.Kind}
}

func catalogEntry(family Family, target resourceid.GroupKind, verb string) Entry {
	return Entry{
		Key:    ActionKey{Group: target.Group, Kind: target.Kind, Verb: verb},
		Family: family,
	}
}

func registerExistingCatalog(r *Registry) error {
	deployTarget := builtinTarget("Deployment")
	cronJobTarget := builtinTarget("CronJob")
	jobTarget := builtinTarget("Job")
	nodeTarget := builtinTarget("Node")
	podTarget := builtinTarget("Pod")
	svcTarget := builtinTarget("Service")
	rolloutTarget := resourceid.GroupKind{
		Group: rollouts.GVR.Group,
		Kind:  "Rollout",
	}
	certificateTarget := resourceid.GroupKind{Group: configrefs.CertManagerGroup, Kind: "Certificate"}
	workflowTarget := resourceid.GroupKind{Group: "argoproj.io", Kind: "Workflow"}
	workflowTemplateTarget := resourceid.GroupKind{Group: "argoproj.io", Kind: "WorkflowTemplate"}
	kueueWorkloadTarget := resourceid.GroupKind{Group: "kueue.x-k8s.io", Kind: "Workload"}
	sveltosClusterProfileTarget := resourceid.GroupKind{Group: sveltos.ConfigGroup, Kind: "ClusterProfile"}
	sveltosProfileTarget := resourceid.GroupKind{Group: sveltos.ConfigGroup, Kind: "Profile"}
	scaledObjectTarget := resourceid.GroupKind{Group: "keda.sh", Kind: "ScaledObject"}
	scaledJobTarget := resourceid.GroupKind{Group: "keda.sh", Kind: "ScaledJob"}
	externalSecretTarget := resourceid.GroupKind{Group: "external-secrets.io", Kind: "ExternalSecret"}
	pushSecretTarget := resourceid.GroupKind{Group: "external-secrets.io", Kind: "PushSecret"}
	argoAppTarget := resourceid.GroupKind{Group: "argoproj.io", Kind: "Application"}
	cnpgClusterTarget := resourceid.GroupKind{Group: cnpgsvc.Group, Kind: "Cluster"}
	cnpgScheduleTarget := resourceid.GroupKind{Group: cnpgsvc.Group, Kind: "ScheduledBackup"}
	cnpgPoolerTarget := resourceid.GroupKind{Group: cnpgsvc.Group, Kind: "Pooler"}
	veleroScheduleTarget := resourceid.GroupKind{Group: veleropkg.Group, Kind: "Schedule"}
	veleroBackupTarget := resourceid.GroupKind{Group: veleropkg.Group, Kind: "Backup"}
	kargoStageTarget := resourceid.GroupKind{Group: kargopkg.Group, Kind: kargopkg.KindStage}
	genericTarget := resourceid.GroupKind{Group: "k8s", Kind: "Resource"}
	helmTarget := resourceid.GroupKind{Group: "helm.radar.skyhook.io", Kind: "Release"}
	capiTarget := resourceid.GroupKind{Group: "cluster.x-k8s.io", Kind: "Cluster"}
	traceTarget := resourceid.GroupKind{Group: "network.radar.skyhook.io", Kind: "Trace"}
	appEvidenceTarget := resourceid.GroupKind{Group: "runtime.radar.skyhook.io", Kind: "ApplicationEvidence"}
	cloudInstallTarget := resourceid.GroupKind{Group: "cloud.radar.skyhook.io", Kind: "Install"}

	entries := []Entry{
		catalogEntry(FamilyRouting, svcTarget, "route-to-deployment"),

		// Deployment pause/resume (2).
		catalogEntry(FamilyDeploymentPause, deployTarget, "pause"),
		catalogEntry(FamilyDeploymentPause, deployTarget, "resume"),

		// CronJob operations (3).
		catalogEntry(FamilyCronJob, cronJobTarget, "trigger"),
		catalogEntry(FamilyCronJob, cronJobTarget, "suspend"),
		catalogEntry(FamilyCronJob, cronJobTarget, "resume"),

		catalogEntry(FamilyJob, jobTarget, "suspend"),
		catalogEntry(FamilyJob, jobTarget, "resume"),
		catalogEntry(FamilyJob, jobTarget, "rerun"),

		// Argo Workflows (2).
		catalogEntry(FamilyArgoWorkflows, workflowTarget, "stop"),
		catalogEntry(FamilyArgoWorkflows, workflowTemplateTarget, "submit"),

		// cert-manager Certificate renewal (1).
		catalogEntry(FamilyCertManager, certificateTarget, "renew"),

		// Kueue Workload activation (2).
		catalogEntry(FamilyKueue, kueueWorkloadTarget, "stop"),
		catalogEntry(FamilyKueue, kueueWorkloadTarget, "resume"),

		// Sveltos profile pause (4).
		catalogEntry(FamilySveltos, sveltosClusterProfileTarget, "pause"),
		catalogEntry(FamilySveltos, sveltosClusterProfileTarget, "resume"),
		catalogEntry(FamilySveltos, sveltosProfileTarget, "pause"),
		catalogEntry(FamilySveltos, sveltosProfileTarget, "resume"),

		// KEDA autoscaling pause (4).
		catalogEntry(FamilyKEDA, scaledObjectTarget, "pause"),
		catalogEntry(FamilyKEDA, scaledObjectTarget, "resume"),
		catalogEntry(FamilyKEDA, scaledJobTarget, "pause"),
		catalogEntry(FamilyKEDA, scaledJobTarget, "resume"),

		// External Secrets Operator sync requests (2).
		catalogEntry(FamilyExternalSecrets, externalSecretTarget, "sync"),
		catalogEntry(FamilyExternalSecrets, pushSecretTarget, "sync"),

		// Argo CD (7).
		catalogEntry(FamilyArgoCD, argoAppTarget, "sync"),
		catalogEntry(FamilyArgoCD, argoAppTarget, "validate-resource"),
		catalogEntry(FamilyArgoCD, argoAppTarget, "refresh"),
		catalogEntry(FamilyArgoCD, argoAppTarget, "rollback"),
		catalogEntry(FamilyArgoCD, argoAppTarget, "terminate"),
		catalogEntry(FamilyArgoCD, argoAppTarget, "suspend"),
		catalogEntry(FamilyArgoCD, argoAppTarget, "resume"),

		// CNPG restore-validation (1); {action} routes are derived below from internal/cnpg.
		catalogEntry(FamilyCNPG, cnpgClusterTarget, "restore-validation"),

		// Velero Schedule and Backup mutations (4); run artifacts are derived below from internal/velero.
		catalogEntry(FamilyVelero, veleroScheduleTarget, "backup"),
		catalogEntry(FamilyVelero, veleroScheduleTarget, "pause"),
		catalogEntry(FamilyVelero, veleroScheduleTarget, "resume"),
		catalogEntry(FamilyVelero, veleroBackupTarget, "delete"),

		// Kargo (1).
		catalogEntry(FamilyKargo, kargoStageTarget, "promote"),

		// Node operations (5).
		catalogEntry(FamilyNode, nodeTarget, "cordon"),
		catalogEntry(FamilyNode, nodeTarget, "uncordon"),
		catalogEntry(FamilyNode, nodeTarget, "drain"),
		catalogEntry(FamilyNode, nodeTarget, "debug"),
		catalogEntry(FamilyNode, nodeTarget, "debug-cleanup"),

		// Pod interactive, debug, file, env, and port-forward sessions (9) + Pod eviction (1).
		catalogEntry(FamilyPodSession, podTarget, "exec"),
		catalogEntry(FamilyPodSession, podTarget, "debug"),
		catalogEntry(FamilyPodSession, podTarget, "debug-stop"),
		catalogEntry(FamilyPodSession, podTarget, "upload-file"),
		catalogEntry(FamilyPodSession, podTarget, "edit-file"),
		catalogEntry(FamilyPodSession, podTarget, "save-file"),
		catalogEntry(FamilyPodSession, podTarget, "reveal-environment"),
		catalogEntry(FamilyPodSession, podTarget, "port-forward"),
		catalogEntry(FamilyPodSession, podTarget, "port-forward-stop"),
		catalogEntry(FamilyPodEvict, podTarget, "evict"),

		catalogEntry(FamilySecret, builtinTarget("Secret"), "reveal"),

		// Generic Kubernetes resource mutations (4).
		catalogEntry(FamilyGenericResource, genericTarget, "apply"),
		catalogEntry(FamilyGenericResource, genericTarget, "update"),
		catalogEntry(FamilyGenericResource, genericTarget, "patch"),
		catalogEntry(FamilyGenericResource, genericTarget, "delete"),

		// Native Helm release operations (6).
		catalogEntry(FamilyHelm, helmTarget, "install"),
		catalogEntry(FamilyHelm, helmTarget, "upgrade"),
		catalogEntry(FamilyHelm, helmTarget, "rollback"),
		catalogEntry(FamilyHelm, helmTarget, "uninstall"),
		catalogEntry(FamilyHelm, helmTarget, "apply-values"),
		catalogEntry(FamilyHelm, helmTarget, "set-source"),

		// Cluster API session connect (1).
		catalogEntry(FamilyCAPI, capiTarget, "connect"),

		// Operational probes, service curl, runtime evidence, self-upgrade, cloud install (5).
		catalogEntry(FamilyOperationalProbes, traceTarget, "probe-in-cluster"),
		catalogEntry(FamilyOperationalProbes, svcTarget, "curl"),
		catalogEntry(FamilyOperationalProbes, appEvidenceTarget, "collect"),
		catalogEntry(FamilyOperationalProbes, deployTarget, "self-upgrade"),
		catalogEntry(FamilyOperationalProbes, cloudInstallTarget, "start"),
	}

	// Workload eligibility comes from the same native operations the adapters call.
	for _, work := range []struct {
		family Family
		verb   string
		kinds  []string
	}{
		{FamilyRestart, "restart", k8score.RestartableWorkloadKinds()},
		{FamilyScale, "scale", k8score.ScalableWorkloadKinds()},
		{FamilyWorkloadRollback, "rollback", k8score.RollbackableWorkloadKinds()},
		{FamilyWorkloadImages, "set-images", k8score.WorkloadImageKinds()},
	} {
		for _, kind := range work.kinds {
			target := rolloutTarget
			if kind != "rollouts" {
				builtin, ok := resourceid.BuiltinForName(kind)
				if !ok {
					return fmt.Errorf("unsupported workload kind %q in action family %q", kind, work.family)
				}
				target = resourceid.GroupKind{Group: builtin.Group, Kind: builtin.Kind}
			}
			entries = append(entries, catalogEntry(work.family, target, work.verb))
		}
	}

	// Argo Rollouts progressive delivery (5), derived from pkg/rollouts.Operations().
	for _, op := range rollouts.Operations() {
		entries = append(entries, catalogEntry(FamilyRolloutDelivery, rolloutTarget, op.Verb))
	}

	// FluxCD actions (26), derived from pkg/gitops kind and sync-with-source eligibility tables.
	for _, fk := range gitops.FluxKinds() {
		target := resourceid.GroupKind{
			Group: fk.GVR.Group,
			Kind:  fk.Kind,
		}
		verbs := []string{"reconcile", "suspend", "resume"}
		if gitops.SupportsFluxSyncWithSource(fk.Kind) {
			verbs = append(verbs, "sync-with-source")
		}
		for _, verb := range verbs {
			entries = append(entries, catalogEntry(FamilyFluxCD, target, verb))
		}
	}

	// CNPG Cluster (15), ScheduledBackup (5), and Pooler (2) actions from the live CNPG executor.
	for _, verb := range cnpgsvc.ClusterActions() {
		entries = append(entries, catalogEntry(FamilyCNPG, cnpgClusterTarget, verb))
	}
	for _, verb := range cnpgsvc.ScheduleActions() {
		entries = append(entries, catalogEntry(FamilyCNPG, cnpgScheduleTarget, verb))
	}
	for _, verb := range cnpgsvc.PoolerActions() {
		entries = append(entries, catalogEntry(FamilyCNPG, cnpgPoolerTarget, verb))
	}

	// Velero run artifacts (8), derived from the Velero provider.
	for _, rk := range velerosvc.RunKinds() {
		target := resourceid.GroupKind{
			Group: veleropkg.Group,
			Kind:  rk.Kind,
		}
		for _, verb := range velerosvc.RunArtifactVerbs() {
			entries = append(entries, catalogEntry(FamilyVelero, target, verb))
		}
	}

	for _, e := range entries {
		if err := r.Register(e); err != nil {
			return fmt.Errorf("register catalog action %s: %w", e.ID, err)
		}
	}
	return nil
}
