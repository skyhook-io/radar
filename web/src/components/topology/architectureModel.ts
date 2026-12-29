import type {
  ArchCoverage,
  ArchDomain,
  ArchEdge,
  ArchEdgeKind,
  ArchGraph,
  ArchLayer,
  ArchLens,
  ArchNode,
} from './architectureTypes'

export interface InfraVisibility {
  showAll: boolean
  revealedGroups: string[]
  revealedIds: string[]
}

export const EMPTY_INFRA_VISIBILITY: InfraVisibility = {
  showAll: false,
  revealedGroups: [],
  revealedIds: [],
}

export function infraGroupKeyForNode(n: Pick<ArchNode, 'namespace'>): string {
  return n.namespace || 'cluster'
}

export function infraDomainIdForGroup(groupKey: string): string {
  return `dom:infra:${groupKey}`
}

interface DerivedArchView {
  visibleNodes: ArchNode[]
  visibleEdges: ArchEdge[]
  backboneCallers: Map<string, Set<string>>
  /** Shared backbones with >= 3 inbound business-workload callers in the active visible scope. */
  activeBackboneIds: Set<string>
  /** High-fan-in edges into active shared backbones, kept out of ELK layout and hidden until hovered/selected. */
  quietEdgeIds: Set<string>
  /** Platform (infrastructure) nodes in scope. */
  platformNodes: ArchNode[]
  /** Platform nodes not currently rendered in the active view (folded or outside focused domain). */
  hiddenPlatformNodes: ArchNode[]
  /** IDs of platform nodes actually rendered on the diagram in the active view. */
  visiblePlatformIds: Set<string>
  /** IDs of platform nodes currently enabled by visibility toggles (may exceed visiblePlatformIds when focused on a domain). */
  revealedPlatformIds: Set<string>
  /** Number of unlinked (0-edge) non-external components in the active view. */
  standaloneCount: number
  /** IDs of standalone components currently hidden by the Hide standalone toggle. */
  hiddenStandaloneIds: Set<string>
  /** Normalized node lookup including folded infrastructure nodes. */
  effectiveById: Map<string, ArchNode>
  /** True when an infrastructure-only scope automatically revealed its infrastructure. */
  autoShownInfra: boolean
  domains: ArchDomain[]
  edgeCounts: Record<ArchEdgeKind, number>
}

const STATUS_SEVERITY: Record<ArchNode['status'], number> = {
  unhealthy: 3,
  degraded: 2,
  healthy: 1,
  neutral: 0,
}

function worstStatus(a: ArchNode['status'], b: ArchNode['status']): ArchNode['status'] {
  return (STATUS_SEVERITY[b] ?? 0) > (STATUS_SEVERITY[a] ?? 0) ? b : a
}

/**
 * Computes active shared-service quiet edges and scope-accurate `shared · N callers` badges
 * for a displayed node/edge set (runs both on derived views and post-ego subgraphs).
 * Mirrors backend `detectSharedBackbones` (counts distinct non-entry/non-platform sources
 * targeting each shared backbone, including undirected observed edges).
 */
export function computeBackboneQuietState(
  nodes: ArchNode[],
  edges: ArchEdge[],
): {
  nodes: ArchNode[]
  backboneCallers: Map<string, Set<string>>
  activeBackboneIds: Set<string>
  quietEdgeIds: Set<string>
} {
  const backboneNodes = nodes.filter((n) => n.sharedBackbone)
  if (backboneNodes.length === 0) {
    return {
      nodes,
      backboneCallers: new Map(),
      activeBackboneIds: new Set(),
      quietEdgeIds: new Set(),
    }
  }
  const backboneIdSet = new Set(backboneNodes.map((n) => n.id))
  const byId = new Map(nodes.map((n) => [n.id, n]))
  const backboneCallers = new Map<string, Set<string>>()
  const hasDirectedCaller = new Set<string>()
  for (const e of edges) {
    if (backboneIdSet.has(e.target)) {
      const src = byId.get(e.source)
      if (!src || src.layer === 'entry' || src.layer === 'platform') continue
      const set = backboneCallers.get(e.target) ?? new Set<string>()
      set.add(e.source)
      backboneCallers.set(e.target, set)
      if (!e.directionUnknown) hasDirectedCaller.add(e.target)
    }
  }
  const activeBackboneIds = new Set<string>()
  for (const b of backboneNodes) {
    if ((backboneCallers.get(b.id)?.size ?? 0) >= 3) {
      activeBackboneIds.add(b.id)
    }
  }
  const quietEdgeIds = new Set<string>()
  if (activeBackboneIds.size > 0) {
    for (const e of edges) {
      if (!activeBackboneIds.has(e.target)) continue
      const src = byId.get(e.source)
      if (!src || src.layer === 'entry' || src.layer === 'platform') continue
      quietEdgeIds.add(e.id)
    }
  }

  const annotatedNodes = nodes.map((n) => {
    if (!n.sharedBackbone || !n.badges?.some((b) => b === 'shared' || b.startsWith('shared ·'))) return n
    const inScope = backboneCallers.get(n.id)?.size ?? 0
    // Distinguish confirmed callers from undirected peers (e.g. Beyla without direction).
    const noun = hasDirectedCaller.has(n.id)
      ? inScope === 1
        ? 'caller'
        : 'callers'
      : inScope === 1
        ? 'peer'
        : 'peers'
    const updatedBadge = inScope > 0 ? `shared · ${inScope} ${noun}` : 'shared'
    return {
      ...n,
      badges: n.badges.map((b) => (b === 'shared' || b.startsWith('shared ·') ? updatedBadge : b)),
    }
  })

  return {
    nodes: annotatedNodes,
    backboneCallers,
    activeBackboneIds,
    quietEdgeIds,
  }
}

