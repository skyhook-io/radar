import { displayKind } from '@skyhook-io/k8s-ui/types'
import type { HealthStatus, PodSummary, Topology, TopologyNode } from '@skyhook-io/k8s-ui/types'
import {
  neighborhoodFor,
  seedNodeIds,
  topologyNodeResourceKind,
  type NeighborhoodSeed,
} from '@skyhook-io/k8s-ui/utils/topology-neighborhood'
import { apiVersionToGroup } from '../../../utils/navigation'
import type { ArchDomain, ArchLens, ArchMemberRef, ArchNode } from '../architectureTypes'
import type { ArchZoomOrigin } from './archZoomTransition'

export interface ArchReturnContext {
  domainId: string | null
  archView: 'groups' | 'diagram' | null
  lens: ArchLens | null
  selectedNodeId: string | null
  /** Focal point (px relative to `.arch-k8s-transition-pane`) for zoom-in / zoom-out transitions. */
  zoomOrigin?: ArchZoomOrigin
}

export interface ArchK8sScope {
  kind: 'component' | 'domain'
  /** Human-readable target label, e.g. "checkout" or "domain: boutique". */
  label: string
  /** Exact K8s seeds defining this neighborhood. */
  seeds: NeighborhoodSeed[]
  /** Distinct sorted namespaces referenced by seeds. */
  namespaces: string[]
  /** Cluster identity (`apiBase|context`) so Browser Back/Forward cannot resurrect a scope across cluster switches. */
  clusterKey?: string
  /** Architecture view state to restore on "← Back to Architecture". */
  returnContext: ArchReturnContext
}

export interface ArchK8sHistoryState {
  archK8sScope?: ArchK8sScope
  fromArchitecture?: boolean
}

/**
 * Safely extracts Architecture → K8s drill-down state from React Router's
 * `location.state`. Returns an empty object for untyped/null history states.
 */
export function readArchK8sHistoryState(state: unknown): ArchK8sHistoryState {
  if (!state || typeof state !== 'object') return {}
  const obj = state as Record<string, unknown>
  const scope = obj.archK8sScope
  if (
    scope &&
    typeof scope === 'object' &&
    typeof (scope as ArchK8sScope).label === 'string' &&
    Array.isArray((scope as ArchK8sScope).seeds)
  ) {
    return {
      archK8sScope: scope as ArchK8sScope,
      fromArchitecture: obj.fromArchitecture === true,
    }
  }
  return {}
}

/**
 * Removes Architecture → K8s drill-down keys from a history state object while
 * preserving any unrelated keys (e.g. drawer return links) on cluster switch.
 */
export function stripArchK8sHistoryState(state: unknown): Record<string, unknown> | null {
  if (!state || typeof state !== 'object') return null
  const rest = { ...(state as Record<string, unknown>) }
  delete rest.archK8sScope
  delete rest.fromArchitecture
  return Object.keys(rest).length > 0 ? rest : null
}

/**
 * Computes the canonical URL search string for scoped Resources mode so
 * pushing a history entry matches `writeViewParams` without triggering a
 * follow-up `replace` that would clobber history state.
 */
export function buildScopedResourcesSearch(currentSearch: string): string {
  const params = new URLSearchParams(currentSearch)
  params.delete('mode')
  params.delete('domain')
  params.delete('archView')
  params.delete('lens')
  return params.toString()
}

/**
 * Fallback search string builder when returning to Architecture without a prior
 * browser history entry (e.g. if `fromArchitecture` is absent).
 */
export function buildArchitectureReturnSearch(
  currentSearch: string,
  rc?: ArchReturnContext,
): string {
  const params = new URLSearchParams(currentSearch)
  params.set('mode', 'architecture')
  if (rc?.domainId) params.set('domain', rc.domainId)
  else params.delete('domain')
  if (rc?.archView) params.set('archView', rc.archView)
  else params.delete('archView')
  if (rc?.lens && rc.lens !== 'structure') params.set('lens', rc.lens)
  else params.delete('lens')
  return params.toString()
}

export interface K8sAnatomyItem {
  id: string
  kind: string
  shortKind: string
  group?: string
  namespace: string
  name: string
  status: HealthStatus
  subtitle?: string
  replicas?: string
  variant?: string
  isSeed?: boolean
}

