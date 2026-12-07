import { Fragment, useMemo, type ReactNode } from 'react'
import { clsx } from 'clsx'
import { useCapacityOverview, type DashboardNodePool, type DashboardResponse } from '../../api/client'
import { parseQuantity } from '@skyhook-io/k8s-ui/utils/format'
import { coverageIsLowerBound, humanizeCode } from '../../components/capacity/shared'
import type { ExtendedMainView } from '../../types'
import { formatCompactCount, formatCount, SplitBar, TONE_TEXT, type CardTone } from './LabCard'
import { useWorkspaceNavigate } from '../../components/workspace/useWorkspaceNavigate'
import { Server } from 'lucide-react'
import { MiddleEllipsis } from '@skyhook-io/k8s-ui'
import { Tooltip } from '../../components/ui/Tooltip'
import { HomeAgentBlock } from '../../components/home/HomeAgentBlock'
import { clusterIdentity, getPlatformInfo, KubernetesVersionLine, NamespaceCountLine } from '../../components/home/ClusterHealthCard'
import { useCapabilitiesContext } from '../../contexts/CapabilitiesContext'
import { mcpEndpointUrl } from '../../api/config'

type NodeState = 'ready' | 'pressure' | 'cordoned' | 'removing' | 'notready'
type PoolNode = NonNullable<DashboardNodePool['nodes']>[number]

function tileState(node: PoolNode): NodeState {
  if (node.bucket === 'notReady') return 'notready'
  if (node.bucket === 'removing') return 'removing'
  if (node.bucket === 'cordoned') return 'cordoned'
  return node.pressure ? 'pressure' : 'ready'
}

const STATE_TILE: Record<NodeState, string> = {
  ready: 'border-emerald-500/60 bg-emerald-500/25',
  pressure: 'border-amber-500 bg-amber-500/40',
  cordoned: 'border-dashed border-theme-text-tertiary bg-transparent',
  removing: 'border-dashed border-amber-500 bg-amber-500/15',
  notready: 'border-red-500 bg-red-500/40',
}

const STATE_LABEL: Record<NodeState, string> = { ready: 'Ready', pressure: 'Under pressure', cordoned: 'Cordoned', removing: 'Being removed', notready: 'Not ready' }

// Most clusters have four pools or fewer; the server sends pools with a problem first.
const POOLS_SHOWN = 4

