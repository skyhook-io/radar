import { Fragment, useCallback, useMemo, useRef, useState, type ReactNode } from 'react'
import { clsx } from 'clsx'
import { useCapacityOverview, type DashboardNamespaceRequests, type DashboardNodePool, type DashboardResponse } from '../../api/client'
import { getAcceleratorResourceSummary } from '@skyhook-io/k8s-ui/utils/extended-resources'
import { parseQuantity } from '@skyhook-io/k8s-ui/utils/format'
import { boundedCountLabel } from '@skyhook-io/k8s-ui/utils/resource-coverage'
import { coverageIsLowerBound, humanizeCode } from '../capacity/format'
import type { ExtendedMainView } from '../../types'
import { formatCompactCount, formatCompactFloor, formatCount, SplitBar, TONE_TEXT, type CardTone } from './HomeCard'
import { useWorkspaceNavigate } from '../workspace/useWorkspaceNavigate'
import { Info, Server } from 'lucide-react'
import { MiddleEllipsis } from '@skyhook-io/k8s-ui'
import { Tooltip } from '../ui/Tooltip'
import { HomeAgentBlock } from './HomeAgentBlock'
import { clusterIdentity, formatRequestsScopeLabel, getPlatformInfo, KubernetesVersionLine, resolveRequestsScope } from './clusterFacts'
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

// Rows the pool table gives pools, the last one summing the rest when there are more.
// The server sends pools with a problem first, so those are the ones shown.
const POOL_ROWS = 3
// Below this Home width a pool row takes two lines, so one fewer fits.
const NARROW_HOME = 1000

function Tile({ node }: { node: PoolNode }) {
  const state = tileState(node)
  const use = node.cpuPercent !== undefined ? ` · CPU ${Math.round(node.cpuPercent)}% in use${node.memoryPercent !== undefined ? ` · memory ${Math.round(node.memoryPercent)}% in use` : ''}` : ''
  return (
    <Tooltip content={`${node.name} · ${STATE_LABEL[state]}${use}`} wrapperClassName="shrink-0">
      <span className={clsx('h-[18px] w-[14px] rounded-[3px] border', STATE_TILE[state])} />
    </Tooltip>
  )
}

/** Requested share as the fill, in-use share as a tick: the same marks as the cluster meters. */
// Amounts in the units people quote: cores, and GiB (TiB past 1024).
type Amounts = { unit: 'cpu' | 'memory'; requested?: number; inUse?: number; total?: number; floor?: boolean; inUseFloor?: boolean }

// A lower bound rounds down, so "≥" never claims more than was counted.
function formatAmount(value: number, unit: Amounts['unit'], tib = false, floor = false): string {
  // cpu arrives in millicores, memory in MiB.
  const v = unit === 'cpu' ? value / 1000 : value / 1024 / (tib ? 1024 : 1)
  const round = floor ? Math.floor : Math.round
  return v >= 1000 ? (floor ? formatCompactFloor(v) : formatCompactCount(round(v))) : v < 10 ? (round(v * 10) / 10).toString() : round(v).toString()
}

// One unit for the whole line, picked from the total: "7.5 / 20 GiB", "4.1 / 7.7 cpu" (cores in the tooltip).
function amountParts(a: Amounts, short = false) {
  if (a.total === undefined || a.total <= 0) return undefined
  const tib = a.unit === 'memory' && a.total >= 1024 * 1024
  const unit = a.unit === 'cpu' ? (short ? 'cpu' : 'cores') : tib ? 'TiB' : 'GiB'
  const f = (v?: number, floor = false) => (v === undefined ? undefined : formatAmount(v, a.unit, tib, floor))
  return { unit, total: f(a.total)!, requested: f(a.requested, a.floor), inUse: f(a.inUse, a.inUseFloor) }
}

function amountsLine(a: Amounts): string | undefined {
  const p = amountParts(a, true)
  if (!p) return undefined
  return p.requested !== undefined ? `${a.floor ? '≥' : ''}${p.requested} / ${p.total} ${p.unit}` : `${p.total} ${p.unit}`
}

function amountsTip(a: Amounts): string | undefined {
  const p = amountParts(a)
  if (!p) return undefined
  const head = p.requested !== undefined ? `${p.requested} of ${p.total} ${p.unit} requested` : `${p.total} ${p.unit} allocatable`
  return p.inUse !== undefined ? `${head} · ${a.inUseFloor ? 'at least ' : ''}${p.inUse} in use` : head
}

function MiniMeter({ request, usage, amounts, floor, requestUnknown }: { request?: number; usage?: number; amounts?: Amounts; floor?: boolean; requestUnknown?: boolean }) {
  if (request === undefined && usage === undefined) return <span className="text-[11px] text-theme-text-tertiary">—</span>
  const tip = amounts && amountsTip(amounts)
  const line = amounts && amountsLine(amounts)
  return (
    <Tooltip content={tip && floor ? `At least ${tip}` : tip ?? ''} wrapperClassName="!block min-w-0">
      {/* A wide table has the amounts beside the bar, so a pool row is one line;
          a narrower one puts them under it, beside the pool's second line. */}
      <div className="flex items-center gap-2">
        <div className="min-w-0 flex-1"><MeterBar request={request} usage={usage} floor={floor} requestUnknown={requestUnknown} /></div>
        {line && <span className="num hidden shrink-0 whitespace-nowrap text-[11px] tabular-nums text-theme-text-tertiary @[700px]/pools:inline">{line}</span>}
      </div>
      {line && <div className="num hidden truncate text-[11px] tabular-nums text-theme-text-tertiary @[440px]/pools:block @[700px]/pools:!hidden">{line}</div>}
    </Tooltip>
  )
}

function MeterBar({ request, usage, floor, requestUnknown }: { request?: number; usage?: number; floor?: boolean; requestUnknown?: boolean }) {
  return (
    <div className="flex items-center gap-1.5">
      <div className="relative h-1.5 min-w-0 flex-1 rounded-full bg-theme-elevated">
        {request !== undefined && <div className={clsx('absolute inset-y-0 left-0 rounded-full', request >= 90 ? 'bg-amber-500' : 'bg-sky-500/70')} style={{ width: `${Math.min(100, request)}%` }} />}
        {usage !== undefined && <div className="absolute -top-[3px] h-3 w-[2px] rounded bg-theme-text-primary" style={{ left: `${Math.min(100, usage)}%` }} />}
      </div>
      <span className="num w-8 shrink-0 text-right text-[11px] tabular-nums text-theme-text-secondary">{request !== undefined ? `${floor ? '≥' : ''}${Math.round(request)}%` : requestUnknown ? '—' : ''}</span>
    </div>
  )
}

// Not ready, or joined since metrics-server's last scrape; capacity still counts them, so in use is a floor.
// Ready nodes metrics-server has no sample for: their usage is missing from the sum.
const missingText = (n: number) => `${formatCount(n)} ready ${n === 1 ? 'node has' : 'nodes have'} no metrics-server sample`
const unreportedText = (n: number) => `${formatCount(n)} ${n === 1 ? 'node just joined or isn’t' : 'nodes just joined or aren’t'} ready, so in use leaves ${n === 1 ? 'it' : 'them'} out`

const POOL_SOURCE_NOTE = {
  role: 'These nodes carry no pool label, so they are grouped by their role.',
  machineType: 'These nodes carry no pool label or role, so they are grouped by machine type.',
  none: 'These nodes carry no pool label, role or machine type.',
} as const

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
      {pool.source && pool.source !== 'label' && <div>{POOL_SOURCE_NOTE[pool.source]}</div>}
      <div>{formatCount(c.total)} {c.total === 1 ? 'node' : 'nodes'}: {states}</div>
      {types && <div>{types}</div>}
      {pool.versions.length > 0 && <div>Kubernetes v{pool.versions.join(', v')}</div>}
      {pool.karpenter && <div>Karpenter NodePool</div>}
      {!!pool.usageUnreportedNodes && <div>{unreportedText(pool.usageUnreportedNodes)}</div>}
      {!!pool.usageMissingNodes && <div>{missingText(pool.usageMissingNodes)}</div>}
    </div>
  )
}