export interface K8sAnatomyPod {
  id: string
  name: string
  namespace: string
  status: HealthStatus
  phase?: string
  restarts?: number
  statusIssue?: string
  terminating?: boolean
}

export interface ComponentK8sAnatomy {
  routing: K8sAnatomyItem[]
  workloads: K8sAnatomyItem[]
  pods: K8sAnatomyPod[]
  podSummary: PodSummary | null
  configAndPolicy: K8sAnatomyItem[]
  totalCount: number
}

const ROUTING_KIND_ORDER: Record<string, number> = {
  Gateway: 1,
  Ingress: 2,
  HTTPRoute: 3,
  GRPCRoute: 4,
  TCPRoute: 5,
  TLSRoute: 6,
  UDPRoute: 7,
  IngressRoute: 8,
  IngressRouteTCP: 9,
  IngressRouteUDP: 10,
  HTTPProxy: 11,
  KnativeRoute: 12,
  TraefikService: 13,
  Service: 20,
}

const WORKLOAD_KINDS = new Set([
  'Deployment',
  'Rollout',
  'StatefulSet',
  'DaemonSet',
  'CronJob',
  'Job',
  'JobSet',
  'KnativeService',
  'KnativeConfiguration',
  'KnativeRevision',
  'Workflow',
  'CronWorkflow',
  'ReplicaSet',
])

const CONFIG_POLICY_ORDER: Record<string, number> = {
  HorizontalPodAutoscaler: 1,
  VerticalPodAutoscaler: 2,
  PersistentVolumeClaim: 3,
  ConfigMap: 4,
  Secret: 5,
  SealedSecret: 6,
  Certificate: 7,
  ServiceAccount: 8,
  PodDisruptionBudget: 9,
  NetworkPolicy: 10,
  CalicoNetworkPolicy: 11,
  CalicoGlobalNetworkPolicy: 11,
  CiliumNetworkPolicy: 11,
  ServiceMonitor: 12,
  PodMonitor: 13,
  Application: 20,
  Kustomization: 21,
  HelmRelease: 22,
  GitRepository: 23,
}

const STATUS_SEVERITY: Record<string, number> = {
  unhealthy: 3,
  degraded: 2,
  healthy: 1,
  neutral: 0,
  unknown: 0,
}

export function isExternalArchNode(node: Pick<ArchNode, 'layer' | 'kind'>): boolean {
  return node.layer === 'external' || node.kind === 'External'
}

function dedupeSeeds(seeds: NeighborhoodSeed[]): NeighborhoodSeed[] {
  const seen = new Set<string>()
  const out: NeighborhoodSeed[] = []
  for (const s of seeds) {
    const key = `${s.group ?? ''}/${s.kind}/${s.namespace}/${s.name}`
    if (seen.has(key)) continue
    seen.add(key)
    out.push(s)
  }
  return out
}

/** Extracts exact K8s NeighborhoodSeeds for an Architecture component node. */
export function seedsForArchNode(node: ArchNode): NeighborhoodSeed[] {
  if (isExternalArchNode(node)) return []
  const members = node.members ?? []
  if (members.length > 0) {
    const seeds: NeighborhoodSeed[] = []
    for (const m of members) {
      if (m.kind === 'External') continue
      seeds.push({
        kind: m.kind,
        group: m.group || undefined,
        namespace: m.namespace ?? node.namespace ?? '',
        name: m.name,
      })
    }
    return dedupeSeeds(seeds)
  }
  return [
    {
      kind: node.kind,
      namespace: node.namespace ?? '',
      name: node.name,
    },
  ]
}

/**
 * Extracts K8s NeighborhoodSeeds strictly for the workloads/entries belonging to
 * a Domain (ignoring cross-domain neighbors and hidden infrastructure).
 */
export function seedsForArchDomain(
  domain: ArchDomain,
  visibleNodes: ArchNode[],
): NeighborhoodSeed[] {
  const domainNodeIds = new Set(domain.nodeIds)
  const seeds: NeighborhoodSeed[] = []
  for (const n of visibleNodes) {
    if (!domainNodeIds.has(n.id)) continue
    if (isExternalArchNode(n)) continue
    if (domain.source !== 'infrastructure' && n.layer === 'platform') continue
    seeds.push(...seedsForArchNode(n))
  }
  return dedupeSeeds(seeds)
}

