import { useMemo, type ReactNode } from 'react'
import { clsx } from 'clsx'
import { useCapacityOverview, useResources, useTopNodeMetrics, type DashboardResponse, type TopNodeMetrics } from '../../api/client'
import { parseQuantity } from '@skyhook-io/k8s-ui/utils/format'
import { coverageIsLowerBound, humanizeCode } from '../../components/capacity/shared'
import type { ExtendedMainView } from '../../types'
import { SplitBar, TONE_TEXT, type CardTone } from './LabCard'

// Labels that name a node's pool, most specific first.
const POOL_LABELS = [
  'karpenter.sh/nodepool',
  'eks.amazonaws.com/nodegroup',
  'cloud.google.com/gke-nodepool',
  'kubernetes.azure.com/agentpool',
  'agentpool',
  'node.kubernetes.io/pool',
]

type NodeState = 'ready' | 'pressure' | 'cordoned' | 'notready'

interface NodeTile {
  name: string
  state: NodeState
  cpu?: number
  memory?: number
  karpenter: boolean
}

interface Pool {
  name: string
  instanceTypes: string[]
  versions: string[]
  karpenter: boolean
  nodes: NodeTile[]
}

/* eslint-disable @typescript-eslint/no-explicit-any */
function nodeState(node: any): NodeState {
  const conditions: any[] = node?.status?.conditions ?? []
  const ready = conditions.find((c) => c.type === 'Ready')?.status === 'True'
  if (!ready) return 'notready'
  if (node?.spec?.unschedulable) return 'cordoned'
  if (conditions.some((c) => c.type !== 'Ready' && c.status === 'True')) return 'pressure'
  return 'ready'
}

function groupPools(nodes: any[], metrics: TopNodeMetrics[] | undefined): Pool[] {
  const byName = new Map((metrics ?? []).map((m) => [m.name, m]))
  const pools = new Map<string, Pool>()
  for (const node of nodes) {
    const labels: Record<string, string> = node?.metadata?.labels ?? {}
    const poolLabel = POOL_LABELS.find((label) => labels[label])
    const poolName = poolLabel ? labels[poolLabel] : labels['node-role.kubernetes.io/control-plane'] !== undefined ? 'control-plane' : 'unpooled'
    const pool = pools.get(poolName) ?? { name: poolName, instanceTypes: [], versions: [], karpenter: false, nodes: [] }
    const version = (node?.status?.nodeInfo?.kubeletVersion as string | undefined)?.match(/^v?(\d+\.\d+)/)?.[1]
    if (version && !pool.versions.includes(version)) pool.versions.push(version)
    const type = labels['node.kubernetes.io/instance-type']
    if (type && !pool.instanceTypes.includes(type)) pool.instanceTypes.push(type)
    const karpenter = !!labels['karpenter.sh/nodepool']
    pool.karpenter ||= karpenter
    const m = byName.get(node.metadata.name)
    pool.nodes.push({
      name: node.metadata.name,
      state: nodeState(node),
      cpu: m && m.cpuAllocatable ? m.cpu / m.cpuAllocatable : undefined,
      memory: m && m.memoryAllocatable ? m.memory / m.memoryAllocatable : undefined,
      karpenter,
    })
    pools.set(poolName, pool)
  }
  const rank: Record<NodeState, number> = { notready: 0, pressure: 1, cordoned: 2, ready: 3 }
  for (const pool of pools.values()) pool.nodes.sort((a, b) => rank[a.state] - rank[b.state] || a.name.localeCompare(b.name))
  return [...pools.values()].sort((a, b) => b.nodes.length - a.nodes.length || a.name.localeCompare(b.name))
}
/* eslint-enable @typescript-eslint/no-explicit-any */

const STATE_TILE: Record<NodeState, string> = {
  ready: 'border-emerald-500/60 bg-emerald-500/25',
  pressure: 'border-amber-500 bg-amber-500/40',
  cordoned: 'border-dashed border-theme-text-tertiary bg-transparent',
  notready: 'border-red-500 bg-red-500/40',
}

