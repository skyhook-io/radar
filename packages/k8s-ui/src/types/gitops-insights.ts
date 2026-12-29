export interface GitOpsInsight {
  summary: GitOpsInsightSummary
  issues?: GitOpsIssue[]
  changes?: GitOpsChange[]
  plan?: GitOpsPlanItem[]
  history?: GitOpsHistoryItem[]
  capabilities?: GitOpsCapabilities
  // Non-fatal reasons the response is incomplete (RBAC short-circuit,
  // controller unreachable, etc.). UI surfaces these so users can tell
  // "no data" from "we couldn't fetch it".
  warnings?: string[]
  partial?: boolean
}

import type { GitOpsTool } from './gitops'
import type { GitOpsHealthMode, GitOpsHealthSource } from './gitops-tree'

// Closed enums mirroring `pkg/gitops/insights/vocab.go`. Keeping the FE
// vocabulary in lockstep with the Go side means switches over these fields
// are exhaustive and wire-contract drift surfaces at compile time instead of
// at runtime as a missing render branch.
export type GitOpsScope = 'operation' | 'resource' | 'condition' | 'tree' | 'lifecycle'

export type GitOpsCategory =
  | 'Synced'
  | 'OutOfSync'
  | 'Degraded'
  | 'Missing'
  | 'Pruned'
  | 'Hook'
  | 'Progressing'
  | 'Reconciling'
  | 'Suspended'
  | 'Unknown'

// How a Drift's field entries were computed. `lastAppliedAnnotation` is the
// built-in path (kubectl.kubernetes.io/last-applied-configuration); `argocd-api`
// means the diff came from a connected Argo CD server's managed-resource diff.
// The `(string & {})` arm keeps the union open: a library consumer may lag the
// backend and receive a source it doesn't recognize — such values MUST render
// with the neutral fallback (no source label), never crash a switch.
export type GitOpsDriftSource = 'lastAppliedAnnotation' | 'argocd-api' | (string & {})

