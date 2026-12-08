/**
 * MOCK — GPU overview redesign (UX review, not for merge).
 *
 * Order follows what most GPU users can actually get from the Kubernetes API,
 * with GPU activity as an optional layer on top:
 *   1. Posture: one sentence + per-class allocation (the original ledger:
 *      sharing, nodes, requested vs allocatable in each class's own unit,
 *      issue count, click through to Devices), physical inventory.
 *   2. Needs attention: faults and waiting demand inline, worst first, with
 *      the scheduler's / Kueue's own words; Issues and Capacity stay one click away.
 *   3. Who holds GPUs: workloads or namespaces, ranked.
 *   4. Nodes: collapsed by default.
 * Scope line, freshness, coverage notices and telemetry status are kept.
 *
 * Open with /gpus?mock=redesign. `mockData=demo` swaps the live lab data for a
 * hand-written fleet; `mockTelemetry=on` adds the (simulated) activity layer.
 * The real API has no utilization yet, only a telemetry status.
 */
import { useMemo, useState, type ReactNode } from 'react'
import { useSearchParams } from 'react-router-dom'
import { clsx } from 'clsx'
import { ArrowRight, ChevronRight, Clock, ExternalLink, Info } from 'lucide-react'
import {
  Badge,
  Collapse,
  CollapseChevron,
  StatusDot,
  Tooltip,
  formatUpdatedAgo,
  useDisclosure,
} from '@skyhook-io/k8s-ui'
import {
  useGPUDevices,
  useGPUWorkloads,
  type AcceleratorSharingMode,
  type AttentionSeverity,
  type GPUWorkspaceResponse,
  type PhysicalGPUInventory,
} from '../../api/gpus'
import type { SelectedResource } from '../../types'
import { issuesPathForSubject } from '../../utils/page-links'
import { Notice, ScreenBody } from '../workspace/layout'
import { coverageLabel } from '../workspace/coverage'
import { useWorkspaceNavigate } from '../workspace/useWorkspaceNavigate'
import { gpusDevicesPath, gpusWorkloadsPath } from './routes'
import { PhysicalInventorySummary, SharingBadge, issueSeverityToTone } from './shared'

// ── view model ──────────────────────────────────────────────────────────────

const LOW_BELOW = 10 // % utilization under which a held GPU counts as low activity

interface MockUser {
  id: string
  ref?: SelectedResource
  kind: string
  name: string
  namespace: string
  product: string
  gpus: number
  util: number // 0–100, simulated
  lowFor?: string
}

interface MockIssue {
  id: string
  severity: AttentionSeverity
  kind: string
  group?: string
  namespace?: string
  name: string
  title: string
  category: 'device' | 'workload'
}

interface MockWaiting {
  id: string
  ref?: SelectedResource
  kind: string
  name: string
  namespace: string
  product: string
  gpus: number
  perPod: number
  waitingFor?: string
  evidence: string // scheduler / Kueue message, verbatim
  note?: string // short derived fact
  hint?: string // activity layer only
  severity?: AttentionSeverity
  issues: MockIssue[]
}

interface MockGPU {
  user?: string
  util?: number
  fault?: string
}

interface MockNode {
  name: string
  product: string
  gpus: MockGPU[]
}

interface MockClass {
  id: string
  product: string
  family: 'gpu' | 'other_accelerator'
  sharing: AcceleratorSharingMode
  sharingFactor?: number
  migProfile?: string
  resourceKey: string
  unitLabel: string
  nodes: number
  allocatable: number
  requested: number
  attention: number
  singleNodeName?: string
}

interface MockModel {
  source: 'lab' | 'demo'
  classes: MockClass[]
  nodes: MockNode[]
  users: MockUser[]
  waiting: MockWaiting[]
  faults: MockIssue[] // attention items not folded into a waiting row
  attentionTotal: number
  physical: PhysicalGPUInventory
  workloadsTotal: number
  telemetryDetail?: string
}

/** Whole, exclusive GPUs feed the headline; MIG / shared / other accelerators keep their own units. */
function countsAsWholeGPU(c: MockClass) {
  return c.family === 'gpu' && c.sharing === 'exclusive'
}

function shortProduct(product?: string): string {
  if (!product) return 'GPU'
  const m = product.match(/H200|H100|B200|A100|A10G|L40S|L4|T4|V100|Inferentia2|Trainium/i)
  return m ? m[0].replace(/^(.)/, (c) => c.toUpperCase()) : product.replace(/^NVIDIA[- ]/i, '')
}

const SIM_UTIL = [93, 4, 72, 41, 0, 86, 58, 2]
function simulatedUtil(name: string): number {
  let h = 0
  for (const ch of name) h = (h * 31 + ch.charCodeAt(0)) >>> 0
  return SIM_UTIL[h % SIM_UTIL.length]
}

function isLow(util?: number) {
  return util !== undefined && util < LOW_BELOW
}

const SEVERITY_RANK: Record<AttentionSeverity, number> = { critical: 0, warning: 1 }
function worse(a?: AttentionSeverity, b?: AttentionSeverity): AttentionSeverity | undefined {
  if (a === 'critical' || b === 'critical') return 'critical'
  return a ?? b
}

/** Fill node GPU slots with users, in order. */
function placeUsers(nodes: MockNode[], placements: { user: MockUser; node: string; count: number }[]) {
  for (const { user, node, count } of placements) {
    const n = nodes.find((x) => x.name === node)
    if (!n) continue
    let left = count
    n.gpus.forEach((g, i) => {
      if (left > 0 && !g.user && !g.fault) {
        const jitter = ((i * 7) % 11) - 5
        g.user = user.name
        // Jitter never crosses the low-activity line, so tiles agree with the workload row.
        g.util = user.util < LOW_BELOW ? user.util : Math.max(LOW_BELOW, Math.min(100, user.util + jitter))
        left--
      }
    })
  }
}

