import { summarizeSveltosFailure } from '../gitops/sveltos-display'
// Shared Issues identity contract + data shapes for the live-issues queue.
//
// k8s-ui owns these because the Issues queue presentation (IssuesView) is
// host-agnostic: Radar Hub feeds it fleet-resolved grouped issues, and OSS
// Radar feeds a single-cluster ("fleet of one") set. Hosts map their wire
// payloads onto these types; the component renders against them.
//
// Mirrors the grouped Issue model radar emits (internal/issues.GroupIssues →
// /api/issues, and the hub's /api/fleet/issues). IssueResourceRef intentionally
// matches the Checks queue's contract (components/checks/types.ts) and
// radar/pkg/audit.ResourceKey — so Issues and Checks share deep-links rather
// than forking a second convention.

import type { WorkloadHistoryCoverage } from '../../utils/workload-history-notes';

/** Operational severity for live issues — distinct from the Checks 4-tier
 *  posture ladder on purpose (operational urgency vs compliance risk are
 *  separate axes). Matches radar's issues.Severity. */
export type IssueSeverity = 'critical' | 'warning';

/** Ordered worst→least. */
export const ISSUE_SEVERITIES: IssueSeverity[] = ['critical', 'warning'];

export const ISSUE_SEVERITY_RANK: Record<IssueSeverity, number> = {
  critical: 2,
  warning: 1,
};

const ISSUE_SOURCE_RANK: Record<string, number> = {
  scheduling: 4,
  missing_ref: 3,
  condition: 2,
  problem: 1,
};

export function isIssueSeverity(s: string): s is IssueSeverity {
  return s === 'critical' || s === 'warning';
}

/**
 * Canonical resource identity. `group` is '' for the core API group;
 * `namespace` is '' for cluster-scoped resources. `cluster_id` scopes the ref
 * to its source cluster (the hub injects it; single-cluster OSS leaves it
 * undefined). Same shape as Checks' CheckResourceRef so deep-link plumbing is
 * shared.
 */
export interface IssueResourceRef {
  cluster_id?: string;
  // group/namespace are optional to match the Go wire (omitempty): a
  // cluster-scoped or core-group member (Node, a core/v1 object) arrives
  // without them. Consumers default to '' (subjectRef/memberRef do this).
  group?: string;
  kind: string;
  namespace?: string;
  name: string;
}

/** Rollup of the underlying resources folded into a grouped issue, by kind
 *  bucket. Empty for single-resource issues (no fan-out). Mirrors the Go
 *  issues.Affected struct. */
export interface IssueAffected {
  pods?: number;
  workloads?: number;
  services?: number;
  pvcs?: number;
  nodes?: number;
}

export type IssueDiagnosticRole = 'candidate' | 'affected' | 'rollup' | 'context';

export interface IssueDiagnosticIssueRef {
  ref: IssueResourceRef;
  reason?: string;
  category?: string;
  severity?: IssueSeverity;
  /** How many affected resources fold into this linked issue from the root's
   *  perspective (e.g. 5 of a PVC's mounting pods under one Deployment issue).
   *  Absent when the link covers a single resource. */
  count?: number;
}

export type IssueDiagnosticConfidence = 'high' | 'medium' | 'low';

/** Reverse pointer from a symptom issue to the root issue that explains it
 *  (the inverse of diagnostic_context's root→symptom facts). Set only when a
 *  single root is unambiguous. `ref` is the parent subject for display + deep
 *  navigation (thread the issue's cluster_id onto it via memberRef). */
export interface IssueIncidentParent {
  id: string;
  ref: IssueResourceRef;
  category?: string;
  confidence?: IssueDiagnosticConfidence;
  fact_type?: string;
}

export interface IssueDiagnosticFact {
  type: string;
  message?: string;
  /** How certain a cross-subject causal link is. Absent for non-causal facts. */
  confidence?: IssueDiagnosticConfidence;
  refs?: IssueResourceRef[];
  related_issues?: IssueDiagnosticIssueRef[];
}

export interface IssueDiagnosticContext {
  role?: IssueDiagnosticRole;
  facts?: IssueDiagnosticFact[];
}

