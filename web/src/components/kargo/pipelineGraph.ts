import { worseTone, type HealthLevel } from '@skyhook-io/k8s-ui'
import type { KargoStageView, KargoWarehouseView } from '../../api/kargo'
import { stageFailing, stageReady, stageSummary } from './presentation'

/** Siblings fold only from this many up; fewer read fine as cards. */
export const FOLD_MIN_STAGES = 5
/** Failing stages a folded group names on its face. */
export const GROUP_FAILING_NAMES = 3

export const STAGE_NODE = { width: 232, height: 80 }
export const WAREHOUSE_NODE = { width: 200, height: 52 }
const GROUP_BASE_HEIGHT = 64
const GROUP_LINE_HEIGHT = 22

/**
 * Stages that take versions from exactly the same places and hand them to
 * exactly the same stages. Drawn as one node, every edge of the group is an
 * edge every member has.
 */
export interface FoldGroup {
  id: string
  /** Stage names, in pipeline order. */
  members: string[]
  label: string
  /** The upstream stages every member takes versions from, readable or not. */
  upstream: string[]
  warehouses: string[]
  downstream: string[]
}

export type PipelineNode =
  | { id: string; kind: 'warehouse'; name: string; warehouse?: KargoWarehouseView }
  | { id: string; kind: 'stage'; stage: KargoStageView; group?: string }
  | { id: string; kind: 'group'; group: FoldGroup; stages: KargoStageView[] }

export interface PipelineEdge {
  id: string
  source: string
  target: string
}

export interface PipelineGraph {
  nodes: PipelineNode[]
  edges: PipelineEdge[]
  groups: FoldGroup[]
  /** Changes only when what is drawn where changes: node ids, sizes and edges, never text. */
  structureKey: string
}

export const stageNodeId = (name: string) => `stage:${name}`
export const warehouseNodeId = (name: string) => `warehouse:${name}`

const sorted = (values: string[] | undefined) => [...new Set(values ?? [])].sort()

function downstreamByStage(stages: KargoStageView[]): Map<string, string[]> {
  const known = new Set(stages.map((s) => s.name))
  const out = new Map<string, string[]>()
  for (const s of stages) {
    for (const up of new Set(s.upstream ?? [])) {
      if (!known.has(up) || up === s.name) continue
      const list = out.get(up) ?? []
      list.push(s.name)
      out.set(up, list)
    }
  }
  return out
}

export function findFoldGroups(stages: KargoStageView[]): FoldGroup[] {
  const downstream = downstreamByStage(stages)
  const byKey = new Map<string, { upstream: string[]; warehouses: string[]; downstream: string[]; members: string[] }>()
  for (const s of stages) {
    const upstream = sorted(s.upstream)
    const warehouses = sorted(s.warehouses)
    if (upstream.length === 0 && warehouses.length === 0) continue
    const down = sorted(downstream.get(s.name))
    const key = `${upstream.join(',')}|${warehouses.join(',')}|${down.join(',')}`
    const entry = byKey.get(key)
    if (entry) entry.members.push(s.name)
    else byKey.set(key, { upstream, warehouses, downstream: down, members: [s.name] })
  }
  const groups: FoldGroup[] = []
  for (const [key, g] of byKey) {
    if (g.members.length < FOLD_MIN_STAGES) continue
    groups.push({ id: `group:${key}`, ...g, label: foldGroupLabel(g.members, g.upstream, g.warehouses) })
  }
  return groups
}

const SEPARATORS = /[-_./]/

/**
 * The members' shared name prefix, cut back to its last separator so
 * "prod-us-east" and "prod-us-eu" read "prod-us-", not "prod-us-e". A prefix without a separator counts
 * only from three characters: "p*" names nothing.
 */
export function commonNamePrefix(names: string[]): string {
  if (names.length === 0) return ''
  let prefix = names[0]
  for (const n of names.slice(1)) {
    let i = 0
    while (i < prefix.length && i < n.length && prefix[i] === n[i]) i++
    prefix = prefix.slice(0, i)
  }
  let cut = -1
  for (let i = prefix.length - 1; i >= 0; i--) {
    if (SEPARATORS.test(prefix[i])) {
      cut = i
      break
    }
  }
  if (cut >= 0) return prefix.slice(0, cut + 1)
  return prefix.length >= 3 ? prefix : ''
}