/** Activity layer: name low-activity holders on a node where a waiting pod doesn't fit. No "would fit" claim. */
function lowActivityHint(nodes: MockNode[], w: MockWaiting): string | undefined {
  for (const n of nodes) {
    if (shortProduct(n.product) !== shortProduct(w.product)) continue
    const free = n.gpus.filter((g) => !g.user && !g.fault).length
    const holders = new Set<string>()
    let low = 0
    n.gpus.forEach((g) => {
      if (g.user && isLow(g.util)) {
        holders.add(g.user)
        low++
      }
    })
    if (free < w.perPod && free + low >= w.perPod) {
      const short = shortProduct(w.product)
      return `${n.name} has ${low} low-activity ${short}${low === 1 ? '' : 's'}, held by ${[...holders].join(', ')}.`
    }
  }
  return undefined
}

/** Fold attention items about a waiting workload (or its Pods) into that row. */
function foldIssues(waiting: MockWaiting[], issues: MockIssue[]): MockIssue[] {
  const rest: MockIssue[] = []
  for (const issue of issues) {
    const w = waiting.find(
      (x) => x.namespace === (issue.namespace ?? '') && (issue.name === x.name || issue.name.startsWith(`${x.name}-`)),
    )
    if (w) {
      w.issues.push(issue)
      w.severity = worse(w.severity, issue.severity)
    } else rest.push(issue)
  }
  return rest
}

function buildLabModel(
  data: GPUWorkspaceResponse,
  workloads: ReturnType<typeof useGPUWorkloads>['data'],
  devices: ReturnType<typeof useGPUDevices>['data'],
): MockModel {
  const classes: MockClass[] = data.classes.map((c) => ({
    id: c.id,
    product: c.product,
    family: c.family,
    sharing: c.sharing,
    sharingFactor: c.sharingFactor,
    migProfile: c.migProfile,
    resourceKey: c.resourceKey,
    unitLabel: c.unitLabel,
    nodes: c.nodes.value ?? 0,
    allocatable: c.allocatable.value ?? 0,
    requested: c.requested.value ?? 0,
    attention: c.attentionCount,
    singleNodeName: c.singleNodeName,
  }))
  const wholeClassIds = new Set(classes.filter(countsAsWholeGPU).map((c) => c.id))
  const nodes: MockNode[] = (devices?.items ?? [])
    .filter((d) => wholeClassIds.has(d.classId))
    .map((d) => ({
      name: d.nodeName,
      product: d.product,
      gpus: Array.from({ length: d.allocatable.value ?? 0 }, () => ({})),
    }))
  const users: MockUser[] = []
  const placements: { user: MockUser; node: string; count: number }[] = []
  const waiting: MockWaiting[] = []
  const fallbackProduct = classes.find(countsAsWholeGPU)?.product

  for (const row of workloads?.items ?? []) {
    const qty = row.requests.reduce((a, r) => a + r.quantity, 0)
    const product = row.requests.find((r) => r.product)?.product ?? fallbackProduct ?? ''
    const ref: SelectedResource = {
      kind: row.ref.kind,
      group: row.ref.group,
      namespace: row.ref.namespace ?? '',
      name: row.ref.name,
    }
    const perPod = row.podCount > 0 ? qty / row.podCount : qty
    if (row.runningPods > 0) {
      const gpus = perPod * row.runningPods
      const util = simulatedUtil(row.ref.name)
      const user: MockUser = {
        id: row.id,
        ref,
        kind: row.ref.kind,
        name: row.ref.name,
        namespace: row.ref.namespace ?? '',
        product,
        gpus,
        util,
        lowFor: isLow(util) ? '41m' : undefined,
      }
      users.push(user)
      if (row.nodes[0]) placements.push({ user, node: row.nodes[0], count: gpus })
    }
    if (row.pendingPods > 0) {
      waiting.push({
        id: row.id,
        ref,
        kind: row.ref.kind,
        name: row.ref.name,
        namespace: row.ref.namespace ?? '',
        product,
        gpus: perPod * row.pendingPods,
        perPod,
        evidence: '',
        issues: [],
      })
    }
  }

  placeUsers(nodes, placements)
  const faults = foldIssues(
    waiting,
    data.attention.map((a) => ({
      id: `${a.id}/${a.kind}/${a.name}`,
      severity: a.severity,
      kind: a.kind,
      group: a.group,
      namespace: a.namespace,
      name: a.name,
      title: a.title,
      category: a.category,
    })),
  )
  for (const w of waiting) {
    const podIssue = w.issues.find((i) => i.kind === 'Pod') ?? w.issues[0]
    w.evidence = podIssue ? `Scheduler: ${podIssue.title}` : 'Pending; no scheduler event yet.'
    w.hint = lowActivityHint(nodes, w)
  }
  return {
    source: 'lab',
    classes,
    nodes,
    users,
    waiting,
    faults,
    attentionTotal: data.attentionTotal,
    physical: data.physicalInventory,
    workloadsTotal: data.workloadsInScope?.total ?? users.length + waiting.length,
    telemetryDetail: data.telemetry?.detail,
  }
}

