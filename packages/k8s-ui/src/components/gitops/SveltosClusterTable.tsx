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
import { sveltosTargetKey } from './sveltos'
import { sveltosClusterConnection, type SveltosClusterRow } from './sveltos-clusters'
import { SveltosStateFilter } from './SveltosStateFilter'

const filters = [
  { state: 'disconnected', label: 'not connected', tone: 'unhealthy', matches: (row: SveltosClusterRow) => sveltosClusterConnection(row.registration).disconnected },
  { state: 'delivery', label: 'with delivery problems', tone: 'degraded', matches: (row: SveltosClusterRow) => row.hasDeliveryProblem },
  { state: 'ready', label: 'connected', tone: 'healthy', matches: (row: SveltosClusterRow) => sveltosClusterConnection(row.registration).ready },
  { state: 'unknown', label: 'connection unknown', tone: 'unknown', matches: (row: SveltosClusterRow) => {
    const { readiness, disconnected } = sveltosClusterConnection(row.registration)
    return readiness == null && !disconnected
  } },
  { state: 'paused', label: 'paused', tone: 'neutral', matches: (row: SveltosClusterRow) => row.registration?.spec?.paused === true },
] as const satisfies readonly { state: string; label: string; tone: StatusTone; matches: (row: SveltosClusterRow) => boolean }[]

const columns = ['Cluster', 'Connection', 'Kubernetes', 'Mode', 'Profiles', 'Delivery']
const cellClass = clsx(TABLE_DENSITY.cellClass, 'border-b border-theme-border align-top')

// Readiness and connection status answer one question, whether Sveltos can
// reach the cluster, so they read as one badge; a pause rides beside it.
export function SveltosClusterConnectionBadges({ registration }: Pick<SveltosClusterRow, 'registration'>) {
  const status = registration?.status
  const { disconnected, ready, readiness } = sveltosClusterConnection(registration)
  const label = !registration ? 'Unknown'
    : status?.connectionStatus === 'Down' ? 'Disconnected'
    : readiness === false ? 'Not ready'
    : ready ? 'Connected' : 'Unknown'
  return (
    <div className="flex flex-wrap gap-1">
      <Badge severity={disconnected ? 'error' : ready ? 'success' : 'neutral'}>{label}</Badge>
      {registration?.spec?.paused && <Badge severity="warning">Paused</Badge>}
    </div>
  )
}

export function SveltosClusterMode({ registration }: Pick<SveltosClusterRow, 'registration'>) {
  if (!registration) return <>Unknown</>
  if (!registration.spec?.pullMode) return <>Push</>
  const time = registration.status?.agentLastReportTime
  return (
    <>
      Pull
      <div className="text-xs text-theme-text-secondary">
        {time ? <>Agent reported <TimeValue timestamp={time} /></> : 'Agent report unknown'}
      </div>
    </>
  )
}

