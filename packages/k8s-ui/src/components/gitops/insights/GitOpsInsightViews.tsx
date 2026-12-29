import { shortRevisionForCommit, commitURLForRepo, compareSyncURL, gitTreeURL } from '../git-source-links'
import { AlertTriangle, ArrowLeftRight, ArrowUpDown, ChevronDown, ChevronRight, ChevronUp, CircleAlert, Clock3, ExternalLink, GitBranch, GitCompare, Info, Loader2, Plus, RefreshCw, Trash2 } from 'lucide-react'
import { IssueGuidance } from '../../issues/IssueGuidance'
import { PaneLoader } from '../../ui/PaneLoader'
import { clsx } from 'clsx'
import { Fragment, useEffect, useId, useRef, useState, type MouseEvent, type ReactNode } from 'react'
import type { GitOpsChange, GitOpsComparableHistoryItem, GitOpsDrift, GitOpsHistoryItem, GitOpsInsight, GitOpsInsightSummary, GitOpsInsightRef, GitOpsIssue, GitOpsPlanItem, GitOpsRemediation, GitOpsResourceTree, GitOpsSyncWindowSummary, GitOpsTreeNode } from '../../../types'
import { HealthStatusBadge, SyncStatusBadge } from '../GitOpsStatusBadge'
import { formatSyncWindowNextChange } from '../useSyncWindowRefresh'
import { radarHealthNote } from '../health-provenance'
import { SEVERITY_BADGE, SEVERITY_TEXT } from '../../../utils/badge-colors'
import { formatRelativeAgeTime } from '../../../utils/format'
import { Tooltip } from '../../ui/Tooltip'
import { TruncatedText } from '../../ui/TruncatedText'
import { Badge } from '../../ui/Badge'
import { parseInterval } from '../SyncCountdown'
import { RadarUpgradeNote, radarUpgradeNoteText } from '../../ui/RadarUpgradeNote'
import type { RadarUpgradeRequirement } from '../../../types/fetch-error'
import { SearchBox } from '../../ui/SearchBox'
import { FilterPill, type FilterPillTone } from '../../ui/FilterPill'
import { Collapse, CollapseChevron, useDisclosure } from '../../ui/Collapse'
import type { SortDir } from '../../ui/SortableTh'
import { gitOpsInsightResourceKey } from '../detail-helpers'
import {
  changeHealth,
  changeMatchesFacets,
  changeMatchesSearch,
  changeSync,
  compactSource,
  entryTone,
  formatActivityEventHeading,
  formatBlockedByNames,
  gitopsToSeverity,
  healthStatusRank,
  historyRollbackBlockedReason,
  isArgoResourceSyncEligible,
  messageToPhase,
  missingResourceMessage,
  normalizeSyncStatus,
  resourceStatusCounts,
  syncStatusRank,
  type ResourceSortKey,
  type ResourceStatusFacet,
} from './insights-helpers'
import { DriftPanel } from './DriftPanel'
import { TABLE_DENSITY } from '../../ui/table-density'

const RESOURCE_COLUMNS = 'grid-cols-[minmax(0,1fr)_120px_120px_132px] @max-[900px]/gitops-resources:grid-cols-[minmax(0,1fr)_100px_100px_120px]'

interface GitOpsStatusStripProps {
  insight?: GitOpsInsight | null
  loading?: boolean
  // Optional host slot: given the latest revision, render inline Git commit
  // metadata (author, signature) next to the revision SHA. The host wires this
  // to a data loader; when absent, only the SHA is shown.
  renderRevisionMeta?: (revision: string) => ReactNode
}

// Status strip carries the operation chip (when a sync is in flight or
// failed) plus reference metadata. The exact field set depends on the
// resource's lifecycle phase:
//
//   - Healthy / steady states: Source / Revision / Last reconcile / Sync mode
//     answer "what is this app pointing at and when did it last reconcile".
//   - Terminating: those fields become operationally meaningless (the
//     controller has stopped reconciling and "Sync mode: Auto" is a lie
//     during cleanup). Replace with deletion-relevant facts: pending
//     duration, finalizers, and a hint about which controller owns
//     cleanup. Source/Revision still exist on the resource if the user
//     wants to dig — they're available in the YAML view of the standard
//     resource drawer; promoting them here when they don't apply just
//     creates contradictory state on the page.
//
// Health and Sync badges live next to the title in the page header —
// pair them there with identity, not here.
export function GitOpsStatusStrip({ insight, loading, renderRevisionMeta }: GitOpsStatusStripProps) {
  const summary = insight?.summary
  if (loading) {
    return <div className="h-8 animate-pulse border-b border-theme-border bg-theme-base" />
  }
  if (!summary) return null

  if (summary.terminating) {
    return <TerminatingStatusStrip summary={summary} />
  }

  const parts = gitOpsSummaryParts(insight, renderRevisionMeta)
  const healthSummary = buildHealthSummary(insight.changes ?? [])
  return (
    <div className="border-b border-theme-border bg-theme-base px-4 py-2">
      <div className="flex flex-wrap items-center gap-x-4 gap-y-1.5">
        {parts?.operation}
        {parts?.progress}
        <div className="flex min-w-0 flex-1 flex-wrap items-center gap-x-4 gap-y-1 text-[11px] text-theme-text-tertiary">
          {parts?.revision}
          {parts?.timing}
          {healthSummary && (
            <span className={clsx('inline-flex items-baseline gap-1 font-medium', healthSummary.tone)}>
              {healthSummary.text}
            </span>
          )}
        </div>
      </div>
    </div>
  )
}

export function gitOpsSummaryParts(insight: GitOpsInsight | null | undefined, renderRevisionMeta?: GitOpsStatusStripProps['renderRevisionMeta']) {
  const summary = insight?.summary
  if (!summary || summary.terminating) return null

  const operation = liveOperationPhase(summary.operationPhase)
  const revision = summary.lastRevision || summary.targetRevision || ''
  const shortRev = shortRevisionForCommit(revision)
  const commitUrl = revision ? commitURLForRepo(summary.source, revision) : null
  // STUCK belongs with the operation chip — it's a property of the same
  // state ("failed AND won't self-recover"). Co-locating FAILED + STUCK ·
  // RETRIED N× lets the operator scan the whole operational verdict in
  // one glance instead of reading the failure card body to learn whether
  // the controller has given up.
  const operationFailure = (insight.issues ?? []).find(
    (i) => i.severity === 'critical' && i.scope === 'operation' && i.stuck,
  )
  const operationTooltipMessage = summary.rawOperationMessage || summary.operationMessage
  // A source alone only before the first apply: once Flux recorded an applied
  // revision that Radar can't match to the source, the plain revision line stays.
  const fluxChain = summary.tool === 'fluxcd' && !!(summary.appliedRevision || (summary.sourceRevision && !summary.lastRevision))
  const resourceCounts = resourceStatusCounts((insight.changes ?? []).filter(change => !change.dependency))
  const attention = [
    resourceCounts.degraded ? `${resourceCounts.degraded} degraded` : '',
    resourceCounts.missing ? `${resourceCounts.missing} missing` : '',
    resourceCounts.outOfSync ? `${resourceCounts.outOfSync} out of sync` : '',
  ].filter(Boolean).join(' · ')
  return {
    attention,
    operation: (
      <>
        {operation && (
          <Tooltip content={`Last sync operation: ${operation}`} delay={200}>
            <span
              // Pulse only while the operation is actively progressing.
              className={clsx(
                'badge badge-sm font-medium uppercase tracking-wide',
                SEVERITY_BADGE[gitopsToSeverity(operation)],
                isInFlightPhase(operation) && 'animate-pulse',
              )}
            >
              {operation}
            </span>
          </Tooltip>
        )}
        {operationFailure && (
          <Tooltip content="Argo's retry budget is exhausted — the operation won't self-recover, action is required." delay={200}>
            <span className="rounded-sm bg-red-600/90 px-1.5 py-0.5 text-[10px] font-semibold uppercase tracking-wide text-white">
              Stuck · retried {operationFailure.retryCount}×
            </span>
          </Tooltip>
        )}
      </>
    ),
    progress: operation && summary.operationMessage && isInFlightPhase(operation) ? (
      <Tooltip content={operationTooltipMessage} delay={400} wrapperClassName="min-w-0 max-w-[60ch]">
        <span className="block truncate text-[11px] text-theme-text-secondary">{summary.operationMessage}</span>
      </Tooltip>
    ) : null,
    revision: (
      <>
        {fluxChain && <FluxRevisionChain summary={summary} renderRevisionMeta={renderRevisionMeta} />}
        {shortRev && !fluxChain && (
          <span className="inline-flex items-baseline gap-1">
            <span className="shrink-0">Revision:</span>
            {commitUrl ? (
              <Tooltip content={`Open commit ${revision} on the remote`} delay={400}>
                <a
                  href={commitUrl}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="font-mono font-medium text-theme-text-primary underline-offset-2 hover:underline"
                >
                  {shortRev}
                </a>
              </Tooltip>
            ) : (
              <Tooltip content={revision} delay={400}>
                <span className="font-mono font-medium text-theme-text-primary">{shortRev}</span>
              </Tooltip>
            )}
            {revision && renderRevisionMeta?.(revision)}
          </span>
        )}
      </>
    ),
    timing: <SummaryTiming summary={summary} />,
  }
}

function FluxRevisionChain({ summary, renderRevisionMeta }: { summary: GitOpsInsightSummary; renderRevisionMeta?: (revision: string) => ReactNode }) {
  const applied = summary.appliedRevision || ''
  const nextRun = fluxNextRunMinutes(summary)
  const suspended = summary.autoSyncMode === 'Suspended'
  // The estimate is computed from the clock, so re-render each minute while it shows.
  const [, setTick] = useState(0)
  const counting = nextRun !== null
  useEffect(() => {
    if (!counting) return
    const timer = setInterval(() => setTick((t) => t + 1), 60_000)
    return () => clearInterval(timer)
  }, [counting])
  return (
    <span className="inline-flex flex-wrap items-baseline gap-x-1.5 gap-y-1">
      {summary.sourceRevision && (
        <>
          <span className="shrink-0">Source</span>
          <Tooltip content={summary.sourceRevision} delay={400}>
            <span className="font-mono font-medium text-theme-text-primary">{shortFluxRevision(summary.sourceRevision)}</span>
          </Tooltip>
          {summary.sourceFetchedAt && <span>· fetched {formatRelativeAgeTime(summary.sourceFetchedAt)}</span>}
        </>
      )}
      {applied && (
        <>
          {summary.sourceRevision && <span aria-hidden>→</span>}
          <span className="shrink-0">Applied</span>
          <Tooltip content={applied} delay={400}>
            <span className={clsx('font-mono font-medium', summary.pending && !suspended ? SEVERITY_TEXT.warning : 'text-theme-text-primary')}>{appliedLabel(summary)}</span>
          </Tooltip>
          {renderRevisionMeta?.(applied)}
          {nextRun !== null && <span>· next run in ~{nextRun}m</span>}
        </>
      )}
      {summary.objects ? (
        <>
          <span aria-hidden>→</span>
          <span>{summary.objects} objects</span>
        </>
      ) : null}
      {summary.pending && (suspended
        ? <Badge severity="neutral" size="sm">Source is ahead (suspended)</Badge>
        : <Badge severity="warning" size="sm">Pending: source is ahead of the last successful apply</Badge>)}
    </span>
  )
}

// Flux records OCI artifacts as "<tag>@sha256:<digest>"; the chain shows
// the digest's first 7 hex chars, like a Git short SHA.
function shortFluxRevision(revision: string): string {
  const digest = revision.match(/sha256:([0-9a-f]{7,64})/i)
  return digest ? digest[1].slice(0, 7) : shortRevisionForCommit(revision)
}

// A HelmRelease is compared by digest, but people read the chart version.
function appliedLabel(summary: GitOpsInsightSummary): string {
  const applied = summary.appliedRevision || ''
  const short = shortFluxRevision(applied)
  if (summary.kind === 'HelmRelease' && summary.lastRevision && summary.lastRevision !== applied) {
    return `${summary.lastRevision} (${short})`
  }
  return short
}

// fluxNextRunMinutes estimates a Kustomization's next run from its last
// successful apply and interval. The server sends the interval only while the
// latest reconcile succeeded: after a failure Flux retries on other timers.
// HelmRelease history records deploys, not runs.
function fluxNextRunMinutes(summary: GitOpsInsightSummary): number | null {
  if (summary.kind !== 'Kustomization' || summary.autoSyncMode === 'Suspended') return null
  const last = Date.parse(summary.lastApplied || '')
  const attempt = Date.parse(summary.lastApplyAttempt || '')
  if (Number.isFinite(attempt) && !(last >= attempt)) return null
  const seconds = summary.interval ? parseInterval(summary.interval) : null
  if (!Number.isFinite(last) || !seconds) return null
  const remaining = last + seconds * 1000 - Date.now()
  return remaining > 0 ? Math.ceil(remaining / 60000) : null
}

// formatFluxDuration rounds the Go duration Flux records ("984.729484ms",
// "1.102930992s") for display; anything else passes through.
function formatFluxDuration(duration: string): string {
  const match = duration.match(/^(\d+(?:\.\d+)?)(ms|s)$/)
  if (!match) return duration
  const value = Number(match[1])
  return match[2] === 'ms' ? `${Math.round(value)}ms` : `${value.toFixed(1)}s`
}

// buildHealthSummary turns the per-resource Changes list into a one-line
// "did everything come up?" summary. All-healthy reads green and explicit
// ("4/4 resources healthy"); mixed states list the unhealthy buckets so
// the user sees at a glance what didn't make it.
function buildHealthSummary(allChanges: GitOpsChange[]): { text: string; tone: string } | null {
  // Dependencies are consumed, not deployed, so they don't count toward
  // "did everything come up"; a failing one has its own Issue.
  const changes = allChanges.filter((c) => !c.dependency)
  if (changes.length === 0) return null
  let healthy = 0
  let degraded = 0
  let missing = 0
  let outOfSync = 0
  let other = 0
  for (const c of changes) {
    // Count HEALTH, not sync — a Synced resource can still be Degraded, so check
    // degraded/missing FIRST and never let a Synced sync-state mask it. A Synced
    // resource with no assessed health (ConfigMaps etc.) still reads as fine.
    if (c.missing) missing++
    else if (c.health === 'Degraded' || c.category === 'Degraded') degraded++
    else if (c.health === 'Missing' || c.category === 'Missing') missing++
    else if (c.health === 'Healthy' || c.category === 'Synced') healthy++
    else if (c.category === 'OutOfSync') outOfSync++
    else other++
  }
  const total = changes.length
  if (healthy === total) {
    return { text: `✓ ${total}/${total} resources healthy`, tone: 'text-emerald-500' }
  }
  const parts: string[] = []
  if (degraded > 0) parts.push(`${degraded} Degraded`)
  if (missing > 0) parts.push(`${missing} Missing`)
  if (outOfSync > 0) parts.push(`${outOfSync} out of sync`)
  if (healthy > 0) parts.push(`${healthy} healthy`)
  if (other > 0) parts.push(`${other} other`)
  return { text: parts.join(' · '), tone: 'text-amber-500' }
}

// TerminatingStatusStrip swaps the regular metadata for deletion-relevant
// facts (pending duration, finalizers). Source/Revision move behind a
// disclosure — still available for forensics but not noise during deletion.
function TerminatingStatusStrip({ summary }: { summary: NonNullable<GitOpsInsight['summary']> }) {
  const [showHistorical, setShowHistorical] = useState(false)
  const pending = formatRelativeAgeTime(summary.terminationStartedAt) || 'recently'
  const finalizers = summary.finalizers ?? []
  return (
    <div className="border-b border-orange-500/20 bg-orange-500/[0.04] px-4 py-2">
      <div className="flex flex-wrap items-center gap-x-4 gap-y-1.5">
        <div className="flex min-w-0 flex-1 flex-wrap items-center gap-x-4 gap-y-1 text-[11px] text-theme-text-tertiary">
          <MetaFact label="Pending deletion" value={pending} />
          {finalizers.length > 0 && (
            <MetaFact label="Finalizers" value={finalizers.join(', ')} mono />
          )}
        </div>
        <button
          type="button"
          onClick={() => setShowHistorical((v) => !v)}
          className="shrink-0 text-[11px] text-theme-text-tertiary transition-colors hover:text-theme-text-secondary"
        >
          {showHistorical ? '− Hide pre-deletion metadata' : '+ Show pre-deletion metadata'}
        </button>
      </div>
      <Collapse open={showHistorical}>
        <div className="mt-2 flex min-w-0 flex-wrap items-center gap-x-4 gap-y-1 border-t border-theme-border/40 pt-2 text-[11px] text-theme-text-tertiary">
          {summary.source && <MetaFact label="Source" value={summary.source} />}
          {(summary.lastRevision || summary.targetRevision) && (
            <MetaFact label="Revision" value={summary.lastRevision || summary.targetRevision || '-'} mono />
          )}
          <SummaryTiming summary={summary} />
          {summary.autoSyncMode && <MetaFact label="Sync mode" value={summary.autoSyncMode === 'Manual' ? 'Auto-sync off' : summary.autoSyncMode} />}
        </div>
      </Collapse>
    </div>
  )
}