function buildDemoModel(): MockModel {
  const mk = (name: string, product: string, n: number): MockNode => ({
    name,
    product,
    gpus: Array.from({ length: n }, () => ({})),
  })
  const H = 'NVIDIA H100 80GB HBM3'
  const A = 'NVIDIA A100-SXM4-80GB'
  const L = 'NVIDIA L4'
  const nodes = [
    mk('h100-pool-7f2a', H, 8),
    mk('h100-pool-9c41', H, 8),
    mk('h100-pool-b3d8', H, 8),
    mk('h100-pool-e610', H, 8),
    mk('a100-pool-21ab', A, 8),
    mk('a100-pool-5e9c', A, 8),
    mk('l4-pool-0d1', L, 4),
    mk('l4-pool-3a7', L, 4),
    mk('l4-pool-6b2', L, 4),
    mk('l4-pool-8c9', L, 4),
    mk('l4-pool-a44', L, 4),
    mk('l4-pool-f10', L, 4),
  ]
  nodes.find((n) => n.name === 'h100-pool-e610')!.gpus[7].fault = 'XID 79: fell off the bus'
  const u = (
    name: string,
    kind: string,
    namespace: string,
    product: string,
    gpus: number,
    util: number,
    lowFor?: string,
  ): MockUser => ({ id: `${namespace}/${name}`, kind, name, namespace, product, gpus, util, lowFor })
  const users = [
    u('llama3-finetune', 'PyTorchJob', 'ml-training', H, 16, 93),
    u('vllm-chat', 'Deployment', 'inference', H, 8, 47),
    u('vllm-code', 'Deployment', 'inference', H, 4, 71),
    u('recsys-train', 'Job', 'ml-training', A, 8, 81),
    u('eval-nightly', 'Job', 'ml-eval', A, 4, 0, '6h'),
    u('notebook-tuning', 'Notebook', 'research', A, 1, 0, '3d'),
    u('notebook-eval', 'Notebook', 'research', A, 1, 2, '19h'),
    u('embeddings', 'Deployment', 'inference', L, 8, 64),
    u('whisper-asr', 'Deployment', 'inference', L, 4, 12),
    u('reranker', 'Deployment', 'inference', L, 2, 55),
  ]
  const by = (n: string) => users.find((x) => x.name === n)!
  placeUsers(nodes, [
    { user: by('llama3-finetune'), node: 'h100-pool-7f2a', count: 8 },
    { user: by('llama3-finetune'), node: 'h100-pool-9c41', count: 8 },
    { user: by('vllm-chat'), node: 'h100-pool-b3d8', count: 8 },
    { user: by('vllm-code'), node: 'h100-pool-e610', count: 4 },
    { user: by('recsys-train'), node: 'a100-pool-21ab', count: 8 },
    { user: by('eval-nightly'), node: 'a100-pool-5e9c', count: 4 },
    { user: by('notebook-tuning'), node: 'a100-pool-5e9c', count: 1 },
    { user: by('notebook-eval'), node: 'a100-pool-5e9c', count: 1 },
    { user: by('embeddings'), node: 'l4-pool-0d1', count: 4 },
    { user: by('embeddings'), node: 'l4-pool-3a7', count: 4 },
    { user: by('whisper-asr'), node: 'l4-pool-6b2', count: 4 },
    { user: by('reranker'), node: 'l4-pool-8c9', count: 2 },
  ])

  const waiting: MockWaiting[] = [
    {
      id: 'w1',
      kind: 'PyTorchJob',
      name: 'llama3-70b-pretrain',
      namespace: 'ml-training',
      product: H,
      gpus: 16,
      perPod: 8,
      waitingFor: '2h 14m',
      evidence: 'Scheduler: 0/13 nodes are available: 4 Insufficient nvidia.com/gpu, 9 node(s) didn\'t match Pod\'s node affinity/selector.',
      issues: [],
    },
    {
      id: 'w2',
      kind: 'Job',
      name: 'sdxl-batch',
      namespace: 'ml-batch',
      product: A,
      gpus: 4,
      perPod: 4,
      waitingFor: '47m',
      evidence: 'Scheduler: 0/13 nodes are available: 2 Insufficient nvidia.com/gpu, 11 node(s) didn\'t match Pod\'s node affinity/selector.',
      issues: [],
    },
    {
      id: 'w3',
      kind: 'Kueue Workload',
      name: 'fraud-model-train',
      namespace: 'risk',
      product: L,
      gpus: 2,
      perPod: 2,
      waitingFor: '1h 05m',
      evidence: 'Kueue: insufficient unused quota for nvidia.com/gpu in flavor l4 (ClusterQueue team-risk, 8 of 8 used).',
      note: '10 L4s are unallocated; the queue quota is the limit.',
      issues: [],
    },
  ]
  for (const w of waiting) w.hint = lowActivityHint(nodes, w)

  const faults = foldIssues(waiting, [
    { id: 'i1', severity: 'warning', kind: 'Pod', namespace: 'ml-training', name: 'llama3-70b-pretrain-master-0', title: 'Unschedulable', category: 'workload' },
    { id: 'i2', severity: 'warning', kind: 'Pod', namespace: 'ml-batch', name: 'sdxl-batch-7xk2q', title: 'Unschedulable', category: 'workload' },
    { id: 'i3', severity: 'critical', kind: 'Node', name: 'h100-pool-e610', title: 'GPU 7 fell off the bus (XID 79)', category: 'device' },
    { id: 'i4', severity: 'warning', kind: 'Deployment', group: 'apps', namespace: 'inference', name: 'whisper-asr', title: '1 of 2 replicas restarting: CUDA out of memory', category: 'workload' },
    { id: 'i5', severity: 'warning', kind: 'DaemonSet', group: 'apps', namespace: 'gpu-operator', name: 'nvidia-device-plugin', title: 'Not ready on l4-pool-a44', category: 'device' },
  ])

  const classes: MockClass[] = [
    { id: 'h100', product: H, family: 'gpu', sharing: 'exclusive', resourceKey: 'nvidia.com/gpu', unitLabel: 'GPUs', nodes: 4, allocatable: 32, requested: 28, attention: 2 },
    { id: 'a100', product: A, family: 'gpu', sharing: 'exclusive', resourceKey: 'nvidia.com/gpu', unitLabel: 'GPUs', nodes: 2, allocatable: 16, requested: 14, attention: 1 },
    { id: 'l4', product: L, family: 'gpu', sharing: 'exclusive', resourceKey: 'nvidia.com/gpu', unitLabel: 'GPUs', nodes: 6, allocatable: 24, requested: 14, attention: 2 },
    { id: 'a100-mig', product: A, family: 'gpu', sharing: 'mig', migProfile: '1g.10gb', resourceKey: 'nvidia.com/mig-1g.10gb', unitLabel: 'slices', nodes: 1, allocatable: 14, requested: 9, attention: 0 },
    { id: 'inf2', product: 'AWS Inferentia2', family: 'other_accelerator', sharing: 'exclusive', resourceKey: 'aws.amazon.com/neuroncore', unitLabel: 'NeuronCores', nodes: 2, allocatable: 16, requested: 12, attention: 0 },
  ]

  return {
    source: 'demo',
    classes,
    nodes,
    users,
    waiting,
    faults,
    attentionTotal: 6,
    physical: { total: { value: 74, certainty: 'exact' }, provableNodes: 13, observedGpuNodes: 13 },
    workloadsTotal: users.length + waiting.length,
  }
}

// ── posture numbers (cluster-wide class data, so the namespace picker can't inflate supply) ──

interface Posture {
  total: number
  requested: number
  busy: number
  low: number
  unallocated: number
  wanted: number
}

