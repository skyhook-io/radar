package issues

import (
	"strings"

	corev1 "k8s.io/api/core/v1"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/kagent"
)

// classifyInput is the minimal signal the classifier reads. It mirrors the
// fields an Issue already carries, so wiring is a field read (no new data).
type classifyInput struct {
	Source               Source
	APIGroup             string // the resource's API group (Issue.Group)
	Kind                 string
	Reason               string
	Message              string
	LastTerminatedReason string
	Severity             Severity
}

// Classify maps a detection signal to a user-facing issue category. Pure and
// deterministic — same inputs always yield the same category, so the
// category-in-issue-id contract stays stable (no oscillation). Grounded in the
// exact reason vocabulary emitted by the detector layer in internal/k8s and the
// CRD-condition source in internal/issues.
//
// Coverage is intentionally partial: signals without a clean mapping fall to
// unknown rather than being force-fit.
func Classify(in classifyInput) issuesapi.Category {
	switch in.Source {
	case SourceScheduling:
		switch in.Reason {
		case "Unschedulable":
			return issuesapi.CategoryUnschedulable
		case "QuotaExceeded", "LimitRangeViolation":
			return issuesapi.CategoryQuotaExceeded
		case "PodSecurityViolation":
			// Pod Security admission (built-in PSA) is NOT a webhook — don't
			// mislabel it as such.
			return issuesapi.CategoryPodSecurityViolation
		case "WebhookDenied", "WebhookUnavailable", "CreateTimeout":
			return issuesapi.CategoryAdmissionWebhookBlocking
		case "RBACForbidden":
			return issuesapi.CategoryRBACForbidden
		case "IPExhaustion", "SandboxCreationFailed", "PostBindStartupStall":
			// scheduled but stuck creating the sandbox — a startup-stage stall
			return issuesapi.CategoryContainerWaiting
		case "VolumeMultiAttach", "VolumeAttach", "VolumeMount":
			return issuesapi.CategoryVolumeMountFailed
		}
		return issuesapi.CategoryUnknown

	case SourceMissingRef:
		// Ingress backend refs are their own category; webhook backends map to
		// the control-plane "backend down"; everything else is a dangling
		// config/resource reference.
		switch in.Reason {
		case "Missing backend Service", "Missing backend Service port",
			"Missing ALB action annotation", "Invalid ALB action annotation",
			k8s.TraefikRouterMissingServiceReason, k8s.TraefikRouterMissingMiddlewareReason:
			return issuesapi.CategoryIngressBackendMissing
		case "Missing IngressClass":
			return issuesapi.CategoryIngressClassMissing
		case "Missing Gateway backend Service", "Missing Gateway backend Service port", "Missing Gateway ReferenceGrant":
			return issuesapi.CategoryGatewayRouteInvalid
		case k8s.MissingWebhookBackendReason:
			return issuesapi.CategoryWebhookBackendDown
		case "Missing StorageClass":
			// the dangling ref is a StorageClass, but the user-facing effect is
			// a PVC that can't provision — surface it under storage.
			return issuesapi.CategoryPVCPending
		}
		// Missing PVC/ConfigMap/Secret/ServiceAccount/imagePullSecret (Pod),
		// Missing scaleTargetRef (HPA), Missing headless Service (StatefulSet),
		// Missing TLS Secret (Ingress), Missing roleRef target (RoleBinding).
		return issuesapi.CategoryMissingConfigRef

	case SourceCondition:
		switch in.Reason {
		case ReasonVeleroServerNotRunning:
			// Filed on the server's Deployment, but what stops is backups.
			return issuesapi.CategoryBackupStalled
		case ReasonCertificateRenewalFailed:
			return issuesapi.CategoryCertificateRenewalFailed
		case ReasonKarpenterNodePoolNotReady,
			ReasonKarpenterNodeClassNotReady,
			ReasonKarpenterNodeClassNotFound,
			ReasonKarpenterNodeClassKindNotInstalled,
			ReasonKarpenterNodeClaimProvisioningFailed:
			return issuesapi.CategoryNodeProvisioningFail
		}
		switch in.Reason {
		case ReasonKueueResourceUnavailable,
			ReasonKueueNamespaceNotEligible,
			ReasonKueueLocalQueueMissing,
			ReasonKueueClusterQueueMissing,
			ReasonKueueClusterQueueInactive,
			ReasonKueueInvalidWorkload,
			ReasonKueueAdmissionCheckRejected,
			ReasonKueueDeactivatedByKueue:
			return issuesapi.CategoryQueueAdmissionBlocked
		case ReasonKueueRequeuingLimitExceeded, ReasonKueueMaximumExecutionTimeExceeded:
			return issuesapi.CategoryBatchRunStopped
		}
		// Generic CRD .status.conditions[]=False fallback. Discriminate the
		// well-known controller families by API group.
		g := strings.ToLower(in.APIGroup)
		switch {
		case g == kagent.Group:
			return issuesapi.CategoryAgentConfiguration
		case strings.Contains(g, "cert-manager.io"):
			// Only a Certificate is "certificate not ready". Issuer/ClusterIssuer/
			// Order/Challenge are different objects — a not-ready Issuer is a
			// control-plane condition, not a certificate problem.
			if in.Kind == "Certificate" {
				return issuesapi.CategoryCertificateNotReady
			}
			return issuesapi.CategoryOperatorConditionFail
		case strings.Contains(g, "argoproj.io"):
			switch in.Kind {
			case "Application":
				return classifyGitOpsReason(in.Reason, issuesapi.CategoryGitOpsSyncFailed)
			case "Rollout":
				// Progressive-delivery workload, not a sync operation.
				return issuesapi.CategoryRolloutStalled
			}
			// AppProject/ApplicationSet/etc. are control-plane CRDs, not a sync.
			return issuesapi.CategoryOperatorConditionFail
		case g == "gateway.networking.k8s.io":
			switch in.Kind {
			case "GatewayClass", "Gateway":
				return issuesapi.CategoryGatewayNotReady
			case "HTTPRoute", "GRPCRoute", "TCPRoute", "TLSRoute", "UDPRoute":
				return issuesapi.CategoryGatewayRouteInvalid
			}
			return issuesapi.CategoryOperatorConditionFail
		case g == "longhorn.io":
			switch in.Reason {
			case ReasonLonghornVolumeFaulted:
				return issuesapi.CategoryVolumeFaulted
			case ReasonLonghornVolumeDegraded:
				return issuesapi.CategoryVolumeDegraded
			}
			return issuesapi.CategoryOperatorConditionFail
		case g == "apiregistration.k8s.io" && in.Kind == "APIService":
			return issuesapi.CategoryAPIServiceUnavailable
		case g == "velero.io":
			// The location/repository kinds are the backup *target* being
			// unreachable, which is a different fix from a run that failed.
			switch in.Kind {
			case "BackupStorageLocation", "VolumeSnapshotLocation", "BackupRepository":
				return issuesapi.CategoryBackupTargetUnavailable
			}
			// A stalled run has not failed — it has no verdict at all, which is
			// why it needs its own category rather than the failure one. Filed
			// under backup_failed it renders as "Backup failed" above a message
			// saying the run is still in progress, and points at the wrong fix:
			// you look at the controller, not at an error the run never produced.
			switch in.Reason {
			case ReasonVeleroRunStalled, ReasonVeleroScheduleLate, ReasonVeleroScheduleHeld, ReasonVeleroScheduleNotValidated:
				return issuesapi.CategoryBackupStalled
			}
			return issuesapi.CategoryBackupFailed
		case g == "postgresql.cnpg.io":
			// Only the durability signals are backups. A cluster that is
			// unrecoverable, failing over or degraded is a control-plane
			// problem, and filing it under backups would make the backup
			// filter answer a different question than it claims to.
			//
			// Archiving failure stays here rather than under
			// backup_target_unavailable: ContinuousArchiving proves the last
			// archive attempt failed, not that the destination is unreachable,
			// and the two have different fixes.
			switch in.Kind {
			case "Backup", "ScheduledBackup":
				// Anything wrong with a backup object is backup-shaped
				// whatever reason a future CNPG minor gives it.
				return issuesapi.CategoryBackupFailed
			}
			switch in.Reason {
			case "CNPGWALArchivingFailing", "CNPGLastBackupFailed", "CNPGBackupFailed", ReasonCNPGScheduledRunNoBackup:
				return issuesapi.CategoryBackupFailed
			case ReasonCNPGCertificateExpiring, ReasonCNPGCertificateExpired:
				return issuesapi.CategoryCertificateNotReady
			}
			// A declared object that never reached PostgreSQL is a
			// reconciliation failure, not a backup one — the operator tried and
			// the database says no.
			return issuesapi.CategoryOperatorConditionFail
		case g == "external-secrets.io":
			return issuesapi.CategorySecretSyncFailed
		case g == "bitnami.com":
			// Only a SealedSecret whose Synced condition is False failed to
			// PRODUCE its Secret (e.g. "no key could decrypt") — that is the
			// secret-production failure the producer root-cause link keys on, the
			// same bucket as External Secrets. Any other condition type (Ready,
			// Available, …) or other bitnami.com kind is generic: don't mislabel
			// it "secret sync failed" or make it a secret-producer root.
			if in.Kind == "SealedSecret" && conditionTypeFromReason(in.Reason) == "Synced" {
				return issuesapi.CategorySecretSyncFailed
			}
			return issuesapi.CategoryOperatorConditionFail
		case g == "keda.sh":
			return issuesapi.CategoryHPALimitedOrFailed
		case strings.Contains(g, "karpenter"):
			return issuesapi.CategoryNodeProvisioningFail
		case strings.Contains(g, "crossplane.io"):
			return issuesapi.CategoryCrossplaneReconcile
		case g == "source.toolkit.fluxcd.io" || g == "source.extensions.fluxcd.io" || g == "image.toolkit.fluxcd.io" || g == "notification.toolkit.fluxcd.io":
			// Source objects (GitRepository/OCIRepository/HelmRepository/…) fail
			// at the fetch/render stage, so render_failed is the right default.
			// Reasons here arrive as condTypeReason display strings ("Ready:
			// GitOperationFailed"), which deliberately don't match the bare-token
			// cases in classifyGitOpsReason — and shouldn't: sources have no
			// apply/install/upgrade phase, so falling through to render_failed is
			// correct. Don't "fix" this by stripping the prefix; that would
			// mislabel a source's fetch failure as an operation failure.
			return classifyGitOpsReason(in.Reason, issuesapi.CategoryGitOpsRenderFailed)
		default:
			return issuesapi.CategoryOperatorConditionFail
		}

	case SourceProblem:
		return classifyProblem(in)
	}
	return issuesapi.CategoryUnknown
}

