import { useCallback, useMemo, useState, type MouseEvent as ReactMouseEvent, type ReactNode, type Ref } from 'react'
import { clsx } from 'clsx'
import { CheckCircle2, CircleAlert, Search } from 'lucide-react'
import { Badge } from '../ui/Badge'
import { BoardTableSkeleton } from '../ui/BoardSkeleton'
import { FacetButton, FacetSection } from '../ui/Facet'
import { Input } from '../ui/Input'
import { TimeValue } from '../ui/ScheduleValue'
import { SortableTh, TH_CLASS, type SortDir } from '../ui/SortableTh'
import { Tooltip } from '../ui/Tooltip'
import { TABLE_DENSITY } from '../ui/table-density'
import type { ResourceCoverage } from '../../types/resource-coverage'
import { boundedCountLabel } from '../../utils/resource-coverage'
import type { GitOpsSummaryTile } from './GitOpsTableView'
import { WorkloadHealthCell, workloadHealthSortRank } from './workload-health'
import {
  sveltosClusterKey,
  sveltosRegistrationHasDeliveryProblem,
  sveltosRegistrationWorkloadHealth,
  type SveltosDeliveryUrgency,
  type SveltosRegistrationOverview,
} from './sveltos-display'

const isConnected = (row: Pick<SveltosRegistrationOverview, 'registered' | 'ready' | 'disconnected'>) =>
  Boolean(row.registered && row.ready === true && !row.disconnected)

const isConnectionUnknown = (row: Pick<SveltosRegistrationOverview, 'registered' | 'ready' | 'disconnected'>) =>
  !row.registered || (row.ready == null && !row.disconnected)

const filters = [
  { state: 'disconnected', matches: (row: SveltosRegistrationOverview) => Boolean(row.disconnected) },
  { state: 'delivery', matches: (row: SveltosRegistrationOverview) => sveltosRegistrationHasDeliveryProblem(row) },
  { state: 'ready', matches: (row: SveltosRegistrationOverview) => isConnected(row) },
  { state: 'unknown', matches: (row: SveltosRegistrationOverview) => isConnectionUnknown(row) },
  { state: 'paused', matches: (row: SveltosRegistrationOverview) => Boolean(row.paused) },
] as const satisfies readonly { state: string; matches: (row: SveltosRegistrationOverview) => boolean }[]

export type SveltosClusterFilterState = (typeof filters)[number]['state']

function summarizeSveltosClusters(
  rows: readonly SveltosRegistrationOverview[],
  options?: {
    coverageStatus?: ResourceCoverage['status']
    deliveryIncomplete?: boolean
  },
) {
  const connected = rows.filter(isConnected).length
  const notConnected = rows.filter(row => Boolean(row.disconnected)).length
  const unknown = rows.filter(isConnectionUnknown).length
  const paused = rows.filter(row => Boolean(row.paused)).length
  const deliveryProblems = rows.filter(row => sveltosRegistrationHasDeliveryProblem(row)).length
  const problemsIncomplete = Boolean(
    options?.deliveryIncomplete ||
    (options?.coverageStatus && options.coverageStatus !== 'complete') ||
    rows.some(row => row.partial || row.profilesPartial),
  )
  const problemsValue: number | string = problemsIncomplete
    ? (deliveryProblems > 0 ? `≥${deliveryProblems}` : '—')
    : deliveryProblems
  const problemsTooltip = problemsIncomplete
    ? options?.deliveryIncomplete
      ? deliveryProblems > 0
        ? "Lower bound: Radar couldn't read all ClusterSummaries, so more clusters may have delivery problems."
        : "Delivery problems are unknown because Radar couldn't read all ClusterSummaries."
      : deliveryProblems > 0
        ? 'Lower bound: cluster or profile coverage is incomplete, so more clusters may have delivery problems.'
        : 'Delivery problems are unknown because cluster or profile coverage is incomplete.'
    : undefined
  return {
    connected,
    notConnected,
    unknown,
    paused,
    deliveryProblems,
    problemsValue,
    problemsTooltip,
  }
}