function postureFor(classes: MockClass[], nodes: MockNode[], waiting: MockWaiting[]): Posture {
  const total = classes.reduce((a, c) => a + c.allocatable, 0)
  const requested = classes.reduce((a, c) => a + c.requested, 0)
  const products = new Set(classes.map((c) => shortProduct(c.product)))
  let low = 0
  for (const n of nodes) {
    if (!products.has(shortProduct(n.product))) continue
    for (const g of n.gpus) if (g.user && isLow(g.util)) low++
  }
  low = Math.min(low, requested)
  const wanted = waiting.filter((w) => products.has(shortProduct(w.product))).reduce((a, w) => a + w.gpus, 0)
  return { total, requested, busy: requested - low, low, unallocated: Math.max(0, total - requested), wanted }
}

// ── component ───────────────────────────────────────────────────────────────

export interface GPUOverviewMockProps {
  data: GPUWorkspaceResponse
  dataUpdatedAt: number
  namespaces: string[]
  onInspect: (resource: SelectedResource) => void
}

export function GPUOverviewMock({ data, dataUpdatedAt, namespaces, onInspect }: GPUOverviewMockProps) {
  const [params, setParams] = useSearchParams()
  const navigate = useWorkspaceNavigate()
  const source = params.get('mockData') === 'demo' ? 'demo' : 'lab'
  const activity = params.get('mockTelemetry') === 'on'
  const setParam = (key: string, value: string | null) => {
    const next = new URLSearchParams(params)
    if (value === null) next.delete(key)
    else next.set(key, value)
    setParams(next, { replace: true })
  }

  const workloadsQuery = useGPUWorkloads({ namespaces, limit: 200 })
  const devicesQuery = useGPUDevices({ limit: 200 })

  const model = useMemo(
    () => (source === 'demo' ? buildDemoModel() : buildLabModel(data, workloadsQuery.data, devicesQuery.data)),
    [source, data, workloadsQuery.data, devicesQuery.data],
  )
  const isLab = model.source === 'lab'
  const inspect = isLab ? onInspect : undefined

  const wholeClasses = model.classes.filter(countsAsWholeGPU)
  const ownUnitClasses = model.classes.filter((c) => !countsAsWholeGPU(c))
  const p = postureFor(wholeClasses, model.nodes, model.waiting)
  const nodesDenied = isLab && data.coverage.nodes?.state === 'denied'
  const podsLimited = isLab && (data.coverage.pods?.state === 'partial' || data.coverage.pods?.state === 'denied')
  const scopeLabel = namespaces.length > 0 ? namespaces.join(', ') : 'all namespaces'

  const openClass = (c: MockClass) => {
    if (!isLab) return
    if (c.nodes === 1 && c.singleNodeName && !nodesDenied) {
      onInspect({ kind: 'Node', group: '', namespace: '', name: c.singleNodeName })
      return
    }
    navigate(gpusDevicesPath(c.id))
  }

  return (
    <ScreenBody>
      <MockBar
        source={source}
        activity={activity}
        onSource={(v) => setParam('mockData', v === 'demo' ? 'demo' : null)}
        onActivity={(v) => setParam('mockTelemetry', v ? 'on' : null)}
        onExit={() => {
          const next = new URLSearchParams(params)
          next.delete('mock')
          next.delete('mockData')
          next.delete('mockTelemetry')
          setParams(next, { replace: true })
        }}
      />

      {/* 1 · Posture: the answer first, scope and freshness quiet on the right */}
      <div className="flex flex-wrap items-end justify-between gap-3 pt-1">
        <div>
          <h1 className="text-xl font-semibold text-theme-text-primary">GPUs</h1>
          <p className="mt-1.5 text-[15px] text-theme-text-secondary">
            <Headline p={p} activity={activity} whole={ownUnitClasses.some((c) => c.family === 'gpu')} />
          </p>
        </div>
        <div className="flex items-center gap-3 text-xs text-theme-text-tertiary">
          <Tooltip content="Devices are always cluster-wide. Workloads follow the namespace picker.">
            <span>
              Workloads: <span className="text-theme-text-secondary">{scopeLabel}</span>
              {data.forcedNamespace ? ` · pinned to ${data.forcedNamespace}` : ''}
            </span>
          </Tooltip>
          {dataUpdatedAt > 0 && <span>Updated {formatUpdatedAgo(Date.now() - dataUpdatedAt)}</span>}
        </div>
      </div>

      {nodesDenied && (
        <Notice>You can't list Nodes, so cluster GPU supply is unknown. Showing requests from Pods you can read.</Notice>
      )}
      {!nodesDenied && podsLimited && (
        <Notice>Pod visibility is limited ({coverageLabel(data.coverage.pods)}), so requested counts are lower bounds.</Notice>
      )}
      {isLab && model.classes.length === 0 && (
        <Notice>GPU demand was detected, but no node advertises allocatable GPUs.</Notice>
      )}

      <section className="rounded-xl border border-theme-border bg-theme-surface px-3 py-3">
        <div className="space-y-0.5">
          {wholeClasses.map((c) => {
            const pn = model.nodes.filter((n) => n.product === c.product)
            const pw = model.waiting.filter((w) => shortProduct(w.product) === shortProduct(c.product))
            return (
              <ClassRow key={c.id} c={c} onOpen={isLab ? () => openClass(c) : undefined}>
                <FleetBar p={postureFor([c], pn, pw)} activity={activity} />
              </ClassRow>
            )
          })}
        </div>

        {ownUnitClasses.length > 0 && (
          <div className="mt-3 border-t border-theme-border-subtle pt-2">
            <Tooltip content="MIG slices, shared GPUs and non-GPU accelerators are counted in their own units and never added to GPU totals.">
              <div className="mb-0.5 px-2 text-xs font-medium text-theme-text-tertiary">In their own units</div>
            </Tooltip>
            <div className="space-y-0.5">
              {ownUnitClasses.map((c) => (
                <ClassRow key={c.id} c={c} onOpen={isLab ? () => openClass(c) : undefined}>
                  <SimpleBar used={c.requested} total={c.allocatable} />
                </ClassRow>
              ))}
            </div>
          </div>
        )}

        <div className="mt-3 flex flex-wrap items-center justify-between gap-2 border-t border-theme-border-subtle px-2 pt-3 text-sm">
          <div className="flex flex-wrap items-center gap-4">
            <PhysicalInventorySummary inventory={model.physical} />
            {!activity && (
              <span className="inline-flex items-center gap-1.5 text-xs text-theme-text-tertiary">
                <Info className="h-3.5 w-3.5 shrink-0" />
                <Tooltip content={model.telemetryDetail ?? 'Radar reads GPU activity from NVIDIA DCGM Exporter through Prometheus.'}>
                  <span>GPU activity not connected</span>
                </Tooltip>
                <button type="button" className="font-medium text-accent hover:underline">
                  Set up
                </button>
              </span>
            )}
          </div>
          <LinkButton onClick={() => navigate(gpusDevicesPath())}>All devices</LinkButton>
        </div>
      </section>

      {/* 2 · Needs attention, then 3 · who holds GPUs */}
      <div className="grid items-start gap-5 min-[1180px]:grid-cols-[minmax(0,1fr)_minmax(0,1fr)]">
        <NeedsAttention
          model={model}
          activity={activity}
          onInspect={inspect}
          onOpenIssues={(i) =>
            navigate(
              issuesPathForSubject(
                { kind: i.kind, group: i.group, namespace: i.namespace ?? '', name: i.name },
                namespaces.length > 0 ? namespaces.join(',') : undefined,
              ),
            )
          }
          onOpenCapacity={data.capacityAccessible ? () => navigate('/capacity') : undefined}
        />
        <WhoHolds
          users={model.users}
          activity={activity}
          onInspect={inspect}
          allLink={<LinkButton onClick={() => navigate(gpusWorkloadsPath())}>All {model.workloadsTotal}</LinkButton>}
        />
      </div>

      {/* 4 · Nodes, collapsed */}
      <NodeMap nodes={model.nodes} activity={activity} onInspectNode={isLab ? onInspect : undefined} />
    </ScreenBody>
  )
}