export interface GitOpsInsightSummary {
  tool: GitOpsTool
  kind: string
  namespace: string
  name: string
  sync?: string
  health?: string
  operationPhase?: string
  // Latest operation status message — surfaced inline in the status strip
  // when an operation is in flight or just failed.
  operationMessage?: string
  rawOperationMessage?: string
  source?: string
  targetRevision?: string
  lastRevision?: string
  // Revision(s) deployed by the latest successful marked rollback, set only while
  // effective auto-sync is off. Absence does not mean no rollback happened.
  rollbackRevision?: string
  lastReconcile?: string
  lastApplied?: string
  lastApplyAttempt?: string
  lastDeployed?: string
  // Flux revision chain. pending is absent when either side is unknown or the
  // source is unreadable; absence never means "up to date".
  sourceRevision?: string
  sourceFetchedAt?: string
  appliedRevision?: string
  pending?: boolean
  // Only sent while the latest reconcile succeeded; the next-run estimate
  // is hidden otherwise.
  interval?: string
  objects?: number
  partialReason?: string
  // Human-readable sync mode for the chip in the status strip.
  // Argo: "Manual" | "Auto" | "Auto · prune" | "Auto · self-heal" | "Auto · prune · self-heal"
  // Flux: "Auto" | "Suspended"
  autoSyncMode?: string
  // True when the resource has metadata.deletionTimestamp set. Drives the
  // [Terminating] chip in the title row + disables mutating action buttons.
  // Backend mirrors this guard in pkg/gitops/operations.go so direct API
  // hits also fail with ErrResourceTerminating.
  terminating?: boolean
  // RFC3339 deletion timestamp; used to compute "21d ago" text in the chip
  // tooltip.
  terminationStartedAt?: string
  // Finalizers blocking deletion. When stuck, naming the finalizer points
  // the user at the controller they need to investigate.
  finalizers?: string[]
  // Argo comparison-coverage disclosure: the field exclusions declared in
  // spec.ignoreDifferences that suppress drift from comparison (both Argo's
  // and Radar's). Undefined for Flux roots and Applications without any
  // exclusions. unsupportedRuleCount counts entries Radar does NOT evaluate
  // (jqPathExpressions / managedFieldsManagers rules) — the
  // drift panel may surface fields Argo's own UI suppresses.
  ignoredDifferences?: GitOpsIgnoredDifferences
  // Argo roots: where Argo keeps per-resource health. 'appTree' means the
  // controller's verdicts are not in the Application object and any
  // per-resource health shown is Radar's own read.
  resourceHealthMode?: GitOpsHealthMode
  // The current destination or recorded Argo comparison is elsewhere;
  // Radar derives nothing from same-named local resources.
  remoteDestination?: boolean
  // Per-resource health came from Argo CD's API server: the verdicts shown
  // are Argo's even though the Application object doesn't carry them.
  resourceHealthFromApi?: boolean
  // The controller's API server was asked and didn't answer usefully — why,
  // in the user's words. Only set when the integration is configured.
  resourceHealthApiError?: string
  // The host is still connecting to the controller's API server; ask again
  // shortly.
  resourceHealthApiPending?: boolean
  // The host couldn't reach the controller's API server and is retrying;
  // ask again now and then.
  resourceHealthApiRetrying?: boolean
  // Proactive AppProject sync-window policy evaluated at the response instant
  // for an Argo CD Application. Absent (`undefined`) when the governing
  // AppProject was unreadable, unknown/indeterminate, declared no matching
  // windows, or the cluster Radar predates sync-window evaluation — never
  // interpret absence as "syncs are allowed".
  syncWindow?: GitOpsSyncWindowSummary
  // Authoritative evaluation state for Argo CD AppProject sync windows:
  // 'evaluated' means policy was checked (syncWindow omitted iff no windows matched);
  // 'unknown' means Radar couldn't read AppProject or global-projects config;
  // absent on an Argo Application means an older Radar without evaluation support.
  syncWindowStatus?: 'evaluated' | 'unknown'
  // Optional RFC3339Nano UTC wake-up hint set only when syncWindow is absent
  // (policy indeterminate) yet a readable AppProject has a future full-deny
  // window start. Preserves the nil-syncWindow contract while letting idle UI
  // views refresh when the known freeze begins.
  syncWindowRecheckAt?: string
  // The cluster's Events informer is still completing its initial sync;
  // ask again shortly so Activity events populate once ready.
  rootEventsPending?: boolean
  // Activity-local root Kubernetes events coverage state: 'ok' confirms the
  // backend evaluated root events cleanly; 'pending' | 'denied' | 'unavailable'
  // renders inline inside Activity instead of a page-wide warning banner.
  rootEventsStatus?: 'ok' | 'denied' | 'pending' | 'unavailable'
  // True when notable root events exceeded rootEventsCap.
  rootEventsTruncated?: boolean
  // Selection limit applied when rootEventsTruncated is true.
  rootEventsCap?: number
}

export interface GitOpsSyncWindowSummary {
  // Name of the governing AppProject in status.controllerNamespace.
  project?: string
  // Owning AppProject name(s) that define the active blocking window(s),
  // including inherited globalProjects when different from `project`.
  blockingProjects?: string[]
  // True when matching sync windows currently block automated syncs. Omitted
  // (`false`) within a present summary means auto-sync is allowed by policy
  // (independently of whether auto-sync is enabled on the Application).
  autoBlocked?: boolean
  // True when matching sync windows currently block manual syncs. Omitted
  // (`false`) within a present summary means manual sync is allowed by policy
  // (RBAC, lifecycle, and action permissions are evaluated separately).
  manualBlocked?: boolean
  // True when a matching sync window has an invalid schedule or duration that
  // blocks all syncs until the owning AppProject's configuration is fixed.
  invalidWindow?: boolean
  // RFC3339Nano UTC timestamp of the next verified window state transition
  // (auto or manual permission change) so the UI can refresh across boundaries.
  // Mutually exclusive with `recheckAt`; absent when unbounded or unverified.
  nextChange?: string
  // Verified sync permission state beginning at nextChange.
  nextState?: 'allow' | 'manual_only' | 'deny'
  // RFC3339Nano UTC wake-up hint set instead of `nextChange` when overlapping
  // schedules exhausted the bounded transition search or when an active full
  // deny coexists with an indeterminate sibling window. Does not promise a
  // verified permission change.
  recheckAt?: string
}