/**
 * Extracts K8s NeighborhoodSeeds for an arbitrary set of visible Architecture
 * nodes (e.g. a single-namespace scope with multiple domains), excluding
 * external nodes and optionally platform nodes.
 */
export function seedsForArchNodes(
  nodes: ArchNode[],
  options?: { includePlatform?: boolean },
): NeighborhoodSeed[] {
  const includePlatform = options?.includePlatform ?? false
  const seeds: NeighborhoodSeed[] = []
  for (const n of nodes) {
    if (isExternalArchNode(n)) continue
    if (!includePlatform && n.layer === 'platform') continue
    seeds.push(...seedsForArchNode(n))
  }
  return dedupeSeeds(seeds)
}

export function distinctNamespacesForSeeds(seeds: NeighborhoodSeed[]): string[] {
  const set = new Set<string>()
  for (const s of seeds) {
    if (s.namespace) set.add(s.namespace)
  }
  return Array.from(set).sort()
}

function normalizeHealthStatus(raw: unknown): HealthStatus {
  if (raw === 'healthy' || raw === 'degraded' || raw === 'unhealthy' || raw === 'neutral' || raw === 'unknown') {
    return raw
  }
  return 'unknown'
}

/**
 * Mirrors backend `pkg/topology/health_adapter.go` (`podSummaryStatus`):
 * - `neutral` (Completed) pods count as healthy
 * - `unknown` pods count as unhealthy so unclassifiable pods surface in rollups
 * - `degraded` pods count as degraded
 */
export function summarizeAnatomyPods(
  pods: ReadonlyArray<Pick<K8sAnatomyPod, 'status'>>,
  podSummary: PodSummary | null,
): PodSummary | null {
  if (pods.length > 0) {
    let healthy = 0
    let degraded = 0
    let unhealthy = 0
    for (const p of pods) {
      if (p.status === 'degraded') degraded++
      else if (p.status === 'unhealthy' || p.status === 'unknown') unhealthy++
      else healthy++ // healthy + neutral (Completed)
    }
    return { total: pods.length, healthy, degraded, unhealthy }
  }
  return podSummary
}

function isVirtualPodGroup(node: TopologyNode): boolean {
  if (node.kind !== 'PodGroup') return false
  const group = apiVersionToGroup(node.data?.apiVersion as string | undefined)
  return !group
}

/**
 * Walks downward `manages` edges from `seedIds` (stopping before virtual PodGroups)
 * so we know the exact set of workload/controller node IDs belonging to these seeds.
 */
function collectManagedOwnerIds(
  topology: Topology,
  initialSeedIds: ReadonlySet<string>,
): Set<string> {
  const nodeById = new Map(topology.nodes.map((n) => [n.id, n]))
  const childrenBySource = new Map<string, string[]>()
  for (const e of topology.edges) {
    if (e.type !== 'manages') continue
    const list = childrenBySource.get(e.source)
    if (list) list.push(e.target)
    else childrenBySource.set(e.source, [e.target])
  }

  const owners = new Set<string>(initialSeedIds)
  const queue = Array.from(initialSeedIds)
  while (queue.length > 0) {
    const cur = queue.shift()!
    for (const childId of childrenBySource.get(cur) ?? []) {
      if (owners.has(childId)) continue
      const child = nodeById.get(childId)
      if (!child || isVirtualPodGroup(child)) continue
      owners.add(childId)
      queue.push(childId)
    }
  }
  return owners
}

/**
 * Filters a mixed-owner virtual `PodGroup` down to pods owned by `scopedOwnerIds`
 * when pod entries carry `ownerIds`. Returns `null` if every pod belonged to other
 * workloads.
 */
