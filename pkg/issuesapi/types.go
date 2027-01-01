// Package issuesapi defines the stable JSON contract for Radar's /api/issues
// response. It is intentionally data-only so Radar Cloud can share the wire
// shape without importing Radar's internal issue detection implementation.
package issuesapi

import (
	"encoding/json"
	"time"

	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/resourceapi"
)

type Severity string

const (
	SeverityCritical Severity = "critical"
	SeverityWarning  Severity = "warning"
)

type Source string

const (
	SourceProblem    Source = "problem"
	SourceMissingRef Source = "missing_ref"
	SourceScheduling Source = "scheduling"
	SourceCondition  Source = "condition"
)

var Sources = []Source{
	SourceProblem,
	SourceMissingRef,
	SourceScheduling,
	SourceCondition,
}

type Category string

const (
	CategoryUnknown Category = "unknown"

	CategoryUnschedulable            Category = "unschedulable"
	CategoryQuotaExceeded            Category = "quota_exceeded"
	CategoryAdmissionWebhookBlocking Category = "admission_webhook_blocking"
	// CategoryQueueAdmissionBlocked is a batch run a queueing controller
	// (Kueue) will not admit as configured, or a queue that admits nothing.
	CategoryQueueAdmissionBlocked Category = "queue_admission_blocked"

	CategoryImagePullFailed     Category = "image_pull_failed"
	CategoryContainerWaiting    Category = "container_waiting"
	CategoryInitContainerFailed Category = "init_container_failed"

	CategoryCrashLoop         Category = "crashloop"
	CategoryOOMKilled         Category = "oom_killed"
	CategoryLivenessProbeFail Category = "liveness_probe_failed"
	CategoryReadinessFailed   Category = "readiness_failed"
	CategoryWorkloadDegraded  Category = "workload_degraded"
	CategoryHighRestart       Category = "high_restart"
	CategoryPodEvicted        Category = "pod_evicted"
	CategoryDeviceUnhealthy   Category = "device_unhealthy"
	CategoryJobFailed         Category = "job_failed"
	CategoryCronJobFailed     Category = "cronjob_failed"
	// CategoryBatchRunStopped is a batch run its queueing controller stopped
	// trying: too many requeues, or past its maximum execution time. It does
	// not establish that the run's Pods ever ran.
	CategoryBatchRunStopped Category = "batch_run_stopped"

	CategoryMissingConfigRef     Category = "missing_config_ref"
	CategoryInvalidConfiguration Category = "invalid_configuration"
	CategoryPDBBlocksEvictions   Category = "pdb_blocks_evictions"
	CategorySecretSyncFailed     Category = "secret_sync_failed"
	CategorySecretRefreshOverdue Category = "secret_refresh_overdue"
	// CategoryAgentConfiguration is an AI agent runtime object (kagent's
	// api.kagent.dev kinds) whose configuration, or a model, MCP server or
	// egress policy it uses, its controller reports a problem with.
	CategoryAgentConfiguration       Category = "agent_configuration"
	CategoryServiceNoEndpoints       Category = "service_no_endpoints"
	CategoryServiceMixedBackends     Category = "service_mixed_backends"
	CategoryIngressBackendMissing    Category = "ingress_backend_missing"
	CategoryIngressClassMissing      Category = "ingress_class_missing"
	CategoryLoadBalancerPending      Category = "load_balancer_pending"
	CategoryGatewayNotReady          Category = "gateway_not_ready"
	CategoryGatewayRouteInvalid      Category = "gateway_route_invalid"
	CategoryDNSFailure               Category = "dns_failure"
	CategoryNetworkPolicyDenied      Category = "network_policy_denied"
	CategoryPVCPending               Category = "pvc_pending"
	CategoryPVCLost                  Category = "pvc_lost"
	CategoryPVFailed                 Category = "pv_failed"
	CategoryPVCResizeFailed          Category = "pvc_resize_failed"
	CategoryVolumeMountFailed        Category = "volume_mount_failed"
	CategoryVolumeAccessModeConflict Category = "volume_access_mode_conflict"
	CategoryVolumeFaulted            Category = "volume_faulted"
	CategoryVolumeDegraded           Category = "volume_degraded"
	CategoryBackupFailed             Category = "backup_failed"
	CategoryBackupTargetUnavailable  Category = "backup_target_unavailable"
	CategoryBackupStalled            Category = "backup_stalled"
	CategoryRolloutStalled           Category = "rollout_stalled"
	CategoryHPALimitedOrFailed       Category = "hpa_limited_or_failed"
	CategoryPodResizeFailed          Category = "pod_resize_failed"
	CategoryRBACForbidden            Category = "rbac_forbidden"
	CategoryCertificateNotReady      Category = "certificate_not_ready"
	CategoryCertificateRenewalFailed Category = "certificate_renewal_failed"
	CategoryPodSecurityViolation     Category = "pod_security_violation"
	CategoryTerminationStuck         Category = "termination_stuck"
	CategoryNodeNotReady             Category = "node_not_ready"
	CategoryNodeFault                Category = "node_fault"
	CategoryAPIServiceUnavailable    Category = "apiservice_unavailable"
	CategoryNodeProvisioningFail     Category = "node_provisioning_failed"
	CategoryCrossplaneReconcile      Category = "crossplane_reconcile_failed"
	CategoryOperatorConditionFail    Category = "operator_condition_failed"
	CategoryGitOpsResourceWarning    Category = "gitops_resource_warning"
	CategoryGitOpsSyncFailed         Category = "gitops_sync_failed"
	// Specific GitOps failure modes — split out from the gitops_sync_failed
	// catch-all so the Issues page + MCP can distinguish "couldn't render from
	// Git" from "applied but a resource failed" from "drifted". gitops_sync_failed
	// remains the fallback for reasons none of these match.
	CategoryGitOpsRenderFailed    Category = "gitops_render_failed"    // ComparisonError / Flux build/artifact/source fetch
	CategoryGitOpsSpecInvalid     Category = "gitops_spec_invalid"     // InvalidSpecError (bad destination/source/project)
	CategoryGitOpsOperationFailed Category = "gitops_operation_failed" // sync apply failed (operationState / Flux install/upgrade)
	CategoryGitOpsOutOfSync       Category = "gitops_out_of_sync"      // live state drifted from desired
	CategoryGitOpsHealthDegraded  Category = "gitops_health_degraded"  // managed resources unhealthy/missing
	CategoryGitOpsStale           Category = "gitops_stale"            // sync/drift verdict frozen (controller down or re-compare backlog)
	CategoryHelmReleaseFailed     Category = "helm_release_failed"
	CategoryWebhookBackendDown    Category = "webhook_backend_down"
	CategoryControlPlaneNotReady  Category = "control_plane_not_ready"
	CategoryMachineNotReady       Category = "machine_not_ready"
)

type CategoryGroup string

const (
	GroupUnknown       CategoryGroup = "unknown"
	GroupScheduling    CategoryGroup = "scheduling"
	GroupStartup       CategoryGroup = "startup"
	GroupRuntime       CategoryGroup = "runtime"
	GroupConfiguration CategoryGroup = "configuration"
	GroupNetworking    CategoryGroup = "networking"
	GroupStorage       CategoryGroup = "storage"
	GroupScaling       CategoryGroup = "scaling"
	GroupSecurity      CategoryGroup = "security"
	GroupControlPlane  CategoryGroup = "control_plane"
)