function listNames(names: string[]): string {
  if (names.length <= 2) return names.join(' and ')
  return `${names[0]} and ${names.length - 1} others`
}

export function foldGroupLabel(members: string[], upstream: string[], warehouses: string[]): string {
  const prefix = commonNamePrefix(members)
  if (prefix) return `${prefix}* · ${members.length} stages`
  if (upstream.length > 0) return `${members.length} stages after ${listNames(upstream)}`
  return `${members.length} stages from ${listNames(warehouses)}`
}

export interface FoldGroupCount {
  key: 'failing' | 'upToDate' | 'ready' | 'other'
  count: number
  label: string
  tone: HealthLevel
  /** For "other": what each of those stages is doing. */
  detail?: string
}

export interface FoldGroupSummary {
  tone: HealthLevel
  counts: FoldGroupCount[]
  /** Every failing member, in pipeline order. */
  failing: string[]
}

/** A folded group's face: how many fail, how many are up to date, and the rest, never a calmer tone than a member's. Only a plain "Up to date" counts as up to date. */
export function foldGroupSummary(stages: KargoStageView[]): FoldGroupSummary {
  const failing: string[] = []
  let upToDate = 0
  let ready = 0
  const other = new Map<string, number>()
  let otherTone: HealthLevel = 'healthy'
  let tone: HealthLevel = 'healthy'
  for (const s of stages) {
    const summary = stageSummary(s)
    tone = worseTone(tone, summary.tone)
    if (stageFailing(s)) {
      failing.push(s.name)
    } else if (summary.text === 'Up to date') {
      upToDate++
    } else if (stageReady(s)) {
      ready++
    } else {
      other.set(summary.text, (other.get(summary.text) ?? 0) + 1)
      otherTone = worseTone(otherTone, summary.tone)
    }
  }
  if (failing.length > 0) tone = 'unhealthy'
  const counts: FoldGroupCount[] = []
  if (failing.length > 0) counts.push({ key: 'failing', count: failing.length, label: `${failing.length} failing`, tone: 'unhealthy' })
  if (upToDate > 0) counts.push({ key: 'upToDate', count: upToDate, label: `${upToDate} up to date`, tone: 'healthy' })
  if (ready > 0) counts.push({ key: 'ready', count: ready, label: `${ready} ready`, tone: 'neutral', detail: 'A version is ready to promote' })
  const otherCount = [...other.values()].reduce((a, b) => a + b, 0)
  if (otherCount > 0) {
    const detail = [...other.entries()].map(([text, n]) => `${n} ${text.charAt(0).toLowerCase()}${text.slice(1)}`).join(', ')
    counts.push({ key: 'other', count: otherCount, label: `${otherCount} other`, tone: otherTone === 'healthy' ? 'neutral' : otherTone, detail })
  }
  return { tone, counts, failing }
}

export function groupNodeHeight(stages: KargoStageView[]): number {
  const failing = stages.filter(stageFailing).length
  const named = Math.min(failing, GROUP_FAILING_NAMES)
  const more = failing > GROUP_FAILING_NAMES ? 1 : 0
  return GROUP_BASE_HEIGHT + (named + more) * GROUP_LINE_HEIGHT
}

export function nodeSize(node: PipelineNode): { width: number; height: number } {
  if (node.kind === 'warehouse') return WAREHOUSE_NODE
  if (node.kind === 'stage') return STAGE_NODE
  return { width: STAGE_NODE.width, height: groupNodeHeight(node.stages) }
}

/** The group a stage belongs to, folded or not. */
export function groupOfStage(groups: FoldGroup[], stage: string): FoldGroup | undefined {
  return groups.find((g) => g.members.includes(stage))
}

/** The folded fan-outs that hide any of these stages: what revealing them has to unfold. */
export function foldedGroupsOf(groups: FoldGroup[], expanded: ReadonlySet<string>, stages: string[]): FoldGroup[] {
  return groups.filter((g) => !expanded.has(g.id) && g.members.some((m) => stages.includes(m)))
}