function SummaryTiming({ summary }: { summary: NonNullable<GitOpsInsight['summary']> }) {
  let label: string
  let timestamp: string | undefined
  let description: string
  if (summary.tool === 'fluxcd' && summary.kind === 'Kustomization' && summary.lastApplied) {
    label = 'Last applied'
    timestamp = summary.lastApplied
    description = 'Latest successful apply recorded by Flux, including routine re-applies with no changes.'
  } else if (summary.tool === 'fluxcd' && summary.kind === 'Kustomization') {
    label = 'Last apply attempt'
    timestamp = summary.lastApplyAttempt
    description = 'Latest apply attempt recorded by Flux. It did not succeed. Failures before apply may not add a history entry.'
  } else if (summary.tool === 'fluxcd' && summary.kind === 'HelmRelease') {
    label = 'Last deployed'
    timestamp = summary.lastRevision ? summary.lastDeployed : undefined
    description = 'Deployment time of the currently deployed Helm release.'
  } else if (summary.tool === 'argocd' && summary.kind === 'Application') {
    label = 'Last checked'
    timestamp = summary.lastReconcile
    description = 'When Argo CD last compared the application with Git. This is not its deployment or commit date.'
  } else {
    return null
  }
  if (!timestamp || !Number.isFinite(Date.parse(timestamp))) return null
  return <MetaFact label={label} value={formatRelativeAgeTime(timestamp)} tooltip={`${description} ${new Date(timestamp).toLocaleString()}`} />
}

function isInFlightPhase(phase: string): boolean {
  const p = phase.toLowerCase()
  return p.includes('running') || p.includes('terminat') || p.includes('progress') || p.includes('reconcil')
}

// Show the operation chip only for phases the operator needs to *act on*.
// "Succeeded" + "Idle" are calm steady states — surfacing them in always-on
// chrome adds noise (and reads contradictorily when the app is OutOfSync but
// the *last* sync technically succeeded). Failure + in-flight phases get
// surfaced because they imply work happening or stuck.
function liveOperationPhase(phase?: string): string | null {
  if (!phase) return null
  const p = phase.toLowerCase()
  if (p === 'succeeded' || p === 'idle' || p === '') return null
  return phase
}

function MetaFact({ label, value, mono = false, tooltip }: { label: string; value: string; mono?: boolean; tooltip?: string }) {
  // inline-flex so each fact sizes to content; flex-wrap on the parent
  // handles row breaks. max-w-full guards the pathological "value wider
  // than viewport" case where truncate + tooltip take over.
  return (
    <span className="inline-flex min-w-0 max-w-full items-baseline gap-1">
      <span className="shrink-0">{label}:</span>
      <Tooltip content={tooltip ?? value} delay={400} wrapperClassName="min-w-0">
        <span className={clsx('block truncate font-medium text-theme-text-primary', mono && 'font-mono')}>{value}</span>
      </Tooltip>
    </span>
  )
}

// GitOpsIssuesBand renders top-of-page issues with three render paths:
// lifecycle banner > critical operation failure (GitOpsFailureCard) >
// stacked alert rows for everything else. When `terminating` is true,
// the non-lifecycle paths fold into a default-collapsed disclosure since
// pre-deletion operation failures are forensic-only — the controller
// stopped reconciling once deletion started.
const GENERIC_ARGO_OP_FAILURE_RE = /^one or more synchronization tasks completed unsuccessfully(?:\s*\(retried \d+ times\))?\.?$/i

function isGenericArgoOpFailure(issue: GitOpsIssue): boolean {
  if (issue.cause || issue.remediation || issue.refs?.length) return false
  return GENERIC_ARGO_OP_FAILURE_RE.test((issue.message || '').trim())
}

const GENERIC_WAVE_BLOCKER_REASONS = new Set(['Degraded', 'Missing', 'Error', 'Failed', 'Unhealthy'])

export function GitOpsIssuesBand({
  issues,
  plan,
  syncWindow,
  onSelectIssue,
  onRemediate,
  remediationPending,
  terminating,
}: {
  issues?: GitOpsIssue[] | null
  plan?: GitOpsPlanItem[] | null
  syncWindow?: GitOpsSyncWindowSummary | null
  onSelectIssue?: (issue: GitOpsIssue) => void
  onRemediate?: (remediation: GitOpsRemediation) => void
  remediationPending?: boolean
  terminating?: boolean
}) {
  const list = issues ?? []
  if (list.length === 0) return null
  const lifecycle = list.find((i) => i.scope === 'lifecycle')
  const nonLifecycle = lifecycle ? list.filter((i) => i !== lifecycle) : list
  const rawOperationFailure = nonLifecycle.find((i) => i.severity === 'critical' && i.scope === 'operation')
  const afterOpFailure = rawOperationFailure ? nonLifecycle.filter((i) => i !== rawOperationFailure) : nonLifecycle
  const waveBlocked = afterOpFailure.find((i) => i.reason === 'SyncWaveBlocked')
  // When Argo's operation failure is only its generic boilerplate wrapper and
  // we have a confident SyncWaveBlocked diagnosis, fold the causal diagnosis
  // into the primary red failure card so operators get one clear narrative and
  // direct blocker navigation instead of two competing banners.
  const foldWaveIntoFailureCard = !!(rawOperationFailure && waveBlocked && isGenericArgoOpFailure(rawOperationFailure))
  const operationFailure: GitOpsIssue | undefined = foldWaveIntoFailureCard
    ? {
        ...rawOperationFailure!,
        reason: waveBlocked!.reason,
        message: waveBlocked!.message,
        cause: waveBlocked!.cause || undefined,
        action: waveBlocked!.action || rawOperationFailure!.action,
        actionPrimary: waveBlocked!.actionPrimary,
        actionSecondary: waveBlocked!.actionSecondary,
        actionSecondaryTitle: waveBlocked!.actionSecondaryTitle,
        refs: waveBlocked!.refs,
        hazard: rawOperationFailure!.hazard || waveBlocked!.hazard,
        rawMessage: rawOperationFailure!.rawMessage || rawOperationFailure!.message,
      }
    : rawOperationFailure
  const waveBlockerKeys = waveBlocked?.refs?.length
    ? new Set(waveBlocked.refs.map(gitOpsInsightResourceKey))
    : null
  const blockedPlanKeys = waveBlocked && plan?.length
    ? new Set(plan.filter((item) => item.blockedBy && item.blockedBy.length > 0).map((item) => gitOpsInsightResourceKey(item.ref)))
    : null
  const rawOthers = (foldWaveIntoFailureCard
    ? afterOpFailure.filter((i) => i !== waveBlocked)
    : afterOpFailure
  ).filter((i) => {
    // When SyncWaveBlocked already names the failed blocker and waiting waves,
    // hide generic derivative per-resource symptoms (Degraded/Missing with no
    // independent cause or remediation) for those exact refs so operators don't
    // see a redundant "Degraded Job … / +N more" red band underneath, while
    // preserving distinct diagnoses like ImagePullBackOff or CrashLoopBackOff.
    // Filtered in the UI (post-RBAC) so restricted callers who don't receive
    // SyncWaveBlocked still see any per-resource issues they can read.
    if (!waveBlocked || i.scope !== 'resource' || i.refs?.length !== 1) return true
    if (i.cause || i.remediation) return true
    const key = gitOpsInsightResourceKey(i.refs[0]!)
    if (GENERIC_WAVE_BLOCKER_REASONS.has(i.reason) && waveBlockerKeys?.has(key)) return false
    if (i.reason === 'Missing' && blockedPlanKeys?.has(key)) return false
    return true
  })
  // Promote SyncWaveBlocked ahead of per-resource symptom issues (Degraded/Missing)
  // so wave causality stays visible instead of hiding behind "+N more", without
  // displacing independent application/operation conditions (e.g. InvalidSpecError).
  const waveBlockedIdx = rawOthers.findIndex((i) => i.reason === 'SyncWaveBlocked')
  const firstResourceIdx = rawOthers.findIndex((i) => i.scope === 'resource')
  const others = waveBlockedIdx > firstResourceIdx && firstResourceIdx >= 0
    ? [
        ...rawOthers.slice(0, firstResourceIdx),
        rawOthers[waveBlockedIdx]!,
        ...rawOthers.slice(firstResourceIdx, waveBlockedIdx),
        ...rawOthers.slice(waveBlockedIdx + 1),
      ]
    : rawOthers
  const showHistoricalCollapsed = terminating && (operationFailure || others.length > 0)
  return (
    <div className="border-b border-theme-border">
      {lifecycle && <GitOpsLifecycleBanner issue={lifecycle} />}
      {showHistoricalCollapsed ? (
        <GitOpsHistoricalIssuesDisclosure operationFailure={operationFailure} others={others} syncWindow={syncWindow} onSelectIssue={onSelectIssue} onRemediate={onRemediate} remediationPending={remediationPending} />
      ) : (
        <>
          {operationFailure && <GitOpsFailureCard issue={operationFailure} emptyRenderGuardShown={others[0]?.reason === 'AutoSyncBlockedEmpty'} syncWindow={syncWindow} onSelect={onSelectIssue} onRemediate={onRemediate} remediationPending={remediationPending} />}
          {others.length > 0 && <GitOpsCompactIssueStack issues={others} syncWindow={syncWindow} onSelectIssue={onSelectIssue} />}
        </>
      )}
    </div>
  )
}

// GitOpsLifecycleBanner promotes the lifecycle Issue (resource pending
// deletion) above all other issues with a distinct orange treatment that
// matches the [Terminating] chip in the title row. Nothing else on the
// page should dominate when the resource is being deleted.
function GitOpsLifecycleBanner({ issue }: { issue: GitOpsIssue }) {
  return (
    <div className="border-b border-orange-500/30 bg-orange-500/[0.08] px-4 py-3">
      <div className="flex items-start gap-3">
        <Trash2 className="mt-0.5 h-4 w-4 shrink-0 text-orange-400" />
        <div className="min-w-0 flex-1">
          <div className="flex items-baseline gap-2">
            <h3 className="text-sm font-semibold text-orange-300">{issue.reason}</h3>
            <span className="text-[10px] uppercase tracking-wide text-orange-400/70">Lifecycle</span>
          </div>
          <p className="mt-1 text-[13px] text-theme-text-secondary">{issue.message}</p>
          {issue.cause && <p className="mt-1 text-[12px] text-orange-300/90">{issue.cause}</p>}
          <IssueNextStep issue={issue} className="mt-1" />
        </div>
      </div>
    </div>
  )
}

// GitOpsHistoricalIssuesDisclosure wraps the regular issue rendering in a
// collapsible disclosure when the resource is Terminating. Default
// collapsed because pre-deletion failures are forensic context, not
// actionable. Counts the issues so the operator can see at a glance how
// many were active before deletion was initiated.
function GitOpsHistoricalIssuesDisclosure({
  operationFailure,
  others,
  syncWindow,
  onSelectIssue,
  onRemediate,
  remediationPending,
}: {
  operationFailure?: GitOpsIssue
  others: GitOpsIssue[]
  syncWindow?: GitOpsSyncWindowSummary | null
  onSelectIssue?: (issue: GitOpsIssue) => void
  onRemediate?: (remediation: GitOpsRemediation) => void
  remediationPending?: boolean
}) {
  const [expanded, setExpanded] = useState(false)
  const total = (operationFailure ? 1 : 0) + others.length
  if (total === 0) return null
  return (
    <div className="border-b border-theme-border bg-theme-surface/40">
      <button
        type="button"
        onClick={() => setExpanded((v) => !v)}
        className="flex w-full items-center justify-between px-4 py-2 text-left transition-colors hover:bg-theme-hover/40"
        aria-expanded={expanded}
      >
        <div className="flex items-center gap-2">
          <CollapseChevron open={expanded} className="h-3.5 w-3.5" />
          <span className="text-[12px] font-medium text-theme-text-secondary">
            Pre-deletion issues ({total})
          </span>
          <span className="text-[11px] text-theme-text-tertiary">
            captured before deletion was initiated — forensic context, not actionable
          </span>
        </div>
      </button>
      <Collapse open={expanded}>
        <div className="border-t border-theme-border">
          {operationFailure && <GitOpsFailureCard issue={operationFailure} emptyRenderGuardShown={others[0]?.reason === 'AutoSyncBlockedEmpty'} syncWindow={syncWindow} onSelect={onSelectIssue} onRemediate={onRemediate} remediationPending={remediationPending} />}
          {others.length > 0 && <GitOpsCompactIssueStack issues={others} syncWindow={syncWindow} onSelectIssue={onSelectIssue} />}
        </div>
      </Collapse>
    </div>
  )
}

// Structured failure card. One unit, owns the failure narrative end-to-end:
// title (parsed cause when recognized, falls back to raw reason), sync
// hazard, cause, next step, affected resource, retry posture, raw controller
// error in a collapsed details.
function GitOpsFailureCard({
  issue,
  emptyRenderGuardShown,
  syncWindow,
  onSelect,
  onRemediate,
  remediationPending,
}: {
  issue: GitOpsIssue
  emptyRenderGuardShown: boolean
  syncWindow?: GitOpsSyncWindowSummary | null
  onSelect?: (issue: GitOpsIssue) => void
  // onRemediate fires when the contextual fix button is clicked. The host
  // app (web/) dispatches on issue.remediation.kind to run the right
  // mutation (create namespace, etc.). Undefined → button is hidden.
  onRemediate?: (remediation: GitOpsRemediation) => void
  remediationPending?: boolean
}) {
  const [showRaw, setShowRaw] = useState(false)
  const stuck = !!issue.stuck
  const ref = issue.refs?.[0]
  const rawControllerMessage = issue.rawMessage || issue.message
  const rawControllerLabel = issue.rawMessage ? 'raw controller error' : 'controller message'
  // Title prioritizes the parsed cause's first sentence. Without parsing we
  // get the bare phase ("Failed") which alone tells the user nothing — fall
  // back to the first sentence of the raw message in that case so something
  // useful is always at title weight.
  const isWaveFailure = issue.reason === 'SyncWaveBlocked'
  const reasonLabel = issueReasonLabel(issue.reason)
  const title = isWaveFailure
    ? firstSentence(issue.message) || reasonLabel
    : issue.cause
      ? firstSentence(issue.cause)
      : firstSentence(issue.message) || reasonLabel
  const titleRawReason = title === reasonLabel && reasonLabel !== issue.reason ? issue.reason : undefined
  // The body sentence is the parsed cause's full text minus the first
  // sentence (which is in the title), or the rest of the message if we
  // didn't recognize the pattern. Either way the operator gets one
  // meaningful sentence at body weight, not a tempfile path prefix.
  const body = isWaveFailure
    ? (issue.cause || remainderAfterFirstSentence(issue.message))
    : issue.cause
      ? remainderAfterFirstSentence(issue.cause)
      : remainderAfterFirstSentence(issue.message)
  return (
    <div
      className={clsx(
        'border-b border-theme-border px-4 py-3',
        stuck ? 'bg-red-500/15 dark:bg-red-500/15' : 'bg-red-500/[0.06]',
      )}
    >
      <div className="flex items-start gap-3">
        <CircleAlert className={clsx('mt-0.5 h-4 w-4 shrink-0', stuck ? 'text-red-700 dark:text-red-300' : 'text-red-600 dark:text-red-400')} />
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-baseline gap-x-2 gap-y-1">
            <h3 title={titleRawReason} className={clsx('text-sm font-semibold', stuck ? 'text-red-700 dark:text-red-200' : 'text-red-600 dark:text-red-300')}>{title}</h3>
            {/* Low-key retry count for non-stuck failures so the operator
                knows whether to wait or dig. Stuck failures get the
                prominent FAILED · STUCK chip in the status strip instead. */}
            {!stuck && issue.retryCount && issue.retryCount > 0 && (
              <span className="text-[11px] text-theme-text-tertiary">retried {issue.retryCount}×</span>
            )}
          </div>
          {/* Ahead of the body: a cause can end in its own sync advice
              ("so Argo creates it on sync"), which the hazard overrides. */}
          {issue.hazard && (
            <div className={clsx('mt-2 flex items-start gap-1.5 rounded border px-2 py-1.5 text-[12px] font-medium', SEVERITY_BADGE.warning)}>
              <AlertTriangle className="mt-0.5 h-3.5 w-3.5 shrink-0" />
              <p className="min-w-0">{emptyRenderGuardShown ? 'See the empty-render guard below before syncing.' : issue.hazard}</p>
            </div>
          )}
          {body && <p className="mt-1 text-[13px] text-theme-text-secondary">{body}</p>}
          <IssueNextStep issue={issue} className="mt-1" />
          {ref && (
            <dl className="mt-2 flex flex-wrap gap-x-5 gap-y-1 text-[12px]">
              <div className="flex gap-1.5">
                <dt className="text-theme-text-tertiary">{isWaveFailure ? 'Blocked by' : 'Affected'}</dt>
                <dd className="font-medium text-theme-text-primary">
                  {ref.kind} · <span className="font-mono">{ref.name}</span>
                  {(issue.refs?.length ?? 0) > 1 && (
                    <span className="ml-1 font-normal text-theme-text-tertiary">
                      (+{(issue.refs!.length - 1)} more)
                    </span>
                  )}
                </dd>
              </div>
            </dl>
          )}
          <div className="mt-2 flex flex-wrap items-center gap-3">
            {/* Remediation button — primary contextual action when the parser
                recognized a fix pattern. Placed first so the operator's eye
                lands on the action, not the diagnostic affordances below. */}
            {issue.remediation && onRemediate && (
              <RemediationButton
                remediation={issue.remediation}
                pending={!!remediationPending}
                syncWindowBlocked={!!syncWindow?.manualBlocked}
                onClick={() => onRemediate(issue.remediation!)}
              />
            )}
            {onSelect && ref && (
              <button
                type="button"
                onClick={() => onSelect(issue)}
                className="inline-flex items-center gap-1 rounded border border-red-500/40 bg-theme-base px-2 py-1 text-[11px] font-medium text-red-700 hover:bg-red-500/10 dark:text-red-300"
              >
                {isWaveFailure ? 'Inspect blocker' : 'View affected resource'} <ChevronRight className="h-3 w-3" />
              </button>
            )}
            <button
              type="button"
              onClick={() => setShowRaw((v) => !v)}
              className="inline-flex items-center gap-1 text-[11px] text-theme-text-tertiary transition-colors hover:text-theme-text-secondary"
            >
              <CollapseChevron open={showRaw} className="h-3 w-3" />
              {showRaw ? `Hide ${rawControllerLabel}` : `Show ${rawControllerLabel}`}
            </button>
          </div>
          {issue.remediation && onRemediate && syncWindow?.manualBlocked && (
            <p className="mt-1.5 text-[11px] text-warning-text">
              {syncWindow.invalidWindow
                ? 'Creates the namespace, then submits a sync — Argo CD may hold it until a project admin fixes the AppProject, or run it immediately on controllers that don\'t enforce manual sync windows.'
                : 'Creates the namespace, then submits a sync — Argo CD may hold it until the window opens, or run it immediately on controllers that don\'t enforce manual sync windows.'}
            </p>
          )}
          <Collapse open={showRaw}>
            <pre className="mt-2 max-h-48 overflow-auto whitespace-pre-wrap break-all rounded border border-theme-border bg-theme-well px-3 py-2 font-mono text-[11px] text-theme-text-secondary">
              {rawControllerMessage}
            </pre>
          </Collapse>
        </div>
      </div>
    </div>
  )
}

