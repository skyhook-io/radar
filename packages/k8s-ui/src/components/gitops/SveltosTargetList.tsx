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
  sveltosTargetParam,
  type SveltosCleanupRecord,
  type SveltosClusterRef,
  type SveltosDeliveryCounts,
  type SveltosRowTargetState,
  type SveltosSelectedTarget,
  type SveltosTargetDetail,
  type SveltosTargetState,
  sveltosRolloutWaitingSentence,
} from './sveltos-display'

// Past this many targets the list gets a search box and state filters.
const FILTER_THRESHOLD = 10
const PAGE = 50
// Problems open on arrival only while there are few enough to read at once.
const MAX_OPEN_PROBLEMS = 3

export function SveltosTargetBadge({ state }: { state: SveltosRowTargetState }) {
  if (state === 'cleanup') return <Badge severity="neutral">Cleaning up</Badge>
  const tone = SVELTOS_STATE_TONE[state] ?? SVELTOS_STATE_TONE.unknown
  const label = SVELTOS_STATE_LABEL[state] ?? state
  return <Badge severity={tone.badge}>{label}</Badge>
}

function cleanupRecordKey(record: SveltosCleanupRecord): string {
  return record.summaryRef.uid || `${record.summaryRef.namespace ?? ''}/${record.summaryRef.name}`
}

function targetMatchesSelected(ref: SveltosClusterRef, selected: string | undefined): boolean {
  if (!selected) return false
  if (sveltosTargetParam(ref) === selected) return true
  const parsed = parseSveltosTargetParam(selected)
  return Boolean(parsed && parsed.param === sveltosTargetParam(ref))
}

export interface SveltosTargetListProps {
  targets: SveltosTargetDetail[]
  targetsTotal?: number
  counts?: SveltosDeliveryCounts
  countsLowerBound?: boolean
  cleanup?: SveltosCleanupRecord[]
  cleanupTotal?: number
  cleanupTruncated?: boolean
  cleanupHasMore?: boolean
  cleanupPageReset?: boolean
  cleanupPageResetPaused?: boolean
  onLoadMoreCleanup?: () => void
  loadingMoreCleanup?: boolean
  removalPreviews?: SveltosTargetDetail[]
  removalPreviewsTotal?: number
  removalPreviewsTruncated?: boolean
  removalPreviewsHasMore?: boolean
  removalPreviewsPageReset?: boolean
  removalPreviewsPageResetPaused?: boolean
  onLoadMoreRemovalPreviews?: () => void
  loadingMoreRemovalPreviews?: boolean
  selectedTarget?: SveltosSelectedTarget
  targetsNotEvaluated?: boolean
  /** Targets in an active rollout wave whose failures are blocking waiting clusters. */
  rolloutHaltedBy?: SveltosClusterRef[]
  paused: boolean
  loading?: boolean
  hasMore?: boolean
  pageReset?: boolean
  pageResetPaused?: boolean
  onReloadPages?: () => void
  limit?: number
  onLoadMore?: () => void
  loadingMore?: boolean
  query?: string
  onQueryChange?: (q: string) => void
  stateFilter?: SveltosTargetState
  onStateFilterChange?: (state: SveltosTargetState | undefined) => void
  /** The target's name, linked to the cluster wherever the host can take the user. */
  renderTarget: (ref: SveltosClusterRef, target?: SveltosTargetDetail) => ReactNode
  /** Extra per-target context shown when the row is expanded, e.g. how the host matched it. */
  renderTargetDetails?: (target: SveltosTargetDetail) => ReactNode
  /** Rollout, plan and applied-object evidence shown when a target row is expanded. */
  renderTargetEvidence?: (target: SveltosTargetDetail, state: { isOpen: boolean }) => ReactNode
  /** Optional link/renderer for an active target's ClusterSummary (when summaryRef is present). */
  renderTargetSummary?: (target: SveltosTargetDetail) => ReactNode
  /** Optional link/renderer for a cleanup record's ClusterSummary. */
  renderCleanupSummary?: (record: SveltosCleanupRecord) => ReactNode
  /** Optional card heading rendered above the cluster list (e.g. "Per-cluster plans"). */
  heading?: string
  /** Auto-expand up to MAX_OPEN_PROBLEMS problem rows on first load. Defaults to true. */
  autoExpandProblems?: boolean
  /** Optional control placed on the right of the target toolbar row (e.g. "Explain targeting"). */
  toolbarAction?: ReactNode
  /** Optional empty state rendered when the profile has zero matching targets and no active filters. */
  emptyState?: ReactNode
  /** Optional action shown beside the missing-selected notice. */
  missingSelectedAction?: ReactNode
  /** Additional text local search matches when server-side search isn't wired. */
  targetSearchText?: (ref: SveltosClusterRef) => string | undefined
  /** "namespace/name" (or "capi:namespace/name") of a target to open and reveal. */
  selected?: string
  onOpenDependency?: (profile: string, target: SveltosClusterRef) => void
}