var categoryGroup = map[Category]CategoryGroup{
	CategoryUnschedulable:            GroupScheduling,
	CategoryQuotaExceeded:            GroupScheduling,
	CategoryAdmissionWebhookBlocking: GroupScheduling,
	CategoryQueueAdmissionBlocked:    GroupScheduling,
	CategoryImagePullFailed:          GroupStartup,
	CategoryContainerWaiting:         GroupStartup,
	CategoryInitContainerFailed:      GroupStartup,
	CategoryCrashLoop:                GroupRuntime,
	CategoryOOMKilled:                GroupRuntime,
	CategoryLivenessProbeFail:        GroupRuntime,
	CategoryReadinessFailed:          GroupRuntime,
	CategoryWorkloadDegraded:         GroupRuntime,
	CategoryHighRestart:              GroupRuntime,
	CategoryPodEvicted:               GroupRuntime,
	CategoryDeviceUnhealthy:          GroupRuntime,
	CategoryJobFailed:                GroupRuntime,
	CategoryCronJobFailed:            GroupRuntime,
	CategoryBatchRunStopped:          GroupRuntime,
	CategoryMissingConfigRef:         GroupConfiguration,
	CategoryInvalidConfiguration:     GroupConfiguration,
	CategoryPDBBlocksEvictions:       GroupConfiguration,
	CategorySecretSyncFailed:         GroupConfiguration,
	CategorySecretRefreshOverdue:     GroupConfiguration,
	CategoryAgentConfiguration:       GroupConfiguration,
	CategoryServiceNoEndpoints:       GroupNetworking,
	CategoryServiceMixedBackends:     GroupNetworking,
	CategoryIngressBackendMissing:    GroupNetworking,
	CategoryIngressClassMissing:      GroupNetworking,
	CategoryLoadBalancerPending:      GroupNetworking,
	CategoryGatewayNotReady:          GroupNetworking,
	CategoryGatewayRouteInvalid:      GroupNetworking,
	CategoryDNSFailure:               GroupNetworking,
	CategoryNetworkPolicyDenied:      GroupNetworking,
	CategoryPVCPending:               GroupStorage,
	CategoryPVCLost:                  GroupStorage,
	CategoryPVFailed:                 GroupStorage,
	CategoryPVCResizeFailed:          GroupStorage,
	CategoryVolumeMountFailed:        GroupStorage,
	CategoryVolumeAccessModeConflict: GroupStorage,
	CategoryVolumeFaulted:            GroupStorage,
	CategoryVolumeDegraded:           GroupStorage,
	CategoryBackupFailed:             GroupStorage,
	CategoryBackupTargetUnavailable:  GroupStorage,
	CategoryBackupStalled:            GroupStorage,
	CategoryRolloutStalled:           GroupScaling,
	CategoryHPALimitedOrFailed:       GroupScaling,
	CategoryPodResizeFailed:          GroupScaling,
	CategoryRBACForbidden:            GroupSecurity,
	CategoryCertificateNotReady:      GroupSecurity,
	CategoryCertificateRenewalFailed: GroupSecurity,
	CategoryPodSecurityViolation:     GroupSecurity,
	CategoryTerminationStuck:         GroupControlPlane,
	CategoryNodeNotReady:             GroupControlPlane,
	CategoryNodeFault:                GroupControlPlane,
	CategoryAPIServiceUnavailable:    GroupControlPlane,
	CategoryNodeProvisioningFail:     GroupControlPlane,
	CategoryCrossplaneReconcile:      GroupControlPlane,
	CategoryOperatorConditionFail:    GroupControlPlane,
	CategoryGitOpsSyncFailed:         GroupControlPlane,
	CategoryGitOpsResourceWarning:    GroupControlPlane,
	CategoryGitOpsRenderFailed:       GroupControlPlane,
	CategoryGitOpsSpecInvalid:        GroupControlPlane,
	CategoryGitOpsOperationFailed:    GroupControlPlane,
	CategoryGitOpsOutOfSync:          GroupControlPlane,
	CategoryGitOpsHealthDegraded:     GroupControlPlane,
	CategoryGitOpsStale:              GroupControlPlane,
	CategoryHelmReleaseFailed:        GroupControlPlane,
	CategoryWebhookBackendDown:       GroupControlPlane,
	CategoryControlPlaneNotReady:     GroupControlPlane,
	CategoryMachineNotReady:          GroupControlPlane,
}

func GroupOf(c Category) CategoryGroup {
	if g, ok := categoryGroup[c]; ok {
		return g
	}
	return GroupUnknown
}

// MessageSourceRadar marks an issue Message that Radar wrote.
const MessageSourceRadar = "radar"

type Scope string

const (
	ScopeUnknown  Scope = "unknown"
	ScopeWorkload Scope = "workload"
	ScopeService  Scope = "service"
	ScopeIngress  Scope = "ingress"
	ScopePVC      Scope = "pvc"
	ScopeNode     Scope = "node"
)

