import { describe, expect, it } from 'vitest'
import type { EdgeType, NodeKind, Topology, TopologyNode } from '@skyhook-io/k8s-ui/types'
import type { ArchDomain, ArchNode } from '../architectureTypes'
import {
  buildArchitectureReturnSearch,
  buildComponentK8sAnatomy,
  buildScopedResourcesSearch,
  distinctNamespacesForSeeds,
  readArchK8sHistoryState,
  scopeTopologyToArchK8sScope,
  seedsForArchDomain,
  seedsForArchNode,
  seedsForArchNodes,
  stripArchK8sHistoryState,
  summarizeAnatomyPods,
  type ArchK8sScope,
} from './archK8sScope'

function topoNode(
  id: string,
  kind: string,
  namespace: string,
  name: string,
  opts?: { status?: TopologyNode['status']; data?: Record<string, unknown> },
): TopologyNode {
  return {
    id,
    kind: kind as NodeKind,
    name,
    status: opts?.status ?? 'healthy',
    data: { namespace, ...(opts?.data ?? {}) },
  }
}

function topoEdge(
  source: string,
  target: string,
  type: EdgeType,
  extra?: Partial<Topology['edges'][number]>,
): Topology['edges'][number] {
  return {
    id: `${source}->${target}:${type}`,
    source,
    target,
    type,
    ...extra,
  }
}

function archNode(overrides: Partial<ArchNode> & Pick<ArchNode, 'id' | 'name' | 'kind' | 'layer'>): ArchNode {
  return {
    status: 'healthy',
    reason: 'test',
    ...overrides,
  }
}

describe('seedsForArchNode & seedsForArchDomain', () => {
  it('extracts deduplicated seeds from collapsed multi-member ArchNode and ignores external nodes', () => {
    const ext = archNode({ id: 'ext:stripe', name: 'api.stripe.com', kind: 'External', layer: 'external' })
    expect(seedsForArchNode(ext)).toEqual([])

    const collapsed = archNode({
      id: 'svc:boutique/checkout',
      name: 'checkout',
      namespace: 'boutique',
      kind: 'Deployment',
      layer: 'service',
      members: [
        { kind: 'Deployment', group: 'apps', namespace: 'boutique', name: 'checkout' },
        { kind: 'Deployment', group: 'apps', namespace: 'boutique', name: 'checkout-canary', variant: 'canary' },
        { kind: 'Deployment', group: 'apps', namespace: 'boutique', name: 'checkout' }, // dup
      ],
    })
    expect(seedsForArchNode(collapsed)).toEqual([
      { kind: 'Deployment', group: 'apps', namespace: 'boutique', name: 'checkout' },
      { kind: 'Deployment', group: 'apps', namespace: 'boutique', name: 'checkout-canary' },
    ])
    expect(distinctNamespacesForSeeds(seedsForArchNode(collapsed))).toEqual(['boutique'])
  })

  it('seeds a business domain strictly from its own nodeIds without cross-domain neighbors or hidden infra', () => {
    const domain: ArchDomain = {
      id: 'dom:boutique',
      name: 'boutique',
      source: 'namespace',
      reason: 'Namespace boutique',
      namespaces: ['boutique'],
      nodeIds: ['n:frontend', 'n:checkout', 'n:ing'],
      counts: { entry: 1, service: 2, worker: 0, data: 0 },
      status: 'healthy',
    }
    const visibleNodes: ArchNode[] = [
      archNode({ id: 'n:ing', name: 'shop-ingress', namespace: 'boutique', kind: 'Ingress', layer: 'entry' }),
      archNode({ id: 'n:frontend', name: 'frontend', namespace: 'boutique', kind: 'Deployment', layer: 'service' }),
      archNode({ id: 'n:checkout', name: 'checkout', namespace: 'boutique', kind: 'Deployment', layer: 'service' }),
      // 1-hop cross-domain neighbor visible on the focused diagram, NOT in domain.nodeIds
      archNode({ id: 'n:shared-db', name: 'postgres', namespace: 'data', kind: 'StatefulSet', layer: 'data', domainId: 'dom:data' }),
      archNode({ id: 'n:stripe', name: 'api.stripe.com', kind: 'External', layer: 'external' }),
      archNode({ id: 'n:prom', name: 'prometheus', namespace: 'monitoring', kind: 'StatefulSet', layer: 'platform' }),
    ]

    const seeds = seedsForArchDomain(domain, visibleNodes)
    expect(seeds).toEqual([
      { kind: 'Ingress', namespace: 'boutique', name: 'shop-ingress' },
      { kind: 'Deployment', namespace: 'boutique', name: 'frontend' },
      { kind: 'Deployment', namespace: 'boutique', name: 'checkout' },
    ])
  })

  it('includes platform workloads when scoping an isolated infrastructure domain', () => {
    const infraDomain: ArchDomain = {
      id: 'dom:infra:monitoring',
      name: 'monitoring',
      source: 'infrastructure',
      reason: 'Infrastructure namespace',
      namespaces: ['monitoring'],
      nodeIds: ['n:prom'],
      counts: { entry: 0, service: 0, worker: 0, data: 0, platform: 1 },
      status: 'healthy',
    }
    const visibleNodes: ArchNode[] = [
      archNode({ id: 'n:prom', name: 'prometheus', namespace: 'monitoring', kind: 'StatefulSet', layer: 'platform' }),
    ]
    expect(seedsForArchDomain(infraDomain, visibleNodes)).toEqual([
      { kind: 'StatefulSet', namespace: 'monitoring', name: 'prometheus' },
    ])
  })
})