// conditionTypeFromReason extracts the condition type from a condTypeReason-encoded
// string: "Synced: UnsealError" or "Ready=False" → "Synced" / "Ready".
func conditionTypeFromReason(reason string) string {
	if i := strings.IndexAny(reason, ":="); i >= 0 {
		return strings.TrimSpace(reason[:i])
	}
	return strings.TrimSpace(reason)
}

// classifyProblem handles the broad source=problem channel (radar's per-kind
// detection). Split out to keep Classify readable.
func classifyProblem(in classifyInput) issuesapi.Category {
	if cat, ok := classifySveltosReason(in.Reason, in.Severity); ok {
		return cat
	}
	if in.Reason == "Terminating stuck" || in.Reason == "Namespace terminating stuck" {
		return issuesapi.CategoryTerminationStuck
	}
	// GitOps controller-staleness reasons are emitted on the controller workload
	// subject (StatefulSet/Deployment/Pod) as well as per-Application, so they
	// must be classified by reason before the kind switch below routes a
	// StatefulSet subject into workload_degraded.
	switch in.Reason {
	case "GitOpsControllerStalled", "GitOpsComparisonsStale", "ComparisonStale":
		return issuesapi.CategoryGitOpsStale
	}
	switch in.Reason {
	case "DuplicateEnvVar", "StaleSecretEnv":
		return issuesapi.CategoryInvalidConfiguration
	case k8s.NetworkPolicyDenyAllIngressReason:
		return issuesapi.CategoryNetworkPolicyDenied
	case k8s.TLSCertificateExpiredReason, k8s.TLSCertificateNotYetValidReason, k8s.TLSCertificateExpiringReason:
		return issuesapi.CategoryCertificateNotReady
	case "Missing referenced Service":
		return issuesapi.CategoryMissingConfigRef
	case "Service port mismatch":
		return issuesapi.CategoryMissingConfigRef
	}
	if isForbiddenMessage(in.Message) && forbiddenMessageOverridesReason(in.Kind, in.Reason) {
		return issuesapi.CategoryRBACForbidden
	}
	switch in.Kind {
	case "Pod":
		if in.Reason == "OOMKilled" {
			return issuesapi.CategoryOOMKilled
		}
		if in.Reason == health.PodEvictedReason {
			return issuesapi.CategoryPodEvicted
		}
		if in.Reason == k8s.PodDeviceUnhealthyReason {
			return issuesapi.CategoryDeviceUnhealthy
		}
		if in.Reason == k8s.PodResizeInfeasibleReason || in.Reason == k8s.PodResizeErrorReason {
			return issuesapi.CategoryPodResizeFailed
		}
		switch in.Reason {
		case "ImagePullBackOff", "ErrImagePull", "InvalidImageName", "ImageInspectError":
			return issuesapi.CategoryImagePullFailed
		case "CrashLoopBackOff":
			if in.LastTerminatedReason == "OOMKilled" {
				return issuesapi.CategoryOOMKilled
			}
			return issuesapi.CategoryCrashLoop
		case "HighRestartCount":
			return issuesapi.CategoryHighRestart
		case "LivenessProbeFailed", "LivenessProbeInvalid":
			return issuesapi.CategoryLivenessProbeFail
		case "ReadinessProbeFailed", "ReadinessProbeInvalid", "ReadinessGatesNotReady":
			return issuesapi.CategoryReadinessFailed
		case "InitContainerStalled":
			return issuesapi.CategoryInitContainerFailed
		case "CreateContainerConfigError", "CreateContainerError", "RunContainerError", "Pending", "ContainerCreating":
			return issuesapi.CategoryContainerWaiting
		case "Error", "Failed":
			if in.LastTerminatedReason == "OOMKilled" {
				return issuesapi.CategoryOOMKilled
			}
			// a terminated/failed pod that isn't image-pull/OOM/scheduling —
			// closest runtime bucket is a crash.
			return issuesapi.CategoryCrashLoop
		}
		if in.LastTerminatedReason == "OOMKilled" {
			return issuesapi.CategoryOOMKilled
		}
		return issuesapi.CategoryUnknown

	case "Service", "Ingress":
		if in.Reason == "LoadBalancer pending" {
			return issuesapi.CategoryLoadBalancerPending
		}
		if in.Kind == "Ingress" {
			return issuesapi.CategoryUnknown
		}
		if in.Reason == k8s.ServiceMixedBackendsReason {
			return issuesapi.CategoryServiceMixedBackends
		}
		// "Selector matches no pods" / "0/N selected pods ready" /
		// "Unresolved named targetPort" all mean: no healthy endpoints.
		return issuesapi.CategoryServiceNoEndpoints

	case "Deployment", "StatefulSet", "DaemonSet":
		if in.Reason == "Rollout stuck" || in.Reason == "ReplicaFailure" {
			return issuesapi.CategoryRolloutStalled
		}
		// A multi-replica Deployment mounting a single-node volume. Only the
		// ReadWriteOncePod form reaches issues; ReadWriteOnce is info posture.
		if in.Reason == k8s.SharedRWOPVolumeReason || in.Reason == k8s.SharedRWOVolumeReason {
			return issuesapi.CategoryVolumeAccessModeConflict
		}
		// "{avail}/{desired} available" / "{ready}/{desired} ready" /
		// "{n} unavailable" — workload under its desired healthy count. The
		// pod-level root (crashloop/image/etc.) groups under this once owner
		// grouping lands.
		return issuesapi.CategoryWorkloadDegraded

	case "HorizontalPodAutoscaler":
		return issuesapi.CategoryHPALimitedOrFailed

	case "Node":
		switch in.Reason {
		case k8s.NodeCertificateIssueReason:
			return issuesapi.CategoryCertificateNotReady
		case "NotReady", "MemoryPressure", "DiskPressure", "PIDPressure", "NetworkUnavailable":
			return issuesapi.CategoryNodeNotReady
		}
		if in.Reason == "Removal delayed" {
			return issuesapi.CategoryTerminationStuck
		}
		if _, ok := health.KnownNodeFaultCondition(corev1.NodeConditionType(in.Reason)); ok {
			return issuesapi.CategoryNodeFault
		}
		return issuesapi.CategoryUnknown

	case "PersistentVolumeClaim":
		switch in.Reason {
		case "Pending":
			return issuesapi.CategoryPVCPending
		case "Lost":
			// bound volume gone — a storage failure, not unknown.
			return issuesapi.CategoryPVCLost
		case "ControllerResizeError", "NodeResizeError", "ModifyVolumeError":
			return issuesapi.CategoryPVCResizeFailed
		}
		return issuesapi.CategoryUnknown

	case "PersistentVolume":
		if in.Reason == "Failed" {
			return issuesapi.CategoryPVFailed
		}
		return issuesapi.CategoryUnknown

	case "PodDisruptionBudget":
		if in.Reason == "Voluntary evictions blocked" {
			return issuesapi.CategoryPDBBlocksEvictions
		}
		return issuesapi.CategoryUnknown

	case "Job":
		if in.Reason == "SchedulingBlocked" {
			return issuesapi.CategoryUnschedulable
		}
		// DetectProblems emits terminal Job failures (JobFailed condition, e.g.
		// BackoffLimitExceeded / DeadlineExceeded / PodFailurePolicy, or the
		// "Failed" fallback) into the batch workload-failure category. (A deleting
		// Job is classified as terminating earlier, before this switch.)
		return issuesapi.CategoryJobFailed

	case "CronJob":
		if isBatchFailureProblem(in.Kind, in.Reason) {
			return issuesapi.CategoryCronJobFailed
		}
		return issuesapi.CategoryUnknown

	case "Workflow", "CronWorkflow":
		if strings.Contains(strings.ToLower(in.APIGroup), "argoproj.io") && isForbiddenMessage(in.Message) {
			return issuesapi.CategoryRBACForbidden
		}
		return issuesapi.CategoryUnknown

	case "Application":
		// ArgoCD Application health/sync failure from DetectGitOpsProblems.
		// Gate on group so a same-named CRD from another controller can't be
		// force-fit into the GitOps bucket.
		if strings.Contains(strings.ToLower(in.APIGroup), "argoproj.io") {
			return classifyGitOpsReason(in.Reason, issuesapi.CategoryGitOpsSyncFailed)
		}
		return issuesapi.CategoryUnknown

	case "Kustomization", "HelmRelease":
		// Flux reconciler failure from DetectGitOpsProblems.
		g := strings.ToLower(in.APIGroup)
		if g == "kustomize.toolkit.fluxcd.io" || g == "helm.toolkit.fluxcd.io" {
			return classifyGitOpsReason(in.Reason, issuesapi.CategoryGitOpsSyncFailed)
		}
		if in.Kind == "HelmRelease" && g == NativeHelmGroup {
			return issuesapi.CategoryHelmReleaseFailed
		}
		return issuesapi.CategoryUnknown

	case "Cluster", "KubeadmControlPlane":
		// Cluster API control plane (cluster.x-k8s.io / controlplane.
		// cluster.x-k8s.io). Gate on the group so a same-named CRD from
		// another controller can't be force-fit.
		if strings.Contains(strings.ToLower(in.APIGroup), "cluster.x-k8s.io") {
			return issuesapi.CategoryControlPlaneNotReady
		}
		return issuesapi.CategoryUnknown

	case "Machine", "MachineDeployment", "MachineHealthCheck":
		// Cluster API machine layer — node-backing infra, distinct from the
		// control plane it forms.
		if strings.Contains(strings.ToLower(in.APIGroup), "cluster.x-k8s.io") {
			return issuesapi.CategoryMachineNotReady
		}
		return issuesapi.CategoryUnknown
	}

	return issuesapi.CategoryUnknown
}