export function buildSveltosClusterSummaryTiles(
  rows: readonly SveltosRegistrationOverview[],
  options?: {
    coverageStatus?: ResourceCoverage['status']
    deliveryIncomplete?: boolean
    activeState?: string
    hasQuery?: boolean
    onSelectState?: (state: SveltosClusterFilterState | undefined) => void
    onClear?: () => void
  },
): GitOpsSummaryTile[] {
  const { connected, notConnected, problemsValue, problemsTooltip } = summarizeSveltosClusters(rows, options)
  const activeState = options?.activeState
  const onSelectState = options?.onSelectState
  const toggle = (target: SveltosClusterFilterState) =>
    onSelectState ? () => onSelectState(activeState === target ? undefined : target) : undefined

  return [
    {
      key: 'clusters',
      label: options?.coverageStatus === 'partial' ? 'Observed Clusters' : 'Clusters',
      value: rows.length,
      tone: 'neutral',
      active: !activeState && !options?.hasQuery,
      onClick: options?.onClear ?? (onSelectState ? () => onSelectState(undefined) : undefined),
    },
    {
      key: 'connected',
      label: 'Connected',
      value: connected,
      tone: 'success',
      active: activeState === 'ready',
      onClick: toggle('ready'),
    },
    {
      key: 'notConnected',
      label: 'Not connected',
      value: notConnected,
      tone: 'error',
      active: activeState === 'disconnected',
      onClick: toggle('disconnected'),
    },
    {
      key: 'deliveryProblems',
      label: 'With delivery problems',
      value: problemsValue,
      tone: problemsValue === '—' ? 'neutral' : 'warning',
      tooltip: problemsTooltip,
      active: activeState === 'delivery',
      onClick: problemsValue === '—' ? undefined : toggle('delivery'),
    },
  ]
}

export function SveltosClusterFilterFacets({
  rows,
  coverageStatus,
  deliveryIncomplete,
  activeState,
  onSelectState,
}: {
  rows: readonly SveltosRegistrationOverview[]
  coverageStatus?: ResourceCoverage['status']
  deliveryIncomplete?: boolean
  activeState?: string
  onSelectState?: (state: SveltosClusterFilterState | undefined) => void
}) {
  if (rows.length === 0 && !activeState) return null
  const { connected, notConnected, unknown, paused, problemsValue, problemsTooltip } = summarizeSveltosClusters(rows, {
    coverageStatus,
    deliveryIncomplete,
  })
  const toggle = (target: SveltosClusterFilterState) =>
    onSelectState ? () => onSelectState(activeState === target ? undefined : target) : undefined

  return (
    <>
      <FacetSection icon={CheckCircle2} title="Connection">
        <FacetButton
          label="Connected"
          count={connected}
          active={activeState === 'ready'}
          tone="success"
          onClick={toggle('ready')}
        />
        <FacetButton
          label="Not connected"
          count={notConnected}
          active={activeState === 'disconnected'}
          tone="error"
          onClick={toggle('disconnected')}
        />
        <FacetButton
          label="Unknown"
          count={unknown}
          active={activeState === 'unknown'}
          onClick={toggle('unknown')}
        />
        {(paused > 0 || activeState === 'paused') && (
          <FacetButton
            label="Paused"
            count={paused}
            active={activeState === 'paused'}
            tone="warning"
            onClick={toggle('paused')}
          />
        )}
      </FacetSection>
      <FacetSection icon={CircleAlert} title="Delivery">
        <FacetButton
          label="With delivery problems"
          count={problemsValue}
          active={activeState === 'delivery'}
          tone={problemsValue === '—' ? 'neutral' : 'warning'}
          tooltip={problemsTooltip}
          onClick={problemsValue === '—' && activeState !== 'delivery' ? undefined : toggle('delivery')}
        />
      </FacetSection>
    </>
  )
}

type ClusterSortKey = 'cluster' | 'connection' | 'kubernetes' | 'profiles' | 'problems' | 'workloadHealth'

const CLUSTER_SORT_DEFAULT_DIR: Record<ClusterSortKey, SortDir> = {
  cluster: 'asc',
  connection: 'asc',
  kubernetes: 'desc',
  profiles: 'desc',
  problems: 'desc',
  workloadHealth: 'asc',
}

const DELIVERY_URGENCY_RANK: Record<SveltosDeliveryUrgency, number> = {
  critical: 4,
  warning: 3,
  progressing: 2,
  info: 1,
  ok: 0,
}