const STATE_LABEL: Record<NodeState, string> = { ready: 'Ready', pressure: 'Under pressure', cordoned: 'Cordoned', notready: 'Not ready' }

// A pool with more nodes than fit stops drawing them one by one.
const MAX_TILES = 24

function Tile({ node }: { node: NodeTile }) {
  return (
    <span
      title={`${node.name} · ${STATE_LABEL[node.state]}${node.cpu !== undefined ? ` · CPU ${Math.round(node.cpu * 100)}% in use · memory ${Math.round((node.memory ?? 0) * 100)}% in use` : ''}`}
      className={clsx('h-[18px] w-[14px] shrink-0 rounded-[3px] border', STATE_TILE[node.state])}
    />
  )
}

/** Requested share as the fill, in-use share as a tick: the same marks as the cluster meters. */
function MiniMeter({ request, usage }: { request?: number; usage?: number }) {
  if (request === undefined && usage === undefined) return <span className="text-[11px] text-theme-text-tertiary">—</span>
  return (
    <div className="flex items-center gap-2">
      <div className="relative h-1.5 min-w-0 flex-1 rounded-full bg-theme-elevated">
        {request !== undefined && <div className={clsx('absolute inset-y-0 left-0 rounded-full', request >= 90 ? 'bg-amber-500' : 'bg-sky-500/70')} style={{ width: `${Math.min(100, request)}%` }} />}
        {usage !== undefined && <div className="absolute -top-[3px] h-3 w-[2px] rounded bg-theme-text-primary" style={{ left: `${Math.min(100, usage)}%` }} />}
      </div>
      <span className="num w-8 shrink-0 text-right text-[11px] tabular-nums text-theme-text-secondary">{request !== undefined ? `${Math.round(request)}%` : ''}</span>
    </div>
  )
}

const POOL_GRID = 'grid grid-cols-[minmax(96px,150px)_minmax(0,1fr)_minmax(72px,120px)_minmax(72px,120px)] items-center gap-x-4'

function PoolRow({ pool, requested, newestVersion }: { pool: Pool; requested?: { cpu?: number; memory?: number }; newestVersion?: string }) {
  const counts = pool.nodes.reduce<Record<NodeState, number>>((acc, n) => ({ ...acc, [n.state]: acc[n.state] + 1 }), { ready: 0, pressure: 0, cordoned: 0, notready: 0 })
  const bad = counts.notready + counts.pressure
  const mean = (values: (number | undefined)[]) => {
    const known = values.filter((v): v is number => v !== undefined)
    return known.length ? (known.reduce((a, b) => a + b, 0) / known.length) * 100 : undefined
  }
  const behind = newestVersion && pool.versions.some((v) => v !== newestVersion)
  return (
    <div className={clsx(POOL_GRID, 'py-2')}>
      <div className="min-w-0">
        <div className="truncate text-[13px] font-medium text-theme-text-primary">{pool.name}</div>
        <div className="truncate text-[11px] text-theme-text-tertiary">
          {pool.instanceTypes.slice(0, 2).join(', ')}
          {pool.instanceTypes.length > 2 && ` +${pool.instanceTypes.length - 2}`}
          {pool.versions.length > 0 && <> · <span className={behind ? 'text-amber-600 dark:text-amber-400' : undefined}>v{pool.versions.join(', v')}</span></>}
          {pool.karpenter && ' · Karpenter'}
        </div>
      </div>
      {pool.nodes.length <= MAX_TILES ? (
        <div className="flex flex-wrap items-center gap-1">
          {pool.nodes.map((node) => <Tile key={node.name} node={node} />)}
          {bad > 0 && <span className={clsx('ml-1 text-xs', TONE_TEXT[counts.notready ? 'crit' : 'warn'])}>{bad} not healthy</span>}
        </div>
      ) : (
        <div className="flex items-center gap-2">
          <SplitBar className="max-w-[160px]" parts={[{ value: counts.ready, tone: 'ok' }, { value: counts.cordoned, tone: 'quiet' }, { value: counts.pressure, tone: 'warn' }, { value: counts.notready, tone: 'crit' }]} />
          <span className="num text-xs tabular-nums text-theme-text-secondary">{pool.nodes.length}</span>
          {bad > 0 && <span className={clsx('text-xs', TONE_TEXT[counts.notready ? 'crit' : 'warn'])}>{bad} not healthy</span>}
        </div>
      )}
      <MiniMeter request={requested?.cpu} usage={mean(pool.nodes.map((n) => n.cpu))} />
      <MiniMeter request={requested?.memory} usage={mean(pool.nodes.map((n) => n.memory))} />
    </div>
  )
}