function filterPodGroupNodeForOwners(
  node: TopologyNode,
  scopedOwnerIds: ReadonlySet<string>,
): TopologyNode | null {
  if (!isVirtualPodGroup(node)) return node
  const rawPods = Array.isArray(node.data?.pods)
    ? (node.data.pods as Array<Record<string, unknown>>)
    : null
  if (!rawPods || rawPods.length === 0) return node

  const anyHasOwnerIds = rawPods.some(
    (p) => Array.isArray(p.ownerIds) && (p.ownerIds as unknown[]).length > 0,
  )
  if (!anyHasOwnerIds) return node

  const matchingPods = rawPods.filter((p) => {
    if (!Array.isArray(p.ownerIds) || p.ownerIds.length === 0) return false
    return (p.ownerIds as unknown[]).some(
      (id) => typeof id === 'string' && scopedOwnerIds.has(id),
    )
  })

  if (matchingPods.length === 0) return null
  if (matchingPods.length === rawPods.length) return node

  let healthy = 0
  let degraded = 0
  let unhealthy = 0
  let totalRestarts = 0
  let statusIssue = ''
  for (const p of matchingPods) {
    const st = normalizeHealthStatus(p.status)
    if (st === 'degraded') degraded++
    else if (st === 'unhealthy' || st === 'unknown') unhealthy++
    else healthy++
    if (typeof p.restarts === 'number') totalRestarts += p.restarts
    if (!statusIssue && typeof p.statusIssue === 'string' && p.statusIssue) {
      statusIssue = p.statusIssue
    }
  }

  const nextStatus: HealthStatus =
    unhealthy > 0 ? 'unhealthy' : degraded > 0 ? 'degraded' : 'healthy'

  return {
    ...node,
    status: nextStatus,
    data: {
      ...node.data,
      podCount: matchingPods.length,
      healthy,
      degraded,
      unhealthy,
      totalRestarts,
      statusIssue,
      pods: matchingPods,
    },
  }
}

/**
 * Runs `neighborhoodFor` while preventing traversal THROUGH a shared virtual
 * `PodGroup` back up into unrelated sibling workloads, and filters any mixed-owner
 * `PodGroup` down to the seeds' own pods.
 */
function scopedNeighborhood(
  topology: Topology,
  seeds: NeighborhoodSeed[],
  options?: { preserveShortcutEdges?: boolean },
): { topology: Topology; scopedOwnerIds: Set<string> } {
  const initialSeedIds = new Set(seedNodeIds(topology, seeds))
  if (initialSeedIds.size === 0) {
    return {
      topology: neighborhoodFor(topology, seeds),
      scopedOwnerIds: initialSeedIds,
    }
  }

  const scopedOwnerIds = collectManagedOwnerIds(topology, initialSeedIds)
  const virtualPodGroupIds = new Set(
    topology.nodes.filter(isVirtualPodGroup).map((n) => n.id),
  )

  // Drop upward manages edges from unrelated owners into shared virtual PodGroups
  // so `neighborhoodFor` cannot walk Deployment A -> PodGroup <- Deployment B.
  const prunedEdges =
    virtualPodGroupIds.size > 0
      ? topology.edges.filter(
          (e) =>
            !(
              e.type === 'manages' &&
              virtualPodGroupIds.has(e.target) &&
              !scopedOwnerIds.has(e.source)
            ),
        )
      : topology.edges

  const sub = neighborhoodFor({ ...topology, edges: prunedEdges }, seeds)

  const filteredNodes: TopologyNode[] = []
  for (const n of sub.nodes) {
    const kept = filterPodGroupNodeForOwners(n, scopedOwnerIds)
    if (kept) filteredNodes.push(kept)
  }

  const keptIds = new Set(filteredNodes.map((n) => n.id))
  const edgeSource = options?.preserveShortcutEdges ? prunedEdges : sub.edges
  const filteredEdges = edgeSource.filter(
    (e) => keptIds.has(e.source) && keptIds.has(e.target),
  )

  return {
    topology: {
      ...sub,
      nodes: filteredNodes,
      edges: filteredEdges,
    },
    scopedOwnerIds,
  }
}

/**
 * Scopes a cluster Topology to the exact 1-hop K8s neighborhood of an Architecture
 * component or Domain using the shared `neighborhoodFor` primitive.
 *
 * Preserves `skipIfKindVisible` shortcut edges between kept nodes so the
 * Resources canvas's kind filter (where ReplicaSet is hidden by default) keeps
 * Deployment → Pod connected instead of stranding Pods, and filters mixed-owner
 * virtual `PodGroup`s so unrelated sibling workloads never bleed in.
 */
export function scopeTopologyToArchK8sScope(
  topology: Topology | null,
  scope: ArchK8sScope | null,
): Topology | null {
  if (!topology || !scope) return topology
  if (scope.seeds.length === 0) {
    return {
      ...topology,
      nodes: [],
      edges: [],
    }
  }
  return scopedNeighborhood(topology, scope.seeds, { preserveShortcutEdges: true }).topology
}