function clusterDisplayName(row: SveltosRegistrationOverview): string {
  return `${row.ref.namespace}/${row.ref.name}`
}

function connectionRank(row: SveltosRegistrationOverview): number {
  if (row.connectionStatus === 'Down') return 0
  if (row.disconnected || row.ready === false) return 1
  if (isConnectionUnknown(row)) return 2
  return 3
}

function compareKubernetesVersion(a: string | undefined, b: string | undefined): number {
  if (!a && !b) return 0
  if (!a) return -1
  if (!b) return 1
  const parse = (v: string) => {
    const m = /^v?(\d+)(?:\.(\d+))?(?:\.(\d+))?/.exec(v.trim())
    return m ? [Number(m[1]), Number(m[2] ?? 0), Number(m[3] ?? 0)] : null
  }
  const pa = parse(a)
  const pb = parse(b)
  if (pa && pb) {
    for (let i = 0; i < 3; i++) {
      if (pa[i] !== pb[i]) return pa[i] - pb[i]
    }
  }
  return a.localeCompare(b)
}

function profileSortValue(row: SveltosRegistrationOverview): number {
  const count = row.profileCount ?? 0
  const incomplete = Boolean(row.profilesPartial) || (row.unevaluatedProfiles ?? 0) > 0
  return incomplete && !count ? -1 : count
}

function deliveryUrgencyRank(row: SveltosRegistrationOverview): number {
  return row.delivery ? DELIVERY_URGENCY_RANK[row.delivery.urgency] : -1
}

function workloadHealthRank(row: SveltosRegistrationOverview): number {
  const health = sveltosRegistrationWorkloadHealth(row)
  return health ? workloadHealthSortRank(health.level, health.reason) : 6
}

function compareClusterRows(
  a: SveltosRegistrationOverview,
  b: SveltosRegistrationOverview,
  key: ClusterSortKey,
  dir: SortDir,
): number {
  const mult = dir === 'asc' ? 1 : -1
  if (key === 'cluster') return clusterDisplayName(a).localeCompare(clusterDisplayName(b)) * mult
  const primary =
    key === 'connection' ? connectionRank(a) - connectionRank(b)
      : key === 'kubernetes' ? compareKubernetesVersion(a.kubernetesVersion, b.kubernetesVersion)
      : key === 'profiles' ? profileSortValue(a) - profileSortValue(b)
      : key === 'workloadHealth' ? workloadHealthRank(a) - workloadHealthRank(b)
      : deliveryUrgencyRank(a) - deliveryUrgencyRank(b)
  return primary * mult || clusterDisplayName(a).localeCompare(clusterDisplayName(b))
}

const cellClass = clsx(TABLE_DENSITY.cellClass, 'border-b border-theme-border align-top')

// Readiness and connection status answer one question, whether Sveltos can
// reach the cluster, so they read as one badge; a pause rides beside it.
export function SveltosClusterConnectionBadges({ registration }: {
  registration: Pick<SveltosRegistrationOverview, 'registered' | 'ready' | 'disconnected' | 'connectionStatus' | 'paused'>
}) {
  const disconnected = Boolean(registration.disconnected)
  const ready = isConnected(registration)
  const label = !registration.registered ? 'Unknown'
    : registration.connectionStatus === 'Down' ? 'Disconnected'
    : registration.ready === false ? 'Not ready'
    : ready ? 'Connected' : 'Unknown'
  return (
    <div className="flex flex-wrap gap-1">
      <Badge severity={disconnected ? 'error' : ready ? 'success' : 'neutral'}>{label}</Badge>
      {registration.paused && <Badge severity="warning">Paused</Badge>}
    </div>
  )
}

export function SveltosClusterMode({ registration }: {
  registration: Pick<SveltosRegistrationOverview, 'registered' | 'pullMode' | 'agentLastReportTime'>
}) {
  if (!registration.registered) return <>Unknown</>
  if (!registration.pullMode) return <>Push</>
  const time = registration.agentLastReportTime
  return (
    <>
      Pull
      <div className="text-xs text-theme-text-secondary">
        {time ? <>Agent reported <TimeValue timestamp={time} /></> : 'Agent report unknown'}
      </div>
    </>
  )
}

