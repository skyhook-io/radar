import { useState, type ReactNode, type Ref } from 'react'
import { clsx } from 'clsx'
import { Badge } from '../ui/Badge'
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
  { state: 'disconnected', label: 'disconnected', tone: 'unhealthy', matches: (row: SveltosClusterRow) => sveltosClusterConnection(row.registration).disconnected },
  { state: 'delivery', label: 'with delivery problems', tone: 'degraded', matches: (row: SveltosClusterRow) => row.hasDeliveryProblem },
  { state: 'ready', label: 'ready', tone: 'healthy', matches: (row: SveltosClusterRow) => sveltosClusterConnection(row.registration).ready },
  { state: 'unknown', label: 'readiness unknown', tone: 'unknown', matches: (row: SveltosClusterRow) => {
    const { readiness, disconnected } = sveltosClusterConnection(row.registration)
    return readiness == null && !disconnected
  } },
  { state: 'paused', label: 'paused', tone: 'neutral', matches: (row: SveltosClusterRow) => row.registration?.spec?.paused === true },
] as const satisfies readonly { state: string; label: string; tone: StatusTone; matches: (row: SveltosClusterRow) => boolean }[]

const columns = ['Cluster', 'Connection', 'Kubernetes version', 'Mode', 'Profiles', 'Delivery', 'Paused']
const cellClass = clsx(TABLE_DENSITY.cellClass, 'border-b border-theme-border align-top')

export function SveltosClusterConnectionBadges({ registration }: Pick<SveltosClusterRow, 'registration'>) {
  const status = registration?.status
  const { disconnected, readiness } = sveltosClusterConnection(registration)
  return (
    <div className="flex flex-wrap gap-1">
      <Badge severity={readiness === false ? 'error' : readiness && !disconnected ? 'success' : 'neutral'}>
        {readiness == null ? 'Readiness unknown' : readiness ? 'Ready' : 'Not ready'}
      </Badge>
      <Badge severity={status?.connectionStatus === 'Down' ? 'error' : status?.connectionStatus === 'Healthy' && !disconnected ? 'success' : 'neutral'}>
        {status?.connectionStatus || 'Connection unknown'}
      </Badge>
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

export function SveltosClusterTable({ rows, coverageStatus, renderCluster, onOpenCluster, searchInputRef, onClearNamespaces }: {
  rows: readonly SveltosClusterRow[]
  coverageStatus: ResourceCoverage['status']
  renderCluster: (row: SveltosClusterRow) => ReactNode
  onOpenCluster?: (row: SveltosClusterRow) => void
  searchInputRef?: Ref<HTMLInputElement>
  onClearNamespaces?: () => void
}) {
  const [query, setQuery] = useState('')
  const [state, setState] = useState<(typeof filters)[number]['state']>()
  const needle = query.trim().toLowerCase()
  const searched = rows.filter(({ ref }) => `${ref.namespace}/${ref.name}${ref.kind === 'Cluster' ? ' CAPI' : ''}`.toLowerCase().includes(needle))
  const activeFilter = filters.find(filter => filter.state === state)
  const visible = activeFilter ? searched.filter(activeFilter.matches) : searched
  const filterItems = filters.map(filter => ({ ...filter, count: searched.filter(filter.matches).length }))
    .filter(filter => filter.count || filter.state === state)
  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col">
      <div className={clsx('flex shrink-0 flex-wrap items-center gap-2 border-b border-theme-border bg-theme-surface', TABLE_DENSITY.toolbarClass)}>
        <input
          ref={searchInputRef} type="search" aria-label="Filter managed clusters" placeholder="Filter managed clusters…"
          value={query} onChange={event => setQuery(event.target.value)}
          className="w-56 rounded border border-theme-border bg-theme-base px-2 py-1 text-sm text-theme-text-primary placeholder:text-theme-text-tertiary"
        />
        <SveltosStateFilter label="Filter by cluster state" items={filterItems} selected={state} onSelect={setState} />
        {(query || state) && <button type="button" onClick={() => { setQuery(''); setState(undefined) }} className="text-xs text-accent-text hover:underline">Clear filters</button>}
        {onClearNamespaces && <button type="button" onClick={onClearNamespaces} className="text-xs text-accent-text hover:underline">Clear namespace filter</button>}
      </div>
      {coverageStatus !== 'complete' && (
        <p role="status" className="border-b border-theme-border px-4 py-2 text-xs text-theme-text-secondary">
          Cluster inventory may be incomplete. Radar couldn't verify every Sveltos cluster registration or profile.
        </p>
      )}
      {visible.length === 0 ? (
        <p className="p-5 text-sm text-theme-text-secondary">
          {rows.length > 0 ? 'No managed clusters match the current filters.'
            : coverageStatus === 'complete' ? 'No managed clusters found in the requested scope.' : 'No managed clusters could be verified.'}
        </p>
      ) : (
        <div className="min-h-0 flex-1 overflow-auto">
          <table className="w-full min-w-[850px] border-separate border-spacing-0 text-sm">
            <thead className="sticky top-0 z-10 bg-theme-base">
              <tr>{columns.map(column => <th key={column} scope="col" className={TH_CLASS}>{column}</th>)}</tr>
            </thead>
            <tbody>
              {visible.map(row => {
                const { ref, registration } = row
                const { reason } = sveltosClusterConnection(registration)
                return (
                  <tr key={sveltosTargetKey(ref)} className={clsx('bg-theme-base hover:bg-theme-hover', onOpenCluster && 'cursor-pointer')}
                    onClick={onOpenCluster && (event => {
                      if (event.target instanceof Element && !event.target.closest('a, button')) onOpenCluster(row)
                    })}>
                    <td className={clsx(cellClass, 'font-medium text-theme-text-primary')}>
                      {renderCluster(row)}
                      {ref.kind === 'Cluster' && <div className="text-xs text-theme-text-secondary">Cluster API</div>}
                    </td>
                    <td className={cellClass}>
                      <SveltosClusterConnectionBadges registration={registration} />
                      {reason && <p title={reason} className="mt-1 line-clamp-2 max-w-xs break-words text-xs text-theme-text-secondary">{reason}</p>}
                    </td>
                    <td className={cellClass}>{registration?.status?.version || 'Unknown'}</td>
                    <td className={cellClass}><SveltosClusterMode registration={registration} /></td>
                    <td className={cellClass}>{row.profilesIncomplete && !row.profileCount ? 'Unknown' : boundedCountLabel(row.profileCount, row.profilesIncomplete)}</td>
                    <td className={clsx(cellClass, 'min-w-44')}>{row.deliveryLabel}</td>
                    <td className={cellClass}>{registration?.spec?.paused ? <Badge severity="warning">Paused</Badge> : registration ? 'No' : 'Unknown'}</td>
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