const WANTED_HATCH =
  'bg-violet-400/70 [background-image:repeating-linear-gradient(45deg,transparent_0_4px,rgba(255,255,255,.4)_4px_7px)]'

function Swatch({ className }: { className: string }) {
  return <span aria-hidden className={clsx('mr-1 inline-block h-2.5 w-2.5 rounded-sm align-[-1px]', className)} />
}

/** The sentence doubles as the legend for every bar below it. */
function Headline({ p, activity, whole }: { p: Posture; activity: boolean; whole: boolean }) {
  const parts: ReactNode[] = [
    <b key="t" className="text-theme-text-primary">
      {p.total} {whole ? 'whole GPUs' : 'GPUs'}
    </b>,
  ]
  if (activity) {
    parts.push(
      <span key="b">
        <Swatch className="bg-emerald-500" />
        {p.busy} busy
      </span>,
    )
    if (p.low > 0)
      parts.push(
        <Tooltip key="l" content={`Held by a workload but under ${LOW_BELOW}% activity.`}>
          <span className="font-medium text-amber-700 dark:text-amber-300">
            <Swatch className="bg-amber-400" />
            {p.low} low activity
          </span>
        </Tooltip>,
      )
  } else {
    parts.push(
      <span key="r">
        <Swatch className="bg-sky-500" />
        {p.requested} requested
      </span>,
    )
  }
  parts.push(
    <Tooltip key="u" content="Not requested by any Pod. Could still be unusable: cordoned, faulty, or split across nodes.">
      <span>
        <Swatch className="border border-theme-text-tertiary/60" />
        {p.unallocated} unallocated
      </span>
    </Tooltip>,
  )
  if (p.wanted > 0)
    parts.push(
      <span key="w" className="font-medium text-violet-700 dark:text-violet-300">
        <Swatch className={WANTED_HATCH} />
        {p.wanted} more wanted
      </span>,
    )
  return (
    <>
      {parts.map((part, i) => (
        <span key={i}>
          {i > 0 && <span className="mx-2 text-theme-text-tertiary">·</span>}
          {part}
        </span>
      ))}
    </>
  )
}

/** One row of the accelerator-class ledger: identity · sharing · nodes · bar · requested/allocatable · issues. */
function ClassRow({ c, onOpen, children }: { c: MockClass; onOpen?: () => void; children: ReactNode }) {
  return (
    <button
      type="button"
      disabled={!onOpen}
      onClick={onOpen}
      className={clsx(
        'group grid w-full grid-cols-[minmax(0,230px)_1fr_170px_16px] items-center gap-4 rounded-lg px-2 py-2 text-left',
        onOpen && 'hover:bg-theme-hover',
      )}
    >
      <div className="flex min-w-0 items-center gap-2">
        <Tooltip content={`${c.product} · ${c.resourceKey}`}>
          <span className="truncate text-sm font-medium text-theme-text-primary">{shortProduct(c.product)}</span>
        </Tooltip>
        {c.sharing !== 'exclusive' && (
          <SharingBadge sharing={c.sharing} sharingFactor={c.sharingFactor} migProfile={c.migProfile} />
        )}
        <span className="shrink-0 text-xs text-theme-text-tertiary">
          {c.nodes} node{c.nodes === 1 ? '' : 's'}
        </span>
      </div>
      {children}
      <div className="flex items-center justify-end gap-2 text-sm tabular-nums text-theme-text-secondary">
        <Tooltip content={`${c.requested} requested of ${c.allocatable} allocatable ${c.unitLabel}`}>
          <span>
            {c.requested}/{c.allocatable} <span className="text-xs text-theme-text-tertiary">{c.unitLabel}</span>
          </span>
        </Tooltip>
        {c.attention > 0 && (
          <Tooltip content={`${c.attention} open issue${c.attention === 1 ? '' : 's'} on this class`}>
            <span>
              <Badge severity="warning" size="sm">
                {c.attention}
              </Badge>
            </span>
          </Tooltip>
        )}
      </div>
      <ChevronRight className={clsx('h-4 w-4 text-theme-text-tertiary', onOpen ? 'opacity-0 group-hover:opacity-100' : 'opacity-0')} />
    </button>
  )
}

