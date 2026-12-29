import { useState, type ReactNode } from 'react'
import { GitBranch } from 'lucide-react'
import { defineFilterSchema, useFilterState } from '../../filter-state'
import type { SveltosDeliveryRollup } from '../../types/sveltos'
import { naturalSort } from '../../utils/natural-sort'
import { HEALTH_BADGE_COLORS } from '../../utils/badge-colors'
import { formatRelativeAgeTime } from '../../utils/format'
import { controllerText } from './sveltos-source'
import { managedClusterPaused } from '../resources/resource-utils-sveltos'
import { getClusterVersion } from '../resources/resource-utils-capi'
import { Badge } from '../ui/Badge'
import { BoardTableSkeleton } from '../ui/BoardSkeleton'
import { toneTextClass, toneFillClass, type StatusTone } from '../ui/status-tone'
import { PageHeader } from '../ui/PageHeader'
import { SortableTh, type SortDir } from '../ui/SortableTh'
import { SummaryTile, type SummaryTone } from '../ui/SummaryTile'
import { TABLE_DENSITY } from '../ui/table-density'
import { TruncatedText } from '../ui/TruncatedText'
import { DeliveryBadge, deliveryDetails, GitOpsSearch, shortClusterName, TableCell, type FleetClusterStamp } from './GitOpsTableView'
import { nextWindowChange, sveltosLevel } from './sveltos-display'

const schema = defineFilterSchema({
  search: { param: 'clusterSearch', type: 'text' },
  filter: { param: 'clusterFilter', type: 'single', default: 'all' },
})

export function managedCluster(resource: any, rollup?: SveltosDeliveryRollup) {
  const { metadata, spec = {}, status = {} } = resource
  const capi = resource.kind === 'Cluster'
  const state = capi ? '' : rollup?.state ?? 'Not reported'
  const paused = managedClusterPaused(resource)
  const reportedVersion: string | undefined = capi ? getClusterVersion(resource) : status.version
  const version = reportedVersion === '-' ? '' : reportedVersion
  const worst = rollup?.worst ?? 'Unavailable'
  const counts = rollup?.counts ?? {}
  const level = sveltosLevel(worst)
  const problem = level === 'unhealthy' || level === 'degraded'
  const disconnected = state === 'Down' || state === 'Not ready'
  const unknown = state === 'Not reported'
  const incomplete = !rollup || !!rollup.partial
  const connection = disconnected ? 0 : unknown ? 1 : capi ? 3 : 2
  const byLevel = { unhealthy: 0, degraded: 1, unknown: 2, healthy: 3, neutral: 3 }
  const delivery = byLevel[level]
  let priority = delivery
  let stripe: StatusTone = worst ? level : sveltosLevel(state)
  if (disconnected) {
    priority = -1
    stripe = 'unhealthy'
  } else if (unknown && !problem) {
    priority = byLevel.unknown
    stripe = 'unknown'
  }
  const { name, namespace, labels, uid } = metadata
  const selectors = Object.entries(labels ?? {}).map(([key, value]) => key + '=' + value)
  const _cluster: FleetClusterStamp | undefined = resource._cluster
  const search = [name, namespace, version, _cluster?.name, ...selectors].join(' ').toLowerCase()

  let mode = 'Push'
  if (spec.pullMode) {
    const last = status.agentLastReportTime
    mode = last ? 'Pull · agent reported ' + formatRelativeAgeTime(last) : 'Pull · agent never reported'
  }

  return {
    name: String(name),
    namespace,
    uid,
    _cluster,
    version: version || '—',
    state,
    capi,
    paused,
    resumes: paused ? nextWindowChange(resource) : undefined,
    disconnected,
    unknown,
    connection,
    delivery,
    priority,
    search,
    problem,
    incomplete,
    stripe,
    hasProfiles: Object.keys(counts).length > 0,
    badge: deliveryDetails(counts, worst, counts[worst] ? worst : undefined, incomplete),
    reason: rollup?.reason && controllerText(rollup.reason),
    mode,
    failure: status.failureMessage && controllerText(status.failureMessage),
  }
}

export type ManagedCluster = ReturnType<typeof managedCluster>
const columns = { name: 'Cluster', connection: 'Connection', delivery: 'Delivery', version: 'Kubernetes' }
const widths = { name: 'w-[21%]', connection: 'w-[33%]', delivery: 'w-[31%]', version: 'w-[15%]' }
type Key = keyof typeof columns

