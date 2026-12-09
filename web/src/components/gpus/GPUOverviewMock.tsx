/**
 * MOCK: GPU overview redesign (UX review, not for merge).
 *
 * Built from what the Kubernetes API can tell about any GPU cluster, with GPU
 * activity as an optional layer on top:
 *   1. Posture: one sentence, then one row per accelerator class: requested vs
 *      allocatable in the class's own unit, the largest free block on one
 *      schedulable node (can the next Pod fit?), and units the device plugin
 *      marked unhealthy. A footer covers physical inventory, the GPU software
 *      DaemonSets and the activity status.
 *   2. Needs attention: faults (including unhealthy GPUs and GPU software that
 *      isn't ready) and waiting demand, worst first, in the scheduler's or Kueue's
 *      own words, with how long each has waited and why it doesn't fit.
 *   3. Who holds GPUs: workloads or namespaces, ranked, with how long they've held them.
 *   4. Nodes: collapsed by default.
 *
 * Open with /gpus?mock=redesign.
 *   - Lab cluster (default): live API data only, nothing simulated.
 *   - `mockData=demo`: a hand-written fleet. It also previews features the API
 *     can't serve yet; each one carries a "Mock data · needs …" badge.
 *   - `mockTelemetry=on` (demo only): the GPU activity layer.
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
  formatDuration,
  formatUpdatedAgo,
  useDisclosure,
  type StatusTone,
} from '@skyhook-io/k8s-ui'
import {
  useGPUDevices,
  useGPUWorkloads,
  type AcceleratorSharingMode,
  type AttentionSeverity,
  type CountFact,
  type GPUStackComponent,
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

const IDLE_BELOW = 10 // % GPU activity under which a held GPU counts as idle…
const IDLE_WINDOW = '1h' // …when it stays there for at least this long
const UNHEALTHY_TILE = 'Marked unhealthy by the device plugin'
const OTHER_HOLDER = 'Pods outside the selected namespaces'

interface MockUser {
  id: string
  ref?: SelectedResource
  kind: string
  name: string
  namespace: string
  classId?: string
  product: string
  unit?: string // set for classes counted in their own unit (MIG slices, shares)
  gpus: number
  since?: number // epoch ms: when it started holding its accelerators
  util?: number // activity layer (demo only), 0–100
  idleFor?: string // activity layer (demo only)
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
  classId?: string // unset when more than one class could serve it
  resourceKey?: string
  product: string
  gpus: number
  perPod: number
  since?: number // epoch ms: when the longest-waiting Pod started waiting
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
  classId: string
  product: string
  gpus: MockGPU[] // one tile per unit of capacity; unhealthy units carry `fault`
  requested: number | null
  free: number | null // unallocated healthy units; null when unknown
  unhealthy: number | null // capacity − allocatable; null when unknown
  schedulable: boolean // Ready and not cordoned
  blocked?: 'not ready' | 'cordoned'
}

/** Can the next Pod fit? Free units per node, not per class. */
interface Fit {
  largest: number // largest free block on one schedulable node
  largestNode?: string
  emptyNodes: number // schedulable nodes with every healthy unit free
  stranded: number // free units on cordoned or not-ready nodes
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
  nodes: number | null
  allocatable: number | null // null when Nodes can't be read
  requested: number | null
  requestedAtLeast: boolean // Pod visibility is partial, so requested is a lower bound
  unhealthy: number | null
  fit: Fit | null
  attention: number
  singleNodeName?: string
}

/** Demo-only preview: Kueue ClusterQueue usage against quota (needs #3134). */
interface MockQuota {
  queue: string
  namespaces: string
  classId: string
  product: string
  admitted: number
  quota: number
  waiting: number
  note?: string
}

/** Demo-only preview: GPU-hours per day (needs history collection). */
interface MockDay {
  label: string
  allocated: number
  active: number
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
  stack?: GPUStackComponent[] | null // undefined: older API; null: DaemonSets unreadable
  telemetryDetail?: string
  quotas?: MockQuota[]
  history?: MockDay[]
}

/**
 * GPUs that feed the headline: exclusive ones, and ones whose sharing Radar can't
 * see (common: the device plugin config isn't readable), which the headline then
 * calls "GPUs" rather than "whole GPUs". MIG / time-sliced / other accelerators
 * keep their own units.
 */
function countsAsWholeGPU(c: MockClass) {
  return c.family === 'gpu' && (c.sharing === 'exclusive' || c.sharing === 'unknown')
}

function shortProduct(product?: string): string {
  if (!product) return 'GPU'
  const m = product.match(/H200|H100|B200|A100|A10G|L40S|L4|T4|V100|Inferentia2|Trainium/i)
  return m ? m[0].replace(/^(.)/, (c) => c.toUpperCase()) : product.replace(/^NVIDIA[- ]/i, '')
}

function plural(n: number, word: string) {
  return `${n} ${word}${n === 1 ? '' : 's'}`
}

/** "47m", "2h 14m", "3d 4h": minutes are enough under an hour. */
function formatWait(ms: number) {
  return formatDuration(ms, ms >= 3_600_000)
}

function exact(f?: CountFact): number | null {
  return f && f.certainty === 'exact' ? f.value : null
}

function parseTime(iso?: string): number | undefined {
  if (!iso) return undefined
  const t = Date.parse(iso)
  return Number.isNaN(t) ? undefined : t
}

function isIdle(util?: number) {
  return util !== undefined && util < IDLE_BELOW
}

const SEVERITY_RANK: Record<AttentionSeverity, number> = { critical: 0, warning: 1 }
function worse(a?: AttentionSeverity, b?: AttentionSeverity): AttentionSeverity | undefined {
  if (a === 'critical' || b === 'critical') return 'critical'
  return a ?? b
}

/** Fill node GPU tiles with holders, in order. Unhealthy tiles stay empty. */
function placeUsers(nodes: MockNode[], placements: { user: MockUser; node: string; count: number }[]) {
  for (const { user, node, count } of placements) {
    const n = nodes.find((x) => x.name === node && x.classId === user.classId)
    if (!n) continue
    let left = count
    n.gpus.forEach((g, i) => {
      if (left > 0 && !g.user && !g.fault) {
        g.user = user.name
        if (user.util !== undefined) {
          // Jitter never crosses the idle line, so tiles agree with the workload row.
          const jitter = ((i * 7) % 11) - 5
          g.util = user.util < IDLE_BELOW ? user.util : Math.max(IDLE_BELOW, Math.min(100, user.util + jitter))
        }
        left--
      }
    })
  }
}

function fitFor(classId: string, nodes: MockNode[]): Fit | null {
  const own = nodes.filter((n) => n.classId === classId)
  if (own.length === 0 || own.some((n) => n.free === null)) return null
  const fit: Fit = { largest: 0, emptyNodes: 0, stranded: 0 }
  for (const n of own) {
    const free = n.free ?? 0
    if (!n.schedulable) {
      fit.stranded += free
      continue
    }
    if (free > fit.largest) {
      fit.largest = free
      fit.largestNode = n.name
    }
    if (free > 0 && n.requested === 0) fit.emptyNodes++
  }
  return fit
}

function sumKnown(values: (number | null)[]): number | null {
  return values.some((v) => v === null) ? null : values.reduce<number>((a, v) => a + (v ?? 0), 0)
}