function Tile({ node }: { node: PoolNode }) {
  const state = tileState(node)
  const use = node.cpuPercent !== undefined ? ` · CPU ${Math.round(node.cpuPercent)}% in use${node.memoryPercent !== undefined ? ` · memory ${Math.round(node.memoryPercent)}% in use` : ''}` : ''
  return <span title={`${node.name} · ${STATE_LABEL[state]}${use}`} className={clsx('h-[18px] w-[14px] shrink-0 rounded-[3px] border', STATE_TILE[state])} />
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

function PoolDetails({ pool }: { pool: DashboardNodePool }) {
  const c = pool.counts
  const types = pool.instanceTypes.join(', ') + (pool.instanceTypeCount > pool.instanceTypes.length ? ` +${pool.instanceTypeCount - pool.instanceTypes.length} more` : '')
  const states = [
    `${formatCount(c.ready)} ready`,
    c.notReady && `${formatCount(c.notReady)} not ready`,
    pool.pressure && `${formatCount(pool.pressure)} under pressure`,
    c.cordoned && `${formatCount(c.cordoned)} cordoned`,
    c.removing && `${formatCount(c.removing)} being removed`,
  ].filter(Boolean).join(' · ')
  return (
    <div className="space-y-0.5 text-left">
      <div className="font-medium">{pool.name}</div>
      <div>{formatCount(c.total)} {c.total === 1 ? 'node' : 'nodes'}: {states}</div>
      {types && <div>{types}</div>}
      {pool.versions.length > 0 && <div>Kubernetes v{pool.versions.join(', v')}</div>}
      {pool.karpenter && <div>Karpenter NodePool</div>}
    </div>
  )
}

/** Tiles when the pool fits in one row of them, else healthy/total with the healthy count coloured when some aren't. */
function PoolNodesLine({ pool, tileLimit }: { pool: DashboardNodePool; tileLimit: number }) {
  const counts = pool.counts
  const bad = counts.notReady + counts.removingUnhealthy + pool.pressure
  if (pool.nodes && pool.nodes.length <= tileLimit) {
    return <div className="flex items-center gap-1">{pool.nodes.map((node) => <Tile key={node.name} node={node} />)}</div>
  }
  return (
    <span className="num whitespace-nowrap text-xs tabular-nums text-theme-text-secondary" title={bad ? `${formatCount(bad)} of ${formatCount(counts.total)} not healthy` : undefined}>
      {bad ? <><span className={TONE_TEXT[counts.notReady ? 'crit' : 'warn']}>{formatCount(counts.total - bad)}</span><span className="text-theme-text-tertiary">/{formatCount(counts.total)}</span></> : formatCount(counts.total)}
    </span>
  )
}

function PoolName({ pool, newestVersion, details }: { pool: DashboardNodePool; newestVersion?: string; details?: boolean }) {
  const behind = newestVersion && pool.versions.some((v) => v !== newestVersion)
  return (
    <Tooltip content={<PoolDetails pool={pool} />} wrapperClassName="!block min-w-0">
      <div className="flex min-w-0 items-baseline gap-1.5">
        <span className="truncate text-[13px] font-medium text-theme-text-primary">{pool.name}</span>
        {!details && behind && <span className="shrink-0 text-[11px] text-amber-600 dark:text-amber-400">v{pool.versions[0]}</span>}
      </div>
      {details && (
        <div className="truncate text-[11px] text-theme-text-tertiary">
          {pool.instanceTypes.slice(0, 2).join(', ')}
          {pool.instanceTypeCount > 2 && ` +${pool.instanceTypeCount - 2}`}
          {pool.versions.length > 0 && <> · <span className={behind ? 'text-amber-600 dark:text-amber-400' : undefined}>v{pool.versions.join(', v')}</span></>}
          {pool.karpenter && ' · Karpenter'}
        </div>
      )}
    </Tooltip>
  )
}

function Panel({ title, figure, sub, status, statusTone, children, onTitle, className }: {
  className?: string
  title: string
  figure?: ReactNode
  sub?: ReactNode
  status?: ReactNode
  statusTone?: CardTone
  children: ReactNode
  onTitle?: () => void
}) {
  return (
    <section className={clsx('min-w-0 px-5 py-4 @[1240px]:px-6 @[1600px]:px-8 @[1600px]:py-5', className)}>
      {/* As tall as a header with a figure, so tables in neighbouring panels start on one line. */}
      <div className="mb-2 flex min-h-6 items-baseline gap-3">
        <button type="button" onClick={onTitle} className="text-sm font-semibold text-theme-text-primary hover:underline">{title}</button>
        {figure != null && <span className="num text-2xl font-semibold leading-none tabular-nums text-theme-text-primary">{figure}</span>}
        {sub != null && <span className="text-xs text-theme-text-tertiary">{sub}</span>}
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
  /** Each problem in the note, opening the list filtered to it. */
  links?: { text: string; tone: CardTone; open: () => void }[]
}

// The Resources list's own problem categories (resource-utils), so a link
// opens the list filtered the way its Problems filter would.
const POD_FAILING = ['CrashLoopBackOff', 'ImagePullBackOff', 'OOMKilled', 'Init Failed', 'Exit Code Error', 'Failed']

export function LabHomeTop({ data, namespaces, freshness, onNavigateToKind, onNavigateToView, onNavigateToUpgradeImpact, fold, capacityEnabled, radarVersion, vulnerabilityTools }: {
  radarVersion?: ReactNode
  vulnerabilityTools?: boolean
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
  const navigate = useWorkspaceNavigate()
  const openProblems = (kind: string, problems: string[]) => () => navigate(`/resources/${kind}?problems=${encodeURIComponent(problems.join(','))}`)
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
  // The server's per-pool summary: the full Node list runs to tens of megabytes at thousands of nodes.
  const pools = data.nodePools?.pools ?? []
  const poolCount = data.nodePools?.poolCount ?? 0
  const c = withZeros(data.resourceCounts)
  const m = data.metrics
  const skew = data.nodeVersionSkew
  const podsAllocatable = data.nodePools?.podsAllocatable ?? 0

  const scaledToZero = Math.max(0, c.deployments.total - c.deployments.available - c.deployments.unavailable)
  const h = data.health
  const rows: WorkloadRow[] = [
    { label: 'Deployments', kind: 'deployments', ok: c.deployments.available, warn: 0, bad: c.deployments.unavailable, quiet: scaledToZero, total: c.deployments.total, note: [c.deployments.unavailable && `${c.deployments.unavailable} unavailable`, scaledToZero && `${scaledToZero} scaled to 0`].filter(Boolean).join(' · ') || undefined, noteTone: c.deployments.unavailable ? 'crit' : 'quiet', links: c.deployments.unavailable ? [{ text: `${c.deployments.unavailable} unavailable`, tone: 'crit', open: openProblems('deployments', ['Unavailable']) }] : undefined },
    { label: 'StatefulSets', kind: 'statefulsets', ok: c.statefulSets.ready, warn: 0, bad: c.statefulSets.unready, total: c.statefulSets.total, note: c.statefulSets.unready ? `${c.statefulSets.unready} not ready` : undefined, noteTone: 'crit', links: c.statefulSets.unready ? [{ text: `${c.statefulSets.unready} not ready`, tone: 'crit', open: openProblems('statefulsets', ['Unavailable']) }] : undefined },
    { label: 'DaemonSets', kind: 'daemonsets', ok: c.daemonSets.ready, warn: c.daemonSets.unready, bad: 0, total: c.daemonSets.total, note: c.daemonSets.unready ? `${c.daemonSets.unready} not fully scheduled` : undefined, noteTone: 'warn', links: c.daemonSets.unready ? [{ text: `${c.daemonSets.unready} not fully scheduled`, tone: 'warn', open: openProblems('daemonsets', ['Unavailable']) }] : undefined },
    // Vital signs only: Jobs show when a run failed, and CronJobs carry no failure signal here.
    ...(c.jobs.failed ? [{ label: 'Jobs', kind: 'jobs', ok: c.jobs.total - c.jobs.active, warn: 0, bad: 0, quiet: c.jobs.active, total: c.jobs.total, note: [c.jobs.active && `${c.jobs.active} running`, c.jobs.failed && `${c.jobs.failed} failed pod runs`].filter(Boolean).join(' · ') || undefined, noteTone: c.jobs.failed ? 'warn' : 'quiet' } as WorkloadRow] : []),
    { label: 'Pods', kind: 'pods', ok: h.healthy, warn: h.warning, bad: h.error, total: h.healthy + h.warning + h.error, note: [h.warning && `${h.warning} not ready`, h.error && `${h.error} failing`].filter(Boolean).join(' · ') || undefined, noteTone: h.error ? 'crit' : 'warn', links: [
      ...(h.warning ? [{ text: `${h.warning} not ready`, tone: 'warn' as CardTone, open: openProblems('pods', ['Not Ready', 'Unschedulable']) }] : []),
      ...(h.error ? [{ text: `${h.error} failing`, tone: 'crit' as CardTone, open: openProblems('pods', POD_FAILING) }] : []),
    ] },
    ...(fold ? [{ label: 'Volume claims', kind: 'persistentvolumeclaims', ok: c.pvcs.bound, warn: c.pvcs.pending, bad: c.pvcs.unbound, total: c.pvcs.total, note: [c.pvcs.pending && `${c.pvcs.pending} pending`, c.pvcs.unbound && `${c.pvcs.unbound} lost`].filter(Boolean).join(' · ') || undefined, noteTone: c.pvcs.unbound ? 'crit' : 'warn', links: [
      ...(c.pvcs.pending ? [{ text: `${c.pvcs.pending} pending`, tone: 'warn' as CardTone, open: () => onNavigateToKind('persistentvolumeclaims', undefined, { status: ['Pending'] }) }] : []),
      ...(c.pvcs.unbound ? [{ text: `${c.pvcs.unbound} lost`, tone: 'crit' as CardTone, open: () => onNavigateToKind('persistentvolumeclaims', undefined, { status: ['Lost'] }) }] : []),
    ] } as WorkloadRow] : []),
  ].filter((row) => row.total > 0) as WorkloadRow[]

  const presentStates = [...new Set(pools.flatMap((p) => (p.nodes ?? []).map(tileState)))]
  const notHealthy = c.nodes.notReady + pools.reduce((n, p) => n + p.pressure, 0)
  // Pools list kubelet minors ("1.35"), so a pool is behind only when one of its minors is older than the newest.
  const newestMinor = skew && skew.minVersion !== skew.maxVersion ? skew.maxVersion.replace(/^v/, '').split('.').slice(0, 2).join('.') : undefined
  const skewNote = skew && skew.minVersion !== skew.maxVersion
    ? `Node versions differ (${skew.minVersion}–${skew.maxVersion})`
    : undefined

  return (
    <div className="@container">
      {/* One card for the cluster, with dividers, so it reads apart from the card grid below. */}
      <div className={clsx('grid grid-cols-1 overflow-hidden rounded-xl border bg-theme-surface shadow-theme-sm @[760px]:grid-cols-2 @[1240px]:grid-cols-[minmax(340px,380px)_minmax(0,1.45fr)_minmax(0,1fr)]', notHealthy ? 'border-red-500/45' : 'border-theme-border')}>
        <ClusterColumn
          data={data}
          freshness={freshness}
          radarVersion={radarVersion}
          vulnerabilityTools={vulnerabilityTools}
          onNavigateToUpgradeImpact={onNavigateToUpgradeImpact}
          onWarningEvents={() => onNavigateToView('timeline', { view: 'list', filter: 'warnings', time: 'all' })}
        />
        <Panel
          // Home's summary of the Capacity page, which every cluster with node access has.
          title={capacityEnabled ? 'Capacity' : 'Nodes'}
          figure={formatCount(c.nodes.total)}
          sub={c.nodes.ready === c.nodes.total ? 'nodes, all ready' : `nodes, ${formatCount(c.nodes.ready)} ready`}
          status={notHealthy ? `${notHealthy} not healthy` : skewNote && onNavigateToUpgradeImpact ? <button type="button" onClick={onNavigateToUpgradeImpact} className="hover:underline" title="Open Upgrade impact">{skewNote} →</button> : skewNote}
          statusTone={notHealthy ? 'crit' : 'warn'}
          className="border-b border-theme-border/60 @[760px]:border-b-0 @[760px]:border-r"
          onTitle={() => (capacityEnabled ? onNavigateToView('capacity') : onNavigateToKind('nodes'))}
        >
          <PoolTable
            pools={pools.slice(0, POOLS_SHOWN)}
            hidden={Math.max(0, poolCount - POOLS_SHOWN)}
            poolCount={poolCount}
            requestedByPool={reservedByPool}
            newestVersion={newestMinor}
            empty={(c.restricted ?? []).includes('nodes') ? 'You can’t list nodes, so pools aren’t shown.' : !data.nodePools ? 'Node pools need a newer Radar.' : 'No nodes.'}
            podSlots={podsAllocatable ? (namespaces.length ? `${formatCompactCount(podsAllocatable)} pod slots` : `${formatCompactCount(c.pods.running)}/${formatCompactCount(podsAllocatable)} pod slots used`) : undefined}
            cpu={m?.cpu?.requestPercent}
            cpuUse={m?.usageAvailable ? m?.cpu?.usagePercent : undefined}
            memory={m?.memory?.requestPercent}
            memoryUse={m?.usageAvailable ? m?.memory?.usagePercent : undefined}
            states={presentStates.filter((st) => st !== 'ready')}
            waiting={fold && (waiting > 0 || capacityAction) ? (waiting > 0 ? `${waitingFloor}${waiting} ${waiting === 1 ? 'pod' : 'pods'} waiting for room on a node` : humanizeCode(capacityAction!.code)) : undefined}
            onWaiting={() => onNavigateToView('capacity')}
            onAll={() => onNavigateToKind('nodes')}
            notes={[!data.metricsServerAvailable && 'No in-use data (metrics-server absent)', pools.length > 0 && reservedByPool.size === 0 && 'Per-pool requests come from Capacity, which isn’t available here'].filter(Boolean) as string[]}
          />
        </Panel>
        <Panel
          title="Workloads"
          onTitle={() => onNavigateToView('resources')}
        >
          {/* One grid for every row, so bars, counts and notes line up down the panel. */}
          <div className="grid grid-cols-[max-content_minmax(40px,0.7fr)_auto_minmax(0,1.6fr)] gap-y-0.5">
            {rows.map((row) => (
              <div
                key={row.kind}
                role="button"
                tabIndex={0}
                onClick={() => onNavigateToKind(row.kind)}
                onKeyDown={(e) => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); onNavigateToKind(row.kind) } }}
                className="col-span-4 grid cursor-pointer grid-cols-subgrid items-center gap-x-3 rounded-md px-1.5 py-1 text-left hover:bg-theme-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
              >
                <span className="text-[13px] text-theme-text-secondary">{row.label}</span>
                <SplitBar parts={[{ value: row.ok, tone: 'ok' }, { value: row.quiet ?? 0, tone: 'quiet' }, { value: row.warn, tone: 'warn' }, { value: row.bad, tone: 'crit' }]} />
                <span className="num whitespace-nowrap text-right text-[13px] tabular-nums text-theme-text-primary">{row.bad + row.warn > 0 ? <>{formatCount(row.ok)}<span className="text-theme-text-tertiary">/{formatCount(row.total)}</span></> : formatCount(row.total)}</span>
                {row.links?.length ? (
                  <span className="line-clamp-2 min-w-0 text-left text-xs leading-4">
                    {row.links.map((link, i) => (
                      <Fragment key={link.text}>
                        <span>
                          <button
                            type="button"
                            onClick={(e) => { e.stopPropagation(); link.open() }}
                            className={clsx('rounded text-left underline-offset-2 hover:underline', TONE_TEXT[link.tone])}
                            title={`Show only these ${row.label.toLowerCase()}`}
                          >
                            {link.text}
                          </button>
                          {i < row.links!.length - 1 && <span className="text-theme-text-tertiary">{'\u00a0·'}</span>}
                        </span>{' '}
                      </Fragment>
                    ))}
                  </span>
                ) : (
                  <span className={clsx('line-clamp-2 min-w-0 text-xs leading-4', TONE_TEXT[row.noteTone ?? 'quiet'])}>{row.note}</span>
                )}
              </div>
            ))}
          </div>
        </Panel>
      </div>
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

/** Which cluster this is, how Radar reaches it, and how an agent can: the identity column today's card had. */
function ClusterColumn({ data, freshness, radarVersion, vulnerabilityTools, onNavigateToUpgradeImpact, onWarningEvents }: {
  data: DashboardResponse
  freshness: ReactNode
  radarVersion?: ReactNode
  vulnerabilityTools?: boolean
  onNavigateToUpgradeImpact?: () => void
  onWarningEvents: () => void
}) {
  const caps = useCapabilitiesContext()
  const mode = caps.deployment?.mode ?? 'local'
  const isCloud = mode === 'cloud'
  const isInCluster = mode === 'in-cluster' || isCloud
  const platform = getPlatformInfo(data.cluster.platform)
  const { raw, location, headline } = clusterIdentity(data.cluster)
  const name = isInCluster ? platform.name : headline
  const counts = withZeros(data.resourceCounts)
  return (
    <section className="flex min-w-0 flex-col gap-2 border-b border-theme-border/60 px-5 py-4 @[1240px]:px-6 @[1600px]:px-8 @[1600px]:py-5 @[1240px]:border-b-0 @[1240px]:border-r @[760px]:@max-[1239px]:col-span-2 @[760px]:@max-[1239px]:flex-row @[760px]:@max-[1239px]:items-center @[760px]:@max-[1239px]:gap-6">
      <div className="flex min-w-0 flex-1 flex-col gap-2">
      <div className="flex min-w-0 items-center gap-2 text-xs text-theme-text-secondary">
        {platform.icon ? <img src={platform.icon} alt="" className="h-4 w-4 object-contain" /> : <Server className="h-3.5 w-3.5 text-theme-text-tertiary" />}
        <span className="truncate">{platform.name}</span>
      </div>
      {/* In Radar Hub the shell's top bar already names the cluster. */}
      {!isCloud && (
        <Tooltip content={isInCluster ? '' : raw} wrapperClassName="!block min-w-0">
          <h2 aria-label={isInCluster ? name : raw} className="-mt-1 text-lg font-semibold leading-tight text-theme-text-primary">
            <MiddleEllipsis text={name} />
          </h2>
        </Tooltip>
      )}
      <div className="flex flex-col gap-0.5 text-xs text-theme-text-tertiary @[760px]:@max-[1239px]:flex-row @[760px]:@max-[1239px]:flex-wrap @[760px]:@max-[1239px]:items-baseline @[760px]:@max-[1239px]:gap-x-4">
        {location && <Tooltip content={location} wrapperClassName="min-w-0"><span className="block truncate font-mono">{location}</span></Tooltip>}
        {data.cluster.version && <KubernetesVersionLine version={data.cluster.version} reviewedThrough={data.cluster.upgradeReviewedThrough} onNavigate={onNavigateToUpgradeImpact} />}
        {radarVersion}
        <div className="flex flex-wrap items-baseline gap-x-1.5">
          <NamespaceCountLine count={counts.namespaces} restricted={(counts.restricted ?? []).includes('namespaces')} />
          {data.health.warningEvents > 0 && (
            <>
              <span>·</span>
              <button type="button" onClick={onWarningEvents} className="text-left text-amber-600 hover:underline dark:text-amber-400">
                {data.health.warningEvents} warning events
              </button>
            </>
          )}
        </div>
        <div className="pt-0.5 @[760px]:@max-[1239px]:pt-0">{freshness}</div>
      </div>
      </div>
      {/* In Radar Hub, MCP is org-wide and reached through the hub, not this cluster's address. */}
      {caps.mcpEnabled && !isCloud && (
        <div className="mt-auto shrink-0 @[760px]:@max-[1239px]:mt-0 @[760px]:@max-[1239px]:w-[380px] [&>div]:mt-0">
          <HomeAgentBlock mcpUrl={mcpEndpointUrl(caps.mcpReadOnly)} readOnly={caps.mcpReadOnly} execTools={caps.mcpExecTools} httpTools={caps.mcpHttpTools} helmTools={caps.mcpHelmTools} vulnerabilityTools={!!vulnerabilityTools} applicationEvidenceAvailable={caps.mcpApplicationEvidence} />
        </div>
      )}
    </section>
  )
}

// With a few pools there's room for each one's instance types and versions under its name.
const DETAIL_POOLS = 3

// One row of tiles; a bigger pool shows healthy/total.
const TILE_ROW = 8

function PoolTable({ pools, hidden, poolCount, requestedByPool, newestVersion, empty, podSlots, cpu, cpuUse, memory, memoryUse, states, waiting, onWaiting, onAll, notes }: {
  pools: DashboardNodePool[]
  hidden: number
  poolCount: number
  requestedByPool: Map<string, { cpu?: number; memory?: number }>
  newestVersion?: string
  empty: string
  podSlots?: string
  cpu?: number
  cpuUse?: number
  memory?: number
  memoryUse?: number
  states: NodeState[]
  waiting?: string
  onWaiting: () => void
  onAll: () => void
  notes: string[]
}) {
  const details = poolCount <= DETAIL_POOLS
  const allLabel = hidden ? `All ${formatCount(poolCount)} pools` : 'All nodes'
  // The legend explains only the tiles on screen; larger pools show counts instead.
  const tileStates = states.filter((st) => pools.some((p) => p.nodes && p.nodes.length <= TILE_ROW && p.nodes.some((n) => tileState(n) === st)))
  return (
    <div>
      {/* One grid for every row, so names, counts and meters line up. */}
      <div className="grid grid-cols-[minmax(120px,1.5fr)_max-content_minmax(80px,1fr)_minmax(80px,1fr)] divide-y divide-theme-border/50">
        <div className="col-span-4 grid grid-cols-subgrid gap-x-4 pb-1 text-[11px] text-theme-text-tertiary">
          <span>Pool</span>
          <span>Nodes</span>
          <span>CPU requested</span>
          <span>Memory requested</span>
        </div>
        {pools.length ? pools.map((pool) => (
          <div key={pool.name} className={clsx('col-span-4 grid grid-cols-subgrid items-center gap-x-4', details ? 'py-1.5' : 'py-2')}>
            <PoolName pool={pool} newestVersion={newestVersion} details={details} />
            <PoolNodesLine pool={pool} tileLimit={TILE_ROW} />
            <MiniMeter request={requestedByPool.get(pool.name)?.cpu} usage={pool.cpuUsagePercent} />
            <MiniMeter request={requestedByPool.get(pool.name)?.memory} usage={pool.memoryUsagePercent} />
          </div>
        )) : <div className="col-span-4 py-3 text-xs text-theme-text-tertiary">{empty}</div>}
        {/* The whole cluster, as the last row; its name opens the node list, which has every pool. */}
        <div className="col-span-4 grid grid-cols-subgrid items-center gap-x-4 py-1.5">
          <div className="min-w-0">
            <button type="button" onClick={onAll} className="block truncate text-left text-[13px] font-semibold text-theme-text-primary hover:underline" title={hidden ? `${hidden} more pools aren’t shown here` : undefined}>{allLabel} →</button>
            {podSlots && <div className="num truncate text-[11px] tabular-nums text-theme-text-tertiary">{podSlots}</div>}
          </div>
          <span />
          <MiniMeter request={cpu} usage={cpuUse} />
          <MiniMeter request={memory} usage={memoryUse} />
        </div>
      </div>
      <div className="mt-1.5 flex flex-wrap items-center gap-x-3 gap-y-1 text-[11px] text-theme-text-tertiary">
        {waiting && (
          <button type="button" onClick={onWaiting} className="flex items-center gap-1.5 text-left text-xs hover:underline">
            <span className="h-1.5 w-1.5 shrink-0 rounded-full bg-amber-500" />
            <span className="text-amber-600 dark:text-amber-400">{waiting}</span>
          </button>
        )}
        <span className="ml-auto flex flex-wrap items-center gap-x-3 gap-y-1">
          <span className="inline-flex items-center gap-1"><span className="h-2.5 w-3 rounded-sm bg-sky-500/70" />requested</span>
          <span className="inline-flex items-center gap-1"><span className="h-3 w-[2px] rounded bg-theme-text-primary" />in use</span>
          {tileStates.map((st) => <Legend key={st} className={STATE_TILE[st]} label={STATE_LABEL[st]} />)}
          {notes.map((n) => <span key={n}>{n}</span>)}
        </span>
      </div>
    </div>
  )
}