export function SveltosClusterTable({ rows, coverageStatus, deliveryIncomplete, loading, filter, renderCluster, onOpenCluster, rowKey = row => sveltosTargetKey(row.ref), searchInputRef, onClearNamespaces }: {
  rows: readonly SveltosClusterRow[]
  coverageStatus: ResourceCoverage['status']
  deliveryIncomplete?: boolean
  loading?: boolean
  filter?: {
    query: string
    state?: string
    onChange: (query: string, state?: string) => void
  }
  renderCluster: (row: SveltosClusterRow) => ReactNode
  onOpenCluster?: (row: SveltosClusterRow) => void
  /** Rows from several management clusters can share a registration identity; the caller then keys them. */
  rowKey?: (row: SveltosClusterRow) => string
  searchInputRef?: Ref<HTMLInputElement>
  onClearNamespaces?: () => void
}) {
  const [localQuery, setLocalQuery] = useState('')
  const [localState, setLocalState] = useState<(typeof filters)[number]['state']>()
  const query = filter?.query ?? localQuery
  const activeFilter = filters.find(item => item.state === (filter ? filter.state : localState))
  const state = activeFilter?.state
  const setFilter = (query: string, state?: typeof localState) => {
    if (filter) filter.onChange(query, state)
    else {
      setLocalQuery(query)
      setLocalState(state)
    }
  }
  const needle = query.trim().toLowerCase()
  const searched = rows.filter(({ ref, registration }) => {
    if (!needle) return true
    const name = `${ref.namespace}/${ref.name}${ref.kind === 'Cluster' ? ' CAPI' : ''}`
    return name.toLowerCase().includes(needle) || Object.entries(registration?.metadata.labels ?? {})
      .some(([key, value]) => `${key}=${value}`.toLowerCase().includes(needle))
  })
  const visible = activeFilter ? searched.filter(activeFilter.matches) : searched
  const filterItems = filters.map(filter => ({ ...filter, count: searched.filter(filter.matches).length }))
    .filter(filter => filter.count || filter.state === state)
  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col">
      <div className={clsx('flex shrink-0 flex-wrap items-center gap-2 border-b border-theme-border bg-theme-surface', TABLE_DENSITY.toolbarClass)}>
        <input
          ref={searchInputRef} type="search" aria-label="Filter managed clusters" placeholder="Filter managed clusters…"
          value={query} onChange={event => setFilter(event.target.value, state)}
          className="w-56 rounded border border-theme-border bg-theme-base px-2 py-1 text-sm text-theme-text-primary placeholder:text-theme-text-tertiary"
        />
        <SveltosStateFilter label="Filter by cluster state" items={filterItems} selected={state} onSelect={state => setFilter(query, state)} />
        {(query || state) && <button type="button" onClick={() => setFilter('')} className="text-xs text-accent-text hover:underline">Clear filters</button>}
        {onClearNamespaces && <button type="button" onClick={onClearNamespaces} className="text-xs text-accent-text hover:underline">Clear namespace filter</button>}
      </div>
      {!loading && (coverageStatus !== 'complete' || deliveryIncomplete) && (
        <div role="status" className="border-b border-theme-border px-4 py-2 text-xs text-theme-text-secondary">
          {coverageStatus !== 'complete' && <p>Cluster inventory may be incomplete. Radar couldn't read all Sveltos cluster registrations or profiles.</p>}
          {deliveryIncomplete && <p>Delivery may be incomplete. Radar couldn't read all ClusterSummaries.</p>}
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
                const { ref, registration } = row
                const { reason } = sveltosClusterConnection(registration)
                return (
                  <tr key={rowKey(row)} className={clsx('bg-theme-base hover:bg-theme-hover', onOpenCluster && 'cursor-pointer')}
                    onClick={onOpenCluster && (event => {
                      if (event.target instanceof Element && !event.target.closest('a, button')) onOpenCluster(row)
                    })}>
                    <td className={clsx(cellClass, 'whitespace-nowrap font-medium text-theme-text-primary')}>
                      {renderCluster(row)}
                      {ref.kind === 'Cluster' && <div className="text-xs text-theme-text-secondary">Cluster API</div>}
                    </td>
                    <td className={cellClass}>
                      <SveltosClusterConnectionBadges registration={registration} />
                      {reason && <p title={reason} className="mt-1 line-clamp-2 max-w-xs break-words text-xs text-theme-text-secondary">{reason}</p>}
                    </td>
                    <td className={clsx(cellClass, 'whitespace-nowrap')}>{registration?.status?.version || 'Unknown'}</td>
                    <td className={cellClass}><SveltosClusterMode registration={registration} /></td>
                    <td className={cellClass}>{row.profilesIncomplete && !row.profileCount ? 'Unknown' : boundedCountLabel(row.profileCount, row.profilesIncomplete)}</td>
                    <td className={clsx(cellClass, 'min-w-44')}>{row.deliveryLabel}</td>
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