export interface GitOpsIgnoredDifferences {
  ruleCount: number
  unsupportedRuleCount: number
  // Sorted unique "Group/Kind" targets ("Kind" for core resources,
  // "group/*" for a group-wide rule that omits kind).
  kinds: string[]
}

export interface GitOpsInsightRef {
  group?: string
  kind: string
  namespace?: string
  name: string
}

export interface GitOpsIssue {
  severity: 'critical' | 'alert' | 'warning' | 'info'
  scope: GitOpsScope
  reason: string
  message: string
  rawMessage?: string
  refs?: GitOpsInsightRef[]
  // Subset of refs identifying Argo CD sync hooks (PreSync or Sync-phase hooks)
  // skipped by "Apply only" sync strategy.
  hookRefs?: GitOpsInsightRef[]
  action?: string
  /** Optional presentation split; action always retains the complete guidance. */
  actionPrimary?: string
  actionSecondaryTitle?: string
  actionSecondary?: string[]
  // Set when syncing would prune every managed
  // resource or take resources over from another Application. Shown as a
  // warning ahead of a failed operation's cause; resource rows defer sync advice to it.
  hazard?: string
  // Plain-English root cause when the message matched a recognized error
  // pattern. Empty for unrecognized messages — UI falls back to the raw message.
  cause?: string
  // Argo retry count parsed from "(retried N times)". 0 = no retry info.
  retryCount?: number
  // True when retry count crossed the "no longer transient" threshold.
  // Drives a stronger visual treatment.
  stuck?: boolean
  // Structured one-click remediation. When present, the failure card renders
  // a contextual action button. Nil when no automated remedy applies — the
  // `action` string still describes the manual path in that case.
  remediation?: GitOpsRemediation
  // Set on resource-scoped issues: 'controller' when the GitOps controller's
  // own per-resource health produced it, 'radar' when Radar's issues engine
  // did because the controller's verdict wasn't available.
  source?: GitOpsHealthSource
}

export type GitOpsRemediationKind = 'create-namespace'

export interface GitOpsRemediation {
  kind: GitOpsRemediationKind
  target?: string
  hint?: string
}

export interface GitOpsChange {
  ref: GitOpsInsightRef
  category: GitOpsCategory
  sync?: string
  health?: string
  // Provenance of `health`; see GitOpsTreeNode.healthSource. `message` holds
  // the health message from whichever source produced `health`.
  healthSource?: GitOpsHealthSource
  healthReason?: string
  healthSeverity?: string
  message?: string
  // Per-resource sync failure message (Argo's status.resources[].syncResult).
  // Distinct from `message` (live health). Empty when sync succeeded.
  syncError?: string
  rawSyncError?: string
  // Sync hook phase: PreSync / PostSync / SyncFail / PostDelete. Empty
  // for non-hook resources.
  hookPhase?: string
  hasDesired: boolean
  hasLive: boolean
  missing?: boolean
  // Structured per-field diff between the desired state (parsed from
  // kubectl.kubernetes.io/last-applied-configuration) and the live spec.
  // Undefined when the diff couldn't be computed (no annotation, SSA-applied
  // resource, Helm-managed). Renderer falls back to the textual explainer
  // when undefined.
  drift?: GitOpsDrift
  // Up to ~5 most recent events involving this resource, newest first.
  // Surfaces the underlying "why is this stuck" cause (ImagePullBackOff,
  // FailedScheduling, FailedMount, webhook denial) inline so the operator
  // doesn't have to drill into the standard resource drawer.
  recentEvents?: GitOpsEventSummary[]
  partial: boolean
  partialNote?: string
  // A Flux source or dependsOn target the root consumes but doesn't manage.
  dependency?: boolean
}