/**
 * Applies infrastructure visibility, optional domain focus, standalone hiding,
 * and edge-kind filters, while retaining server-contracted shortcuts across
 * folded platform intermediaries so hiding infrastructure never breaks
 * upstream->downstream business flow.
 */
export function deriveArchView(
  graph: ArchGraph,
  options: {
    focusedDomainId: string | null
    enabledEdgeKinds: Record<ArchEdgeKind, boolean>
    infraVisibility?: InfraVisibility
    hideStandalone?: boolean
  },
): DerivedArchView {
  const infraVis: InfraVisibility = options.infraVisibility ?? EMPTY_INFRA_VISIBILITY
  const revealedGroupSet = new Set(infraVis.revealedGroups)
  const revealedIdSet = new Set(infraVis.revealedIds)

  // 1. Assign stable domain IDs to platform nodes so revealed infrastructure
  //    renders inside first-class namespace-grouped domain boxes.
  const rawNodes = graph.nodes
  const rawGraphEdges = graph.edges
  const rawDomains = graph.domains

  const allNodes: ArchNode[] = rawNodes.map((n) => {
    if (n.layer !== 'platform') return n
    const effDomainId = infraDomainIdForGroup(infraGroupKeyForNode(n))
    if (effDomainId === n.domainId) return n
    return {
      ...n,
      domainId: effDomainId,
    }
  })

  const byId = new Map<string, ArchNode>()
  for (const n of allNodes) byId.set(n.id, n)

  // Auto-show infrastructure when the current scope contains NO business workloads
  // (service/worker/data) — a standalone Ingress/entry in monitoring/argocd must not
  // suppress auto-showing the infra workloads behind it.
  const hasBusinessWorkloads = allNodes.some(
    (n) => n.layer === 'service' || n.layer === 'worker' || n.layer === 'data',
  )
  const hasAnyPlatform = allNodes.some((n) => n.layer === 'platform')
  const autoShownInfra = !hasBusinessWorkloads && hasAnyPlatform

  const isPlatformRevealed = (n: ArchNode): boolean => {
    if (autoShownInfra || infraVis.showAll) return true
    if (revealedIdSet.has(n.id)) return true
    if (revealedGroupSet.has(infraGroupKeyForNode(n))) return true
    return false
  }

  // Determine which nodes are visible before domain scoping.
  const isNodeSuppressed = (n: ArchNode): boolean =>
    n.layer === 'platform' && !isPlatformRevealed(n)

  const platformNodes = allNodes.filter((n) => n.layer === 'platform')
  const revealedPlatformIds = new Set<string>()
  for (const n of platformNodes) {
    if (isPlatformRevealed(n)) revealedPlatformIds.add(n.id)
  }

  // 2. Collect direct edges and defer server-contracted platform shortcuts until
  //    rendered node visibility is finalized.
  const rawEdges = rawGraphEdges.filter((e) => byId.has(e.source) && byId.has(e.target))
  const edgeMap = new Map<string, ArchEdge>()
  const serverContractedEdges: ArchEdge[] = []

  for (const e of rawEdges) {
    const src = byId.get(e.source)!
    const dst = byId.get(e.target)!
    if (!isNodeSuppressed(src) && !isNodeSuppressed(dst)) {
      if (e.contracted) {
        // Defer server-contracted retention check until AFTER domain focus filtering
        // so focusing a group never drops a shortcut whose intermediary was filtered out.
        serverContractedEdges.push(e)
        continue
      }
      edgeMap.set(e.id, e)
    }
  }

  // Helper to decide whether a server-contracted shortcut should be kept against a target
  // set of actually-rendered nodes (only drop when an intermediary is visibly rendered).
  const retainServerContracted = (
    renderedNodeIds: Set<string>,
    renderedEdges: Map<string, ArchEdge>,
  ) => {
    const renderedPlatformNames = new Set<string>()
    for (const id of renderedNodeIds) {
      const n = byId.get(id)
      if (n && n.layer === 'platform') {
        renderedPlatformNames.add(n.name)
      }
    }
    // Index rendered edges by endpoint pair so server-contracted edges never duplicate direct edges.
    const edgeIdByPair = new Map<string, string>()
    for (const [id, re] of renderedEdges.entries()) {
      edgeIdByPair.set(`${re.source}->${re.target}`, id)
      if (re.directionUnknown) {
        edgeIdByPair.set(`${re.target}->${re.source}`, id)
      }
    }
    for (const e of serverContractedEdges) {
      if (!renderedNodeIds.has(e.source) || !renderedNodeIds.has(e.target)) continue
      if (renderedEdges.has(e.id)) continue
      // Only suppress the shortcut if its intermediary is actually rendered in this view.
      const anyIntermediaryRendered =
        Boolean(e.via && e.via.length > 0) &&
        e.via!.some((v) => renderedPlatformNames.has(v))
      if (anyIntermediaryRendered) continue
      const pairKey = `${e.source}->${e.target}`
      const existingId =
        edgeIdByPair.get(pairKey) ??
        (e.directionUnknown ? edgeIdByPair.get(`${e.target}->${e.source}`) : undefined)
      if (existingId) {
        const existing = renderedEdges.get(existingId)
        if (existing && !existing.contracted) continue
        renderedEdges.delete(existingId)
      }
      renderedEdges.set(e.id, e)
      edgeIdByPair.set(pairKey, e.id)
      if (e.directionUnknown) {
        edgeIdByPair.set(`${e.target}->${e.source}`, e.id)
      }
    }
  }

  // 3. Apply domain focus (keep domain nodes + directly connected External/Entry/Data/revealed-Infra neighbors!)
  let visibleNodes = allNodes.filter((n) => !isNodeSuppressed(n))
  const activeEdgeMap = new Map(edgeMap)

  if (options.focusedDomainId) {
    const inDomain = new Set(
      visibleNodes
        .filter((n) => n.domainId === options.focusedDomainId)
        .map((n) => n.id),
    )
    // Pull in directly connected external/entry/data/revealed-infrastructure neighbors so
    // focusing a domain keeps both its external dependencies and any revealed 1-hop infra.
    const expanded = new Set(inDomain)
    const candidateEdges = [...edgeMap.values(), ...serverContractedEdges]
    for (const e of candidateEdges) {
      if (inDomain.has(e.source)) {
        const t = byId.get(e.target)
        if (
          t &&
          !isNodeSuppressed(t) &&
          (t.layer === 'external' ||
            t.layer === 'entry' ||
            t.layer === 'data' ||
            t.layer === 'platform' ||
            t.sharedBackbone)
        ) {
          expanded.add(t.id)
        }
      }
      if (inDomain.has(e.target)) {
        const s = byId.get(e.source)
        if (s && !isNodeSuppressed(s) && (s.layer === 'external' || s.layer === 'entry' || s.layer === 'platform' || s.layer === 'data')) {
          expanded.add(s.id)
        }
      }
    }
    visibleNodes = visibleNodes.filter((n) => expanded.has(n.id))
    for (const [id, e] of activeEdgeMap.entries()) {
      if (!expanded.has(e.source) || !expanded.has(e.target)) activeEdgeMap.delete(id)
    }
  }

  const finalVisibleNodeIds = new Set(visibleNodes.map((n) => n.id))
  retainServerContracted(finalVisibleNodeIds, activeEdgeMap)
  let visibleEdges = Array.from(activeEdgeMap.values())

  // Count edge kinds before applying edge-kind filter so toggle badges stay informative
  const edgeCounts: Record<ArchEdgeKind, number> = {
    observed: 0,
    config: 0,
    inferred: 0,
  }
  for (const e of visibleEdges) {
    edgeCounts[e.kind] = (edgeCounts[e.kind] || 0) + 1
  }

  visibleEdges = visibleEdges.filter((e) => options.enabledEdgeKinds[e.kind])

  // Drop orphan External nodes when all their edges are filtered out
  const connected = new Set<string>()
  for (const e of visibleEdges) {
    connected.add(e.source)
    connected.add(e.target)
  }
  visibleNodes = visibleNodes.filter((n) => n.layer !== 'external' || connected.has(n.id))

  // Identify standalone (0-link) components in the active view and optionally hide them
  // so users on large/messy clusters can focus purely on the connected call graph.
  const standaloneNodes = visibleNodes.filter((n) => n.layer !== 'external' && !connected.has(n.id))
  const standaloneCount = standaloneNodes.length
  const hiddenStandaloneIds = new Set<string>()
  if (options.hideStandalone && standaloneNodes.length > 0) {
    for (const n of standaloneNodes) hiddenStandaloneIds.add(n.id)
    visibleNodes = visibleNodes.filter((n) => !hiddenStandaloneIds.has(n.id))
  }

  // Compute actually-rendered platform visibility AFTER domain scoping and standalone filter
  // so focused/filtered views never over-report unrendered infra or drop Health warnings.
  const renderedNodeIds = new Set(visibleNodes.map((n) => n.id))
  const visiblePlatformIds = new Set<string>()
  const hiddenPlatformNodes: ArchNode[] = []
  for (const n of platformNodes) {
    if (renderedNodeIds.has(n.id)) visiblePlatformIds.add(n.id)
    else hiddenPlatformNodes.push(n)
  }

  // Track cluster-wide connectivity (under active edge-kind filters) so domain list stays
  // accurate when hideStandalone is enabled even outside a focused domain.
  const allConnectedIds = new Set<string>()
  if (options.hideStandalone) {
    const fullEdgesMap = new Map(edgeMap)
    const allUnsuppressedIds = new Set<string>()
    for (const n of allNodes) {
      if (!isNodeSuppressed(n)) allUnsuppressedIds.add(n.id)
    }
    retainServerContracted(allUnsuppressedIds, fullEdgesMap)
    for (const e of fullEdgesMap.values()) {
      if (!options.enabledEdgeKinds[e.kind]) continue
      allConnectedIds.add(e.source)
      allConnectedIds.add(e.target)
    }
  }

  // Recompute domain counts and worst health status reflecting revealed
  // infrastructure groups (giving shown infra first-class domain boxes).
  const domainsById = new Map<string, ArchDomain>()
  for (const d of rawDomains) {
    domainsById.set(d.id, {
      ...d,
      nodeIds: [],
      counts: { entry: 0, service: 0, worker: 0, data: 0, external: 0, platform: 0 },
      status: 'neutral',
    })
  }
  for (const n of allNodes) {
    if (isNodeSuppressed(n) || n.layer === 'external' || !n.domainId) continue
    if (options.hideStandalone && !allConnectedIds.has(n.id)) continue
    let d = domainsById.get(n.domainId)
    if (!d) {
      const ns = infraGroupKeyForNode(n)
      const isInfraDomain = n.domainId.startsWith('dom:infra:')
      d = {
        id: n.domainId,
        name: ns,
        source: isInfraDomain ? 'infrastructure' : 'namespace',
        reason: isInfraDomain
          ? `Infrastructure workloads in ${ns}`
          : `Namespace ${ns}`,
        namespaces: n.namespace ? [n.namespace] : [],
        nodeIds: [],
        counts: { entry: 0, service: 0, worker: 0, data: 0, external: 0, platform: 0 },
        status: 'neutral',
      }
      domainsById.set(d.id, d)
    }
    d.nodeIds.push(n.id)
    d.counts[n.layer]++
    d.status = worstStatus(d.status, n.status)
  }
  const domains = Array.from(domainsById.values())
    .filter((d) => d.nodeIds.length > 0)
    .sort((a, b) => {
      const aInfra = a.source === 'infrastructure' ? 1 : 0
      const bInfra = b.source === 'infrastructure' ? 1 : 0
      if (aInfra !== bInfra) return aInfra - bInfra
      return b.nodeIds.length - a.nodeIds.length || a.name.localeCompare(b.name)
    })

  const quietState = computeBackboneQuietState(visibleNodes, visibleEdges)
  visibleNodes = quietState.nodes

  return {
    visibleNodes,
    visibleEdges,
    backboneCallers: quietState.backboneCallers,
    activeBackboneIds: quietState.activeBackboneIds,
    quietEdgeIds: quietState.quietEdgeIds,
    platformNodes,
    hiddenPlatformNodes,
    visiblePlatformIds,
    revealedPlatformIds,
    standaloneCount,
    hiddenStandaloneIds,
    effectiveById: byId,
    autoShownInfra,
    domains,
    edgeCounts,
  }
}

