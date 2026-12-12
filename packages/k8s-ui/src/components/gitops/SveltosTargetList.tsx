import { useEffect, useId, useMemo, useRef, useState, type ReactNode } from 'react'
import { clsx } from 'clsx'
import { Badge } from '../ui/Badge'
import { Collapse, CollapseChevron, disclosurePanelId } from '../ui/Collapse'
import { AlertBanner } from '../ui/drawer-components'
import { boundedCountLabel } from '../../utils/resource-coverage'
import { SveltosTargetDiagnostics } from './SveltosTargetDiagnostics'
import { SveltosStateFilter } from './SveltosStateFilter'
import {
  SVELTOS_PROBLEM_STATES,
  SVELTOS_STATE_LABEL,
  SVELTOS_STATE_ORDER,
  SVELTOS_STATE_TONE,
  firstSveltosReasonLine,
  parseSveltosTargetParam,
  sveltosActiveCleanupBehaviorLabel,
  sveltosClusterKey,
  sveltosDeliveryCountForState,
  sveltosRolloutWaitingSentence,
  sveltosTargetParam,
  type SveltosTargetSummary,
  type SveltosRef,
  type SveltosProfileDetail,
  type SveltosRowTargetState,
  type SveltosSelectedTarget,
  type SveltosTargetDetail,
  type SveltosTargetState,
} from './sveltos-display'

const FILTER_THRESHOLD = 10
const PAGE = 50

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

