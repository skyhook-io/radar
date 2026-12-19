import type { IssueSeverity } from './types';
import { BADGE_SEVERITY_COLORS as sev } from '../ui/Badge';
import { NEUTRAL_CHIP_CLASS } from '../ui/CardSection';
import {
  TONE_COMPACT_SURFACE_CLASS,
  TONE_FILL_CLASS,
  TONE_HEADER_BAND_CLASS,
  TONE_RAIL_CLASS,
  TONE_ROW_HOVER_CLASS,
  TONE_SOLID_CLASS,
  TONE_TEXT_CLASS,
  type SeverityTone,
} from '../ui/severity-tone';

// Visual language for the 2-tier Issues severity. critical = red, warning =
// amber. Issues and Checks are different severity axes but must read as one
// product, so the color strings are shared via the tone module; here we only map
// each tier onto its tone. The pill still pulls from the canonical Badge tones
// so it matches every status badge elsewhere.
const ISSUE_SEVERITY_TONE: Record<IssueSeverity, SeverityTone> = {
  critical: 'red',
  warning: 'amber',
};

const byTone = <T,>(toneMap: Record<SeverityTone, T>): Record<IssueSeverity, T> => ({
  critical: toneMap[ISSUE_SEVERITY_TONE.critical],
  warning: toneMap[ISSUE_SEVERITY_TONE.warning],
});

export const ISSUE_SEVERITY_LABEL: Record<IssueSeverity, string> = {
  critical: 'Critical',
  warning: 'Warning',
};

// Pill badge — the loud, explicit severity signal on a row (rendered with `badge-sm`).
export const ISSUE_SEVERITY_BADGE_CLASS: Record<IssueSeverity, string> = {
  critical: sev.error,
  warning: sev.warning,
};

export const ISSUE_SEVERITY_TEXT_CLASS = byTone(TONE_TEXT_CLASS);
export const ISSUE_SEVERITY_FILL_CLASS = byTone(TONE_FILL_CLASS);
export const ISSUE_SEVERITY_RAIL_CLASS = byTone(TONE_RAIL_CLASS);
export const ISSUE_SEVERITY_ROW_HOVER_CLASS = byTone(TONE_ROW_HOVER_CLASS);
export const ISSUE_SEVERITY_SOLID_CLASS = byTone(TONE_SOLID_CLASS);
export const ISSUE_SEVERITY_HEADER_BAND_CLASS = byTone(TONE_HEADER_BAND_CLASS);
export const ISSUE_SEVERITY_COMPACT_SURFACE_CLASS = byTone(TONE_COMPACT_SURFACE_CLASS);

const GROUP_CHIP_EMPHASIS_CLASS = 'inline-flex items-center rounded-md px-2 py-0.5 text-[11px] font-semibold leading-tight bg-theme-elevated text-theme-text-primary ring-1 ring-theme-border-light';

const EMPHASIZED_GROUPS = new Set(['control_plane', 'unknown']);

export function groupBadgeClass(group: string): string {
  return EMPHASIZED_GROUPS.has(group) ? GROUP_CHIP_EMPHASIS_CLASS : NEUTRAL_CHIP_CLASS;
}