/**
 * Extracts an N-hop ego neighborhood around a focal node (Level-3 safety valve
 * when a single domain exceeds the full-graph draw budget).
 */
export function extractEgoSubgraph(
  nodes: ArchNode[],
  edges: ArchEdge[],
  focalId: string,
  hops: number,
  maxNodes = 48,
): { nodes: ArchNode[]; edges: ArchEdge[] } {
  const byId = new Map(nodes.map((n) => [n.id, n]))
  if (!byId.has(focalId)) {
    return { nodes: nodes.slice(0, maxNodes), edges: [] }
  }
  const adj = new Map<string, string[]>()
  for (const e of edges) {
    const a = adj.get(e.source) ?? []
    a.push(e.target)
    adj.set(e.source, a)
    const b = adj.get(e.target) ?? []
    b.push(e.source)
    adj.set(e.target, b)
  }

  const visited = new Set<string>([focalId])
  let frontier = [focalId]
  for (let d = 0; d < hops && frontier.length > 0 && visited.size < maxNodes; d++) {
    const next: string[] = []
    for (const u of frontier) {
      for (const v of adj.get(u) ?? []) {
        if (!visited.has(v) && byId.has(v)) {
          visited.add(v)
          next.push(v)
          if (visited.size >= maxNodes) break
        }
      }
      if (visited.size >= maxNodes) break
    }
    frontier = next
  }

  // If the focal node is completely isolated (no edges), include up to 12 peers
  // from the same scope so the canvas isn't a lone single box.
  if (visited.size === 1) {
    for (const n of nodes) {
      visited.add(n.id)
      if (visited.size >= Math.min(12, maxNodes)) break
    }
  }

  return {
    nodes: nodes.filter((n) => visited.has(n.id)),
    edges: edges.filter((e) => visited.has(e.source) && visited.has(e.target)),
  }
}