export type ChaosExperimentState =
  | 'injecting'
  | 'recovering'
  | 'recently_injected'
  | 'selected'
  | 'scheduled';

export interface ChaosExperimentSummary {
  ref: IssueResourceRef;
  state: ChaosExperimentState;
  chaos_kind?: string;
  action?: string;
  mode?: string;
  schedule?: string;
  last_run?: string;
  namespaces?: string[];
  selector?: string;
  duration?: string;
  injected_pods?: number;
  scheduled_by?: IssueResourceRef;
}

export interface ClusterChaosContext {
  experiments: ChaosExperimentSummary[];
  omitted?: number;
  hint?: string;
}

export interface IssueChangeContext {
  changed: boolean;
  what?: string;
  when?: string;
  evidence?: string;
}

export interface IssueRecentChangeField {
  path: string;
  oldValue?: unknown;
  newValue?: unknown;
}

/** Names the caller's access kept out of a list, counted but never named. */
export interface IssueWithheld {
  count: number;
  /** A readreason code; always "user_forbidden" today. */
  reason: string;
}

export interface IssueRunningPreviousValue {
  /** Owners the caller may read, capped at 5. */
  workloads: string[] | null;
  /** Owners left out because the caller may not read them. */
  withheld?: IssueWithheld;
  pods: number;
  keys: string[];
  note: string;
}

export interface IssueRecentChange {
  source?: string;
  kind: string;
  /** Kubernetes API version for an exact, collision-safe resource identity. */
  apiVersion?: string;
  namespace?: string;
  name: string;
  changeType: string;
  summary?: string;
  timestamp: string;
  change_category?: 'spec_config' | 'lifecycle' | 'runtime_status' | string;
  rank_reason?: string;
  /** Ranking hint for workload runtime configuration (including the image), directly referenced ConfigMap data, or Secret writes with likely-stale env readers; not a causal claim. */
  application_configuration_change?: boolean;
  /** Set only on top-level recent_changes in an eligible, unfiltered issues response with complete linkage evidence. */
  not_linked_to_returned_issues?: boolean;
  fields?: IssueRecentChangeField[];
  /** Workloads or Pods this ConfigMap or Secret is referenced by ("Deployment/flagd"), capped at 5.
   *  Direct spec references only; references do not establish runtime use. */
  consumed_by?: string[];
  /** Referencing workloads or Pods left out of consumed_by because the caller may not read them. */
  consumed_by_withheld?: IssueWithheld;
  running_previous_value?: IssueRunningPreviousValue;
  updates_in_window?: number;
  first_update_at?: string;
  /** The timeline event this change was read from; the Timeline opens it with
   *  ?event=<id>. Set only by the per-resource issues endpoint's correlation
   *  and the batched row lookup. Absent on rows read from no single event,
   *  such as native Helm release records. */
  event_id?: string;
}

/** The one change a collapsed issue row names, from the batched row lookup
 *  (GET /api/issues/recent-changes). first_seen and resource_created_at are
 *  the occurrence it was read for: a row shows it only when they match its
 *  own issue's (issueOccurrence), since an issue's id survives recurrence. */
export interface IssueRowChange {
  first_seen?: string;
  resource_created_at?: string;
  change: IssueRecentChange;
}

/** One finalizer removal: a JSON Patch that tests the object UID and the
 *  finalizer at its index before removing it, previewed as dry runs. */
export interface IssueFinalizerRemoval {
  finalizer: string;
  /** patch_resource tool input, with dry_run=true. */
  patch_resource: Record<string, unknown>;
  /** The same patch as a kubectl server-side dry run. */
  kubectl: string;
}

export interface IssueConditionalCleanup {
  /** Lead-in the reader must confirm, e.g. "If victoria-metrics-operator was
   *  uninstalled on purpose (…), remove the finalizer". */
  condition: string;
  /** For agents: when the cleanup may be proposed. */
  agent_guidance: string;
  caution: string;
  removals: IssueFinalizerRemoval[];
}

export interface IssueReviewedAction {
  /** Catalog action ID, e.g. "core/Node/cordon". */
  action_id: string;
  /** The body target the action's preview takes. */
  target: { namespace?: string; name: string };
  /** Evidence codes "<source>:<detail>", e.g. "node_condition:GpuMemWatch=True". */
  evidence: string[];
}