describe('scopeTopologyToArchK8sScope', () => {
  const clusterTopology: Topology = {
    nodes: [
      topoNode('ingress/boutique/shop', 'Ingress', 'boutique', 'shop', { data: { hostname: 'shop.example.com' } }),
      topoNode('service/boutique/checkout', 'Service', 'boutique', 'checkout', { data: { type: 'ClusterIP', ports: [{ port: 5050 }] } }),
      topoNode('deployment/boutique/checkout', 'Deployment', 'boutique', 'checkout', { data: { readyReplicas: 2, totalReplicas: 2 } }),
      topoNode('replicaset/boutique/checkout-abc', 'ReplicaSet', 'boutique', 'checkout-abc'),
      topoNode('pod/boutique/checkout-abc-1', 'Pod', 'boutique', 'checkout-abc-1', { data: { phase: 'Running' } }),
      topoNode('hpa/boutique/checkout', 'HorizontalPodAutoscaler', 'boutique', 'checkout', { data: { current: 2, minReplicas: 2, maxReplicas: 6 } }),
      topoNode('cm/boutique/shared-cfg', 'ConfigMap', 'boutique', 'shared-cfg', { data: { keys: 4 } }),
      topoNode('secret/boutique/stripe-key', 'Secret', 'boutique', 'stripe-key', { data: { keys: 1 } }),
      topoNode('pvc/boutique/checkout-cache', 'PersistentVolumeClaim', 'boutique', 'checkout-cache', { data: { storage: '5Gi', phase: 'Bound' } }),
      // Unrelated workload in SAME namespace sharing a ConfigMap and Service
      topoNode('deployment/boutique/unrelated', 'Deployment', 'boutique', 'unrelated'),
      topoNode('pod/boutique/unrelated-1', 'Pod', 'boutique', 'unrelated-1'),
      // Hidden infra in another namespace
      topoNode('deployment/kube-system/coredns', 'Deployment', 'kube-system', 'coredns'),
    ],
    edges: [
      topoEdge('ingress/boutique/shop', 'service/boutique/checkout', 'routes-to'),
      topoEdge('service/boutique/checkout', 'deployment/boutique/checkout', 'exposes'),
      topoEdge('service/boutique/checkout', 'deployment/boutique/unrelated', 'exposes'),
      topoEdge('deployment/boutique/checkout', 'replicaset/boutique/checkout-abc', 'manages'),
      topoEdge('replicaset/boutique/checkout-abc', 'pod/boutique/checkout-abc-1', 'manages'),
      topoEdge('deployment/boutique/checkout', 'pod/boutique/checkout-abc-1', 'manages', {
        skipIfKindVisible: 'ReplicaSet',
      }),
      topoEdge('hpa/boutique/checkout', 'deployment/boutique/checkout', 'uses'),
      topoEdge('cm/boutique/shared-cfg', 'deployment/boutique/checkout', 'configures'),
      topoEdge('cm/boutique/shared-cfg', 'deployment/boutique/unrelated', 'configures'),
      topoEdge('secret/boutique/stripe-key', 'deployment/boutique/checkout', 'configures'),
      topoEdge('pvc/boutique/checkout-cache', 'deployment/boutique/checkout', 'uses'),
      topoEdge('deployment/boutique/unrelated', 'pod/boutique/unrelated-1', 'manages'),
    ],
  }

  it('scopes strictly to a component neighborhood without bleeding into unrelated workloads or infra', () => {
    const scope: ArchK8sScope = {
      kind: 'component',
      label: 'checkout',
      seeds: [{ kind: 'Deployment', namespace: 'boutique', name: 'checkout' }],
      namespaces: ['boutique'],
      returnContext: { domainId: 'dom:boutique', archView: 'diagram', lens: 'structure', selectedNodeId: 'n:checkout' },
    }
    const scoped = scopeTopologyToArchK8sScope(clusterTopology, scope)!
    const ids = new Set(scoped.nodes.map((n) => n.id))

    expect(ids).toEqual(
      new Set([
        'ingress/boutique/shop',
        'service/boutique/checkout',
        'deployment/boutique/checkout',
        'replicaset/boutique/checkout-abc',
        'pod/boutique/checkout-abc-1',
        'hpa/boutique/checkout',
        'cm/boutique/shared-cfg',
        'secret/boutique/stripe-key',
        'pvc/boutique/checkout-cache',
      ]),
    )
    expect(ids.has('deployment/boutique/unrelated')).toBe(false)
    expect(ids.has('pod/boutique/unrelated-1')).toBe(false)
    expect(ids.has('deployment/kube-system/coredns')).toBe(false)

    // Must preserve the skipIfKindVisible shortcut edge so hiding ReplicaSet keeps Deployment -> Pod wired
    expect(
      scoped.edges.some(
        (e) =>
          e.source === 'deployment/boutique/checkout' &&
          e.target === 'pod/boutique/checkout-abc-1' &&
          e.skipIfKindVisible === 'ReplicaSet',
      ),
    ).toBe(true)
  })
})

