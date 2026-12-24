import { useCallback, useMemo, useState, type ReactNode, type Ref } from 'react'
import { clsx } from 'clsx'
import { CheckCircle2, CircleAlert, Search } from 'lucide-react'
import { Badge } from '../ui/Badge'
import { BoardTableSkeleton } from '../ui/BoardSkeleton'
import { FacetButton, FacetSection } from '../ui/Facet'
import { Input } from '../ui/Input'
import { TimeValue } from '../ui/ScheduleValue'
import { SortableTh, type SortDir } from '../ui/SortableTh'
import { Tooltip } from '../ui/Tooltip'
import { TABLE_DENSITY } from '../ui/table-density'
import type { ResourceCoverage } from '../../types/resource-coverage'
import { boundedCountLabel } from '../../utils/resource-coverage'
import type { GitOpsSummaryTile } from './GitOpsTableView'
import { WorkloadHealthCell, workloadHealthSortRank } from './workload-health'
import {
  sveltosClusterKey,
  firstSveltosReasonLine,
  summarizeSveltosFailure,
  isSveltosClusterNotConnected,
  sveltosClusterConnectionStatus,
  sveltosRegistrationHasDeliveryProblem,
  SVELTOS_DELIVERY_BUCKET_RANK,
} from './sveltos-display'
import type { SveltosRegistrationRow } from '../../types/sveltos'

const isConnected = (row: Pick<SveltosRegistrationRow, 'ref' | 'ready' | 'connectionStatus'>) =>
  Boolean(row.ref.uid && row.ready === true && !isSveltosClusterNotConnected(row))

const isConnectionUnknown = (row: Pick<SveltosRegistrationRow, 'ref' | 'ready' | 'connectionStatus'>) =>
  !row.ref.uid || (row.ready == null && !isSveltosClusterNotConnected(row))

const filters = [
  { state: 'disconnected', matches: isSveltosClusterNotConnected },
  { state: 'delivery', matches: (row: SveltosRegistrationRow) => sveltosRegistrationHasDeliveryProblem(row) },
  { state: 'ready', matches: (row: SveltosRegistrationRow) => isConnected(row) },
  { state: 'unknown', matches: (row: SveltosRegistrationRow) => isConnectionUnknown(row) },
  { state: 'paused', matches: (row: SveltosRegistrationRow) => Boolean(row.paused) },
] as const satisfies readonly { state: string; matches: (row: SveltosRegistrationRow) => boolean }[]

export type SveltosClusterFilterState = (typeof filters)[number]['state']

function summarizeSveltosClusters(
  rows: readonly SveltosRegistrationRow[],
  options?: {
    coverageStatus?: ResourceCoverage['status']
    deliveryIncomplete?: boolean
  },
) {
  const connected = rows.filter(isConnected).length
  const notConnected = rows.filter(isSveltosClusterNotConnected).length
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
  rows: readonly SveltosRegistrationRow[],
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
  matchFacet,
  healthFacet,
  managementFacet,
}: {
  rows: readonly SveltosRegistrationRow[]
  coverageStatus?: ResourceCoverage['status']
  deliveryIncomplete?: boolean
  activeState?: string
  matchFacet?: ReactNode
  healthFacet?: ReactNode
  managementFacet?: ReactNode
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
      <FacetSection icon={CheckCircle2} title="Sveltos connection">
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
      {matchFacet}
      {healthFacet}
      {managementFacet}
    </>
  )
}

type ClusterSortKey = 'management' | 'cluster' | 'connection' | 'kubernetes' | 'profiles' | 'problems' | 'workloadHealth'

const CLUSTER_SORT_DEFAULT_DIR: Record<ClusterSortKey, SortDir> = {
  cluster: 'asc',
  management: 'asc',
  connection: 'asc',
  kubernetes: 'desc',
  profiles: 'desc',
  problems: 'desc',
  workloadHealth: 'asc',
}

function clusterDisplayName(row: SveltosRegistrationRow): string {
  return `${row.ref.namespace}/${row.ref.name}`
}