function Meter({ label, request, usage, note, verb = 'requested' }: { label: string; request?: number; usage?: number; note?: string; verb?: string }) {
  const req = request ?? 0
  return (
    <div>
      <div className="flex items-baseline justify-between text-xs">
        <span className="text-theme-text-secondary">{label}</span>
        <span className="num tabular-nums text-theme-text-primary">
          {request !== undefined ? `${Math.round(req)}% ${verb}` : '—'}
          {usage !== undefined && <span className="text-theme-text-tertiary"> · <span className="font-semibold text-theme-text-primary">|</span> {Math.round(usage)}% in use</span>}
        </span>
      </div>
      <div className="relative mt-1 h-2 rounded-full bg-theme-elevated">
        <div className={clsx('absolute inset-y-0 left-0 rounded-full', req >= 90 ? 'bg-amber-500' : 'bg-sky-500/70')} style={{ width: `${Math.min(100, req)}%` }} />
        {usage !== undefined && <div className="absolute -top-0.5 h-3 w-[2px] rounded bg-theme-text-primary" style={{ left: `${Math.min(100, usage)}%` }} />}
      </div>
      {note && <div className="mt-0.5 text-[11px] text-theme-text-tertiary">{note}</div>}
    </div>
  )
}

function Panel({ title, figure, sub, status, statusTone, border, children, onTitle }: {
  title: string
  /** Red only when something in the panel is broken now; otherwise the plain border. */
  border?: 'crit'
  figure: ReactNode
  sub: ReactNode
  status?: ReactNode
  statusTone?: CardTone
  children: ReactNode
  onTitle?: () => void
}) {
  return (
    <section className={clsx('min-w-0 rounded-xl border bg-theme-surface p-5 shadow-theme-sm', border === 'crit' ? 'border-red-500/45' : 'border-theme-border')}>
      <div className="mb-3 flex items-baseline gap-3">
        <button type="button" onClick={onTitle} className="text-sm font-semibold text-theme-text-primary hover:underline">{title}</button>
        <span className="num text-2xl font-semibold leading-none tabular-nums text-theme-text-primary">{figure}</span>
        <span className="text-xs text-theme-text-tertiary">{sub}</span>
        {status && <span className={clsx('ml-auto text-xs font-medium', TONE_TEXT[statusTone ?? 'warn'])}>{status}</span>}
      </div>
      {children}
    </section>
  )
}

interface WorkloadRow {
  label: string
  kind: string
  ok: number
  warn: number
  bad: number
  total: number
  note?: string
  noteTone?: CardTone
  quiet?: number
}