type Ref struct {
	Group     string `json:"group,omitempty"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
}

type Affected struct {
	Pods      int `json:"pods,omitempty"`
	Workloads int `json:"workloads,omitempty"`
	Services  int `json:"services,omitempty"`
	PVCs      int `json:"pvcs,omitempty"`
	Nodes     int `json:"nodes,omitempty"`
}

type DiagnosticRole string

const (
	DiagnosticRoleCandidate DiagnosticRole = "candidate"
	DiagnosticRoleRollup    DiagnosticRole = "rollup"
	DiagnosticRoleAffected  DiagnosticRole = "affected"
	DiagnosticRoleContext   DiagnosticRole = "context"
)

type DiagnosticContext struct {
	Role  DiagnosticRole   `json:"role,omitempty"`
	Facts []DiagnosticFact `json:"facts,omitempty"`
}

type DiagnosticFact struct {
	Type    string `json:"type"`
	Message string `json:"message,omitempty"`
	// Confidence rates how certain a cross-subject causal link is, so the UI can
	// present a high-certainty structural edge differently from a heuristic one.
	// Empty for non-causal facts (rollup, restart evidence).
	Confidence    Confidence `json:"confidence,omitempty"`
	Refs          []Ref      `json:"refs,omitempty"`
	RelatedIssues []IssueRef `json:"related_issues,omitempty"`
}

// ReviewedAction names a catalog action, the exact target its preview takes,
// and the evidence codes that justify it. A code is "<source>:<detail>", e.g.
// "node_condition:GpuMemWatch=True" for a node condition in its fault status.
type ReviewedAction struct {
	ActionID resourceactions.ActionID  `json:"action_id"`
	Target   resourceactions.TargetRef `json:"target"`
	Evidence []string                  `json:"evidence"`
}

// Confidence tiers a causal link by how deterministic the edge is:
//   - high: a declared structural edge (selector, ownerRef, claimName) — the link
//     is a fact, not an inference.
//   - medium: a direct field match whose causation needs a guard (pod.spec.nodeName
//     locates a pod on a failing node, but co-located ≠ caused-by).
//   - low: a heuristic/message-pattern match.
type Confidence string

const (
	ConfidenceHigh   Confidence = "high"
	ConfidenceMedium Confidence = "medium"
	ConfidenceLow    Confidence = "low"
)

// IncidentParent links a SYMPTOM issue to the ROOT issue that explains it — the
// reverse of DiagnosticContext's root→symptom facts. Set only for causal links
// whose related issues are genuinely DOWNSTREAM of the root (a broken PVC, a
// pressured node, an unavailable metrics API, a not-ready Secret producer);
// never for selected_backend (where the related pods
// are the cause, not the symptom). Carries the link's Confidence so the UI can
// hedge a medium pointer ("related / verify") vs. a high one ("caused by"); it
// deliberately carries NO "hide this row" flag — demotion is presentation policy,
// not part of this contract. Assigned only when unambiguous: a single best root
// by confidence tier; distinct roots at the same tier leave it unset.
type IncidentParent struct {
	ID         string     `json:"id"`  // parent grouped-issue ID (within-cluster)
	Ref        Ref        `json:"ref"` // parent subject, for display + deep-link
	Category   Category   `json:"category,omitempty"`
	Confidence Confidence `json:"confidence,omitempty"`
	FactType   string     `json:"fact_type,omitempty"` // the diagnostic fact type that establishes the link; an open vocabulary (e.g. pvc_blast_radius, kueue_queue)
}

type IssueRef struct {
	Ref      Ref      `json:"ref"`
	Reason   string   `json:"reason,omitempty"`
	Category Category `json:"category,omitempty"`
	Severity Severity `json:"severity,omitempty"`
	// Count is how many affected resources fold into this referenced issue from
	// the linking root's perspective — e.g. a PVC link points at one grouped
	// Deployment issue that 5 of the PVC's mounting pods fall under, so Count=5.
	// Omitted (0) when the link covers a single resource. It is the root-specific
	// subset, NOT the grouped issue's total membership, which can be larger.
	Count int `json:"count,omitempty"`
}

type ChangeContext struct {
	Changed  bool   `json:"changed"`
	What     string `json:"what,omitempty"`
	When     string `json:"when,omitempty"`
	Evidence string `json:"evidence,omitempty"`
}

type ChangeField struct {
	Path     string `json:"path"`
	OldValue any    `json:"oldValue,omitempty"`
	NewValue any    `json:"newValue,omitempty"`
}

// ChangeCategory classifies a RecentChange. The values drive both ranking and
// the per-issue correlation filter — producers and consumers must share these
// constants, not bare literals.
type ChangeCategory string

const (
	ChangeCategorySpecConfig    ChangeCategory = "spec_config"
	ChangeCategoryLifecycle     ChangeCategory = "lifecycle"
	ChangeCategoryRuntimeStatus ChangeCategory = "runtime_status"
)

type RecentChange struct {
	Source string `json:"source,omitempty"`
	Kind   string `json:"kind"`
	// APIVersion disambiguates CRD kind collisions when authorizing this change
	// for per-kind RBAC (a CRD Kind that shadows a builtin resolves to the wrong
	// GVR without it). Populated from the source timeline event's apiVersion;
	// may be empty for synthesized rows (e.g. Helm), which carry no builtin
	// cluster-scoped collision.
	APIVersion     string         `json:"apiVersion,omitempty"`
	Namespace      string         `json:"namespace,omitempty"`
	Name           string         `json:"name"`
	ChangeType     string         `json:"changeType"`
	Summary        string         `json:"summary,omitempty"`
	Timestamp      string         `json:"timestamp"`
	ChangeCategory ChangeCategory `json:"change_category,omitempty"`
	RankReason     string         `json:"rank_reason,omitempty"`
	// ApplicationConfigurationChange is a ranking hint for workload runtime
	// configuration (including the image) or data changes on a directly
	// referenced ConfigMap, or an observed write with likely stale Secret env
	// readers, not a causal claim.
	ApplicationConfigurationChange bool `json:"application_configuration_change,omitempty"`
	// NotLinkedToReturnedIssues is set only on top-level recent_changes in an
	// eligible, unfiltered issues response with complete linkage evidence.
	NotLinkedToReturnedIssues bool          `json:"not_linked_to_returned_issues,omitempty"`
	Fields                    []ChangeField `json:"fields,omitempty"`
	// ConsumedBy lists workloads or Pods whose specs reference this ConfigMap
	// or Secret, capped at five. References do not establish runtime use.
	// ConsumedByTruncated marks extra readable names beyond the cap.
	// ConsumedByWithheld counts only names hidden by permissions.
	ConsumedBy          []string `json:"consumed_by,omitempty"`
	ConsumedByTruncated bool     `json:"consumed_by_truncated,omitempty"`
	// ConsumedByWithheld counts referencing workloads or Pods left out of
	// ConsumedBy because the caller may not read them. Absent when none were.
	ConsumedByWithheld *Withheld `json:"consumed_by_withheld,omitempty"`
	// RunningPreviousValue reports observed writes with likely stale env readers.
	// Absence means not established, rather than no stale readers.
	RunningPreviousValue *RunningPreviousValue `json:"running_previous_value,omitempty"`
	UpdatesInWindow      int                   `json:"updates_in_window,omitempty"`
	FirstUpdateAt        string                `json:"first_update_at,omitempty"`
	// EventID is the ID of the timeline event this row was read from, set
	// only where a caller asks for it (the per-resource issues endpoint's
	// correlation). A row with several updates folded into it carries its
	// newest event's ID. Absent on rows that come from no timeline event,
	// such as native Helm release records.
	EventID string `json:"event_id,omitempty"`
}

// RunningPreviousValue describes Pods that likely retain an earlier env value.
// It is set only for callers who may read Pods in the namespace, so Pods
// counts Pods the caller can read. Workloads lists the owners the caller may
// read, capped at five. WorkloadsTruncated marks extra readable owners.
// Withheld counts only owners left out for access.
type RunningPreviousValue struct {
	Workloads          []string  `json:"workloads"`
	WorkloadsTruncated bool      `json:"workloads_truncated,omitempty"`
	Withheld           *Withheld `json:"withheld,omitempty"`
	Pods               int       `json:"pods"`
	Keys               []string  `json:"keys"`
	Note               string    `json:"note"`
}

// Withheld counts names the caller's access kept out of a list, without
// naming them, so a filtered list is not read as complete. Reason is always
// readreason.UserForbidden: the caller's own RBAC denies reading them.
type Withheld struct {
	Count  int             `json:"count"`
	Reason readreason.Code `json:"reason"`
}

// CreatedObjects is one run of plain creates in a namespace, listed compactly
// instead of one RecentChange row each. A plain create row carries only the
// object, its creation time and, for a ConfigMap, its consumers; its other
// fields are constant (changeType and summary "add", change_category
// lifecycle, rank_reason "resource create/delete for config or desired
// state"). Each Objects line is "+<seconds after First>s Kind/name", with
// " (used by Kind/name, ...)" appended when the row had consumed_by. A member's
// timestamp is First plus its offset, in First's zone; its apiVersion is
// APIVersions[Kind] (absent when the row had none).
type CreatedObjects struct {
	Namespace   string            `json:"namespace"`
	First       string            `json:"first"`
	Count       int               `json:"count"`
	APIVersions map[string]string `json:"apiVersions,omitempty"`
	Objects     []string          `json:"objects"`
	// All creates of a given Kind/name share the same query-time references.
	ConsumersTruncatedFor []string `json:"consumersTruncatedFor,omitempty"`
}

// ClusterContext is cluster-wide context attached to an issues response.
// DNSConfig holds the CoreDNS rules and the DNS signals that make them relevant.
// ActiveChaos lists active Chaos Mesh experiments targeting the queried scope.
type ClusterContext struct {
	DNSConfig   *ClusterDNSContext   `json:"dns_config,omitempty"`
	ActiveChaos *ClusterChaosContext `json:"active_chaos,omitempty"`
}

// ClusterChaosContext lists active Chaos Mesh experiments targeting the
// queried scope, including cross-namespace experiments the caller can read.
type ClusterChaosContext struct {
	Experiments []ChaosExperimentSummary `json:"experiments"`
	Omitted     int                      `json:"omitted,omitempty"`
	Hint        string                   `json:"hint,omitempty"`
}

// ChaosExperimentState reports the observed lifecycle state of a Chaos Mesh
// experiment or Schedule relative to the queried scope.
type ChaosExperimentState string

const (
	ChaosStateInjecting        ChaosExperimentState = "injecting"
	ChaosStateRecovering       ChaosExperimentState = "recovering"
	ChaosStateRecentlyInjected ChaosExperimentState = "recently_injected"
	ChaosStateSelected         ChaosExperimentState = "selected"
	ChaosStateScheduled        ChaosExperimentState = "scheduled"
)

// ChaosExperimentSummary describes one active Chaos Mesh experiment or
// recurring Schedule targeting workloads in the queried scope.
type ChaosExperimentSummary struct {
	Ref          Ref                  `json:"ref"`
	State        ChaosExperimentState `json:"state"`
	ChaosKind    string               `json:"chaos_kind,omitempty"`
	Action       string               `json:"action,omitempty"`
	Mode         string               `json:"mode,omitempty"`
	Schedule     string               `json:"schedule,omitempty"`
	LastRun      string               `json:"last_run,omitempty"`
	Namespaces   []string             `json:"namespaces,omitempty"`
	Selector     string               `json:"selector,omitempty"`
	Duration     string               `json:"duration,omitempty"`
	InjectedPods int                  `json:"injected_pods,omitempty"`
	ScheduledBy  *Ref                 `json:"scheduled_by,omitempty"`
}

// ClusterDNSContext is attached when DNS is already the subject: DNS failures
// were seen, or CoreDNS changed recently. It reports what is configured and
// what was observed, with no verdict.
type ClusterDNSContext struct {
	Signals []string         `json:"signals,omitempty"`
	Rules   []ClusterDNSRule `json:"rules,omitempty"`
	// OmittedRules counts stored rules left out of Rules by the cap.
	OmittedRules int    `json:"omitted_rules,omitempty"`
	Hint         string `json:"hint,omitempty"`
}

// ClusterDNSRule is one rewrite or template rule copied from a stored CoreDNS
// Corefile. It carries no verdict: Text is what the ConfigMap says, not what
// CoreDNS did.
type ClusterDNSRule struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Key       string `json:"key"`
	// Line is the 1-based line of the rule within Key.
	Line      int    `json:"line"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated,omitempty"`
}