function FleetBar({ p, activity }: { p: Posture; activity: boolean }) {
  // Wanted demand starts where requests end, so it only crosses the capacity edge
  // when demand really exceeds supply (a quota-blocked request stays inside the bar).
  // The part past the edge is capped so it can't swamp the bar; the row's count is exact.
  const past = Math.max(0, p.requested + p.wanted - p.total)
  const shownPast = Math.min(past, Math.max(1, p.total) * 0.6)
  const denom = Math.max(1, p.total + shownPast)
  const pct = (n: number) => `${(n / denom) * 100}%`
  return (
    <div className="relative h-3.5 w-full">
      <div className="absolute inset-y-0 left-0 overflow-hidden rounded-full bg-theme-elevated" style={{ width: pct(p.total) }} />
      {activity ? (
        <>
          <div className="absolute inset-y-0 left-0 rounded-l-full bg-emerald-500" style={{ width: pct(p.busy) }} />
          <div className="absolute inset-y-0 bg-amber-400" style={{ left: pct(p.busy), width: pct(p.low) }} />
        </>
      ) : (
        <div className="absolute inset-y-0 left-0 rounded-l-full bg-sky-500" style={{ width: pct(p.requested) }} />
      )}
      {p.wanted > 0 && (
        <Tooltip
          content={`${p.wanted} more requested but not placed`}
          wrapperClassName="absolute inset-y-0 block"
          wrapperStyle={{ left: pct(p.requested), width: pct(p.wanted - past + shownPast) }}
        >
          <div className={clsx('h-full w-full', shownPast > 0 && 'rounded-r-full', WANTED_HATCH)} />
        </Tooltip>
      )}
      {past > 0 && <div aria-hidden className="absolute -top-1 -bottom-1 w-px bg-theme-text-tertiary/70" style={{ left: pct(p.total) }} />}
    </div>
  )
}

function SimpleBar({ used, total }: { used: number; total: number }) {
  return (
    <div className="h-2 w-full overflow-hidden rounded-full bg-theme-elevated">
      <div className="h-full rounded-full bg-theme-text-tertiary/50" style={{ width: `${(used / Math.max(1, total)) * 100}%` }} />
    </div>
  )
}

function LinkButton({ onClick, children }: { onClick: () => void; children: ReactNode }) {
  return (
    <button type="button" onClick={onClick} className="inline-flex items-center gap-1 text-xs font-medium text-accent hover:underline">
      {children}
      <ArrowRight className="h-3 w-3" />
    </button>
  )
}

function SectionCard({ title, count, aside, children }: { title: string; count?: number; aside?: ReactNode; children: ReactNode }) {
  return (
    <section className="rounded-xl border border-theme-border bg-theme-surface">
      <header className="flex items-center justify-between gap-3 border-b border-theme-border px-4 py-3">
        <h2 className="flex items-center gap-2 text-sm font-semibold text-theme-text-primary">
          {title}
          {count !== undefined && count > 0 && <span className="text-xs font-normal text-theme-text-tertiary">{count}</span>}
        </h2>
        <div className="flex items-center gap-3">{aside}</div>
      </header>
      <div className="p-2">{children}</div>
    </section>
  )
}

function Segmented<T extends string>({ value, options, onChange }: { value: T; options: { value: T; label: string }[]; onChange: (v: T) => void }) {
  return (
    <div className="inline-flex rounded-md bg-theme-elevated p-0.5 text-xs">
      {options.map((o) => (
        <button
          key={o.value}
          type="button"
          onClick={() => onChange(o.value)}
          className={clsx(
            'rounded px-2 py-0.5 font-medium transition-colors',
            value === o.value ? 'bg-theme-surface text-theme-text-primary shadow-sm' : 'text-theme-text-tertiary hover:text-theme-text-secondary',
          )}
        >
          {o.label}
        </button>
      ))}
    </div>
  )
}

function SeverityDot({ severity }: { severity?: AttentionSeverity }) {
  if (!severity) return <span className="inline-block h-2 w-2 shrink-0" />
  return <StatusDot tone={issueSeverityToTone(severity)} size="sm" />
}

function SubHead({ children }: { children: ReactNode }) {
  return <div className="px-2 pb-1 pt-1 text-xs font-medium uppercase tracking-wide text-theme-text-tertiary">{children}</div>
}

