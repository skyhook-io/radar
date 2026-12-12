import type {
  ArchDomain,
  ArchDomainEdge,
  ArchEdge,
  ArchEdgeKind,
  ArchGraph,
  ArchLayer,
  ArchNode,
  ArchUserOverrides,
} from './architectureTypes'

const STORAGE_PREFIX = 'radar:architecture:overrides:'

export function loadArchOverrides(clusterKey: string): ArchUserOverrides {
  try {
    const raw = localStorage.getItem(STORAGE_PREFIX + (clusterKey || 'default'))
    if (!raw) return { layers: {}, hiddenIds: [] }
    const parsed = JSON.parse(raw) as Partial<ArchUserOverrides>
    return {
      layers: parsed.layers && typeof parsed.layers === 'object' ? parsed.layers : {},
      hiddenIds: Array.isArray(parsed.hiddenIds) ? parsed.hiddenIds : [],
    }
  } catch {
    return { layers: {}, hiddenIds: [] }
  }
}

export function saveArchOverrides(clusterKey: string, overrides: ArchUserOverrides): void {
  try {
    const key = STORAGE_PREFIX + (clusterKey || 'default')
    if (Object.keys(overrides.layers).length === 0 && overrides.hiddenIds.length === 0) {
      localStorage.removeItem(key)
      return
    }
    localStorage.setItem(key, JSON.stringify(overrides))
  } catch {
    // Ignore storage quota / private-mode errors
  }
}