// RemediationButton renders the right copy + icon for a known remediation
// kind. New kinds added to vocab.RemediationKind must add a case here or
// the button silently falls through to a generic "Apply suggested fix"
// label that the operator can't trust — we want every contextual action
// to read specifically.
function RemediationButton({
  remediation,
  pending,
  syncWindowBlocked = false,
  onClick,
}: {
  remediation: GitOpsRemediation
  pending: boolean
  syncWindowBlocked?: boolean
  onClick: () => void
}) {
  let label = 'Apply suggested fix'
  let Icon: typeof Plus = Plus
  if (remediation.kind === 'create-namespace' && remediation.target) {
    label = syncWindowBlocked
      ? `Create namespace ${remediation.target} & submit sync`
      : `Create namespace ${remediation.target}`
    Icon = Plus
  }
  const button = (
    // Primary-blue, not red: the failure card itself is the "diagnosis red"
    // surface; the action button is *constructive* (creating a namespace,
    // applying a fix). Red on a button reads as destructive ("Terminate",
    // "Delete") and would make operators hesitate before clicking a safe fix.
    <button
      type="button"
      onClick={onClick}
      disabled={pending}
      className="btn-brand inline-flex items-center gap-1.5 rounded-md px-2.5 py-1 text-[11px] font-semibold shadow-sm transition-colors disabled:cursor-not-allowed disabled:opacity-60"
    >
      {pending ? <Loader2 className="h-3 w-3 animate-spin" /> : <Icon className="h-3 w-3" />}
      {pending ? 'Applying…' : label}
    </button>
  )
  return remediation.hint ? <Tooltip content={remediation.hint} delay={300}>{button}</Tooltip> : button
}

// Compact stack for non-failure issues. Split out from the failure-card
// path so the rich card can own the top slot without inheriting the
// "+N more" expand mechanic.
//
// If the headline issue has a resource ref and onSelectIssue is wired,
// clicking jumps directly to the resource in Changes — the expand
// affordance is only useful when there's metadata behind the headline.
function refText(ref: GitOpsInsightRef | undefined): string {
  if (!ref) return ''
  return `${ref.kind} ${ref.name}`
}

const ISSUE_REASON_LABELS: Record<string, string> = {
  // Radar GitOps insights
  SyncWindowBlocked: 'Sync window blocked',
  SyncWaveBlocked: 'Sync wave blocked',
  AutoSyncBlockedEmpty: 'Auto-sync blocked',
  StuckDriftLoop: 'Stuck drift loop',
  ManualDrift: 'Manual drift',
  SelfHealDisabled: 'Self-heal disabled',
  RolledBack: 'Rolled back',
  RollbackRevisionMismatch: 'Rollback revision mismatch',
  DegradedResources: 'Degraded resources',
  PossibleCause: 'Possible cause',
  // Argo CD conditions
  ComparisonError: 'Comparison error',
  InvalidSpecError: 'Invalid spec',
  SyncError: 'Sync error',
  SharedResourceWarning: 'Shared resource',
  OrphanedResourceWarning: 'Orphaned resources',
  RepeatedResourceWarning: 'Repeated resource',
  ExcludedResourceWarning: 'Excluded resource',
  // Flux conditions
  SourceNotReady: 'Source not ready',
  DependencyNotReady: 'Dependency not ready',
  ArtifactFailed: 'Artifact failed',
  ChartNotReady: 'Chart not ready',
  BuildFailed: 'Build failed',
  HealthCheckFailed: 'Health check failed',
  InstallFailed: 'Install failed',
  UpgradeFailed: 'Upgrade failed',
  TestFailed: 'Test failed',
}

function issueReasonLabel(reason: string): string {
  return ISSUE_REASON_LABELS[reason] ?? reason
}

function stripDuplicateReasonPrefix(label: string, message: string, stripBareSpace = false): string {
  if (message.startsWith(`${label}: `)) return message.slice(label.length + 2)
  if (stripBareSpace && message.startsWith(`${label} `)) return message.slice(label.length + 1)
  return message
}

const SYNC_WINDOW_UTC_RE = /\b\d{2}:\d{2} UTC \(\d{4}-\d{2}-\d{2}\)/

function localizeSyncWindowMessage(
  reason: string,
  message: string,
  localChange: { local: string; relative: string } | null,
): { text: string; localizedInline: boolean } {
  if (reason !== 'SyncWindowBlocked' || !localChange || !SYNC_WINDOW_UTC_RE.test(message)) {
    return { text: message, localizedInline: false }
  }
  return {
    text: message.replace(SYNC_WINDOW_UTC_RE, `${localChange.local} (${localChange.relative})`),
    localizedInline: true,
  }
}

function GitOpsCompactIssueStack({ issues, syncWindow, onSelectIssue }: { issues: GitOpsIssue[]; syncWindow?: GitOpsSyncWindowSummary | null; onSelectIssue?: (issue: GitOpsIssue) => void }) {
  const [expanded, setExpanded] = useState(false)
  const [detailsOpen, setDetailsOpen] = useState(false)
  const detailsDisclosure = useDisclosure(detailsOpen)
  if (issues.length === 0) return null
  const headline = issues[0]!
  const wrapHeadline = headline.reason === 'RolledBack' || headline.reason === 'RollbackRevisionMismatch' || headline.reason === 'SyncWindowBlocked' || headline.reason === 'SyncWaveBlocked' || headline.reason === 'AutoSyncBlockedEmpty'
  const syncWindowLocal = (syncWindow?.autoBlocked || syncWindow?.manualBlocked)
    ? formatSyncWindowNextChange(syncWindow?.nextChange)
    : null
  const localizedHeadline = localizeSyncWindowMessage(headline.reason, headline.message, syncWindowLocal)
  const headlineLabel = issueReasonLabel(headline.reason)
  const headlineDisplayText = stripDuplicateReasonPrefix(headlineLabel, localizedHeadline.text, true)
  const remaining = issues.length - 1
  const tone = severityTone(headline.severity)
  const headlineRef = headline.refs?.[0]
  const headlineActionable = !!(onSelectIssue && headlineRef)
  const canExpand = issues.length > 1
  const rawHeadline = headline.rawMessage && headline.rawMessage !== headline.message ? headline.rawMessage : undefined
  const showDetails = !wrapHeadline || !!rawHeadline
  const drawerGuidance = showDetails && headlineActionable && !canExpand && headline.scope === 'resource'
    && (headline.reason === 'ImagePullBackOff' || headline.reason === 'ErrImagePull') && !headline.actionPrimary && !headline.actionSecondary?.length
  // Single click target per row: row toggles when there's a stack to expand,
  // otherwise it opens the resource.
  const headlineAction: 'expand' | 'open' | 'none' =
    canExpand ? 'expand' : headlineActionable ? 'open' : 'none'
  return (
    <div className={clsx('@container/issue-headline', tone.band)}>
      <div className="flex items-center gap-2 pr-4">
        <button
          type="button"
          onClick={() => {
            if (headlineAction === 'expand') setExpanded((v) => !v)
            else if (headlineAction === 'open') onSelectIssue?.(headline)
          }}
          disabled={headlineAction === 'none'}
          className={clsx(
            'group flex min-w-0 flex-1 flex-col gap-0.5 py-2 pl-4 pr-2 text-left text-xs transition-colors',
            headlineAction !== 'none' ? 'hover:underline' : 'cursor-default',
          )}
          aria-expanded={canExpand ? expanded : undefined}
        >
          <div className="flex w-full items-center gap-2 @max-[1200px]/issue-headline:items-start">
            {tone.icon}
            <span
              title={headlineLabel !== headline.reason ? headline.reason : undefined}
              className={clsx('shrink-0 font-semibold', tone.text)}
            >
              {headlineLabel}
            </span>
            <span
              title={localizedHeadline.localizedInline && syncWindowLocal ? `Next window change: ${syncWindowLocal.tooltip}` : (wrapHeadline ? undefined : headline.message)}
              className={clsx('min-w-0 flex-1 text-theme-text-secondary', wrapHeadline ? 'whitespace-normal break-words' : 'truncate @max-[1200px]/issue-headline:line-clamp-2 @max-[1200px]/issue-headline:whitespace-normal @max-[1200px]/issue-headline:[overflow-wrap:anywhere]')}
            >
              {headlineDisplayText}
            </span>
            {headline.reason === 'SyncWindowBlocked' && syncWindowLocal && !localizedHeadline.localizedInline && (
              <Tooltip content={`Next window change: ${syncWindowLocal.tooltip}`} delay={250} wrapperClassName="shrink-0">
                <span className="inline-flex items-center gap-1 rounded border border-theme-border bg-theme-base/60 px-1.5 py-0.5 text-[10px] font-medium text-theme-text-secondary">
                  <Clock3 className="h-2.5 w-2.5 shrink-0" />
                  {`next change ${syncWindowLocal.short}`}
                </span>
              </Tooltip>
            )}
            {/* Inline count when there are more issues behind the headline.
                Lightweight text — pairs with the chevron as a single disclosure
                unit instead of a separator-bordered count button. */}
            {remaining > 0 && (
              <span className="shrink-0 text-[11px] text-theme-text-tertiary">
                +{remaining} more
              </span>
            )}
            {headlineAction === 'open' && headlineRef && (
              <span
                title={`Show ${refText(headlineRef)} in Resources`}
                className="shrink-0 text-[11px] font-medium text-theme-text-secondary opacity-70 transition-opacity group-hover:opacity-100 @max-[900px]/issue-headline:max-w-[32%] @max-[900px]/issue-headline:truncate"
              >
                Show in Resources →
              </span>
            )}
            {canExpand && <CollapseChevron open={expanded} className="h-3.5 w-3.5" />}
          </div>
        </button>
        {headline.reason === 'SyncWaveBlocked' && canExpand && headlineActionable && headlineRef && (
          <button
            type="button"
            onClick={() => onSelectIssue?.(headline)}
            className="shrink-0 text-[11px] font-medium text-warning-text underline decoration-warning-text/60 underline-offset-2 hover:decoration-warning-text"
          >
            Inspect blocker →
          </button>
        )}
        {showDetails && (
          <button
            type="button"
            {...detailsDisclosure.buttonProps}
            onClick={() => setDetailsOpen(!detailsOpen)}
            className="inline-flex shrink-0 items-center gap-1 text-xs text-theme-text-secondary hover:underline"
          >
            <CollapseChevron open={detailsOpen} /> Error details
          </button>
        )}
      </div>
      {showDetails && (
        <Collapse open={detailsOpen} id={detailsDisclosure.panelId}>
          <div className="space-y-2 px-4 pb-2 pl-[38px] text-xs text-theme-text-secondary">
            <pre tabIndex={0} className="max-h-48 overflow-auto whitespace-pre-wrap [overflow-wrap:anywhere]">{headline.message}</pre>
            {rawHeadline && <pre tabIndex={0} className="max-h-48 overflow-auto whitespace-pre-wrap [overflow-wrap:anywhere]">{rawHeadline}</pre>}
            {drawerGuidance && <IssueNextStep issue={headline} />}
          </div>
        </Collapse>
      )}
      {(headline.cause || (headline.action && !drawerGuidance)) && (
        <div className="px-4 pb-2 pl-[38px] text-theme-text-secondary">
          {headline.cause && <p className="text-[11px] text-theme-text-tertiary">{headline.cause}</p>}
          {!drawerGuidance && <IssueNextStep issue={headline} />}
        </div>
      )}
      {canExpand && (
        <Collapse open={expanded}>
        <div className="divide-y divide-theme-border border-t border-theme-border bg-theme-base/40">
          {issues.slice(1).map((issue: GitOpsIssue, index: number) => {
            const t = severityTone(issue.severity)
            const ref = issue.refs?.[0]
            const actionable = !!(onSelectIssue && ref)
            const rawMessage = issue.rawMessage && issue.rawMessage !== issue.message ? issue.rawMessage : ''
            const rowLabel = issueReasonLabel(issue.reason)
            const rowText = stripDuplicateReasonPrefix(
              rowLabel,
              localizeSyncWindowMessage(issue.reason, issue.message, syncWindowLocal).text,
            )
            return (
              <div key={`${issue.reason}-${index}`}>
                <button
                  type="button"
                  onClick={() => actionable && onSelectIssue?.(issue)}
                  disabled={!actionable}
                  className={clsx(
                    'group flex w-full items-start gap-2 px-4 py-2 text-left text-xs transition-colors',
                    actionable ? 'hover:bg-theme-hover/50' : 'cursor-default',
                  )}
                >
                  {t.icon}
                  <div className="min-w-0 flex-1">
                    <div className="flex items-center gap-2">
                      <span
                        title={rowLabel !== issue.reason ? issue.reason : undefined}
                        className={clsx('font-semibold', t.text)}
                      >
                        {rowLabel}
                      </span>
                      <span className="text-[10px] uppercase tracking-wide text-theme-text-tertiary">{issue.scope}</span>
                    </div>
                    <p className="mt-0.5 text-theme-text-secondary">
                      {rowText}
                    </p>
                    {issue.cause && <p className="mt-0.5 text-[11px] text-theme-text-tertiary">{issue.cause}</p>}
                    {rawMessage && <p className="mt-0.5 break-words font-mono text-[11px] text-theme-text-tertiary">{rawMessage}</p>}
                  </div>
                  {actionable && ref && (
                    <span className="shrink-0 self-center text-[11px] font-medium text-theme-text-secondary opacity-70 transition-opacity group-hover:opacity-100">
                      Show in Resources →
                    </span>
                  )}
                </button>
                <IssueNextStep issue={issue} className="px-4 pb-2 pl-[38px]" />
              </div>
            )
          })}
        </div>
        </Collapse>
      )}
    </div>
  )
}

// IssueNextStep is an issue's next step, styled alike on every surface of the
// band. Wrapped, never truncated: a next step often ends in the caveat that
// makes it safe (what not to sync), which truncation would cut.
function IssueNextStep({ issue, className }: { issue: GitOpsIssue; className?: string }) {
  return <IssueGuidance action={issue.action} primary={issue.actionPrimary} secondaryTitle={issue.actionSecondaryTitle} secondary={issue.actionSecondary} ordered={issue.reason === 'SharedResourceWarning'} className={clsx('text-[11px] text-theme-text-tertiary', className)} />
}

// firstSentence/remainderAfterFirstSentence split a string at the first
// sentence boundary so the failure card can render "headline + body" from a
// single source string. Falls back to the whole string when there's no
// terminator — better than truncating mid-thought.
function firstSentence(s: string): string {
  if (!s) return ''
  const i = s.search(/[.!?](\s|$)/)
  if (i < 0) return s.trim()
  return s.slice(0, i + 1).trim()
}

function remainderAfterFirstSentence(s: string): string {
  if (!s) return ''
  const i = s.search(/[.!?](\s|$)/)
  if (i < 0) return ''
  return s.slice(i + 1).trim()
}

// Map an Issue severity to its visual elements via the canonical Severity
// tokens. The full SEVERITY_BADGE classes are used for the band (theme-aware
// background + text + border) instead of hand-rolled `bg-red-500/10` literals
// so dark-mode + the `alert` (orange) intermediate tier work consistently.
function severityTone(severity: string): { band: string; icon: ReactNode; text: string } {
  const sev = gitopsToSeverity(severity)
  const Icon = sev === 'error' ? CircleAlert : (sev === 'warning' || sev === 'alert') ? AlertTriangle : Info
  return {
    band: SEVERITY_BADGE[sev],
    icon: <Icon className={clsx('h-3.5 w-3.5 shrink-0', SEVERITY_TEXT[sev])} />,
    text: SEVERITY_TEXT[sev],
  }
}

interface GitOpsChangesViewProps {
  insight?: GitOpsInsight | null
  error?: Error | null
  onOpenResource?: (ref: GitOpsChange['ref']) => void
  onSyncResource?: (ref: GitOpsChange['ref']) => void
  syncResourceDisabledReason?: string
  // When set, the matching change row scrolls into view and gets a transient
  // highlight ring. Used when the user clicks "View →" on an issue alert in
  // the band above. Key shape: `${kind}/${namespace||''}/${name}` (group is
  // intentionally not part of the key — issue refs may not carry it).
  focusKey?: string | null
  // Optional topology tree for the "All resources" toggle. When supplied,
  // generated descendants (Pods, ReplicaSets, etc.) that aren't in the
  // controller's declared inventory can be unioned into the list, matching
  // Argo's default list-view behavior. Default mode still shows declared
  // resources only — the diagnostic data (drift, events) lives there.
  tree?: GitOpsResourceTree | null
  // Host-wired loader for the full Git-rendered desired-vs-live diff of a
  // single managed resource (Argo CD only). Data fetching lives in web/; this
  // returns the loaded <ArgoResourceDiff/>. When present AND
  // insight.capabilities.argoDiffAvailable, resolvable rows expose a "Full
  // diff" toggle. Library consumers that don't wire it get no such affordance.
  // fallbackDrift is the row's last-applied field list. The loaded diff shows
  // Argo's own field list instead, and falls back to this one when the diff
  // can't be loaded.
  renderResourceDiff?: (ref: GitOpsInsightRef, fallbackDrift?: GitOpsDrift) => ReactNode
  // Opens the global Settings dialog. Backs the "Connect Argo CD" hint shown
  // when the root is an Argo Application without the diff integration.
  onOpenSettings?: () => void
  settingsNote?: string
}