export function SveltosTargetList({
  targets,
  targetsTotal,
  counts,
  countsLowerBound = false,
  cleanup = [],
  cleanupTotal,
  cleanupTruncated = false,
  cleanupHasMore = false,
  cleanupPageReset = false,
  cleanupPageResetPaused = false,
  onLoadMoreCleanup,
  loadingMoreCleanup = false,
  removalPreviews = [],
  removalPreviewsTotal,
  removalPreviewsTruncated = false,
  removalPreviewsHasMore = false,
  removalPreviewsPageReset = false,
  removalPreviewsPageResetPaused = false,
  onLoadMoreRemovalPreviews,
  loadingMoreRemovalPreviews = false,
  selectedTarget,
  targetsNotEvaluated = false,
  rolloutHaltedBy,
  paused,
  loading = false,
  hasMore = false,
  pageReset = false,
  pageResetPaused = false,
  onReloadPages,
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
  autoExpandProblems = true,
  toolbarAction,
  emptyState,
  missingSelectedAction,
  targetSearchText,
  selected,
  onOpenDependency,
}: SveltosTargetListProps) {
  const panelBase = useId()
  const serverControlled = Boolean(onQueryChange || onStateFilterChange || onLoadMore)
  const [localQuery, setLocalQuery] = useState('')
  const [localStateFilter, setLocalStateFilter] = useState<SveltosTargetState | undefined>()
  const [shown, setShown] = useState(PAGE)
  const [cleanupShown, setCleanupShown] = useState(PAGE)
  const [removalPreviewsShown, setRemovalPreviewsShown] = useState(PAGE)

  const query = controlledQuery ?? localQuery
  const stateFilter = onStateFilterChange ? controlledStateFilter : localStateFilter
  const setQuery = (next: string) => {
    if (onQueryChange) onQueryChange(next)
    else setLocalQuery(next)
    setShown(PAGE)
  }
  const setStateFilter = (next: SveltosTargetState | undefined) => {
    if (onStateFilterChange) onStateFilterChange(next)
    else setLocalStateFilter(next)
    setShown(PAGE)
  }

  const pinnedTarget = selectedTarget?.membership === 'active' ? selectedTarget.target : undefined
  const pinnedCleanup = selectedTarget?.membership === 'cleanup' ? selectedTarget.cleanup : undefined
  const pinnedRemovalPreview = selectedTarget?.membership === 'removal_preview' ? selectedTarget.removalPreview : undefined

  const matchedCleanup = useMemo(
    () => pinnedCleanup ?? (selected ? cleanup.find(record => targetMatchesSelected(record.ref, selected)) : undefined),
    [cleanup, pinnedCleanup, selected],
  )

  const effectiveCleanup = useMemo(() => {
    if (!matchedCleanup) return cleanup
    const pinKey = cleanupRecordKey(matchedCleanup)
    return [matchedCleanup, ...cleanup.filter(record => cleanupRecordKey(record) !== pinKey)]
  }, [cleanup, matchedCleanup])

  const matchedRemovalPreview = useMemo(
    () => pinnedRemovalPreview ?? (selected ? removalPreviews.find(row => targetMatchesSelected(row.ref, selected)) : undefined),
    [removalPreviews, pinnedRemovalPreview, selected],
  )

  const effectiveRemovalPreviews = useMemo(() => {
    if (!matchedRemovalPreview) return removalPreviews
    const pinKey = sveltosClusterKey(matchedRemovalPreview.ref)
    return [matchedRemovalPreview, ...removalPreviews.filter(row => sveltosClusterKey(row.ref) !== pinKey)]
  }, [removalPreviews, matchedRemovalPreview])

  const effectiveCleanupTotal = cleanupTotal ?? effectiveCleanup.length
  const effectiveRemovalPreviewsTotal = removalPreviewsTotal ?? effectiveRemovalPreviews.length
  const [cleanupOpen, setCleanupOpen] = useState(
    Boolean(matchedCleanup) || effectiveCleanup.length <= MAX_OPEN_PROBLEMS,
  )
  const [removalPreviewsOpen, setRemovalPreviewsOpen] = useState(
    Boolean(matchedRemovalPreview) || effectiveRemovalPreviews.length <= MAX_OPEN_PROBLEMS,
  )
  const [toggled, setToggled] = useState<ReadonlyMap<string, boolean>>(new Map())
  // Which rows start open is decided once, after the first read settles, so a
  // refresh never closes a panel someone is reading.
  const [defaults, setDefaults] = useState<ReadonlySet<string> | null>(null)
  // A new deep link on the same page starts the list over around that target.
  const [prevSelected, setPrevSelected] = useState(selected)
  if (selected !== prevSelected) {
    setPrevSelected(selected)
    setToggled(new Map())
    setDefaults(null)
    if (!onQueryChange) setLocalQuery('')
    if (!onStateFilterChange) setLocalStateFilter(undefined)
    setShown(PAGE)
    if (matchedCleanup) setCleanupOpen(true)
    if (matchedRemovalPreview) setRemovalPreviewsOpen(true)
  }

  const currentMatchedCleanupKey = matchedCleanup ? cleanupRecordKey(matchedCleanup) : undefined
  const [prevMatchedCleanupKey, setPrevMatchedCleanupKey] = useState(currentMatchedCleanupKey)
  if (currentMatchedCleanupKey !== prevMatchedCleanupKey) {
    setPrevMatchedCleanupKey(currentMatchedCleanupKey)
    if (currentMatchedCleanupKey) setCleanupOpen(true)
  }

  const currentMatchedRemovalKey = matchedRemovalPreview ? sveltosClusterKey(matchedRemovalPreview.ref) : undefined
  const [prevMatchedRemovalKey, setPrevMatchedRemovalKey] = useState(currentMatchedRemovalKey)
  if (currentMatchedRemovalKey !== prevMatchedRemovalKey) {
    setPrevMatchedRemovalKey(currentMatchedRemovalKey)
    if (currentMatchedRemovalKey) setRemovalPreviewsOpen(true)
  }

  const selectedInTargets = selected ? targets.find(row => targetMatchesSelected(row.ref, selected)) : undefined
  const matchingPinnedTarget = pinnedTarget && (!selected || targetMatchesSelected(pinnedTarget.ref, selected))
    ? pinnedTarget
    : undefined
  const selectedRow = matchingPinnedTarget ?? selectedInTargets
  const selectedKey = selectedRow ? sveltosClusterKey(selectedRow.ref) : undefined

  const [prevSelectedKey, setPrevSelectedKey] = useState(selectedKey)
  if (selectedKey !== prevSelectedKey) {
    setPrevSelectedKey(selectedKey)
    if (selectedKey) {
      setToggled(current => {
        if (!current.has(selectedKey)) return current
        const next = new Map(current)
        next.delete(selectedKey)
        return next
      })
      setDefaults(new Set([selectedKey]))
    }
  }

  if (defaults === null && !loading) {
    const problems = autoExpandProblems ? targets.filter(row => SVELTOS_PROBLEM_STATES.has(row.state)) : []
    setDefaults(new Set(
      selectedKey
        ? [selectedKey]
        : problems.length <= MAX_OPEN_PROBLEMS
          ? problems.map(row => sveltosClusterKey(row.ref))
          : [],
    ))
  }
  const openByDefault = defaults ?? new Set(selectedKey ? [selectedKey] : [])
  const isOpenRow = (key: string) => toggled.get(key) ?? openByDefault.has(key)
  const toggle = (key: string) => setToggled(current => new Map(current).set(key, !(current.get(key) ?? openByDefault.has(key))))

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

  const fleetTotal = counts?.total ?? targetsTotal ?? targets.length
  const filtering = query !== '' || stateFilter !== undefined
  const filterable = fleetTotal > FILTER_THRESHOLD || filtering
  const needle = query.trim().toLowerCase()

  const visible = useMemo(() => {
    const base = serverControlled
      ? targets
      : targets.filter(row => {
          if (stateFilter && row.state !== stateFilter) return false
          return !needle || [sveltosTargetParam(row.ref), targetSearchText?.(row.ref)].some(text => text?.toLowerCase().includes(needle))
        })
    if (matchingPinnedTarget) {
      const pinKey = sveltosClusterKey(matchingPinnedTarget.ref)
      return [matchingPinnedTarget, ...base.filter(row => sveltosClusterKey(row.ref) !== pinKey)]
    }
    if (selectedInTargets && base.includes(selectedInTargets)) {
      return [selectedInTargets, ...base.filter(row => row !== selectedInTargets)]
    }
    return base
  }, [matchingPinnedTarget, needle, selectedInTargets, serverControlled, stateFilter, targetSearchText, targets])

  const page = serverControlled ? visible : visible.slice(0, shown)
  const localRemaining = serverControlled ? 0 : visible.length - page.length
  const serverRemaining = serverControlled && targetsTotal != null ? Math.max(0, targetsTotal - targets.length) : 0
  const resetFilters = () => {
    setQuery('')
    setStateFilter(undefined)
    setShown(PAGE)
  }
  const chipStates = SVELTOS_STATE_ORDER.filter(state => stateCounts.has(state) || state === stateFilter)
  const showMissingSelected = Boolean(
    selected &&
    !loading &&
    selectedTarget &&
    (selectedTarget.membership === 'not_targeted' || selectedTarget.membership === 'unverified'),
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
                <input
                  type="search"
                  value={query}
                  onChange={event => setQuery(event.target.value)}
                  placeholder={`Filter ${boundedCountLabel(fleetTotal, countsLowerBound)} clusters…`}
                  aria-label="Filter target clusters"
                  className="w-56 rounded-md border border-theme-border bg-theme-surface px-2.5 py-1.5 text-xs text-theme-text-primary placeholder:text-theme-text-tertiary"
                />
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
                  onSelect={setStateFilter}
                />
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
                // An open problem row shows the full controller message below, so the
                // header's first line would only repeat it.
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
                        onClick={() => toggle(key)}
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
                                  (row.state === 'dry-run' || row.state === 'wouldConflict') && row.modeNote && /^dry run\b/i.test(row.modeNote)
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
                          {renderTargetEvidence?.(row, { isOpen })}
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
      {serverControlled && pageResetPaused && onReloadPages && (
        <div className="flex flex-wrap items-center gap-2 text-xs text-theme-text-secondary">
          <span>Target order changed while paging.</span>
          <button
            type="button"
            onClick={onReloadPages}
            className="font-medium text-accent-text hover:underline"
          >
            Reload targets
          </button>
        </div>
      )}
      {serverControlled && !pageResetPaused && pageReset && (
        <p className="text-xs text-theme-text-tertiary">
          Target list refreshed from the start because cluster state changed.
        </p>
      )}
      {serverControlled && !pageResetPaused && hasMore && onLoadMore && (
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
              : 'Show more'}
        </button>
      )}
      {!serverControlled && localRemaining > 0 && (
        <button type="button" onClick={() => setShown(count => count + PAGE)} className="text-xs text-accent-text hover:underline">
          Show {Math.min(PAGE, localRemaining)} more{localRemaining > PAGE ? ` of ${localRemaining}` : ''}
        </button>
      )}
      {(effectiveRemovalPreviews.length > 0 || removalPreviewsTruncated || removalPreviewsHasMore) && (() => {
        const removalServerControlled = Boolean(onLoadMoreRemovalPreviews)
        const visibleRemovalPreviews = removalServerControlled
          ? effectiveRemovalPreviews
          : effectiveRemovalPreviews.slice(0, removalPreviewsShown)
        const localRemovalRemaining = removalServerControlled ? 0 : effectiveRemovalPreviews.length - visibleRemovalPreviews.length
        const serverRemovalRemaining = removalServerControlled
          ? Math.max(0, effectiveRemovalPreviewsTotal - effectiveRemovalPreviews.length)
          : 0
        return (
          <section className="space-y-2">
            <button
              type="button"
              aria-expanded={removalPreviewsOpen}
              aria-controls={`${panelBase}-removal-previews`}
              onClick={() => setRemovalPreviewsOpen(open => !open)}
              className="inline-flex items-center gap-1.5 text-sm font-medium text-theme-text-primary"
            >
              <CollapseChevron open={removalPreviewsOpen} className="h-4 w-4" />
              Removal previews · {effectiveRemovalPreviewsTotal} {effectiveRemovalPreviewsTotal === 1 ? 'cluster' : 'clusters'}
            </button>
            <Collapse open={removalPreviewsOpen} id={`${panelBase}-removal-previews`} mountLazily>
              {visibleRemovalPreviews.length > 0 && (
                <ul className="divide-y divide-theme-border rounded-lg border border-theme-border bg-theme-surface">
                  {visibleRemovalPreviews.map(row => {
                    const rowKey = sveltosClusterKey(row.ref)
                    const isPinned = Boolean(
                      (matchedRemovalPreview && sveltosClusterKey(matchedRemovalPreview.ref) === rowKey) ||
                      targetMatchesSelected(row.ref, selected),
                    )
                    return (
                      <li key={rowKey} className={clsx('space-y-2 p-3', isPinned && 'bg-theme-hover/40')}>
                        <div className="flex flex-wrap items-center gap-2 text-sm font-medium text-theme-text-primary">
                          {renderTarget(row.ref, row)}
                          <SveltosTargetBadge state={row.state} />
                          {row.unmatched && <Badge severity="neutral">No longer matched</Badge>}
                          {row.summaryRef && renderTargetSummary && (
                            <span className="text-xs font-normal text-theme-text-secondary">{renderTargetSummary(row)}</span>
                          )}
                        </div>
                        {row.reason && <p className="text-xs text-theme-text-secondary">{row.reason}</p>}
                        {renderTargetEvidence?.(row, { isOpen: removalPreviewsOpen })}
                      </li>
                    )
                  })}
                </ul>
              )}
              {removalServerControlled && removalPreviewsPageResetPaused && onReloadPages ? (
                <div className="flex flex-wrap items-center gap-2 pt-2 text-xs text-theme-text-secondary">
                  <span>Removal preview order changed while paging.</span>
                  <button
                    type="button"
                    onClick={onReloadPages}
                    className="font-medium text-accent-text hover:underline"
                  >
                    Reload targets
                  </button>
                </div>
              ) : removalPreviewsPageReset && (
                <p className="pt-2 text-xs text-theme-text-tertiary">
                  Removal previews refreshed from the start because cluster state changed.
                </p>
              )}
              {removalServerControlled && !removalPreviewsPageResetPaused && removalPreviewsHasMore && onLoadMoreRemovalPreviews ? (
                <button
                  type="button"
                  disabled={loadingMoreRemovalPreviews}
                  onClick={() => onLoadMoreRemovalPreviews()}
                  className="pt-2 text-xs text-accent-text hover:underline disabled:opacity-60"
                >
                  {loadingMoreRemovalPreviews
                    ? 'Loading more removal previews…'
                    : serverRemovalRemaining > 0
                      ? `Show ${Math.min(PAGE, serverRemovalRemaining)} more${serverRemovalRemaining > PAGE ? ` of ${serverRemovalRemaining}` : ''}`
                      : 'Show more removal previews'}
                </button>
              ) : localRemovalRemaining > 0 ? (
                <button
                  type="button"
                  onClick={() => setRemovalPreviewsShown(count => count + PAGE)}
                  className="pt-2 text-xs text-accent-text hover:underline"
                >
                  Show {Math.min(PAGE, localRemovalRemaining)} more{localRemovalRemaining > PAGE ? ` of ${localRemovalRemaining}` : ''}
                </button>
              ) : removalPreviewsTruncated ? (
                <p className={clsx('text-xs text-theme-text-tertiary', visibleRemovalPreviews.length > 0 && 'pt-2')}>
                  List shortened (showing {visibleRemovalPreviews.length} of {effectiveRemovalPreviewsTotal} removal previews).
                </p>
              ) : null}
            </Collapse>
          </section>
        )
      })()}
      {(effectiveCleanup.length > 0 || cleanupTruncated || cleanupHasMore) && (() => {
        const cleanupServerControlled = Boolean(onLoadMoreCleanup)
        const visibleCleanup = cleanupServerControlled
          ? effectiveCleanup
          : effectiveCleanup.slice(0, cleanupShown)
        const localCleanupRemaining = cleanupServerControlled ? 0 : effectiveCleanup.length - visibleCleanup.length
        const serverCleanupRemaining = cleanupServerControlled
          ? Math.max(0, effectiveCleanupTotal - effectiveCleanup.length)
          : 0
        return (
          <section className="space-y-2">
            <button
              type="button"
              aria-expanded={cleanupOpen}
              aria-controls={`${panelBase}-cleanup`}
              onClick={() => setCleanupOpen(open => !open)}
              className="inline-flex items-center gap-1.5 text-sm font-medium text-theme-text-primary"
            >
              <CollapseChevron open={cleanupOpen} className="h-4 w-4" />
              Cleanup · {effectiveCleanupTotal} {effectiveCleanupTotal === 1 ? 'record' : 'records'}
            </button>
            <Collapse open={cleanupOpen} id={`${panelBase}-cleanup`} mountLazily>
              {visibleCleanup.length > 0 && (
                <ul className="divide-y divide-theme-border rounded-lg border border-theme-border bg-theme-surface">
                  {visibleCleanup.map(record => {
                    const recordKey = cleanupRecordKey(record)
                    const isPinned = Boolean(
                      (matchedCleanup && cleanupRecordKey(matchedCleanup) === recordKey) ||
                      targetMatchesSelected(record.ref, selected),
                    )
                    const stateTone = SVELTOS_STATE_TONE[record.state] ?? SVELTOS_STATE_TONE.cleanup
                    const stateLabel = SVELTOS_STATE_LABEL[record.state] ?? record.state
                    const cleanupNote = sveltosActiveCleanupBehaviorLabel(record)
                    return (
                      <li key={recordKey} className={clsx('space-y-1.5 p-3', isPinned && 'bg-theme-hover/40')}>
                        <div className="flex flex-wrap items-center gap-2 text-sm font-medium text-theme-text-primary">
                          {renderTarget(record.ref)}
                          {record.unmatched && <Badge severity="neutral">No longer matched</Badge>}
                          {record.cleaning && <Badge severity="warning">Cleaning up</Badge>}
                          {record.state !== 'cleanup' && <Badge severity={stateTone.badge}>{stateLabel}</Badge>}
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
              {cleanupServerControlled && cleanupPageResetPaused && onReloadPages ? (
                <div className="flex flex-wrap items-center gap-2 pt-2 text-xs text-theme-text-secondary">
                  <span>Cleanup record order changed while paging.</span>
                  <button
                    type="button"
                    onClick={onReloadPages}
                    className="font-medium text-accent-text hover:underline"
                  >
                    Reload targets
                  </button>
                </div>
              ) : cleanupPageReset && (
                <p className="pt-2 text-xs text-theme-text-tertiary">
                  Cleanup records refreshed from the start because cluster state changed.
                </p>
              )}
              {cleanupServerControlled && !cleanupPageResetPaused && cleanupHasMore && onLoadMoreCleanup ? (
                <button
                  type="button"
                  disabled={loadingMoreCleanup}
                  onClick={() => onLoadMoreCleanup()}
                  className="pt-2 text-xs text-accent-text hover:underline disabled:opacity-60"
                >
                  {loadingMoreCleanup
                    ? 'Loading more cleanup records…'
                    : serverCleanupRemaining > 0
                      ? `Show ${Math.min(PAGE, serverCleanupRemaining)} more${serverCleanupRemaining > PAGE ? ` of ${serverCleanupRemaining}` : ''}`
                      : 'Show more cleanup records'}
                </button>
              ) : localCleanupRemaining > 0 ? (
                <button
                  type="button"
                  onClick={() => setCleanupShown(count => count + PAGE)}
                  className="pt-2 text-xs text-accent-text hover:underline"
                >
                  Show {Math.min(PAGE, localCleanupRemaining)} more{localCleanupRemaining > PAGE ? ` of ${localCleanupRemaining}` : ''}
                </button>
              ) : cleanupTruncated ? (
                <p className={clsx('text-xs text-theme-text-tertiary', visibleCleanup.length > 0 && 'pt-2')}>
                  List shortened (showing {visibleCleanup.length} of {effectiveCleanupTotal} cleanup records).
                </p>
              ) : null}
            </Collapse>
          </section>
        )
      })()}
    </div>
  )
}