/** "No tracked non-status changes in the window" — the claim is scoped by
 *  window_seconds so a change just outside it can't be misread as absent. */
export interface IssueNoRecentChanges {
  window_seconds: number;
  /** With ?correlate=: absent means the subject and its referenced
   *  ConfigMaps and Secrets were checked, and for an admission issue the
   *  rejecting policy too; 'admission_policy' means only the policy that
   *  rejected the admission request was checked, since the subject's own kind
   *  (a Job, a bare ReplicaSet) isn't tracked. The MCP issues tool never sets
   *  scope, and its marker can rest on the subject's side alone, including
   *  when the admission policy's evidence was unavailable. */
  scope?: 'admission_policy';
}

/**
 * A grouped live issue — one row of the triage queue. Subject (kind/group/
 * namespace/name) is the topmost owner when the rows folded under a workload,
 * else the resource itself; `members` are the folded underlying resources
 * (the fan-out), bounded inline with `members_truncated`. Mirrors the Go
 * issues.Issue after GroupIssues.
 */
export interface Issue {
  id: string;
  severity: IssueSeverity;
  /** Detection channel (problem|missing_ref|scheduling|condition) — an output
   *  label, not the triage axis. */
  source: string;
  /** Symptom taxonomy (image_pull_failed, crashloop, …) — the triage axis. */
  category: string;
  /** Coarse rollup of category (startup|runtime|networking|…). Server-emitted
   *  so the UI never needs its own category→group map. */
  category_group: string;
  /** Subject kind bucket (workload|service|pvc|ingress|node|unknown). */
  grouping_scope: string;

  // Subject identity (the grouped thing). group is omitted for the core API
  // group, namespace for cluster-scoped subjects — both optional to match the
  // wire (radar emits them omitempty).
  cluster_id?: string;
  cluster_name?: string;
  group?: string;
  kind: string;
  namespace?: string;
  name: string;

  reason: string;
  message?: string;
  raw_message?: string;
  /** 'radar' when `message` is Radar's own summary rather than text from
   *  Kubernetes or a controller. Such a message is never shown as raw output;
   *  the server writes a `cause` that stands without it. */
  message_source?: 'radar';
  /** Parsed domain diagnosis: plain-English cause, suggested next step, and
   *  an optional structured one-click fix.
   *  Server-emitted (omitempty); empty for issues without a parser. */
  cause?: string;
  action?: string;
  /** What the suggested or most obvious action could destroy or take over,
   *  such as a GitOps sync that would prune every managed resource. Show it
   *  even when replacing cause or action with other guidance; action also
   *  contains it. Absence means no warning was supplied, not that the action
   *  is safe; older producers omit it. */
  hazard?: string;
  /** Optional presentation split; action always retains the complete guidance. */
  action_primary?: string;
  action_secondary_title?: string;
  action_secondary?: string[];
  remediation_kind?: string;
  remediation_target?: string;
  /** Reviewed resource actions (GET /api/resource-actions) the evidence
   *  supports for this issue. A pointer, not an approval: running one still
   *  takes that action's preview and execute. */
  reviewed_actions?: IssueReviewedAction[];
  /** A cleanup that is right only when its condition holds — never part of
   *  `action`. Shown collapsed, labeled with the condition. */
  conditional_cleanup?: IssueConditionalCleanup;
  /** Controller-operation retry count (e.g. Argo's "(retried N times)") —
   *  distinct from restart_count (pod restarts). stuck = not expected to
   *  self-recover. */
  operation_retry_count?: number;
  stuck?: boolean;
  /** True for an unschedulable pod that explicitly requires a Karpenter NodePool.
   *  Set server-side from a structural pod-spec check (nodeSelector / required
   *  nodeAffinity on karpenter.sh/nodepool), NOT by parsing the scheduler
   *  message. The Issues view uses it to link these — and only these — to the
   *  Capacity / Demand view, so a generic scheduling failure never links. */
  capacity_relevant?: boolean;
  /** Earliest evidence-backed time the issue was active. This may be when Radar
   *  first observed the state rather than exact onset: read as "active at least
   *  since", never as proof of a healthy-duration boundary. */
  first_seen?: string;
  /** Radar can confirm the issue is active, but current cluster evidence does
   *  not establish when the failing state began. */
  onset_unknown?: boolean;
  onset_coverage?: {
    known: number;
    unknown: number;
  };
  /** Kubernetes object creation time. Context and a stable sort fallback only;
   *  it is not evidence that the issue began then. */
  resource_created_at?: string;
  last_seen?: string;
  /** Affected-resource fan-out, EXCLUDING the subject (the row header).
   *  0/omitted for a single-resource issue; e.g. 50 for one Deployment's
   *  50 crashlooping pods. Exposed to API/MCP/CEL consumers, not just here. */
  count?: number;