export function LabHomeTop({ data, namespaces, freshness, onNavigateToKind, onNavigateToView, onNavigateToUpgradeImpact, fold, capacityEnabled }: {
  onNavigateToUpgradeImpact?: () => void
  data: DashboardResponse
  /** Capacity and Storage live in this section instead of their own cards. */
  fold?: boolean
  capacityEnabled?: boolean
  namespaces: string[]
  freshness: ReactNode
  onNavigateToKind: (kind: string, group?: string, filters?: Record<string, string[]>) => void
  onNavigateToView: (view: ExtendedMainView, params?: Record<string, string>) => void
}) {
  const { data: nodes } = useResources<unknown>('nodes')
  const { data: nodeMetrics } = useTopNodeMetrics({ enabled: data.metricsServerAvailable })
  const { data: capacity } = useCapacityOverview({ enabled: !!capacityEnabled })
  const reservedByPool = useMemo(() => {
    const out = new Map<string, { cpu?: number; memory?: number }>()
    for (const g of capacity?.groups ?? []) {
      const share = (resource: string) => {
        const alloc = parseQuantity(g.allocatable?.resources[resource]) ?? 0
        const req = parseQuantity(g.scheduledRequests?.resources[resource]) ?? 0
        return alloc ? Math.round((req / alloc) * 100) : undefined
      }
      out.set(g.name, { cpu: share('cpu'), memory: share('memory') })
    }
    return out
  }, [capacity])
  const waiting = capacity?.summary.pendingPodCount ?? 0
  const waitingFloor = capacity && coverageIsLowerBound(capacity.coverage.pods) ? '≥' : ''
  const capacityAction = (capacity?.summary.actions ?? []).find((a) => a.highestSeverity === 'critical' || a.highestSeverity === 'warning')
  const pools = useMemo(() => groupPools((nodes as unknown[] | undefined) ?? [], nodeMetrics), [nodes, nodeMetrics])
  const c = withZeros(data.resourceCounts)
  const m = data.metrics
  const skew = data.nodeVersionSkew
  const podsAllocatable = useMemo(
    // eslint-disable-next-line @typescript-eslint/no-explicit-any
    () => ((nodes as any[] | undefined) ?? []).reduce((sum, n) => sum + (parseInt(n?.status?.allocatable?.pods ?? '0', 10) || 0), 0),
    [nodes],
  )
  const podsPercent = podsAllocatable ? (c.pods.running / podsAllocatable) * 100 : undefined

  const scaledToZero = Math.max(0, c.deployments.total - c.deployments.available - c.deployments.unavailable)
  const h = data.health
  const rows: WorkloadRow[] = [
    { label: 'Deployments', kind: 'deployments', ok: c.deployments.available, warn: 0, bad: c.deployments.unavailable, quiet: scaledToZero, total: c.deployments.total, note: [c.deployments.unavailable && `${c.deployments.unavailable} unavailable`, scaledToZero && `${scaledToZero} scaled to 0`].filter(Boolean).join(' · ') || undefined, noteTone: c.deployments.unavailable ? 'crit' : 'quiet' },
    { label: 'StatefulSets', kind: 'statefulsets', ok: c.statefulSets.ready, warn: 0, bad: c.statefulSets.unready, total: c.statefulSets.total, note: c.statefulSets.unready ? `${c.statefulSets.unready} not ready` : undefined, noteTone: 'crit' },
    { label: 'DaemonSets', kind: 'daemonsets', ok: c.daemonSets.ready, warn: c.daemonSets.unready, bad: 0, total: c.daemonSets.total, note: c.daemonSets.unready ? `${c.daemonSets.unready} not fully scheduled` : undefined, noteTone: 'warn' },
    { label: 'Jobs', kind: 'jobs', ok: c.jobs.total - c.jobs.active, warn: 0, bad: 0, quiet: c.jobs.active, total: c.jobs.total, note: [c.jobs.active && `${c.jobs.active} running`, c.jobs.failed && `${c.jobs.failed} failed pod runs`].filter(Boolean).join(' · ') || undefined, noteTone: c.jobs.failed ? 'warn' : 'quiet' },
    { label: 'CronJobs', kind: 'cronjobs', ok: c.cronJobs.total - (c.cronJobs.suspended ?? 0), warn: 0, bad: 0, quiet: c.cronJobs.suspended ?? 0, total: c.cronJobs.total, note: c.cronJobs.suspended ? `${c.cronJobs.suspended} suspended` : undefined, noteTone: 'quiet' },
    { label: 'Pods', kind: 'pods', ok: h.healthy, warn: h.warning, bad: h.error, total: h.healthy + h.warning + h.error, note: [h.warning && `${h.warning} not ready`, h.error && `${h.error} failing`].filter(Boolean).join(' · ') || undefined, noteTone: h.error ? 'crit' : 'warn' },
    ...(fold ? [{ label: 'Volume claims', kind: 'persistentvolumeclaims', ok: c.pvcs.bound, warn: c.pvcs.pending, bad: c.pvcs.unbound, total: c.pvcs.total, note: [c.pvcs.pending && `${c.pvcs.pending} pending`, c.pvcs.unbound && `${c.pvcs.unbound} lost`].filter(Boolean).join(' · ') || undefined, noteTone: c.pvcs.unbound ? 'crit' : 'warn' } as WorkloadRow] : []),
  ].filter((row) => row.total > 0) as WorkloadRow[]
  const workloadTotal = c.deployments.total + c.statefulSets.total + c.daemonSets.total + c.cronJobs.total
  const failing = c.deployments.unavailable + c.statefulSets.unready

  const presentStates = [...new Set(pools.flatMap((p) => p.nodes.map((n) => n.state)))]
  const notHealthy = c.nodes.notReady + (pools.flatMap((p) => p.nodes).filter((n) => n.state === 'pressure').length)
  const skewNote = skew && skew.minVersion !== skew.maxVersion
    ? `Node versions differ (${skew.minVersion}–${skew.maxVersion})`
    : undefined

  return (
    <div className="space-y-2">
      <div className="flex items-center gap-3 text-xs text-theme-text-tertiary">
        <span className="font-medium text-theme-text-secondary">{data.cluster.name}</span>
        <span>{[data.cluster.platform, data.cluster.version].filter(Boolean).join(' · ')}</span>
        {data.health.warningEvents > 0 && (
          <button type="button" onClick={() => onNavigateToView('timeline', { view: 'list', filter: 'warnings', time: 'all' })} className="text-amber-600 hover:underline dark:text-amber-400">
            {data.health.warningEvents} warning events
          </button>
        )}
        <span className="ml-auto">{freshness}</span>
      </div>
      <div className="@container"><div className="grid grid-cols-1 gap-6 @[900px]:grid-cols-[minmax(0,3fr)_minmax(0,2fr)]">
        <Panel
          title="Nodes"
          figure={c.nodes.ready}
          sub={`of ${c.nodes.total} ready`}
          status={notHealthy ? `${notHealthy} not healthy` : skewNote && onNavigateToUpgradeImpact ? <button type="button" onClick={onNavigateToUpgradeImpact} className="hover:underline" title="Open Upgrade impact">{skewNote} →</button> : skewNote}
          statusTone={notHealthy ? 'crit' : 'warn'}
          border={notHealthy ? 'crit' : undefined}
          onTitle={() => onNavigateToKind('nodes')}
        >
          <div className="grid grid-cols-1 gap-x-8 gap-y-3 @[1120px]:grid-cols-[minmax(0,1fr)_240px]">
            <div className="divide-y divide-theme-border/50">
              <div className={clsx(POOL_GRID, 'pb-1 text-[11px] text-theme-text-tertiary')}>
                <span>Pool</span>
                <span>Nodes</span>
                <span>CPU requested</span>
                <span>Memory requested</span>
              </div>
              {pools.length ? pools.slice(0, 6).map((pool) => <PoolRow key={pool.name} pool={pool} requested={reservedByPool.get(pool.name)} newestVersion={skew && skew.minVersion !== skew.maxVersion ? skew.maxVersion.replace(/^v/, '') : undefined} />) : <div className="py-6 text-xs text-theme-text-tertiary">Reading nodes…</div>}
              {pools.length > 6 && <div className="pt-1.5 text-xs text-theme-text-tertiary">+{pools.length - 6} more pools</div>}
              {fold && (waiting > 0 || capacityAction) && (
                <button type="button" onClick={() => onNavigateToView('capacity')} className="flex w-full items-center gap-2 pt-2 text-left text-xs hover:underline">
                  <span className="h-1.5 w-1.5 shrink-0 rounded-full bg-amber-500" />
                  <span className="text-amber-600 dark:text-amber-400">
                    {waiting > 0 ? `${waitingFloor}${waiting} ${waiting === 1 ? 'pod' : 'pods'} waiting for room on a node` : humanizeCode(capacityAction!.code)}
                  </span>
                  <span className="ml-auto text-theme-text-tertiary">Capacity →</span>
                </button>
              )}
            </div>
            <div className="space-y-3">
              <Meter label="CPU" request={m?.cpu?.requestPercent} usage={m?.usageAvailable ? m?.cpu?.usagePercent : undefined} />
              <Meter label="Memory" request={m?.memory?.requestPercent} usage={m?.usageAvailable ? m?.memory?.usagePercent : undefined} />
              <Meter label="Pod slots" request={namespaces.length ? undefined : podsPercent} verb="used" note={podsAllocatable ? (namespaces.length ? `${podsAllocatable} slots; pods outside the selected namespaces aren’t counted here` : `${c.pods.running} running pods, ${podsAllocatable} slots`) : undefined} />
              <div className="flex flex-wrap gap-x-3 gap-y-1 pt-1 text-[11px] text-theme-text-tertiary">
                <span className="inline-flex items-center gap-1"><span className="h-2.5 w-3 rounded-sm bg-sky-500/70" />requested</span>
                <span className="inline-flex items-center gap-1"><span className="h-3 w-[2px] rounded bg-theme-text-primary" />in use</span>
                {presentStates.filter((st) => st !== 'ready').map((st) => <Legend key={st} className={STATE_TILE[st]} label={STATE_LABEL[st]} />)}
                {!data.metricsServerAvailable && <span>No in-use data (metrics-server absent)</span>}
              </div>
            </div>
          </div>
        </Panel>
        <Panel
          title="Workloads"
          figure={workloadTotal}
          sub={`· ${c.pods.total} pods`}
          status={failing ? `${failing} unavailable` : undefined}
          statusTone="crit"
          onTitle={() => onNavigateToView('resources')}
        >
          <div className="space-y-1">
            {rows.map((row) => (
              <button
                key={row.kind}
                type="button"
                onClick={() => onNavigateToKind(row.kind)}
                className="grid w-full grid-cols-[96px_minmax(64px,1fr)_56px_minmax(0,116px)] items-center gap-3 rounded-md px-1.5 py-1.5 text-left hover:bg-theme-hover"
              >
                <span className="text-[13px] text-theme-text-secondary">{row.label}</span>
                <SplitBar parts={[{ value: row.ok, tone: 'ok' }, { value: row.quiet ?? 0, tone: 'quiet' }, { value: row.warn, tone: 'warn' }, { value: row.bad, tone: 'crit' }]} />
                <span className="num text-right text-[13px] tabular-nums text-theme-text-primary">{row.bad + row.warn > 0 ? <>{row.ok}<span className="text-theme-text-tertiary">/{row.total}</span></> : row.total}</span>
                <span className={clsx('truncate text-xs', TONE_TEXT[row.noteTone ?? 'quiet'])}>{row.note}</span>
              </button>
            ))}
          </div>
        </Panel>
      </div></div>
    </div>
  )
}