// Status facets for the Resources list. OutOfSync is a sync-status concern
// (amber/warn); Degraded + Missing are health failures (red/danger).
const STATUS_FACETS: { key: ResourceStatusFacet; label: string; tone: FilterPillTone }[] = [
  { key: 'outOfSync', label: 'Out of sync', tone: 'warn' },
  { key: 'degraded', label: 'Degraded', tone: 'danger' },
  { key: 'missing', label: 'Missing', tone: 'danger' },
]

export function GitOpsChangesView({ insight, error, onOpenResource, onSyncResource, syncResourceDisabledReason, focusKey, tree, renderResourceDiff, onOpenSettings, settingsNote }: GitOpsChangesViewProps) {
  // "All resources" toggle: when on, render generated descendants alongside
  // the controller's declared inventory. Argo's UI defaults to "all" — we
  // default to "declared" because the diagnostic data (drift, events) lives
  // on declared resources only and the triage flow stays cleaner without
  // 30+ Pod rows in the way. Operators who want the full picture flip it.
  const [showAll, setShowAll] = useState(false)
  // Resources list controls: free-text search (name/kind/namespace), status
  // facets (the three states worth isolating on a drifted app — they replaced
  // the per-resource OutOfSync "issues" that used to restate the whole table),
  // and column sort. Default sort is 'order' — the controller's apply sequence
  // — because it's the only sort under which the wave grouping headers read
  // correctly.
  const [search, setSearch] = useState('')
  const [statusFilters, setStatusFilters] = useState<Set<ResourceStatusFacet>>(new Set())
  const [sort, setSort] = useState<{ key: ResourceSortKey; dir: SortDir }>({ key: 'order', dir: 'asc' })
  const changes = insight?.changes ?? []
  // Keep object identity here: tree extras are newly allocated, while ordered
  // controller changes retain their original references.
  const declaredChanges = new Set(changes)
  const plan = insight?.plan ?? []
  // Synthesize Change rows for generated tree nodes that aren't already in
  // the declared inventory. These rows carry less diagnostic data — no
  // drift, no recent events, no syncResult — but enough to match Argo's
  // "all resources" mental model: kind/name/namespace + live sync/health.
  const extraFromTree: GitOpsChange[] = showAll && tree
    ? buildTreeExtras(tree.nodes ?? [], changes)
    : []
  // refs[focusKey] holds the DOM node of the row to scroll into view; the
  // map persists across renders so the effect can find the node even when
  // changes re-render (e.g. polling).
  const rowRefs = useRef<Map<string, HTMLDivElement>>(new Map())
  // A deep-link (an issue's "View →") is an explicit "take me to this resource"
  // intent. Clear any active search/facet filters so the target can't be
  // filtered out of the list before we scroll to it. Functional updates keep
  // this a no-op when no filter is active.
  useEffect(() => {
    if (!focusKey) return
    setSearch((s) => (s ? '' : s))
    setStatusFilters((f) => (f.size ? new Set<ResourceStatusFacet>() : f))
  }, [focusKey])
  // Scroll to the focused row once it has mounted. Re-runs when the filter
  // state changes so that after the reset above remounts a previously
  // filtered-out row, the scroll fires; the ref guard keeps it to one scroll
  // per focusKey instead of re-scrolling on every poll re-render.
  const scrolledFor = useRef<string | null>(null)
  useEffect(() => {
    if (!focusKey) {
      scrolledFor.current = null
      return
    }
    if (scrolledFor.current === focusKey) return
    const node = rowRefs.current.get(focusKey)
      ?? [...rowRefs.current.entries()].find(([k]) => k.slice(k.indexOf('/') + 1) === focusKey)?.[1]
    if (node) {
      node.scrollIntoView({ behavior: 'smooth', block: 'center' })
      scrolledFor.current = focusKey
    }
  }, [focusKey, search, statusFilters])
  // Distinguish "still loading" from "fetch failed" so a backend 5xx
  // doesn't render as a stuck "Loading…".
  if (error && !insight) {
    return <InsightErrorState error={error} />
  }
  if (!insight) {
    return <PaneLoader label="Loading GitOps resources…" className="h-full" />
  }
  // Build plan metadata maps keyed by ref so each Change row can advertise
  // its hook phase and wave assignment. The plan and changes lists are the
  // same resources from different angles — we fold the plan metadata onto
  // each change row and order the list by the plan's apply sequence.
  const planByRef = new Map<string, GitOpsPlanItem>()
  for (const item of plan) {
    const key = gitOpsInsightResourceKey(item.ref)
    if (!planByRef.has(key)) planByRef.set(key, item)
  }
  // Apply-order baseline: the list in the sequence the controller reconciles.
  // Changes without a plan entry land at the end in name order — managed
  // resources the controller saw but didn't sequence (completed hooks,
  // status-only entries). Extras-from-tree land after all declared rows.
  // The column-sort/search/facet controls derive off this ordered baseline.
  const applyOrdered = [...changes, ...extraFromTree].sort((a, b) => {
    const ad = declaredChanges.has(a)
    const bd = declaredChanges.has(b)
    if (ad !== bd) return ad ? -1 : 1
    const ap = planByRef.get(gitOpsInsightResourceKey(a.ref))?.order
    const bp = planByRef.get(gitOpsInsightResourceKey(b.ref))?.order
    if (ap == null && bp == null) return gitOpsInsightResourceKey(a.ref).localeCompare(gitOpsInsightResourceKey(b.ref))
    if (ap == null) return 1
    if (bp == null) return -1
    return ap - bp
  })
  const totalCount = applyOrdered.length
  const counts = resourceStatusCounts(applyOrdered)
  const filtered = applyOrdered.filter((c) => changeMatchesSearch(c, search) && changeMatchesFacets(c, statusFilters))
  const displayChanges = sortChanges(filtered, sort)
  const filtersActive = search.trim() !== '' || statusFilters.size > 0
  // Wave grouping only reads correctly in apply order (ascending). Any column
  // sort or a descending flip breaks the sequence, so drop the headers and
  // render a flat list. Show headers whenever explicit waves OR wave-gating
  // blockers are present (e.g. an unwaved app gated by a failed PreSync hook).
  const groupByWave = sort.key === 'order' && sort.dir === 'asc' && plan.some((i) => i.waveSet || (i.blockedBy?.length ?? 0) > 0)
  // Source URL for Missing rows. We can't show their live state (resource
  // doesn't exist), but we CAN point at where they're declared in Git —
  // which is the most useful thing to do when there's no drawer to open.
  const sourceTreeURL = gitTreeURL(insight.summary.source, insight.summary.lastRevision || insight.summary.targetRevision || '')
  // Comparison-coverage disclosure (Argo only). spec.ignoreDifferences hides
  // fields from drift comparison; surfacing the count keeps the drift view
  // honest about what it's NOT checking. Neutral note, not an alarm.
  const ignoredDiffs = insight.summary.ignoredDifferences
  const isArgoRoot = insight.summary.tool === 'argocd' && insight.summary.kind === 'Application'
  const syncHazard = insight.issues?.find((issue) => issue.hazard)?.hazard
  // Full-diff affordance is offered only when the backend reports the Argo CD
  // integration is connected for this app AND the host wired the loader.
  const argoDiffAvailable = isArgoRoot && !!insight.capabilities?.argoDiffAvailable && !!renderResourceDiff
  // When Argo can't build the desired state (ComparisonError — unreachable repo,
  // missing revision, broken spec), it can't compare live-vs-Git for ANY
  // resource, so every row's sync arrives Unknown. Those per-row Unknowns are
  // all shadows of the one app-level failure already surfaced in the issues
  // band above; rendering them as N alarming pills makes one problem look like
  // many. When the app-level sync is Unknown, quiet the derivative per-row sync
  // to a muted placeholder and explain the cause once. Health stays — it's a
  // live signal that's still knowable and still worth reading.
  const syncUnavailable = isArgoRoot && (insight.summary.sync ?? '').toLowerCase() === 'unknown'
  const argoConfigured = !!insight.capabilities?.argoConfigured
  const canPromptArgoDiff = isArgoRoot && !!onOpenSettings
    && !insight.capabilities?.argoDiffAvailable && !insight.capabilities?.argoConnecting && !syncUnavailable
  const showDiffSetup = totalCount > 0 && isArgoRoot && !!onOpenSettings
    && !insight.capabilities?.argoDiffAvailable && !insight.capabilities?.argoConnecting && !argoConfigured
  const rolledBack = !!insight.summary.rollbackRevision
  const toggleFacet = (facet: ResourceStatusFacet) => {
    setStatusFilters((prev) => {
      const next = new Set(prev)
      if (next.has(facet)) next.delete(facet)
      else next.add(facet)
      return next
    })
  }
  const onSort = (key: ResourceSortKey) => {
    setSort((prev) => (prev.key === key ? { key, dir: prev.dir === 'asc' ? 'desc' : 'asc' } : { key, dir: 'asc' }))
  }
  // Precompute phase+wave group metadata once in apply order so PreSync/PostSync
  // hooks never merge into Sync Wave 0 headers and mixed waves report exact
  // blocked counts + per-row badges.
  const waveGroups = groupByWave ? computeWaveGroups(displayChanges, planByRef, declaredChanges) : null
  const absentBlockerKeys = new Set<string>()
  const liveBlockerKeys = new Set<string>()
  for (const c of applyOrdered) {
    const key = gitOpsInsightResourceKey(c.ref)
    if (c.missing || !c.hasLive) {
      absentBlockerKeys.add(key)
    } else {
      liveBlockerKeys.add(key)
    }
  }
  for (const n of tree?.nodes ?? []) {
    if (!n.ref.kind || !n.ref.name || n.role === 'root' || n.role === 'group') continue
    const key = gitOpsInsightResourceKey(n.ref)
    if (n.missing || n.health === 'Missing') {
      absentBlockerKeys.add(key)
      liveBlockerKeys.delete(key)
    } else if (!absentBlockerKeys.has(key) && n.health) {
      liveBlockerKeys.add(key)
    }
  }
  return (
    <div className="h-full overflow-auto bg-theme-base p-4">
      <section className="@container/gitops-resources rounded-md border border-theme-border bg-theme-surface">
        <div className="flex flex-wrap items-center gap-x-3 gap-y-2 border-b border-theme-border px-4 py-2">
          <h2 className="sr-only">Resources</h2>
          <span className="shrink-0 text-[11px] tabular-nums text-theme-text-tertiary">
            {filtersActive && displayChanges.length !== totalCount
              ? `${displayChanges.length} of ${totalCount} resources`
              : `${totalCount} ${totalCount === 1 ? 'resource' : 'resources'}`}
          </span>
          {totalCount > 0 && (
            <>
              <SearchBox
                value={search}
                onChange={setSearch}
                scope="gitops"
                shortcutId="gitops-resources-search"
                placeholder="Filter resources…" ariaLabel="Filter resources"
                className="w-56 max-w-full"
              />
              {/* Status facets appear only when the app actually has that state
                  (or the operator has it toggled on) — a healthy app shouldn't
                  render three "(0)" pills. */}
              <div className="flex flex-wrap items-center gap-1.5">
                {STATUS_FACETS.map(({ key, label, tone }) =>
                  counts[key] > 0 || statusFilters.has(key) ? (
                    <FilterPill
                      key={key}
                      label={label}
                      tone={tone}
                      active={statusFilters.has(key)}
                      count={counts[key]}
                      onClick={() => toggleFacet(key)}
                    />
                  ) : null,
                )}
              </div>
              {sort.key !== 'order' && (
                <button
                  type="button"
                  onClick={() => setSort({ key: 'order', dir: 'asc' })}
                  className="inline-flex items-center gap-1 text-[11px] text-theme-text-tertiary transition-colors hover:text-theme-text-secondary"
                >
                  <ArrowUpDown className="h-3 w-3" /> Apply order
                </button>
              )}
            </>
          )}
          <div className="ml-auto flex flex-wrap items-center justify-end gap-2">
            {tree && (
              <div className="flex items-center gap-0.5 rounded-md border border-theme-border bg-theme-well p-0.5 text-[11px]">
                <Tooltip content="Resources the GitOps controller declares — drift and events are computed only for these." delay={300}>
                  <button
                    type="button"
                    onClick={() => setShowAll(false)}
                    className={clsx(
                      'rounded px-2 py-0.5 font-medium transition-colors',
                      !showAll
                        ? 'bg-theme-elevated text-theme-text-primary'
                        : 'text-theme-text-secondary hover:text-theme-text-primary',
                    )}
                  >
                    Declared
                  </button>
                </Tooltip>
                <Tooltip content="Includes generated descendants like Pods and ReplicaSets (matches Argo's default list)." delay={300}>
                  <button
                    type="button"
                    onClick={() => setShowAll(true)}
                    className={clsx(
                      'rounded px-2 py-0.5 font-medium transition-colors',
                      showAll
                        ? 'bg-theme-elevated text-theme-text-primary'
                        : 'text-theme-text-secondary hover:text-theme-text-primary',
                    )}
                  >
                    All
                  </button>
                </Tooltip>
              </div>
            )}
            {insight.summary.partialReason && !argoDiffAvailable && (
              <Tooltip content={insight.summary.partialReason} delay={120}>
                <span role="img" tabIndex={0} aria-label={insight.summary.partialReason} className="cursor-help text-theme-text-tertiary">
                  <Info className="h-3.5 w-3.5" />
                </span>
              </Tooltip>
            )}
            {showDiffSetup && !settingsNote && (
              <button type="button" onClick={onOpenSettings} className="text-[11px] font-medium text-accent-text hover:underline">
                Set up Git diff
              </button>
            )}
          </div>
        </div>
        {syncUnavailable && totalCount > 0 && (
          <div className="flex items-start gap-2 border-b border-theme-border bg-theme-base/40 px-4 py-2 text-xs text-theme-text-secondary">
            <Info className="mt-0.5 h-3.5 w-3.5 shrink-0 text-theme-text-tertiary" />
            <span>
              Argo CD hasn't compared this app against Git yet, so per-resource
              <span className="font-medium text-theme-text-primary"> sync</span> status is unavailable
              (a first refresh may still be in flight; if an error is shown above, resolve it to restore comparison).
              <span className="font-medium text-theme-text-primary"> Health</span> below is still live.
            </span>
          </div>
        )}
        {/* Honest disclaimer about diff scope. Neither Argo nor Flux exposes
            per-resource desired-vs-live diffs on the CRD — they're computed
            on demand by their respective servers/CLIs, which Radar doesn't
            call. Suppressed for an Argo app that shows the connect/reconnect bar
            below (which points at Settings), so the two don't stack with subtly
            different advice — the CLI fallback stays for Flux and for consumers
            that don't wire Settings. */}
        {totalCount > 0 && !argoDiffAvailable && !(isArgoRoot && !!onOpenSettings) && (
          <div className="border-b border-theme-border bg-theme-base/40 px-4 py-2 text-[11px] text-theme-text-tertiary">
            Radar reads each resource's drift status from the controller. For a line-by-line diff, {insight.summary.tool === 'fluxcd' ? (
              insight.summary.kind === 'HelmRelease' ? (
                <>run <code className="inline-code text-[10px]">helm diff upgrade {insight.summary.name} &lt;chart&gt;</code> (requires the helm-diff plugin).</>
              ) : (
                <>run <code className="inline-code text-[10px]">flux diff kustomization {insight.summary.name} --path &lt;local-manifests&gt;</code>.</>
              )
            ) : (
              <>use the Argo CD UI or run <code className="inline-code text-[10px]">argocd app diff {insight.summary.name}</code>.</>
            )}
          </div>
        )}
        {totalCount > 0 && isArgoRoot && !insight.capabilities?.argoDiffAvailable && !insight.capabilities?.argoConnecting && onOpenSettings && (!showDiffSetup || settingsNote) && (
          <div className="border-b border-theme-border bg-theme-base/40 px-4 py-2 text-[11px] text-theme-text-tertiary">
            {insight.capabilities?.argoConfigured ? (
              <>
                Argo CD's full Git-rendered diff isn't available for this app (connection down or token not authorized).{' '}
                {settingsNote && <>{settingsNote} </>}
                <button type="button" onClick={onOpenSettings} className="font-medium text-accent-text hover:underline">
                  Check Argo CD in Settings
                </button>.
              </>
            ) : (
              <>
                {settingsNote && <>{settingsNote} </>}
                <button type="button" onClick={onOpenSettings} className="font-medium text-accent-text hover:underline">
                  Connect Argo CD
                </button>{' '}
                for the full Git-rendered diff.
              </>
            )}
          </div>
        )}
        {ignoredDiffs && ignoredDiffs.ruleCount > 0 && (
          <div className="flex items-center gap-1.5 border-b border-theme-border bg-theme-base/40 px-4 py-2 text-[11px] text-theme-text-tertiary">
            <span>
              Some fields are intentionally excluded from drift comparison, so a resource can read as in sync
              even if those fields differ.
            </span>
            <Tooltip
              content={
                <div className="max-w-[46ch] space-y-1 text-left">
                  <div>
                    {ignoredDiffs.ruleCount} exclusion {ignoredDiffs.ruleCount === 1 ? 'rule' : 'rules'} configured
                    {ignoredDiffs.kinds.length > 0 && <> on {ignoredDiffs.kinds.join(', ')}</>} (Argo CD{' '}
                    <code className="inline-code">spec.ignoreDifferences</code>).
                  </div>
                  {ignoredDiffs.unsupportedRuleCount > 0 && (
                    <div>
                      {ignoredDiffs.unsupportedRuleCount} of them use jq expressions or managed-fields managers,
                      which Radar doesn&apos;t evaluate — so a few fields Argo hides may still appear here.
                    </div>
                  )}
                </div>
              }
              delay={200}
            >
              <span className="inline-flex cursor-help items-center text-theme-text-tertiary hover:text-theme-text-secondary">
                <Info className="h-3 w-3" />
                <span className="ml-1 underline decoration-dotted underline-offset-2">details</span>
              </span>
            </Tooltip>
          </div>
        )}
        {totalCount === 0 ? (
          <div className="p-4 text-sm text-theme-text-secondary">No managed resources reported by the GitOps controller.</div>
        ) : displayChanges.length === 0 ? (
          <div className="flex flex-col items-start gap-2 p-4 text-sm text-theme-text-secondary">
            <span>No resources match the current filters.</span>
            <button
              type="button"
              onClick={() => {
                setSearch('')
                setStatusFilters(new Set())
              }}
              className="text-[12px] font-medium text-skyhook-500 hover:underline"
            >
              Clear filters
            </button>
          </div>
        ) : (
          <>
            <div className={clsx('grid gap-3 border-b border-theme-border bg-theme-base/40 py-2', RESOURCE_COLUMNS, TABLE_DENSITY.cellXClass)}>
              <ResSortHeader label="Resource" sortKey="name" sort={sort} onSort={onSort} />
              <ResSortHeader label="Sync" sortKey="sync" sort={sort} onSort={onSort} />
              <ResSortHeader label="Health" sortKey="health" sort={sort} onSort={onSort} />
              <div />
            </div>
            <div className="divide-y divide-theme-border">
              {displayChanges.map((change, idx) => {
                const groupRowKey = gitOpsInsightResourceKey(change.ref)
                const planItem = planByRef.get(groupRowKey)
                const hook = planItem?.hook
                const blockedBy = planItem?.blockedBy
                const rowKey = refKey(change.ref)
                const focused = focusKey === groupRowKey || focusKey === rowKey
                const waveGroup = waveGroups?.[idx]
                const waveHeaderNamesBlocker = !!(groupByWave && waveGroup?.blockerPrefix && !waveGroup.mixedBlocked)
                const explanation = change.missing
                  ? missingResourceMessage(change.sync, { hazard: syncHazard, rolledBack, blockedBy, waveHeaderNamesBlocker })
                  : !change.syncError && !change.message
                    ? explainChangeStatus(change.sync, change.health, insight.summary, { hazard: syncHazard, rolledBack, blockedBy, waveHeaderNamesBlocker })
                    : ''
                const hasInlineDetail = !!(
                  (change.drift && change.drift.entries.length > 0) ||
                  (change.recentEvents && change.recentEvents.length > 0)
                )
                // Change rows come from the Application's status.resources, so
                // they are in the Argo managed set by construction — the diff
                // endpoint can serve every one (a Missing resource just has an
                // empty live side). NOT gated on change.hasDesired/partial:
                // those describe Radar's LOCAL last-applied view, and the Argo
                // API diff exists precisely for the rows where it's absent.
                const canFullDiff = argoDiffAvailable && !!change.ref.kind && !!change.ref.name
                const showArgoDiffPrompt = canPromptArgoDiff && changeSync(change) === 'OutOfSync'
                return (
                  <Fragment key={groupRowKey}>
                    {waveGroup?.showHeader && (
                      <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5 bg-theme-base/50 px-4 py-1 text-[10px] font-semibold uppercase tracking-wide text-theme-text-tertiary">
                        <span>{waveGroup.title}</span>
                        {waveGroup.blockerPrefix && (
                          <span className="inline-flex flex-wrap items-center gap-x-1 font-normal normal-case tracking-normal text-warning-text">
                            <span>· {waveGroup.blockerPrefix}</span>
                            {waveGroup.blockerRefs.map((ref, refIdx) => {
                              const label = `${ref.kind}/${ref.name}`
                              const sep = refIdx > 0 ? ', ' : ''
                              const blockerKey = gitOpsInsightResourceKey(ref)
                              const canOpenBlocker = !!(onOpenResource && ref.kind && ref.name && liveBlockerKeys.has(blockerKey))
                              return (
                                <Fragment key={blockerKey}>
                                  {sep}
                                  {canOpenBlocker ? (
                                    <button
                                      type="button"
                                      onClick={() => onOpenResource(ref)}
                                      className="font-medium underline decoration-warning-text/60 underline-offset-2 hover:decoration-warning-text"
                                    >
                                      {label}
                                    </button>
                                  ) : (
                                    <span>{label}</span>
                                  )}
                                </Fragment>
                              )
                            })}
                            {waveGroup.blockerExtra && <span>&amp; more</span>}
                          </span>
                        )}
                      </div>
                    )}
                    <ChangeRow
                      change={change}
                      hook={hook}
                      blockedBy={blockedBy}
                      showRowWaveBlocker={!groupByWave || !!waveGroup?.mixedBlocked}
                      explanation={explanation}
                      syncUnavailable={syncUnavailable}
                      focused={focused}
                      autoExpand={focused}
                      hasInlineDetail={hasInlineDetail}
                      canFullDiff={canFullDiff}
                      argoDiffPrompt={showArgoDiffPrompt ? { configured: argoConfigured, onOpenSettings: onOpenSettings!, settingsNote } : undefined}
                      renderResourceDiff={renderResourceDiff}
                      onOpenResource={onOpenResource}
                      onSyncResource={onSyncResource}
                      syncResourceDisabledReason={syncResourceDisabledReason}
                      declared={declaredChanges.has(change)}
                      sourceTreeURL={sourceTreeURL}
                      registerRef={(el) => {
                        if (el) {
                          rowRefs.current.set(groupRowKey, el)
                        } else {
                          rowRefs.current.delete(groupRowKey)
                        }
                      }}
                    />
                  </Fragment>
                )
              })}
            </div>
          </>
        )}
      </section>
    </div>
  )
}