// Display labels. The server emits raw snake_case category/group enums (so a
// new category needs no frontend deploy to APPEAR); the UI humanizes for
// display, falling back to title-cased snake_case for anything unmapped.
const CATEGORY_LABEL: Record<string, string> = {
  unschedulable: "Can't be scheduled",
  quota_exceeded: 'Quota exceeded',
  admission_webhook_blocking: 'Admission blocked',
  queue_admission_blocked: 'Queue admission blocked',
  image_pull_failed: 'Image pull failed',
  container_waiting: 'Container waiting',
  init_container_failed: 'Init container failed',
  crashloop: 'Crash loop',
  oom_killed: 'OOM killed',
  liveness_probe_failed: 'Health check failing',
  readiness_failed: 'Not ready for traffic',
  workload_degraded: 'Workload degraded',
  high_restart: 'High restart count',
  pod_evicted: 'Pod evicted',
  device_unhealthy: 'Device unhealthy',
  missing_config_ref: 'Missing reference',
  pdb_blocks_evictions: 'Evictions blocked',
  secret_sync_failed: 'Secret sync failed',
  agent_configuration: 'Agent configuration',
  service_no_endpoints: 'No endpoints',
  service_mixed_backends: 'Mixed Service backends',
  ingress_backend_missing: 'Ingress backend missing',
  ingress_class_missing: 'Ingress class missing',
  load_balancer_pending: 'Load balancer pending',
  gateway_not_ready: 'Gateway not ready',
  gateway_route_invalid: 'Gateway route invalid',
  dns_failure: 'DNS failure',
  network_policy_denied: 'Traffic denied by NetworkPolicy',
  pvc_pending: 'PVC pending',
  pvc_lost: 'PVC lost',
  pv_failed: 'PV failed',
  pvc_resize_failed: 'PVC resize failed',
  volume_mount_failed: 'Volume mount failed',
  volume_access_mode_conflict: 'Volume access conflict',
  volume_faulted: 'Volume faulted',
  volume_degraded: 'Volume degraded',
  backup_failed: 'Backup failed',
  backup_target_unavailable: 'Backup target unavailable',
  backup_stalled: 'Backup not progressing',
  job_failed: 'Job failed',
  cronjob_failed: 'CronJob needs attention',
  batch_run_stopped: 'Run stopped by Kueue',
  rollout_stalled: 'Rollout stalled',
  hpa_limited_or_failed: 'Autoscaling limited',
  pod_resize_failed: 'Pod resize failed',
  rbac_forbidden: 'Permission denied',
  certificate_not_ready: 'Certificate not ready',
  certificate_renewal_failed: 'Certificate renewal failed',
  pod_security_violation: 'Pod Security blocked',
  node_not_ready: 'Node not ready',
  node_fault: 'Node fault',
  node_provisioning_failed: 'Node provisioning failed',
  apiservice_unavailable: 'API extension unavailable',
  crossplane_reconcile_failed: 'Crossplane reconcile failed',
  termination_stuck: 'Stuck terminating',
  operator_condition_failed: 'Controller reports a problem',
  gitops_resource_warning: 'GitOps resource warning',
  gitops_sync_failed: 'GitOps sync failed',
  gitops_render_failed: 'GitOps render failed',
  gitops_spec_invalid: 'GitOps spec invalid',
  gitops_operation_failed: 'GitOps operation failed',
  gitops_out_of_sync: 'GitOps out of sync',
  gitops_health_degraded: 'GitOps health degraded',
  gitops_stale: 'GitOps comparisons stale',
  helm_release_failed: 'Helm release failed',
  webhook_backend_down: 'Webhook backend down',
  control_plane_not_ready: 'Control plane not ready',
  machine_not_ready: 'Machine not ready',
  unknown: 'Unknown',
};

const GROUP_LABEL: Record<string, string> = {
  scheduling: 'Scheduling',
  startup: 'Startup',
  runtime: 'Runtime',
  configuration: 'Configuration',
  networking: 'Networking',
  storage: 'Storage',
  scaling: 'Scaling',
  security: 'Security',
  control_plane: 'Control plane',
  unknown: 'Unknown',
};

function humanize(raw: string): string {
  if (!raw) return '';
  const spaced = raw.replace(/_/g, ' ');
  return spaced.charAt(0).toUpperCase() + spaced.slice(1);
}

export function categoryLabel(category: string): string {
  return CATEGORY_LABEL[category] ?? humanize(category);
}