// RestartLoop describes a container that keeps restarting. A crashloop issue
// carries it while the container has restarted at least three times and last
// terminated within the past 30 minutes, whatever the exit code, so the issue
// stays open across the loop's healthy-looking moments instead of resolving and
// reopening on every cycle.
//
// Probe failures are observations from the same window (kubelet Unhealthy
// events), not a causal verdict: a liveness failure seen next to the restarts
// is strong evidence of a probe-driven restart, but the consumer decides.
type RestartLoop struct {
	Container string `json:"container"`
	// Sidecar is true for a native sidecar (an init container with
	// restartPolicy Always).
	Sidecar        bool      `json:"sidecar,omitempty"`
	RestartCount   int32     `json:"restart_count"`
	LastExitCode   int32     `json:"last_exit_code"`
	LastReason     string    `json:"last_reason,omitempty"`
	LastFinishedAt time.Time `json:"last_finished_at,omitzero"`
	// LastStartedAt is when the last terminated run started; absent when the
	// container never started (a start failure). With LastFinishedAt it gives
	// the run length: seconds means it dies on startup, minutes that it
	// serves between restarts.
	LastStartedAt time.Time `json:"last_started_at,omitzero"`
	// LoopingPods / WorkloadPods are how many of the workload's live pods are
	// in this restart loop. This is the loop's impact: the workload's own
	// "N/M available" row is folded into the loop because it flips with
	// every crash.
	LoopingPods  int `json:"looping_pods,omitempty"`
	WorkloadPods int `json:"workload_pods,omitempty"`
	// SeverityReason says why the loop is critical or warning.
	SeverityReason string `json:"severity_reason,omitempty"`
	// LivenessProbeFailure / ReadinessProbeFailure / StartupProbeFailure are
	// the newest failure of each probe type seen for this container in the
	// last 10 minutes.
	LivenessProbeFailure  *ProbeFailure `json:"liveness_probe_failure,omitempty"`
	ReadinessProbeFailure *ProbeFailure `json:"readiness_probe_failure,omitempty"`
	StartupProbeFailure   *ProbeFailure `json:"startup_probe_failure,omitempty"`
}

// ProbeFailure is one observed probe failure: when it was last reported and
// the kubelet's message (truncated).
type ProbeFailure struct {
	LastSeen time.Time `json:"last_seen"`
	Message  string    `json:"message,omitempty"`
}

// OnsetCoverage counts contributing failure signals when at least one signal
// has no evidence-backed active-time anchor. A signal is usually one affected
// resource, but controllers may collapse multiple status entries for one
// resource into a single issue. All-known coverage is omitted as redundant.
type OnsetCoverage struct {
	Known   int `json:"known"`
	Unknown int `json:"unknown"`
}

type EvidenceRead struct {
	Group     string
	Resource  string
	Namespace string
	Verb      string
	// Exact asks for the exact (group, resource, namespace, verb) check even
	// where namespace access usually stands for a namespaced read.
	Exact bool
}

// DegradedFinding is a finding as told to a caller who can't make its
// RequiredReads: what is wrong and what to do, without the facts only those
// reads reveal.
type DegradedFinding struct {
	Message string
	Cause   string
	Action  string
	// KeepSubjectOnset preserves timing derived from the finding's own
	// readable subject, independent of the withheld supporting evidence.
	KeepSubjectOnset bool `json:"-"`
	// ClearRawMessage clears RawMessage on degradation so a finding that only
	// populates RawMessage when supporting evidence is present produces the
	// exact same wire payload as the baseline finding when evidence is denied.
	ClearRawMessage bool `json:"-"`
	// RequiredReads and Degraded nest a further degraded form, for a degraded
	// form that itself rests on reads the caller may not be able to make.
	RequiredReads []EvidenceRead   `json:"-"`
	Degraded      *DegradedFinding `json:"-"`
}

// ConditionalCleanup is a step that is right only when Condition holds. It is
// kept out of Action, the issue's next step: consumers show it as conditional,
// and an agent proposes it only after the user confirms Condition.
type ConditionalCleanup struct {
	// Condition is the lead-in a reader confirms before acting, such as "If
	// victoria-metrics-operator was uninstalled on purpose (and nothing else
	// should finalize this object), remove the finalizer".
	Condition string `json:"condition"`
	// AgentGuidance tells an agent when it may propose the cleanup and how.
	AgentGuidance string `json:"agent_guidance"`
	// Caution is what applying the cleanup costs.
	Caution  string             `json:"caution"`
	Removals []FinalizerRemoval `json:"removals"`
}

// FinalizerRemoval removes one finalizer by index. The JSON Patch first tests
// the object's UID and the finalizer at that index, so it fails instead of
// removing another entry when the object was recreated or its finalizers
// changed.
type FinalizerRemoval struct {
	Finalizer string `json:"finalizer"`
	// PatchResource is input for Radar's patch_resource tool, with dry_run=true.
	PatchResource json.RawMessage `json:"patch_resource"`
	// Kubectl is the same patch as a server-side dry run; dropping
	// --dry-run=server applies it.
	Kubectl string `json:"kubectl"`
}

// SchedulingBlocker names a placement predicate that no observed node satisfies.
type SchedulingBlocker struct {
	Kind  string `json:"kind"`
	Key   string `json:"key"`
	Value string `json:"value"`
}

const MissingNodeSelectorBlocker = "missing_node_selector"