  affected?: IssueAffected;
  owner?: IssueResourceRef;
  members?: IssueResourceRef[];
  members_truncated?: boolean;
  diagnostic_context?: IssueDiagnosticContext;
  incident_parent?: IssueIncidentParent;
  change_context?: IssueChangeContext;

  // Pod crash context carried from the representative member.
  restart_count?: number;
  last_terminated_reason?: string;
  /** Evidence for a container in an active restart loop (crashloop issues).
   *  Probe failures are observations alongside the restarts, not a cause. */
  restart_loop?: IssueRestartLoop;

  /**
   * Best-effort timing evidence from K8s-native signals. Absent when Radar has
   * no confident signal. This is not a root-cause verdict.
   *
   * "started_at_resource_creation"        — failing state began during resource
   *                                        creation or first reconciliation.
   * "started_after_resource_was_healthy"  — a meaningful healthy window preceded
   *                                        the failing state. Owner-condition
   *                                        evidence is workload-level, not timing
   *                                        or attribution for this specific reason.
   */
  issue_timing?: 'started_at_resource_creation' | 'started_after_resource_was_healthy';
  /** The evidence that determined issue_timing (for auditability). */
  issue_timing_basis?: 'condition' | 'owner_condition' | 'pod_creation' | 'deletion' | 'phase' | 'spec';
  /** Plain-language explanation when timing fields describe different scopes. */
  timing_summary?: string;

  /** Recent non-status changes (spec/config and lifecycle) on this issue's
   *  subject (and, for workload subjects, its referenced ConfigMaps and
   *  Secrets): deterministic evidence, not a causal claim. Set by the MCP
   *  issues tool, and on the one issue a per-resource issues request names
   *  with ?correlate=; never on /api/issues. */
  correlated_changes?: IssueRecentChange[];
  /** Explicit "no tracked changes in the window" evidence. An issue with
   *  NEITHER correlation field was not checked — absence must not be read as
   *  "no changes". Set where correlated_changes is. */
  no_recent_changes?: IssueNoRecentChanges;
  /** The change history in the window was larger than Radar reads, so older
   *  changes weren't read: correlated_changes are leads, not the full history.
   *  With ?correlate= it can be set with no correlated_changes, meaning the
   *  empty list is not complete; the MCP tool sets it only with changes. */
  correlated_changes_incomplete?: boolean;
  /** The window held more changes the caller may see than correlated_changes
   *  lists. Set only with ?correlate=. */
  correlated_changes_more_not_shown?: boolean;
  /** The correlation's window and why an empty answer is not "nothing
   *  changed". Set only with ?correlate=; absent on an older Radar. */
  correlation?: IssueChangeCorrelation;
}

/** Why Radar can't say nothing changed: a read-reason code, or one of the two
 *  reasons specific to change correlation. */
export type IssueCorrelationUnknownReason =
  | 'user_forbidden'
  | 'user_permission_check_failed'
  | 'radar_kind_not_collected'
  | 'radar_namespace_not_collected'
  | 'kind_sync_pending'
  | 'read_error'
  | 'sources_unresolved'
  | 'history_incomplete';

export interface IssueCorrelationUnknown {
  reason: IssueCorrelationUnknownReason;
  /** The kinds the reason concerns. Absent for history_incomplete, and for
   *  sources_unresolved on an admission issue whose message names no policy.
   *  sources_unresolved names the workload kind (its pod template couldn't
   *  be read), both webhook configuration kinds (none declares the webhook)
   *  or ResourceQuota (the named quota is gone). */
  kinds?: { group?: string; kind: string }[];
}