export function SveltosTargetBadge({ state }: { state: SveltosRowTargetState }) {
  if (state === 'cleanup') return <Badge severity="neutral">Cleaning up</Badge>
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
  removalPreviewsTruncated?: boolean
  removalPreviewsHasMore?: boolean
  onLoadMoreRemovalPreviews?: () => void
  loadingMoreRemovalPreviews?: boolean
  removalPreviewsLoadMoreError?: string
  selectedTarget?: SveltosSelectedTarget
  targetsNotEvaluated?: boolean
  /** Targets in an active rollout wave whose failures are blocking waiting clusters. */
  rolloutHaltedBy?: SveltosRef[]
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
  /** Optional control placed on the right of the target toolbar row (e.g. "Explain targeting"). */
  toolbarAction?: ReactNode
  /** Optional empty state rendered when the profile has zero matching targets and no active filters. */
  emptyState?: ReactNode
  /** Optional action shown beside the missing-selected notice. */
  missingSelectedAction?: ReactNode
  /** "namespace/name" (or "capi:namespace/name") of a target to open and reveal. */
  selected?: string
  onOpenDependency?: (profile: string, target: SveltosRef) => void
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
  removalPreviewsTruncated = false,
  removalPreviewsHasMore = false,
  onLoadMoreRemovalPreviews,
  loadingMoreRemovalPreviews = false,
  removalPreviewsLoadMoreError,
  selectedTarget,
  targetsNotEvaluated = false,
  rolloutHaltedBy,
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
  toolbarAction,
  emptyState,
  missingSelectedAction,
  selected,
  onOpenDependency,
}: SveltosTargetListProps) {
  const panelBase = useId()
  const query = controlledQuery ?? ''
  const stateFilter = controlledStateFilter

  const pinnedTarget = selectedTarget?.membership === 'active' ? selectedTarget.target : undefined
  const pinnedCleanup = selectedTarget?.membership === 'cleanup' ? selectedTarget.cleanup : undefined
  const pinnedRemovalPreview = selectedTarget?.membership === 'removalPreview' ? selectedTarget.removalPreview : undefined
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
  useEffect(() => {
    if (loading || !selectedKey || revealed.current === selectedKey) return
    revealed.current = selectedKey
    const button = toggles.current.get(selectedKey)
    button?.closest('li')?.scrollIntoView?.({ block: 'center' })
    button?.focus({ preventScroll: true })
  }, [loading, selectedKey])

  const stateCounts = useMemo(() => {
    const byState = new Map<SveltosTargetState, number>()
    if (counts) {
      for (const state of SVELTOS_STATE_ORDER) {
        const n = sveltosDeliveryCountForState(counts, state)
        if (n > 0) byState.set(state, n)
      }
      return byState
    }
    for (const row of targets) {
      if (row.state !== 'cleanup') byState.set(row.state, (byState.get(row.state) ?? 0) + 1)
    }
    return byState
  }, [counts, targets])

  const fleetTotal = counts
    ? Object.values(counts).reduce((total, count) => total + count, 0)
    : targetsTotal ?? targets.length
  const filtering = query !== '' || stateFilter !== undefined
  const canFilter = Boolean(onQueryChange || onStateFilterChange)
  const filterable = canFilter && (fleetTotal > FILTER_THRESHOLD || filtering)

  const page = useMemo(() => {
    if (pinnedTarget && selectedKey) {
      return [pinnedTarget, ...targets.filter(row => sveltosClusterKey(row.ref) !== selectedKey)]
    }
    return targets
  }, [pinnedTarget, selectedKey, targets])

  const serverRemaining = targetsTotal != null ? Math.max(0, targetsTotal - targets.length) : 0
  const removalRemaining = Math.max(0, effectiveRemovalPreviewsTotal - effectiveRemovalPreviews.length)
  const resetFilters = () => {
    onQueryChange?.('')
    onStateFilterChange?.(undefined)
  }
  const chipStates = SVELTOS_STATE_ORDER.filter(state => stateCounts.has(state) || state === stateFilter)
  const showMissingSelected = Boolean(
    selected &&
    !loading &&
    selectedTarget &&
    (selectedTarget.membership === 'notTargeted' || selectedTarget.membership === 'unverified'),
  )

  return (
    <div className="space-y-3">
      {rolloutHaltedBy && rolloutHaltedBy.length > 0 && (
        <AlertBanner
          variant="alert"
          title="Rollout halted"
          message={`Updates are failing on ${rolloutHaltedBy.map(ref => `${ref.namespace}/${ref.name}`).join(', ')}. ${sveltosRolloutWaitingSentence(counts?.waiting)}`}
        />
      )}
      {showMissingSelected && (
        <div className="flex flex-wrap items-center gap-2 text-xs text-theme-text-secondary">
          <p>
            {selectedTarget?.membership === 'unverified'
              ? targetsNotEvaluated
                ? `Sveltos hasn't evaluated this profile's targets, so Radar can't show ${selected}.`
                : `Radar couldn't verify whether this profile targets ${selected} because some cluster data couldn't be read.`
              : `This profile doesn't target ${selected}.`}
          </p>
          {missingSelectedAction}
        </div>
      )}
      {(filterable || (toolbarAction && (fleetTotal > 0 || filtering))) && (
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-2">
            {filterable && (
              <>
                {onQueryChange && (
                  <input
                    type="search"
                    value={query}
                    onChange={event => onQueryChange(event.target.value)}
                    placeholder={`Filter ${boundedCountLabel(fleetTotal, countsLowerBound)} clusters…`}
                    aria-label="Filter target clusters"
                    className="w-56 rounded-md border border-theme-border bg-theme-surface px-2.5 py-1.5 text-xs text-theme-text-primary placeholder:text-theme-text-tertiary"
                  />
                )}
                {onStateFilterChange && (
                  <SveltosStateFilter
                    label="Filter by delivery state"
                    items={chipStates.map(state => ({
                      state,
                      label: SVELTOS_STATE_LABEL[state].toLowerCase(),
                      count: countsLowerBound
                        ? boundedCountLabel(stateCounts.get(state) ?? 0, true)
                        : (stateCounts.get(state) ?? 0),
                      tone: SVELTOS_STATE_TONE[state].dot,
                    }))}
                    selected={stateFilter}
                    onSelect={onStateFilterChange}
                  />
                )}
                {filtering && (
                  <button type="button" onClick={resetFilters} className="text-xs text-accent-text hover:underline">
                    Clear filters
                  </button>
                )}
              </>
            )}
          </div>
          {toolbarAction && <div className="ml-auto shrink-0">{toolbarAction}</div>}
        </div>
      )}
      {page.length > 0 ? (() => {
        const list = (
          <div className="@container">
            <ul
              className={clsx(
                'divide-y divide-theme-border @xl:grid @xl:grid-cols-[auto_minmax(0,max-content)_auto_minmax(0,1fr)] @xl:gap-x-3',
                !heading && 'rounded-xl border border-theme-border bg-theme-surface shadow-theme-sm',
              )}
            >
              {page.map(row => {
                const key = sveltosClusterKey(row.ref)
                const isOpen = isOpenRow(key)
                const panelId = disclosurePanelId(panelBase, key)
                const reason = row.reason
                const details = renderTargetDetails?.(row)
                const hasExpandedProblemDetails = Boolean(
                  row.summaryRef && (
                    row.profileFailure ||
                    row.summaryFailure ||
                    row.dependencies ||
                    row.features.some(f => f.failing || f.failureMessage) ||
                    row.helmReleases?.some(r => r.failureMessage || r.conflictMessage || r.rawStatus === 'Conflict' || r.status === 'Conflict')
                  ),
                )
                const isProblem = SVELTOS_PROBLEM_STATES.has(row.state)
                const repeatedBelow = isProblem && hasExpandedProblemDetails
                const cleanupNote = sveltosActiveCleanupBehaviorLabel(row)
                const inlineReason = [cleanupNote, !(isOpen && repeatedBelow) ? firstSveltosReasonLine(reason) : undefined]
                  .filter(Boolean)
                  .join(' · ')
                const summaryAction = row.summaryRef ? renderTargetSummary?.(row) : undefined
                return (
                  <li key={key} className={clsx('@xl:col-span-full @xl:grid @xl:grid-cols-subgrid', key === selectedKey && 'bg-theme-hover/40')}>
                    <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 px-2.5 py-2 text-sm @xl:col-span-full @xl:grid @xl:grid-cols-subgrid @xl:items-center @xl:gap-y-0">
                      <button
                        ref={element => { if (element) toggles.current.set(key, element); else toggles.current.delete(key) }}
                        type="button"
                        aria-expanded={isOpen}
                        aria-controls={panelId}
                        aria-label={`${isOpen ? 'Hide' : 'Show'} details for ${sveltosTargetParam(row.ref)}`}
                        onClick={() => toggleRow(key)}
                        className="shrink-0 rounded p-1.5 hover:bg-theme-hover"
                      >
                        <CollapseChevron open={isOpen} className="h-4 w-4" />
                      </button>
                      <span
                        title={[row.ref.namespace, row.ref.name].filter(Boolean).join('/')}
                        className="min-w-0 max-w-[18rem] truncate font-medium text-theme-text-primary [&>*]:block [&>*]:truncate"
                      >
                        {renderTarget(row.ref, row)}
                      </span>
                      <span className="flex shrink-0 items-center gap-1.5">
                        <SveltosTargetBadge state={row.state} />
                        {row.staleRegistration && <Badge severity="neutral" size="sm">Former registration</Badge>}
                        {row.hasDrift && !row.driftReconciled && <Badge severity="warning" size="sm">Drift</Badge>}
                      </span>
                      {inlineReason && (
                        <span
                          className={clsx(
                            'min-w-0 flex-1 basis-44',
                            !isProblem && 'line-clamp-2',
                            'break-words text-xs text-theme-text-secondary',
                          )}
                          title={isProblem ? undefined : (reason || cleanupNote)}
                        >
                          {inlineReason}
                        </span>
                      )}
                    </div>
                    <div className="@xl:col-span-full">
                      <Collapse open={isOpen} id={panelId} mountLazily>
                        <div className="flex flex-col gap-2.5 px-3 pb-3.5 pl-11">
                          {details && (
                            <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-theme-text-secondary">
                              {details}
                            </div>
                          )}
                          {row.summaryRef ? (
                            <SveltosTargetDiagnostics
                              facts={{
                                paused: row.summaryPaused,
                                suspensionReason: row.summarySuspension,
                                clusterPausedReason: row.clusterPausedReason,
                                modeNote:
                                  (row.state === 'dryRun' || row.state === 'wouldConflict') && row.modeNote?.code === 'dry_run'
                                    ? undefined
                                    : row.modeNote,
                                profileFailure: row.profileFailure,
                                profileFailureIsOptimisticLockConflict: row.profileFailureIsOptimisticLockConflict,
                                failureMessage: row.summaryFailure,
                                isOptimisticLockConflict: row.summaryFailureIsOptimisticLockConflict,
                                dependencies: row.dependencies,
                                dependencyBlockers: row.dependencyBlockers,
                                features: row.features,
                                helmReleases: row.helmReleases,
                                truncated: row.truncated,
                              }}
                              paused={paused}
                              onOpenDependency={onOpenDependency && (name => onOpenDependency(name, row.ref))}
                              summaryAction={summaryAction}
                            />
                          ) : (
                            <>
                              {row.profileFailure && (
                                <AlertBanner variant="error" title="Profile reconciliation failed for this cluster" message={row.profileFailure} className="mb-0" />
                              )}
                              {reason && reason !== row.profileFailure && (
                                <p className="text-xs text-theme-text-secondary">{reason}</p>
                              )}
                              {row.truncated && (
                                <p className="text-xs text-theme-text-tertiary">Some target details were shortened to fit the response size limit.</p>
                              )}
                            </>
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
      })() : fleetTotal > 0 ? (
        <p className="text-xs text-theme-text-tertiary">
          No clusters match.{' '}
          {filtering && (
            <button type="button" onClick={resetFilters} className="text-accent-text hover:underline">
              Clear filters
            </button>
          )}
        </p>
      ) : !loading && emptyState ? (
        emptyState
      ) : null}
      {pageReset && (
        <p role="status" className="text-xs text-theme-text-tertiary">
          Targets changed — showing the updated first page.
        </p>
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
      {(effectiveRemovalPreviews.length > 0 || removalPreviewsTruncated || removalPreviewsHasMore) && (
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
                            aria-label={`${rowOpen ? 'Hide' : 'Show'} details for ${sveltosTargetParam(row.ref)}`}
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
              {removalPreviewsLoadMoreError && (
                <div role="status" className="flex flex-wrap items-center gap-2 text-xs text-red-500">
                  <span>Could not load more removal previews: {removalPreviewsLoadMoreError}</span>
                  {onLoadMoreRemovalPreviews && (
                    <button
                      type="button"
                      disabled={loadingMoreRemovalPreviews}
                      onClick={() => onLoadMoreRemovalPreviews()}
                      className="font-medium text-accent-text hover:underline disabled:opacity-60"
                    >
                      Retry
                    </button>
                  )}
                </div>
              )}
              {removalPreviewsHasMore && onLoadMoreRemovalPreviews && !removalPreviewsLoadMoreError && (
                <button
                  type="button"
                  disabled={loadingMoreRemovalPreviews}
                  onClick={() => onLoadMoreRemovalPreviews()}
                  className="text-xs text-accent-text hover:underline disabled:opacity-60"
                >
                  {loadingMoreRemovalPreviews
                    ? 'Loading more…'
                    : removalRemaining > 0
                      ? `Show ${Math.min(limit, removalRemaining)} more${removalRemaining > limit ? ` of ${removalRemaining}` : ''}`
                      : 'Load more'}
                </button>
              )}
            </div>
          </Collapse>
          {removalPreviewsTruncated && !(removalPreviewsHasMore && onLoadMoreRemovalPreviews) && (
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
                        {recordedState !== 'cleanup' && <Badge severity={stateTone.badge}>{stateLabel}</Badge>}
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
