import { SveltosHostLinkElement, type SveltosHostLink } from './sveltos-host-adapter'
import { useEffect, useId, useMemo, useRef, useState, type ReactNode } from 'react'
import { clsx } from 'clsx'
import { isGitOpsWorkloadUnhealthy, summarizeUnhealthyWorkloadHealth, WorkloadHealthCell, type GitOpsWorkloadHealth } from './workload-health'
import { pluralize } from '../../utils/pluralize'
import { Badge } from '../ui/Badge'
import { Collapse, CollapseChevron, disclosurePanelId } from '../ui/Collapse'
import { boundedCountLabel } from '../../utils/resource-coverage'
import { hasSveltosFailureDetails, SveltosTargetDetailDiagnostics } from './SveltosTargetDiagnostics'
import { SveltosStateFilter } from './SveltosStateFilter'
import {
  SVELTOS_STATE_LABEL,
  SVELTOS_STATE_ORDER,
  SVELTOS_STATE_TONE,
  firstSveltosReasonLine,
  sveltosConflictSubject,
  summarizeSveltosFailure,
  parseSveltosTargetParam,
  sveltosActiveCleanupBehaviorLabel,
  sveltosClusterKey,
  sveltosTargetLabel,
} from './sveltos-display'
import type {
  SveltosTargetSummary,
  SveltosRef,
  SveltosProfileDetail,
  SveltosTargetState,
  SveltosSelectedTarget,
  SveltosTargetDetail,
} from '../../types/sveltos'

export const SVELTOS_FILTER_THRESHOLD = 10
const PAGE = 50

export const SVELTOS_ROW_COLUMNS = 'grid grid-cols-[2rem_minmax(0,1.2fr)_minmax(0,9rem)_minmax(0,10rem)_minmax(0,2fr)] items-center gap-x-2 px-3 py-2'

const SVELTOS_PLAN_ROW_COLUMNS = 'grid grid-cols-[2rem_minmax(0,1.2fr)_minmax(0,9rem)_minmax(0,2fr)] items-center gap-x-2 px-3 py-2'

export function SveltosRowHeader({ name, showHealth = true }: { name: string; showHealth?: boolean }) {
  return (
    <li aria-hidden className={clsx(showHealth ? SVELTOS_ROW_COLUMNS : SVELTOS_PLAN_ROW_COLUMNS, 'text-xs font-medium text-theme-text-tertiary')}>
      <span /><span>{name}</span><span>Delivery</span>{showHealth && <span>Workload health</span>}<span>Reason</span>
    </li>
  )
}

export function SveltosRowHealth({ health, absentReason }: { health?: GitOpsWorkloadHealth; absentReason?: string }) {
  if (absentReason) return <span className="text-xs text-theme-text-tertiary" title={absentReason}>—</span>
  const noWorkloads = health?.level === 'neutral' && health.checked === 0 && health.coverageStatus === 'complete'
  return health && !noWorkloads
    ? <WorkloadHealthCell health={health} compact hideDetail={isGitOpsWorkloadUnhealthy(health) && Boolean(health.detail)} />
    : <span className="text-xs text-theme-text-tertiary" title={health?.label ?? 'No workload health was reported for this target.'}>{health ? '—' : 'Unavailable'}</span>
}