/**
 * The map's nodes and edges. Groups in `expanded` draw their members one by
 * one; every other group is one node. An upstream stage Radar can't read gets
 * no node and no edge: the stage's own card says it takes versions from it.
 */
export function buildPipelineGraph(stages: KargoStageView[], warehouses: KargoWarehouseView[], expanded: ReadonlySet<string>): PipelineGraph {
  const groups = findFoldGroups(stages)
  const stageNames = new Set(stages.map((s) => s.name))
  const nodeOfStage = new Map<string, string>()
  const groupOf = new Map<string, FoldGroup>()
  for (const g of groups) for (const m of g.members) groupOf.set(m, g)

  const nodes: PipelineNode[] = []
  const listed = new Set(warehouses.map((w) => w.name))
  for (const w of warehouses) nodes.push({ id: warehouseNodeId(w.name), kind: 'warehouse', name: w.name, warehouse: w })
  for (const s of stages) {
    for (const w of s.warehouses ?? []) {
      if (listed.has(w)) continue
      listed.add(w)
      nodes.push({ id: warehouseNodeId(w), kind: 'warehouse', name: w })
    }
  }

  const byName = new Map(stages.map((s) => [s.name, s]))
  const placedGroups = new Set<string>()
  for (const s of stages) {
    const g = groupOf.get(s.name)
    if (g && !expanded.has(g.id)) {
      nodeOfStage.set(s.name, g.id)
      if (placedGroups.has(g.id)) continue
      placedGroups.add(g.id)
      nodes.push({ id: g.id, kind: 'group', group: g, stages: g.members.map((m) => byName.get(m)).filter((m): m is KargoStageView => !!m) })
      continue
    }
    nodeOfStage.set(s.name, stageNodeId(s.name))
    nodes.push({ id: stageNodeId(s.name), kind: 'stage', stage: s, group: g?.id })
  }

  const edges: PipelineEdge[] = []
  const seen = new Set<string>()
  const addEdge = (source: string, target: string) => {
    const id = `${source}->${target}`
    if (source === target || seen.has(id)) return
    seen.add(id)
    edges.push({ id, source, target })
  }
  for (const s of stages) {
    const target = nodeOfStage.get(s.name)
    if (!target) continue
    for (const w of s.warehouses ?? []) addEdge(warehouseNodeId(w), target)
    for (const up of s.upstream ?? []) {
      if (!stageNames.has(up)) continue
      const source = nodeOfStage.get(up)
      if (source) addEdge(source, target)
    }
  }

  const structureKey = [
    nodes.map((n) => `${n.id}:${nodeSize(n).height}`).join('\n'),
    edges.map((e) => e.id).join('\n'),
  ].join('\n--\n')
  return { nodes, edges, groups, structureKey }
}

/**
 * Changes when a chosen cause's stages should be unfolded and framed again:
 * a new selection, or fan-outs that hold different stages after a refetch.
 */
export function selectionRevealKey(selectionId: string, graph: Pick<PipelineGraph, 'groups'>): string {
  // Not the structure key: that also changes when the user folds, and would undo it.
  return [selectionId, ...graph.groups.map((g) => `${g.id}=${g.members.join(',')}`)].join('\u0000')
}

/** Stages whose name contains the query: exact match first, then names that start with it, else pipeline order. */
export function matchStages(stages: KargoStageView[], query: string, limit = 10): KargoStageView[] {
  const q = query.trim().toLowerCase()
  if (!q) return []
  const rank = (name: string) => (name === q ? 0 : name.startsWith(q) ? 1 : 2)
  return stages
    .map((s, i) => ({ s, i, name: s.name.toLowerCase() }))
    .filter((x) => x.name.includes(q))
    .sort((a, b) => rank(a.name) - rank(b.name) || a.i - b.i)
    .slice(0, limit)
    .map((x) => x.s)
}

/**
 * Nodes holding failing stages that aren't fully inside the frame at this
 * viewport, left to right, with how many such stages each holds (each
 * failing member of a folded group counts). A failure off-screen must not
 * read as no failure. With `only` (a chosen cause's stages) those stages
 * count instead, failing or not, so the count matches what is picked out.
 */