/** Scope of one issue's change correlation (?correlate=). */
export interface IssueChangeCorrelation {
  /** RFC 3339. An hour before first_seen, whether or not the onset is
   *  known, until the read; the 24 hours before the read when the issue has
   *  no first_seen. */
  window_from: string;
  window_to: string;
  /** When this Radar process started recording changes. */
  observed_since?: string;
  /** Set when an empty correlated_changes is not "nothing changed". Listed
   *  changes are still real when it is set. */
  unknown?: IssueCorrelationUnknown;
  /** Set when Radar's held history does not cover the window. */
  history?: WorkloadHistoryCoverage;
}

/** Which occurrence of an issue this is. An issue's id survives resolution and
 *  recurrence, so the id alone can't tell a new occurrence from the old one;
 *  when first_seen is missing, the subject's creation time still tells a
 *  recreated object apart. */
export function issueOccurrence(issue: Pick<Issue, 'first_seen' | 'resource_created_at'>): string {
  return `${instant(issue.first_seen)}|${instant(issue.resource_created_at)}`;
}

// The same moment can arrive written in different time zones, so compare the
// instant, not the text.
function instant(timestamp: string | undefined): string {
  if (!timestamp) return '';
  const ms = Date.parse(timestamp);
  return Number.isFinite(ms) ? String(ms) : timestamp;
}

/** subjectRef builds a deep-linkable ref for an issue's subject — the row's
 *  cluster_id threaded onto its group/kind/namespace/name. */
export function subjectRef(issue: Issue): IssueResourceRef {
  return {
    cluster_id: issue.cluster_id,
    group: issue.group ?? '',
    kind: issue.kind,
    namespace: issue.namespace ?? '',
    name: issue.name,
  };
}

/** memberRef threads the issue's cluster_id onto a member ref (members carry
 *  no cluster_id of their own — every member shares the issue's cluster). */
export function memberRef(issue: Issue, member: IssueResourceRef): IssueResourceRef {
  // Normalize the same wire-omitted optionals subjectRef does: Go's Ref.Group /
  // Ref.Namespace are omitempty, so core-API members (Pods) arrive with group /
  // namespace undefined — left raw they'd interpolate "undefined" into host
  // deep-links / React keys and break callbacks that assume a string.
  return {
    ...member,
    group: member.group ?? '',
    namespace: member.namespace ?? '',
    cluster_id: issue.cluster_id,
  };
}

/**
 * compareIssues is the queue's stable sort order (extracted from IssuesView so
 * it can be unit-tested). Severity first (critical before warning), then
 * direct-blocker source priority, then the evidence-backed active-time anchor —
 * first_seen DESC, deliberately
 * NOT last_seen: last_seen bumps to compose-time on every poll, so sorting by
 * it would reshuffle same-severity rows on each refetch. The remaining keys
 * (cluster → namespace → name → id) are a fully deterministic tiebreak so the
 * order never churns under auto-refresh.
 * JavaScript timestamp comparison is millisecond-precision; sub-millisecond
 * ties fall through to the stable keys below.
 */
export function issueSortAnchor(issue: Issue): string {
  return issue.first_seen ?? issue.resource_created_at ?? '';
}

export function compareIssueSortAnchors(a: Issue, b: Issue): number {
  const ta = Date.parse(issueSortAnchor(a)) || 0;
  const tb = Date.parse(issueSortAnchor(b)) || 0;
  return tb - ta;
}

export function compareIssues(a: Issue, b: Issue): number {
  const r = ISSUE_SEVERITY_RANK[b.severity] - ISSUE_SEVERITY_RANK[a.severity];
  if (r !== 0) return r;
  const sr = (ISSUE_SOURCE_RANK[b.source] ?? 0) - (ISSUE_SOURCE_RANK[a.source] ?? 0);
  if (sr !== 0) return sr;
  const onset = compareIssueSortAnchors(a, b);
  if (onset !== 0) return onset;
  const c = (a.cluster_name ?? '').localeCompare(b.cluster_name ?? '');
  if (c !== 0) return c;
  const ns = (a.namespace ?? '').localeCompare(b.namespace ?? '');
  if (ns !== 0) return ns;
  const nm = a.name.localeCompare(b.name);
  if (nm !== 0) return nm;
  return a.id.localeCompare(b.id);
}