// sortChanges applies the active column sort to the already apply-ordered
// list. 'order' is the identity ordering (the list arrives in apply sequence),
// so ascending returns it untouched and descending reverses. Column sorts
// tie-break on kind/name so equal-status rows stay stable and readable.
function sortChanges(list: GitOpsChange[], sort: { key: ResourceSortKey; dir: SortDir }): GitOpsChange[] {
  if (sort.key === 'order') return sort.dir === 'asc' ? list : [...list].reverse()
  const dir = sort.dir === 'asc' ? 1 : -1
  const nameKey = (c: GitOpsChange) => `${c.ref.kind}/${c.ref.name}`
  return [...list].sort((a, b) => {
    let cmp = 0
    if (sort.key === 'name') cmp = nameKey(a).localeCompare(nameKey(b))
    else if (sort.key === 'sync') cmp = syncStatusRank(changeSync(a)) - syncStatusRank(changeSync(b))
    else if (sort.key === 'health') cmp = healthStatusRank(changeHealth(a)) - healthStatusRank(changeHealth(b))
    if (cmp === 0) cmp = nameKey(a).localeCompare(nameKey(b))
    return cmp * dir
  })
}

// ResSortHeader is the div-grid equivalent of ui/SortableTh (which renders a
// <th>): the Resources list is a grid of expandable rows, not a <table>, so it
// can't use the table header cell. Same chevron affordance for consistency.
function ResSortHeader({
  label,
  sortKey,
  sort,
  onSort,
}: {
  label: string
  sortKey: ResourceSortKey
  sort: { key: ResourceSortKey; dir: SortDir }
  onSort: (key: ResourceSortKey) => void
}) {
  const active = sort.key === sortKey
  return (
    <button
      type="button"
      onClick={() => onSort(sortKey)}
      aria-label={`Sort by ${label}`}
      className="inline-flex items-center gap-1 select-none text-[10px] font-semibold uppercase tracking-wide text-theme-text-tertiary transition-colors hover:text-theme-text-secondary focus-visible:text-theme-text-secondary focus-visible:outline-none"
    >
      {label}
      {active ? (
        sort.dir === 'asc' ? <ChevronUp className="h-3 w-3" /> : <ChevronDown className="h-3 w-3" />
      ) : (
        <ArrowUpDown className="h-3 w-3 opacity-40" />
      )}
    </button>
  )
}

// Keys must match between Plan items and Change items for the cross-ref to
// work. Group can be omitted in either source, so we don't require it for
// equality — kind+namespace+name is the practical identifier here.
// buildTreeExtras turns generated tree nodes into synthetic GitOpsChange rows
// so the unified Resources list can render them without a parallel row
// component. The declared set is excluded (already rendered from
// insight.changes); root + group nodes are skipped — root is the GitOps CR
// itself (rendered as the page header) and groups are collapse-only fixtures.
function buildTreeExtras(nodes: GitOpsTreeNode[], declared: GitOpsChange[]): GitOpsChange[] {
  const declaredKeys = new Set(declared.map((c) => refKey(c.ref)))
  const out: GitOpsChange[] = []
  for (const n of nodes) {
    if (n.role === 'root' || n.role === 'group') continue
    // Defensive guard: well-formed trees shouldn't produce empty
    // kind/name nodes, but the TypeScript type allows ""; a row with empty
    // identifiers renders as "Open  →" and routes to a broken URL on click.
    if (!n.ref.kind || !n.ref.name) continue
    const key = refKey(n.ref)
    if (declaredKeys.has(key)) continue
    out.push({
      ref: {
        group: n.ref.group,
        kind: n.ref.kind,
        namespace: n.ref.namespace,
        name: n.ref.name,
      },
      // Synthetic category: tree nodes don't carry the controller's per-
      // resource sync category. Default to Unknown — the row renders with
      // the live sync/health badges from the topology, which is the same
      // signal at a different vocabulary.
      category: 'Unknown',
      sync: n.sync,
      health: n.health,
      // No healthSource: generated rows are always Radar's read and never
      // had a controller verdict to be distinguished from.
      message: n.healthMessage,
      hasDesired: false,
      hasLive: !n.missing,
      missing: n.missing,
      partial: true,
      partialNote: 'Generated resource — not directly tracked by the GitOps controller (no drift / event diagnostics).',
    })
  }
  return out
}

function refKey(ref: { kind: string; namespace?: string; name: string }): string {
  return `${ref.kind}/${ref.namespace || ''}/${ref.name}`
}

interface WaveGroupSlot {
  showHeader: boolean
  title: string
  blockerPrefix: string
  blockerRefs: GitOpsInsightRef[]
  blockerExtra: boolean
  mixedBlocked: boolean
}

function normalizedPlanPhase(planItem: GitOpsPlanItem | undefined): string {
  if (!planItem) return ''
  return planItem.phase || 'Sync'
}

function effectivePlanWave(planItem: GitOpsPlanItem | undefined): number | undefined {
  if (!planItem) return undefined
  // A zero wave value may be omitted on the wire when waveSet is true.
  return planItem.waveSet ? (planItem.wave ?? 0) : 0
}

function waveGroupKey(planItem: GitOpsPlanItem | undefined, declared: boolean): string {
  if (!declared) return 'generated'
  const wave = effectivePlanWave(planItem)
  if (wave === undefined) return 'unsequenced'
  return `${normalizedPlanPhase(planItem)}|${wave}`
}

function computeWaveGroups(
  changes: GitOpsChange[],
  planByRef: Map<string, GitOpsPlanItem>,
  declaredChanges: Set<GitOpsChange>,
): WaveGroupSlot[] {
  const slots = new Array<WaveGroupSlot>(changes.length)
  let start = 0
  while (start < changes.length) {
    const firstChange = changes[start]!
    const firstDeclared = declaredChanges.has(firstChange)
    const firstPlan = planByRef.get(gitOpsInsightResourceKey(firstChange.ref))
    const key = waveGroupKey(firstPlan, firstDeclared)
    const phase = firstDeclared ? normalizedPlanPhase(firstPlan) : ''
    const wave = firstDeclared ? effectivePlanWave(firstPlan) : undefined
    let end = start + 1
    while (end < changes.length) {
      const nextChange = changes[end]!
      const nextPlan = planByRef.get(gitOpsInsightResourceKey(nextChange.ref))
      if (waveGroupKey(nextPlan, declaredChanges.has(nextChange)) !== key) break
      end++
    }
    const seen = new Set<string>()
    const blockerRefs: GitOpsInsightRef[] = []
    let blockerExtra = false
    let anyExplicitWave = false
    let blockedCount = 0
    if (firstDeclared) {
      for (let i = start; i < end; i++) {
        const p = planByRef.get(gitOpsInsightResourceKey(changes[i]!.ref))
        if (p?.waveSet) anyExplicitWave = true
        if (p?.blockedBy && p.blockedBy.length > 0) {
          blockedCount++
          for (const ref of p.blockedBy) {
            const k = gitOpsInsightResourceKey(ref)
            if (seen.has(k)) continue
            seen.add(k)
            if (blockerRefs.length < 2) {
              blockerRefs.push(ref)
            } else {
              blockerExtra = true
            }
          }
        }
      }
    }
    const groupCount = end - start
    const mixedBlocked = blockedCount > 0 && blockedCount < groupCount
    let title: string
    if (!firstDeclared) {
      title = 'Generated resources'
    } else if (wave === undefined) {
      title = 'Unsequenced'
    } else if (phase !== 'Sync') {
      title = anyExplicitWave ? `${phase} · Wave ${wave}` : phase
    } else {
      title = wave === 0 && !anyExplicitWave ? 'Wave 0 (default)' : `Wave ${wave}`
    }
    const blockerPrefix = blockerRefs.length > 0
      ? mixedBlocked
        ? `${blockedCount} of ${groupCount} blocked by`
        : 'Blocked by'
      : ''
    for (let i = start; i < end; i++) {
      slots[i] = {
        showHeader: i === start,
        title,
        blockerPrefix,
        blockerRefs,
        blockerExtra,
        mixedBlocked,
      }
    }
    start = end
  }
  return slots
}

// explainChangeStatus turns a (sync, health) tuple into a one-sentence
// explanation that's contextual to the parent app's posture (auto-sync,
// wave gating, in-flight operation). Returned only for cases where neither
// a sync error nor a health message is available — otherwise those carry
// the truth and this would just add noise.
function explainChangeStatus(
  sync: string | undefined,
  health: string | undefined,
  summary: GitOpsInsight['summary'],
  context?: { hazard?: string; rolledBack?: boolean; blockedBy?: GitOpsInsightRef[]; waveHeaderNamesBlocker?: boolean },
): string {
  if (context?.hazard && (sync === 'OutOfSync' || health === 'Missing')) {
    return 'See the sync warning above before syncing this Application.'
  }
  if (context?.blockedBy && context.blockedBy.length > 0 && (sync === 'OutOfSync' || health === 'Missing')) {
    if (context.waveHeaderNamesBlocker) {
      return 'Did not run — blocked by failed step above.'
    }
    return `Did not run after ${formatBlockedByNames(context.blockedBy)} failed.`
  }
  if (context?.rolledBack && health === 'Missing') return missingResourceMessage(sync, context)
  const isAuto = (summary.autoSyncMode ?? '').toLowerCase().startsWith('auto')
  const phase = (summary.operationPhase ?? '').toLowerCase()
  const inFlight = phase === 'running'
  // When the parent operation has Failed/Errored, "click Sync to force it"
  // misleads — sync has already been tried (and likely retried). The top
  // banner owns the cause; per-row copy should defer to it instead of
  // suggesting an action that won't help — and avoid blaming a row that may
  // have been excluded by selective sync or wave gating.
  const parentFailed = phase === 'failed' || phase === 'error'
  if (sync === 'OutOfSync') {
    if (parentFailed) return 'Live state differs from Git — the last sync operation failed; see the error above.'
    if (inFlight) return 'Live state differs from Git. A sync is in progress — wait for it to finish.'
    if (context?.rolledBack) return 'Live state differs from Git after a rollback. Sync applies the desired state and can undo the rollback.'
    if (summary.syncWindow?.manualBlocked) {
      return 'Live state differs from Git. Syncs are paused by an AppProject sync window.'
    }
    if (isAuto && summary.syncWindow?.autoBlocked) {
      return 'Live state differs from Git. Auto-sync is paused by an AppProject sync window (manual sync is allowed).'
    }
    if (isAuto && summary.syncWindowStatus === 'unknown') {
      return 'Live state differs from Git. Review the desired changes and AppProject sync windows before deciding whether to sync.'
    }
    if (isAuto) return 'Live state differs from Git. Auto-sync should reconcile this within a few minutes; click Sync to force it.'
    return 'Live state differs from Git. Review the desired changes and sync policy before deciding whether to sync.'
  }
  if (health === 'Missing' && parentFailed) return 'Resource was not created — see the operation error above for the cause.'
  if (health === 'Degraded') return 'Resource reports an unhealthy state. Open the resource for events and logs.'
  if (health === 'Missing') return missingResourceMessage(sync, context)
  if (health === 'Progressing') return 'Resource is mid-rollout (e.g. pods coming up). Should converge shortly.'
  if (health === 'Suspended') return 'Resource is paused (e.g. CronJob suspended, HPA disabled). Intentional unless surprising.'
  return ''
}