export function stagesOutOfView(
  nodes: PipelineNode[],
  positions: Map<string, { x: number; y: number }>,
  viewport: { x: number; y: number; zoom: number },
  frame: { width: number; height: number },
  only?: readonly string[],
): { node: PipelineNode; x: number; y: number; count: number }[] {
  const counts = (s: KargoStageView) => (only ? only.includes(s.name) : stageFailing(s))
  const out: { node: PipelineNode; x: number; y: number; count: number }[] = []
  for (const n of nodes) {
    const count = n.kind === 'stage' ? (counts(n.stage) ? 1 : 0) : n.kind === 'group' ? n.stages.filter(counts).length : 0
    if (count === 0) continue
    const pos = positions.get(n.id)
    if (!pos) continue
    const size = nodeSize(n)
    const left = pos.x * viewport.zoom + viewport.x
    const top = pos.y * viewport.zoom + viewport.y
    const inside = left >= 0 && top >= 0 && left + size.width * viewport.zoom <= frame.width && top + size.height * viewport.zoom <= frame.height
    if (!inside) out.push({ node: n, x: pos.x + size.width / 2, y: pos.y + size.height / 2, count })
  }
  return out.sort((a, b) => a.x - b.x || a.y - b.y)
}

/**
 * The failure "Show next" moves to: the first one past the view's center in
 * reading order (left to right, then top to bottom), wrapping to the first.
 * Picking by position rather than "first off-screen" keeps repeated clicks
 * moving forward instead of bouncing between two failures.
 */
export function nextFailing<T extends { x: number; y: number }>(out: T[], center: { x: number; y: number }): T | undefined {
  const EPS = 1
  return out.find((o) => o.x > center.x + EPS || (Math.abs(o.x - center.x) <= EPS && o.y > center.y + EPS)) ?? out[0]
}

export interface Box { x: number; y: number; width: number; height: number }

/** Below this the cards' text can't be read; a wider pipeline pans instead. */
export const READABLE_ZOOM = 0.85
/** Space between the frame's edge and the first nodes. */
export const VIEW_PAD = 24
/** The frame never gets shorter than this, so the zoom controls clear a single row of nodes. */
export const MAP_MIN_HEIGHT = 240

/** The box around every placed node. */
export function graphBounds(nodes: PipelineNode[], positions: Map<string, { x: number; y: number }>): Box | undefined {
  const boxes = nodes.flatMap((n) => {
    const pos = positions.get(n.id)
    return pos ? [{ ...pos, ...nodeSize(n) }] : []
  })
  if (boxes.length === 0) return undefined
  const x = Math.min(...boxes.map((b) => b.x))
  const y = Math.min(...boxes.map((b) => b.y))
  return { x, y, width: Math.max(...boxes.map((b) => b.x + b.width)) - x, height: Math.max(...boxes.map((b) => b.y + b.height)) - y }
}

/** The frame height that holds the graph at full size with padding; the page caps it. */
export function mapHeight(bounds: Box | undefined): number {
  return Math.max(MAP_MIN_HEIGHT, Math.ceil((bounds?.height ?? 0) + 2 * VIEW_PAD))
}

/**
 * The first view: the graph's top-left corner at the frame's, padded, shrunk to
 * fit only as far as its cards stay readable. A graph larger than that pans.
 */
export function firstViewport(bounds: Box, frame: { width: number; height: number }): { x: number; y: number; zoom: number } {
  const fit = Math.min((frame.width - 2 * VIEW_PAD) / bounds.width, (frame.height - 2 * VIEW_PAD) / bounds.height)
  const zoom = Math.min(1, Math.max(READABLE_ZOOM, fit))
  return { x: VIEW_PAD - bounds.x * zoom, y: VIEW_PAD - bounds.y * zoom, zoom }
}

/** What the button above the map says: failing stages, or a chosen cause's stages, that the frame doesn't show. */
export function outOfViewLabel(count: number, picked: boolean): string {
  if (picked) return `${count} of these stages out of view`
  return `${count} failing ${count === 1 ? 'stage' : 'stages'} out of view`
}
