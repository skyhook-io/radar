import type { EdgeType, Topology, TopologyEdge, TopologyNode } from '../types/core'
import { apiVersionToGroup } from './navigation'
import { pluralNoun } from './pluralize'
import {
  BATCH_RUN_FANOUT_LIMIT,
  isBatchRunFanoutEdge,
  representativeRuns,
  runDisposition,
  topologyNodeResourceKind,
} from './topology-neighborhood'

// Run folding for a whole-cluster graph. A definition with thousands of
// retained runs is one box per run, and the layout never finishes. The rule is
// the one `neighborhoodFor` applies around a single workload: a series longer
// than BATCH_RUN_FANOUT_LIMIT shows its representative runs. Here the rest are
// counted on one box per series instead of being left out with a warning,
// because this graph has no single workload whose page holds the full list.

export const RUN_GROUP_KIND = 'RunGroup'

type RunKind = 'Job' | 'Workflow'

export type RunGroupDefinition = {
  kind: string
  group: string
  namespace: string
  name: string
}

/** What `foldBatchRuns` stamps into a run group box's `data`. The counts
 *  describe the hidden runs only. */
type RunGroupData = {
  namespace: string
  runKind: RunKind
  labels?: object
  hiddenRuns: number
  activeRuns: number
  failedRuns: number
  definition: RunGroupDefinition
}

interface RunSeries {
  boxId: string
  definition: TopologyNode
  namespace: string
  edgeType: EdgeType
  runKind: RunKind
  runs: Map<string, TopologyNode>
}

function isRunKind(kind: string): kind is RunKind {
  return kind === 'Job' || kind === 'Workflow'
}

function isPodKind(kind: string): boolean {
  return kind === 'Pod' || kind === 'PodGroup'
}

function namespaceOf(node: TopologyNode): string {
  const namespace = node.data?.namespace
  return typeof namespace === 'string' ? namespace : ''
}

function runGroupNode(series: RunSeries, hiddenRuns: TopologyNode[]): TopologyNode {
  const { definition } = series
  const tally = { active: 0, failed: 0, succeeded: 0, other: 0 }
  for (const run of hiddenRuns) tally[runDisposition(run)]++
  const definitionApiVersion = definition.data?.apiVersion
  const labels = definition.data?.labels
  const data: RunGroupData = {
    namespace: series.namespace,
    runKind: series.runKind,
    ...(typeof labels === 'object' && labels !== null ? { labels } : {}),
    hiddenRuns: hiddenRuns.length,
    activeRuns: tally.active,
    failedRuns: tally.failed,
    definition: {
      kind: topologyNodeResourceKind(definition),
      group: apiVersionToGroup(typeof definitionApiVersion === 'string' ? definitionApiVersion : undefined),
      namespace: namespaceOf(definition),
      name: definition.name,
    },
  }
  return { id: series.boxId, kind: RUN_GROUP_KIND, name: definition.name, status: 'neutral', data }
}

/** Fold the runs of long series into one box per series. A series is the Jobs
 *  or Workflows one definition points at inside one namespace; past
 *  BATCH_RUN_FANOUT_LIMIT it shows `representativeRuns` plus its runs in
 *  `keep`. A run is hidden only when no series it belongs to shows it, and its
 *  Pods go with it. With `shownKinds`, the runs of a kind the caller will not
 *  draw stay as they are: their box would be hidden too, and their Pods would
 *  be gone with nothing on screen to say so. Returns `topology` itself when
 *  nothing folds. */