// ChangeRow: one resource in the Changes list. Two-zone interaction model:
//   - Whole row click → toggle inline expand (when there's inline detail
//     to show; otherwise it's a no-op so we don't tease an empty panel)
//   - "Open" pill on the right → open the standard resource drawer
//
// Inline expand pulls together the two new signals that turn "OutOfSync"
// from a label into an answer:
//   - Drift: per-field diff between desired (last-applied annotation) and
//     live spec — answers "what's actually different?"
//   - Recent events: ImagePullBackOff/FailedScheduling/etc. — answers
//     "what's the underlying cluster reason?"
function ChangeRow({
  change,
  hook,
  blockedBy,
  showRowWaveBlocker,
  explanation,
  syncUnavailable,
  focused,
  autoExpand,
  hasInlineDetail,
  canFullDiff,
  argoDiffPrompt,
  renderResourceDiff,
  onOpenResource,
  onSyncResource,
  syncResourceDisabledReason,
  declared,
  sourceTreeURL,
  registerRef,
}: {
  change: GitOpsChange
  // Hook phase from the plan item (the controller-declared annotation).
  // Falls back to change.hookPhase (the executed phase) for visibility on
  // resources that already ran their hook.
  hook: string | undefined
  blockedBy?: GitOpsInsightRef[]
  // True when wave headers are hidden (column sort or descending order) so a
  // gated row still carries a visible indicator.
  showRowWaveBlocker?: boolean
  explanation: string
  // True when the parent app can't compare against Git at all (ComparisonError):
  // this row's Unknown sync is derivative, so render it muted instead of loud.
  syncUnavailable: boolean
  focused: boolean
  autoExpand: boolean
  hasInlineDetail: boolean
  // When true, the expanded panel offers a "Full diff" toggle that mounts the
  // host-wired Argo CD diff loader for this resource.
  canFullDiff: boolean
  argoDiffPrompt?: ArgoDiffPromptProps
  renderResourceDiff?: (ref: GitOpsInsightRef, fallbackDrift?: GitOpsDrift) => ReactNode
  onOpenResource?: (ref: GitOpsChange['ref']) => void
  onSyncResource?: (ref: GitOpsChange['ref']) => void
  syncResourceDisabledReason?: string
  declared: boolean
  // Constructed URL pointing at the source directory in the remote Git
  // host (github / gitlab / bitbucket). Used as the "where this would be
  // declared" affordance on Missing rows, since opening the drawer for a
  // resource that doesn't exist just shows "Resource not found".
  sourceTreeURL?: string | null
  registerRef: (el: HTMLDivElement | null) => void
}) {
  // A row expands when it has inline diagnostics (drift/events), can load a
  // full Argo CD diff, or prompts to connect Argo CD for an out-of-sync diff.
  const expandable = hasInlineDetail || canFullDiff || !!argoDiffPrompt
  const [expanded, setExpanded] = useState(autoExpand && expandable)
  const disclosure = useDisclosure(expanded)
  // Auto-expand when an issue alert deep-links to this row — the user just
  // clicked the issue, so they want to see the detail immediately.
  useEffect(() => {
    if (autoExpand && expandable) setExpanded(true)
  }, [autoExpand, expandable])
  const driftEntries = change.drift?.entries ?? []
  const events = change.recentEvents ?? []
  // Missing resources have no live state to drill into — opening the drawer
  // just shows "Resource not found", which is a wasted click. Treat them
  // differently: hide the Open pill, suppress the drawer-open click path,
  // and offer "View in Git →" instead so the operator can read the
  // declared source instead of a non-existent live object.
  const isAbsent = change.missing || (change.health === 'Missing' && !change.hasLive)
  const radarNote = change.missing
    ? 'Radar confirmed that this resource is not present in the cluster.'
    : radarHealthNote({ health: change.health, healthSource: change.healthSource, healthMessage: change.message })
  const handleRowClick = () => {
    if (expandable) {
      setExpanded((v) => !v)
    } else if (!isAbsent && onOpenResource) {
      onOpenResource(change.ref)
    }
  }
  // Row stays click-affordant when there's a disclosure panel to expand OR a
  // live resource to drill into. Missing rows without inline detail are
  // intentionally non-interactive — there's nowhere useful to go.
  const rowInteractive = expandable || (!isAbsent && !!onOpenResource)
  const ResourceIdentity = rowInteractive ? 'button' : 'div'
  const hookLabel = change.hookPhase || hook
  const canSyncResource = !!onSyncResource && isArgoResourceSyncEligible(change, declared, hookLabel)
  const syncDisabledReasonId = useId()
  const isWaveBlockedRow = !!(blockedBy && blockedBy.length > 0)
  const syncResourceButton = canSyncResource ? (
    <button
      type="button"
      onClick={() => { if (!syncResourceDisabledReason) onSyncResource(change.ref) }}
      aria-disabled={!!syncResourceDisabledReason}
      aria-describedby={syncResourceDisabledReason ? syncDisabledReasonId : undefined}
      className="inline-flex items-center justify-center gap-1.5 whitespace-nowrap rounded border border-theme-border bg-theme-base px-2 py-1 text-[11px] font-medium text-theme-text-secondary transition-colors hover:bg-theme-hover hover:text-theme-text-primary aria-disabled:cursor-not-allowed aria-disabled:opacity-50"
    >
      <RefreshCw className="h-3 w-3" />
      Sync resource
    </button>
  ) : null
  return (
    <div
      ref={registerRef}
      className={clsx(
        'group transition-colors',
        focused && 'bg-amber-500/10 ring-2 ring-inset ring-amber-500/60',
      )}
    >
      <div className={clsx('grid w-full gap-3 text-sm', RESOURCE_COLUMNS, TABLE_DENSITY.cellClass)}>
        <ResourceIdentity
          type={rowInteractive ? 'button' : undefined}
          onClick={rowInteractive ? handleRowClick : undefined}
          {...(expandable ? disclosure.buttonProps : undefined)}
          className={clsx(
            'min-w-0 text-left',
            rowInteractive ? 'cursor-pointer hover:text-theme-text-primary' : 'cursor-default',
          )}
        >
          <div className="flex items-baseline gap-2">
            {expandable ? (
              <CollapseChevron open={expanded} className="h-3.5 w-3.5 self-center" />
            ) : (
              <span aria-hidden="true" className="h-3.5 w-3.5 shrink-0" />
            )}
            <TruncatedText text={`${change.ref.kind} / ${change.ref.name}`} className="font-medium text-theme-text-primary" />
            {hookLabel && (
              <Tooltip content={`Sync hook: ${hookLabel}`} delay={200} wrapperClassName="shrink-0">
                <span className="rounded border border-violet-400/40 bg-violet-500/10 px-1.5 py-0.5 text-[10px] font-medium uppercase tracking-wide text-violet-700 dark:text-violet-400">
                  {hookLabel}
                </span>
              </Tooltip>
            )}
            {showRowWaveBlocker && blockedBy && blockedBy.length > 0 && (
              <Tooltip content={`Blocked by failed ${formatBlockedByNames(blockedBy)}`} delay={200} wrapperClassName="shrink-0">
                <Badge severity="warning" size="sm">Blocked by wave</Badge>
              </Tooltip>
            )}
            {/* Detail badges: surface that there's something to see in
                the expanded panel. Without these the user has no signal
                that clicking will reveal anything useful. The field count
                comes from the last-applied list, which can undercount on an
                Argo row (Argo's own list loads only on expand), so it is
                left off there. The OutOfSync badge already marks the row. */}
            {!canFullDiff && driftEntries.length > 0 && (
              <Tooltip content={`${driftEntries.length} field${driftEntries.length === 1 ? '' : 's'} differ from Git`} delay={200} wrapperClassName="shrink-0">
                <span className="rounded border border-amber-500/40 bg-amber-500/10 px-1.5 py-0.5 text-[10px] font-medium text-amber-700 dark:text-amber-400">
                  {driftEntries.length} diff
                </span>
              </Tooltip>
            )}
            {events.length > 0 && (
              <Tooltip content={`${events.length} recent event${events.length === 1 ? '' : 's'}`} delay={200} wrapperClassName="shrink-0">
                <span className={clsx(
                  'rounded border px-1.5 py-0.5 text-[10px] font-medium',
                  events.some((e) => e.type === 'Warning')
                    ? 'border-red-500/40 bg-red-500/10 text-red-700 dark:text-red-400'
                    : 'border-theme-border bg-theme-elevated text-theme-text-tertiary',
                )}>
                  {events.length} event{events.length === 1 ? '' : 's'}
                </span>
              </Tooltip>
            )}
          </div>
          <div className="ml-[18px] truncate text-xs text-theme-text-tertiary">{change.ref.namespace || '(cluster)'} {change.ref.group ? `· ${change.ref.group}` : ''}</div>
          {/* Per-resource sync error gets emphasis (red text) over the
              live health message — operators chasing a broken sync want
              the failure reason on the same row, not in a drawer. */}
          {change.syncError && (
            <Tooltip content={change.rawSyncError || change.syncError} delay={400} wrapperClassName="ml-[18px] mt-1 block max-w-full">
              <span className="line-clamp-3 text-xs text-red-600 dark:text-red-400">{change.syncError}</span>
            </Tooltip>
          )}
          {change.message && !change.syncError && <div className="ml-[18px] mt-1 line-clamp-2 text-xs text-theme-text-secondary">{change.message}</div>}
          {!change.syncError && (change.missing || !change.message) && explanation && (
            <div className="ml-[18px] mt-1 text-xs text-theme-text-tertiary">{explanation}</div>
          )}
        </ResourceIdentity>
        <div className="self-start">
          {syncUnavailable && normalizeSyncStatus(change.sync ?? change.category) === 'Unknown' ? (
            <Tooltip content="Sync unavailable — Argo CD hasn't compared this app against Git yet." delay={200} wrapperClassName="inline-flex">
              <span className="cursor-help select-none px-1 text-theme-text-tertiary" aria-label="Sync status unavailable">—</span>
            </Tooltip>
          ) : (
            <SyncStatusBadge sync={normalizeSyncStatus(change.sync ?? change.category)} />
          )}
        </div>
        <div className="flex flex-col items-start gap-1 self-start">
          <HealthStatusBadge health={changeHealth(change)} />
          {radarNote && (
            <Tooltip content={radarNote} delay={200} wrapperClassName="inline-flex">
              <span className="cursor-help select-none rounded border border-theme-border bg-theme-elevated/70 px-1.5 py-0.5 text-[10px] leading-3 text-theme-text-tertiary">
                Detected by Radar
              </span>
            </Tooltip>
          )}
        </div>
        <div className="flex min-w-0 flex-col items-end gap-1.5 self-start">
          {syncResourceButton && syncResourceDisabledReason ? (
            <>
              <span id={syncDisabledReasonId} className="sr-only">{syncResourceDisabledReason}</span>
              <Tooltip preserveWords content={syncResourceDisabledReason} delay={200} wrapperClassName="block">
                {syncResourceButton}
              </Tooltip>
            </>
          ) : syncResourceButton && isWaveBlockedRow ? (
            <Tooltip preserveWords content="Skips failed blocker — runs selective sync without hooks." delay={200} wrapperClassName="block">
              {syncResourceButton}
            </Tooltip>
          ) : syncResourceButton}
          {/* Three affordance states:
              - Live resource (not Missing): "Open resource →" opens the
                K8s drawer.
              - Missing resource WITH a recognized Git host: "View in Git →"
                opens the source directory in a new tab.
              - Missing resource without recognized host: nothing — the
                row's own explanation copy is the surface; we don't fake
                an action that wouldn't help. */}
          {!isAbsent && onOpenResource && (
            <button
              type="button"
              onClick={() => onOpenResource(change.ref)}
              aria-label={`Open resource: ${change.ref.kind} ${change.ref.name}`}
              title={`Open ${change.ref.kind} ${change.ref.name}`}
              className="rounded px-2 py-1 text-right text-[11px] font-medium text-accent-text hover:bg-theme-hover hover:underline"
            >
              Open resource →
            </button>
          )}
          {isAbsent && sourceTreeURL && (
            <Tooltip content="Open the source directory in Git — the live resource doesn't exist yet" delay={300}>
              <a
                href={sourceTreeURL}
                target="_blank"
                rel="noopener noreferrer"
                onClick={(e) => e.stopPropagation()}
                className="inline-block rounded border border-theme-border bg-theme-base px-2 py-0.5 text-[11px] text-theme-text-secondary opacity-70 transition-all hover:bg-theme-hover hover:text-theme-text-primary group-hover:opacity-100"
              >
                View in Git →
              </a>
            </Tooltip>
          )}
          {isAbsent && !sourceTreeURL && (
            <span className="block text-[11px] italic text-theme-text-tertiary">
              No live resource
            </span>
          )}
        </div>
      </div>
      {expandable && (
        <Collapse open={expanded} mountLazily id={disclosure.panelId}>
          <div className="border-t border-theme-border bg-theme-base/40 px-4 py-3">
            {/* The last-applied list only knows what was applied at the last
                sync, so it misses a Git change that hasn't synced yet. When
                Argo's diff can load, it owns the field list and shows this
                one only if that load fails. */}
            {!canFullDiff && driftEntries.length > 0 && (
              <>
                <DriftPanel drift={change.drift!} />
                {argoDiffPrompt && <ArgoDiffDriftFootnote prompt={argoDiffPrompt} />}
              </>
            )}
            {argoDiffPrompt && driftEntries.length === 0 && (
              <ArgoDiffRowPrompt prompt={argoDiffPrompt} />
            )}
            {events.length > 0 && <RecentEventsPanel events={events} />}
            {/* Expanding a row IS the request to see its diff — render it inline
                rather than behind a second "Full diff" click. The capability is
                already gated on a live Argo connection, so this only mounts (and
                fetches) when the diff can actually be served. */}
            {canFullDiff && (
              <div className={clsx(events.length > 0 && 'mt-3')}>
                {renderResourceDiff?.(change.ref, change.drift)}
              </div>
            )}
          </div>
        </Collapse>
      )}
    </div>
  )
}

interface ArgoDiffPromptProps {
  configured: boolean
  onOpenSettings: () => void
  settingsNote?: string
}

function ArgoDiffRowPrompt({ prompt }: { prompt: ArgoDiffPromptProps }) {
  const handleClick = (e: MouseEvent<HTMLButtonElement>) => {
    e.stopPropagation()
    prompt.onOpenSettings()
  }
  return (
    <p className="text-xs text-theme-text-secondary">
      {prompt.configured ? (
        <>
          Argo CD&apos;s diff isn&apos;t available right now (the connection is down or the token isn&apos;t authorized).{' '}
          {prompt.settingsNote && <>{prompt.settingsNote} </>}
          <button type="button" onClick={handleClick} className="font-medium text-accent-text hover:underline">
            Check Argo CD in Settings
          </button>.
        </>
      ) : (
        <>
          Argo CD marks this resource out of sync, but Radar can&apos;t see which fields differ.{' '}
          {prompt.settingsNote && <>{prompt.settingsNote} </>}
          <button type="button" onClick={handleClick} className="font-medium text-accent-text hover:underline">
            Connect Argo CD
          </button>{' '}
          to see Argo&apos;s own diff here.
        </>
      )}
    </p>
  )
}

function ArgoDiffDriftFootnote({ prompt }: { prompt: ArgoDiffPromptProps }) {
  const handleClick = (e: MouseEvent<HTMLButtonElement>) => {
    e.stopPropagation()
    prompt.onOpenSettings()
  }
  return (
    <p className="mt-2 text-[11px] text-theme-text-tertiary">
      From the last apply, so it can miss Git changes that haven&apos;t synced yet.{' '}
      {prompt.settingsNote && <>{prompt.settingsNote} </>}
      {prompt.configured ? (
        <>
          <button type="button" onClick={handleClick} className="font-medium text-accent-text hover:underline">
            Check Argo CD in Settings
          </button>.
        </>
      ) : (
        <>
          <button type="button" onClick={handleClick} className="font-medium text-accent-text hover:underline">
            Connect Argo CD
          </button>{' '}
          for Argo&apos;s own diff.
        </>
      )}
    </p>
  )
}

// RecentEventsPanel surfaces the last few events involving this resource.
// Warning events get a red bar so the eye lands on them; normals are
// muted. Aggregation count (when present) is a critical signal — "this
// failed 47 times" is very different from "this failed once".
function RecentEventsPanel({ events }: { events: NonNullable<GitOpsChange['recentEvents']> }) {
  return (
    <div className="mt-3 first:mt-0">
      <h4 className="mb-2 text-[11px] font-semibold uppercase tracking-wide text-theme-text-tertiary">Recent events</h4>
      <div className="space-y-1">
        {events.map((e, i) => {
          const isWarning = e.type === 'Warning'
          return (
            <div
              key={`${e.reason}-${e.lastTimestamp}-${i}`}
              className={clsx(
                'rounded border px-2 py-1.5 text-[11px]',
                isWarning ? 'border-red-500/40 bg-red-500/5' : 'border-theme-border bg-theme-base',
              )}
            >
              <div className="flex items-baseline gap-2">
                <span className={clsx('font-semibold', isWarning ? 'text-red-700 dark:text-red-400' : 'text-theme-text-primary')}>
                  {e.reason}
                </span>
                {e.count && e.count > 1 && (
                  <span className="text-[10px] text-theme-text-tertiary">×{e.count}</span>
                )}
                <span className="ml-auto text-[10px] text-theme-text-tertiary">{formatRelativeAgeTime(e.lastTimestamp, '')}</span>
              </div>
              <p className="mt-0.5 text-theme-text-secondary">{e.message}</p>
            </div>
          )
        })}
      </div>
    </div>
  )
}