/** Tiles when the pool fits in one row of them, else healthy/total with the healthy count coloured when some aren't. */
function PoolNodesLine({ pool, tileLimit }: { pool: DashboardNodePool; tileLimit: number }) {
  const counts = pool.counts
  const bad = pool.unhealthy
  const count = (
    <Tooltip content={bad ? `${formatCount(bad)} of ${formatCount(counts.total)} not healthy` : undefined}>
      <span className="num whitespace-nowrap text-xs tabular-nums text-theme-text-secondary">
        {bad ? <><span className={TONE_TEXT[nodesDown(counts) ? 'crit' : 'warn']}>{formatCount(counts.total - bad)}</span><span className="text-theme-text-tertiary">/{formatCount(counts.total)}</span></> : formatCount(counts.total)}
      </span>
    </Tooltip>
  )
  if (!pool.nodes || pool.nodes.length > tileLimit) return count
  const tiles = pool.nodes.map((node) => <Tile key={node.name} node={node} />)
  if (pool.nodes.length <= NARROW_TILE_ROW) return <div className="flex items-center gap-1">{tiles}</div>
  // A narrow table has no room for a longer row of tiles beside the meters.
  return (
    <>
      <div className="hidden items-center gap-1 @[440px]/pools:flex">{tiles}</div>
      <span className="@[440px]/pools:hidden">{count}</span>
    </>
  )
}