// SchedulingBlockerSummary counts matching visible workload issues in one cluster.
type SchedulingBlockerSummary struct {
	ID                string            `json:"id"`
	Blocker           SchedulingBlocker `json:"blocker"`
	Severity          Severity          `json:"severity"`
	FirstSeen         *time.Time        `json:"first_seen,omitempty"`
	AffectedWorkloads int               `json:"affected_workloads"`
}

type SchedulingBlockerMembership struct {
	ID string `json:"id"`
	SchedulingBlocker
}

type Issue struct {
	SchedulingBlocker *SchedulingBlockerMembership `json:"scheduling_blocker,omitempty"`
	SchedulingPodUID  string                       `json:"-"`
	// SuppressSchedulingBlockerWhenVerified drops SchedulingBlocker once the
	// caller is authorized for RequiredReads (e.g. a Ready Karpenter NodePool
	// owns the selector). Denied callers keep SchedulingBlocker so hidden pools
	// do not alter blocker-view membership.
	SuppressSchedulingBlockerWhenVerified bool `json:"-"`
	// KarpenterSchedulingKey carries the untruncated structured identity of a
	// Karpenter scheduling diagnosis (pool names, readiness details, and full
	// untolerated taint list) so workload grouping detects disagreement even
	// when display text truncates past 3 items.
	KarpenterSchedulingKey string `json:"-"`
	// MixedSchedulingGroup marks a grouped workload scheduling row whose
	// headline was neutralized because sibling pods disagree, so Pod-level
	// RelatedIssues drilldowns return that Pod's own authorized diagnosis.
	MixedSchedulingGroup bool `json:"-"`

	// Degraded replaces the message, cause and action for a caller who can't
	// make RequiredReads. Evidence-derived onset is withheld too, unless the
	// degraded form preserves independently readable subject timing. Without
	// a degraded form such a caller doesn't get the finding.
	Degraded *DegradedFinding `json:"-"`

	// RequiredReads describe the inventories behind a cross-resource finding.
	// They are retained internally so cached and grouped projections can authorize it.
	RequiredReads []EvidenceRead `json:"-"`
	// ExpectedWhenVerified marks a finding the evidence shows is expected: a
	// caller who can make every RequiredRead doesn't get it, and one who
	// can't gets Degraded.
	ExpectedWhenVerified bool `json:"-"`
	// AffectedRefs are the resources a finding about another subject affects,
	// all of them rather than the capped links a diagnostic fact shows.
	// Related-issue lookup matches them; they are never serialized.
	AffectedRefs []Ref `json:"-"`
	// DiagnosisSource names a secondary resource (e.g. a Pod's ReplicaSet)
	// whose spec/template supplied Cause/Action/Hazard. Retained internally so
	// memoized user-agnostic compositions can redact those fields at read time
	// when the caller cannot read the source resource.
	DiagnosisSource *Ref          `json:"-"`
	Severity        Severity      `json:"severity"`
	Source          Source        `json:"source"`
	Category        Category      `json:"category"`
	CategoryGroup   CategoryGroup `json:"category_group"`
	ID              string        `json:"id"`
	GroupingScope   Scope         `json:"grouping_scope"`
	Kind            string        `json:"kind"`
	Group           string        `json:"group,omitempty"`
	Namespace       string        `json:"namespace,omitempty"`
	Name            string        `json:"name"`
	Reason          string        `json:"reason"`
	Message         string        `json:"message,omitempty"`
	RawMessage      string        `json:"raw_message,omitempty"`
	// MessageSource is MessageSourceRadar when Message is Radar's own summary
	// rather than text from Kubernetes or a controller, so a UI doesn't present
	// it as raw output. A detector that sets it writes a Cause that stands on
	// its own without Message.
	MessageSource string `json:"message_source,omitempty"`
	// Cause / Action / Remediation* carry parsed domain diagnosis. They give the
	// Issues page + MCP a plain-English cause + next step when a detector has
	// enough evidence. All optional — empty for issues without a parser.
	// RemediationKind names a structured one-click fix (e.g. "create-namespace");
	// RemediationTarget is the resource it acts on.
	Cause  string `json:"cause,omitempty"`
	Action string `json:"action,omitempty"`
	// Hazard warns what the suggested or most obvious action could destroy or
	// take over, such as a GitOps sync that would prune every managed
	// resource. Consumers show it even when they replace Cause or Action with
	// their own guidance. Action also contains it. Absence means no warning
	// was supplied, not that the action is safe; older producers omit it.
	Hazard string `json:"hazard,omitempty"`
	// Presentation fields split optional guidance; Action remains complete for all consumers.
	ActionPrimary        string   `json:"action_primary,omitempty"`
	ActionSecondaryTitle string   `json:"action_secondary_title,omitempty"`
	ActionSecondary      []string `json:"action_secondary,omitempty"`
	RemediationKind      string   `json:"remediation_kind,omitempty"`
	RemediationTarget    string   `json:"remediation_target,omitempty"`
	// ConditionalCleanup is a cleanup that applies only under its stated
	// condition; it is never part of Action.
	ConditionalCleanup *ConditionalCleanup `json:"conditional_cleanup,omitempty"`
	// ReviewedActions point at reviewed resource actions (GET
	// /api/resource-actions) the evidence supports for this Issue. A pointer
	// is not an approval: running it still takes that action's preview and
	// execute.
	ReviewedActions []ReviewedAction `json:"reviewed_actions,omitempty"`
	// OperationRetryCount is the controller-operation retry count (e.g. Argo's
	// "(retried N times)") — distinct from RestartCount, which is pod/container
	// restarts. Stuck means the issue is not expected to self-recover (retries
	// exhausted, or a self-perpetuating drift loop).
	OperationRetryCount int  `json:"operation_retry_count,omitempty"`
	Stuck               bool `json:"stuck,omitempty"`
	// CapacityRelevant marks an unschedulable pod Capacity can diagnose — the
	// frontend links these to the Capacity/Demand view. Two paths set it: the
	// pod's own spec explicitly requiring a Karpenter NodePool (structural, not
	// a message parse), and a correlation against observed NodePool specs. The
	// correlated path is authorized — a caller who cannot list NodePools never
	// sees it set, since the bit would otherwise leak cluster-scoped pool state.
	CapacityRelevant bool `json:"capacity_relevant,omitempty"`
	// FirstSeen is the earliest evidence-backed time the issue was active. It
	// may be the time Radar first observed a state rather than its exact onset,
	// so consumers should read it as "active at least since".
	FirstSeen            time.Time      `json:"first_seen,omitzero"`
	OnsetUnknown         bool           `json:"onset_unknown,omitempty"`
	OnsetCoverage        *OnsetCoverage `json:"onset_coverage,omitempty"`
	ResourceCreatedAt    time.Time      `json:"resource_created_at,omitzero"`
	LastSeen             time.Time      `json:"last_seen,omitzero"`
	Count                int            `json:"count,omitempty"`
	Owner                Ref            `json:"owner,omitzero"`
	Fingerprint          string         `json:"-"`
	RestartCount         int32          `json:"restart_count,omitempty"`
	LastTerminatedReason string         `json:"last_terminated_reason,omitempty"`
	// RestartLoop is set on a crashloop or oom_killed issue whose container
	// Radar classifies as in an active restart loop. It is the evidence for the loop, taken
	// from one container so every field describes the same termination.
	RestartLoop      *RestartLoop `json:"restart_loop,omitempty"`
	Affected         Affected     `json:"affected,omitzero"`
	Members          []Ref        `json:"members,omitempty"`
	MembersTruncated bool         `json:"members_truncated,omitempty"`
	// RepresentativePod names the folded Pod member (in Namespace) that drove
	// this multi-member grouped workload issue's representative Reason, Message,
	// and crash metadata. Emitted only when more than one member folded into
	// the group (when count == 1, Members[0] already identifies the sole Pod),
	// and omitted when the issue subject is already a Pod.
	RepresentativePod string             `json:"representative_pod,omitempty"`
	DiagnosticContext *DiagnosticContext `json:"diagnostic_context,omitempty"`
	IncidentParent    *IncidentParent    `json:"incident_parent,omitempty"`
	ChangeContext     *ChangeContext     `json:"change_context,omitempty"`
	// IssueTiming is best-effort timing evidence for when this issue entered
	// the failing state, derived from K8s-native signals (condition
	// lastTransitionTime, resource phase, deletion timestamp) at detection
	// time. Absent when the signal is ambiguous — treat absence as "unknown",
	// not "started_at_resource_creation" or "started_after_resource_was_healthy".
	//
	// "started_at_resource_creation"        — evidence places the failing state
	//                                        during resource creation or first
	//                                        reconciliation.
	// "started_after_resource_was_healthy"  — evidence shows a meaningful
	//                                        healthy window before the failing
	//                                        condition appeared.
	//
	// This is timing evidence, not a root-cause verdict. A bad rollout or bad
	// config change can legitimately fail at resource creation. The
	// owner_condition, pod_creation, and spec bases classify independent
	// workload or structural evidence; they do not timestamp this specific
	// reason and need not share FirstSeen's anchor.
	IssueTiming string `json:"issue_timing,omitempty"`
	// IssueTimingBasis documents the evidence used to derive IssueTiming so the
	// classification is auditable, not magic.
	//   "condition"       — condition.lastTransitionTime on the resource itself
	//   "owner_condition" — condition on the parent workload (e.g. Deployment.Available);
	//                       reflects workload-level health timing, not cause-specific timing
	//                       (a new image error on an already-degraded Deployment inherits
	//                       the Deployment's timing, not the image error's timing)
	//   "pod_creation"    — pod and Deployment creation timestamps compared; used for
	//                       crashloop pods on young Deployments where the Available
	//                       condition races with CrashLoopBackOff's brief ready windows
	//   "deletion"        — deletionTimestamp (always appeared after creation)
	//   "phase"           — resource Phase field (e.g. PVC Pending)
	//   "spec"            — structural spec invariant (no timestamp required)
	IssueTimingBasis string `json:"issue_timing_basis,omitempty"`
	// TimingSummary explains combinations whose raw provenance fields are easy
	// to misread, such as an unknown cause-specific onset alongside independent
	// workload-level deployment timing. It is deliberately plain-language so
	// agents do not need the schema documentation to reconcile those facts.
	TimingSummary string `json:"timing_summary,omitempty"`
	// CorrelatedChanges lists recent non-status changes (spec/config and
	// lifecycle) on this issue's subject (and, for workload subjects, its
	// directly referenced ConfigMaps) within the correlation lookback window.
	// For an admission rejection whose message names its blocking object (a
	// ResourceQuota, the namespace's LimitRanges, a webhook's configuration),
	// that object's changes are listed first, and TimingSummary says which
	// side changed last.
	// Deterministic evidence, not a causal claim — the consumer weighs
	// whether the change explains the issue.
	CorrelatedChanges []RecentChange `json:"correlated_changes,omitempty"`
	// NoRecentChanges states the lookback window contained no TRACKED
	// non-status changes for this issue's subject (and, for workloads, its
	// directly referenced ConfigMaps). It is scoped evidence, not proof the
	// incident is chronic — untracked dependencies (Secret values, resources
	// outside the tracked kind set, external systems) can still have changed.
	// Omitted when correlation was not attempted (cap reached, lookup failed)
	// or when the candidate fetch saturated and may have missed changes;
	// absence must never be read as "no changes".
	NoRecentChanges *NoRecentChangesMarker `json:"no_recent_changes,omitempty"`
	// CorrelatedChangesIncomplete is set when the change history in the
	// window was larger than Radar's fetch bound, so older changes were not
	// read. The listed changes are leads, not the full history. The MCP
	// issues tool sets it only with a non-empty CorrelatedChanges; an issue
	// correlated on request (?correlate=) also carries it with no changes,
	// where it means the empty list is not complete.
	CorrelatedChangesIncomplete bool `json:"correlated_changes_incomplete,omitempty"`
	// CorrelatedChangesMoreNotShown is set when the window held more
	// changes this caller may see than CorrelatedChanges lists.
	CorrelatedChangesMoreNotShown bool `json:"correlated_changes_more_not_shown,omitempty"`
	// Correlation describes the window and completeness of the correlated
	// changes. An issue correlated on request (the per-resource issues
	// endpoint's correlate parameter) carries all of it. The MCP issues tool
	// sets only Unknown and History, and only when it withholds
	// no_recent_changes although the subject's own reads found nothing: a
	// source couldn't be resolved or isn't collected, a kind was watched only
	// since after the window began, or the admission policy side is unknown.
	Correlation *ChangeCorrelation `json:"correlation,omitempty"`
}