export function SveltosClusterTable({
  rows,
  coverageStatus,
  deliveryIncomplete,
  truncated,
  totalRegistrations,
  hasMore,
  loadingMore,
  onLoadMore,
  loadMoreError,
  loading,
  filter,
  renderCluster,
  onOpenCluster,
  onOpenWorkloadHealth,
  rowKey = row => sveltosClusterKey(row.ref),
  searchInputRef,
  onClearNamespaces,
}: {
  rows: readonly SveltosRegistrationOverview[]
  coverageStatus: ResourceCoverage['status']
  deliveryIncomplete?: boolean
  truncated?: boolean
  totalRegistrations?: number
  hasMore?: boolean
  loadingMore?: boolean
  onLoadMore?: () => void
  loadMoreError?: string
  loading?: boolean
  filter?: {
    query: string
    state?: string
    onChange: (query: string, state?: string) => void
  }
  renderCluster: (row: SveltosRegistrationOverview) => ReactNode
  onOpenCluster?: (row: SveltosRegistrationOverview) => void
  /** Optional click handler for host-supplied `row.workloadHealth.href` links (e.g. SPA routing). */
  onOpenWorkloadHealth?: (row: SveltosRegistrationOverview, event: ReactMouseEvent<HTMLAnchorElement>) => void
  /** Rows from several management clusters can share a registration identity; the caller then keys them. */
  rowKey?: (row: SveltosRegistrationOverview) => string
  searchInputRef?: Ref<HTMLInputElement>
  onClearNamespaces?: () => void
}) {
  const [localQuery, setLocalQuery] = useState('')
  const [localState, setLocalState] = useState<(typeof filters)[number]['state']>()
  const [sort, setSort] = useState<{ key: ClusterSortKey; dir: SortDir } | null>(null)
  const onSort = useCallback(
    (key: ClusterSortKey) =>
      setSort((prev) => {
        const natural = CLUSTER_SORT_DEFAULT_DIR[key]
        if (!prev || prev.key !== key) return { key, dir: natural }
        if (prev.dir === natural) return { key, dir: natural === 'asc' ? 'desc' : 'asc' }
        return null
      }),
    [],
  )
  const query = filter?.query ?? localQuery
  const activeFilter = filters.find(item => item.state === (filter ? filter.state : localState))
  const state = activeFilter?.state
  const setFilter = (nextQuery: string, nextState?: typeof localState) => {
    if (filter) filter.onChange(nextQuery, nextState)
    else {
      setLocalQuery(nextQuery)
      setLocalState(nextState)
    }
  }
  const needle = query.trim().toLowerCase()
  const searched = useMemo(() => rows.filter(row => {
    if (!needle) return true
    const name = `${row.ref.namespace}/${row.ref.name}${row.ref.kind === 'Cluster' ? ' CAPI' : ''}`
    return name.toLowerCase().includes(needle) || Object.entries(row.labels ?? {})
      .some(([key, value]) => `${key}=${value}`.toLowerCase().includes(needle))
  }), [rows, needle])
  const showWorkloadHealth = useMemo(() => rows.some(row => sveltosRegistrationWorkloadHealth(row) != null), [rows])
  const visible = useMemo(() => {
    const filtered = activeFilter ? searched.filter(activeFilter.matches) : searched
    if (!sort || (sort.key === 'workloadHealth' && !showWorkloadHealth)) return filtered
    return [...filtered].sort((a, b) => compareClusterRows(a, b, sort.key, sort.dir))
  }, [searched, activeFilter, sort, showWorkloadHealth])
  const showTruncationNote = Boolean(truncated)
  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col">
      <div className={clsx('flex shrink-0 flex-wrap items-center gap-2 border-b border-theme-border bg-theme-surface/70', TABLE_DENSITY.toolbarClass)}>
        <div className="relative w-64">
          <Search className="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-theme-text-tertiary" />
          <Input
            ref={searchInputRef}
            type="search"
            aria-label="Filter managed clusters"
            placeholder="Filter managed clusters…"
            value={query}
            onChange={event => setFilter(event.target.value, state)}
            className="h-8 w-full rounded-md border border-theme-border bg-theme-base pl-8 pr-3 text-sm text-theme-text-primary placeholder:text-theme-text-tertiary focus:outline-none focus:ring-1 focus:ring-accent/50"
          />
        </div>
        {(query || state) && (
          <button type="button" onClick={() => setFilter('')} className="text-xs text-accent-text hover:underline">
            Clear filters
          </button>
        )}
        {onClearNamespaces && (
          <button type="button" onClick={onClearNamespaces} className="text-xs text-accent-text hover:underline">
            Clear namespace filter
          </button>
        )}
      </div>
      {!loading && (coverageStatus !== 'complete' || deliveryIncomplete || showTruncationNote) && (
        <div role="status" className="border-b border-theme-border px-4 py-2 text-xs text-theme-text-secondary">
          {coverageStatus !== 'complete' && (
            <p>Cluster inventory may be incomplete. Radar couldn't read all Sveltos cluster registrations or profiles.</p>
          )}
          {deliveryIncomplete && (
            <p>Delivery may be incomplete. Radar couldn't read all ClusterSummaries.</p>
          )}
          {showTruncationNote && (
            <p>
              {totalRegistrations != null && totalRegistrations > rows.length
                ? hasMore && onLoadMore
                  ? `Showing ${rows.length} of ${totalRegistrations} managed clusters. Search and filters apply to loaded rows — load more to see the rest.`
                  : `Showing ${rows.length} of ${totalRegistrations} managed clusters because the response size limit was reached.`
                : 'Some managed clusters were omitted because the response size limit was reached.'}
            </p>
          )}
        </div>
      )}
      {loading && rows.length === 0 ? <BoardTableSkeleton /> : visible.length === 0 ? (
        <p className="p-5 text-sm text-theme-text-secondary">
          {rows.length > 0 ? 'No managed clusters match the current filters.'
            : coverageStatus === 'complete' ? 'No managed clusters found in the requested scope.' : 'No managed clusters could be verified.'}
        </p>
      ) : (
        <div className="min-h-0 flex-1 overflow-auto">
          <table className="w-full min-w-[760px] border-separate border-spacing-0 text-sm">
            <thead className="sticky top-0 z-10 bg-theme-base">
              <tr>
                <SortableTh label="Cluster" sortKey="cluster" activeKey={sort?.key ?? null} direction={sort?.dir ?? 'asc'} onSort={onSort} />
                <SortableTh label="Connection" sortKey="connection" activeKey={sort?.key ?? null} direction={sort?.dir ?? 'asc'} onSort={onSort} />
                <SortableTh label="Delivery" sortKey="problems" activeKey={sort?.key ?? null} direction={sort?.dir ?? 'desc'} onSort={onSort} />
                {showWorkloadHealth && (
                  <SortableTh label="Workload health" sortKey="workloadHealth" activeKey={sort?.key ?? null} direction={sort?.dir ?? 'asc'} onSort={onSort} />
                )}
                <SortableTh label="Profiles" sortKey="profiles" activeKey={sort?.key ?? null} direction={sort?.dir ?? 'desc'} onSort={onSort} />
                <SortableTh label="Kubernetes" sortKey="kubernetes" activeKey={sort?.key ?? null} direction={sort?.dir ?? 'desc'} onSort={onSort} />
                <th scope="col" className={TH_CLASS}>Mode</th>
              </tr>
            </thead>
            <tbody>
              {visible.map(row => {
                const { ref } = row
                const profileCount = row.profileCount ?? 0
                const profilesPartial = Boolean(row.profilesPartial)
                const unevaluatedProfiles = row.unevaluatedProfiles ?? 0
                const profilesCountIncomplete = profilesPartial || unevaluatedProfiles > 0
                const profilesLabel = profilesCountIncomplete && !profileCount
                  ? 'Unknown'
                  : boundedCountLabel(profileCount, profilesCountIncomplete)
                const profilesTip = profilesCountIncomplete
                  ? 'Partial profile coverage — actual count may be higher.'
                  : undefined
                const workloadHealth = sveltosRegistrationWorkloadHealth(row)
                const delivery = row.delivery
                const fallbackDelivery = profilesPartial ? 'Unknown' : '—'
                return (
                  <tr
                    key={rowKey(row)}
                    className={clsx('bg-theme-base hover:bg-theme-hover', onOpenCluster && 'cursor-pointer')}
                    onClick={onOpenCluster && (event => {
                      if (event.target instanceof Element && !event.target.closest('a, button')) onOpenCluster(row)
                    })}
                  >
                    <td className={clsx(cellClass, 'whitespace-nowrap font-medium text-theme-text-primary')}>
                      {renderCluster(row)}
                      {ref.kind === 'Cluster' && <div className="text-xs text-theme-text-secondary">Cluster API</div>}
                    </td>
                    <td className={cellClass}>
                      <SveltosClusterConnectionBadges registration={row} />
                      {row.reason && (
                        <p title={row.reason} className="mt-1 line-clamp-2 max-w-xs break-words text-xs text-theme-text-secondary">
                          {row.reason}
                        </p>
                      )}
                    </td>
                    <td className={clsx(cellClass, 'min-w-44')}>
                      {delivery ? (
                        <div className="min-w-0 max-w-sm space-y-0.5">
                          {delivery.badgeLabel && (
                            <div className="flex flex-wrap items-center gap-1">
                              <Badge
                                severity={delivery.badgeSeverity}
                                size="sm"
                                className="shrink-0"
                              >
                                {delivery.badgeLabel}
                              </Badge>
                            </div>
                          )}
                          {delivery.breakdown && delivery.breakdown !== delivery.badgeLabel && (
                            <span className="block text-xs text-theme-text-secondary">
                              {delivery.breakdown}
                            </span>
                          )}
                          {delivery.reason && (
                            <span className="block truncate text-[11px] text-theme-text-tertiary" title={delivery.reason}>
                              {delivery.reason}
                            </span>
                          )}
                        </div>
                      ) : (
                        <span className={fallbackDelivery === '—' ? 'text-theme-text-tertiary' : 'text-theme-text-secondary'}>
                          {fallbackDelivery}
                        </span>
                      )}
                    </td>
                    {showWorkloadHealth && (
                      <td className={clsx(cellClass, 'min-w-36')}>
                        {workloadHealth ? (
                          <WorkloadHealthCell
                            health={workloadHealth}
                            onLinkClick={onOpenWorkloadHealth ? (event) => onOpenWorkloadHealth(row, event) : undefined}
                            detailClassName="max-w-xs text-xs"
                            plainDetailToneClass="text-theme-text-secondary"
                          />
                        ) : (
                          <span className="text-theme-text-tertiary">—</span>
                        )}
                      </td>
                    )}
                    <td className={clsx(cellClass, 'whitespace-nowrap')}>
                      {profilesTip ? (
                        <Tooltip content={profilesTip}>
                          <span className="cursor-help border-b border-dotted border-theme-text-tertiary/60">{profilesLabel}</span>
                        </Tooltip>
                      ) : profilesLabel}
                    </td>
                    <td className={clsx(cellClass, 'whitespace-nowrap')}>{row.kubernetesVersion || 'Unknown'}</td>
                    <td className={cellClass}><SveltosClusterMode registration={row} /></td>
                  </tr>
                )
              })}
            </tbody>
          </table>
          {((hasMore && onLoadMore) || loadMoreError) && (
            <div className="flex flex-wrap items-center gap-3 border-t border-theme-border px-4 py-2.5 text-xs text-theme-text-secondary">
              {hasMore && onLoadMore && !loadMoreError && (
                <>
                  <span>
                    Showing {rows.length}
                    {totalRegistrations != null ? ` of ${totalRegistrations}` : ''} managed clusters. Search and filters apply to loaded rows.
                  </span>
                  <button
                    type="button"
                    disabled={loadingMore}
                    onClick={onLoadMore}
                    className="font-medium text-accent-text hover:underline disabled:opacity-60"
                  >
                    {loadingMore ? 'Loading more…' : 'Load more'}
                  </button>
                </>
              )}
              {loadMoreError && (
                <>
                  <span className="text-red-500">
                    Could not load more managed clusters: {loadMoreError}
                  </span>
                  {onLoadMore && (
                    <button
                      type="button"
                      disabled={loadingMore}
                      onClick={onLoadMore}
                      className="font-medium text-accent-text hover:underline disabled:opacity-60"
                    >
                      Retry
                    </button>
                  )}
                </>
              )}
            </div>
          )}
        </div>
      )}
    </div>
  )
}