func classifySveltosReason(reason string, severity Severity) (issuesapi.Category, bool) {
	switch reason {
	case "SveltosFeatureFailed", "SveltosSummaryFailure", "SveltosReleaseFailed", "SveltosProfileFailedTarget":
		return issuesapi.CategoryGitOpsOperationFailed, true
	case "SveltosDriftDetected":
		return issuesapi.CategoryGitOpsOutOfSync, true
	case "SveltosResourceConflict", "SveltosHelmConflict":
		// A dry run only predicts the conflict; nothing failed to deliver.
		if severity == SeverityCritical {
			return issuesapi.CategoryGitOpsOperationFailed, true
		}
		return issuesapi.CategoryGitOpsResourceWarning, true
	case "SveltosConnectionDown", "SveltosClusterFailure", "SveltosClusterNotReady":
		return issuesapi.CategoryOperatorConditionFail, true
	default:
		return "", false
	}
}

func isForbiddenMessage(message string) bool {
	m := strings.ToLower(message)
	return strings.Contains(m, " is forbidden: user ") && strings.Contains(m, " cannot ")
}

// forbiddenMessageOverridesReason reports whether a forbidden error quoted in a
// message names the problem better than the detector's reason. A batch failure
// or an unhealthy device (whose message carries the DRA driver's text) keeps
// its own reason.
func forbiddenMessageOverridesReason(kind, reason string) bool {
	return !isBatchFailureProblem(kind, reason) && reason != k8s.PodDeviceUnhealthyReason
}