export function layerLabel(layer: ArchLayer): string {
  switch (layer) {
    case 'entry':
      return 'Entry'
    case 'service':
      return 'Service'
    case 'worker':
      return 'Worker'
    case 'data':
      return 'Data'
    case 'external':
      return 'External'
    case 'platform':
      return 'Platform'
  }
}

export interface ArchLensNodeDecoration {
  dimmed?: boolean
  ring?: 'error' | 'warning' | 'info' | 'success' | 'accent'
  pill?: {
    label: string
    tone: 'error' | 'warning' | 'info' | 'success' | 'neutral'
    tip: string
  }
}

export interface ArchLensEdgeDecoration {
  dimmed?: boolean
  stroke?: string
  strokeWidth?: number
  label?: string
  /** Explicit severity for reducing aggregated edge bundles and deciding whether quiet edges auto-surface. */
  severity?: 'error' | 'warning'
}

export function isSevereLensEdgeDeco(deco?: ArchLensEdgeDecoration): boolean {
  return Boolean(deco && !deco.dimmed && (deco.severity === 'error' || deco.severity === 'warning'))
}

export interface ArchLensOverlay {
  lens: ArchLens
  nodes: Map<string, ArchLensNodeDecoration>
  edges: Map<string, ArchLensEdgeDecoration>
  summaryParts: string[]
  caveat?: string
}

export function formatRelativeAge(isoTimestamp: string, nowMs = Date.now()): string {
  const ts = Date.parse(isoTimestamp)
  if (Number.isNaN(ts)) return 'recently'
  const diffSec = Math.max(0, Math.floor((nowMs - ts) / 1000))
  if (diffSec < 60) return `${diffSec}s ago`
  const diffMin = Math.floor(diffSec / 60)
  if (diffMin < 60) return `${diffMin}m ago`
  const diffHr = Math.floor(diffMin / 60)
  if (diffHr < 48) return `${diffHr}h ago`
  return `${Math.floor(diffHr / 24)}d ago`
}