function NeedsAttention({
  model,
  activity,
  onInspect,
  onOpenIssues,
  onOpenCapacity,
}: {
  model: MockModel
  activity: boolean
  onInspect?: (r: SelectedResource) => void
  onOpenIssues: (i: MockIssue) => void
  onOpenCapacity?: () => void
}) {
  const { waiting, faults } = model
  const worstOf = (sev: (AttentionSeverity | undefined)[]) =>
    sev.reduce<number>((a, s) => Math.min(a, s ? SEVERITY_RANK[s] : 2), 2)
  const groups = [
    { key: 'faults', rank: worstOf(faults.map((f) => f.severity)), show: faults.length > 0 },
    { key: 'waiting', rank: worstOf(waiting.map((w) => w.severity)), show: waiting.length > 0 },
  ]
    .filter((g) => g.show)
    .sort((a, b) => a.rank - b.rank)
  const sortedFaults = [...faults].sort((a, b) => SEVERITY_RANK[a.severity] - SEVERITY_RANK[b.severity])
  const faultRef = (i: MockIssue): SelectedResource => ({ kind: i.kind, group: i.group, namespace: i.namespace ?? '', name: i.name })

  return (
    <SectionCard
      title="Needs attention"
      count={model.attentionTotal}
      aside={onOpenCapacity ? <LinkButton onClick={onOpenCapacity}>Queues in Capacity</LinkButton> : undefined}
    >
      {groups.length === 0 ? (
        <p className="px-2 py-6 text-center text-sm text-theme-text-tertiary">Nothing needs attention. Every GPU request is placed.</p>
      ) : (
        <div className="space-y-3">
          {groups.map((g) =>
            g.key === 'faults' ? (
              <div key="faults">
                <SubHead>Faults</SubHead>
                <ul className="space-y-0.5">
                  {sortedFaults.map((i) => (
                    <li key={i.id} className={clsx('group flex items-start gap-2 rounded-lg px-2 py-2', onInspect && 'hover:bg-theme-hover')}>
                      <button type="button" disabled={!onInspect} onClick={() => onInspect?.(faultRef(i))} className="min-w-0 flex-1 text-left">
                        <div className="flex min-w-0 items-center gap-2">
                          <SeverityDot severity={i.severity} />
                          <span className="truncate text-sm font-medium text-theme-text-primary">{i.name}</span>
                          <span className="truncate text-xs text-theme-text-tertiary">
                            {i.kind}
                            {i.namespace ? ` · ${i.namespace}` : ''}
                          </span>
                        </div>
                        <p className="mt-0.5 pl-4 text-[13px] text-theme-text-secondary">{i.title}</p>
                      </button>
                      <OpenInIssues onClick={() => onOpenIssues(i)} name={i.name} />
                    </li>
                  ))}
                </ul>
              </div>
            ) : (
              <div key="waiting">
                <SubHead>Waiting for GPUs</SubHead>
                <ul className="space-y-0.5">
                  {waiting.map((w) => (
                    <li key={w.id} className={clsx('group flex items-start gap-2 rounded-lg px-2 py-2', onInspect && w.ref && 'hover:bg-theme-hover')}>
                      <button type="button" disabled={!(onInspect && w.ref)} onClick={() => w.ref && onInspect?.(w.ref)} className="min-w-0 flex-1 text-left">
                        <div className="flex items-baseline justify-between gap-3">
                          <div className="flex min-w-0 items-center gap-2">
                            <SeverityDot severity={w.severity} />
                            <span className="truncate text-sm font-medium text-theme-text-primary">{w.name}</span>
                            <span className="truncate text-xs text-theme-text-tertiary">
                              {w.kind} · {w.namespace}
                            </span>
                          </div>
                          <div className="flex shrink-0 items-center gap-2 text-sm tabular-nums">
                            <span className="font-medium text-violet-700 dark:text-violet-300">
                              {w.gpus} × {shortProduct(w.product)}
                            </span>
                            {w.waitingFor && (
                              <span className="inline-flex items-center gap-1 text-xs text-theme-text-tertiary">
                                <Clock className="h-3 w-3" />
                                {w.waitingFor}
                              </span>
                            )}
                          </div>
                        </div>
                        <Tooltip content={w.evidence} wrapperClassName="block min-w-0">
                          <p className="mt-0.5 truncate pl-4 text-[13px] text-theme-text-secondary">{w.evidence}</p>
                        </Tooltip>
                        {w.note && <p className="mt-0.5 pl-4 text-[13px] text-theme-text-secondary">{w.note}</p>}
                        {activity && w.hint && <p className="mt-0.5 pl-4 text-[13px] text-amber-700 dark:text-amber-300">{w.hint}</p>}
                      </button>
                      {w.issues[0] && <OpenInIssues onClick={() => onOpenIssues(w.issues[0])} name={w.name} />}
                    </li>
                  ))}
                </ul>
              </div>
            ),
          )}
        </div>
      )}
    </SectionCard>
  )
}

function OpenInIssues({ onClick, name }: { onClick: () => void; name: string }) {
  return (
    <Tooltip content="Open in Issues">
      <button
        type="button"
        onClick={onClick}
        aria-label={`Open ${name} in Issues`}
        className="mt-0.5 rounded p-1 text-theme-text-tertiary opacity-0 hover:text-theme-text-primary focus:opacity-100 group-hover:opacity-100"
      >
        <ExternalLink className="h-3.5 w-3.5" />
      </button>
    </Tooltip>
  )
}

function WhoHolds({
  users,
  activity,
  onInspect,
  allLink,
}: {
  users: MockUser[]
  activity: boolean
  onInspect?: (r: SelectedResource) => void
  allLink: ReactNode
}) {
  const [groupBy, setGroupBy] = useState<'workload' | 'namespace'>('workload')
  const rows = useMemo(() => {
    if (groupBy === 'workload') return [...users].sort((a, b) => b.gpus - a.gpus)
    const byNs = new Map<string, MockUser>()
    for (const u of users) {
      const cur = byNs.get(u.namespace)
      if (!cur) {
        byNs.set(u.namespace, { ...u, id: u.namespace, name: u.namespace, kind: 'Namespace', ref: undefined, lowFor: undefined })
      } else {
        const gpus = cur.gpus + u.gpus
        cur.util = Math.round((cur.util * cur.gpus + u.util * u.gpus) / gpus)
        cur.gpus = gpus
        if (shortProduct(cur.product) !== shortProduct(u.product)) cur.product = 'mixed'
      }
    }
    return [...byNs.values()].sort((a, b) => b.gpus - a.gpus)
  }, [users, groupBy])
  const max = Math.max(1, ...rows.map((r) => r.gpus))

  return (
    <SectionCard
      title="Who holds GPUs"
      aside={
        <>
          <Segmented
            value={groupBy}
            onChange={setGroupBy}
            options={[
              { value: 'workload', label: 'Workload' },
              { value: 'namespace', label: 'Namespace' },
            ]}
          />
          {allLink}
        </>
      }
    >
      {rows.length === 0 ? (
        <p className="px-2 py-6 text-center text-sm text-theme-text-tertiary">No workload holds a GPU right now.</p>
      ) : (
        <ul>
          {rows.slice(0, 8).map((r) => {
            const low = activity && isLow(r.util)
            const clickable = !!(onInspect && r.ref)
            return (
              <li key={r.id}>
                <button
                  type="button"
                  disabled={!clickable}
                  onClick={() => r.ref && onInspect?.(r.ref)}
                  className={clsx(
                    'grid w-full grid-cols-[minmax(0,170px)_1fr_auto] items-center gap-3 rounded-lg px-2 py-2 text-left',
                    clickable && 'hover:bg-theme-hover',
                  )}
                >
                  <div className="min-w-0">
                    <div className="truncate text-sm font-medium text-theme-text-primary">{r.name}</div>
                    <div className="truncate text-xs text-theme-text-tertiary">
                      {groupBy === 'workload' ? `${r.kind} · ${r.namespace}` : 'namespace'}
                    </div>
                  </div>
                  <div className="h-2.5 rounded-full bg-theme-elevated" style={{ width: `${(r.gpus / max) * 100}%`, minWidth: 12 }}>
                    {activity ? (
                      <div
                        className={clsx('h-full rounded-full', low ? 'bg-amber-400' : 'bg-emerald-500')}
                        style={{ width: low ? '100%' : `${Math.max(4, r.util)}%`, opacity: low ? 0.55 : 1 }}
                      />
                    ) : (
                      <div className="h-full rounded-full bg-sky-500" />
                    )}
                  </div>
                  <div className="flex items-center gap-2 whitespace-nowrap text-sm tabular-nums">
                    <span className="text-theme-text-secondary">
                      {r.gpus} × {r.product === 'mixed' ? 'GPU' : shortProduct(r.product)}
                    </span>
                    {activity &&
                      (low ? (
                        <span className="rounded-full bg-amber-100 px-2 py-0.5 text-xs font-medium text-amber-800 dark:bg-amber-950/60 dark:text-amber-300">
                          low{r.lowFor ? ` · ${r.lowFor}` : ''}
                        </span>
                      ) : (
                        <span className="w-10 text-right text-theme-text-tertiary">{r.util}%</span>
                      ))}
                  </div>
                </button>
              </li>
            )
          })}
        </ul>
      )}
    </SectionCard>
  )
}