export interface GitOpsDrift {
  entries: GitOpsDriftEntry[]
  source: GitOpsDriftSource
  truncated?: boolean
}

export interface GitOpsDriftEntry {
  path: string // e.g. "spec.disruption.expireAfter"
  op: 'added' | 'removed' | 'changed'
  desired?: string // JSON-encoded
  live?: string // JSON-encoded
}

export interface GitOpsEventSummary {
  type: GitOpsEventType
  reason: string
  message: string
  count?: number
  firstTimestamp?: string // RFC3339
  lastTimestamp: string // RFC3339
  reportingComponent?: string
}

export type GitOpsEventType = 'Normal' | 'Warning'

export interface GitOpsPlanItem {
  ref: GitOpsInsightRef
  phase?: string
  // Explicit sync wave when `waveSet` is true. Because zero values may be
  // omitted on the wire when `waveSet` is true, consumers default
  // `waveSet ? (wave ?? 0) : undefined`.
  wave?: number
  // True when a parseable sync wave was recorded; false/omitted means default wave.
  waveSet?: boolean
  order: number
  hook?: string
  relationship?: string
  status?: string
  // Up to 3 earlier-phase/wave blocker refs that halted execution before this
  // item ran (the SyncWaveBlocked issue holds the full blocker list). Absence
  // does not guarantee execution succeeded (may be omitted or RBAC-withheld).
  blockedBy?: GitOpsInsightRef[]
  notes?: string[]
}

// Git source metadata recorded for a single-Git-source Argo CD sync entry.
// Shared across `/api/applications/.../history` (adjacent Deploys comparison)
// and `/api/gitops/insights/...` (arbitrary Activity comparison).
export interface GitOpsHistoryGit {
  // Repository URL recorded on the history entry's source.
  repoURL: string
  // Source path within repoURL (used by Applications → Deploys).
  path?: string
  // Immediately preceding retained history entry's SHA (exact ID - 1) when both
  // syncs used the same repoURL and path (used by Applications → Deploys).
  previousRevision?: string
  // Current entry's history ID ONLY when `(id - 1, id)` forms a renderable
  // adjacent pair for Applications → Deploys. Absent on ID 0 and after ID gaps
  // even when `renderable` is true.
  historyID?: string
  // True when this single history entry's full 40-hex Git SHA and source
  // settings match the current local single-source Application and can
  // participate in an arbitrary `/sync-diff?previousSyncID=...` comparison.
  renderable?: boolean
}

// Narrowed history entry guaranteed by GitOpsActivityInsightView when invoking
// `renderHistoryDiff` — both `id` and `revision` are non-empty and `git.renderable` is true.
export type GitOpsComparableHistoryItem = GitOpsHistoryItem & {
  id: string
  revision: string
  git: GitOpsHistoryGit
}