function formatAnatomyReplicas(kind: string, data: Record<string, unknown>): string | undefined {
  if (kind === 'Deployment' || kind === 'Rollout' || kind === 'StatefulSet' || kind === 'DaemonSet' || kind === 'ReplicaSet') {
    const ready = typeof data.readyReplicas === 'number' ? data.readyReplicas : undefined
    const total = typeof data.totalReplicas === 'number' ? data.totalReplicas : undefined
    if (ready !== undefined && total !== undefined) {
      return `${ready}/${total}`
    }
  }
  return undefined
}

function formatAnatomySubtitle(kind: string, data: Record<string, unknown>): string | undefined {
  switch (kind) {
    case 'Service': {
      const svcType = typeof data.type === 'string' && data.type ? data.type : 'ClusterIP'
      const ports = Array.isArray(data.ports) ? (data.ports as Array<{ port?: number }>) : []
      if (ports.length > 0 && typeof ports[0]?.port === 'number') {
        const extra = ports.length > 1 ? ` +${ports.length - 1}` : ''
        return `${svcType} :${ports[0].port}${extra}`
      }
      return svcType
    }
    case 'Ingress':
      return typeof data.hostname === 'string' && data.hostname ? data.hostname : undefined
    case 'HTTPRoute':
    case 'GRPCRoute':
    case 'TCPRoute':
    case 'TLSRoute':
    case 'UDPRoute': {
      const hosts = Array.isArray(data.hostnames) ? (data.hostnames as string[]) : []
      if (hosts[0]) return hosts[0]
      const rules = typeof data.rulesCount === 'number' ? data.rulesCount : 0
      return rules > 0 ? `${rules} ${rules === 1 ? 'rule' : 'rules'}` : undefined
    }
    case 'Gateway': {
      const listeners = typeof data.listenerCount === 'number' ? data.listenerCount : 0
      return listeners > 0 ? `${listeners} ${listeners === 1 ? 'listener' : 'listeners'}` : undefined
    }
    case 'HorizontalPodAutoscaler': {
      const current = data.current ?? 0
      const min = data.minReplicas ?? 1
      const max = data.maxReplicas ?? 10
      return `${current} (${min}–${max})`
    }
    case 'PersistentVolumeClaim': {
      const storage = typeof data.storage === 'string' ? data.storage : ''
      const phase = typeof data.phase === 'string' ? data.phase : ''
      if (storage && phase) return `${storage} · ${phase}`
      return storage || phase || undefined
    }
    case 'ConfigMap':
    case 'Secret': {
      const keys = typeof data.keys === 'number' ? data.keys : undefined
      return keys !== undefined ? `${keys} ${keys === 1 ? 'key' : 'keys'}` : undefined
    }
    case 'CronJob':
      return typeof data.schedule === 'string' && data.schedule ? data.schedule : undefined
    case 'Deployment':
    case 'Rollout':
    case 'StatefulSet':
    case 'DaemonSet':
      return typeof data.statusSummary === 'string' && data.statusSummary ? data.statusSummary : undefined
    default:
      return undefined
  }
}

function memberVariantMap(members: ArchMemberRef[] | undefined): Map<string, string> {
  const map = new Map<string, string>()
  for (const m of members ?? []) {
    if (!m.variant) continue
    map.set(`${m.kind}/${m.namespace ?? ''}/${m.name}`, m.variant)
  }
  return map
}

function fallbackAnatomyFromArchNode(node: ArchNode): ComponentK8sAnatomy {
  if (isExternalArchNode(node)) {
    return {
      routing: [],
      workloads: [],
      pods: [],
      podSummary: null,
      configAndPolicy: [],
      totalCount: 0,
    }
  }

  const members = (node.members ?? []).filter((m) => m.kind !== 'External')
  const routing: K8sAnatomyItem[] = []
  const workloads: K8sAnatomyItem[] = []
  const replicas =
    node.desiredReplicas && node.desiredReplicas > 0
      ? `${node.readyReplicas ?? 0}/${node.desiredReplicas}`
      : undefined

  const sourceList: ArchMemberRef[] =
    members.length > 0
      ? members
      : [{ kind: node.kind, namespace: node.namespace, name: node.name, status: node.status }]

  for (const m of sourceList) {
    const item: K8sAnatomyItem = {
      id: `${m.group ?? ''}/${m.kind}/${m.namespace ?? node.namespace ?? ''}/${m.name}`,
      kind: m.kind,
      shortKind: displayKind(m.kind),
      group: m.group || undefined,
      namespace: m.namespace ?? node.namespace ?? '',
      name: m.name,
      status: normalizeHealthStatus(m.status ?? node.status),
      replicas: sourceList.length === 1 ? replicas : undefined,
      variant: m.variant,
      isSeed: true,
    }
    if (ROUTING_KIND_ORDER[m.kind] !== undefined) {
      routing.push(item)
    } else {
      workloads.push(item)
    }
  }

  return {
    routing,
    workloads,
    pods: [],
    podSummary: null,
    configAndPolicy: [],
    totalCount: routing.length + workloads.length,
  }
}

