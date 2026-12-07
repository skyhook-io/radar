import { useState, type ReactNode, type Ref } from 'react'
import { clsx } from 'clsx'
import { Badge } from '../ui/Badge'
import { BoardTableSkeleton } from '../ui/BoardSkeleton'
import { TimeValue } from '../ui/ScheduleValue'
import { TH_CLASS } from '../ui/SortableTh'
import { TABLE_DENSITY } from '../ui/table-density'
import type { StatusTone } from '../ui/status-tone'
import type { ResourceCoverage } from '../../types/resource-coverage'
import { boundedCountLabel } from '../../utils/resource-coverage'
import {
  sveltosClusterKey,
  type SveltosRegistrationOverview,
} from './sveltos-display'
import { SveltosStateFilter } from './SveltosStateFilter'

const isConnected = (row: Pick<SveltosRegistrationOverview, 'registered' | 'ready' | 'disconnected'>) =>
  Boolean(row.registered && row.ready === true && !row.disconnected)

const isConnectionUnknown = (row: Pick<SveltosRegistrationOverview, 'registered' | 'ready' | 'disconnected'>) =>
  !row.registered || (row.ready == null && !row.disconnected)

const filters = [
  { state: 'disconnected', label: 'not connected', tone: 'unhealthy', matches: (row: SveltosRegistrationOverview) => Boolean(row.disconnected) },
  { state: 'delivery', label: 'with delivery problems', tone: 'degraded', matches: (row: SveltosRegistrationOverview) => Boolean(row.hasDeliveryProblem) },
  { state: 'ready', label: 'connected', tone: 'healthy', matches: (row: SveltosRegistrationOverview) => isConnected(row) },
  { state: 'unknown', label: 'connection unknown', tone: 'unknown', matches: (row: SveltosRegistrationOverview) => isConnectionUnknown(row) },
  { state: 'paused', label: 'paused', tone: 'neutral', matches: (row: SveltosRegistrationOverview) => Boolean(row.paused) },
] as const satisfies readonly { state: string; label: string; tone: StatusTone; matches: (row: SveltosRegistrationOverview) => boolean }[]

const columns = ['Cluster', 'Connection', 'Kubernetes', 'Mode', 'Profiles', 'Delivery']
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
  loading,
  filter,
  renderCluster,
  onOpenCluster,
  rowKey = row => sveltosClusterKey(row.ref),
  searchInputRef,
  onClearNamespaces,
}: {
  rows: readonly SveltosRegistrationOverview[]
  coverageStatus: ResourceCoverage['status']
  deliveryIncomplete?: boolean
  truncated?: boolean
  totalRegistrations?: number
  loading?: boolean
  filter?: {
    query: string
    state?: string
    onChange: (query: string, state?: string) => void
  }
  renderCluster: (row: SveltosRegistrationOverview) => ReactNode
  onOpenCluster?: (row: SveltosRegistrationOverview) => void
  /** Rows from several management clusters can share a registration identity; the caller then keys them. */
  rowKey?: (row: SveltosRegistrationOverview) => string
  searchInputRef?: Ref<HTMLInputElement>
  onClearNamespaces?: () => void
}) {
  const [localQuery, setLocalQuery] = useState('')
  const [localState, setLocalState] = useState<(typeof filters)[number]['state']>()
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
  const searched = rows.filter(row => {
    if (!needle) return true
    const name = `${row.ref.namespace}/${row.ref.name}${row.ref.kind === 'Cluster' ? ' CAPI' : ''}`
    return name.toLowerCase().includes(needle) || Object.entries(row.labels ?? {})
      .some(([key, value]) => `${key}=${value}`.toLowerCase().includes(needle))
  })
  const visible = activeFilter ? searched.filter(activeFilter.matches) : searched
  const filterItems = filters.map(item => ({ ...item, count: searched.filter(item.matches).length }))
    .filter(item => item.count || item.state === state)
  const showTruncationNote = Boolean(truncated)
  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col">
      <div className={clsx('flex shrink-0 flex-wrap items-center gap-2 border-b border-theme-border bg-theme-surface', TABLE_DENSITY.toolbarClass)}>
        <input
          ref={searchInputRef}
          type="search"
          aria-label="Filter managed clusters"
          placeholder="Filter managed clusters…"
          value={query}
          onChange={event => setFilter(event.target.value, state)}
          className="w-56 rounded border border-theme-border bg-theme-base px-2 py-1 text-sm text-theme-text-primary placeholder:text-theme-text-tertiary"
        />
        <SveltosStateFilter
          label="Filter by cluster state"
          items={filterItems}
          selected={state}
          onSelect={next => setFilter(query, next)}
        />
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
                ? `Showing ${rows.length} of ${totalRegistrations} managed clusters because the response size limit was reached.`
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
              <tr>{columns.map(column => <th key={column} scope="col" className={TH_CLASS}>{column}</th>)}</tr>
            </thead>
            <tbody>
              {visible.map(row => {
                const { ref } = row
                const profileCount = row.profileCount ?? 0
                const profilesPartial = Boolean(row.profilesPartial)
                const unevaluatedProfiles = row.unevaluatedProfiles ?? 0
                const profilesCountIncomplete = profilesPartial || unevaluatedProfiles > 0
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
                    <td className={clsx(cellClass, 'whitespace-nowrap')}>{row.kubernetesVersion || 'Unknown'}</td>
                    <td className={cellClass}><SveltosClusterMode registration={row} /></td>
                    <td className={cellClass}>
                      {profilesCountIncomplete && !profileCount ? 'Unknown' : boundedCountLabel(profileCount, profilesCountIncomplete)}
                    </td>
                    <td className={clsx(cellClass, 'min-w-44')}>
                      {row.deliveryLabel || (profilesPartial ? 'Unknown' : '—')}
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
      )}
    </div>
  )
}