export function foldBatchRuns(
  topology: Topology,
  options?: { keep?: ReadonlySet<string>; shownKinds?: ReadonlySet<string> },
): Topology {
  const nodeById = new Map(topology.nodes.map((node) => [node.id, node]))

  const seriesById = new Map<string, RunSeries>()
  const seriesOfRun = new Map<string, RunSeries[]>()
  for (const edge of topology.edges) {
    if (!isBatchRunFanoutEdge(edge, nodeById)) continue
    const definition = nodeById.get(edge.source)
    const run = nodeById.get(edge.target)
    // A template also configures CronWorkflows: those launch runs, they aren't runs.
    if (!definition || !run || !isRunKind(run.kind)) continue
    if (options?.shownKinds && !options.shownKinds.has(run.kind)) continue
    const namespace = namespaceOf(run)
    const boxId = `rungroup/${definition.id}/${namespace}`
    let series = seriesById.get(boxId)
    if (!series) {
      series = { boxId, definition, namespace, edgeType: edge.type, runKind: run.kind, runs: new Map() }
      seriesById.set(boxId, series)
    }
    if (series.runs.has(run.id)) continue
    series.runs.set(run.id, run)
    const memberOf = seriesOfRun.get(run.id)
    if (memberOf) memberOf.push(series)
    else seriesOfRun.set(run.id, [series])
  }

  const shown = new Set<string>()
  let folds = false
  for (const series of seriesById.values()) {
    const runs = Array.from(series.runs.values())
    // A series that already has its box was folded by an earlier pass.
    const fold = runs.length > BATCH_RUN_FANOUT_LIMIT && !nodeById.has(series.boxId)
    if (fold) folds = true
    for (const run of fold ? representativeRuns(runs) : runs) shown.add(run.id)
  }
  if (!folds) return topology

  // Shortcut edges (skipIfKindVisible) stand in for a filtered-out kind; only
  // the direct manages edge says who owns a Pod.
  const ownersOfPod = new Map<string, string[]>()
  for (const edge of topology.edges) {
    if (edge.type !== 'manages' || edge.skipIfKindVisible) continue
    const target = nodeById.get(edge.target)
    if (!target || !isPodKind(target.kind)) continue
    const owners = ownersOfPod.get(edge.target)
    if (owners) owners.push(edge.source)
    else ownersOfPod.set(edge.target, [edge.source])
  }

  const keep = new Set(options?.keep)
  for (const id of options?.keep ?? []) {
    for (const owner of ownersOfPod.get(id) ?? []) keep.add(owner)
  }

  const hidden = new Set<string>()
  for (const runId of seriesOfRun.keys()) {
    if (!shown.has(runId) && !keep.has(runId)) hidden.add(runId)
  }
  if (hidden.size === 0) return topology

  const boxes = new Map<RunSeries, { node: TopologyNode; edge: TopologyEdge }>()
  for (const series of seriesById.values()) {
    const hiddenRuns = Array.from(series.runs.values()).filter((run) => hidden.has(run.id))
    if (hiddenRuns.length === 0) continue
    boxes.set(series, {
      node: runGroupNode(series, hiddenRuns),
      edge: {
        id: `${series.definition.id}-to-${series.boxId}`,
        source: series.definition.id,
        target: series.boxId,
        type: series.edgeType,
      },
    })
  }

  for (const [podId, owners] of ownersOfPod) {
    if (owners.every((owner) => seriesOfRun.has(owner) && hidden.has(owner))) hidden.add(podId)
  }

  // A box and its edge take the place of the first hidden run and of the first
  // dropped edge of their series, so the layout, which follows input order,
  // keeps the box among its sibling runs.
  const nodes: TopologyNode[] = []
  const placed = new Set<RunSeries>()
  for (const node of topology.nodes) {
    if (!hidden.has(node.id)) {
      nodes.push(node)
      continue
    }
    for (const series of seriesOfRun.get(node.id) ?? []) {
      const box = boxes.get(series)
      if (!box || placed.has(series)) continue
      placed.add(series)
      nodes.push(box.node)
    }
  }

  const edges: TopologyEdge[] = []
  const linked = new Set<RunSeries>()
  for (const edge of topology.edges) {
    if (!hidden.has(edge.source) && !hidden.has(edge.target)) {
      edges.push(edge)
      continue
    }
    const series = seriesOfRun.get(edge.target)?.find((candidate) => candidate.definition.id === edge.source)
    const box = series && boxes.get(series)
    if (!series || !box || linked.has(series)) continue
    linked.add(series)
    edges.push(box.edge)
  }

  return { ...topology, nodes, edges }
}

function countOf(value: unknown): number {
  return typeof value === 'number' && Number.isFinite(value) ? value : 0
}

/** The run kind whose filter a run group box follows. */
export function runGroupRunKind(data: Record<string, unknown> | undefined): RunKind | undefined {
  const runKind = data?.runKind
  return typeof runKind === 'string' && isRunKind(runKind) ? runKind : undefined
}

/** The definition whose run history a run group box opens. */
export function runGroupDefinition(data: Record<string, unknown> | undefined): RunGroupDefinition | undefined {
  const definition = data?.definition
  if (typeof definition !== 'object' || definition === null) return undefined
  if (!('kind' in definition) || !('name' in definition)) return undefined
  const { kind, name } = definition
  if (typeof kind !== 'string' || typeof name !== 'string' || !kind || !name) return undefined
  const group = 'group' in definition ? definition.group : undefined
  const namespace = 'namespace' in definition ? definition.namespace : undefined
  return {
    kind,
    group: typeof group === 'string' ? group : '',
    namespace: typeof namespace === 'string' ? namespace : '',
    name,
  }
}

export function runGroupTitle(data: Record<string, unknown>): string {
  const hidden = countOf(data.hiddenRuns)
  return `${hidden.toLocaleString()} more ${pluralNoun(hidden, 'run')}`
}

/** The hidden runs worth a second look. Succeeded runs are left out: they are
 *  the rest of the count in the title. */
export function runGroupSummary(data: Record<string, unknown>): string {
  const active = countOf(data.activeRuns)
  const failed = countOf(data.failedRuns)
  const parts: string[] = []
  if (active > 0) parts.push(`${active.toLocaleString()} running`)
  if (failed > 0) parts.push(`${failed.toLocaleString()} failed`)
  return parts.join(' • ')
}

export function runGroupActionLabel(definitionName: string): string {
  return `Open run history of ${definitionName}`
}