// ChangeCorrelation is the scope of one issue's change correlation.
type ChangeCorrelation struct {
	// WindowFrom and WindowTo bound the changes read: an hour before the
	// issue was first seen, whether or not its onset is known, until the
	// read; the 24 hours before the read when the issue has no first-seen
	// time. Always set on an issue correlated on request; the MCP issues tool
	// leaves them out.
	WindowFrom time.Time `json:"window_from,omitzero"`
	WindowTo   time.Time `json:"window_to,omitzero"`
	// ObservedSince is when this Radar process started recording changes.
	ObservedSince time.Time `json:"observed_since,omitzero"`
	// Unknown says why an empty CorrelatedChanges is not "nothing changed".
	// Listed changes are still real when it is set.
	Unknown *CorrelationUnknown `json:"unknown,omitempty"`
	// History is set when Radar's held history does not cover the window.
	History *HistoryCoverage `json:"history,omitempty"`
}

// CorrelationUnknown is the reason Radar can't say nothing changed, and the
// kinds it concerns. Whether it is set depends only on the caller's
// permissions and Radar's own collection, never on whether a change the
// caller can't see exists.
type CorrelationUnknown struct {
	Reason CorrelationUnknownReason `json:"reason"`
	Kinds  []UncheckedKind          `json:"kinds,omitempty"`
}

// CorrelationUnknownReason is a readreason code, or one of the two reasons
// specific to change correlation. Wire contract: clients branch on the values.
type CorrelationUnknownReason string

const (
	CorrelationUnknownUserForbidden         = CorrelationUnknownReason(readreason.UserForbidden)
	CorrelationUnknownPermissionCheckFailed = CorrelationUnknownReason(readreason.UserPermissionCheckFailed)
	CorrelationUnknownKindNotCollected      = CorrelationUnknownReason(readreason.RadarKindNotCollected)
	CorrelationUnknownNamespaceNotCollected = CorrelationUnknownReason(readreason.RadarNamespaceNotCollected)
	CorrelationUnknownKindSyncPending       = CorrelationUnknownReason(readreason.KindSyncPending)
	CorrelationUnknownReadError             = CorrelationUnknownReason(readreason.ReadError)
	// CorrelationUnknownSourcesUnresolved: Radar can't tell which objects the
	// answer depends on. Either it couldn't read the workload's pod template,
	// so it doesn't know which ConfigMaps and Secrets it uses (kinds names the
	// workload), or it can't identify the policy that rejected an admission
	// request: no cached webhook configuration declares the webhook (kinds
	// names both configuration kinds), the named ResourceQuota is gone (kinds
	// names ResourceQuota), or the message names no policy (no kinds).
	CorrelationUnknownSourcesUnresolved CorrelationUnknownReason = "sources_unresolved"
	// CorrelationUnknownHistoryIncomplete: the window starts before the
	// history Radar holds; ChangeCorrelation.History says why.
	CorrelationUnknownHistoryIncomplete CorrelationUnknownReason = "history_incomplete"
)