interface GitOpsActivityInsightViewProps {
  insight?: GitOpsInsight | null
  error?: Error | null
  onRetry?: () => void
  // Optional rollback callback. When provided AND insight.capabilities.rollback
  // is true, history rows with an ID expose a Rollback button that fires this
  // with the target entry. The consumer is responsible for the confirmation
  // dialog + the actual mutation.
  rollbackDisabledReason?: string
  onRollback?: (item: GitOpsHistoryItem) => void
  // Set when the connected Radar is too old to roll back: every Rollback
  // renders disabled, with the upgrade note above the history.
  rollbackUpgrade?: RadarUpgradeRequirement | null
  rollbackBlockedReason?: string
  // Optional host-wired cross-revision diff renderer for Argo CD history rows.
  // When provided and at least two retained renderable revisions exist with
  // distinct commits, eligible rows offer an inline Compare panel with a
  // base-revision picker.
  renderHistoryDiff?: (params: { base: GitOpsComparableHistoryItem; target: GitOpsComparableHistoryItem }) => ReactNode
}

type ActivityFilter = 'all' | 'syncs' | 'events'

function formatExactActivityTime(iso?: string): string | undefined {
  if (!iso) return undefined
  const ms = Date.parse(iso)
  if (!Number.isFinite(ms)) return undefined
  const date = new Date(ms)
  const local = date.toLocaleString([], {
    month: 'short',
    day: 'numeric',
    hour: 'numeric',
    minute: '2-digit',
    second: '2-digit',
    timeZoneName: 'short',
  })
  const utc = date.toISOString().replace(/\.\d{3}Z$/, 'Z')
  return `${local} (${utc})`
}

function formatCompareOptionTime(iso?: string): string {
  if (!iso) return ''
  const ms = Date.parse(iso)
  if (!Number.isFinite(ms)) return ''
  const age = formatRelativeAgeTime(iso)
  if (Date.now() - ms >= 24 * 60 * 60 * 1000) {
    const shortDate = new Date(ms).toLocaleDateString(undefined, { month: 'short', day: 'numeric' })
    return ` (${shortDate} · ${age})`
  }
  return ` (${age})`
}

function isComparableHistoryItem(item: GitOpsHistoryItem): item is GitOpsComparableHistoryItem {
  return item.kind !== 'event' && item.kind !== 'condition' && !!item.id && !!item.revision && !!item.git?.renderable
}

export function GitOpsActivityInsightView({ insight, error, onRetry, onRollback, rollbackDisabledReason, rollbackUpgrade, rollbackBlockedReason, renderHistoryDiff }: GitOpsActivityInsightViewProps) {
  const [filter, setFilter] = useState<ActivityFilter>('all')
  const appKey = insight?.summary
    ? `${insight.summary.tool}:${insight.summary.kind}:${insight.summary.namespace ?? ''}:${insight.summary.name}`
    : ''
  const [prevAppKey, setPrevAppKey] = useState(appKey)
  if (prevAppKey !== appKey) {
    setPrevAppKey(appKey)
    if (filter !== 'all') setFilter('all')
  }
  const allItems = insight?.history ?? []
  const eventCount = allItems.filter((item) => item.kind === 'event').length
  const nonEventCount = allItems.length - eventCount
  const showFilter = eventCount > 0 && nonEventCount > 0
  if (!showFilter && filter !== 'all') {
    setFilter('all')
  }
  if (error && !insight) return <InsightErrorState error={error} />
  if (!insight) return <PaneLoader label="Loading GitOps activity…" className="h-full" />
  const activeFilter: ActivityFilter = showFilter ? filter : 'all'
  const visibleItems = activeFilter === 'all'
    ? allItems
    : activeFilter === 'events'
      ? allItems.filter((item) => item.kind === 'event')
      : allItems.filter((item) => item.kind !== 'event')
  const tool = insight.summary?.tool
  const isArgoTool = tool === 'argocd'
  const supportsRootEvents = tool === 'argocd' || tool === 'fluxcd'
  const nonEventFilterLabel = tool === 'argocd' ? 'Syncs' : 'History'
  const rootEventsStatus = insight.summary?.rootEventsStatus
  const rootKindLabel = insight.summary?.kind || 'resource'
  const rootNamespace = insight.summary?.namespace
  const canRollback = !!insight.capabilities?.rollback && !!onRollback
  const upgrade = canRollback ? rollbackUpgrade ?? null : null
  // Auto-sync makes rollback futile — the controller would re-sync to HEAD
  // immediately. Argo's own Web UI disables the button in this state. Detect
  // by autoSyncMode prefix so "Auto · prune", "Auto · self-heal", etc. all match.
  const autoSyncBlocksRollback = (insight.summary?.autoSyncMode ?? '').toLowerCase().startsWith('auto')
  const eventsNotReadable = rootEventsStatus === 'denied' || rootEventsStatus === 'unavailable'
  const emptyLabel = rootEventsStatus === 'pending' && activeFilter !== 'syncs'
    ? 'Loading Kubernetes events…'
    : activeFilter === 'events'
      ? 'No recent Kubernetes events.'
      : eventsNotReadable
        ? (isArgoTool && insight.summary?.kind === 'Application' ? 'No sync history recorded yet.' : 'No recorded history yet.')
        : supportsRootEvents
          ? 'No recorded activity yet.'
          : 'No deployments yet.'
  const showEventsCoverageNote = activeFilter !== 'syncs' && !!rootEventsStatus && rootEventsStatus !== 'ok' && !(visibleItems.length === 0 && rootEventsStatus === 'pending')
  const showEventsScopeFooter = supportsRootEvents && activeFilter !== 'syncs' && (!rootEventsStatus || rootEventsStatus === 'ok') && (rootEventsStatus === 'ok' || eventCount > 0) && (insight.summary?.rootEventsTruncated || eventCount > 0 || allItems.length > 0)
  const hasManagedResourceEvents = tool === 'argocd' && !insight.summary?.remoteDestination
  const errorStatus = (error as { status?: number } | null)?.status
  const refreshErrorTerminal = errorStatus === 401 || errorStatus === 403 || errorStatus === 404
  const refreshErrorMessage = errorStatus === 401 || errorStatus === 403
    ? "Activity couldn't refresh — access denied. Showing last loaded data."
    : errorStatus === 404
      ? "Activity couldn't refresh — resource not found. Showing last loaded data."
      : "Activity couldn't refresh — showing last loaded data."
  const historyRevItems = allItems.filter((i) => i.kind !== 'event' && i.kind !== 'condition' && !!i.id && !!i.revision)
  const distinctHistoryRevs = new Set(historyRevItems.map((i) => i.revision)).size
  const distinctRenderableRevs = new Set(allItems.filter(isComparableHistoryItem).map((i) => i.revision)).size
  const hasCompare = !!renderHistoryDiff && distinctRenderableRevs >= 2
  const compareUnavailableReason = isArgoTool && !!renderHistoryDiff && !!insight.capabilities?.argoDiffAvailable && !hasCompare && distinctRenderableRevs === 1 && distinctHistoryRevs >= 2
    ? 'Inline Compare is unavailable because earlier revisions used different source settings.'
    : undefined
  const hasOmittedCompareRevs = hasCompare && historyRevItems.some((i) => !isComparableHistoryItem(i))
  const rollbackReady = canRollback && !upgrade && !rollbackBlockedReason && !rollbackDisabledReason && !autoSyncBlocksRollback
  const headerHint = rollbackReady && hasCompare
    ? 'Compare single-source revisions with matching source settings, or roll back eligible revisions.'
    : rollbackReady
      ? 'Eligible revisions can be rolled back to.'
      : hasCompare
        ? 'Compare single-source revisions with matching source settings inline.'
        : isArgoTool && !!renderHistoryDiff && !!insight.capabilities?.argoDiffAvailable && distinctHistoryRevs >= 2
          ? 'Inline Compare is available for in-cluster single-source Git apps with at least two revisions using matching source settings.'
          : undefined
  return (
    <div className="h-full overflow-auto bg-theme-base p-4">
      {/* Activity is the only section here. The current operation surfaces as
          the top history row (phase + message + finishedAt come from
          operationState). Issues live in GitOpsIssuesBand at page top. */}
      <section className="rounded-md border border-theme-border bg-theme-surface">
        <SectionHeader
          icon={Clock3}
          title={supportsRootEvents || eventCount > 0 ? 'Activity' : 'History'}
          hint={headerHint}
          right={showFilter ? (
            <div role="group" aria-label="Filter activity" className="inline-flex rounded-md border border-theme-border bg-theme-base p-0.5 text-[11px]">
              {([
                { id: 'all', label: 'All' },
                { id: 'syncs', label: nonEventFilterLabel },
                { id: 'events', label: `Events (${eventCount})` },
              ] as const).map((opt) => (
                <button
                  key={opt.id}
                  type="button"
                  aria-pressed={activeFilter === opt.id}
                  onClick={() => setFilter(opt.id)}
                  className={clsx(
                    'rounded px-2 py-0.5 font-medium transition-colors',
                    activeFilter === opt.id
                      ? 'bg-theme-surface text-theme-text-primary shadow-theme-sm'
                      : 'text-theme-text-secondary hover:text-theme-text-primary',
                  )}
                >
                  {opt.label}
                </button>
              ))}
            </div>
          ) : undefined}
        />
        {error && (
          <div role="status" className="flex flex-wrap items-center justify-between gap-2 border-b border-amber-500/30 bg-amber-500/[0.06] px-4 py-2 text-xs text-warning-text">
            <span className="inline-flex items-center gap-1.5">
              <AlertTriangle className="h-3.5 w-3.5 shrink-0" />
              <span>{refreshErrorMessage}</span>
            </span>
            {onRetry && !refreshErrorTerminal && (
              <button
                type="button"
                onClick={onRetry}
                className="inline-flex items-center gap-1 rounded border border-amber-500/40 bg-theme-surface px-2 py-0.5 text-[11px] font-medium text-theme-text-primary hover:bg-theme-hover"
              >
                <RefreshCw className="h-3 w-3" />
                Retry
              </button>
            )}
          </div>
        )}
        {upgrade && <RadarUpgradeNote requirement={upgrade} className="border-b border-theme-border px-4 py-2.5" />}
        {canRollback && rollbackBlockedReason && <p className="border-b border-theme-border px-4 py-2.5 text-xs text-theme-text-secondary">{rollbackBlockedReason}</p>}
        {showEventsCoverageNote && (
          <div role="status" className="flex items-center gap-2 border-b border-theme-border bg-theme-well/40 px-4 py-2 text-xs text-theme-text-secondary">
            {rootEventsStatus === 'pending' ? (
              <>
                <Loader2 className="h-3.5 w-3.5 shrink-0 animate-spin text-theme-text-tertiary" />
                <span>Loading Kubernetes events…</span>
              </>
            ) : rootEventsStatus === 'denied' ? (
              <>
                <Info className="h-3.5 w-3.5 shrink-0 text-theme-text-tertiary" />
                <span>
                  Kubernetes events unavailable — requires permission to list events
                  {rootNamespace ? <> in <code className="font-mono text-[11px] text-theme-text-primary">{rootNamespace}</code></> : ''}.
                </span>
              </>
            ) : (
              <>
                <Info className="h-3.5 w-3.5 shrink-0 text-theme-text-tertiary" />
                <span>Kubernetes events are currently unavailable.</span>
              </>
            )}
          </div>
        )}
        {compareUnavailableReason && <p className="border-b border-theme-border px-4 py-2 text-xs text-theme-text-tertiary">{compareUnavailableReason}</p>}
        <HistoryRows
          key={appKey}
          items={visibleItems}
          emptyLabel={emptyLabel}
          hideEventTag={activeFilter === 'events'}
          isArgoTool={isArgoTool}
          hasOmittedCompareRevs={hasOmittedCompareRevs}
          canRollback={canRollback}
          // A newer Radar comes first, then the role: without patch access, disabling auto-sync is not an option either.
          rollbackBlockedReason={rollbackBlockedReason || (upgrade
            ? radarUpgradeNoteText(upgrade)
            : rollbackDisabledReason || (autoSyncBlocksRollback
              ? 'Disable auto-sync before rolling back. Otherwise Argo CD may sync back to the Git target revision.'
              : undefined))}
          onRollback={onRollback}
          renderHistoryDiff={renderHistoryDiff}
        />
        {showEventsScopeFooter && (
          <p className="border-t border-theme-border px-4 py-2 text-[11px] text-theme-text-tertiary">
            {insight.summary?.rootEventsTruncated
              ? `Showing ${insight.summary.rootEventsCap || 20} notable events for this ${rootKindLabel} (warnings prioritized); some events are not shown, and older events may have expired after Kubernetes retention.`
              : hasManagedResourceEvents
                ? `Includes recent Kubernetes events for this ${rootKindLabel} (older events expire after Kubernetes retention; managed-resource events appear under Resources).`
                : `Includes recent Kubernetes events for this ${rootKindLabel} (older events expire after Kubernetes retention; events for managed resources aren't shown here).`}
          </p>
        )}
      </section>
    </div>
  )
}

function stableHistoryRowKeys(items: GitOpsHistoryItem[]): string[] {
  const counts = new Map<string, number>()
  return items.map((item) => {
    let base: string
    if (item.kind === 'event') {
      base = `ev:${item.reason || item.id || ''}:${item.deployedAt || ''}:${item.message || ''}`
    } else if (item.kind === 'condition') {
      base = `cond:${item.id || ''}:${item.deployedAt || ''}`
    } else if (item.id) {
      base = `rev:${item.id}`
    } else {
      base = `op:${item.startedAt || item.deployedAt || ''}:${item.revision || ''}`
    }
    const n = (counts.get(base) ?? 0) + 1
    counts.set(base, n)
    return n === 1 ? base : `${base}#${n}`
  })
}

function defaultCompareSelection(
  row: GitOpsComparableHistoryItem,
  candidates: GitOpsComparableHistoryItem[],
): { other: GitOpsComparableHistoryItem; swapped: boolean } | undefined {
  if (candidates.length === 0) return undefined
  const rowNum = Number(row.id)
  if (Number.isInteger(rowNum)) {
    let bestOlder: GitOpsComparableHistoryItem | undefined
    let bestOlderID = -Infinity
    let bestNewer: GitOpsComparableHistoryItem | undefined
    let bestNewerID = Infinity
    for (const c of candidates) {
      const cid = Number(c.id)
      if (!Number.isInteger(cid)) continue
      if (cid < rowNum && cid > bestOlderID) {
        bestOlderID = cid
        bestOlder = c
      } else if (cid > rowNum && cid < bestNewerID) {
        bestNewerID = cid
        bestNewer = c
      }
    }
    if (bestOlder) return { other: bestOlder, swapped: false }
    if (bestNewer) return { other: bestNewer, swapped: true }
  }
  return { other: candidates[0]!, swapped: false }
}

// Vertical timeline; left-gutter dot color encodes outcome at a glance.
function HistoryRows({
  items,
  emptyLabel = 'No deployments yet.',
  hideEventTag = false,
  isArgoTool = false,
  hasOmittedCompareRevs = false,
  canRollback = false,
  rollbackBlockedReason,
  onRollback,
  renderHistoryDiff,
}: {
  items: GitOpsHistoryItem[]
  emptyLabel?: string
  hideEventTag?: boolean
  isArgoTool?: boolean
  hasOmittedCompareRevs?: boolean
  canRollback?: boolean
  // When set, the Rollback button renders disabled with this string as the
  // tooltip explaining why. Null/undefined means rollback is enabled normally.
  rollbackBlockedReason?: string
  onRollback?: (item: GitOpsHistoryItem) => void
  renderHistoryDiff?: (params: { base: GitOpsComparableHistoryItem; target: GitOpsComparableHistoryItem }) => ReactNode
}) {
  const rollbackDescriptionId = useId()
  const [openCompare, setOpenCompare] = useState<{ id: string; revision: string } | null>(null)
  const [otherByRow, setOtherByRow] = useState<Record<string, { id: string; revision: string }>>({})
  const [swappedByRow, setSwappedByRow] = useState<Record<string, boolean>>({})

  if (items.length === 0) {
    return (
      <div className="flex items-center gap-3 px-4 py-6 text-sm text-theme-text-tertiary">
        <span className="h-2 w-2 rounded-full border border-dashed border-theme-text-tertiary" />
        <span>{emptyLabel}</span>
      </div>
    )
  }

  const rowKeys = stableHistoryRowKeys(items)
  const renderableItems = renderHistoryDiff ? items.filter(isComparableHistoryItem) : []
  const hasDistinctRenderable = new Set(renderableItems.map((i) => i.revision)).size >= 2

  return (
    <ol className="px-4 py-3">
      {items.map((item, index) => {
        const rowKey = rowKeys[index]!
        const isLast = index === items.length - 1
        const comparable = hasDistinctRenderable && isComparableHistoryItem(item)
        const compareOpen = comparable && openCompare?.id === item.id && openCompare.revision === item.revision
        const compareCandidates = compareOpen
          ? renderableItems.filter((other) => other.id !== item.id && other.revision !== item.revision)
          : []
        const defaultSel = compareOpen ? defaultCompareSelection(item, compareCandidates) : undefined
        const storedOther = comparable ? otherByRow[item.id] : undefined
        const selectedOther = compareOpen
          ? (storedOther !== undefined
              ? compareCandidates.find((c) => c.id === storedOther.id && c.revision === storedOther.revision)
              : defaultSel?.other)
          : undefined
        const evictedOtherId = compareOpen && storedOther !== undefined && !selectedOther
          ? storedOther.id
          : undefined
        const isSwapped = compareOpen
          ? (swappedByRow[item.id] ?? defaultSel?.swapped ?? false)
          : false

        return (
          <HistoryRow
            key={rowKey}
            rowKey={rowKey}
            item={item}
            hideEventTag={hideEventTag}
            isArgoTool={isArgoTool}
            hasOmittedCompareRevs={hasOmittedCompareRevs}
            isLast={isLast}
            canRollback={canRollback}
            rollbackBlockedReason={rollbackBlockedReason}
            rollbackDescriptionId={rollbackDescriptionId}
            onRollback={onRollback}
            canCompare={comparable}
            compareOpen={compareOpen}
            compareCandidates={compareCandidates}
            selectedOther={selectedOther}
            evictedOtherId={evictedOtherId}
            isSwapped={isSwapped}
            onToggleCompare={() => {
              if (!item.id || !isComparableHistoryItem(item)) return
              if (openCompare?.id === item.id && openCompare.revision === item.revision) {
                setOpenCompare(null)
                return
              }
              const candidates = renderableItems.filter((other) => other.id !== item.id && other.revision !== item.revision)
              const existing = otherByRow[item.id]
              const existingStillValid = existing && candidates.some((c) => c.id === existing.id && c.revision === existing.revision)
              if (!existingStillValid) {
                const initial = defaultCompareSelection(item, candidates)
                if (initial) {
                  setOtherByRow((prev) => ({ ...prev, [item.id!]: { id: initial.other.id, revision: initial.other.revision } }))
                  setSwappedByRow((prev) => ({ ...prev, [item.id!]: initial.swapped }))
                }
              }
              setOpenCompare({ id: item.id, revision: item.revision })
            }}
            onSelectOther={(otherId) => {
              if (!item.id) return
              const chosen = compareCandidates.find((c) => c.id === otherId)
              if (chosen) {
                setOtherByRow((prev) => ({ ...prev, [item.id!]: { id: chosen.id, revision: chosen.revision } }))
              }
            }}
            onToggleSwap={() => {
              if (item.id) setSwappedByRow((prev) => ({ ...prev, [item.id!]: !isSwapped }))
            }}
            renderHistoryDiff={renderHistoryDiff}
          />
        )
      })}
    </ol>
  )
}