/**
 * normalizeImagePullMessage turns a raw containerd/CRI image-pull error — which
 * is verbose and re-quotes the image ref at every wrapped layer ("Back-off
 * pulling image X: ErrImagePull: rpc error: code = NotFound desc = failed to
 * pull and unpack image X: failed to resolve reference X: X: not found") — into
 * a short headline: cause + the image ref once. Returns null for shapes it
 * doesn't recognize, so the caller falls back to the raw string.
 */
export function normalizeImagePullMessage(raw: string): string | null {
  if (!raw) return null;
  const ref = raw.match(/image "([^"]+)"/)?.[1];
  const lower = raw.toLowerCase();
  let cause: string | null = null;
  if (/not\s*found|manifest\s*unknown|no such (image|manifest)/.test(lower)) cause = 'Image not found';
  else if (/unauthorized|forbidden|denied|\b401\b|\b403\b|authentication required/.test(lower)) cause = 'Not authorized to pull image';
  else if (/no such host|i\/o timeout|\btimeout\b|connection refused|dial tcp/.test(lower)) cause = 'Registry unreachable';
  else if (/toomanyrequests|too many requests|rate limit/.test(lower)) cause = 'Registry rate-limited';
  if (!cause) return null;
  return ref ? `${cause}: ${ref}` : cause;
}

/**
 * issueMessageParts splits an issue's message into the inline headline and the
 * raw secondary detail. For image-pull issues the headline is a normalized
 * one-liner and detail holds the original CRI string; for every other issue the
 * headline IS the (already concise) message and detail is empty — no
 * duplication. Gated on image-pull so a generic "not found" in, say, a
 * missing_config_ref message ('secret "x" not found') is never mislabeled.
 */
export function issueMessageParts(issue: Issue): { headline: string; detail: string } {
  const raw = issue.message ?? '';
  if (issue.reason === 'SveltosResourceConflict') {
    const conflict = raw.match(/^(.*?)A conflict was detected while deploying resource (\w+):\/?([\w.:/-]+?)\. The Sveltos profile currently deploying this resource is another profile\./);
    if (conflict) {
      const [, target, kind, name] = conflict;
      const owners = issue.diagnostic_context?.facts?.filter(fact => fact.type === 'sveltos_conflict_owner').flatMap(fact => fact.refs ?? []);
      const owner = owners?.length === 1 ? owners[0] : undefined;
      const label = owner ? `${owner.kind} ${[owner.namespace, owner.name].filter(Boolean).join('/')}` : 'Another profile';
      return { headline: `${target}${label} already manages ${kind} ${name}.`, detail: raw };
    }
  }
  if (issue.reason?.startsWith('Sveltos')) {
    const summary = summarizeSveltosFailure(raw);
    if (summary !== raw) return { headline: summary, detail: raw };
  }
  const isImagePull = issue.category === 'image_pull_failed' || /ImagePull|ErrImage|InvalidImageName|ImageInspect/i.test(issue.reason ?? '');
  const normalized = isImagePull ? normalizeImagePullMessage(raw) : null;
  if (normalized && normalized !== raw) return { headline: normalized, detail: raw };
  return { headline: raw, detail: '' };
}

export interface IssueProbeFailure {
  last_seen: string;
  message?: string;
}

export interface IssueRestartLoop {
  container: string;
  sidecar?: boolean;
  restart_count: number;
  last_exit_code: number;
  last_reason?: string;
  last_finished_at?: string;
  last_started_at?: string;
  looping_pods?: number;
  workload_pods?: number;
  severity_reason?: string;
  liveness_probe_failure?: IssueProbeFailure;
  readiness_probe_failure?: IssueProbeFailure;
  startup_probe_failure?: IssueProbeFailure;
}

export interface SchedulingBlockerSummary {
  id: string;
  blocker: { kind: 'missing_node_selector'; key: string; value: string };
  severity: IssueSeverity;
  first_seen?: string;
  affected_workloads: number;
}