describe('buildComponentK8sAnatomy', () => {
  it('groups Routing, Workload, and Runtime & Config cleanly and hides owned intermediate ReplicaSets', () => {
    const node = archNode({
      id: 'svc:boutique/checkout',
      name: 'checkout',
      namespace: 'boutique',
      kind: 'Deployment',
      layer: 'service',
      readyReplicas: 1,
      desiredReplicas: 2,
      members: [{ kind: 'Deployment', group: 'apps', namespace: 'boutique', name: 'checkout' }],
    })

    const topology: Topology = {
      nodes: [
        topoNode('internet', 'Internet', '', 'Internet'),
        topoNode('ingress/boutique/shop', 'Ingress', 'boutique', 'shop', { data: { hostname: 'shop.example.com' } }),
        topoNode('service/boutique/checkout', 'Service', 'boutique', 'checkout', { data: { type: 'ClusterIP', ports: [{ port: 5050 }] } }),
        topoNode('deployment/boutique/checkout', 'Deployment', 'boutique', 'checkout', {
          status: 'degraded',
          data: { readyReplicas: 1, totalReplicas: 2, apiVersion: 'apps/v1' },
        }),
        topoNode('replicaset/boutique/checkout-abc', 'ReplicaSet', 'boutique', 'checkout-abc'),
        topoNode('pod/boutique/checkout-healthy', 'Pod', 'boutique', 'checkout-healthy', {
          status: 'healthy',
          data: { phase: 'Running', restarts: 0 },
        }),
        topoNode('pod/boutique/checkout-crash', 'Pod', 'boutique', 'checkout-crash', {
          status: 'unhealthy',
          data: { phase: 'Running', restarts: 5, statusIssue: 'CrashLoopBackOff' },
        }),
        topoNode('hpa/boutique/checkout', 'HorizontalPodAutoscaler', 'boutique', 'checkout', {
          data: { current: 2, minReplicas: 1, maxReplicas: 5 },
        }),
        topoNode('cm/boutique/cfg', 'ConfigMap', 'boutique', 'cfg', { data: { keys: 3 } }),
        topoNode('secret/boutique/creds', 'Secret', 'boutique', 'creds', { data: { keys: 2 } }),
      ],
      edges: [
        topoEdge('internet', 'ingress/boutique/shop', 'routes-to'),
        topoEdge('ingress/boutique/shop', 'service/boutique/checkout', 'routes-to'),
        topoEdge('service/boutique/checkout', 'deployment/boutique/checkout', 'exposes'),
        topoEdge('deployment/boutique/checkout', 'replicaset/boutique/checkout-abc', 'manages'),
        topoEdge('replicaset/boutique/checkout-abc', 'pod/boutique/checkout-healthy', 'manages'),
        topoEdge('replicaset/boutique/checkout-abc', 'pod/boutique/checkout-crash', 'manages'),
        topoEdge('hpa/boutique/checkout', 'deployment/boutique/checkout', 'uses'),
        topoEdge('cm/boutique/cfg', 'deployment/boutique/checkout', 'configures'),
        topoEdge('secret/boutique/creds', 'deployment/boutique/checkout', 'configures'),
      ],
    }

    const anatomy = buildComponentK8sAnatomy(node, topology)
    expect(anatomy.routing.map((r) => `${r.kind}/${r.name}`)).toEqual([
      'Ingress/shop',
      'Service/checkout',
    ])
    expect(anatomy.routing[0].subtitle).toBe('shop.example.com')
    expect(anatomy.routing[1].subtitle).toBe('ClusterIP :5050')

    // Intermediate ReplicaSet is omitted; Deployment shows replicas
    expect(anatomy.workloads.map((w) => `${w.kind}/${w.name}`)).toEqual(['Deployment/checkout'])
    expect(anatomy.workloads[0].replicas).toBe('1/2')
    expect(anatomy.workloads[0].isSeed).toBe(true)

    // Pods sorted worst-health first
    expect(anatomy.pods.map((p) => p.name)).toEqual(['checkout-crash', 'checkout-healthy'])
    expect(anatomy.pods[0].statusIssue).toBe('CrashLoopBackOff')
    expect(anatomy.pods[0].restarts).toBe(5)

    // Config & Policy sorted by priority (HPA -> ConfigMap -> Secret)
    expect(anatomy.configAndPolicy.map((c) => `${c.shortKind}/${c.name}`)).toEqual([
      'HPA/checkout',
      'ConfigMap/cfg',
      'Secret/creds',
    ])
    expect(anatomy.totalCount).toBe(8)
  })

  it('unpacks virtual PodGroup nodes into individual clickable pods', () => {
    const node = archNode({
      id: 'svc:shop/api',
      name: 'api',
      namespace: 'shop',
      kind: 'Deployment',
      layer: 'service',
    })
    const topology: Topology = {
      nodes: [
        topoNode('deployment/shop/api', 'Deployment', 'shop', 'api', { data: { readyReplicas: 2, totalReplicas: 2 } }),
        topoNode('podgroup/shop/api', 'PodGroup', 'shop', 'api', {
          data: {
            podCount: 2,
            healthy: 1,
            unhealthy: 1,
            pods: [
              { name: 'api-1', namespace: 'shop', status: 'healthy', phase: 'Running', restarts: 0 },
              { name: 'api-2', namespace: 'shop', status: 'unhealthy', phase: 'Running', restarts: 3, statusIssue: 'OOMKilled' },
            ],
          },
        }),
      ],
      edges: [topoEdge('deployment/shop/api', 'podgroup/shop/api', 'manages')],
    }

    const anatomy = buildComponentK8sAnatomy(node, topology)
    expect(anatomy.pods.map((p) => p.name)).toEqual(['api-2', 'api-1'])
    expect(anatomy.podSummary).toBeNull()
    expect(anatomy.totalCount).toBe(3)
  })

  it('falls back gracefully to ArchNode members while topology is loading', () => {
    const node = archNode({
      id: 'data:shop/pg',
      name: 'pg-primary',
      namespace: 'shop',
      kind: 'Cluster',
      layer: 'data',
      readyReplicas: 3,
      desiredReplicas: 3,
      members: [{ kind: 'Cluster', group: 'postgresql.cnpg.io', namespace: 'shop', name: 'pg-primary' }],
    })
    const anatomy = buildComponentK8sAnatomy(node, undefined)
    expect(anatomy.workloads).toHaveLength(1)
    expect(anatomy.workloads[0]).toMatchObject({
      kind: 'Cluster',
      group: 'postgresql.cnpg.io',
      name: 'pg-primary',
      replicas: '3/3',
    })
    expect(anatomy.totalCount).toBe(1)
  })
  it('isolates mixed-owner PodGroups so selecting blue never leaks green or green unhealthy pods', () => {
    const sharedPodGroup = topoNode('podgroup/shop/app', 'PodGroup', 'shop', 'app', {
      status: 'unhealthy',
      data: {
        podCount: 6,
        healthy: 3,
        degraded: 0,
        unhealthy: 3,
        totalRestarts: 9,
        statusIssue: 'CrashLoopBackOff',
        pods: [
          { name: 'blue-1', namespace: 'shop', status: 'healthy', phase: 'Running', restarts: 0, ownerIds: ['replicaset/shop/blue-rs'] },
          { name: 'blue-2', namespace: 'shop', status: 'healthy', phase: 'Running', restarts: 0, ownerIds: ['deployment/shop/blue'] },
          { name: 'blue-3', namespace: 'shop', status: 'healthy', phase: 'Running', restarts: 0, ownerIds: ['replicaset/shop/blue-rs'] },
          { name: 'green-1', namespace: 'shop', status: 'unhealthy', phase: 'Running', restarts: 3, statusIssue: 'CrashLoopBackOff', ownerIds: ['deployment/shop/green'] },
          { name: 'green-2', namespace: 'shop', status: 'unhealthy', phase: 'Running', restarts: 3, statusIssue: 'CrashLoopBackOff', ownerIds: ['deployment/shop/green'] },
          { name: 'green-3', namespace: 'shop', status: 'unhealthy', phase: 'Running', restarts: 3, statusIssue: 'CrashLoopBackOff', ownerIds: ['deployment/shop/green'] },
        ],
      },
    })

    const topology: Topology = {
      nodes: [
        topoNode('deployment/shop/blue', 'Deployment', 'shop', 'blue', { data: { readyReplicas: 3, totalReplicas: 3 } }),
        topoNode('replicaset/shop/blue-rs', 'ReplicaSet', 'shop', 'blue-rs'),
        topoNode('deployment/shop/green', 'Deployment', 'shop', 'green', { status: 'unhealthy', data: { readyReplicas: 0, totalReplicas: 3 } }),
        sharedPodGroup,
      ],
      edges: [
        topoEdge('deployment/shop/blue', 'replicaset/shop/blue-rs', 'manages'),
        topoEdge('replicaset/shop/blue-rs', 'podgroup/shop/app', 'manages'),
        topoEdge('deployment/shop/blue', 'podgroup/shop/app', 'manages', { skipIfKindVisible: 'ReplicaSet' }),
        topoEdge('deployment/shop/green', 'podgroup/shop/app', 'manages'),
      ],
    }

    const blueArch = archNode({
      id: 'svc:shop/blue',
      name: 'blue',
      namespace: 'shop',
      kind: 'Deployment',
      layer: 'service',
    })

    // 1. Anatomy mini-tree must contain ONLY blue's 3 healthy pods
    const anatomy = buildComponentK8sAnatomy(blueArch, topology)
    expect(anatomy.workloads.map((w) => w.name)).toEqual(['blue'])
    expect(anatomy.pods.map((p) => p.name)).toEqual(['blue-1', 'blue-2', 'blue-3'])
    expect(anatomy.pods.every((p) => p.status === 'healthy')).toBe(true)

    // 2. Scoped K8s graph must NOT pull in green and must filter the PodGroup to blue's 3 healthy pods
    const scope: ArchK8sScope = {
      kind: 'component',
      label: 'blue',
      seeds: [{ kind: 'Deployment', namespace: 'shop', name: 'blue' }],
      namespaces: ['shop'],
      clusterKey: '/api|prod',
      returnContext: { domainId: null, archView: null, lens: 'structure', selectedNodeId: 'svc:shop/blue' },
    }
    const scoped = scopeTopologyToArchK8sScope(topology, scope)!
    const scopedIds = new Set(scoped.nodes.map((n) => n.id))
    expect(scopedIds.has('deployment/shop/blue')).toBe(true)
    expect(scopedIds.has('deployment/shop/green')).toBe(false)

    const pg = scoped.nodes.find((n) => n.id === 'podgroup/shop/app')!
    expect(pg.status).toBe('healthy')
    expect(pg.data.podCount).toBe(3)
    expect(pg.data.healthy).toBe(3)
    expect(pg.data.unhealthy).toBe(0)
    expect((pg.data.pods as Array<{ name: string }>).map((p) => p.name)).toEqual([
      'blue-1',
      'blue-2',
      'blue-3',
    ])
  })

  it('buckets Completed (neutral) pods as healthy and unknown pods as unhealthy to match backend PodSummary', () => {
    const counts = summarizeAnatomyPods(
      [
        { status: 'healthy' },
        { status: 'neutral' }, // Completed job pod
        { status: 'degraded' },
        { status: 'unhealthy' },
        { status: 'unknown' },
      ],
      null,
    )
    expect(counts).toEqual({
      total: 5,
      healthy: 2,
      degraded: 1,
      unhealthy: 2,
    })

    // Completed-only job pods read 2/2 healthy (not 0/2 healthy)
    expect(
      summarizeAnatomyPods([{ status: 'neutral' }, { status: 'neutral' }], null),
    ).toEqual({
      total: 2,
      healthy: 2,
      degraded: 0,
      unhealthy: 0,
    })
  })
})