export interface DerivedArchView {
  visibleNodes: ArchNode[]
  visibleEdges: ArchEdge[]
  backboneNodes: ArchNode[]
  backboneCallers: Map<string, Set<string>>
  platformNodes: ArchNode[]
  hiddenUserNodes: ArchNode[]
  domains: ArchDomain[]
  domainEdges: ArchDomainEdge[]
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
 * Applies local user overrides (layer reassignment + hidden nodes), optional
 * domain focus, and edge-kind filters, while transitively contracting edges
 * across hidden intermediaries (Datadog pattern) so hiding a node never breaks
 * upstream->downstream business flow.
 */
export function deriveArchView(
  graph: ArchGraph,
  overrides: ArchUserOverrides,
  options: {
    focusedDomainId: string | null
    enabledEdgeKinds: Record<ArchEdgeKind, boolean>
    showPlatformNodes: boolean
  },
): DerivedArchView {
  const hiddenSet = new Set(overrides.hiddenIds)

  // 1. Apply layer overrides on cloned nodes (defensively handle null/missing arrays on empty graphs)
  const rawNodes = Array.isArray(graph.nodes) ? graph.nodes : []
  const rawGraphEdges = Array.isArray(graph.edges) ? graph.edges : []
  const rawDomains = Array.isArray(graph.domains) ? graph.domains : []

  const allNodes: ArchNode[] = rawNodes.map((n) => {
    const forced = overrides.layers[n.id]
    if (!forced || forced === n.layer) return n
    return {
      ...n,
      layer: forced,
      reason: `Reclassified to ${forced} by user (was ${n.layer})`,
    }
  })

  const byId = new Map<string, ArchNode>()
  for (const n of allNodes) byId.set(n.id, n)

  // Determine which nodes are visible before domain scoping
  const isNodeSuppressed = (n: ArchNode): boolean => {
    if (hiddenSet.has(n.id)) return true
    if (!options.showPlatformNodes && n.layer === 'platform') return true
    return false
  }

  const platformNodes = allNodes.filter((n) => n.layer === 'platform')
  const hiddenUserNodes = allNodes.filter((n) => hiddenSet.has(n.id))

  // 2. Compute transitive edge contraction over suppressed nodes (1-2 hops)
  const rawEdges = rawGraphEdges.filter((e) => byId.has(e.source) && byId.has(e.target))
  const edgeMap = new Map<string, ArchEdge>()

  // Track names of currently visible nodes so a server-contracted edge whose
  // intermediary was promoted back to visible (local role override) is dropped
  // instead of leaving a duplicate shortcut beside the restored real hops.
  const visibleNodeNames = new Set<string>()
  for (const n of allNodes) {
    if (!isNodeSuppressed(n)) visibleNodeNames.add(n.name)
  }

  for (const e of rawEdges) {
    const src = byId.get(e.source)!
    const dst = byId.get(e.target)!
    if (!isNodeSuppressed(src) && !isNodeSuppressed(dst)) {
      if (e.contracted) {
        if (options.showPlatformNodes) continue
        if (e.via && e.via.length > 0 && e.via.some((v) => visibleNodeNames.has(v))) continue
      }
      edgeMap.set(e.id, e)
    }
  }

  // Build adjacency for suppressed nodes to contract user-hidden or platform bridges.
  // Guard against quadratic fan-out: if a suppressed infra hub (e.g. otel-collector or
  // shared mesh gateway) has inCount * outCount > MAX_CONTRACTION_PRODUCT, skip contracting
  // through it so hiding a hub can never synthesize thousands of spurious edges.
  const MAX_CONTRACTION_PRODUCT = 64
  const MAX_CONTRACTED_EDGES = 500
  const adjByNode = new Map<string, Array<{ peer: string; edge: ArchEdge }>>()
  const visibleInToSuppressed = new Map<string, number>()
  const visibleOutFromSuppressed = new Map<string, number>()
  const pushAdj = (from: string, peer: string, edge: ArchEdge) => {
    const list = adjByNode.get(from) ?? []
    list.push({ peer, edge })
    adjByNode.set(from, list)
  }
  for (const e of rawEdges) {
    if (e.contracted) continue
    pushAdj(e.source, e.target, e)
    // Undirected links (directionUnknown) must be traversable from either endpoint so
    // hiding an intermediary never drops an A -- mid -- B link based on stored endpoint order.
    if (e.directionUnknown) {
      pushAdj(e.target, e.source, e)
    }
    const src = byId.get(e.source)
    const dst = byId.get(e.target)
    if (src && dst) {
      if (!isNodeSuppressed(src) && isNodeSuppressed(dst)) {
        visibleInToSuppressed.set(dst.id, (visibleInToSuppressed.get(dst.id) ?? 0) + 1)
        if (e.directionUnknown) {
          visibleOutFromSuppressed.set(dst.id, (visibleOutFromSuppressed.get(dst.id) ?? 0) + 1)
        }
      }
      if (isNodeSuppressed(src) && !isNodeSuppressed(dst)) {
        visibleOutFromSuppressed.set(src.id, (visibleOutFromSuppressed.get(src.id) ?? 0) + 1)
        if (e.directionUnknown) {
          visibleInToSuppressed.set(src.id, (visibleInToSuppressed.get(src.id) ?? 0) + 1)
        }
      }
    }
  }

  let contractedAdded = 0
  for (const src of allNodes) {
    if (contractedAdded >= MAX_CONTRACTED_EDGES) break
    if (isNodeSuppressed(src)) continue
    for (const h1 of adjByNode.get(src.id) ?? []) {
      if (contractedAdded >= MAX_CONTRACTED_EDGES) break
      const e1 = h1.edge
      const mid1 = byId.get(h1.peer)
      if (!mid1 || !isNodeSuppressed(mid1)) continue
      const inDeg = visibleInToSuppressed.get(mid1.id) ?? 0
      const outDeg = visibleOutFromSuppressed.get(mid1.id) ?? 0
      if (inDeg * outDeg > MAX_CONTRACTION_PRODUCT) continue
      for (const h2 of adjByNode.get(mid1.id) ?? []) {
        if (contractedAdded >= MAX_CONTRACTED_EDGES) break
        const e2 = h2.edge
        const dst = byId.get(h2.peer)
        if (!dst || dst.id === src.id) continue
        if (!isNodeSuppressed(dst)) {
          const id = `${src.id}->${dst.id}`
          const revId = `${dst.id}->${src.id}`
          const dirUnknown = Boolean(e1.directionUnknown || e2.directionUnknown)
          if (!edgeMap.has(id) && (!dirUnknown || !edgeMap.has(revId))) {
            // Contracted transitive paths through hidden intermediaries are always
            // 'inferred': separately observing A->mid and mid->B does not prove A->B.
            edgeMap.set(id, {
              id,
              source: src.id,
              target: dst.id,
              kind: 'inferred',
              protocol: e2.protocol || e1.protocol,
              port: e2.port || e1.port,
              via: [mid1.name],
              contracted: true,
              ...(dirUnknown ? { directionUnknown: true } : {}),
              evidence: [`Inferred path via hidden ${mid1.name}`],
            })
            contractedAdded++
          }
        }
      }
    }
  }

  // 3. Apply domain focus (keep domain nodes + directly connected External/Entry neighbors!)
  let visibleNodes = allNodes.filter((n) => !isNodeSuppressed(n))
  let visibleEdges = Array.from(edgeMap.values())

  if (options.focusedDomainId) {
    const inDomain = new Set(
      visibleNodes
        .filter((n) => n.domainId === options.focusedDomainId)
        .map((n) => n.id),
    )
    // Pull in directly connected external/entry/cross-domain neighbors so the focused
    // domain still shows its external dependencies (e.g. Auth0) and entrypoints.
    const expanded = new Set(inDomain)
    for (const e of visibleEdges) {
      if (inDomain.has(e.source)) {
        const t = byId.get(e.target)
        if (t && (t.layer === 'external' || t.layer === 'entry' || t.layer === 'data')) {
          expanded.add(t.id)
        }
      }
      if (inDomain.has(e.target)) {
        const s = byId.get(e.source)
        if (s && (s.layer === 'external' || s.layer === 'entry' || (e.directionUnknown && s.layer === 'data'))) {
          expanded.add(s.id)
        }
      }
    }
    visibleNodes = visibleNodes.filter((n) => expanded.has(n.id))
    visibleEdges = visibleEdges.filter((e) => expanded.has(e.source) && expanded.has(e.target))
  }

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

  // Recompute domain counts and worst health status reflecting current local overrides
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
    const d = domainsById.get(n.domainId)
    if (!d) continue
    d.nodeIds.push(n.id)
    d.counts[n.layer]++
    d.status = worstStatus(d.status, n.status)
  }
  const domains = Array.from(domainsById.values())
    .filter((d) => d.nodeIds.length > 0)
    .sort((a, b) => b.nodeIds.length - a.nodeIds.length || a.name.localeCompare(b.name))