function Legend({ className, label }: { className: string; label: string }) {
  return (
    <span className="inline-flex items-center gap-1">
      <span className={clsx('h-2.5 w-2 rounded-[2px] border', className)} />
      {label}
    </span>
  )
}

// The server leaves zero counts out of its answers; fill them back in.
export function withZeros(counts: DashboardResponse['resourceCounts']): DashboardResponse['resourceCounts'] {
  const zero = <T extends object>(o: T | undefined, keys: (keyof T)[]): T => ({ ...Object.fromEntries(keys.map((k) => [k, 0])), ...o }) as T
  return {
    ...counts,
    pods: zero(counts.pods, ['total', 'running', 'pending', 'failed', 'succeeded']),
    deployments: zero(counts.deployments, ['total', 'available', 'unavailable']),
    statefulSets: zero(counts.statefulSets, ['total', 'ready', 'unready']),
    daemonSets: zero(counts.daemonSets, ['total', 'ready', 'unready']),
    jobs: zero(counts.jobs, ['total', 'active', 'succeeded', 'failed']),
    cronJobs: zero(counts.cronJobs, ['total', 'active', 'suspended']),
    nodes: zero(counts.nodes, ['total', 'ready', 'notReady', 'cordoned']),
    pvcs: zero(counts.pvcs, ['total', 'bound', 'pending', 'unbound']),
  }
}