func isBatchFailureProblem(kind, reason string) bool {
	if kind == "Job" {
		return true
	}
	return kind == "CronJob" && (reason == "stale" || reason == "never-scheduled" || reason == "repeated-without-success" || k8s.IsCronJobScheduleFailureReason(reason))
}

// classifyGitOpsReason maps a GitOps detector/condition reason to a specific
// GitOps failure category. Shared by the Argo + Flux arms of both Classify
// (conditions) and classifyProblem (DetectGitOpsProblems) so the two paths
// can't drift. The reason vocabulary spans Argo health/sync/spec/operation
// states and Flux source-vs-apply reasons (the case labels below are the
// authoritative list). Unrecognized reasons return the caller's fallback so a
// novel controller reason still lands in a GitOps bucket rather than "unknown".
func classifyGitOpsReason(reason string, fallback issuesapi.Category) issuesapi.Category {
	switch reason {
	case "HealthDegraded", "HealthMissing", "HealthCheckFailed":
		return issuesapi.CategoryGitOpsHealthDegraded
	case "ComparisonError":
		return issuesapi.CategoryGitOpsRenderFailed
	case "InvalidSpecError":
		return issuesapi.CategoryGitOpsSpecInvalid
	case "OperationFailed", "SyncError", "StuckDriftLoop", "RollbackRevisionMismatch":
		return issuesapi.CategoryGitOpsOperationFailed
	case "AutoSyncBlockedEmpty":
		return issuesapi.CategoryGitOpsSyncFailed
	case "SharedResourceWarning", "RepeatedResourceWarning", "OrphanedResourceWarning":
		return issuesapi.CategoryGitOpsResourceWarning
	case "OutOfSync", "OutOfSyncManual":
		return issuesapi.CategoryGitOpsOutOfSync
	case "GitOpsControllerStalled", "GitOpsComparisonsStale", "ComparisonStale":
		return issuesapi.CategoryGitOpsStale
	// Flux: couldn't fetch/build the source or render manifests.
	case "BuildFailed", "ArtifactFailed", "ArtifactFetchFailed", "SourceNotReady", "GitOperationFailed", "ChartNotReady", "ChartPullFailed", "ChartPullError":
		return issuesapi.CategoryGitOpsRenderFailed
	// Flux: source rendered but applying/installing failed.
	case "InstallFailed", "UpgradeFailed", "TestFailed", "ReconciliationFailed":
		return issuesapi.CategoryGitOpsOperationFailed
	default:
		return fallback
	}
}