  // Recompute aggregated domainEdges from the effective post-override graph so Overview
  // always agrees with local role changes and hidden nodes.
  const allVisibleEdges = Array.from(edgeMap.values()).filter((e) => options.enabledEdgeKinds[e.kind])
  const domEdgeAcc = new Map<
    string,
    ArchDomainEdge & { protoSet: Set<string>; hasDirected: boolean; hasUnoriented: boolean }
  >()
  for (const e of allVisibleEdges) {
    const src = byId.get(e.source)
    const dst = byId.get(e.target)
    if (!src || !dst || isNodeSuppressed(src) || isNodeSuppressed(dst)) continue
    const srcGroup = src.sharedBackbone || src.layer === 'external' ? src.id : src.domainId
    const dstGroup = dst.sharedBackbone || dst.layer === 'external' ? dst.id : dst.domainId
    if (!srcGroup || !dstGroup || srcGroup === dstGroup) continue
    const key = `${srcGroup}->${dstGroup}`
    let acc = domEdgeAcc.get(key)
    if (!acc) {
      acc = {
        id: `de:${key}`,
        source: srcGroup,
        target: dstGroup,
        linkCount: 0,
        observedCount: 0,
        configCount: 0,
        inferredCount: 0,
        protocols: [],
        requestRate: 0,
        connections: 0,
        health: 'ok',
        protoSet: new Set<string>(),
        hasDirected: false,
        hasUnoriented: false,
      }
      domEdgeAcc.set(key, acc)
    }
    acc.linkCount++
    if (e.directionUnknown) acc.hasUnoriented = true
    else acc.hasDirected = true
    if (e.kind === 'observed') acc.observedCount = (acc.observedCount ?? 0) + 1
    else if (e.kind === 'config') acc.configCount = (acc.configCount ?? 0) + 1
    else acc.inferredCount = (acc.inferredCount ?? 0) + 1
    if (e.protocol) acc.protoSet.add(e.protocol)
    if (e.observed) {
      acc.requestRate = (acc.requestRate ?? 0) + (e.observed.requestRate ?? 0)
      acc.connections = (acc.connections ?? 0) + (e.observed.connections ?? 0)
      if (e.observed.health === 'error') acc.health = 'error'
      else if (e.observed.health === 'warning' && acc.health !== 'error') acc.health = 'warning'
    }
  }
  const domainEdges: ArchDomainEdge[] = Array.from(domEdgeAcc.values()).map(
    ({ protoSet, hasDirected, hasUnoriented, ...rest }) => ({
      ...rest,
      protocols: Array.from(protoSet).sort(),
      ...(hasUnoriented && !hasDirected ? { directionUnknown: true } : {}),
    }),
  )