export interface GitOpsHistoryItem {
  // Row identifier (producer-dependent): decimal history ID on Argo revision
  // rows; empty on Argo event and current-operation rows; manifest digest or
  // Helm release version on Flux revision rows; condition type on Flux
  // condition rows; legacy event reason mirror on Flux event rows.
  id?: string
  // Kubernetes event reason on `kind === 'event'` rows (populated on Argo and
  // Flux event rows; Argo leaves `id` empty so older UIs never offer Rollback
  // on an event row).
  reason?: string
  revision?: string
  // RFC3339 operation start time (`status.operationState.startedAt`) or Argo
  // history `deployStartedAt`; absent on events and older entries.
  startedAt?: string
  deployedAt?: string
  phase?: string
  message?: string
  rawMessage?: string
  source?: string
  initiatedBy?: string
  // Recorded single-Git-source metadata for Argo revision rows; absent on Flux,
  // multi-source, Helm charts, events, current operations, and older Radars.
  git?: GitOpsHistoryGit
  // Whether an Argo CD history entry has an ID and recorded source(s), independently
  // of auto-sync, lifecycle, in-flight operations and RBAC. Absent where not
  // applicable (current-operation and Flux rows), or not supplied by Radar.
  rollbackable?: boolean
  // Compatibility warning: the current Application or history entry uses plural sources.
  rollbackMultiSourceWarning?: boolean
  // Activity fields: `deployedAt` is the latest time, `firstAt` the first.
  // `runs` holds Flux reconcile count on `kind === 'revision'` rows and K8s
  // event occurrence count on `kind === 'event'` rows.
  firstAt?: string
  runs?: number
  duration?: string
  // Row variant: `'revision'` (Flux), `'event'` (Argo/Flux K8s events),
  // `'condition'` (Flux conditions), or omitted (`undefined`) for Argo recorded
  // sync history entries and the current Argo operation row.
  kind?: 'revision' | 'event' | 'condition'
}

export interface GitOpsCapabilities {
  sync: boolean
  refresh: boolean
  terminate: boolean
  suspend: boolean
  resume: boolean
  syncWithSource: boolean
  selectiveSync: boolean
  rollback: boolean
  // True on an Argo CD Application detail when the Argo CD integration is
  // connected, meaning the full Git-rendered desired-vs-live diff endpoint
  // (/api/argo/applications/{ns}/{name}/resource-diff) can be called for this
  // app's managed resources. Absent/false → offer only the last-applied field
  // diff and (for disconnected Argo apps) the "connect Argo CD" hint.
  argoDiffAvailable?: boolean
  // True when the Argo CD integration has settings saved, even if the live
  // connection is down / the token is rejected. Paired with argoDiffAvailable to
  // tell "not set up" (offer Connect) from "set up but disconnected" (offer
  // Reconnect) — instead of advertising a diff that would fail.
  argoConfigured?: boolean
  // Configured, and the host is still making the first connection; ask
  // again shortly instead of reporting the diff as down.
  argoConnecting?: boolean
  // Configured, the connection failed in a way that may pass on its own, and
  // the host is retrying; ask again now and then.
  argoRetrying?: boolean
  // True on an Argo CD Application detail when the integration is connected,
  // meaning the revision-metadata endpoint can resolve Git commit details
  // (author, message, signature) for this app's deployed revisions.
  revisionMetadataAvailable?: boolean
  unsupportedReason?: string
  warnings?: string[]
}

// Response of GET /api/argo/applications/{ns}/{name}/revision-metadata — the Git
// commit metadata for one deployed revision. Every field is best-effort (varies
// across Argo CD versions); signatureInfo non-empty means a signature was checked.
export interface ArgoRevisionMetadata {
  author?: string
  date?: string
  tags?: string[]
  message?: string
  signatureInfo?: string
}

// Response of GET /api/argo/applications/{ns}/{name}/resource-diff. `desired`
// is the Git-rendered manifest, `live` the normalized cluster state — both YAML
// for the line-by-line view. `fieldEntries` is the same diff structured per
// path for a compact summary; Radars before the list was made non-null send
// null when it is empty. `fieldEntriesTruncated` is set when the list was cut
// at the server's entry cap. `redacted` is set when Secret values were masked
// server-side; `hook` marks Argo sync-hook resources.
export interface GitOpsResourceDiff {
  source: string
  desired: string
  live: string
  fieldEntries: GitOpsResourceDiffFieldEntry[] | null
  fieldEntriesTruncated?: boolean
  redacted: boolean
  hook: boolean
}

export interface GitOpsResourceDiffFieldEntry {
  path: string
  op: 'added' | 'removed' | 'changed'
  desired?: string
  live?: string
}