export function SveltosRowReason({ row, health, resolveConflictLink, hideReason, dependency, extra }: {
  health?: GitOpsWorkloadHealth
  row?: SveltosTargetSummary
  resolveConflictLink?: (owner: NonNullable<SveltosTargetSummary['conflictOwner']>) => SveltosHostLink | undefined
  hideReason?: boolean
  extra?: ReactNode
  dependency?: { name: string; link: SveltosHostLink }
}) {
  const cleanup = row && sveltosActiveCleanupBehaviorLabel(row)
  const reason = hideReason ? undefined : firstSveltosReasonLine(row?.reason)
  const owner = hideReason ? undefined : row?.conflictOwner
  const subject = sveltosConflictSubject(reason)?.replace(/^([\w]+):\//, '$1 ')
  const ownerLabel = owner && [owner.namespace, owner.name].filter(Boolean).join('/')
  const preview = row?.state === 'would_conflict' && reason?.endsWith(' would conflict with another profile')
  const ownerPrefix = preview ? reason?.slice(0, -'another profile'.length) : subject ? `${subject} · ` : ''
  const ownerSuffix = preview ? '' : ' already manages this'
  const title = owner ? `${ownerPrefix}${ownerLabel}${ownerSuffix}` : hideReason ? undefined : row?.reason
  return <div className="min-w-0 text-xs text-theme-text-secondary">
    <span className="line-clamp-2 break-words" title={title}>
      {cleanup}{cleanup && (reason || owner) && ' · '}
      {owner ? (
        <>{ownerPrefix}<SveltosHostLinkElement link={resolveConflictLink?.(owner)}>{ownerLabel}</SveltosHostLinkElement>{ownerSuffix}</>
      ) : dependency && reason ? (
        <>Dependency <SveltosHostLinkElement link={dependency.link}>{dependency.name}</SveltosHostLinkElement> failed on this cluster</>
      ) : subject ? `${subject}: already managed by another profile` : reason && summarizeSveltosFailure(reason)}
    </span>
    {isGitOpsWorkloadUnhealthy(health) && health?.detail && (
      <SveltosHostLinkElement
        link={health.href ? { href: health.href } : undefined}
        title={health.detail}
        className={clsx('block break-words', health.href && 'text-accent-text hover:underline')}
      >
        {health.detail}
      </SveltosHostLinkElement>
    )}
    {extra}
  </div>
}

function TargetEvidenceSlot({
  row,
  isOpen,
  render,
}: {
  row: SveltosTargetDetail
  isOpen: boolean
  render: (target: SveltosTargetDetail, state: { isOpen: boolean }) => ReactNode
}) {
  return <>{render(row, { isOpen })}</>
}

export function SveltosTargetBadge({ state }: { state: SveltosTargetState }) {
  const tone = SVELTOS_STATE_TONE[state] ?? SVELTOS_STATE_TONE.unknown
  const label = SVELTOS_STATE_LABEL[state] ?? state
  return <Badge severity={tone.badge}>{label}</Badge>
}

function cleanupRecordKey(record: SveltosTargetSummary): string {
  return record.summaryRef!.uid || `${record.summaryRef!.namespace ?? ''}/${record.summaryRef!.name}`
}

export interface SveltosTargetListProps {
  targets: SveltosTargetDetail[]
  targetsTotal?: number
  counts?: SveltosProfileDetail['stateCounts']
  countsLowerBound?: boolean
  cleanup?: SveltosTargetSummary[]
  cleanupTotal?: number
  cleanupTruncated?: boolean
  removalPreviews?: SveltosTargetDetail[]
  removalPreviewsTotal?: number
  selectedTarget?: SveltosSelectedTarget
  targetsNotEvaluated?: boolean
  paused: boolean
  loading?: boolean
  hasMore?: boolean
  pageReset?: boolean
  loadMoreError?: string
  limit?: number
  onLoadMore?: () => void
  loadingMore?: boolean
  query?: string
  onQueryChange?: (q: string) => void
  stateFilter?: SveltosTargetState
  onStateFilterChange?: (state: SveltosTargetState | undefined) => void
  /** The target's name, linked to the cluster wherever the host can take the user. */
  renderTarget: (ref: SveltosRef, target?: SveltosTargetDetail) => ReactNode
  /** Extra per-target context shown when the row is expanded, e.g. how the host matched it. */
  renderTargetDetails?: (target: SveltosTargetDetail) => ReactNode
  /** Rollout, plan and applied-object evidence shown when a target row is expanded. */
  renderTargetEvidence?: (target: SveltosTargetDetail, state: { isOpen: boolean }) => ReactNode
  /** Optional link/renderer for an active target's ClusterSummary (when summaryRef is present). */
  renderTargetSummary?: (target: SveltosTargetDetail) => ReactNode
  /** Optional link/renderer for a cleanup record's ClusterSummary. */
  renderCleanupSummary?: (record: SveltosTargetSummary) => ReactNode
  /** Optional card heading rendered above the cluster list (e.g. "Per-cluster plans"). */
  heading?: string
  showHealth?: boolean
  getPlanSummary?: (row: SveltosTargetDetail) => string | undefined
  openHelmConfig?: () => void
  openRolloutBlocker?: () => void
  /** Optional empty state rendered when the profile has zero matching targets and no active filters. */
  emptyState?: ReactNode
  /** "<sveltos|capi>/<namespace>/<name>" of a target to open and reveal. */
  selected?: string
  selectedTargetName?: string
  deliverySummary?: ReactNode
  unfilteredTotal?: number
  unhealthySummary?: ReturnType<typeof summarizeUnhealthyWorkloadHealth> & { lowerBound: boolean }
  workloadHealthUnavailableReason?: string
  getWorkloadHealth?: (row: SveltosTargetDetail) => GitOpsWorkloadHealth | undefined
  resolveConflictLink?: (owner: NonNullable<SveltosTargetSummary['conflictOwner']>) => SveltosHostLink | undefined
  resolveDependencyLink?: (profile: string, target: SveltosRef) => SveltosHostLink | undefined
}

export function SveltosTargetList({
  targets,
  targetsTotal,
  counts,
  countsLowerBound = false,
  cleanup = [],
  cleanupTotal,
  cleanupTruncated = false,
  removalPreviews = [],
  removalPreviewsTotal,
  selectedTarget,
  targetsNotEvaluated = false,
  paused,
  loading = false,
  hasMore = false,
  pageReset = false,
  loadMoreError,
  limit = PAGE,
  onLoadMore,
  loadingMore = false,
  query: controlledQuery,
  onQueryChange,
  stateFilter: controlledStateFilter,
  onStateFilterChange,
  renderTarget,
  renderTargetDetails,
  renderTargetEvidence,
  renderTargetSummary,
  renderCleanupSummary,
  heading,
  showHealth = true,
  getPlanSummary,
  openHelmConfig,
  openRolloutBlocker,
  emptyState,
  selected,
  selectedTargetName,
  resolveDependencyLink,
  deliverySummary,
  unfilteredTotal,
  unhealthySummary,
  workloadHealthUnavailableReason,
  getWorkloadHealth,
  resolveConflictLink,
}: SveltosTargetListProps) {
  const panelBase = useId()
  const query = controlledQuery ?? ''
  const stateFilter = controlledStateFilter

  const pinnedTarget = selectedTarget?.membership === 'active' ? selectedTarget.target : undefined
  const pinnedCleanup = selectedTarget?.membership === 'cleanup' ? selectedTarget.cleanup : undefined
  const pinnedRemovalPreview = selectedTarget?.membership === 'removal_preview' ? selectedTarget.removalPreview : undefined
  const parsedSelected = !selectedTarget && selected ? parseSveltosTargetParam(selected) : undefined
  const selectedKey = pinnedTarget
    ? sveltosClusterKey(pinnedTarget.ref)
    : (parsedSelected ? sveltosClusterKey(parsedSelected) : undefined)
  const pinnedCleanupKey = pinnedCleanup ? cleanupRecordKey(pinnedCleanup) : undefined
  const pinnedRemovalKey = pinnedRemovalPreview ? sveltosClusterKey(pinnedRemovalPreview.ref) : undefined

  const effectiveCleanup = useMemo(() => {
    if (!pinnedCleanup || !pinnedCleanupKey) return cleanup
    return [pinnedCleanup, ...cleanup.filter(record => cleanupRecordKey(record) !== pinnedCleanupKey)]
  }, [cleanup, pinnedCleanup, pinnedCleanupKey])

  const effectiveRemovalPreviews = useMemo(() => {
    if (!pinnedRemovalPreview || !pinnedRemovalKey) return removalPreviews
    return [pinnedRemovalPreview, ...removalPreviews.filter(row => sveltosClusterKey(row.ref) !== pinnedRemovalKey)]
  }, [removalPreviews, pinnedRemovalPreview, pinnedRemovalKey])

  const effectiveCleanupTotal = cleanupTotal ?? effectiveCleanup.length
  const effectiveRemovalPreviewsTotal = removalPreviewsTotal ?? effectiveRemovalPreviews.length

  const disclosureScope = `${selected ?? ''}|${selectedKey ?? ''}|${pinnedCleanupKey ?? ''}|${pinnedRemovalKey ?? ''}`
  const [toggledState, setToggledState] = useState<{
    scope: string
    rows: ReadonlyMap<string, boolean>
    cleanupOpen?: boolean
    removalOpen?: boolean
  }>({ scope: disclosureScope, rows: new Map() })
  const activeDisclosure = toggledState.scope === disclosureScope ? toggledState : { scope: disclosureScope, rows: new Map<string, boolean>() }

  const isOpenRow = (key: string) => activeDisclosure.rows.get(key) ?? (key === selectedKey)
  const toggleRow = (key: string) =>
    setToggledState(prev => {
      const base = prev.scope === disclosureScope ? prev : { scope: disclosureScope, rows: new Map<string, boolean>() }
      const nextRows = new Map(base.rows)
      nextRows.set(key, !(base.rows.get(key) ?? (key === selectedKey)))
      return { ...base, rows: nextRows }
    })

  const removalRowMapKey = (key: string) => `removal:${key}`
  const isOpenRemovalRow = (key: string) => activeDisclosure.rows.get(removalRowMapKey(key)) ?? (key === pinnedRemovalKey)
  const toggleRemovalRow = (key: string) =>
    setToggledState(prev => {
      const base = prev.scope === disclosureScope ? prev : { scope: disclosureScope, rows: new Map<string, boolean>() }
      const nextRows = new Map(base.rows)
      const mapKey = removalRowMapKey(key)
      nextRows.set(mapKey, !(base.rows.get(mapKey) ?? (key === pinnedRemovalKey)))
      return { ...base, rows: nextRows }
    })

  const cleanupOpen = activeDisclosure.cleanupOpen ?? Boolean(pinnedCleanupKey)
  const toggleCleanup = () =>
    setToggledState(prev => {
      const base = prev.scope === disclosureScope ? prev : { scope: disclosureScope, rows: new Map<string, boolean>() }
      return { ...base, cleanupOpen: !(base.cleanupOpen ?? Boolean(pinnedCleanupKey)) }
    })

  const removalPreviewsOpen = activeDisclosure.removalOpen ?? Boolean(pinnedRemovalKey)
  const toggleRemovalPreviews = () =>
    setToggledState(prev => {
      const base = prev.scope === disclosureScope ? prev : { scope: disclosureScope, rows: new Map<string, boolean>() }
      return { ...base, removalOpen: !(base.removalOpen ?? Boolean(pinnedRemovalKey)) }
    })

  const toggles = useRef(new Map<string, HTMLButtonElement>())
  const revealed = useRef<string | undefined>(undefined)
  const stateCounts = useMemo(() => {
    const byState = new Map<SveltosTargetState, number>()
    if (counts) {
      for (const state of SVELTOS_STATE_ORDER) {
        const n = counts?.[state] ?? 0
        if (n > 0) byState.set(state, n)
      }
      return byState
    }
    for (const row of targets) {
      if (row.state !== 'cleanup') byState.set(row.state, (byState.get(row.state) ?? 0) + 1)
    }
    return byState
  }, [counts, targets])

  const listedTotal = targetsTotal ?? targets.length
  const total = unfilteredTotal ?? listedTotal
  const canSearch = Boolean(onQueryChange && (total > SVELTOS_FILTER_THRESHOLD || query))
  const [unhealthyOnly, setUnhealthyOnly] = useState(false)
  const unhealthy = (row: SveltosTargetDetail) => isGitOpsWorkloadUnhealthy(getWorkloadHealth?.(row))
  const { count: unhealthyCount, tone: unhealthyTone } = unhealthySummary ?? summarizeUnhealthyWorkloadHealth(targets.map(row => getWorkloadHealth?.(row)))
  const deliveredUnhealthy = (row: SveltosTargetDetail) => Number(row.state === 'delivered' && unhealthy(row))
  const filtering = query !== '' || stateFilter !== undefined || unhealthyOnly
  const filtered = (unhealthyOnly ? targets.filter(unhealthy) : [...targets]).sort(
    (a, b) => Number(b.state === 'failed') - Number(a.state === 'failed') || deliveredUnhealthy(b) - deliveredUnhealthy(a),
  )
  const page = pinnedTarget && selectedKey
    ? [pinnedTarget, ...filtered.filter(row => sveltosClusterKey(row.ref) !== selectedKey)]
    : filtered

  useEffect(() => {
    if (loading || !selectedKey || revealed.current === selectedKey) return
    const button = toggles.current.get(selectedKey)
    if (!button) return
    revealed.current = selectedKey
    button.closest('li')?.scrollIntoView?.({ block: 'center' })
    button.focus({ preventScroll: true })
  }, [loading, selectedKey, page])

  const serverRemaining = targetsTotal != null ? Math.max(0, targetsTotal - targets.length) : 0
  const removalRemaining = Math.max(0, effectiveRemovalPreviewsTotal - effectiveRemovalPreviews.length)
  const resetFilters = () => {
    setUnhealthyOnly(false)
    onQueryChange?.('')
    onStateFilterChange?.(undefined)
  }
  const chipStates = SVELTOS_STATE_ORDER.filter(state => stateCounts.has(state) || state === stateFilter)
  const missingSelected = selected && !loading &&
    (selectedTarget?.membership === 'not_targeted' || selectedTarget?.membership === 'unverified')
    ? sveltosTargetLabel(selectedTarget.ref, selectedTargetName)
    : undefined

  return (
    <div className="space-y-3">
      {missingSelected && (
        <div className="rounded-md border border-theme-border bg-theme-surface px-3 py-2 text-xs text-theme-text-secondary">
          <p>
            {selectedTarget?.membership === 'unverified'
              ? targetsNotEvaluated
                ? `Sveltos hasn't evaluated this profile's targets, so Radar can't show ${missingSelected}.`
                : `Radar couldn't verify whether this profile targets ${missingSelected} because some cluster data couldn't be read.`
              : `This profile doesn't target ${missingSelected}.`}
          </p>
        </div>
      )}
      {(filtering || total > 0 || targets.length > 0) && (deliverySummary || canSearch || onStateFilterChange || hasMore) && (
        <div className="flex flex-wrap items-center gap-2 text-xs text-theme-text-secondary">
          {deliverySummary && <span className="font-medium text-theme-text-primary">{deliverySummary}</span>}
          {onStateFilterChange && (
            <SveltosStateFilter
              label="Filter by delivery state"
              items={chipStates.map(state => ({
                state,
                label: SVELTOS_STATE_LABEL[state].toLowerCase(),
                count: boundedCountLabel(stateCounts.get(state) ?? 0, countsLowerBound),
                tone: SVELTOS_STATE_TONE[state].dot,
              }))}
              selected={stateFilter}
              onSelect={state => { setUnhealthyOnly(false); onStateFilterChange(state) }}
            />
          )}
          {(unhealthyCount > 0 || unhealthyOnly) && (
            <SveltosStateFilter label="Filter by workload health"
              items={[{ state: 'unhealthy', label: 'unhealthy', count: boundedCountLabel(unhealthyCount, unhealthySummary?.lowerBound ?? (hasMore || countsLowerBound)), tone: unhealthyTone }]}
              selected={unhealthyOnly ? 'unhealthy' : undefined}
              onSelect={state => { onStateFilterChange?.(undefined); setUnhealthyOnly(Boolean(state)) }}
            />
          )}
          {canSearch && (
            <input
              type="search"
              value={query}
              onChange={event => onQueryChange?.(event.target.value)}
              placeholder={`Filter ${countsLowerBound ? '≥' : ''}${pluralize(total, 'cluster')}…`}
              aria-label="Filter target clusters"
              className="w-56 rounded-md border border-theme-border bg-theme-surface px-2.5 py-1.5 text-xs"
            />
          )}
          {filtering && <button type="button" onClick={resetFilters} className="text-accent-text hover:underline">Clear</button>}
          <span role="status">Showing {filtered.length} of {boundedCountLabel(total, countsLowerBound)}</span>
          {hasMore && onLoadMore && !loadMoreError && (
            <button
              type="button"
              disabled={loadingMore}
              onClick={() => onLoadMore()}
              className="text-xs text-accent-text hover:underline disabled:opacity-60"
            >
              {loadingMore
                ? 'Loading more…'
                : serverRemaining > 0
                  ? `Show ${Math.min(limit, serverRemaining)} more${serverRemaining > limit ? ` of ${serverRemaining}` : ''}`
                  : 'Load more'}
            </button>
          )}
        </div>
      )}
      {loadMoreError && (
        <div role="status" className="flex flex-wrap items-center gap-2 text-xs text-red-500">
          <span>Could not load more target clusters: {loadMoreError}</span>
          {onLoadMore && (
            <button
              type="button"
              disabled={loadingMore}
              onClick={() => onLoadMore()}
              className="font-medium text-accent-text hover:underline disabled:opacity-60"
            >
              Retry
            </button>
          )}
        </div>
      )}
      {workloadHealthUnavailableReason && showHealth && page.length > 0 && (
        <p className="text-xs text-theme-text-secondary">{workloadHealthUnavailableReason}</p>
      )}
      {page.length > 0 ? (() => {
        const list = (
          <div className="@container">
            <ul
              className={clsx(
                'divide-y divide-theme-border',
                !heading && 'rounded-xl border border-theme-border bg-theme-surface shadow-theme-sm',
              )}
            >
              <SveltosRowHeader name="Cluster" showHealth={showHealth} />
              {page.map(row => {
                const key = sveltosClusterKey(row.ref)
                const isOpen = isOpenRow(key)
                const panelId = disclosurePanelId(panelBase, key)
                const details = renderTargetDetails?.(row)
                const health = showHealth ? getWorkloadHealth?.(row) : undefined
                const hideReason = isOpen && hasSveltosFailureDetails(row)
                const blocker = (row.state === 'blocked' && row.dependencyBlockers?.find(name =>
                  row.reason === `Dependency ${name} failed on this cluster`))
                const blockerLink = blocker ? resolveDependencyLink?.(blocker, row.ref) : undefined
                const summaryAction = row.summaryRef ? renderTargetSummary?.(row) : undefined
                return (
                  <li key={key} className={clsx(key === selectedKey && 'bg-theme-hover/40')}>
                    <div className={clsx(showHealth ? SVELTOS_ROW_COLUMNS : SVELTOS_PLAN_ROW_COLUMNS, "text-sm")}>
                      <button
                        ref={element => { if (element) toggles.current.set(key, element); else toggles.current.delete(key) }}
                        type="button"
                        aria-expanded={isOpen}
                        aria-controls={panelId}
                        aria-label={`${isOpen ? 'Hide' : 'Show'} details for ${sveltosTargetLabel(row.ref)}`}
                        onClick={() => toggleRow(key)}
                        className="shrink-0 rounded p-1.5 hover:bg-theme-hover"
                      >
                        <CollapseChevron open={isOpen} className="h-4 w-4" />
                      </button>
                      <span
                        title={[row.ref.namespace, row.ref.name].filter(Boolean).join('/')}
                        className="min-w-0 max-w-[28rem] truncate font-medium text-theme-text-primary"
                      >
                        {renderTarget(row.ref, row)}
                      </span>
                      <span className="flex flex-wrap items-center gap-1">
                        <SveltosTargetBadge state={row.state} />
                        {row.rolloutPosition && (row.rolloutPosition !== 'waiting' || row.state !== 'waiting') && (
                          <Badge severity="neutral" size="sm">Rollout {row.rolloutPosition}</Badge>
                        )}
                        {row.hasDrift && !row.driftReconciled && <Badge severity="warning" size="sm">Drift</Badge>}
                      </span>
                      {showHealth && (
                        <SveltosRowHealth health={health} absentReason={health ? undefined :
                          workloadHealthUnavailableReason ?? (row.state !== 'delivered' ? 'Workload health for this delivery has not been observed.' : undefined)} />
                      )}
                      <SveltosRowReason
                        row={row}
                        health={health}
                        resolveConflictLink={resolveConflictLink}
                        dependency={blocker && blockerLink ? { name: blocker, link: blockerLink } : undefined}
                        hideReason={hideReason}
                        extra={!row.reason && getPlanSummary ? getPlanSummary(row) : row.state === 'waiting' && openRolloutBlocker && (
                          <button type="button" className="text-left text-accent-text hover:underline" onClick={openRolloutBlocker}>
                            Open blocking cluster
                          </button>
                        )}
                      />
                    </div>
                    <div>
                      <Collapse open={isOpen} id={panelId} mountLazily>
                        <div className="flex flex-col gap-2.5 px-3 pb-3.5 pl-11">
                          {details && (
                            <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-theme-text-secondary">
                              {details}
                            </div>
                          )}
                          <SveltosTargetDetailDiagnostics
                            target={row}
                            rowReason={hideReason ? undefined : row.reason}
                            paused={paused}
                            resolveDependencyLink={resolveDependencyLink && (name => name === blocker ? undefined : resolveDependencyLink(name, row.ref))}
                            summaryAction={summaryAction}
                          />
                          {openHelmConfig && row.state === 'failed' && row.features.some(feature => feature.featureID === 'Helm' && feature.failing) && (
                            <button type="button" className="self-start text-xs text-accent-text hover:underline" onClick={openHelmConfig}>
                              Review Helm chart versions in Config
                            </button>
                          )}
                          {renderTargetEvidence && (
                            <TargetEvidenceSlot row={row} isOpen={isOpen} render={renderTargetEvidence} />
                          )}
                        </div>
                      </Collapse>
                    </div>
                  </li>
                )
              })}
            </ul>
          </div>
        )
        return heading ? (
          <section className="rounded-xl border border-theme-border bg-theme-surface shadow-theme-sm">
            <div className="border-b border-theme-border-subtle px-4 py-3">
              <h2 className="text-sm font-medium text-theme-text-primary">{heading}</h2>
            </div>
            {list}
          </section>
        ) : list
      })() : (listedTotal > 0 || filtering) ? (
        <p className="text-xs text-theme-text-tertiary">
          {countsLowerBound ? 'No visible clusters match.' : 'No clusters match.'}{' '}

        </p>
      ) : !loading && emptyState ? (
        emptyState
      ) : null}
      {pageReset && (
        <p role="status" className="text-xs text-theme-text-tertiary">
          Targets changed — showing the updated first page.
        </p>
      )}
      {(effectiveRemovalPreviewsTotal > 0 || effectiveRemovalPreviews.length > 0) && (
        <section className="space-y-2">
          <button
            type="button"
            aria-expanded={removalPreviewsOpen}
            aria-controls={`${panelBase}-removal-previews`}
            onClick={toggleRemovalPreviews}
            className="inline-flex items-center gap-1.5 text-sm font-medium text-theme-text-primary"
          >
            <CollapseChevron open={removalPreviewsOpen} className="h-4 w-4" />
            Removal previews · {effectiveRemovalPreviewsTotal} {effectiveRemovalPreviewsTotal === 1 ? 'cluster' : 'clusters'}
          </button>
          <Collapse open={removalPreviewsOpen} id={`${panelBase}-removal-previews`} mountLazily>
            <div className="space-y-2">
              {effectiveRemovalPreviews.length > 0 && (
                <ul className="divide-y divide-theme-border rounded-lg border border-theme-border bg-theme-surface">
                  {effectiveRemovalPreviews.map(row => {
                    const rowKey = sveltosClusterKey(row.ref)
                    const isPinned = Boolean(pinnedRemovalKey && pinnedRemovalKey === rowKey)
                    const rowOpen = isOpenRemovalRow(rowKey)
                    const rowPanelId = disclosurePanelId(panelBase, `removal-${rowKey}`)
                    const details = renderTargetDetails?.(row)
                    return (
                      <li key={rowKey} className={clsx(isPinned && 'bg-theme-hover/40')}>
                        <div className="flex flex-wrap items-center gap-2 px-2.5 py-2 text-sm font-medium text-theme-text-primary">
                          <button
                            type="button"
                            aria-expanded={rowOpen}
                            aria-controls={rowPanelId}
                            aria-label={`${rowOpen ? 'Hide' : 'Show'} details for ${sveltosTargetLabel(row.ref)}`}
                            onClick={() => toggleRemovalRow(rowKey)}
                            className="shrink-0 rounded p-1.5 hover:bg-theme-hover"
                          >
                            <CollapseChevron open={rowOpen} className="h-4 w-4" />
                          </button>
                          {renderTarget(row.ref, row)}
                          <SveltosTargetBadge state={row.state} />
                          {row.unmatched && <Badge severity="neutral">No longer matched</Badge>}
                          {row.summaryRef && renderTargetSummary && (
                            <span className="text-xs font-normal text-theme-text-secondary">{renderTargetSummary(row)}</span>
                          )}
                          {row.reason && (
                            <span className="min-w-0 flex-1 basis-44 truncate text-xs font-normal text-theme-text-secondary" title={row.reason}>
                              {firstSveltosReasonLine(row.reason)}
                            </span>
                          )}
                        </div>
                        <Collapse open={rowOpen} id={rowPanelId} mountLazily>
                          <div className="flex flex-col gap-2 px-3 pb-3 pl-11">
                            {details && (
                              <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-theme-text-secondary">
                                {details}
                              </div>
                            )}
                            {row.reason && <p className="text-xs text-theme-text-secondary">{row.reason}</p>}
                            {renderTargetEvidence && (
                              <TargetEvidenceSlot row={row} isOpen={rowOpen} render={renderTargetEvidence} />
                            )}
                          </div>
                        </Collapse>
                      </li>
                    )
                  })}
                </ul>
              )}
            </div>
          </Collapse>
          {removalRemaining > 0 && (
            <p className="text-xs text-theme-text-tertiary">
              List shortened (showing {effectiveRemovalPreviews.length} of {effectiveRemovalPreviewsTotal} removal previews).
            </p>
          )}
        </section>
      )}
      {(effectiveCleanup.length > 0 || cleanupTruncated) && (
        <section className="space-y-2">
          <button
            type="button"
            aria-expanded={cleanupOpen}
            aria-controls={`${panelBase}-cleanup`}
            onClick={toggleCleanup}
            className="inline-flex items-center gap-1.5 text-sm font-medium text-theme-text-primary"
          >
            <CollapseChevron open={cleanupOpen} className="h-4 w-4" />
            Cleanup · {effectiveCleanupTotal} {effectiveCleanupTotal === 1 ? 'record' : 'records'}
          </button>
          <Collapse open={cleanupOpen} id={`${panelBase}-cleanup`} mountLazily>
            {effectiveCleanup.length > 0 && (
              <ul className="divide-y divide-theme-border rounded-lg border border-theme-border bg-theme-surface">
                {effectiveCleanup.map(record => {
                  const recordKey = cleanupRecordKey(record)
                  const isPinned = Boolean(pinnedCleanupKey && pinnedCleanupKey === recordKey)
                  const recordedState = record.recordedState ?? record.state
                  const stateTone = SVELTOS_STATE_TONE[recordedState] ?? SVELTOS_STATE_TONE.cleanup
                  const stateLabel = SVELTOS_STATE_LABEL[recordedState] ?? recordedState
                  const cleanupNote = sveltosActiveCleanupBehaviorLabel(record)
                  return (
                    <li key={recordKey} className={clsx('space-y-1.5 p-3', isPinned && 'bg-theme-hover/40')}>
                      <div className="flex flex-wrap items-center gap-2 text-sm font-medium text-theme-text-primary">
                        {renderTarget(record.ref)}
                        {record.unmatched && <Badge severity="neutral">No longer matched</Badge>}
                        {record.cleaning && <Badge severity="warning">Cleaning up</Badge>}
                        {recordedState !== 'cleanup' && (
                          <Badge severity={record.cleaning ? 'neutral' : stateTone.badge}>{record.cleaning ? `Previously ${stateLabel.toLowerCase()}` : stateLabel}</Badge>
                        )}
                        {renderCleanupSummary && <span className="text-xs font-normal text-theme-text-secondary">{renderCleanupSummary(record)}</span>}
                      </div>
                      {cleanupNote && (
                        <p className="text-xs text-theme-text-secondary">
                          {cleanupNote}
                        </p>
                      )}
                      {record.reason && <p className="text-xs text-theme-text-secondary">{record.reason}</p>}
                    </li>
                  )
                })}
              </ul>
            )}
          </Collapse>
          {cleanupTruncated && (
            <p className="text-xs text-theme-text-tertiary">
              List shortened (showing {effectiveCleanup.length} of {effectiveCleanupTotal} cleanup records).
            </p>
          )}
        </section>
      )}
    </div>
  )
}