function PoolName({ pool, newestVersion, details, onPool }: { pool: DashboardNodePool; newestVersion?: string; details?: boolean; onPool: (labelSelector: string) => void }) {
  const { labelSelector } = pool
  const behind = newestVersion && pool.versions.some((v) => v !== newestVersion)
  const facts = (
    <>
      {pool.instanceTypes.slice(0, 2).join(', ')}
      {pool.instanceTypeCount > 2 && ` +${pool.instanceTypeCount - 2}`}
      {pool.versions.length > 0 && <> · <span className={behind ? 'text-amber-600 dark:text-amber-400' : undefined}>v{pool.versions.join(', v')}</span></>}
      {pool.karpenter && ' · Karpenter'}
    </>
  )
  return (
    <Tooltip content={<PoolDetails pool={pool} />} wrapperClassName="!block min-w-0">
      <div className="flex min-w-0 flex-wrap items-baseline gap-x-1.5">
        {/* The facts wrap under a name they can't sit beside, rather than both being cut. */}
        {labelSelector
          ? <button type="button" onClick={() => onPool(labelSelector)} className="max-w-full truncate text-left text-[13px] font-medium text-theme-text-primary hover:underline">{pool.name}</button>
          : <span className="max-w-full truncate text-[13px] font-medium text-theme-text-primary">{pool.name}</span>}
        {(pool.source === 'role' || pool.source === 'machineType') && (
          <span className="shrink-0 rounded bg-theme-elevated px-1 text-[10px] text-theme-text-tertiary">{pool.source === 'role' ? 'role' : 'machine type'}</span>
        )}
        {!details && behind && <span className="shrink-0 text-[11px] text-amber-600 dark:text-amber-400">v{pool.versions[0]}</span>}
        {details && <span className="hidden max-w-full truncate text-[11px] text-theme-text-tertiary @[700px]/pools:inline">{facts}</span>}
      </div>
      {details && <div className="truncate text-[11px] text-theme-text-tertiary @[700px]/pools:hidden">{facts}</div>}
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
    <section className={clsx('min-w-0 px-5 py-3 @[1240px]:px-6 @[1600px]:px-8', className)}>
      {/* As tall as a header with a figure, so tables in neighbouring panels start on one line. */}
      <div className="mb-1 flex min-h-6 items-baseline gap-3">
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
  /** The kind can't be listed, or access couldn't be checked, so its zero counts are unknown, not zero. */
  restricted?: boolean
  /** Why the row is unknown, when it isn't a plain refusal. */
  unknownNote?: string
  /** Counted in only part of the scope: the total is a floor, and this says why. */
  floorNote?: string
  /** Each problem in the note, opening the list filtered to it. */
  links?: { text: string; tone: CardTone; open: () => void }[]
}

// The Resources list's own problem categories (resource-utils), so a link
// opens the list filtered the way its Problems filter would.
export const POD_FAILING = ['Failing']
// The kinds the server lists while they sync, by the row each one fills.
const LOADING_ROW: Record<string, string> = { Deployment: 'deployments', StatefulSet: 'statefulsets', DaemonSet: 'daemonsets', Job: 'jobs', PersistentVolumeClaim: 'persistentvolumeclaims' }
const WORKLOAD_KINDS = ['pods', 'deployments', 'statefulsets', 'daemonsets', 'jobs']
export const POD_DEGRADED = ['Degraded']

/** Nodes that are down: not ready, or being removed while unhealthy. Pressure alone isn't counted. */
export function nodesDown(counts: { notReady: number; removingUnhealthy?: number }): number {
  return counts.notReady + (counts.removingUnhealthy ?? 0)
}

export function HomeTop({ data, namespaces, freshness, onNavigateToKind, onNavigateToView, onNavigateToUpgradeImpact, capacityEnabled, capacitySyncing, radarVersion, vulnerabilityTools }: {
  radarVersion?: ReactNode
  vulnerabilityTools?: boolean
  onNavigateToUpgradeImpact?: () => void
  data: DashboardResponse
  capacityEnabled?: boolean
  // Radar is still discovering or syncing Karpenter, so whether Capacity applies isn't known yet.
  capacitySyncing?: boolean
  namespaces: string[]
  freshness: ReactNode
  onNavigateToKind: (kind: string, group?: string, filters?: Record<string, string[]>) => void
  onNavigateToView: (view: ExtendedMainView, params?: Record<string, string>) => void
}) {
  const navigate = useWorkspaceNavigate()
  const openProblems = (kind: string, problems: string[]) => () => navigate(`/resources/${kind}?problems=${encodeURIComponent(problems.join(','))}`)
  const { data: capacityData, isError: capacityRefreshFailed, isPending: capacityPending } = useCapacityOverview({ enabled: !!capacityEnabled && !(data.resourceCounts?.restricted ?? []).includes('nodes') })
  // A disabled query still returns what the cache holds; a host that turned
  // Capacity off gets neither its figures nor its links.
  const capacity = capacityEnabled ? capacityData : undefined
  const reservedByPool = useMemo(() => {
    const out = new Map<string, PoolRequests>()
    // Cached requests beside a fresh usage read would describe another moment.
    if (capacityRefreshFailed) return out
    const listed = new Map((data.nodePools?.pools ?? []).map((p) => [p.id, p]))
    for (const g of capacity?.groups ?? []) {
      // Capacity places a node by its NodeClaim before its pool label exists,
      // and the two reads poll apart; when they disagree on the pool's nodes
      // (their count, or their CPU or memory after a node was swapped for
      // another size), its requests aren't this row's, so the row reads unknown.
      const amounts = schedulingAmounts(g)
      const pool = listed.get(g.id)
      if (!requestsKnown(g) || !pool || pool.counts.total !== g.nodeCount || !sameCapacity(amounts, pool, g.nodeCount)) continue
      out.set(g.id, amounts)
    }
    return out
  }, [capacity, capacityRefreshFailed, data.nodePools])
  // The total row sums the pools above it, so it reads Capacity's cluster-wide
  // figures whenever the pool rows do.
  // Why the pool rows have no requests: Capacity is still loading, its last
  // refresh failed, its nodes disagree with this list for now, or it can't
  // answer on this cluster.
  const poolRequestsNote = (pools: number) => {
    if (pools === 0 || reservedByPool.size > 0) return undefined
    if (capacitySyncing || (capacityEnabled && !capacityRefreshFailed && (capacity?.state === 'syncing' || (!capacity && capacityPending)))) {
      return 'Per-pool requests appear once Capacity finishes loading'
    }
    if (capacityRefreshFailed) return 'Per-pool requests are unknown: Capacity’s last refresh failed'
    if (capacity?.state === 'available' && capacity.groups.length > 0) {
      return 'Per-pool requests appear once Capacity catches up with recent node changes'
    }
    return 'Per-pool requests come from Capacity, which isn’t available here'
  }
  const clusterRequests = reservedByPool.size > 0 && capacity?.summary.clusterScheduling && requestsKnown(capacity.summary.clusterScheduling) ? schedulingAmounts(capacity.summary.clusterScheduling) : undefined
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
  const nodesRestricted = (c.restricted ?? []).includes('nodes')
  // While the Node informer loads, node counts are zeros and the node figures are absent.
  const nodesFailed = !nodesRestricted && !!data.nodesFailed
  const nodesLoading = !nodesRestricted && !nodesFailed && (data.partialData ?? []).includes('Node')
  const nodesUnknown = nodesRestricted || nodesFailed || nodesLoading
  const usageUnreported = m?.usageUnreportedNodes ?? 0
  const usageMissing = m?.usageMissingNodes ?? 0
  const inUseFloor = usageUnreported > 0 || usageMissing > 0
  const accessUnchecked = new Set(c.accessUnchecked ?? [])
  // Pods still loading or failed to load arrive as zeros, like refused ones.
  const podsLoading = (data.partialData ?? []).some((k) => k === 'Pod' || k === 'Pods') || !!m?.requestsLoading
  const podsFailed = !!c.podsFailed || !!m?.requestsFailed
  // An unanswered check in some namespaces still leaves the Pods counted in the others.
  const podsUncheckedAll = accessUnchecked.has('pods') && !c.podsPartial
  const podsUnknown = (c.restricted ?? []).includes('pods') || podsUncheckedAll || podsLoading || podsFailed
  const allocatable = capacity?.summary.clusterScheduling?.allocatable
  const acceleratorNote = acceleratorSummaryNote(getAcceleratorResourceSummary(allocatable?.resources), allocatable?.certainty)
  // Usage covers the cluster; requests cover only the namespaces whose pods were
  // read, and none read means unknown, not 0%.
  const requestsScope = resolveRequestsScope(m?.requestsNamespaces, namespaces)
  // No pods listable anywhere in scope: the server's request figures are zeros, not a measurement.
  const requestsUnread = requestsScope?.count === 0 || !!m?.requestsUnavailable || !!m?.requestsLoading || !!m?.requestsFailed
  const requestPercent = (s?: { requestPercent: number; capacityMillis: number }) => (s?.capacityMillis && !requestsUnread ? s.requestPercent : undefined)
  // Narrowed, the row's requests cover only the picked namespaces, and saying so
  // matters more than the pod slots, which the scope can't fill in.
  // Running pods only; a Pending pod bound to a node holds a slot too, so this isn't slots used.
  // Pods Radar can't list arrive as zero running.
  const podSlots = podsAllocatable ? `${podsUnknown || (c.podsPartial && !c.pods.running) ? '' : `${c.podsPartial ? boundedCountLabel(c.pods.running, true) : formatCompactCount(c.pods.running)} running pods · `}${formatCompactCount(podsAllocatable)} pod slots` : undefined
  const allNodesLine = clusterRequests
    ? (clusterRequests.cpu?.floor || clusterRequests.memory?.floor ? 'requests from the pods you can read' : requestsScope ? 'requests in all namespaces' : podSlots)
    : m?.requestsFailed
      ? 'requests unknown: couldn’t load pods'
    : m?.requestsLoading
      ? 'requests: reading pods…'
    : m?.requestsUnavailable
      ? 'requests unknown: pods can’t be listed here'
      : requestsUnread
      ? 'no pods read in this scope'
      : requestsScope
        ? `requests ${formatRequestsScopeLabel(requestsScope)}`
        : podSlots

  // An older Radar doesn't count Deployments scaled to zero; its remainder also
  // holds ones blocked before their first Pod, so it gets no label.
  const scaledToZero = c.deployments.scaledToZero ?? 0
  const uncounted = Math.max(0, c.deployments.total - c.deployments.available - c.deployments.unavailable - scaledToZero)
  const h = data.health
  const restrictedKinds = new Set(c.restricted ?? [])
  const unknownKinds = new Set([...restrictedKinds, ...[...accessUnchecked].filter((k) => k !== 'pods' || podsUncheckedAll)])
  // Kinds still syncing arrive as zeros, like Pods and Nodes.
  const loadingRows = new Set((data.partialData ?? []).map((k) => LOADING_ROW[k]).filter(Boolean))
  const rows: WorkloadRow[] = ([
    { label: 'Deployments', kind: 'deployments', ok: c.deployments.available, warn: 0, bad: c.deployments.unavailable, quiet: scaledToZero + uncounted, total: c.deployments.total, note: [c.deployments.unavailable && `${c.deployments.unavailable} unavailable`, scaledToZero && `${scaledToZero} scaled to 0`].filter(Boolean).join(' · ') || undefined, noteTone: c.deployments.unavailable ? 'crit' : 'quiet', links: c.deployments.unavailable ? [
      { text: `${c.deployments.unavailable} unavailable`, tone: 'crit', open: openProblems('deployments', ['Unavailable']) },
      // Links replace the note, so the scaled-to-zero count rides along as one.
      ...(scaledToZero ? [{ text: `${scaledToZero} scaled to 0`, tone: 'quiet' as CardTone, open: () => onNavigateToKind('deployments', undefined, { status: ['Scaled to 0'] }) }] : []),
    ] : undefined },
    { label: 'StatefulSets', kind: 'statefulsets', ok: c.statefulSets.ready, warn: 0, bad: c.statefulSets.unready, total: c.statefulSets.total, note: c.statefulSets.unready ? `${c.statefulSets.unready} not ready` : undefined, noteTone: 'crit', links: c.statefulSets.unready ? [{ text: `${c.statefulSets.unready} not ready`, tone: 'crit', open: openProblems('statefulsets', ['Unavailable']) }] : undefined },
    { label: 'DaemonSets', kind: 'daemonsets', ok: c.daemonSets.ready, warn: c.daemonSets.unready, bad: 0, total: c.daemonSets.total, note: c.daemonSets.unready ? `${c.daemonSets.unready} unavailable` : undefined, noteTone: 'warn', links: c.daemonSets.unready ? [{ text: `${c.daemonSets.unready} unavailable`, tone: 'warn', open: openProblems('daemonsets', ['Unavailable']) }] : undefined },
    // Vital signs only: Jobs show when a run failed, and CronJobs carry no failure signal here.
    // Failed counts Pod runs, not Jobs, so the bar can't say which Jobs are fine and stays neutral.
    ...(c.jobs.failed || restrictedKinds.has('jobs') || loadingRows.has('jobs') ? [{ label: 'Jobs', kind: 'jobs', ok: 0, warn: 0, bad: 0, quiet: c.jobs.total, total: c.jobs.total, note: [c.jobs.active && `${c.jobs.active} running`, c.jobs.failed && `${c.jobs.failed} failed pod runs`].filter(Boolean).join(' · ') || undefined, noteTone: c.jobs.failed ? 'warn' : 'quiet' } as WorkloadRow] : []),
    // The server's warning bucket is every degraded pod (pending past its grace,
    // failing probes, stuck creating) plus pods on a lost node, so it is named for that.
    { label: 'Pods', kind: 'pods', ok: h.healthy, warn: h.warning, bad: h.error, total: h.healthy + h.warning + h.error, floorNote: c.podsPartial ? 'some namespaces’ pods weren’t counted' : undefined, note: [h.warning && `${h.warning} degraded`, h.error && `${h.error} failing`].filter(Boolean).join(' · ') || undefined, noteTone: h.error ? 'crit' : 'warn', links: [
      ...(h.warning ? [{ text: `${h.warning} degraded`, tone: 'warn' as CardTone, open: openProblems('pods', POD_DEGRADED) }] : []),
      ...(h.error ? [{ text: `${h.error} failing`, tone: 'crit' as CardTone, open: openProblems('pods', POD_FAILING) }] : []),
    ] },
    // The server counts every claim not Bound or Pending here: Lost, and any with no phase, which the list shows as Unknown.
    { label: 'Volume claims', kind: 'persistentvolumeclaims', ok: c.pvcs.bound, warn: c.pvcs.pending, bad: c.pvcs.unbound, total: c.pvcs.total, note: [c.pvcs.pending && `${c.pvcs.pending} pending`, c.pvcs.unbound && `${c.pvcs.unbound} lost or unknown`].filter(Boolean).join(' · ') || undefined, noteTone: c.pvcs.unbound ? 'crit' : 'warn', links: [
      ...(c.pvcs.pending ? [{ text: `${c.pvcs.pending} pending`, tone: 'warn' as CardTone, open: () => onNavigateToKind('persistentvolumeclaims', undefined, { status: ['Pending'] }) }] : []),
      ...(c.pvcs.unbound ? [{ text: `${c.pvcs.unbound} lost or unknown`, tone: 'crit' as CardTone, open: () => onNavigateToKind('persistentvolumeclaims', undefined, { status: ['Lost', 'Unknown'] }) }] : []),
    ] } as WorkloadRow,
  ] as WorkloadRow[])
    // A kind Radar can't list arrives as zeros; it keeps its row, marked unknown.
    .map((row): WorkloadRow => {
      const unknownNote = restrictedKinds.has(row.kind) ? undefined
        : accessUnchecked.has(row.kind) && (row.kind !== 'pods' || podsUncheckedAll) ? 'couldn’t check access'
        : row.kind === 'pods' && podsFailed ? 'couldn’t load pods'
        : row.kind === 'pods' && podsLoading ? 'reading pods…'
        : loadingRows.has(row.kind) ? 'reading…'
        : undefined
      return restrictedKinds.has(row.kind) || unknownNote ? { label: row.label, kind: row.kind, ok: 0, warn: 0, bad: 0, total: 0, restricted: true, unknownNote } : row
    })
    .filter((row) => row.restricted || row.total > 0 || row.floorNote)
  // Every workload kind and Pods unknown: decided from the server's sets, not from which rows survived.
  const workloadsDenied = WORKLOAD_KINDS.every((k) => unknownKinds.has(k))
  const workloadsUnchecked = WORKLOAD_KINDS.some((k) => accessUnchecked.has(k) && !restrictedKinds.has(k))
  const shownRows = workloadsDenied ? rows.filter((row) => !row.restricted) : rows

  // Pressure alone is a warning; red is for nodes that are down or being removed while unhealthy.
  const nodesNotHealthy = data.nodePools?.unhealthy ?? c.nodes.notReady
  const nodesDownCount = nodesDown(c.nodes)
  const nodeTone: CardTone = nodesDownCount ? 'crit' : 'warn'

  // Pool rows take two lines when Home is narrow, so it gets one fewer.
  const [homeWidth, setHomeWidth] = useState(0)
  const observer = useRef<ResizeObserver | null>(null)
  const measureRef = useCallback((el: HTMLDivElement | null) => {
    observer.current?.disconnect()
    if (!el || typeof ResizeObserver === 'undefined') return
    observer.current = new ResizeObserver(([entry]) => setHomeWidth(entry.contentRect.width))
    observer.current.observe(el)
  }, [])
  const poolRows = homeWidth > 0 && homeWidth < NARROW_HOME ? POOL_ROWS - 1 : POOL_ROWS
  // More pools than rows: the last row sums every pool not shown.
  const shownPools = poolCount > poolRows ? pools.slice(0, poolRows - 1) : pools.slice(0, poolRows)
  const others = poolCount > shownPools.length && shownPools.length > 0
    ? otherPools({ shown: shownPools, listed: pools, poolCount, requestedByPool: reservedByPool, clusterRequests, metrics: m, inUseFloor, totalNodes: c.nodes.total, totalUnhealthy: data.nodePools?.unhealthy, totalDown: nodesDown(c.nodes) })
    : undefined

  const presentStates = [...new Set(shownPools.flatMap((p) => (p.nodes ?? []).map(tileState)))]
  // Pools list kubelet minors ("1.35"), so a pool is behind only when one of its minors is older than the newest.
  const newestMinor = skew && skew.minVersion !== skew.maxVersion ? skew.maxVersion.replace(/^v/, '').split('.').slice(0, 2).join('.') : undefined
  const skewNote = skew && skew.minVersion !== skew.maxVersion
    ? `Node versions differ (${skew.minVersion}–${skew.maxVersion})`
    : undefined

  return (
    <div className="@container" ref={measureRef}>
      {/* One card for the cluster, so it reads apart from the card grid below: who it is
          on top, then its capacity beside its workloads. */}
      <div className={clsx('overflow-hidden rounded-xl border bg-theme-surface shadow-theme-sm', !nodesNotHealthy ? 'border-theme-border' : nodesDownCount ? 'border-red-500/45' : 'border-amber-500/40')}>
        <ClusterStrip
          data={data}
          freshness={freshness}
          radarVersion={radarVersion}
          vulnerabilityTools={vulnerabilityTools}
          onNavigateToUpgradeImpact={onNavigateToUpgradeImpact}
        />
        {/* Without Node access there is no capacity to show, and that won't change
            between visits: Workloads takes the row and one line says why. */}
        <div className={clsx('grid grid-cols-1 border-t border-theme-border/60', !nodesRestricted && '@[760px]:grid-cols-[minmax(0,1.7fr)_minmax(0,1fr)] @[1150px]:grid-cols-[minmax(0,1.9fr)_minmax(0,1fr)]')}>
        {!nodesRestricted && <Panel
          // Home's summary of the Capacity page, which every cluster with node access has.
          title={capacityEnabled ? 'Capacity' : 'Nodes'}
          figure={nodesUnknown ? undefined : formatCount(c.nodes.total)}
          sub={nodesRestricted ? 'Nodes can’t be listed here' : nodesFailed ? 'Radar couldn’t load nodes' : nodesLoading ? 'Reading nodes…' : c.nodes.total === 0 ? 'nodes' : c.nodes.ready === c.nodes.total ? 'nodes, all ready' : `nodes, ${formatCount(c.nodes.ready)} ready`}
          status={nodesNotHealthy ? `${nodesNotHealthy} not healthy` : skewNote && onNavigateToUpgradeImpact ? <button type="button" onClick={onNavigateToUpgradeImpact} className="hover:underline">{skewNote} →</button> : skewNote}
          statusTone={nodesNotHealthy ? nodeTone : 'warn'}
          className="border-b border-theme-border/60 @[760px]:border-b-0 @[760px]:border-r"
          onTitle={() => (capacityEnabled ? onNavigateToView('capacity') : onNavigateToKind('nodes'))}
        >
          <PoolTable
            pools={shownPools}
            others={others}
            poolCount={poolCount}
            requestedByPool={reservedByPool}
            newestVersion={newestMinor}
            empty={nodesRestricted ? 'Nodes can’t be listed here, so pools aren’t shown.' : nodesFailed ? 'Radar couldn’t load nodes, so pools aren’t shown.' : nodesLoading ? 'Reading nodes…' : !data.nodePools ? 'Node pools need a newer Radar.' : 'No nodes.'}
            allNodesLine={allNodesLine}
            cpu={clusterRequests ? clusterRequests.cpu?.percent : requestPercent(m?.cpu)}
            cpuFloor={clusterRequests?.cpu?.floor}
            cpuUse={m?.usageAvailable ? m?.cpu?.usagePercent : undefined}
            requestUnknown={!clusterRequests && (!!m?.requestsUnavailable || !!m?.requestsLoading || !!m?.requestsFailed)}
            memory={clusterRequests ? clusterRequests.memory?.percent : requestPercent(m?.memory)}
            memoryFloor={clusterRequests?.memory?.floor}
            memoryUse={m?.usageAvailable ? m?.memory?.usagePercent : undefined}
            cpuAmounts={clusterRequests?.cpu ? { unit: 'cpu', requested: clusterRequests.cpu.requested, total: clusterRequests.cpu.allocatable, inUse: m?.usageAvailable ? m.cpu?.usageMillis : undefined, floor: clusterRequests.cpu.floor, inUseFloor } : m?.cpu ? { unit: 'cpu', requested: requestsUnread ? undefined : m.cpu.requestsMillis, total: m.cpu.capacityMillis, inUse: m.usageAvailable ? m.cpu.usageMillis : undefined, inUseFloor } : undefined}
            memoryAmounts={clusterRequests?.memory ? { unit: 'memory', requested: clusterRequests.memory.requested, total: clusterRequests.memory.allocatable, inUse: m?.usageAvailable ? m.memory?.usageMillis : undefined, floor: clusterRequests.memory.floor, inUseFloor } : m?.memory ? { unit: 'memory', requested: requestsUnread ? undefined : m.memory.requestsMillis, total: m.memory.capacityMillis, inUse: m.usageAvailable ? m.memory.usageMillis : undefined, inUseFloor } : undefined}
            states={presentStates.filter((st) => st !== 'ready')}
            waiting={(waiting > 0 || capacityAction) ? (waiting > 0 ? `${waitingFloor}${waiting} ${waiting === 1 ? 'pod' : 'pods'} waiting for room on a node` : humanizeCode(capacityAction!.code)) : undefined}
            onWaiting={() => onNavigateToView('capacity')}
            onAll={() => onNavigateToKind('nodes')}
            onPool={(labelSelector) => navigate(`/resources/nodes?labels=${encodeURIComponent(labelSelector)}`)}
            info={acceleratorNote}
            notes={[nodesRestricted ? { text: data.nodesUncollected ? 'Radar doesn’t collect Nodes here' : 'CPU and memory need permission to list Nodes' } : nodesFailed || nodesLoading ? undefined : !data.metricsServerAvailable && !m?.usageAvailable ? { text: 'No in-use data from metrics-server', detail: metricsServerHint(data.cluster.platform) } : undefined, !nodesRestricted && !nodesFailed && !nodesLoading && usageMissing > 0 ? { text: missingText(usageMissing) } : undefined, poolRequestsNote(pools.length) ? { text: poolRequestsNote(pools.length)! } : undefined].filter((n): n is DataNote => !!n)}
          />
        </Panel>}
        <Panel
          title="Workloads"
          onTitle={() => onNavigateToView('resources')}
          className="flex flex-col"
        >
          {workloadsDenied && <p className="py-1 text-xs text-theme-text-tertiary">{workloadsUnchecked ? 'Access to workloads and pods couldn’t be checked here, so their health isn’t shown.' : 'Workloads and pods can’t be listed here, so their health isn’t shown.'}</p>}
          {shownRows.length === 0 ? (
            !workloadsDenied && <p className="py-1 text-xs text-theme-text-tertiary">No workloads in this scope.</p>
          ) : (
          // One grid for every row, so bars, counts and notes line up down the panel.
          // Beside Capacity the rows spread down its height; alone in the row, the bars stop at a readable length.
          <div className="grid flex-1 content-evenly justify-start grid-cols-[max-content_minmax(40px,0.7fr)_auto_minmax(6rem,1.6fr)] @[1150px]:grid-cols-[max-content_minmax(40px,36rem)_auto_minmax(6rem,max-content)] gap-y-1">
            {shownRows.map((row) => (
              // The kind's name is the row's one control and its hit area stretches over the row,
              // so the filtered links inside stay separate controls rather than nested ones.
              <div
                key={row.kind}
                className="relative col-span-4 grid grid-cols-subgrid items-center gap-x-3 rounded-md px-1.5 py-0.5 text-left hover:bg-theme-hover"
              >
                <button
                  type="button"
                  onClick={() => onNavigateToKind(row.kind)}
                  className="text-left text-[13px] text-theme-text-secondary before:absolute before:inset-0 before:rounded-md before:content-[''] focus-visible:outline-none focus-visible:before:ring-2 focus-visible:before:ring-accent"
                >
                  {row.label}
                </button>
                {/* Above the row's stretched hit area, so the bar can answer a hover; a click still opens the kind. */}
                <Tooltip content={workloadBarTip(row)} wrapperClassName="relative !block min-w-0 cursor-pointer">
                  <SplitBar onClick={() => onNavigateToKind(row.kind)} className="h-2.5" parts={[{ value: row.ok, tone: 'ok' }, { value: row.quiet ?? 0, tone: 'quiet' }, { value: row.warn, tone: 'warn' }, { value: row.bad, tone: 'crit' }]} />
                </Tooltip>
                {/* Ready out of total on every row that has a readiness, healthy or not; Jobs have none. */}
                <span className="num whitespace-nowrap text-right text-sm font-medium tabular-nums text-theme-text-primary">{row.restricted ? <span className="text-theme-text-tertiary">—</span> : row.floorNote ? boundedCountLabel(row.total, true) : row.kind !== 'jobs' ? <>{formatCount(row.ok)}<span className="text-theme-text-tertiary">/{formatCount(row.total)}</span></> : formatCount(row.total)}</span>
                {row.restricted ? (
                  <span className="line-clamp-2 min-w-0 text-xs leading-4 text-theme-text-tertiary">{row.unknownNote ?? 'can’t list'}</span>
                ) : row.links?.length ? (
                  // Each filter wraps to its own line rather than being clamped away while still focusable.
                  <span className="relative flex min-w-0 flex-wrap items-baseline gap-x-1 text-left text-xs leading-4">
                    {row.links.map((link, i) => (
                      <Fragment key={link.text}>
                        <span>
                          <button
                            type="button"
                            onClick={link.open}
                            className={clsx('rounded text-left underline-offset-2 hover:underline', TONE_TEXT[link.tone])}
                            aria-label={`${link.text}: show only these ${row.label.toLowerCase()}`}
                          >
                            {link.text}
                          </button>
                          {i < row.links!.length - 1 && <span className="text-theme-text-tertiary">{'\u00a0·'}</span>}
                        </span>{' '}
                      </Fragment>
                    ))}
                    {row.floorNote && <span className="text-theme-text-tertiary">{row.floorNote}</span>}
                  </span>
                ) : (
                  <span className={clsx('line-clamp-2 min-w-0 text-xs leading-4', TONE_TEXT[row.noteTone ?? 'quiet'])}>
                    {row.note}
                    {row.floorNote && <span className="text-theme-text-tertiary">{row.note ? ' · ' : ''}{row.floorNote}</span>}
                  </span>
                )}
              </div>
            ))}
          </div>
          )}
        </Panel>
        </div>
        {nodesRestricted && (data.namespaceRequests
          ? <NamespaceRequestsLine r={data.namespaceRequests} nodeGap={nodeGap(data)} />
          : <p className="border-t border-theme-border/60 px-5 py-2 text-xs text-theme-text-tertiary @[1240px]:px-6 @[1600px]:px-8">CPU and memory by node pool aren’t shown: {data.nodesUncollected ? 'Radar doesn’t collect Nodes here.' : 'you don’t have permission to list Nodes.'}</p>)}
      </div>
    </div>
  )
}

// A tile's key hides when a narrow table shows counts instead of those tiles.
function Legend({ tile, hideNarrow, label }: { tile: string; hideNarrow?: boolean; label: string }) {
  return (
    <span className={clsx('items-center gap-1', hideNarrow ? 'hidden @[440px]/pools:inline-flex' : 'inline-flex')}>
      <span className={clsx('h-2.5 w-2 rounded-[2px] border', tile)} />
      {label}
    </span>
  )
}

// Fills in, as zero, any count the answer leaves out.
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

const READY_WORD: Record<string, string> = { deployments: 'available', statefulsets: 'ready', daemonsets: 'ready', pods: 'healthy', persistentvolumeclaims: 'bound' }

/** The bar's parts in words: the healthy count, then what the row's note already names. */
function workloadBarTip(row: WorkloadRow): string | undefined {
  if (row.restricted) return undefined
  const ready = READY_WORD[row.kind]
  return [ready ? `${formatCount(row.ok)} ${ready}` : `${formatCount(row.total)} ${row.label.toLowerCase()}`, row.note].filter(Boolean).join(' · ')
}

const MIB = 1024 * 1024

/**
 * For a caller who can't list Nodes: what the Pods they can read ask for, and
 * the quota that caps them, in place of node pools they can't see.
 */
// Why node capacity is missing: the caller's access, or Radar's own.
function nodeGap(data: DashboardResponse) {
  return data.nodesUncollected ? 'Radar doesn’t collect Nodes here, so node capacity isn’t shown.' : 'Node capacity needs permission to list Nodes.'
}

function NamespaceRequestsLine({ r, nodeGap }: { r: DashboardNamespaceRequests; nodeGap: string }) {
  const at = r.partial ? '≥' : ''
  const cpu = (m: number, floor = false) => `${floor ? '≥' : ''}${formatAmount(m, 'cpu', false, floor)}`
  const mem = (b: number, floor = false) => `${floor ? '≥' : ''}${formatAmount(b / MIB, 'memory', b >= 1024 ** 4, floor)} ${b >= 1024 ** 4 ? 'TiB' : 'GiB'}`
  const limitsFloor = !!r.partial
  if (r.pods === 0) {
    return (
      <p className="border-t border-theme-border/60 px-5 py-2 text-xs text-theme-text-tertiary @[1240px]:px-6 @[1600px]:px-8">
        {r.partial ? 'No running Pods in the namespaces Radar could read.' : 'No running Pods in your namespaces.'} {nodeGap}
      </p>
    )
  }
  const q = r.quota
  const quotaText = !q ? undefined : q.namespaces === 0
    ? 'No ResourceQuota caps them'
    : `Quota: ${[q.cpuHardMillis > 0 && `${cpu(q.cpuUsedMillis)} of ${cpu(q.cpuHardMillis)} cpu`, q.memoryHardBytes > 0 && `${mem(q.memoryUsedBytes)} of ${mem(q.memoryHardBytes)}`].filter(Boolean).join(' · ')} used${q.namespaces < r.namespaces ? ` in ${formatCount(q.namespaces)} of ${formatCount(r.namespaces)} namespaces` : ''}`
  return (
    <div className="flex flex-wrap items-baseline gap-x-5 gap-y-1 border-t border-theme-border/60 px-5 py-2.5 text-xs @[1240px]:px-6 @[1600px]:px-8">
      <Tooltip content={r.partial ? 'Pods in some of these namespaces weren’t read, so the totals may be short.' : 'Summed over the Pods you can read, as the scheduler counts their requests.'}>
        <span className="text-theme-text-secondary">
          <span className="font-medium text-theme-text-primary">{cpu(r.cpuRequestMillis, !!r.partial)} cpu · {mem(r.memoryRequestBytes, !!r.partial)}</span>{' '}
          requested by {at}{formatCount(r.pods)} {r.pods === 1 ? 'Pod' : 'Pods'} in {r.namespaces === 1 ? 'your namespace' : `your ${formatCount(r.namespaces)} namespaces`}
        </span>
      </Tooltip>
      <span className="text-theme-text-secondary">
        limits {cpu(r.cpuLimitMillis, limitsFloor)} cpu · {mem(r.memoryLimitBytes, limitsFloor)}
        {r.podsWithoutLimits > 0 && (
          <>
            {' · '}
            <Tooltip content="Without a limit a container may use whatever its node has free, so the limits above don’t cap these Pods.">
              <span>{formatCount(r.podsWithoutLimits)} {r.podsWithoutLimits === 1 ? 'Pod has' : 'Pods have'} no limit</span>
            </Tooltip>
          </>
        )}
      </span>
      {r.podsWithoutRequests > 0 && <span className="text-amber-600 dark:text-amber-400">{formatCount(r.podsWithoutRequests)} {r.podsWithoutRequests === 1 ? 'Pod requests' : 'Pods request'} nothing</span>}
      {quotaText && <span className="text-theme-text-secondary">{quotaText}</span>}
      <span className="text-theme-text-tertiary">{nodeGap}</span>
    </div>
  )
}

/** Which cluster this is and how an agent can reach it, on one line; its facts and freshness on the next. */
function ClusterStrip({ data, freshness, radarVersion, vulnerabilityTools, onNavigateToUpgradeImpact }: {
  data: DashboardResponse
  freshness: ReactNode
  radarVersion?: ReactNode
  vulnerabilityTools?: boolean
  onNavigateToUpgradeImpact?: () => void
}) {
  const caps = useCapabilitiesContext()
  const mode = caps.deployment?.mode ?? 'local'
  const isCloud = mode === 'cloud'
  const isInCluster = mode === 'in-cluster' || isCloud
  const platform = getPlatformInfo(data.cluster.platform)
  const { raw, location, headline } = clusterIdentity(data.cluster)
  const name = isInCluster ? platform.name : headline
  return (
    <section className="flex min-w-0 flex-col gap-1 px-5 py-2.5 @[1240px]:px-6 @[1600px]:px-8">
      <div className="flex min-w-0 flex-col gap-2 @[760px]:flex-row @[760px]:items-center @[760px]:gap-5">
        <div className="flex min-w-0 flex-1 items-center gap-2">
          {platform.icon ? <img src={platform.icon} alt="" className="h-4 w-4 shrink-0 object-contain" /> : <Server className="h-3.5 w-3.5 shrink-0 text-theme-text-tertiary" />}
          {/* In Radar Hub the shell's top bar already names the cluster. */}
          {!isCloud && (
            <Tooltip content={isInCluster ? '' : raw} wrapperClassName="min-w-0">
              <h2 aria-label={isInCluster ? name : raw} className="min-w-0 text-base font-semibold leading-tight text-theme-text-primary">
                <MiddleEllipsis text={name} />
              </h2>
            </Tooltip>
          )}
          {/* In-cluster the heading is already the platform. */}
          {(isCloud || !isInCluster) && <span className="shrink-0 text-xs text-theme-text-tertiary">{platform.name}</span>}
        </div>
        {/* In Radar Hub, MCP is org-wide and reached through the hub, not this cluster's address. */}
        {caps.mcpEnabled && !isCloud && (
          <div className="min-w-0 @[760px]:w-[440px] @[1400px]:w-[560px]">
            <HomeAgentBlock mcpUrl={mcpEndpointUrl(caps.mcpReadOnly)} readOnly={caps.mcpReadOnly} execTools={caps.mcpExecTools} httpTools={caps.mcpHttpTools} helmTools={caps.mcpHelmTools} vulnerabilityTools={!!vulnerabilityTools} applicationEvidenceAvailable={caps.mcpApplicationEvidence} />
          </div>
        )}
      </div>
      <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-0.5 text-xs text-theme-text-tertiary">
        {data.cluster.version && <KubernetesVersionLine version={data.cluster.version} reviewedThrough={data.cluster.upgradeReviewedThrough} onNavigate={onNavigateToUpgradeImpact} />}
        {location && <Tooltip content={location} wrapperClassName="min-w-0"><span className="block truncate font-mono">{location}</span></Tooltip>}
        {radarVersion}
        {freshness}
      </div>
    </section>
  )
}

// With a few pools there's room for each one's instance types and versions under its name.
const DETAIL_POOLS = 3

// One row of tiles; a bigger pool shows healthy/total.
const TILE_ROW = 8
const NARROW_TILE_ROW = 4

// Capacity's quantities parse to cores and bytes; the meters take millicores
// and MiB. Absent requests were not observed, which is not the same as none.
type SchedulingFigures = { allocatable?: { resources: Record<string, string> }; scheduledRequests?: { resources: Record<string, string>; certainty?: string } }

// Capacity leaves requests out, or calls them unknown, when it couldn't observe
// the pods; a known observation without a resource requested none of it.
function requestsKnown(g: SchedulingFigures | undefined): boolean {
  const c = g?.scheduledRequests?.certainty
  return !!g?.scheduledRequests && c !== 'unknown' && c !== 'upper_bound'
}

function schedulingAmounts(g: SchedulingFigures): PoolRequests {
  const amounts = (resource: string, scale: number): PoolAmounts | undefined => {
    const alloc = parseQuantity(g.allocatable?.resources[resource]) ?? 0
    const req = requestsKnown(g) ? (parseQuantity(g.scheduledRequests!.resources[resource]) ?? 0) : null
    if (!alloc) return undefined
    if (req === null) return { allocatable: alloc * scale }
    const floor = g.scheduledRequests?.certainty === 'lower_bound'
    // A bound rounds down, so the figure shown stays true.
    return { percent: (floor ? Math.floor : Math.round)((req / alloc) * 100), requested: req * scale, allocatable: alloc * scale, floor }
  }
  return { cpu: amounts('cpu', 1000), memory: amounts('memory', 1 / (1024 * 1024)) }
}

// The pool's memory is each node's rounded down to MiB, then summed, so it
// trails Capacity's by under a MiB per node.
function sameCapacity(amounts: PoolRequests, pool: DashboardNodePool, nodes: number): boolean {
  if (amounts.cpu && Math.round(amounts.cpu.allocatable) !== pool.cpuAllocatableMillis) return false
  if (amounts.memory && Math.abs(amounts.memory.allocatable - pool.memoryAllocatableMiB) > nodes) return false
  return true
}

type PoolAmounts = { percent?: number; requested?: number; allocatable: number; floor?: boolean }
type PoolRequests = { cpu?: PoolAmounts; memory?: PoolAmounts }

function PoolTable({ pools, others, poolCount, requestedByPool, newestVersion, empty, allNodesLine, cpu, cpuFloor, cpuUse, memory, memoryFloor, memoryUse, requestUnknown, cpuAmounts, memoryAmounts, states, waiting, onWaiting, onAll, onPool, info, notes }: {
  requestUnknown?: boolean
  pools: DashboardNodePool[]
  /** The pools past the table's rows, as one row. */
  others?: OtherPools
  poolCount: number
  requestedByPool: Map<string, PoolRequests>
  cpuAmounts?: Amounts
  memoryAmounts?: Amounts
  newestVersion?: string
  empty: string
  allNodesLine?: string
  cpu?: number
  cpuFloor?: boolean
  cpuUse?: number
  memory?: number
  memoryFloor?: boolean
  memoryUse?: number
  states: NodeState[]
  waiting?: string
  onWaiting: () => void
  onAll: () => void
  onPool: (labelSelector: string) => void
  /** A fact about the pools, not a gap in the data. */
  info?: DataNote
  notes: DataNote[]
}) {
  const details = poolCount <= DETAIL_POOLS
  const anyRequest = cpu !== undefined || memory !== undefined || pools.some((p) => requestedByPool.get(p.id)?.cpu?.percent !== undefined || requestedByPool.get(p.id)?.memory?.percent !== undefined)
  const anyUse = cpuUse !== undefined || memoryUse !== undefined || pools.some((p) => p.cpuUsagePercent !== undefined || p.memoryUsagePercent !== undefined)
  // The legend explains only the tiles on screen; larger pools show counts instead.
  const tileStates = states.filter((st) => pools.some((p) => p.nodes && p.nodes.length <= TILE_ROW && p.nodes.some((n) => tileState(n) === st)))
  const narrowTileStates = tileStates.filter((st) => pools.some((p) => p.nodes && p.nodes.length <= NARROW_TILE_ROW && p.nodes.some((n) => tileState(n) === st)))
  return (
    <div className="@container/pools">
      {/* One grid for every row, so names, counts and meters line up. */}
      <div className="grid grid-cols-[minmax(84px,1.5fr)_max-content_minmax(56px,1fr)_minmax(56px,1fr)] divide-y divide-theme-border/50 @[440px]/pools:grid-cols-[minmax(120px,1.5fr)_max-content_minmax(80px,1fr)_minmax(80px,1fr)] @[700px]/pools:grid-cols-[minmax(120px,1.3fr)_max-content_minmax(140px,1.15fr)_minmax(140px,1.15fr)]">
        <div className="col-span-4 grid grid-cols-subgrid gap-x-2 @[440px]/pools:gap-x-4 pb-0.5 text-[11px] text-theme-text-tertiary">
          <span>Pool</span>
          <span>Nodes</span>
          <span>CPU<span className="hidden @[440px]/pools:inline"> requested</span></span>
          <span>Memory<span className="hidden @[440px]/pools:inline"> requested</span></span>
        </div>
        {pools.length ? pools.map((pool) => (
          <div key={pool.id} className="col-span-4 grid grid-cols-subgrid items-center gap-x-2 py-0.5 @[440px]/pools:gap-x-4 @[700px]/pools:py-1">
            <PoolName pool={pool} newestVersion={newestVersion} details={details} onPool={onPool} />
            <PoolNodesLine pool={pool} tileLimit={TILE_ROW} />
            {(['cpu', 'memory'] as const).map((unit) => {
              const req = requestedByPool.get(pool.id)?.[unit]
              const amounts: Amounts = unit === 'cpu'
                ? { unit, requested: req?.requested, total: req?.allocatable ?? pool.cpuAllocatableMillis, inUse: pool.cpuUsageMillis, floor: req?.floor, inUseFloor: !!pool.usageUnreportedNodes || !!pool.usageMissingNodes }
                : { unit, requested: req?.requested, total: req?.allocatable ?? pool.memoryAllocatableMiB, inUse: pool.memoryUsageMiB, floor: req?.floor, inUseFloor: !!pool.usageUnreportedNodes || !!pool.usageMissingNodes }
              return <MiniMeter key={unit} request={req?.percent} floor={req?.floor} usage={unit === 'cpu' ? pool.cpuUsagePercent : pool.memoryUsagePercent} amounts={amounts} />
            })}
          </div>
        )) : <div className="col-span-4 py-3 text-xs text-theme-text-tertiary">{empty}</div>}
        {others && <OtherPoolsRow others={others} onAll={onAll} />}
        {/* The whole cluster, as the last row; its name opens the node list, which has every pool. */}
        <div className="col-span-4 grid grid-cols-subgrid items-center gap-x-2 py-1 @[440px]/pools:gap-x-4">
          {/* On a wide table the total's sub-line sits beside its name, across the empty Nodes column. */}
          <div className="min-w-0 @[700px]/pools:col-span-2 @[700px]/pools:flex @[700px]/pools:items-baseline @[700px]/pools:gap-2">
            <button type="button" onClick={onAll} className="block shrink-0 truncate text-left text-[13px] font-semibold text-theme-text-primary hover:underline">{others ? `All ${formatCount(poolCount)} pools` : 'All nodes'} →</button>
            {allNodesLine && (
              <Tooltip content={allNodesLine} wrapperClassName="block min-w-0">
                <div className="num truncate text-[11px] tabular-nums text-theme-text-tertiary">{allNodesLine}</div>
              </Tooltip>
            )}
          </div>
          <span className="@[700px]/pools:hidden" />
          <MiniMeter request={cpu} floor={cpuFloor} usage={cpuUse} amounts={cpuAmounts} requestUnknown={requestUnknown} />
          <MiniMeter request={memory} floor={memoryFloor} usage={memoryUse} amounts={memoryAmounts} requestUnknown={requestUnknown} />
        </div>
      </div>
      <div className="mt-1 flex flex-wrap items-center gap-x-3 gap-y-1 text-[11px] text-theme-text-tertiary">
        {info && <NotesChip notes={[info]} />}
        <NotesChip notes={notes} />
        {waiting && (
          <button type="button" onClick={onWaiting} className="flex items-center gap-1.5 text-left text-xs hover:underline">
            <span className="h-1.5 w-1.5 shrink-0 rounded-full bg-amber-500" />
            <span className="text-amber-600 dark:text-amber-400">{waiting}</span>
          </button>
        )}
        <span className="ml-auto flex flex-wrap items-center gap-x-3 gap-y-1">
          {/* A key only for marks that are drawn. */}
          {anyRequest && <span className="inline-flex items-center gap-1"><span className="h-2.5 w-3 rounded-sm bg-sky-500/70" />requested</span>}
          {anyUse && <span className="inline-flex items-center gap-1"><span className="h-3 w-[2px] rounded bg-theme-text-primary" />in use</span>}
          {tileStates.map((st) => <Legend key={st} tile={STATE_TILE[st]} hideNarrow={!narrowTileStates.includes(st)} label={STATE_LABEL[st]} />)}
        </span>
      </div>
    </div>
  )
}

/** The pools past the table's rows, as one row that opens the node list. */
function OtherPoolsRow({ others, onAll }: { others: OtherPools; onAll: () => void }) {
  const healthy = others.unhealthy !== undefined ? others.nodes - others.unhealthy : undefined
  return (
    <div className="col-span-4 grid grid-cols-subgrid items-center gap-x-2 py-0.5 @[440px]/pools:gap-x-4 @[700px]/pools:py-1">
      <Tooltip
        content={
          <div className="max-w-xs space-y-1 text-left">
            <div>{others.names.join(', ')}{others.exact ? '' : ', …'}</div>
            <div className="text-theme-text-tertiary">{others.exact ? 'Summed from these pools.' : 'The cluster total minus the pools shown above.'}</div>
          </div>
        }
        wrapperClassName="!block min-w-0"
      >
        <button type="button" onClick={onAll} className="block truncate text-left text-[13px] font-medium text-theme-text-primary hover:underline">{formatCount(others.count)} more pools →</button>
      </Tooltip>
      <span className="num whitespace-nowrap text-xs tabular-nums text-theme-text-secondary">
        {healthy !== undefined && others.unhealthy ? <><span className={TONE_TEXT[others.down ? 'crit' : 'warn']}>{formatCount(healthy)}</span><span className="text-theme-text-tertiary">/{formatCount(others.nodes)}</span></> : formatCount(others.nodes)}
      </span>
      <MiniMeter request={others.cpu.percent} floor={others.cpu.floor} usage={others.cpu.usage} amounts={others.cpu.amounts} />
      <MiniMeter request={others.memory.percent} floor={others.memory.floor} usage={others.memory.usage} amounts={others.memory.amounts} />
    </div>
  )
}

/** A gap in the pool figures, and what to do about it when there's something to do. */
type DataNote = { text: string; detail?: string }

// Allocatable sums extended resources across every node, where one key like
// nvidia.com/gpu may span whole cards, MIG slices or time-sliced shares; only
// node labels (the GPUs page) tell them apart. So Home names the kind of
// accelerator and never prints a sum. The resource keys are on hover.
export function acceleratorSummaryNote(entries: { key: string; isGpu: boolean }[], certainty: string | undefined): DataNote | undefined {
  if (!entries.length) return undefined
  const allGpu = entries.every((e) => e.isGpu)
  const prefix = certainty && certainty !== 'exact' ? '≥ ' : ''
  const names = [...new Set(entries.map((e) => acceleratorTypeName(e.key)))]
  const text = names.length === 1 ? `${names[0]} ${allGpu ? 'GPUs' : 'accelerators'}` : `${prefix}${names.length} ${allGpu ? 'GPU types' : 'accelerator types'}`
  const keys = entries.map((e) => e.key).join(', ')
  return { text, detail: prefix ? `${keys}. Some Nodes couldn’t be read, so there may be other types.` : keys }
}

function acceleratorTypeName(key: string): string {
  if (key.endsWith('.shared')) return 'Shared'
  if (key.startsWith('nvidia.com/mig-')) return 'MIG'
  if (key === 'nvidia.com/vgpu') return 'Virtual'
  if (key.startsWith('aws.amazon.com/neuron')) return 'AWS Neuron'
  if (key === 'google.com/tpu') return 'TPU'
  if (key === 'habana.ai/gaudi') return 'Gaudi'
  const domain = key.split('/')[0]
  if (domain === 'nvidia.com') return 'NVIDIA'
  if (domain === 'amd.com') return 'AMD'
  if (domain === 'gpu.intel.com') return 'Intel'
  return domain
}

function metricsServerHint(platform: string): string {
  const p = platform.toLowerCase()
  if (p.includes('minikube')) return 'Turn it on with: minikube addons enable metrics-server'
  if (p.includes('gke') || p.includes('aks')) return 'metrics-server usually comes installed here; check whether it was turned off or removed.'
  return 'Install it with: kubectl apply -f https://github.com/kubernetes-sigs/metrics-server/releases/latest/download/components.yaml'
}

/** Capacity's notes as one chip: a single note reads in full, several collapse to a count, each listed in its tooltip. */
function NotesChip({ notes }: { notes: DataNote[] }) {
  if (!notes.length) return null
  const chip = 'inline-flex min-w-0 items-center gap-1 rounded border border-dashed border-theme-text-tertiary/50 px-1.5 py-px text-[11px] text-theme-text-secondary'
  if (notes.length === 1) {
    const [note] = notes
    const body = (
      <span tabIndex={note.detail ? 0 : undefined} className={clsx(chip, note.detail && 'focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent')}>
        <Info className="h-3 w-3 shrink-0" aria-hidden />
        <span className="truncate">{note.text}</span>
        {note.detail && <span className="sr-only">. {note.detail}</span>}
      </span>
    )
    // Only a note with something to add gets a tooltip; repeating the text would add nothing.
    return note.detail ? <Tooltip content={<span className="break-all">{note.detail}</span>} wrapperClassName="min-w-0">{body}</Tooltip> : body
  }
  return (
    <Tooltip content={<ul className="space-y-1 text-left">{notes.map((n) => <li key={n.text}>{n.text}{n.detail && <div className="break-all text-theme-text-tertiary">{n.detail}</div>}</li>)}</ul>} wrapperClassName="min-w-0">
      {/* Focusable so the notes reach keyboard users; its name carries every note for screen readers. */}
      <span
        tabIndex={0}
        aria-label={notes.map((n) => (n.detail ? `${n.text}. ${n.detail}` : n.text)).join('. ')}
        className={clsx(chip, 'focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent')}
      >
        <Info className="h-3 w-3 shrink-0" aria-hidden />
        <span className="truncate">{`${notes.length} gaps in this data`}</span>
      </span>
    </Tooltip>
  )
}

type OtherSide = { percent?: number; usage?: number; floor?: boolean; amounts: Amounts }
type OtherPools = { count: number; names: string[]; nodes: number; unhealthy?: number; down: boolean; exact: boolean; cpu: OtherSide; memory: OtherSide }

/**
 * The pools a capped table doesn't show, as one row. Up to the server's list
 * (its first pools only) they are summed; past it, the rest is the cluster
 * total minus the pools shown, so the figures still cover every pool. A
 * difference of lower bounds bounds nothing, so those requests read unknown.
 */
function otherPools({ shown, listed, poolCount, requestedByPool, clusterRequests, metrics, inUseFloor, totalNodes, totalUnhealthy, totalDown }: {
  shown: DashboardNodePool[]
  listed: DashboardNodePool[]
  poolCount: number
  requestedByPool: Map<string, PoolRequests>
  clusterRequests?: PoolRequests
  metrics?: DashboardResponse['metrics']
  /** Some node isn't reporting usage, cluster-wide. */
  inUseFloor: boolean
  totalNodes: number
  totalUnhealthy?: number
  totalDown: number
}): OtherPools {
  const hidden = listed.filter((p) => !shown.includes(p))
  const exact = listed.length >= poolCount
  // Undefined when any pool lacks the figure: a partial sum would read as the whole.
  const sum = (ps: DashboardNodePool[], f: (p: DashboardNodePool) => number | undefined) =>
    ps.reduce<number | undefined>((acc, p) => { const v = f(p); return acc === undefined || v === undefined ? undefined : acc + v }, 0)
  const usageGap = (p: DashboardNodePool) => !!p.usageUnreportedNodes || !!p.usageMissingNodes
  const side = (unit: 'cpu' | 'memory'): OtherSide => {
    const alloc = (p: DashboardNodePool) => requestedByPool.get(p.id)?.[unit]?.allocatable ?? (unit === 'cpu' ? p.cpuAllocatableMillis : p.memoryAllocatableMiB)
    const req = (p: DashboardNodePool) => requestedByPool.get(p.id)?.[unit]?.requested
    const use = (p: DashboardNodePool) => (unit === 'cpu' ? p.cpuUsageMillis : p.memoryUsageMiB)
    const reqFloor = (ps: DashboardNodePool[]) => ps.some((p) => requestedByPool.get(p.id)?.[unit]?.floor)
    let a: number | undefined, r: number | undefined, u: number | undefined, floor = false, useFloor = false
    if (exact) {
      a = sum(hidden, alloc); r = sum(hidden, req); u = sum(hidden, use)
      floor = reqFloor(hidden)
      useFloor = hidden.some(usageGap)
    } else {
      const mm = unit === 'cpu' ? metrics?.cpu : metrics?.memory
      const totalAlloc = clusterRequests?.[unit]?.allocatable ?? mm?.capacityMillis
      const totalUse = metrics?.usageAvailable ? mm?.usageMillis : undefined
      const sa = sum(shown, alloc), sr = sum(shown, req), su = sum(shown, use)
      const bounded = !!clusterRequests?.[unit]?.floor || reqFloor(shown)
      const totalReq = bounded ? undefined : clusterRequests?.[unit]?.requested
      a = totalAlloc !== undefined && sa !== undefined ? totalAlloc - sa : undefined
      r = totalReq !== undefined && sr !== undefined ? totalReq - sr : undefined
      u = totalUse !== undefined && su !== undefined && !inUseFloor ? totalUse - su : undefined
      // The totals and the shown pools come from different polls; a remainder
      // below zero means they disagree, not that the other pools are empty.
      if (a !== undefined && a <= 0) a = r = u = undefined
      if (r !== undefined && r < 0) r = undefined
      if (u !== undefined && u < 0) u = undefined
    }
    return {
      percent: a && r !== undefined ? (floor ? Math.floor : Math.round)((r / a) * 100) : undefined,
      usage: a && u !== undefined ? (u / a) * 100 : undefined,
      floor,
      amounts: { unit, requested: r, total: a, inUse: u, floor, inUseFloor: useFloor },
    }
  }
  return {
    count: poolCount - shown.length,
    names: hidden.map((p) => p.name),
    nodes: exact ? hidden.reduce((n, p) => n + p.counts.total, 0) : totalNodes - shown.reduce((n, p) => n + p.counts.total, 0),
    unhealthy: exact ? hidden.reduce((n, p) => n + (p.unhealthy ?? 0), 0) : totalUnhealthy !== undefined ? totalUnhealthy - shown.reduce((n, p) => n + (p.unhealthy ?? 0), 0) : undefined,
    down: exact ? hidden.some((p) => nodesDown(p.counts) > 0) : totalDown > shown.reduce((n, p) => n + nodesDown(p.counts), 0),
    exact,
    cpu: side('cpu'),
    memory: side('memory'),
  }
}