// Reasons filed under a category whose label names a different operation:
// CNPG archiving, an unanswered scheduled run, and Velero restores and
// rejected specs sit under backup_failed.
const REASON_TITLE: Record<string, string> = {
  NodeCertificateExpiry: 'Node certificates need attention',
  SveltosHelmConflict: 'Helm release claimed by another profile',
  SveltosHelmWouldConflict: 'Dry run: Helm release would conflict',
  SveltosWouldConflict: 'Dry run: resource would conflict',
  SveltosConnectionDown: 'Sveltos cluster unreachable',
  SveltosFeatureFailed: 'Sveltos delivery failed',
  SveltosSummaryFailure: 'Sveltos reconciliation failed',
  SveltosReleaseFailed: 'Sveltos Helm release failed',
  SveltosProfileFailedTarget: 'Sveltos profile failed on target',
  SveltosDriftDetected: 'Sveltos drift not reconciled',
  SveltosClusterFailure: 'Sveltos cluster failure reported',
  SveltosClusterNotReady: 'Sveltos cluster not ready',
  FlaggerCanaryFailed: "Canary rollout failed",
  UpgradePlanInvalid: "Upgrade Plan is not valid",
  InvalidSchedule: 'Scheduling error reported',
  UnparseableSchedule: 'Scheduling error reported',
  UnParseableCronJobSchedule: 'Scheduling error reported',
  UnknownTimeZone: 'Time zone error reported',
  MissSchedule: 'Missed schedule reported',
  TooManyMissedTimes: 'Missed schedules reported',
  CNPGWALArchivingFailing: "WAL archiving failing",
  CNPGLastBackupFailed: "Latest backup failed",
  CNPGScheduleDestinationMissing: "Backup schedule has no destination",
  CNPGInstanceReadinessMismatch: "Instance Pods contradict Cluster readiness",
  CNPGPrimaryLabelMismatch: "Primary Pod label contradicts Cluster status",
  CNPGScheduledRunNoBackup: "No successful backup since a scheduled run",
  BackupPartiallyFailed: 'Backup partially failed',
  BackupValidationFailed: 'Backup rejected by Velero',
  RestoreFailed: 'Restore failed',
  RestorePartiallyFailed: 'Restore partially failed',
  RestoreValidationFailed: 'Restore rejected by Velero',
  ScheduleValidationFailed: 'Schedule rejected by Velero',
  BackupRepositoryNotReady: 'Backup repository not ready',
  VeleroRunStalled: 'Velero run not progressing',
  VeleroServerNotRunning: 'Velero server not running',
  VeleroScheduleLate: 'Velero schedule late',
  VeleroScheduleCannotRun: 'Velero schedule cannot run',
  VeleroScheduleHeld: 'Velero schedule held',
  VeleroScheduleNotValidated: 'Velero schedule not validated',
  VeleroLocationValidationOverdue: 'Storage location validation overdue',
  BackupRepositoryMaintenanceFailed: 'Repository maintenance failing',
  KueueAdmissionCheckRejected: 'Admission check rejected the run',
  KueueClusterQueueInactive: 'ClusterQueue admits nothing',
  KueueClusterQueueMissing: 'ClusterQueue missing',
  KueueLocalQueueMissing: 'LocalQueue missing',
  KueueRequeuingLimitExceeded: 'Kueue stopped retrying the run',
  KueueMaximumExecutionTimeExceeded: 'Run hit its maximum execution time',
  KueueDeactivatedByKueue: 'Kueue withdrew the run',
  KueueResourceUnavailable: 'Queue offers no quota for a requested resource',
  KueueNamespaceNotEligible: "Queue doesn't admit this namespace",
  KueueInvalidWorkload: "Kueue can't admit the run's spec",
  AgentSandboxTemplateNotFound: 'Warm pool template not found',
  AgentSandboxNotReported: 'Controller has not reported on it',
  // kagent (pkg/kagent Reason*): each names what it means for sessions.
  KagentNoPreparedRevision: 'No session can start',
  KagentChangeBlocked: 'Latest change blocked',
  KagentChangeFailed: 'Latest change failed',
  KagentPreparationRetrying: 'Golden build failing, kagent retrying',
  KagentPreparationFailed: 'Sandbox preparation failed',
  KagentWorkerPoolMissing: 'WorkerPool not found',
  KagentNotReady: 'kagent reports it not ready',
  KagentNotReported: 'kagent has not reported on it',
  KagentEgressNotApplied: 'Egress grants not applied',
  KagentModelConfigRejected: 'ModelConfig not accepted',
  KagentAPIKeySecretMissing: 'API key Secret or key missing',
  KagentModelConfigReferenceMissing: 'ModelConfig reference missing',
  KagentToolDiscoveryFailed: 'Tool discovery failed',
};

/** The title a reason has wherever it is shown, when its category's label would name the wrong operation. */
export function issueReasonTitle(reason: string | undefined): string | undefined {
  return reason ? REASON_TITLE[reason] : undefined;
}

/** An issue row's title: its category, unless the reason names it better. */
export function issueTitle(issue: { category: string; reason?: string }): string {
  return issueReasonTitle(issue.reason) || categoryLabel(issue.category);
}

export function groupLabel(group: string): string {
  return GROUP_LABEL[group] ?? humanize(group);
}