// HistoryGapReason names why Radar's recorded change history does not cover a
// requested window. Wire contract: clients branch on the values.
type HistoryGapReason string

const (
	// HistoryObservationStartedLate: Radar began observing the process or a
	// dependent kind after the window began; earlier changes may be missing.
	HistoryObservationStartedLate HistoryGapReason = "observation_started_late"
	// HistoryEventsEvicted: Radar deleted recorded events from the window to
	// stay within its history size or retention limit.
	HistoryEventsEvicted HistoryGapReason = "events_evicted"
)

// HistoryCoverage reports that a change answer's window starts before the
// history Radar holds, so an empty or short answer does not establish that
// nothing changed. Present only when Incomplete. CompleteSince is the
// retained-history boundary, including a later dependent-kind watch when
// applicable. When events were evicted it dates store-wide activity, so it
// is then sent only to callers who can read the whole cluster.
type HistoryCoverage struct {
	Incomplete    bool               `json:"incomplete"`
	CompleteSince time.Time          `json:"complete_since,omitzero"`
	Reasons       []HistoryGapReason `json:"reasons"`
}

// NoRecentChangesMarker carries the window so the "no changes" claim is
// scoped: a change 61 minutes ago truthfully reads as none under a 3600s
// window.
type NoRecentChangesMarker struct {
	WindowSeconds int `json:"window_seconds"`
	// Scope narrows what was checked. On an issue correlated on request
	// (?correlate=), absent means the subject and its referenced ConfigMaps
	// and Secrets were checked, and for an admission rejection the rejecting
	// policy too; NoRecentChangesScopeAdmissionPolicy means only the policy
	// that rejected the admission request was checked, since the subject's
	// own kind (a Job, a bare ReplicaSet) isn't tracked. The MCP issues tool
	// never sets Scope.
	Scope string `json:"scope,omitempty"`
}

// NoRecentChangesScopeAdmissionPolicy is NoRecentChangesMarker.Scope for a
// claim about the rejecting admission policy alone.
const NoRecentChangesScopeAdmissionPolicy = "admission_policy"

type Response struct {
	SchedulingBlockerView bool                       `json:"scheduling_blocker_view,omitempty"`
	SchedulingBlockers    []SchedulingBlockerSummary `json:"scheduling_blockers,omitempty"`
	SchedulingScope       *resourceapi.Scope         `json:"scheduling_scope,omitempty"`
	SchedulingNodeGap     readreason.Code            `json:"scheduling_node_gap,omitempty"`
	NextMemberAfter       string                     `json:"next_member_after,omitempty"`

	Issues              []Issue         `json:"issues"`
	Total               int             `json:"total"`
	TotalMatched        int             `json:"total_matched"`
	FilterErrors        int             `json:"filter_errors,omitempty"`
	FilterErrorSample   string          `json:"filter_error_sample,omitempty"`
	Visibility          any             `json:"visibility,omitempty"`
	NarrowHint          string          `json:"narrowHint,omitempty"`
	ClusterContext      *ClusterContext `json:"cluster_context,omitempty"`
	RecentChanges       []RecentChange  `json:"recent_changes,omitempty"`
	RecentChangesReason string          `json:"recent_changes_reason,omitempty"`
	// Agent-facing steer accompanying reasons whose timing evidence could be
	// misread as "the changes are irrelevant" — advice on how to treat the
	// feed, never a causal claim about any specific change.
	RecentChangesGuidance string `json:"recent_changes_guidance,omitempty"`
	// A missing change under truncation is unknown, not evidence that no
	// relevant change occurred in the lookback window. False only vouches for
	// the lookback window itself: changes older than the window are out of
	// scope either way, not implied absent.
	RecentChangesTruncated bool `json:"recent_changes_truncated,omitempty"`
	// RecentChangesHistoryCoverage is set when the recent-changes window starts
	// before the history Radar holds, including when no change was returned.
	RecentChangesHistoryCoverage *HistoryCoverage `json:"recent_changes_history_coverage,omitempty"`
	// RecentChangesError is set when the recent-changes feed was due but could
	// not be read, such as while the timeline database is unreachable. Without
	// it, a missing recent_changes would read the same as no changes.
	RecentChangesError string `json:"recent_changes_error,omitempty"`
	// CorrelationTruncated is set when per-issue change correlation skipped
	// some critical or warning issues (shared cap reached; criticals are
	// checked first). Under truncation, an issue without correlation markers
	// means "not checked", not "no changes".
	CorrelationTruncated bool `json:"correlation_truncated,omitempty"`
	// UncheckedSources lists the issue sources Radar couldn't check for this
	// answer, so their issues may be missing. Omitted when every source was
	// checked. A source the caller may not read, or a read cut short because
	// the caller left, is not listed. Consumers must treat an unknown source
	// value as unchecked too.
	UncheckedSources []UncheckedSource `json:"unchecked_sources,omitempty"`
	// ClusterScopedChanges lists changes to cluster-scoped objects that can
	// change how this namespace's workloads are admitted. Set by the MCP
	// issues tool for a single-namespace answer, and only when it has rows or
	// is incomplete.
	ClusterScopedChanges *ClusterScopedChanges `json:"cluster_scoped_changes,omitempty"`
}

// ClusterScopedApplicability says how a cluster-scoped change relates to the
// namespace it is listed under.
type ClusterScopedApplicability string

const (
	// ClusterScopedApplies: the object's current scope selects the namespace.
	ClusterScopedApplies ClusterScopedApplicability = "applies"
	// ClusterScopedMayApply: whether it reaches the namespace's objects is not
	// established (object selectors and CEL conditions are not evaluated, the
	// namespace labels are unreadable, or the change removed or re-scoped it
	// and its earlier scope is not recorded).
	ClusterScopedMayApply ClusterScopedApplicability = "may_apply"
)

type ClusterScopedChange struct {
	RecentChange
	Applicability  ClusterScopedApplicability `json:"applicability"`
	AppliesBecause string                     `json:"applies_because"`
}

// ClusterScopedChanges is a namespace's view of cluster-scoped changes in the
// lookback window. It covers MutatingWebhookConfiguration and
// ValidatingWebhookConfiguration only. Objects that existed unchanged
// throughout the window never appear, however much they affect the
// namespace. An empty Changes list is a complete negative only when
// Truncated, Error and Incomplete are all unset.
type ClusterScopedChanges struct {
	Kinds         []string              `json:"kinds"`
	WindowSeconds int                   `json:"window_seconds"`
	Changes       []ClusterScopedChange `json:"changes"`
	// NotListed names further applicable changes beyond the row budget.
	NotListed []string `json:"not_listed,omitempty"`
	// Truncated is set when the window held more changes than were read or
	// named.
	Truncated  bool   `json:"truncated,omitempty"`
	Error      string `json:"error,omitempty"`
	Incomplete string `json:"incomplete,omitempty"`
}

// Informative reports whether the section says anything beyond "checked, none":
// rows, or a reason the check was incomplete.
func (c *ClusterScopedChanges) Informative() bool {
	return c != nil && (len(c.Changes) > 0 || len(c.NotListed) > 0 || c.Truncated || c.Error != "" || c.Incomplete != "")
}