function HistoryRow({
  rowKey,
  item,
  hideEventTag,
  isArgoTool,
  hasOmittedCompareRevs,
  isLast,
  canRollback,
  rollbackBlockedReason,
  rollbackDescriptionId,
  onRollback,
  canCompare,
  compareOpen,
  compareCandidates,
  selectedOther,
  evictedOtherId,
  isSwapped,
  onToggleCompare,
  onSelectOther,
  onToggleSwap,
  renderHistoryDiff,
}: {
  rowKey: string
  item: GitOpsHistoryItem
  hideEventTag: boolean
  isArgoTool: boolean
  hasOmittedCompareRevs: boolean
  isLast: boolean
  canRollback: boolean
  rollbackBlockedReason?: string
  rollbackDescriptionId: string
  onRollback?: (item: GitOpsHistoryItem) => void
  canCompare: boolean
  compareOpen: boolean
  compareCandidates: GitOpsComparableHistoryItem[]
  selectedOther?: GitOpsComparableHistoryItem
  evictedOtherId?: string
  isSwapped: boolean
  onToggleCompare: () => void
  onSelectOther: (otherId: string) => void
  onToggleSwap: () => void
  renderHistoryDiff?: (params: { base: GitOpsComparableHistoryItem; target: GitOpsComparableHistoryItem }) => ReactNode
}) {
  const tone = entryTone(item)
  const sourceDisplay = compactSource(item.source)
  const isNonRevision = item.kind === 'event' || item.kind === 'condition'
  const showRollback = canRollback && !isNonRevision && !!item.id && !!onRollback
  const blockedReason = historyRollbackBlockedReason(item, rollbackBlockedReason)
  const descriptionId = blockedReason ? `${rollbackDescriptionId}-${rowKey}` : undefined
  const compareDisclosure = useDisclosure(compareOpen)
  const compareSelectId = useId()

  type CompareSnapshot = {
    row: GitOpsComparableHistoryItem
    candidates: GitOpsComparableHistoryItem[]
    other?: GitOpsComparableHistoryItem
    evictedOtherId?: string
    swapped: boolean
  }
  const [lastCompare, setLastCompare] = useState<CompareSnapshot | null>(null)
  const currentCompare: CompareSnapshot | null = compareOpen && isComparableHistoryItem(item) && (selectedOther || evictedOtherId)
    ? { row: item, candidates: compareCandidates, other: selectedOther, evictedOtherId, swapped: isSwapped }
    : null
  const currentRowId = currentCompare?.row.id
  const currentRowRev = currentCompare?.row.revision
  const currentOtherId = currentCompare?.other?.id
  const currentOtherRev = currentCompare?.other?.revision
  const currentEvicted = currentCompare?.evictedOtherId
  const currentSwapped = currentCompare?.swapped
  useEffect(() => {
    if (currentCompare) {
      setLastCompare(currentCompare)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps -- snapshot committed compare state only when values change
  }, [currentRowId, currentRowRev, currentOtherId, currentOtherRev, currentEvicted, currentSwapped, compareCandidates])
  const activeCompare = compareOpen
    ? currentCompare
    : (lastCompare && lastCompare.row.revision === item.revision ? lastCompare : null)

  const isArgoRevision = isArgoTool && !isNonRevision && !!item.id && !!item.revision
  const formattedEvent = item.kind === 'event' ? formatActivityEventHeading(item) : null
  const heading = formattedEvent
    ? formattedEvent.heading
    : item.kind === 'condition' && item.id
      ? `${item.id} condition`
      : item.revision
  const bodyMessage = formattedEvent ? formattedEvent.detailMessage : item.message
  const exactLastTime = formatExactActivityTime(item.deployedAt)
  const exactFirstTime = item.firstAt && item.firstAt !== item.deployedAt ? formatExactActivityTime(item.firstAt) : undefined
  const showFirstSpan = !!item.firstAt && item.firstAt !== item.deployedAt
  const eventMetaParts: ReactNode[] = []
  if (item.kind === 'event') {
    if (!hideEventTag) {
      eventMetaParts.push(<span key="tag" className="text-[10px] font-medium uppercase tracking-wide">Event</span>)
    }
    if (formattedEvent?.rawReason) {
      eventMetaParts.push(<span key="reason" className="font-mono text-[10px]">{formattedEvent.rawReason}</span>)
    }
    if (item.runs && item.runs > 1) {
      eventMetaParts.push(<span key="runs" className="font-mono text-[10px]">×{item.runs}</span>)
    }
    if (item.deployedAt) {
      eventMetaParts.push(
        <Tooltip key="last" content={exactLastTime ?? ''} disabled={!exactLastTime} delay={200}>
          <span>{showFirstSpan ? `last ${formatRelativeAgeTime(item.deployedAt)}` : formatRelativeAgeTime(item.deployedAt)}</span>
        </Tooltip>,
      )
    }
  }

  return (
    <li className="group relative grid grid-cols-[16px_minmax(0,1fr)] gap-3 pb-4 last:pb-0">
      <div className="relative flex justify-center">
        {!isLast && <span className="absolute left-1/2 top-3 h-full w-[2px] -translate-x-1/2 bg-theme-text-tertiary/30" />}
        <Tooltip content={tone.label || item.phase || tone.inferredFrom || 'unknown'} delay={120}>
          <span className={clsx('relative mt-1 h-2.5 w-2.5 rounded-full ring-2 ring-theme-surface', tone.dot)} />
        </Tooltip>
      </div>
      <div className="min-w-0 text-sm">
        <div className="flex flex-wrap items-baseline gap-x-2 gap-y-0.5">
          {isArgoRevision ? (
            <Tooltip content={item.revision} delay={300}>
              <span className="font-mono text-xs text-theme-text-primary">
                #{item.id} · {shortRevisionForCommit(item.revision!)}
              </span>
            </Tooltip>
          ) : (
            <span className={clsx(
              'text-xs text-theme-text-primary',
              formattedEvent?.humanReadable ? 'font-medium' : 'font-mono',
            )}>
              {heading || item.phase || '-'}
            </span>
          )}
          <PhaseChip phase={item.phase} message={item.message} isEvent={item.kind === 'event'} />
          {item.kind === 'event' ? (
            eventMetaParts.length > 0 && (
              <span className="inline-flex flex-wrap items-baseline gap-1 text-[11px] text-theme-text-tertiary">
                {eventMetaParts.map((part, i) => (
                  <Fragment key={i}>
                    {i > 0 && <span aria-hidden="true">·</span>}
                    {part}
                  </Fragment>
                ))}
              </span>
            )
          ) : (
            <Tooltip content={exactLastTime ?? ''} disabled={!exactLastTime} delay={200}>
              <span className="text-[11px] text-theme-text-tertiary">{formatRelativeAgeTime(item.deployedAt)}</span>
            </Tooltip>
          )}
          {item.duration && <span className="text-[11px] text-theme-text-tertiary">took {formatFluxDuration(item.duration)}</span>}
          {item.kind === 'revision' && item.runs ? <span className="text-[11px] text-theme-text-tertiary">{item.runs} {item.runs === 1 ? 'run' : 'runs'}</span> : null}
          {showFirstSpan && (
            <Tooltip content={exactFirstTime ?? ''} disabled={!exactFirstTime} delay={200}>
              <span className="text-[11px] text-theme-text-tertiary">first {formatRelativeAgeTime(item.firstAt)}</span>
            </Tooltip>
          )}
          {item.initiatedBy && (
            <span className="text-[11px] text-theme-text-tertiary">by {item.initiatedBy}</span>
          )}
          {(canCompare || showRollback) && (
            <div className="ml-auto flex items-center gap-1.5">
              {canCompare && item.id && (
                <button
                  type="button"
                  {...compareDisclosure.buttonProps}
                  onClick={onToggleCompare}
                  className={clsx(
                    'inline-flex items-center gap-1 rounded border px-1.5 py-0.5 text-[10px] transition-opacity',
                    compareOpen
                      ? 'selection selection-text selection-ring border-transparent opacity-100'
                      : 'border-theme-border bg-theme-elevated text-theme-text-secondary opacity-75 hover:bg-theme-hover hover:text-theme-text-primary hover:opacity-100 focus-visible:opacity-100 group-hover:opacity-100',
                  )}
                >
                  <GitCompare className="h-3 w-3" />
                  Compare
                </button>
              )}
              {showRollback && (
                <>
                  {descriptionId && <span id={descriptionId} className="sr-only">{blockedReason}</span>}
                  <Tooltip
                    preserveWords
                    content={blockedReason || `Roll back to revision ${item.revision || `#${item.id}`}`}
                    delay={200}
                  >
                    <button
                      type="button"
                      onClick={() => !blockedReason && onRollback?.(item)}
                      aria-disabled={!!blockedReason}
                      aria-describedby={descriptionId}
                      className={clsx(
                        'rounded border px-1.5 py-0.5 text-[10px] transition-opacity',
                        blockedReason
                          ? 'cursor-not-allowed border-theme-border bg-theme-base text-theme-text-tertiary'
                          : 'border-theme-border bg-theme-elevated text-theme-text-secondary opacity-40 hover:bg-theme-hover hover:text-theme-text-primary hover:opacity-100 focus-visible:opacity-100 group-hover:opacity-100'
                      )}
                    >
                      Rollback
                    </button>
                  </Tooltip>
                </>
              )}
            </div>
          )}
        </div>
        {sourceDisplay && (
          <Tooltip content={item.source} delay={400} wrapperClassName="mt-0.5 block max-w-full">
            <span className="block truncate text-xs text-theme-text-secondary">{sourceDisplay}</span>
          </Tooltip>
        )}
        {bodyMessage && (
          <Tooltip content={item.rawMessage || item.message} delay={400} wrapperClassName="mt-0.5 block max-w-full">
            <div className={clsx('line-clamp-2 text-[11px]', sourceDisplay ? 'text-theme-text-tertiary' : 'text-theme-text-secondary')}>{bodyMessage}</div>
          </Tooltip>
        )}
        {canCompare && isComparableHistoryItem(item) && (
          <Collapse open={compareOpen} unmountOnExit id={compareDisclosure.panelId}>
            {activeCompare && (() => {
              const rowItem = activeCompare.row
              const other = activeCompare.other
              const fromItem = other ? (activeCompare.swapped ? rowItem : other) : undefined
              const toItem = other ? (activeCompare.swapped ? other : rowItem) : undefined
              const repoURL = toItem?.git?.repoURL || fromItem?.git?.repoURL || ''
              const compareHref = repoURL && fromItem?.revision && toItem?.revision
                ? compareSyncURL(repoURL, fromItem.revision, toItem.revision)
                : null
              const otherSelect = (
                <select
                  id={compareSelectId}
                  aria-label={activeCompare.swapped ? 'To: compare target revision' : 'From: compare base revision'}
                  value={other ? other.id : ''}
                  onChange={(e) => {
                    if (e.target.value) onSelectOther(e.target.value)
                  }}
                  className="rounded border border-theme-border bg-theme-field px-2 py-0.5 font-mono text-[11px] text-theme-text-primary focus:outline-none focus:ring-1 focus:ring-accent"
                >
                  {!other && activeCompare.evictedOtherId && (
                    <option value="" disabled>
                      #{activeCompare.evictedOtherId} (no longer retained)
                    </option>
                  )}
                  {activeCompare.candidates.map((c) => (
                    <option key={c.id} value={c.id}>
                      #{c.id} · {shortRevisionForCommit(c.revision)}{formatCompareOptionTime(c.deployedAt)}
                    </option>
                  ))}
                </select>
              )
              const anchoredPill = (
                <span className="inline-flex items-center rounded border border-theme-border-subtle bg-theme-surface px-2 py-0.5 font-mono text-[11px] text-theme-text-primary">
                  #{rowItem.id} · {shortRevisionForCommit(rowItem.revision)}
                </span>
              )
              return (
                <div className="mt-2 space-y-3 rounded-lg border border-theme-border bg-theme-well/60 p-3">
                  <div className="flex flex-wrap items-center gap-2 border-b border-theme-border-subtle pb-2.5 text-xs text-theme-text-secondary">
                    <span className="text-[11px] font-medium text-theme-text-tertiary">From</span>
                    {activeCompare.swapped ? anchoredPill : otherSelect}
                    {fromItem && toItem && (
                      <Tooltip content="Swap comparison direction" delay={200}>
                        <button
                          type="button"
                          onClick={onToggleSwap}
                          aria-label="Swap comparison direction"
                          className="inline-flex items-center gap-1 rounded border border-theme-border bg-theme-surface px-1.5 py-0.5 text-[10px] font-medium text-theme-text-secondary hover:bg-theme-hover hover:text-theme-text-primary"
                        >
                          <ArrowLeftRight className="h-3 w-3" />
                        </button>
                      </Tooltip>
                    )}
                    <span className="text-[11px] font-medium text-theme-text-tertiary">To</span>
                    {activeCompare.swapped ? otherSelect : anchoredPill}
                    {compareHref && (
                      <div className="ml-auto flex items-center">
                        <a
                          href={compareHref}
                          target="_blank"
                          rel="noopener noreferrer"
                          className="inline-flex items-center gap-1 text-xs font-medium text-accent-text hover:underline"
                        >
                          Compare in Git
                          <ExternalLink aria-hidden className="h-3 w-3" />
                        </a>
                      </div>
                    )}
                  </div>
                  {hasOmittedCompareRevs && (
                    <p className="text-[11px] text-theme-text-tertiary">
                      Only revisions matching the Application&apos;s current source settings are listed.
                    </p>
                  )}
                  {fromItem && toItem ? (
                    renderHistoryDiff?.({ base: fromItem, target: toItem })
                  ) : activeCompare.evictedOtherId ? (
                    <p role="status" className="text-xs text-theme-text-secondary">
                      Revision #{activeCompare.evictedOtherId} is no longer in retained history. Select another revision above to compare.
                    </p>
                  ) : null}
                </div>
              )
            })()}
          </Collapse>
        )}
      </div>
    </li>
  )
}


// Outcome chip on each history row. The dot in the gutter encodes outcome by
// color, but a textual chip makes the result legible at a glance for users who
// don't immediately decode the color palette. Falls back to message-derived
// phase when the controller didn't populate phase explicitly (Argo only fills
// phase on the most recent revision; older entries lose it without inference).
function PhaseChip({ phase, message, isEvent }: { phase?: string; message?: string; isEvent?: boolean }) {
  const effective = phase || (isEvent ? undefined : messageToPhase(message))
  if (!effective) return null
  const severity = gitopsToSeverity(effective)
  // Don't render a neutral chip — it adds visual noise without information.
  if (severity === 'neutral') return null
  const label = effective.charAt(0).toUpperCase() + effective.slice(1).toLowerCase()
  return (
    <Badge severity={severity} size="sm">{label}</Badge>
  )
}

function SectionHeader({ icon: Icon, title, hint, right }: { icon: typeof GitBranch; title: string; hint?: string; right?: ReactNode }) {
  return (
    <div className="flex flex-wrap items-center gap-2 border-b border-theme-border px-4 py-2.5">
      <Icon className="h-4 w-4 text-theme-text-tertiary" />
      <h2 className="text-sm font-semibold text-theme-text-primary">{title}</h2>
      {hint && (
        <Tooltip content={hint} delay={120}>
          <span className="cursor-help text-theme-text-tertiary hover:text-theme-text-secondary">
            <Info className="h-3.5 w-3.5" />
          </span>
        </Tooltip>
      )}
      {right && <div className="ml-auto">{right}</div>}
    </div>
  )
}

// Surfaced when the insights endpoint errors. Without this the subviews
// would render their "Loading…" placeholder forever, hiding the failure
// from the user and from the operator looking at logs.
function InsightErrorState({ error }: { error: Error }) {
  return (
    <div className="flex h-full items-start justify-center bg-theme-base p-6">
      <div className={clsx('max-w-2xl rounded-md p-4 text-sm', SEVERITY_BADGE.error)}>
        <div className="flex items-start gap-2">
          <CircleAlert className="mt-0.5 h-4 w-4 shrink-0" />
          <div className="min-w-0">
            <div className="font-semibold">Failed to load GitOps insights</div>
            <p className="mt-1 break-words opacity-90">{error.message || 'Unknown error'}</p>
          </div>
        </div>
      </div>
    </div>
  )
}