/**
 * Builds the structured 3-tier K8s Resources mini-tree for an Architecture component:
 *   1. Routing (Gateway / Ingress / HTTPRoute / Service)
 *   2. Workload (Deployment / StatefulSet / DaemonSet / CronJob / CR + replicas)
 *   3. Runtime & Config (Pods + HPA / PVC / ConfigMap / Secret / Policies / GitOps)
 */
export function buildComponentK8sAnatomy(
  node: ArchNode,
  topology: Topology | null | undefined,
): ComponentK8sAnatomy {
  if (isExternalArchNode(node)) {
    return {
      routing: [],
      workloads: [],
      pods: [],
      podSummary: null,
      configAndPolicy: [],
      totalCount: 0,
    }
  }

  const seeds = seedsForArchNode(node)
  if (!topology || seeds.length === 0) {
    return fallbackAnatomyFromArchNode(node)
  }

  const { topology: sub } = scopedNeighborhood(topology, seeds)
  if (sub.nodes.length === 0) {
    return fallbackAnatomyFromArchNode(node)
  }

  const matchedSeedIds = new Set(seedNodeIds(sub, seeds))
  const variants = memberVariantMap(node.members)

  // Identify ReplicaSets owned by a Deployment/Rollout in this neighborhood so we
  // hide noisy intermediate ReplicaSets unless a ReplicaSet is itself the seed.
  const ownedReplicaSetIds = new Set<string>()
  const subById = new Map(sub.nodes.map((n) => [n.id, n]))
  for (const e of sub.edges) {
    if (e.type !== 'manages') continue
    const src = subById.get(e.source)
    const dst = subById.get(e.target)
    if (dst?.kind === 'ReplicaSet' && (src?.kind === 'Deployment' || src?.kind === 'Rollout')) {
      ownedReplicaSetIds.add(dst.id)
    }
  }

  const routing: K8sAnatomyItem[] = []
  const workloads: K8sAnatomyItem[] = []
  const configAndPolicy: K8sAnatomyItem[] = []
  const podByKey = new Map<string, K8sAnatomyPod>()
  let summaryPods: PodSummary | null = null

  const addPodSummary = (cur: PodSummary | null, ps: PodSummary): PodSummary =>
    cur
      ? {
          total: cur.total + ps.total,
          healthy: cur.healthy + ps.healthy,
          degraded: cur.degraded + ps.degraded,
          unhealthy: cur.unhealthy + ps.unhealthy,
        }
      : { total: ps.total, healthy: ps.healthy, degraded: ps.degraded, unhealthy: ps.unhealthy }

  for (const n of sub.nodes) {
    if (n.kind === 'Internet') continue

    const ns = typeof n.data?.namespace === 'string' ? n.data.namespace : ''
    const isSeed = matchedSeedIds.has(n.id)

    if (n.kind === 'Pod') {
      const key = `${ns}/${n.name}`
      if (!podByKey.has(key)) {
        podByKey.set(key, {
          id: n.id,
          name: n.name,
          namespace: ns,
          status: normalizeHealthStatus(n.status),
          phase: typeof n.data?.phase === 'string' ? n.data.phase : undefined,
          restarts: typeof n.data?.restarts === 'number' ? n.data.restarts : undefined,
          statusIssue: typeof n.data?.statusIssue === 'string' && n.data.statusIssue ? n.data.statusIssue : undefined,
          terminating: Number(n.data?.terminating ?? 0) > 0 || n.data?.terminating === true,
        })
      }
      continue
    }

    if (isVirtualPodGroup(n)) {
      const rawPods = Array.isArray(n.data?.pods)
        ? (n.data.pods as Array<Record<string, unknown>>)
        : []
      if (rawPods.length > 0) {
        for (const p of rawPods) {
          const pName = typeof p.name === 'string' ? p.name : ''
          if (!pName) continue
          const pNs = typeof p.namespace === 'string' ? p.namespace : ns
          const key = `${pNs}/${pName}`
          if (podByKey.has(key)) continue
          podByKey.set(key, {
            id: `pod/${pNs}/${pName}`,
            name: pName,
            namespace: pNs,
            status: normalizeHealthStatus(p.status),
            phase: typeof p.phase === 'string' ? p.phase : undefined,
            restarts: typeof p.restarts === 'number' ? p.restarts : undefined,
            statusIssue: typeof p.statusIssue === 'string' && p.statusIssue ? p.statusIssue : undefined,
            terminating: p.terminating === true,
          })
        }
      } else if (typeof n.data?.podCount === 'number' && n.data.podCount > 0) {
        summaryPods = addPodSummary(summaryPods, {
          total: n.data.podCount,
          healthy: typeof n.data.healthy === 'number' ? n.data.healthy : 0,
          degraded: typeof n.data.degraded === 'number' ? n.data.degraded : 0,
          unhealthy: typeof n.data.unhealthy === 'number' ? n.data.unhealthy : 0,
        })
      }
      continue
    }

    if (n.kind === 'ReplicaSet' && ownedReplicaSetIds.has(n.id) && !isSeed) {
      continue
    }

    const resourceKind = topologyNodeResourceKind(n)
    const group = apiVersionToGroup(n.data?.apiVersion as string | undefined)
    const item: K8sAnatomyItem = {
      id: n.id,
      kind: resourceKind,
      shortKind: displayKind(resourceKind),
      group: group || undefined,
      namespace: ns,
      name: n.name,
      status: normalizeHealthStatus(n.status),
      subtitle: formatAnatomySubtitle(resourceKind, n.data ?? {}),
      replicas: formatAnatomyReplicas(resourceKind, n.data ?? {}),
      variant: variants.get(`${resourceKind}/${ns}/${n.name}`),
      isSeed,
    }

    if (ROUTING_KIND_ORDER[resourceKind] !== undefined) {
      routing.push(item)
    } else if (WORKLOAD_KINDS.has(resourceKind) || (isSeed && CONFIG_POLICY_ORDER[resourceKind] === undefined)) {
      workloads.push(item)
      // Pick up summary-mode pod counts from workload nodes if present.
      const ps = n.data?.podSummary as PodSummary | undefined
      if (ps && typeof ps.total === 'number' && ps.total > 0) {
        summaryPods = addPodSummary(summaryPods, ps)
      }
    } else {
      configAndPolicy.push(item)
    }
  }

  routing.sort(
    (a, b) =>
      (ROUTING_KIND_ORDER[a.kind] ?? 99) - (ROUTING_KIND_ORDER[b.kind] ?? 99) ||
      a.name.localeCompare(b.name),
  )

  workloads.sort(
    (a, b) =>
      Number(Boolean(b.isSeed)) - Number(Boolean(a.isSeed)) ||
      (STATUS_SEVERITY[b.status] ?? 0) - (STATUS_SEVERITY[a.status] ?? 0) ||
      a.name.localeCompare(b.name),
  )

  const pods = Array.from(podByKey.values()).sort(
    (a, b) =>
      (STATUS_SEVERITY[b.status] ?? 0) - (STATUS_SEVERITY[a.status] ?? 0) ||
      a.name.localeCompare(b.name),
  )

  configAndPolicy.sort(
    (a, b) =>
      (CONFIG_POLICY_ORDER[a.kind] ?? 50) - (CONFIG_POLICY_ORDER[b.kind] ?? 50) ||
      a.name.localeCompare(b.name),
  )

  // If real individual pods were extracted, they supersede summaryMode counts.
  const effectivePodSummary: PodSummary | null = pods.length > 0 ? null : summaryPods
  const podCount = pods.length > 0 ? pods.length : (effectivePodSummary?.total ?? 0)
  const totalCount = routing.length + workloads.length + podCount + configAndPolicy.length

  return {
    routing,
    workloads,
    pods,
    podSummary: effectivePodSummary,
    configAndPolicy,
    totalCount,
  }
}