// UncheckedSource is one issue source Radar couldn't check. A source can
// appear more than once, once per reason.
type UncheckedSource struct {
	Source UncheckedSourceName `json:"source"`
	Reason UncheckedReason     `json:"reason"`
	// Kinds names the kinds within the source that couldn't be read or
	// checked. Findings on other resources that depend on them (a run whose
	// queue is one of them) may be missing too. Absent
	// means the whole source, or that Radar can't tell which kinds.
	Kinds []UncheckedKind `json:"kinds,omitempty"`
	// Namespaces names the namespaces this entry's gap is limited to: the
	// source was checked in the others, so issues outside them are complete,
	// and wasn't checked in these (the read failed or was refused there, or
	// Radar didn't read there because the caller can't). Absent means the gap
	// is not limited to particular namespaces.
	Namespaces []string `json:"namespaces,omitempty"`
	// Subjects are resources whose own issues this gap may hide, when a
	// check knows them. They supplement kind-wide inventory gaps when
	// entries merge; they do not narrow those gaps. Never serialized.
	Subjects []Ref `json:"-"`
}

// UncheckedKind is a resource kind that couldn't be read or checked as input
// to an issue source.
type UncheckedKind struct {
	Group string `json:"group,omitempty"`
	Kind  string `json:"kind"`
}

// UncheckedSourceName names an issue source that can go unchecked. It is not
// Issue.Source, which says how an issue was detected.
type UncheckedSourceName string

const (
	// UncheckedSourceHelm is Radar's native Helm release read (release
	// Secrets). Flux HelmReleases are not part of it.
	UncheckedSourceHelm UncheckedSourceName = "helm"
	// UncheckedSourceResources is Radar's checks on built-in Kubernetes kinds
	// (Pods, workloads, Services, PVCs, HPAs, Nodes and the like), read from
	// its resource cache.
	UncheckedSourceResources UncheckedSourceName = "resources"
	// UncheckedSourceCustomResources is the check for failing status
	// conditions on custom resources.
	UncheckedSourceCustomResources UncheckedSourceName = "custom_resources"
	// UncheckedSourceKarpenter is the Karpenter NodePool, NodeClass and
	// NodeClaim checks.
	UncheckedSourceKarpenter UncheckedSourceName = "karpenter"
	// UncheckedSourceKueue is the Kueue checks: runs Kueue will not admit or
	// stopped, and LocalQueues and ClusterQueues that admit nothing.
	UncheckedSourceKueue UncheckedSourceName = "kueue"
)

type UncheckedReason string

const (
	// UncheckedReasonReadFailed: the read, or a permission check it depended
	// on, failed, for example an API server error, rejected credentials,
	// Radar's own request deadline, or an unanswered access check. Also used
	// when one entry covers namespaces that failed for different reasons.
	UncheckedReasonReadFailed UncheckedReason = "read_failed"
	// UncheckedReasonSyncPending: Radar is still loading these kinds, for
	// example right after it starts. A later request can succeed.
	UncheckedReasonSyncPending UncheckedReason = "kind_sync_pending"
	// UncheckedReasonSyncFailed: loading these kinds stalled or gave up.
	UncheckedReasonSyncFailed UncheckedReason = "kind_sync_failed"
	// UncheckedReasonCollectorAccessDenied: Kubernetes refused Radar's own
	// identity, such as a ServiceAccount that may not impersonate the
	// caller. Granting the caller more access does not help.
	UncheckedReasonCollectorAccessDenied UncheckedReason = "collector_access_denied"
	// UncheckedReasonCallerAccessDenied: the check needs kinds the caller may
	// not read, so Radar does not answer it for them. Radar's other answers
	// are unaffected.
	UncheckedReasonCallerAccessDenied UncheckedReason = "caller_access_denied"
	// The installation namespace is outside the Helm check by policy.
	UncheckedReasonNamespaceProtected UncheckedReason = "radar_namespace_protected"
	// UncheckedReasonCollectionDisabledByPolicy: the check reads data Radar
	// was configured not to collect (Secrets, with rbac.secretAccess: none),
	// so its own identities never read it. Granting access does not help;
	// whoever runs Radar would have to turn collection back on.
	UncheckedReasonCollectionDisabledByPolicy UncheckedReason = "collection_disabled_by_policy"
)

type BindingType string

const (
	BindingString BindingType = "string"
	BindingInt    BindingType = "int"
	BindingBool   BindingType = "bool"
)

type CELBinding struct {
	Name string
	Type BindingType
}

var CELBindings = []CELBinding{
	{Name: "severity", Type: BindingString},
	{Name: "source", Type: BindingString},
	{Name: "category", Type: BindingString},
	{Name: "category_group", Type: BindingString},
	{Name: "kind", Type: BindingString},
	{Name: "group", Type: BindingString},
	{Name: "ns", Type: BindingString},
	{Name: "name", Type: BindingString},
	{Name: "reason", Type: BindingString},
	{Name: "message", Type: BindingString},
	{Name: "cause", Type: BindingString},
	{Name: "action", Type: BindingString},
	{Name: "remediation_kind", Type: BindingString},
	{Name: "remediation_target", Type: BindingString},
	{Name: "count", Type: BindingInt},
	{Name: "first_seen", Type: BindingInt},
	{Name: "onset_unknown", Type: BindingBool},
	{Name: "onset_coverage_unknown", Type: BindingInt},
	{Name: "resource_created_at", Type: BindingInt},
	{Name: "last_seen", Type: BindingInt},
	{Name: "grouping_scope", Type: BindingString},
	{Name: "restart_count", Type: BindingInt},
	{Name: "last_terminated_reason", Type: BindingString},
	// issue_timing / issue_timing_basis: filter to issues with specific timing evidence.
	// issue_timing == "started_at_resource_creation"        — failing state began during creation/first reconciliation.
	// issue_timing == "started_after_resource_was_healthy"  — a meaningful healthy window preceded the failing state.
	// issue_timing == ""                                    — no confident timing signal.
	// Owner-condition evidence is workload-level, not timing or attribution for
	// this specific reason, and need not share first_seen's active-time anchor.
	{Name: "issue_timing", Type: BindingString},
	{Name: "issue_timing_basis", Type: BindingString},
	{Name: "operation_retry_count", Type: BindingInt},
	{Name: "stuck", Type: BindingBool},
}

// RelatedFindingsGroup carries current findings from one bounded local inventory.
// Absence or an empty list of groups means no enrichment was supplied, not that
// associations or issues are absent. Omitted findings never establish recovery.
type RelatedFindingsGroup struct {
	// AssociatedVia is the association anchor, not the finding subject.
	AssociatedVia Ref `json:"associatedVia"`
	// Kinds is a nonempty finite set of resource kinds selected for assessment.
	// Extent is not used; names, when present, lists the whole set.
	Kinds resourceapi.KindSet `json:"kinds"`
	// Checked counts authorized candidate resource snapshots, not findings or API calls.
	Checked int `json:"checked"`
	// Unknown counts checked snapshots the producer could not assess. A known
	// inactive state is not itself unknown. Checked-Unknown is not a healthy count.
	Unknown int `json:"unknown"`
	// Findings retain their original subjects and IDs; omission is not recovery.
	Findings []Issue `json:"findings,omitempty"`
	// Gaps describe limitations reading the associated inventory; encoded as [] when empty.
	Gaps []resourceapi.Gap `json:"gaps"`
	// Truncated means findings were omitted from output, not that inventory reads failed.
	Truncated bool `json:"truncated,omitempty"`
}

// MarshalJSON keeps the required gaps array non-null for every producer.
func (g RelatedFindingsGroup) MarshalJSON() ([]byte, error) {
	type wire RelatedFindingsGroup
	w := wire(g)
	if w.Gaps == nil {
		w.Gaps = []resourceapi.Gap{}
	}
	return json.Marshal(w)
}