interface ComputeLensOptions {
  nowMs?: number
  signalsLoading?: boolean
  signalsSupported?: boolean
  signalsCheckFailed?: boolean
  signalsError?: boolean
  /** True when the rendered diagram is a filtered/ego subset of the full scope. */
  scopeFiltered?: boolean
  /** True when live traffic is actively feeding observed edges. */
  trafficActive?: boolean
  /** Line kinds currently hidden by the user's Lines filter toggles. */
  hiddenEdgeKinds?: Partial<Record<ArchEdgeKind, boolean>>
  /** Number of unhealthy/degraded workloads currently folded away in Infrastructure. */
  hiddenInfraFaultCount?: number
  /** Number of unhealthy/degraded workloads currently hidden by Hide standalone. */
  hiddenStandaloneFaultCount?: number
}

const STROKE_ERROR = 'var(--color-rose-500, #F43F5E)'
const STROKE_WARNING = 'var(--color-amber-500, #F59E0B)'

/**
 * Pure client-side visual overlay for mutually-exclusive Architecture lenses.
 * Never mutates layout coordinates or triggers ELK reflow; returns null in default
 * 'structure' mode so default UX stays completely unchanged.
 */
export function computeLensOverlay(
  lens: ArchLens,
  nodes: ArchNode[],
  edges: ArchEdge[],
  coverage?: ArchCoverage,
  options: ComputeLensOptions = {},
): ArchLensOverlay | null {
  if (lens === 'structure') return null

  const opts = options
  const nowMs = opts.nowMs ?? Date.now()
  const scopeNoun = opts.scopeFiltered ? 'displayed workloads' : 'workloads'

  const nodeDeco = new Map<string, ArchLensNodeDecoration>()
  const edgeDeco = new Map<string, ArchLensEdgeDecoration>()

  // Honest availability states for signals-backed lenses before drawing conclusions.
  if (lens === 'health' || lens === 'policy') {
    if (opts.signalsSupported === false) {
      return {
        lens,
        nodes: nodeDeco,
        edges: edgeDeco,
        summaryParts: ['Requires a newer Radar version'],
        caveat:
          lens === 'health'
            ? 'Upgrade Radar on this cluster to view live pod fault and recent-change signals.'
            : 'Upgrade Radar on this cluster to evaluate Kubernetes NetworkPolicy and pod posture signals.',
      }
    }
    if (opts.signalsCheckFailed) {
      return {
        lens,
        nodes: nodeDeco,
        edges: edgeDeco,
        summaryParts: ["Couldn't verify Radar signal support"],
        caveat: 'Refresh to check cluster capabilities before loading live signals.',
      }
    }
    if (!coverage?.signalsIncluded) {
      if (opts.signalsError) {
        return {
          lens,
          nodes: nodeDeco,
          edges: edgeDeco,
          summaryParts: [
            lens === 'health'
              ? 'Health & Changes signals failed to load'
              : 'Entry & Policy signals failed to load',
          ],
          caveat: 'Retry to fetch live pod, policy, and change signals for this scope.',
        }
      }
      if (opts.signalsLoading) {
        return {
          lens,
          nodes: nodeDeco,
          edges: edgeDeco,
          summaryParts: [
            lens === 'health'
              ? 'Loading Health & Changes signals…'
              : 'Loading Entry & Policy signals…',
          ],
        }
      }
      return {
        lens,
        nodes: nodeDeco,
        edges: edgeDeco,
        summaryParts: ['Live signals unavailable for this view'],
        caveat: 'Switch to Diagram or refresh to load live pod, policy, and change signals.',
      }
    }
  }

  if (lens === 'health') {
    const unhealthyIds = new Set<string>()
    const degradedIds = new Set<string>()
    const changedIds = new Set<string>()
    for (const n of nodes) {
      const unhealthyPods = n.signals?.unhealthyPods ?? 0
      const degradedPods = n.signals?.degradedPods ?? 0
      if (n.status === 'unhealthy' || unhealthyPods > 0) {
        unhealthyIds.add(n.id)
      } else if (n.status === 'degraded' || degradedPods > 0) {
        degradedIds.add(n.id)
      }
      if (n.signals?.recentChange) {
        changedIds.add(n.id)
      }
    }

    // Trace upstream impact ONLY from severe unhealthy seeds and ONLY across verified
    // config/observed directed edges (never inferred env/KEDA edges, rejected routes,
    // or contracted shortcuts, and never from merely degraded replicas or healthy rollouts).
    const inboundTrustedByTarget = new Map<string, ArchEdge[]>()
    for (const e of edges) {
      if ((e.kind !== 'config' && e.kind !== 'observed') || e.contracted || e.directionUnknown || e.routeRejected) {
        continue
      }
      const list = inboundTrustedByTarget.get(e.target) ?? []
      list.push(e)
      inboundTrustedByTarget.set(e.target, list)
    }

    const impactedDepth = new Map<string, number>()
    const impactedEdgeIds = new Set<string>()
    const queue: Array<{ id: string; depth: number }> = Array.from(unhealthyIds).map((id) => ({ id, depth: 0 }))
    const visited = new Set<string>(unhealthyIds)
    while (queue.length > 0) {
      const { id: cur, depth } = queue.shift()!
      for (const e of inboundTrustedByTarget.get(cur) ?? []) {
        impactedEdgeIds.add(e.id)
        if (!visited.has(e.source)) {
          visited.add(e.source)
          const nextDepth = depth + 1
          impactedDepth.set(e.source, nextDepth)
          queue.push({ id: e.source, depth: nextDepth })
        }
      }
    }

    const hasFocus = unhealthyIds.size > 0 || degradedIds.size > 0 || changedIds.size > 0
    let impactedEntryCount = 0

    for (const n of nodes) {
      const isUnhealthy = unhealthyIds.has(n.id)
      const isDegraded = degradedIds.has(n.id)
      const depth = impactedDepth.get(n.id)
      const rc = n.signals?.recentChange
      const unhealthyPods = n.signals?.unhealthyPods ?? 0
      const degradedPods = n.signals?.degradedPods ?? 0

      if (isUnhealthy) {
        const label =
          unhealthyPods > 0
            ? `${unhealthyPods} unhealthy pod${unhealthyPods === 1 ? '' : 's'}`
            : 'Unhealthy'
        nodeDeco.set(n.id, {
          ring: 'error',
          pill: {
            label,
            tone: 'error',
            tip: rc
              ? `${label} · Changed ${formatRelativeAge(rc.timestamp, nowMs)}: ${rc.summary}`
              : `${label} (${n.reason})`,
          },
        })
      } else if (isDegraded) {
        const label =
          degradedPods > 0
            ? `${degradedPods} degraded pod${degradedPods === 1 ? '' : 's'}`
            : 'Degraded'
        nodeDeco.set(n.id, {
          ring: 'warning',
          pill: {
            label,
            tone: 'warning',
            tip: rc
              ? `${label} · Changed ${formatRelativeAge(rc.timestamp, nowMs)}: ${rc.summary}`
              : `${label} (${n.reason})`,
          },
        })
      } else if (depth !== undefined) {
        const isEntry = n.layer === 'entry'
        if (isEntry) impactedEntryCount++
        const isDirect = depth === 1
        const baseLabel = isDirect
          ? isEntry
            ? 'Impacted route'
            : 'Upstream caller'
          : isEntry
            ? 'Transitive route'
            : 'Transitive caller'
        const changeSuffix = rc ? ` · Changed ${formatRelativeAge(rc.timestamp, nowMs)}` : ''
        nodeDeco.set(n.id, {
          ring: 'warning',
          pill: {
            label: `${baseLabel}${changeSuffix}`,
            tone: isDirect ? 'warning' : 'neutral',
            tip:
              (isDirect
                ? isEntry
                  ? 'Configured route directly targeting an unhealthy component'
                  : 'Observed or configured caller of an unhealthy component'
                : `Transitively depends on an unhealthy component (${depth} verified hops)`) +
              (rc ? ` · Changed ${formatRelativeAge(rc.timestamp, nowMs)}: ${rc.summary}` : ''),
          },
        })
      } else if (rc) {
        const age = formatRelativeAge(rc.timestamp, nowMs)
        nodeDeco.set(n.id, {
          ring: 'info',
          pill: {
            label: `Changed ${age}`,
            tone: 'info',
            tip: `Recent meaningful change (${age}): ${rc.summary}`,
          },
        })
      } else if (hasFocus) {
        nodeDeco.set(n.id, { dimmed: true })
      }
    }

    for (const e of edges) {
      if (impactedEdgeIds.has(e.id)) {
        const isDirectToFault = unhealthyIds.has(e.target)
        edgeDeco.set(e.id, {
          stroke: isDirectToFault ? STROKE_ERROR : STROKE_WARNING,
          strokeWidth: isDirectToFault ? 2.6 : 2.1,
          severity: isDirectToFault ? 'error' : 'warning',
        })
      } else if (hasFocus) {
        edgeDeco.set(e.id, { dimmed: true })
      }
    }

    const healthComplete = Boolean(coverage?.workloadsComplete && coverage?.podsComplete)
    const changesComplete = Boolean(coverage?.changesAvailable && coverage?.changesComplete)

    const summaryParts: string[] = []
    if (unhealthyIds.size > 0) {
      summaryParts.push(`${unhealthyIds.size} unhealthy`)
    }
    if (degradedIds.size > 0) {
      summaryParts.push(`${degradedIds.size} degraded`)
    }
    if (unhealthyIds.size === 0 && degradedIds.size === 0) {
      if (healthComplete) {
        summaryParts.push(`No faults detected in ${scopeNoun}`)
      } else {
        summaryParts.push(`No faults detected in ${scopeNoun} (partial visibility)`)
      }
    }
    if (impactedEntryCount > 0) {
      summaryParts.push(`${impactedEntryCount} impacted route${impactedEntryCount === 1 ? '' : 's'}`)
    }
    if (changedIds.size > 0) {
      summaryParts.push(`${changedIds.size} changed in last 24h`)
    } else if (unhealthyIds.size === 0 && degradedIds.size === 0 && changesComplete) {
      summaryParts.push('no visible changes in last 24h')
    }
    if (opts.hiddenInfraFaultCount && opts.hiddenInfraFaultCount > 0) {
      summaryParts.push(`+${opts.hiddenInfraFaultCount} unhealthy/degraded in hidden Infrastructure`)
    }
    if (opts.hiddenStandaloneFaultCount && opts.hiddenStandaloneFaultCount > 0) {
      summaryParts.push(`+${opts.hiddenStandaloneFaultCount} in hidden standalone`)
    }

    const caveats: string[] = []
    if (!coverage?.podsComplete) {
      caveats.push('Pod health visibility is restricted or incomplete for this scope.')
    }
    if (!coverage?.changesAvailable) {
      caveats.push('Recent change history is unavailable right now.')
    } else if (!coverage.changesComplete) {
      caveats.push('Recent change history is partial or capped for this 24h window.')
    }
    if (opts.hiddenEdgeKinds?.config || opts.hiddenEdgeKinds?.observed) {
      caveats.push('Line filters are hiding some configured or observed links used for impact tracing.')
    } else if (!opts.trafficActive && coverage?.trafficStatus !== 'active' && unhealthyIds.size > 0) {
      caveats.push('Impact tracing follows configured routes and observed traffic only (inferred links excluded).')
    }

    return {
      lens,
      nodes: nodeDeco,
      edges: edgeDeco,
      summaryParts,
      caveat: caveats.length > 0 ? caveats.join(' ') : undefined,
    }
  }

  if (lens === 'policy') {
    // Distinguish 1-hop DIRECT accepted Entry backends (configured non-rejected Entry -> target
    // edges only) from deeper downstream dependencies reached via observed/configured service calls.
    // Exposure & privileged counts apply ONLY to direct accepted entry backends.
    const entryIds = new Set<string>(nodes.filter((n) => n.layer === 'entry').map((n) => n.id))
    const directEntryIds = new Set<string>()
    const directEntryEdgeIds = new Set<string>()
    const rejectedEntryEdgeIds = new Set<string>()
    const outTrusted = new Map<string, ArchEdge[]>()

    for (const e of edges) {
      if ((e.kind !== 'config' && e.kind !== 'observed') || e.contracted || e.directionUnknown) continue
      if (entryIds.has(e.source) && e.kind === 'config') {
        if (e.routeRejected) {
          rejectedEntryEdgeIds.add(e.id)
          continue
        }
        directEntryIds.add(e.target)
        directEntryEdgeIds.add(e.id)
      }
      if (e.routeRejected) continue
      const list = outTrusted.get(e.source) ?? []
      list.push(e)
      outTrusted.set(e.source, list)
    }

    const downstreamDepth = new Map<string, number>()
    const downstreamEdgeIds = new Set<string>()
    // depth 0 on directEntryIds -> first downstream service is 1 hop downstream of an entry backend.
    const queue: Array<{ id: string; depth: number }> = Array.from(directEntryIds).map((id) => ({ id, depth: 0 }))
    const visited = new Set<string>([...entryIds, ...directEntryIds])
    while (queue.length > 0) {
      const { id: cur, depth } = queue.shift()!
      for (const e of outTrusted.get(cur) ?? []) {
        if (!directEntryEdgeIds.has(e.id)) {
          downstreamEdgeIds.add(e.id)
        }
        if (!visited.has(e.target)) {
          visited.add(e.target)
          const nextDepth = depth + 1
          downstreamDepth.set(e.target, nextDepth)
          queue.push({ id: e.target, depth: nextDepth })
        }
      }
    }

    const podsComplete = Boolean(coverage?.podsComplete)
    const npComplete = Boolean(podsComplete && coverage?.networkPoliciesComplete)
    let selectedNetPolCount = 0
    let directNoNetPolCount = 0
    let directPrivilegedOrHostCount = 0
    let evaluatedAnyNetPol = false

    for (const n of nodes) {
      const isEntry = entryIds.has(n.id)
      const isDirectEntry = directEntryIds.has(n.id)
      const downHops = downstreamDepth.get(n.id)
      const np = n.signals?.networkPolicy
      const isPrivileged = Boolean(n.signals?.privileged)
      const isHostNet = Boolean(n.signals?.hostNetwork)
      const isWorkload =
        n.layer === 'service' ||
        n.layer === 'worker' ||
        n.layer === 'data' ||
        n.layer === 'platform'
      const hasEvaluatedNetPol = isWorkload && np !== undefined
      if (hasEvaluatedNetPol) evaluatedAnyNetPol = true

      if (isEntry) {
        nodeDeco.set(n.id, { ring: 'accent' })
        continue
      }

      if (isDirectEntry && (isPrivileged || isHostNet)) {
        directPrivilegedOrHostCount++
        const postureTag =
          isPrivileged && isHostNet
            ? 'Privileged · Host network'
            : isPrivileged
              ? 'Privileged'
              : 'Host network'
        nodeDeco.set(n.id, {
          ring: isPrivileged ? 'error' : 'warning',
          pill: {
            label: `Entry backend · ${postureTag}`,
            tone: isPrivileged ? 'error' : 'warning',
            tip: isHostNet && !isPrivileged
              ? 'Direct backend of a configured entry route using hostNetwork (bypasses core Kubernetes NetworkPolicies)'
              : 'Direct backend of a configured entry route running a privileged container',
          },
        })
        if (hasEvaluatedNetPol) {
          if (np.ingressIsolated || np.egressIsolated) {
            selectedNetPolCount++
          } else {
            // Even on mixed hostNetwork + ordinary pods, evaluated ordinary pods have no matching NetPol.
            directNoNetPolCount++
          }
        }
        continue
      }

      if (hasEvaluatedNetPol) {
        const hasPolicy = Boolean(np.ingressIsolated || np.egressIsolated)
        if (hasPolicy) selectedNetPolCount++
        if (!hasPolicy && isDirectEntry) directNoNetPolCount++

        if (hasPolicy) {
          const scopeLabel =
            np.ingressIsolated && np.egressIsolated
              ? 'K8s NetPol (in/out)'
              : np.ingressIsolated
                ? 'K8s NetPol (in)'
                : 'K8s NetPol (out)'
          nodeDeco.set(n.id, {
            ring: isDirectEntry ? 'accent' : undefined,
            pill: {
              label: np.mixedReplicas ? `${scopeLabel} · mixed` : scopeLabel,
              tone: 'neutral',
              tip: `Selected by Kubernetes NetworkPolicy: ${(np.policyNames ?? []).join(', ') || 'matched'} (selector match — inspect rules to verify allow/deny scope)${np.mixedReplicas ? '; selection differs across replicas' : ''}`,
            },
          })
        } else if (isDirectEntry) {
          nodeDeco.set(n.id, {
            ring: 'warning',
            pill: {
              label: 'Entry backend · No K8s NetPol',
              tone: 'warning',
              tip: 'Direct backend of a configured entry route with no matching core Kubernetes NetworkPolicy',
            },
          })
        } else if (n.layer === 'data') {
          nodeDeco.set(n.id, {
            pill: {
              label: 'No K8s NetPol',
              tone: 'warning',
              tip: 'Data store with no matching core Kubernetes NetworkPolicy',
            },
          })
        } else if (downHops !== undefined) {
          nodeDeco.set(n.id, {
            pill: {
              label: 'Downstream of entry',
              tone: 'neutral',
              tip: `Called ${downHops} ${downHops === 1 ? 'hop' : 'hops'} downstream of an entry backend (not directly routed from ingress)`,
            },
          })
        } else if (entryIds.size > 0) {
          nodeDeco.set(n.id, { dimmed: true })
        }
      } else if (isDirectEntry) {
        nodeDeco.set(n.id, {
          ring: 'accent',
          pill: {
            label: 'Entry backend',
            tone: 'info',
            tip: 'Direct backend of a configured Ingress, Gateway, or LoadBalancer route',
          },
        })
      } else if (downHops !== undefined) {
        nodeDeco.set(n.id, {
          pill: {
            label: 'Downstream of entry',
            tone: 'neutral',
            tip: `Called ${downHops} ${downHops === 1 ? 'hop' : 'hops'} downstream of an entry backend (not directly routed from ingress)`,
          },
        })
      } else if (entryIds.size > 0) {
        nodeDeco.set(n.id, { dimmed: true })
      }
    }

    for (const e of edges) {
      if (directEntryEdgeIds.has(e.id)) {
        edgeDeco.set(e.id, { stroke: 'var(--accent)', strokeWidth: 2.5 })
      } else if (rejectedEntryEdgeIds.has(e.id)) {
        edgeDeco.set(e.id, { stroke: STROKE_WARNING, strokeWidth: 1.8, label: 'Route rejected', severity: 'warning' })
      } else if (downstreamEdgeIds.has(e.id)) {
        edgeDeco.set(e.id, { stroke: 'var(--accent)', strokeWidth: 1.8 })
      } else if (entryIds.size > 0) {
        edgeDeco.set(e.id, { dimmed: true })
      }
    }

    const summaryParts: string[] = opts.hiddenEdgeKinds?.config
      ? ['Route lines hidden by line filter']
      : [`${directEntryIds.size} entry backend${directEntryIds.size === 1 ? '' : 's'}`]
    if (!opts.hiddenEdgeKinds?.config && downstreamDepth.size > 0) {
      summaryParts.push(`${downstreamDepth.size} downstream`)
    }
    if (npComplete || evaluatedAnyNetPol) {
      summaryParts.push(`${selectedNetPolCount} selected by K8s NetPol`)
      if (directNoNetPolCount > 0) {
        summaryParts.push(`${directNoNetPolCount} entry backend${directNoNetPolCount === 1 ? '' : 's'} without K8s NetPol`)
      }
    }
    if (directPrivilegedOrHostCount > 0) {
      summaryParts.push(`${directPrivilegedOrHostCount} privileged/hostNetwork entry backend${directPrivilegedOrHostCount === 1 ? '' : 's'}`)
    }
    if (rejectedEntryEdgeIds.size > 0) {
      summaryParts.push(`${rejectedEntryEdgeIds.size} rejected route link${rejectedEntryEdgeIds.size === 1 ? '' : 's'} excluded`)
    }

    const caveats: string[] = []
    if (!podsComplete) {
      caveats.push(
        evaluatedAnyNetPol || directPrivilegedOrHostCount > 0
          ? 'Pod visibility is partial — NetworkPolicy and posture are shown only for authorized namespaces.'
          : 'Pod visibility is restricted or incomplete — NetworkPolicy and container posture signals are withheld.',
      )
    } else if (!npComplete) {
      caveats.push(
        evaluatedAnyNetPol
          ? 'Kubernetes NetworkPolicy visibility is partial across namespaces in this scope.'
          : 'Kubernetes NetworkPolicies are restricted or still syncing for this scope.',
      )
    } else if (coverage?.cniPolicyCRDsDetected) {
      caveats.push('Showing core Kubernetes NetworkPolicies only — Cilium or Calico policy CRDs are detected on this cluster.')
    }
    if (opts.hiddenEdgeKinds?.observed) {
      caveats.push('Live traffic lines are hidden — downstream dependencies discovered via traffic are omitted.')
    }

    return {
      lens,
      nodes: nodeDeco,
      edges: edgeDeco,
      summaryParts,
      caveat: caveats.length > 0 ? caveats.join(' ') : undefined,
    }
  }

  return null
}