export function SveltosClusterTable({ rows, viewSlot, freshnessSlot, partial, loading, error, scoped, userAccess, open, link }: {
  rows: ManagedCluster[]
  viewSlot: ReactNode
  freshnessSlot?: ReactNode
  partial?: boolean
  loading?: boolean
  error?: Error | null
  scoped: boolean
  userAccess?: boolean
  open: (row: ManagedCluster) => void
  link: (row: ManagedCluster) => ReactNode
}) {
  const { values, setString, clearAll, clear } = useFilterState(schema)
  const [sort, setSort] = useState<{ key: Key; dir: SortDir } | null>(null)
  const onSort = (key: Key) => {
    if (sort?.key !== key) setSort({ key, dir: 'asc' })
    else if (sort.dir === 'asc') setSort({ key, dir: 'desc' })
    else setSort(null)
  }
  const tiles: ['all' | 'disconnected' | 'problem' | 'paused' | 'unknown', string, SummaryTone, number][] = [
    ['all', 'Clusters', 'neutral', rows.length],
    ['disconnected', 'Not connected', 'error', rows.filter(r => r.disconnected).length],
    ['problem', 'With delivery problems', 'warning', rows.filter(r => r.problem).length],
    ['paused', 'Paused', 'info', rows.filter(r => r.paused).length],
    ['unknown', 'Not reported', 'neutral', rows.filter(r => r.unknown).length],
  ]
  const incomplete = rows.some(r => r.incomplete)
  const selected = tiles.find(([key]) => key === values.filter)?.[0] ?? 'all'
  const search = values.search.trim().toLowerCase()
  const matches = rows.filter(row => (selected === 'all' || row[selected]) && row.search.includes(search))
  const named = naturalSort(naturalSort(matches, row => row.namespace), row => row.name, sort?.key === 'name' ? sort.dir : 'asc')
  const visible = sort?.key === 'name' ? named : naturalSort(named, row => row[sort?.key ?? 'priority'], sort?.dir)
  let emptyTitle = 'No managed clusters'
  if (userAccess) emptyTitle = 'No managed clusters in your namespaces'
  if (partial) emptyTitle = 'No managed clusters found in readable namespaces'
  if (rows.length) emptyTitle = 'No matching clusters'

  return <div className="flex h-full min-w-0 flex-1 flex-col overflow-hidden bg-theme-base">
    <div className="shrink-0 border-b border-theme-border px-4 py-4">
      <PageHeader page="gitops" icon={GitBranch} title="GitOps" description="Clusters that Sveltos manages."
        actions={<>{freshnessSlot}{tiles.map(([key, label, tone, count]) => {
          const active = key === selected
          if ((key === 'unknown' || key === 'paused') && !count && !active) return null
          const lowerBound = partial || (key === 'problem' && incomplete)
          const choose = () => {
            if (key === 'all') clearAll()
            else if (active) clear('filter')
            else setString('filter', key)
          }
          return <SummaryTile key={key} label={label} tone={tone} active={active} loading={loading}
            value={error ? '—' : lowerBound ? '≥' + count : count}
            onClick={choose} />
        })}</>} />
    </div>
    {viewSlot}
    <div className={'flex flex-wrap items-center gap-2 border-b border-theme-border bg-theme-surface/70 ' + TABLE_DENSITY.toolbarClass}>
      <GitOpsSearch search={values.search} searchHotkey placeholder="Search clusters, namespaces, versions, labels…"
        onChange={value => setString('search', value)} />
      {visible.length < rows.length && <span className="text-xs text-theme-text-secondary">Showing {visible.length} of {rows.length}</span>}
    </div>
    {(partial || incomplete) && <p role="status" className="px-4 py-2 text-xs text-warning-text">
      {partial
        ? 'Radar couldn’t read all clusters. Counts are lower bounds.'
        : 'Radar couldn’t read all profiles or delivery results. More clusters may have delivery problems.'}
    </p>}
    <div className="min-h-0 flex-1 overflow-auto">
      {loading ? <BoardTableSkeleton /> : error ? <p role="alert" className={`p-4 text-sm ${toneTextClass('unhealthy')}`}>Failed to load GitOps clusters: {error.message}</p>
        : !visible.length ? <div className="p-10 text-center text-sm text-theme-text-secondary">
          <p>{emptyTitle}</p>
          {rows.length
            ? <button type="button" className="btn-secondary mt-3 px-3 py-1.5 text-sm" onClick={clearAll}>Clear filters</button>
            : <p>Register a SveltosCluster or target a Cluster API cluster with a profile.</p>}
          {scoped && <p>The namespace selection filters clusters.</p>}
        </div> :
        <table className="w-full min-w-[760px] table-fixed border-separate border-spacing-0 text-sm">
          <thead><tr>{(Object.keys(columns) as Key[]).map(key => <SortableTh key={key} label={columns[key]} sortKey={key}
            activeKey={sort?.key ?? null} direction={sort?.dir ?? 'asc'} onSort={onSort} className={widths[key]} />)}</tr></thead>
          <tbody>{visible.map(row => {
            const { capi, state, namespace } = row
            return <tr key={`${row._cluster?.id ?? ''}/${row.uid}`} className="cursor-pointer bg-theme-base hover:bg-theme-hover" onClick={() => open(row)}>
              <TableCell>
                <div className="flex min-w-0 items-center gap-2">
                  <span className={`h-8 w-1 shrink-0 rounded-full ${toneFillClass(row.stripe)}`} />
                  <div className="min-w-0">
                    {link(row)}
                    <div className="truncate text-xs text-theme-text-tertiary">
                      {namespace}{capi && ' · Cluster API'}
                      {row._cluster && <span title={row._cluster.name}>{' · on '}{shortClusterName(row._cluster.name)}</span>}
                    </div>
                  </div>
                </div>
              </TableCell>
              <TableCell>
                <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
                  {capi
                    ? <span title="Sveltos doesn’t report a connection for Cluster API clusters.">—</span>
                    : <Badge colorClass={HEALTH_BADGE_COLORS[sveltosLevel(state)]}>{state}</Badge>}
                  {row.paused && <Badge severity="info">Paused</Badge>}
                  {row.resumes && <span className="text-xs text-theme-text-tertiary">Updates resume {row.resumes}</span>}
                  {!capi && <span className="text-xs text-theme-text-tertiary">{row.mode}</span>}
                </div>
                {row.failure && !capi && <TruncatedText className="text-xs text-warning-text" text={row.failure} />}
              </TableCell>
              <TableCell>
                {row.badge.text ? <DeliveryBadge {...row.badge} /> : <span className="text-xs text-theme-text-tertiary">No profiles</span>}
                {row.reason && <TruncatedText className="text-xs text-warning-text" text={row.reason} />}
              </TableCell>
              <TableCell>{row.version}</TableCell>
            </tr>
          })}</tbody>
        </table>}
    </div>
  </div>
}