  // Track shared backbones and their callers across visible edges before optional rail extraction
  const backboneNodes = visibleNodes.filter((n) => n.sharedBackbone)
  const backboneIdSet = new Set(backboneNodes.map((n) => n.id))
  const backboneCallers = new Map<string, Set<string>>()
  for (const e of visibleEdges) {
    if (backboneIdSet.has(e.target)) {
      const set = backboneCallers.get(e.target) ?? new Set<string>()
      set.add(e.source)
      backboneCallers.set(e.target, set)
    }
    if (backboneIdSet.has(e.source)) {
      const set = backboneCallers.get(e.source) ?? new Set<string>()
      set.add(e.target)
      backboneCallers.set(e.source, set)
    }
  }

  return {
    visibleNodes,
    visibleEdges,
    backboneNodes,
    backboneCallers,
    platformNodes,
    hiddenUserNodes,
    domains,
    domainEdges,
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

/**
 * Selects the top N most relevant domains for the Level-1 Overview Map when a
 * cluster has dozens of namespaces, ranking by inter-domain connectivity + size
 * so the map stays crisp and fast instead of becoming unreadable.
 */
export function selectTopDomainsForMap(
  domains: ArchDomain[],
  domainEdges: Array<{ source: string; target: string; linkCount: number }>,
  maxDomains: number,
): { domains: ArchDomain[]; omittedCount: number } {
  if (domains.length <= maxDomains) {
    return { domains, omittedCount: 0 }
  }
  const edgeScore = new Map<string, number>()
  for (const e of domainEdges) {
    edgeScore.set(e.source, (edgeScore.get(e.source) ?? 0) + Math.max(1, e.linkCount))
    edgeScore.set(e.target, (edgeScore.get(e.target) ?? 0) + Math.max(1, e.linkCount))
  }
  const ranked = [...domains].sort((a, b) => {
    const scoreA = (edgeScore.get(a.id) ?? 0) * 3 + a.nodeIds.length
    const scoreB = (edgeScore.get(b.id) ?? 0) * 3 + b.nodeIds.length
    return scoreB - scoreA || a.name.localeCompare(b.name)
  })
  return {
    domains: ranked.slice(0, maxDomains),
    omittedCount: domains.length - maxDomains,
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

export function layerPartition(layer: ArchLayer): number {
  switch (layer) {
    case 'entry':
      return 0
    case 'worker':
      return 1
    case 'service':
      return 2
    case 'data':
      return 3
    case 'external':
      return 4
    case 'platform':
      return 5
  }
}