function NodeMap({
  nodes,
  activity,
  onInspectNode,
}: {
  nodes: MockNode[]
  activity: boolean
  onInspectNode?: (r: SelectedResource) => void
}) {
  const [open, setOpen] = useState(false)
  const d = useDisclosure(open)
  const products = [...new Set(nodes.map((n) => n.product))]
  const hasFault = nodes.some((n) => n.gpus.some((g) => g.fault))
  return (
    <section className="rounded-xl border border-theme-border bg-theme-surface">
      <button
        type="button"
        {...d.buttonProps}
        onClick={() => setOpen((o) => !o)}
        className="flex w-full items-center justify-between gap-3 px-4 py-3 text-left"
      >
        <span className="flex items-center gap-2 text-sm font-semibold text-theme-text-primary">
          <CollapseChevron open={open} />
          Nodes
          <span className="text-xs font-normal text-theme-text-tertiary">{nodes.length}</span>
        </span>
        {open && (
          <span className="flex items-center gap-3 text-xs text-theme-text-tertiary">
            {activity ? (
              <>
                <Legend className="bg-emerald-500" label="Busy" />
                <Legend className="bg-amber-400" label="Low activity" />
              </>
            ) : (
              <Legend className="bg-sky-500" label="Requested" />
            )}
            <Legend className="border border-theme-text-tertiary/50" label="Unallocated" />
            {hasFault && <Legend className="border-2 border-red-500" label="Fault" />}
          </span>
        )}
      </button>
      <Collapse open={open} id={d.panelId} unmountOnExit>
        <div className="space-y-4 border-t border-theme-border px-4 py-3">
          {products.map((prod) => (
            <div key={prod}>
              <div className="mb-2 text-xs font-medium uppercase tracking-wide text-theme-text-tertiary">{shortProduct(prod)}</div>
              <div className="flex flex-wrap gap-x-6 gap-y-3">
                {nodes
                  .filter((n) => n.product === prod)
                  .map((n) => (
                    <div key={n.name}>
                      <button
                        type="button"
                        disabled={!onInspectNode}
                        onClick={() => onInspectNode?.({ kind: 'Node', namespace: '', name: n.name })}
                        className={clsx('mb-1 block max-w-[220px] truncate font-mono text-[11px] text-theme-text-tertiary', onInspectNode && 'hover:text-theme-text-primary')}
                      >
                        {n.name}
                      </button>
                      <div className="flex gap-1">
                        {n.gpus.map((g, i) => {
                          const low = activity && isLow(g.util)
                          const label = g.fault
                            ? `GPU ${i} · ${g.fault}`
                            : g.user
                              ? `GPU ${i} · ${g.user}${activity ? ` · ${g.util}%` : ''}`
                              : `GPU ${i} · unallocated`
                          return (
                            <Tooltip key={i} content={label}>
                              <div
                                className={clsx(
                                  'h-5 w-5 rounded',
                                  g.fault && 'border-2 border-red-500 bg-red-500/15',
                                  !g.fault && !g.user && 'border border-theme-text-tertiary/40',
                                  !g.fault && g.user && !activity && 'bg-sky-500',
                                  !g.fault && g.user && activity && (low ? 'bg-amber-400' : 'bg-emerald-500'),
                                )}
                                style={!g.fault && g.user && activity && !low ? { opacity: 0.35 + 0.65 * ((g.util ?? 0) / 100) } : undefined}
                              />
                            </Tooltip>
                          )
                        })}
                      </div>
                    </div>
                  ))}
              </div>
            </div>
          ))}
        </div>
      </Collapse>
    </section>
  )
}

function Legend({ className, label }: { className: string; label: string }) {
  return (
    <span className="inline-flex items-center gap-1">
      <span className={clsx('h-2.5 w-2.5 rounded-sm', className)} />
      {label}
    </span>
  )
}

function MockBar({
  source,
  activity,
  onSource,
  onActivity,
  onExit,
}: {
  source: 'lab' | 'demo'
  activity: boolean
  onSource: (v: 'lab' | 'demo') => void
  onActivity: (v: boolean) => void
  onExit: () => void
}) {
  return (
    <div className="flex flex-wrap items-center gap-3 rounded-lg border border-dashed border-violet-400/60 bg-violet-50/60 px-3 py-1.5 text-xs text-violet-900 dark:bg-violet-950/30 dark:text-violet-200">
      <span className="font-semibold uppercase tracking-wide">Mock · redesign</span>
      <span className="text-violet-700/80 dark:text-violet-300/80">Activity numbers are simulated</span>
      <div className="ml-auto flex flex-wrap items-center gap-3">
        <label className="flex items-center gap-1.5">
          Data
          <Segmented
            value={source}
            onChange={onSource}
            options={[
              { value: 'lab', label: 'Lab cluster' },
              { value: 'demo', label: 'Demo fleet' },
            ]}
          />
        </label>
        <label className="flex items-center gap-1.5">
          GPU activity
          <Segmented
            value={activity ? 'on' : 'off'}
            onChange={(v) => onActivity(v === 'on')}
            options={[
              { value: 'off', label: 'None (most clusters)' },
              { value: 'on', label: 'DCGM connected' },
            ]}
          />
        </label>
        <button type="button" onClick={onExit} className="font-medium underline-offset-2 hover:underline">
          View current page
        </button>
      </div>
    </div>
  )
}