/** Why a waiting Pod can or can't fit, from free units per node. Skipped when a note already explains it. */
function fitNote(w: MockWaiting, c: MockClass | undefined): string | undefined {
  if (!c?.fit || c.allocatable === null || c.requested === null) return undefined
  const unit = countsAsWholeGPU(c) ? `${shortProduct(c.product)}s` : c.unitLabel
  const unallocated = Math.max(0, c.allocatable - c.requested)
  if (w.perPod <= c.fit.largest && c.fit.largestNode) {
    return `${c.fit.largestNode} has ${c.fit.largest} ${unit} free, enough by count for one Pod; the scheduler's reason above says what else it needs.`
  }
  if (unallocated >= w.perPod) {
    return `${unallocated} ${unit} are unallocated, but at most ${c.fit.largest} on one schedulable node, and each Pod needs ${w.perPod}.`
  }
  return undefined
}

/** Activity layer: name idle holders on a node where a waiting Pod doesn't fit. No "would fit" claim. */
function idleHint(nodes: MockNode[], w: MockWaiting): string | undefined {
  for (const n of nodes) {
    if (n.classId !== w.classId || !n.schedulable) continue
    const free = n.gpus.filter((g) => !g.user && !g.fault).length
    const holders = new Set<string>()
    let idle = 0
    n.gpus.forEach((g) => {
      if (g.user && isIdle(g.util)) {
        holders.add(g.user)
        idle++
      }
    })
    if (free < w.perPod && free + idle >= w.perPod) {
      return `${n.name} has ${plural(idle, `idle ${shortProduct(w.product)}`)}, held by ${[...holders].join(', ')}.`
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

/**
 * Faults the API doesn't raise as issues yet, derived from the same data:
 * units the device plugin marked unhealthy, and GPU software DaemonSets that
 * aren't ready everywhere. Warnings, not critical: capacity is reduced, nothing
 * running is known to be broken.
 */
function deriveHealthFaults(nodes: MockNode[], classes: MockClass[], stack: GPUStackComponent[] | null | undefined, known: MockIssue[]): MockIssue[] {
  const out: MockIssue[] = []
  for (const n of nodes) {
    if (!n.unhealthy) continue
    const c = classes.find((x) => x.id === n.classId)
    const unit = c && !countsAsWholeGPU(c) ? c.unitLabel : `${shortProduct(n.product)} GPU${n.unhealthy === 1 ? '' : 's'}`
    out.push({
      id: `unhealthy/${n.name}/${n.classId}`,
      severity: 'warning',
      kind: 'Node',
      name: n.name,
      title: `${n.unhealthy} ${unit} marked unhealthy by the device plugin, so no Pod can use ${n.unhealthy === 1 ? 'it' : 'them'}.`,
      category: 'device',
    })
  }
  for (const s of stack ?? []) {
    if (s.ready >= s.desired || s.daemonSets.length === 0) continue
    if (known.some((i) => i.kind === 'DaemonSet' && s.daemonSets.some((d) => d.name === i.name && d.namespace === (i.namespace ?? '')))) continue
    const ds = s.daemonSets[0]
    out.push({
      id: `stack/${s.key}`,
      severity: 'warning',
      kind: 'DaemonSet',
      group: 'apps',
      namespace: ds.namespace,
      name: ds.name,
      title: `${s.label}: ${s.ready} of ${s.desired} Pods ready${s.daemonSets.length > 1 ? ` across ${s.daemonSets.length} DaemonSets` : ''}.`,
      category: 'device',
    })
  }
  return out
}

function buildLabModel(
  data: GPUWorkspaceResponse,
  workloads: ReturnType<typeof useGPUWorkloads>['data'],
  devices: ReturnType<typeof useGPUDevices>['data'],
  scoped: boolean,
): MockModel {
  // Free units per node need every device row; a truncated page leaves fit unknown.
  const devicesComplete = !!devices && !devices.hasMore
  const nodes: MockNode[] = (devices?.items ?? []).map((d) => {
    const allocatable = exact(d.allocatable)
    const capacity = exact(d.capacity)
    const requested = exact(d.requested)
    const unhealthy = allocatable !== null && capacity !== null ? Math.max(0, capacity - allocatable) : null
    const healthy = allocatable ?? 0
    return {
      name: d.nodeName,
      classId: d.classId,
      product: d.product,
      gpus: Array.from({ length: healthy + (unhealthy ?? 0) }, (_, i): MockGPU => (i < healthy ? {} : { fault: UNHEALTHY_TILE })),
      requested,
      free: devicesComplete && allocatable !== null && requested !== null ? Math.max(0, allocatable - requested) : null,
      unhealthy,
      schedulable: d.nodeReady !== false && !d.unschedulable,
      blocked: d.nodeReady === false ? 'not ready' : d.unschedulable ? 'cordoned' : undefined,
    }
  })

  const classes: MockClass[] = data.classes.map((c) => {
    const own = nodes.filter((n) => n.classId === c.id)
    return {
      id: c.id,
      product: c.product,
      family: c.family,
      sharing: c.sharing,
      sharingFactor: c.sharingFactor,
      migProfile: c.migProfile,
      resourceKey: c.resourceKey,
      unitLabel: c.unitLabel,
      nodes: c.nodes.value,
      allocatable: exact(c.allocatable),
      requested: c.requested.value,
      requestedAtLeast: c.requested.certainty === 'lower_bound',
      unhealthy: devicesComplete && own.length > 0 ? sumKnown(own.map((n) => n.unhealthy)) : null,
      fit: devicesComplete ? fitFor(c.id, nodes) : null,
      attention: c.attentionCount,
      singleNodeName: c.singleNodeName,
    }
  })

  const users: MockUser[] = []
  const byNode = new Map<string, { user: MockUser; count: number }[]>()
  const waiting: MockWaiting[] = []
  // An unplaced Pod has no class yet; name one only when its resource key allows exactly one.
  const onlyClassFor = (resourceKey?: string) => {
    const matches = classes.filter((c) => c.resourceKey === resourceKey)
    return matches.length === 1 ? matches[0].id : undefined
  }

  for (const row of workloads?.items ?? []) {
    const qty = row.requests.reduce((a, r) => a + r.quantity, 0)
    const classId = row.requests.find((r) => r.classId)?.classId ?? onlyClassFor(row.requests[0]?.resourceKey)
    const cls = classes.find((c) => c.id === classId)
    const product = row.requests.find((r) => r.product)?.product ?? cls?.product ?? ''
    const unit = cls && !countsAsWholeGPU(cls) ? cls.unitLabel : undefined
    const ref: SelectedResource = {
      kind: row.ref.kind,
      group: row.ref.group,
      namespace: row.ref.namespace ?? '',
      name: row.ref.name,
    }
    const perPod = row.podCount > 0 ? qty / row.podCount : qty
    // Older APIs lack the per-phase sums; fall back to an even split across Pods.
    const waitingPods = row.waitingPods ?? row.pendingPods
    const waitingUnits = row.waitingUnits ?? perPod * row.pendingPods
    if (row.runningPods > 0) {
      const gpus = row.heldUnits ?? perPod * row.runningPods
      const user: MockUser = {
        id: row.id,
        ref,
        kind: row.ref.kind,
        name: row.ref.name,
        namespace: row.ref.namespace ?? '',
        classId,
        product,
        unit,
        gpus,
        since: parseTime(row.runningSince),
      }
      users.push(user)
      // Per-node counts aren't in the workloads API: estimate an even spread, then cap
      // each node at what the devices API says is requested there. Tiles only, never fit.
      for (const node of row.nodes) {
        const list = byNode.get(node) ?? []
        list.push({ user, count: Math.ceil(gpus / row.nodes.length) })
        byNode.set(node, list)
      }
    }
    if (waitingPods > 0 && waitingUnits > 0) {
      waiting.push({
        id: row.id,
        ref,
        kind: row.ref.kind,
        name: row.ref.name,
        namespace: row.ref.namespace ?? '',
        classId,
        resourceKey: row.requests[0]?.resourceKey,
        product,
        gpus: waitingUnits,
        perPod: waitingUnits / waitingPods,
        since: parseTime(row.waitingSince),
        evidence: '',
        issues: [],
      })
    }
  }

  for (const n of nodes) {
    let left = n.requested ?? Number.POSITIVE_INFINITY
    const capped = (byNode.get(n.name) ?? [])
      .filter((p) => p.user.classId === n.classId)
      .map((p) => {
        const count = Math.min(p.count, left)
        left -= count
        return { user: p.user, node: n.name, count }
      })
    placeUsers(nodes, capped)
    // Devices are cluster-wide, workloads follow the namespace picker: the rest of
    // what's requested on this node belongs to Pods this view doesn't list.
    for (const g of n.gpus) {
      if (!(left > 0) || left === Number.POSITIVE_INFINITY) break
      if (!g.user && !g.fault) {
        g.user = scoped ? OTHER_HOLDER : 'other Pods'
        left--
      }
    }
  }

  const apiIssues: MockIssue[] = data.attention.map((a) => ({
    id: `${a.id}/${a.kind}/${a.name}`,
    severity: a.severity,
    kind: a.kind,
    group: a.group,
    namespace: a.namespace,
    name: a.name,
    title: a.title,
    category: a.category,
  }))
  const derived = deriveHealthFaults(nodes, classes, data.stack, apiIssues)
  const faults = foldIssues(waiting, [...apiIssues, ...derived])
  for (const w of waiting) {
    const podIssue = w.issues.find((i) => i.kind === 'Pod') ?? w.issues[0]
    w.evidence = podIssue ? `Scheduler: ${podIssue.title}` : 'Pending; no scheduler event yet.'
    w.note = fitNote(w, classes.find((c) => c.id === w.classId))
  }
  return {
    source: 'lab',
    classes,
    nodes,
    users,
    waiting,
    faults,
    attentionTotal: data.attentionTotal + derived.length,
    physical: data.physicalInventory,
    workloadsTotal: data.workloadsInScope?.total ?? users.length + waiting.length,
    stack: data.stack,
    telemetryDetail: data.telemetry?.detail,
  }
}

function buildDemoModel(activity: boolean): MockModel {
  const now = Date.now()
  const ago = (h: number, m = 0) => now - (h * 60 + m) * 60_000
  const mk = (name: string, classId: string, product: string, capacity: number, unhealthy = 0, schedulable = true): MockNode => ({
    name,
    classId,
    product,
    gpus: Array.from({ length: capacity }, (_, i): MockGPU => (i >= capacity - unhealthy ? { fault: UNHEALTHY_TILE } : {})),
    requested: 0,
    free: null,
    unhealthy,
    schedulable,
  })
  const H = 'NVIDIA H100 80GB HBM3'
  const A = 'NVIDIA A100-SXM4-80GB'
  const L = 'NVIDIA L4'
  const nodes = [
    mk('h100-pool-7f2a', 'h100', H, 8),
    mk('h100-pool-9c41', 'h100', H, 8),
    mk('h100-pool-b3d8', 'h100', H, 8),
    mk('h100-pool-e610', 'h100', H, 8, 1),
    mk('a100-pool-21ab', 'a100', A, 8),
    mk('a100-pool-5e9c', 'a100', A, 8),
    mk('l4-pool-0d1', 'l4', L, 4),
    mk('l4-pool-3a7', 'l4', L, 4),
    mk('l4-pool-6b2', 'l4', L, 4),
    mk('l4-pool-8c9', 'l4', L, 4),
    // The device plugin Pod on this node isn't ready, so kubelet reports all 4 unhealthy.
    mk('l4-pool-a44', 'l4', L, 4, 4),
    mk('l4-pool-f10', 'l4', L, 4),
  ]
  const u = (
    name: string,
    kind: string,
    namespace: string,
    classId: string,
    product: string,
    gpus: number,
    since: number,
    util: number,
    idleFor?: string,
  ): MockUser => ({
    id: `${namespace}/${name}`,
    kind,
    name,
    namespace,
    classId,
    product,
    gpus,
    since,
    ...(activity ? { util, idleFor } : {}),
  })
  const users = [
    u('llama3-finetune', 'PyTorchJob', 'ml-training', 'h100', H, 16, ago(31), 93),
    u('vllm-chat', 'Deployment', 'inference', 'h100', H, 8, ago(24 * 12), 47),
    u('vllm-code', 'Deployment', 'inference', 'h100', H, 4, ago(24 * 5), 71),
    u('recsys-train', 'Job', 'ml-training', 'a100', A, 6, ago(9), 81),
    u('eval-nightly', 'Job', 'ml-eval', 'a100', A, 4, ago(7), 0, '6h'),
    u('notebook-tuning', 'Notebook', 'research', 'a100', A, 1, ago(24 * 3, 4), 0, '3d'),
    u('notebook-eval', 'Notebook', 'research', 'a100', A, 1, ago(26), 2, '19h'),
    u('embeddings', 'Deployment', 'inference', 'l4', L, 8, ago(24 * 20), 64),
    u('whisper-asr', 'Deployment', 'inference', 'l4', L, 4, ago(24 * 2), 12),
    u('risk-scoring', 'Deployment', 'risk', 'l4', L, 2, ago(24 * 6), 55),
  ]
  const by = (n: string) => users.find((x) => x.name === n)!
  placeUsers(nodes, [
    { user: by('llama3-finetune'), node: 'h100-pool-7f2a', count: 8 },
    { user: by('llama3-finetune'), node: 'h100-pool-9c41', count: 8 },
    { user: by('vllm-chat'), node: 'h100-pool-b3d8', count: 8 },
    { user: by('vllm-code'), node: 'h100-pool-e610', count: 4 },
    { user: by('recsys-train'), node: 'a100-pool-21ab', count: 6 },
    { user: by('eval-nightly'), node: 'a100-pool-5e9c', count: 4 },
    { user: by('notebook-tuning'), node: 'a100-pool-5e9c', count: 1 },
    { user: by('notebook-eval'), node: 'a100-pool-5e9c', count: 1 },
    { user: by('embeddings'), node: 'l4-pool-0d1', count: 4 },
    { user: by('embeddings'), node: 'l4-pool-3a7', count: 4 },
    { user: by('whisper-asr'), node: 'l4-pool-6b2', count: 4 },
    { user: by('risk-scoring'), node: 'l4-pool-8c9', count: 2 },
  ])
  for (const n of nodes) {
    n.requested = n.gpus.filter((g) => g.user).length
    n.free = n.gpus.filter((g) => !g.user && !g.fault).length
  }

  const classOf = (id: string, product: string): MockClass => {
    const own = nodes.filter((n) => n.classId === id)
    const allocatable = own.reduce((a, n) => a + n.gpus.length - (n.unhealthy ?? 0), 0)
    return {
      id,
      product,
      family: 'gpu',
      sharing: 'exclusive',
      resourceKey: 'nvidia.com/gpu',
      unitLabel: 'GPUs',
      nodes: own.length,
      allocatable,
      requested: own.reduce((a, n) => a + (n.requested ?? 0), 0),
      requestedAtLeast: false,
      unhealthy: own.reduce((a, n) => a + (n.unhealthy ?? 0), 0),
      fit: fitFor(id, nodes),
      attention: 0,
    }
  }
  const classes: MockClass[] = [
    { ...classOf('h100', H), attention: 2 },
    { ...classOf('a100', A), attention: 1 },
    { ...classOf('l4', L), attention: 2 },
    {
      id: 'a100-mig',
      product: A,
      family: 'gpu',
      sharing: 'mig',
      migProfile: '1g.10gb',
      resourceKey: 'nvidia.com/mig-1g.10gb',
      unitLabel: 'slices',
      nodes: 1,
      allocatable: 14,
      requested: 9,
      requestedAtLeast: false,
      unhealthy: 0,
      fit: { largest: 5, largestNode: 'a100-mig-pool-41c', emptyNodes: 0, stranded: 0 },
      attention: 0,
    },
    {
      id: 'inf2',
      product: 'AWS Inferentia2',
      family: 'other_accelerator',
      sharing: 'exclusive',
      resourceKey: 'aws.amazon.com/neuroncore',
      unitLabel: 'NeuronCores',
      nodes: 2,
      allocatable: 16,
      requested: 12,
      requestedAtLeast: false,
      unhealthy: 0,
      fit: { largest: 4, largestNode: 'inf2-pool-7d2', emptyNodes: 0, stranded: 0 },
      attention: 0,
    },
  ]

  const waiting: MockWaiting[] = [
    {
      id: 'w1',
      kind: 'PyTorchJob',
      name: 'llama3-70b-pretrain',
      namespace: 'ml-training',
      classId: 'h100',
      product: H,
      gpus: 16,
      perPod: 8,
      since: ago(2, 14),
      evidence: "Scheduler: 0/13 nodes are available: 4 Insufficient nvidia.com/gpu, 9 node(s) didn't match Pod's node affinity/selector.",
      issues: [],
    },
    {
      id: 'w2',
      kind: 'Job',
      name: 'sdxl-batch',
      namespace: 'ml-batch',
      classId: 'a100',
      product: A,
      gpus: 4,
      perPod: 4,
      since: ago(0, 47),
      evidence: "Scheduler: 0/13 nodes are available: 2 Insufficient nvidia.com/gpu, 11 node(s) didn't match Pod's node affinity/selector.",
      issues: [],
    },
    {
      id: 'w3',
      kind: 'Kueue Workload',
      name: 'fraud-model-train',
      namespace: 'risk',
      classId: 'l4',
      product: L,
      gpus: 2,
      perPod: 2,
      since: ago(1, 5),
      evidence: 'Kueue: insufficient unused quota for nvidia.com/gpu in flavor l4 (ClusterQueue team-risk, 2 of 2 used).',
      note: '6 L4s are unallocated; the team-risk queue quota is the limit, not the nodes.',
      issues: [],
    },
  ]

  const stack: GPUStackComponent[] = [
    { key: 'driver', label: 'Driver', desired: 13, ready: 13, daemonSets: [{ namespace: 'gpu-operator', name: 'nvidia-driver-daemonset' }] },
    { key: 'toolkit', label: 'Container toolkit', desired: 13, ready: 13, daemonSets: [{ namespace: 'gpu-operator', name: 'nvidia-container-toolkit-daemonset' }] },
    { key: 'devicePlugin', label: 'Device plugin', desired: 13, ready: 12, daemonSets: [{ namespace: 'gpu-operator', name: 'nvidia-device-plugin-daemonset' }] },
    { key: 'dcgmExporter', label: 'DCGM exporter', desired: 13, ready: 13, daemonSets: [{ namespace: 'gpu-operator', name: 'nvidia-dcgm-exporter' }] },
    { key: 'featureDiscovery', label: 'Feature discovery', desired: 13, ready: 13, daemonSets: [{ namespace: 'gpu-operator', name: 'gpu-feature-discovery' }] },
    { key: 'migManager', label: 'MIG manager', desired: 1, ready: 1, daemonSets: [{ namespace: 'gpu-operator', name: 'nvidia-mig-manager' }] },
  ]

  const apiIssues: MockIssue[] = [
    { id: 'i1', severity: 'warning', kind: 'Pod', namespace: 'ml-training', name: 'llama3-70b-pretrain-master-0', title: 'Unschedulable', category: 'workload' },
    { id: 'i2', severity: 'warning', kind: 'Pod', namespace: 'ml-batch', name: 'sdxl-batch-7xk2q', title: 'Unschedulable', category: 'workload' },
    { id: 'i4', severity: 'warning', kind: 'Deployment', group: 'apps', namespace: 'inference', name: 'whisper-asr', title: '1 of 2 replicas restarting: CUDA out of memory', category: 'workload' },
  ]
  const derived = deriveHealthFaults(nodes, classes, stack, apiIssues)
  const faults = foldIssues(waiting, [...apiIssues, ...derived])
  for (const w of waiting) {
    w.note ??= fitNote(w, classes.find((c) => c.id === w.classId))
    if (activity) w.hint = idleHint(nodes, w)
  }

  // GPU-hours per day, oldest first, ending today.
  const allocated = [1190, 1240, 1310, 1288, 1352, 1344, 1296]
  const activeShare = [0.64, 0.61, 0.66, 0.58, 0.6, 0.57, 0.55]
  const history: MockDay[] = allocated.map((a, i) => ({
    label: new Date(now - (6 - i) * 86_400_000).toLocaleDateString(undefined, { weekday: 'short' }),
    allocated: a,
    active: Math.round(a * activeShare[i]),
  }))

  return {
    source: 'demo',
    classes,
    nodes,
    users,
    waiting,
    faults,
    attentionTotal: apiIssues.length + derived.length,
    physical: { total: { value: 74, certainty: 'exact' }, provableNodes: 13, observedGpuNodes: 13 },
    workloadsTotal: users.length + waiting.length,
    stack,
    quotas: [
      { queue: 'team-training', namespaces: 'ml-training, ml-eval', classId: 'h100', product: H, admitted: 32, quota: 32, waiting: 0, note: '16 admitted but waiting for nodes' },
      { queue: 'team-training', namespaces: 'ml-training, ml-eval', classId: 'a100', product: A, admitted: 10, quota: 16, waiting: 0 },
      { queue: 'team-research', namespaces: 'research', classId: 'a100', product: A, admitted: 2, quota: 2, waiting: 0 },
      { queue: 'team-risk', namespaces: 'risk', classId: 'l4', product: L, admitted: 2, quota: 2, waiting: 1, note: 'fraud-model-train waiting for quota' },
    ],
    history,
  }
}

// ── posture numbers (cluster-wide class data, so the namespace picker can't inflate supply) ──

interface Posture {
  total: number | null // allocatable; null when Nodes can't be read
  requested: number | null // null when Pods can't be read
  requestedAtLeast: boolean // partial Pod visibility: requested is a floor, unallocated a ceiling
  active: number // activity layer
  idle: number // activity layer
  unallocated: number | null
  stranded: number // unallocated, but on cordoned or not-ready nodes
  largest: number | null // largest free block on one schedulable node
  unhealthy: number
  wanted: number
}

function postureFor(classes: MockClass[], nodes: MockNode[], waiting: MockWaiting[]): Posture {
  const ids = new Set(classes.map((c) => c.id))
  const total = sumKnown(classes.map((c) => c.allocatable))
  const requested = sumKnown(classes.map((c) => c.requested))
  let idle = 0
  for (const n of nodes) {
    if (!ids.has(n.classId)) continue
    for (const g of n.gpus) if (g.user && isIdle(g.util)) idle++
  }
  idle = Math.min(idle, requested ?? 0)
  const fits = classes.map((c) => c.fit)
  const largest = fits.length > 0 && fits.every(Boolean) ? Math.max(...fits.map((f) => f!.largest)) : null
  return {
    total,
    requested,
    requestedAtLeast: classes.some((c) => c.requestedAtLeast),
    active: (requested ?? 0) - idle,
    idle,
    unallocated: total === null || requested === null ? null : Math.max(0, total - requested),
    stranded: fits.reduce((a, f) => a + (f?.stranded ?? 0), 0),
    largest,
    unhealthy: classes.reduce((a, c) => a + (c.unhealthy ?? 0), 0),
    // A Pod no class can be pinned to yet still counts once, against the classes sharing its resource key.
    wanted: waiting
      .filter((w) => (w.classId ? ids.has(w.classId) : classes.some((c) => c.resourceKey === w.resourceKey)))
      .reduce((a, w) => a + w.gpus, 0),
  }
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
  // The lab cluster shows live data only; activity isn't in the API yet.
  const activity = source === 'demo' && params.get('mockTelemetry') === 'on'
  const setParam = (key: string, value: string | null) => {
    const next = new URLSearchParams(params)
    if (value === null) next.delete(key)
    else next.set(key, value)
    setParams(next, { replace: true })
  }

  const workloadsQuery = useGPUWorkloads({ namespaces, limit: 200 })
  const devicesQuery = useGPUDevices({ limit: 200 })

  const model = useMemo(
    () =>
      source === 'demo'
        ? buildDemoModel(activity)
        : buildLabModel(data, workloadsQuery.data, devicesQuery.data, namespaces.length > 0 || !!data.forcedNamespace),
    [source, activity, data, workloadsQuery.data, devicesQuery.data, namespaces.length],
  )
  const isLab = model.source === 'lab'
  const inspect = isLab ? onInspect : undefined

  const wholeClasses = model.classes.filter(countsAsWholeGPU)
  const ownUnitClasses = model.classes.filter((c) => !countsAsWholeGPU(c))
  const p = postureFor(wholeClasses, model.nodes, model.waiting)
  const nodesDenied = isLab && data.coverage.nodes?.state === 'denied'
  const podsLimited = isLab && (data.coverage.pods?.state === 'partial' || data.coverage.pods?.state === 'denied')
  const scopeLabel = namespaces.length > 0 ? namespaces.join(', ') : 'all namespaces'
  const wholeIds = new Set(wholeClasses.map((c) => c.id))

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
            <Headline
              p={p}
              activity={activity}
              noun={wholeClasses.some((c) => c.sharing === 'unknown') ? 'GPUs' : ownUnitClasses.some((c) => c.family === 'gpu') ? 'whole GPUs' : 'GPUs'}
              sharingUnknown={wholeClasses.some((c) => c.sharing === 'unknown')}
            />
          </p>
        </div>
        <div className="flex items-center gap-3 text-xs text-theme-text-tertiary">
          <Tooltip content="Devices are always cluster-wide. Workloads follow the namespace picker.">
            <span>
              Workloads: <span className="text-theme-text-secondary">{scopeLabel}</span>
              {data.forcedNamespace ? ` · pinned to ${data.forcedNamespace}` : ''}
            </span>
          </Tooltip>
          {isLab && dataUpdatedAt > 0 && <span>Updated {formatUpdatedAgo(Date.now() - dataUpdatedAt)}</span>}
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
        <ClassGridHeader />
        <div className="space-y-0.5">
          {wholeClasses.map((c) => (
            <ClassRow key={c.id} c={c} onOpen={isLab ? () => openClass(c) : undefined}>
              <FleetBar
                p={postureFor(
                  [c],
                  model.nodes,
                  model.waiting.filter((w) => w.classId === c.id),
                )}
                activity={activity}
              />
            </ClassRow>
          ))}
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

        <div className="mt-3 space-y-2 border-t border-theme-border-subtle px-2 pt-3 text-sm">
          <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2">
            <div className="flex flex-wrap items-center gap-x-5 gap-y-2">
              <PhysicalInventorySummary inventory={model.physical} />
              <StackLine stack={model.stack} partial={isLab && data.coverage.daemonSets?.state === 'partial'} onInspect={inspect} />
            </div>
            <LinkButton onClick={() => navigate(gpusDevicesPath())}>All devices</LinkButton>
          </div>
          <ActivityStatus model={model} activity={activity} />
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

      {/* Previews of data the API doesn't serve yet: demo fleet only */}
      {(model.quotas || model.history) && (
        <div className="grid items-start gap-5 min-[1180px]:grid-cols-[minmax(0,1fr)_minmax(0,1fr)]">
          {model.quotas && <TeamQuotas quotas={model.quotas} />}
          {model.history && <GPUHoursTrend days={model.history} activity={activity} />}
        </div>
      )}

      {/* 4 · Nodes, collapsed */}
      <NodeMap
        nodes={model.nodes.filter((n) => wholeIds.has(n.classId))}
        activity={activity}
        onInspectNode={isLab ? onInspect : undefined}
      />
    </ScreenBody>
  )
}

const WANTED_HATCH =
  'bg-violet-400/70 [background-image:repeating-linear-gradient(45deg,transparent_0_4px,rgba(255,255,255,.4)_4px_7px)]'

function Swatch({ className }: { className: string }) {
  return <span aria-hidden className={clsx('mr-1 inline-block h-2.5 w-2.5 rounded-sm align-[-1px]', className)} />
}

/** Marks a section or line whose data the API can't serve yet. */
function GapBadge({ needs }: { needs: string }) {
  return (
    <span className="inline-flex shrink-0 items-center whitespace-nowrap rounded border border-dashed border-violet-400/70 px-1.5 py-px text-[10px] font-medium uppercase tracking-wide text-violet-700 dark:text-violet-300">
      Mock data · needs {needs}
    </span>
  )
}

/** The sentence doubles as the legend for every bar below it. */
function Headline({ p, activity, noun, sharingUnknown }: { p: Posture; activity: boolean; noun: string; sharingUnknown: boolean }) {
  const atLeast = p.requestedAtLeast ? '≥' : ''
  const parts: ReactNode[] = [
    p.total === null ? (
      <Tooltip key="t" content="Radar can't list Nodes with your access, so it can't count allocatable GPUs.">
        <b className="text-theme-text-primary">GPU supply unknown</b>
      </Tooltip>
    ) : sharingUnknown ? (
      <Tooltip
        key="t"
        content="Allocatable GPU units. Radar can't see whether the device plugin time-slices them, so a unit may be a share of a GPU rather than a whole one."
      >
        <b className="text-theme-text-primary underline decoration-dotted underline-offset-4">
          {p.total} {noun}
        </b>
      </Tooltip>
    ) : (
      <b key="t" className="text-theme-text-primary">
        {p.total} {noun}
      </b>
    ),
  ]
  if (activity) {
    parts.push(
      <span key="a">
        <Swatch className="bg-emerald-500" />
        {p.active} active
      </span>,
    )
    if (p.idle > 0)
      parts.push(
        <Tooltip key="i" content={`Held by a workload with under ${IDLE_BELOW}% GPU activity for at least ${IDLE_WINDOW}.`}>
          <span className="font-medium text-amber-700 dark:text-amber-300">
            <Swatch className="bg-amber-400" />
            {p.idle} idle ≥{IDLE_WINDOW}
          </span>
        </Tooltip>,
      )
  } else if (p.requested === null) {
    parts.push(
      <Tooltip key="r" content="Radar can't read the Pods that request GPUs with your access.">
        <span>requested unknown</span>
      </Tooltip>,
    )
  } else {
    parts.push(
      <span key="r">
        <Swatch className="bg-sky-500" />
        {atLeast}
        {p.requested} requested
      </span>,
    )
  }
  if (p.unallocated !== null) {
    const fragmented = p.largest !== null && p.unallocated > 0 && p.largest < p.unallocated
    const why = [
      p.requestedAtLeast
        ? `At most ${p.unallocated}: some Pods are hidden from you, so some of these may be requested.`
        : 'Not requested by any Pod.',
      p.largest !== null && `The largest free block on one schedulable node is ${p.largest}.`,
      p.stranded > 0 && `${p.stranded} ${p.stranded === 1 ? 'is' : 'are'} on cordoned or not-ready nodes.`,
    ]
      .filter(Boolean)
      .join(' ')
    parts.push(
      <Tooltip key="u" content={why}>
        <span>
          <Swatch className="border border-theme-text-tertiary/60" />
          {p.requestedAtLeast ? '≤' : ''}
          {p.unallocated} unallocated
          {fragmented && <span className="text-theme-text-tertiary"> (at most {p.largest} on one node)</span>}
        </span>
      </Tooltip>,
    )
  }
  if (p.wanted > 0)
    parts.push(
      <span key="w" className="font-medium text-violet-700 dark:text-violet-300">
        <Swatch className={WANTED_HATCH} />
        {p.wanted} more wanted
      </span>,
    )
  if (p.unhealthy > 0)
    parts.push(
      <Tooltip key="h" content="Marked unhealthy by the device plugin and left out of the counts above.">
        <span className="font-medium text-amber-700 dark:text-amber-300">{p.unhealthy} unhealthy</span>
      </Tooltip>,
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

const CLASS_GRID = 'grid-cols-[minmax(0,290px)_1fr_140px_150px_16px]'

function ClassGridHeader() {
  return (
    <div className={clsx('grid gap-4 px-2 pb-1 text-[11px] font-medium text-theme-text-tertiary', CLASS_GRID)}>
      <span>Accelerator</span>
      <span />
      <Tooltip content="Largest block of unallocated units on one ready, schedulable node: the most a new Pod can get right now.">
        <span className="underline decoration-dotted underline-offset-2">Largest free block</span>
      </Tooltip>
      <span className="text-right">Requested / allocatable</span>
      <span />
    </div>
  )
}

/** One row of the accelerator-class ledger: identity · bar · largest free block · requested/allocatable · issues. */
function ClassRow({ c, onOpen, children }: { c: MockClass; onOpen?: () => void; children: ReactNode }) {
  const atLeast = c.requestedAtLeast ? '≥' : ''
  return (
    <button
      type="button"
      disabled={!onOpen}
      onClick={onOpen}
      className={clsx('group grid w-full items-center gap-4 rounded-lg px-2 py-2 text-left', CLASS_GRID, onOpen && 'hover:bg-theme-hover')}
    >
      <div className="flex min-w-0 items-center gap-2">
        <Tooltip content={`${c.product} · ${c.resourceKey}`}>
          <span className="truncate text-sm font-medium text-theme-text-primary">{shortProduct(c.product)}</span>
        </Tooltip>
        {c.sharing !== 'exclusive' && (
          <SharingBadge sharing={c.sharing} sharingFactor={c.sharingFactor} migProfile={c.migProfile} />
        )}
        <span className="shrink-0 text-xs text-theme-text-tertiary">
          {c.nodes === null ? '? nodes' : plural(c.nodes, 'node')}
        </span>
        {!!c.unhealthy && (
          <Tooltip content={`${c.unhealthy} ${c.unitLabel} marked unhealthy by the device plugin; not counted as allocatable.`}>
            <span className="shrink-0 text-xs font-medium text-amber-700 dark:text-amber-300">{c.unhealthy} unhealthy</span>
          </Tooltip>
        )}
      </div>
      {children}
      <FitCell c={c} />
      <div className="flex items-center justify-end gap-2 text-sm tabular-nums text-theme-text-secondary">
        <Tooltip
          content={
            c.allocatable === null
              ? `${atLeast}${c.requested ?? '?'} requested; allocatable unknown`
              : `${atLeast}${c.requested ?? '?'} requested of ${c.allocatable} allocatable ${c.unitLabel}`
          }
        >
          <span>
            {atLeast}
            {c.requested ?? '?'}/{c.allocatable ?? '?'} <span className="text-xs text-theme-text-tertiary">{c.unitLabel}</span>
          </span>
        </Tooltip>
        {c.attention > 0 && (
          <Tooltip content={`${plural(c.attention, 'open issue')} on this class`}>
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

function FitCell({ c }: { c: MockClass }) {
  const fit = c.fit
  if (!fit) {
    return (
      <Tooltip content="Needs readable Nodes and Pods for every node in this class.">
        <span className="text-sm text-theme-text-tertiary">unknown</span>
      </Tooltip>
    )
  }
  const detail = [
    fit.largestNode ? `Largest: ${fit.largest} ${c.unitLabel} on ${fit.largestNode}.` : `No ${c.unitLabel} free on any schedulable node.`,
    fit.emptyNodes > 0 && `${plural(fit.emptyNodes, 'node')} fully free.`,
    fit.stranded > 0 && `${fit.stranded} more free on cordoned or not-ready nodes.`,
  ]
    .filter(Boolean)
    .join(' ')
  return (
    <Tooltip content={detail}>
      <span className={clsx('text-sm tabular-nums', fit.largest === 0 ? 'text-theme-text-tertiary' : 'text-theme-text-secondary')}>
        {fit.largest === 0 ? 'none free' : `${fit.largest} on one node`}
      </span>
    </Tooltip>
  )
}

function FleetBar({ p, activity }: { p: Posture; activity: boolean }) {
  if (p.total === null || p.requested === null) {
    return (
      <Tooltip
        content={p.total === null ? 'Allocatable GPUs unknown without Node access' : 'Requested GPUs unknown without Pod access'}
        wrapperClassName="block w-full"
      >
        <div className="h-3.5 w-full rounded-full border border-dashed border-theme-text-tertiary/50" />
      </Tooltip>
    )
  }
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
          <div className="absolute inset-y-0 left-0 rounded-l-full bg-emerald-500" style={{ width: pct(p.active) }} />
          <div className="absolute inset-y-0 bg-amber-400" style={{ left: pct(p.active), width: pct(p.idle) }} />
        </>
      ) : (
        <div className="absolute inset-y-0 left-0 rounded-l-full bg-sky-500" style={{ width: pct(Math.min(p.requested, p.total)) }} />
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

function SimpleBar({ used, total }: { used: number | null; total: number | null }) {
  if (total === null || used === null) {
    return <div className="h-2 w-full rounded-full border border-dashed border-theme-text-tertiary/50" />
  }
  return (
    <div className="h-2 w-full overflow-hidden rounded-full bg-theme-elevated">
      <div className="h-full rounded-full bg-theme-text-tertiary/50" style={{ width: `${(Math.min(used, total) / Math.max(1, total)) * 100}%` }} />
    </div>
  )
}

const STACK_TONE = (s: GPUStackComponent): StatusTone => (s.desired === 0 ? 'neutral' : s.ready >= s.desired ? 'healthy' : 'degraded')

/** The GPU software DaemonSets (GPU Operator, standalone device plugin, GKE's managed plugin), ready vs desired. */
function StackLine({
  stack,
  partial,
  onInspect,
}: {
  stack?: GPUStackComponent[] | null
  partial?: boolean
  onInspect?: (r: SelectedResource) => void
}) {
  if (stack === undefined) return null
  const label = <span className="text-theme-text-tertiary">GPU software</span>
  if (stack === null) {
    return (
      <span className="inline-flex items-center gap-2 text-xs">
        {label}
        <span className="text-theme-text-tertiary">unknown (can't list DaemonSets)</span>
      </span>
    )
  }
  if (stack.length === 0 && partial) {
    return (
      <span className="inline-flex items-center gap-2 text-xs">
        {label}
        <span className="text-theme-text-tertiary">none in the namespaces you can read</span>
      </span>
    )
  }
  if (stack.length === 0) {
    return (
      <Tooltip content="No NVIDIA GPU Operator, device plugin or DCGM exporter DaemonSets were found. The node image or the cloud provider may manage them.">
        <span className="inline-flex items-center gap-2 text-xs">
          {label}
          <span className="text-theme-text-tertiary">none recognized</span>
        </span>
      </Tooltip>
    )
  }
  return (
    <span className="inline-flex flex-wrap items-center gap-x-3 gap-y-1 text-xs">
      {label}
      {stack.map((s) => {
        const ds = s.daemonSets[0]
        const short = s.ready < s.desired
        return (
          <Tooltip
            key={s.key}
            content={`${s.label}: ${s.ready} of ${s.desired} Pods ready · ${s.daemonSets.map((d) => `${d.namespace}/${d.name}`).join(', ')}`}
          >
            <button
              type="button"
              disabled={!onInspect || !ds}
              onClick={() => ds && onInspect?.({ kind: 'DaemonSet', group: 'apps', namespace: ds.namespace, name: ds.name })}
              className={clsx(
                'inline-flex items-center gap-1.5',
                short ? 'font-medium text-amber-700 dark:text-amber-300' : 'text-theme-text-secondary',
                onInspect && 'hover:underline',
              )}
            >
              <StatusDot tone={STACK_TONE(s)} size="sm" />
              {s.label}
              {short && <span className="tabular-nums">{s.ready}/{s.desired}</span>}
            </button>
          </Tooltip>
        )
      })}
      {partial && <span className="text-theme-text-tertiary">(some namespaces hidden from you)</span>}
    </span>
  )
}

function ActivityStatus({ model, activity }: { model: MockModel; activity: boolean }) {
  const exporter = model.stack?.find((s) => s.key === 'dcgmExporter' && s.ready > 0)
  if (model.source === 'lab') {
    return (
      <div className="flex items-center gap-1.5 text-xs text-theme-text-tertiary">
        <Info className="h-3.5 w-3.5 shrink-0" />
        <Tooltip content={model.telemetryDetail ?? 'Radar reads GPU activity from NVIDIA DCGM exporter through Prometheus.'}>
          <span>
            GPU activity isn't shown yet
            {exporter ? `; DCGM exporter is running on ${plural(exporter.ready, 'node')}` : ''}.
          </span>
        </Tooltip>
      </div>
    )
  }
  if (activity) {
    return (
      <div className="flex flex-wrap items-center gap-2 text-xs text-theme-text-tertiary">
        <Info className="h-3.5 w-3.5 shrink-0" />
        <span>
          GPU activity from DCGM exporter. Idle means under {IDLE_BELOW}% for at least {IDLE_WINDOW}.
        </span>
        <GapBadge needs="DCGM metrics (#3132)" />
      </div>
    )
  }
  return (
    <div className="flex flex-wrap items-center gap-2 text-xs text-theme-text-tertiary">
      <Info className="h-3.5 w-3.5 shrink-0" />
      <span>
        GPU activity not connected.
        {exporter ? ` DCGM exporter already runs on ${plural(exporter.ready, 'node')}, so Radar could read it without Prometheus.` : ''}
      </span>
      {exporter && <GapBadge needs="direct exporter read" />}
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

function SectionCard({
  title,
  count,
  aside,
  children,
}: {
  title: string
  count?: number
  aside?: ReactNode
  children: ReactNode
}) {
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
  const now = Date.now()
  const worstOf = (sev: (AttentionSeverity | undefined)[]) =>
    sev.reduce<number>((a, s) => Math.min(a, s ? SEVERITY_RANK[s] : 2), 2)
  const groups = [
    { key: 'faults', rank: worstOf(faults.map((f) => f.severity)), show: faults.length > 0 },
    { key: 'waiting', rank: worstOf(waiting.map((w) => w.severity)), show: waiting.length > 0 },
  ]
    .filter((g) => g.show)
    .sort((a, b) => a.rank - b.rank)
  const sortedFaults = [...faults].sort((a, b) => SEVERITY_RANK[a.severity] - SEVERITY_RANK[b.severity])
  const sortedWaiting = [...waiting].sort((a, b) => (a.since ?? now) - (b.since ?? now))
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
                  {sortedWaiting.map((w) => (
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
                            {w.since !== undefined && (
                              <Tooltip content={`Waiting since ${new Date(w.since).toLocaleString()}`}>
                                <span className="inline-flex items-center gap-1 text-xs text-theme-text-tertiary">
                                  <Clock className="h-3 w-3" />
                                  {formatWait(now - w.since)}
                                </span>
                              </Tooltip>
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

function holdingLabel(r: MockUser) {
  if (r.unit) return `${r.gpus} ${r.unit}`
  return `${r.gpus} × ${r.product === 'mixed' ? 'GPU' : shortProduct(r.product)}`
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
  const now = Date.now()
  const rows = useMemo(() => {
    if (groupBy === 'workload') return [...users].sort((a, b) => b.gpus - a.gpus)
    const byNs = new Map<string, MockUser>()
    for (const u of users) {
      const cur = byNs.get(u.namespace)
      if (!cur) {
        byNs.set(u.namespace, { ...u, id: u.namespace, name: u.namespace, kind: 'Namespace', ref: undefined, idleFor: undefined })
      } else {
        const gpus = cur.gpus + u.gpus
        if (cur.util !== undefined && u.util !== undefined) cur.util = Math.round((cur.util * cur.gpus + u.util * u.gpus) / gpus)
        cur.gpus = gpus
        if (u.since !== undefined) cur.since = cur.since === undefined ? u.since : Math.min(cur.since, u.since)
        if (cur.classId !== u.classId || cur.unit !== u.unit) {
          cur.product = 'mixed'
          cur.unit = undefined
        }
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
            const idle = activity && isIdle(r.util)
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
                    {activity && r.util !== undefined ? (
                      <div
                        className={clsx('h-full rounded-full', idle ? 'bg-amber-400' : 'bg-emerald-500')}
                        style={{ width: idle ? '100%' : `${Math.max(4, r.util)}%`, opacity: idle ? 0.55 : 1 }}
                      />
                    ) : (
                      <div className="h-full rounded-full bg-sky-500" />
                    )}
                  </div>
                  <div className="flex items-center gap-3 whitespace-nowrap text-sm tabular-nums">
                    <span className="text-theme-text-secondary">{holdingLabel(r)}</span>
                    {r.since !== undefined && (
                      <Tooltip content={`${groupBy === 'workload' ? 'Holding' : 'Oldest hold'} since ${new Date(r.since).toLocaleString()}`}>
                        <span className="inline-flex w-12 items-center justify-end gap-1 text-xs text-theme-text-tertiary">
                          <Clock className="h-3 w-3" />
                          {formatDuration(now - r.since)}
                        </span>
                      </Tooltip>
                    )}
                    {activity &&
                      r.util !== undefined &&
                      (idle ? (
                        <span className="rounded-full bg-amber-100 px-2 py-0.5 text-xs font-medium text-amber-800 dark:bg-amber-950/60 dark:text-amber-300">
                          idle{r.idleFor ? ` ${r.idleFor}` : ''}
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

/** Demo-only preview: Kueue ClusterQueue usage against nominal quota. */
function TeamQuotas({ quotas }: { quotas: MockQuota[] }) {
  return (
    <SectionCard title="Team quotas" aside={<GapBadge needs="Kueue quotas (#3134)" />}>
      <ul>
        {quotas.map((q) => {
          const full = q.admitted >= q.quota
          return (
            <li key={`${q.queue}/${q.classId}`} className="grid grid-cols-[minmax(0,170px)_1fr_auto] items-center gap-3 rounded-lg px-2 py-2">
              <div className="min-w-0">
                <div className="truncate text-sm font-medium text-theme-text-primary">{q.queue}</div>
                <div className="truncate text-xs text-theme-text-tertiary">{q.namespaces}</div>
              </div>
              <div className="min-w-0">
                <div className="h-2.5 w-full overflow-hidden rounded-full bg-theme-elevated">
                  <div className="h-full rounded-full bg-sky-500" style={{ width: `${(Math.min(q.admitted, q.quota) / Math.max(1, q.quota)) * 100}%` }} />
                </div>
                {q.note && <div className="mt-1 truncate text-xs text-theme-text-tertiary">{q.note}</div>}
              </div>
              <div className="flex items-center gap-2 whitespace-nowrap text-sm tabular-nums text-theme-text-secondary">
                <span>
                  {q.admitted}/{q.quota} {shortProduct(q.product)}
                </span>
                {full && q.waiting > 0 && (
                  <span className="rounded-full bg-violet-100 px-2 py-0.5 text-xs font-medium text-violet-800 dark:bg-violet-950/60 dark:text-violet-300">
                    {q.waiting} waiting
                  </span>
                )}
              </div>
            </li>
          )
        })}
      </ul>
      <p className="px-2 pb-1 pt-2 text-xs text-theme-text-tertiary">Admitted of nominal quota per ClusterQueue and flavor. Workloads outside Kueue aren't counted.</p>
    </SectionCard>
  )
}

/** Demo-only preview: allocated GPU-hours per day, with the active part when activity is connected. */
function GPUHoursTrend({ days, activity }: { days: MockDay[]; activity: boolean }) {
  const max = Math.max(1, ...days.map((d) => d.allocated))
  const allocated = days.reduce((a, d) => a + d.allocated, 0)
  const active = days.reduce((a, d) => a + d.active, 0)
  const fmt = (n: number) => n.toLocaleString()
  return (
    <SectionCard title="GPU-hours, last 7 days" aside={<GapBadge needs="usage history" />}>
      <div className="px-2 pt-1">
        <div className="flex flex-wrap items-baseline gap-x-3 text-sm text-theme-text-secondary">
          <span>
            <b className="text-theme-text-primary">{(allocated / 1000).toFixed(1)}k</b> allocated
          </span>
          {activity && (
            <span>
              <b className="text-theme-text-primary">{Math.round((active / allocated) * 100)}%</b> active
            </span>
          )}
          {activity && (
            <span className="ml-auto flex items-center gap-3 text-xs text-theme-text-tertiary">
              <Legend className="bg-sky-500" label="Allocated" />
              <Legend className="bg-emerald-500" label="Active" />
            </span>
          )}
        </div>
        <div className="mt-3 flex h-20 items-end gap-0.5">
          {days.map((d) => (
            <Tooltip
              key={d.label}
              content={`${d.label}: ${fmt(d.allocated)} GPU-hours allocated${activity ? ` · ${fmt(d.active)} active` : ''}`}
              wrapperClassName="flex h-full flex-1 items-end"
            >
              <div className="relative w-full rounded-t bg-sky-500" style={{ height: `${(d.allocated / max) * 100}%` }}>
                {activity && (
                  <div className="absolute inset-x-0 bottom-0 bg-emerald-500" style={{ height: `${(d.active / d.allocated) * 100}%` }} />
                )}
              </div>
            </Tooltip>
          ))}
        </div>
        <div className="mt-1 flex gap-0.5 pb-1">
          {days.map((d) => (
            <span key={d.label} className="flex-1 text-center text-[11px] text-theme-text-tertiary">
              {d.label}
            </span>
          ))}
        </div>
      </div>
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
  const classIds = [...new Set(nodes.map((n) => n.classId))]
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
                <Legend className="bg-emerald-500" label="Active" />
                <Legend className="bg-amber-400" label={`Idle ≥${IDLE_WINDOW}`} />
              </>
            ) : (
              <Legend className="bg-sky-500" label="Requested" />
            )}
            <Legend className="border border-theme-text-tertiary/50" label="Unallocated" />
            {hasFault && <Legend className="border-2 border-amber-500" label="Unhealthy" />}
          </span>
        )}
      </button>
      <Collapse open={open} id={d.panelId} unmountOnExit>
        <div className="space-y-4 border-t border-theme-border px-4 py-3">
          {classIds.map((id) => {
            const own = nodes.filter((n) => n.classId === id)
            return (
              <div key={id}>
                <div className="mb-2 text-xs font-medium uppercase tracking-wide text-theme-text-tertiary">{shortProduct(own[0]?.product)}</div>
                <div className="flex flex-wrap gap-x-6 gap-y-3">
                  {own.map((n) => (
                    <div key={`${n.name}/${n.classId}`}>
                      <button
                        type="button"
                        disabled={!onInspectNode}
                        onClick={() => onInspectNode?.({ kind: 'Node', namespace: '', name: n.name })}
                        className={clsx(
                          'mb-1 block max-w-[260px] truncate font-mono text-[11px] text-theme-text-tertiary',
                          onInspectNode && 'hover:text-theme-text-primary',
                        )}
                      >
                        {n.name}
                        {n.blocked && <span className="font-sans"> · {n.blocked}</span>}
                      </button>
                      <div className={clsx('flex gap-1', !n.schedulable && 'opacity-50')}>
                        {n.gpus.map((g, i) => {
                          const idle = activity && isIdle(g.util)
                          const label = g.fault
                            ? `GPU ${i} · ${g.fault}`
                            : g.user
                              ? `GPU ${i} · ${g.user}${activity && g.util !== undefined ? ` · ${g.util}%` : ''}`
                              : `GPU ${i} · unallocated`
                          return (
                            <Tooltip key={i} content={label}>
                              <div
                                className={clsx(
                                  'h-5 w-5 rounded',
                                  g.fault && 'border-2 border-amber-500 bg-amber-500/15',
                                  !g.fault && !g.user && 'border border-theme-text-tertiary/40',
                                  !g.fault && g.user && !(activity && g.util !== undefined) && 'bg-sky-500',
                                  !g.fault && g.user && activity && g.util !== undefined && (idle ? 'bg-amber-400' : 'bg-emerald-500'),
                                )}
                                style={
                                  !g.fault && g.user && activity && g.util !== undefined && !idle
                                    ? { opacity: 0.35 + 0.65 * (g.util / 100) }
                                    : undefined
                                }
                              />
                            </Tooltip>
                          )
                        })}
                      </div>
                    </div>
                  ))}
                </div>
              </div>
            )
          })}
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
      <span className="text-violet-700/80 dark:text-violet-300/80">
        {source === 'lab' ? 'Live cluster data only' : 'Hand-written fleet; badges mark what the API can’t serve yet'}
      </span>
      <div className="ml-auto flex flex-wrap items-center gap-3">
        <label className="flex items-center gap-1.5">
          Data
          <Segmented
            value={source}
            onChange={onSource}
            options={[
              { value: 'lab', label: 'This cluster' },
              { value: 'demo', label: 'Demo fleet' },
            ]}
          />
        </label>
        {source === 'demo' && (
          <label className="flex items-center gap-1.5">
            GPU activity
            <Segmented
              value={activity ? 'on' : 'off'}
              onChange={(v) => onActivity(v === 'on')}
              options={[
                { value: 'off', label: 'Not connected' },
                { value: 'on', label: 'Connected' },
              ]}
            />
          </label>
        )}
        <button type="button" onClick={onExit} className="font-medium underline-offset-2 hover:underline">
          View current page
        </button>
      </div>
    </div>
  )
}