function connectionRank(row: SveltosRegistrationRow): number {
  if (row.connectionStatus === 'Down') return 0
  if (isSveltosClusterNotConnected(row)) return 1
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

function profileSortValue(row: SveltosRegistrationRow): number {
  const count = row.profileCount ?? 0
  const incomplete = Boolean(row.profilesPartial) || (row.unevaluatedProfiles ?? 0) > 0
  return incomplete && !count ? -1 : count
}

function deliveryBucketRank(row: SveltosRegistrationRow): number {
  return row.delivery ? SVELTOS_DELIVERY_BUCKET_RANK[row.delivery.bucket] : 5
}

function workloadHealthRank(row: SveltosRegistrationRow): number {
  const health = row.workloadHealth
  return health ? workloadHealthSortRank(health.level, health.reason) : 6
}

function compareClusterRows(
  a: SveltosRegistrationRow,
  b: SveltosRegistrationRow,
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
      : deliveryBucketRank(b) - deliveryBucketRank(a)
  return primary * mult || clusterDisplayName(a).localeCompare(clusterDisplayName(b))
}

const cellClass = 'border-b border-theme-border px-2 py-1 align-top'

// Readiness and connection status answer one question, whether Sveltos can
// reach the cluster, so they read as one badge; a pause rides beside it.
export function SveltosClusterConnectionBadges({ registration, showMode }: {
  registration: Pick<SveltosRegistrationRow, 'ref' | 'ready' | 'connectionStatus' | 'paused' | 'pullMode' | 'agentLastReportTime'>
  showMode?: boolean
}) {
  const { label, severity } = sveltosClusterConnectionStatus(registration)
  return (
    <div className="flex flex-wrap gap-1">
      {showMode && registration.ref.uid && registration.ref.kind === 'SveltosCluster' ? (
        <Tooltip content={<SveltosClusterMode registration={registration} />}>
          <span tabIndex={0}><Badge severity={severity}>{label}</Badge></span>
        </Tooltip>
      ) : <Badge severity={severity}>{label}</Badge>}
      {registration.paused && <Badge severity="info">Paused</Badge>}
    </div>
  )
}

function SveltosClusterDeliveryCell({ registration }: {
  registration: Pick<SveltosRegistrationRow, 'delivery' | 'profilesPartial'>
}) {
  const { delivery } = registration
  const reason = firstSveltosReasonLine(delivery?.reason)
  const counts = delivery?.counts
  const problems = [
    [counts?.failed, 'failed'],
    [counts?.conflict, counts?.conflict === 1 ? 'conflict' : 'conflicts'],
    [counts?.wouldConflict, 'would conflict'],
    [counts?.blocked, 'blocked'],
    [delivery?.driftTargets, 'drifted'],
  ] as const
  const problemLine = problems.flatMap(([count, label]) => count
    ? [`${boundedCountLabel(count, delivery?.certainty !== 'exact')} ${label}`]
    : []).join(' · ')
  const fallbackDelivery = registration.profilesPartial ? 'Unknown' : '—'
  return delivery ? (
    <div className="flex min-w-0 flex-col items-start gap-0.5">
      <Badge severity={delivery.badgeSeverity} size="sm" title={delivery.breakdown}>{delivery.badgeLabel}</Badge>
      {problemLine && (
        <span className="w-full truncate text-[11px] leading-3.5 text-theme-text-secondary" title={problemLine}>
          {problemLine}
        </span>
      )}
      {reason && (
        <Tooltip content={<span className="whitespace-pre-wrap break-words">{delivery.reason}</span>}>
          <span tabIndex={0} className="line-clamp-2 break-words text-xs leading-3.5 text-theme-text-primary">
            {summarizeSveltosFailure(reason)}
          </span>
        </Tooltip>
      )}
    </div>
  ) : (
    <span className={fallbackDelivery === '—' ? 'text-theme-text-tertiary' : 'text-theme-text-secondary'}>
      {fallbackDelivery}
    </span>
  )
}

function SveltosClusterProfileCountCell({ registration }: {
  registration: Pick<SveltosRegistrationRow, 'profileCount' | 'profilesPartial' | 'unevaluatedProfiles'>
}) {
  const profileCount = registration.profileCount ?? 0
  const profilesPartial = Boolean(registration.profilesPartial)
  const unevaluatedProfiles = registration.unevaluatedProfiles ?? 0
  const profilesCountIncomplete = profilesPartial || unevaluatedProfiles > 0
  const profilesLabel = profilesCountIncomplete && !profileCount
    ? 'Unknown'
    : boundedCountLabel(profileCount, profilesCountIncomplete)
  const profilesTip = profilesCountIncomplete
    ? 'Partial profile coverage — actual count may be higher.'
    : undefined
  return profilesTip ? (
    <Tooltip content={profilesTip}>
      <span className="cursor-help border-b border-dotted border-theme-text-tertiary/60">{profilesLabel}</span>
    </Tooltip>
  ) : profilesLabel
}

export function SveltosClusterMode({ registration }: {
  registration: Pick<SveltosRegistrationRow, 'ref' | 'pullMode' | 'agentLastReportTime'>
}) {
  if (!registration.ref.uid || registration.ref.kind !== 'SveltosCluster') return <>Unknown</>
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

export function SveltosClusterTable<Row extends SveltosRegistrationRow>({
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
  renderHubLink,
  managementCluster,
  searchText,
  filterRow,
  onClearFilters,
  onOpenCluster,
  rowKey = row => sveltosClusterKey(row.ref),
  searchInputRef,
  onClearNamespaces,
}: {
  rows: readonly Row[]
  coverageStatus: ResourceCoverage['status']
  deliveryIncomplete?: boolean
  truncated?: boolean
  totalRegistrations?: number
  hasMore?: boolean
  loadingMore?: boolean
  onLoadMore?: () => void
  loadMoreError?: string
  loading?: boolean
  filter: {
    query: string
    state?: string
    onChange: (query: string, state?: string) => void
  }
  renderCluster: (row: Row) => ReactNode
  renderHubLink?: (row: Row) => ReactNode
  managementCluster?: (row: Row) => string
  searchText?: (row: Row) => string
  filterRow?: (row: Row) => boolean
  onClearFilters?: () => void
  onOpenCluster?: (row: Row) => void
  /** Rows from several management clusters can share a registration identity; the caller then keys them. */
  rowKey?: (row: Row) => string
  searchInputRef?: Ref<HTMLInputElement>
  onClearNamespaces?: () => void
}) {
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
  const { query, onChange: setFilter } = filter
  const activeFilter = filters.find(item => item.state === filter.state)
  const state = activeFilter?.state
  const needle = query.trim().toLowerCase()
  const searched = useMemo(() => rows.filter(row => {
    if (filterRow && !filterRow(row)) return false
    if (!needle) return true
    const name = `${row.ref.namespace}/${row.ref.name}${row.ref.kind === 'Cluster' ? ' CAPI' : ''}`
    return name.toLowerCase().includes(needle) || searchText?.(row).toLowerCase().includes(needle) || Object.entries(row.labels ?? {})
      .some(([key, value]) => `${key}=${value}`.toLowerCase().includes(needle))
  }), [rows, needle, filterRow, searchText])
  const showWorkloadHealth = useMemo(() => rows.some(row => row.workloadHealth != null), [rows])
  const visible = useMemo(() => {
    const filtered = activeFilter ? searched.filter(activeFilter.matches) : searched
    if (!sort || (sort.key === 'workloadHealth' && !showWorkloadHealth)) {
      return [...filtered].sort((a, b) =>
        Number(isSveltosClusterNotConnected(b)) - Number(isSveltosClusterNotConnected(a)) ||
        Number(sveltosRegistrationHasDeliveryProblem(b)) - Number(sveltosRegistrationHasDeliveryProblem(a)) ||
        workloadHealthRank(a) - workloadHealthRank(b),
      )
    }
    if (sort.key === 'management' && managementCluster) {
      return [...filtered].sort((a, b) => managementCluster(a).localeCompare(managementCluster(b)) * (sort.dir === 'asc' ? 1 : -1))
    }
    return [...filtered].sort((a, b) => compareClusterRows(a, b, sort.key, sort.dir))
  }, [searched, activeFilter, sort, showWorkloadHealth, managementCluster])
  const showTruncationNote = Boolean(truncated)
  const completeInventory = coverageStatus === 'complete' && !showTruncationNote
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
        {visible.length > 0 && (query || state || onClearFilters) && (
          <button type="button" onClick={onClearFilters ?? (() => setFilter(''))} className="text-xs text-accent-text hover:underline">
            Clear filters
          </button>
        )}
        {!loading && completeInventory && rows.length > 0 && (
          <span role="status" className="text-xs text-theme-text-secondary">Showing {visible.length} of {rows.length}</span>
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
      <div className="min-h-0 flex-1 overflow-auto">
        {loading && rows.length === 0 ? <BoardTableSkeleton /> : visible.length === 0 ? (
          <div className="flex min-h-40 flex-col items-center justify-center gap-2 p-5 text-center text-sm text-theme-text-secondary">
            <p>
              {rows.length > 0
                ? completeInventory
                  ? 'No managed clusters match the current filters.'
                  : 'No visible managed clusters match the current filters.'
                : completeInventory ? 'No managed clusters found in this scope. Check the registrations on the Sveltos management cluster.' : 'No managed clusters visible in this scope.'}
            </p>
            {(query || state || onClearFilters) && (
              <button type="button" onClick={onClearFilters ?? (() => setFilter(''))} className="text-xs text-accent-text hover:underline">Clear filters</button>
            )}
          </div>
        ) : (
          <table className="w-full min-w-[850px] table-fixed border-separate border-spacing-0 text-sm [&_th]:px-2 [&_th]:text-[11px] [&_th]:tracking-normal">
            <thead className="sticky top-0 z-10 bg-theme-base">
              <tr>
                <SortableTh label="Cluster" sortKey="cluster" className="w-[17%]" activeKey={sort?.key ?? null} direction={sort?.dir ?? 'asc'} onSort={onSort} />
                {managementCluster && <SortableTh label="Management cluster" sortKey="management" className="w-28" activeKey={sort?.key ?? null} direction={sort?.dir ?? 'asc'} onSort={onSort} />}
                <SortableTh label="Sveltos connection" sortKey="connection" className="w-28" activeKey={sort?.key ?? null} direction={sort?.dir ?? 'asc'} onSort={onSort} />
                <SortableTh label="Delivery" sortKey="problems" activeKey={sort?.key ?? null} direction={sort?.dir ?? 'desc'} onSort={onSort} />
                {showWorkloadHealth && (
                  <SortableTh label="Workload health" sortKey="workloadHealth" className="w-[16%]" activeKey={sort?.key ?? null} direction={sort?.dir ?? 'asc'} onSort={onSort} />
                )}
                <SortableTh label="Profiles" sortKey="profiles" className="w-[88px]" activeKey={sort?.key ?? null} direction={sort?.dir ?? 'desc'} onSort={onSort} />
                <SortableTh label="Kubernetes" sortKey="kubernetes" className="w-28" activeKey={sort?.key ?? null} direction={sort?.dir ?? 'desc'} onSort={onSort} />
              </tr>
            </thead>
            <tbody>
              {visible.map(row => {
                const { ref } = row
                const workloadHealth = row.workloadHealth
                return (
                  <tr
                    key={rowKey(row)}
                    className={clsx('bg-theme-base hover:bg-theme-hover', onOpenCluster && 'cursor-pointer')}
                    onClick={onOpenCluster && (event => {
                      if (event.target instanceof Element && !event.target.closest('a, button')) onOpenCluster(row)
                    })}
                  >
                    <td className={clsx(cellClass, 'break-words font-medium text-theme-text-primary')}>
                      {renderHubLink?.(row)}
                      {renderCluster(row)}
                      {ref.kind === 'Cluster' && <div className="text-xs text-theme-text-secondary">Cluster API</div>}
                    </td>
                    {managementCluster && <td className={clsx(cellClass, 'break-words')}>{managementCluster(row)}</td>}
                    <td className={cellClass}>
                      <SveltosClusterConnectionBadges registration={row} showMode />
                      {row.reason && (
                        <Tooltip content={<span className="whitespace-pre-wrap break-words">{row.reason}</span>}>
                          <span tabIndex={0} className="mt-1 line-clamp-2 max-w-56 break-words text-xs text-theme-text-primary">
                            {firstSveltosReasonLine(row.reason)}
                          </span>
                        </Tooltip>
                      )}
                    </td>
                    <td className={cellClass}>
                      <SveltosClusterDeliveryCell registration={row} />
                    </td>
                    {showWorkloadHealth && (
                      <td className={cellClass}>
                        {workloadHealth ? (
                          <WorkloadHealthCell
                            health={workloadHealth}
                            detailClassName="max-w-xs text-xs"
                            plainDetailToneClass="text-theme-text-secondary"
                          />
                        ) : (
                          <span className="text-theme-text-tertiary">—</span>
                        )}
                      </td>
                    )}
                    <td className={clsx(cellClass, 'whitespace-nowrap')}>
                      <SveltosClusterProfileCountCell registration={row} />
                    </td>
                    <td className={clsx(cellClass, 'break-words')}>{row.kubernetesVersion || 'Unknown'}</td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        )}
        {!loading && ((hasMore && onLoadMore) || loadMoreError) && (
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
    </div>
  )
}