describe('seedsForArchNodes & browser history helpers', () => {
  it('collects non-external seeds across visible nodes and respects includePlatform', () => {
    const nodes: ArchNode[] = [
      archNode({ id: 'n:a', name: 'api', namespace: 'prod', kind: 'Deployment', layer: 'service' }),
      archNode({ id: 'n:b', name: 'db', namespace: 'prod', kind: 'StatefulSet', layer: 'data' }),
      archNode({ id: 'n:ext', name: 'stripe.com', kind: 'External', layer: 'external' }),
      archNode({ id: 'n:plat', name: 'coredns', namespace: 'prod', kind: 'Deployment', layer: 'platform' }),
    ]

    expect(seedsForArchNodes(nodes)).toEqual([
      { kind: 'Deployment', namespace: 'prod', name: 'api' },
      { kind: 'StatefulSet', namespace: 'prod', name: 'db' },
    ])
    expect(seedsForArchNodes(nodes, { includePlatform: true })).toEqual([
      { kind: 'Deployment', namespace: 'prod', name: 'api' },
      { kind: 'StatefulSet', namespace: 'prod', name: 'db' },
      { kind: 'Deployment', namespace: 'prod', name: 'coredns' },
    ])
  })

  it('parses valid ArchK8sHistoryState and rejects malformed state', () => {
    expect(readArchK8sHistoryState(null)).toEqual({})
    expect(readArchK8sHistoryState('bad')).toEqual({})
    expect(readArchK8sHistoryState({ archK8sScope: { nope: true } })).toEqual({})

    const scope: ArchK8sScope = {
      kind: 'component',
      label: 'checkout',
      seeds: [{ kind: 'Deployment', namespace: 'boutique', name: 'checkout' }],
      namespaces: ['boutique'],
      returnContext: { domainId: 'dom:boutique', archView: null, lens: 'health', selectedNodeId: 'svc:checkout' },
    }
    expect(readArchK8sHistoryState({ archK8sScope: scope, fromArchitecture: true })).toEqual({
      archK8sScope: scope,
      fromArchitecture: true,
    })
  })

  it('builds canonical Resources search and Architecture return search preserving cross-view params', () => {
    const scoped = buildScopedResourcesSearch('?mode=architecture&namespaces=prod&domain=dom:shop&archView=diagram&lens=health&ai-run=123')
    expect(scoped).toBe('namespaces=prod&ai-run=123')

    const back = buildArchitectureReturnSearch(`?${scoped}`, {
      domainId: 'dom:shop',
      archView: 'diagram',
      lens: 'health',
      selectedNodeId: 'svc:checkout',
    })
    const backParams = new URLSearchParams(back)
    expect(backParams.get('mode')).toBe('architecture')
    expect(backParams.get('namespaces')).toBe('prod')
    expect(backParams.get('domain')).toBe('dom:shop')
    expect(backParams.get('archView')).toBe('diagram')
    expect(backParams.get('lens')).toBe('health')
    expect(backParams.get('ai-run')).toBe('123')

    const backStructure = buildArchitectureReturnSearch('?namespaces=prod', {
      domainId: null,
      archView: null,
      lens: 'structure',
      selectedNodeId: null,
    })
    const structureParams = new URLSearchParams(backStructure)
    expect(structureParams.get('mode')).toBe('architecture')
    expect(structureParams.has('lens')).toBe(false)
    expect(structureParams.has('domain')).toBe(false)
  })

  it('strips archK8sScope and fromArchitecture on cluster switch while keeping unrelated state keys', () => {
    const scope: ArchK8sScope = {
      kind: 'component',
      label: 'checkout',
      seeds: [{ kind: 'Deployment', namespace: 'boutique', name: 'checkout' }],
      namespaces: ['boutique'],
      clusterKey: '/api|cluster-a',
      returnContext: { domainId: null, archView: null, lens: 'structure', selectedNodeId: null },
    }
    expect(stripArchK8sHistoryState({ archK8sScope: scope, fromArchitecture: true })).toBeNull()
    expect(
      stripArchK8sHistoryState({ archK8sScope: scope, fromArchitecture: true, returnLabel: 'Home' }),
    ).toEqual({ returnLabel: 'Home' })
    expect(stripArchK8sHistoryState(null)).toBeNull()
  })
})
