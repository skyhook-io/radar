import { describe, expect, it } from 'vitest'
import { deriveArchView, extractEgoSubgraph, selectTopDomainsForMap } from './architectureModel'
import type { ArchGraph } from './architectureTypes'

const sampleGraph: ArchGraph = {
  nodes: [
    { id: 'entry/shop/ing', name: 'shop.acme.io', namespace: 'shop', kind: 'Ingress', layer: 'entry', domainId: 'domain/ns/shop', status: 'healthy', reason: 'Ingress' },
    { id: 'wl/shop/Deployment/web', name: 'web', namespace: 'shop', kind: 'Deployment', layer: 'service', domainId: 'domain/ns/shop', status: 'healthy', reason: 'Service' },
    { id: 'wl/shop/Deployment/api', name: 'api', namespace: 'shop', kind: 'Deployment', layer: 'service', domainId: 'domain/ns/shop', status: 'healthy', reason: 'Service' },
    { id: 'wl/shop/Deployment/db', name: 'postgres', namespace: 'shop', kind: 'Deployment', layer: 'data', domainId: 'domain/ns/shop', status: 'healthy', tech: 'postgres', reason: 'DB' },
    { id: 'external/auth0', name: 'Auth0', kind: 'External', layer: 'external', status: 'neutral', tech: 'auth', reason: 'OIDC' },
    { id: 'wl/kube-system/Deployment/coredns', name: 'coredns', namespace: 'kube-system', kind: 'Deployment', layer: 'platform', status: 'healthy', reason: 'Platform' },
  ],
  edges: [
    { id: 'entry/shop/ing->wl/shop/Deployment/web', source: 'entry/shop/ing', target: 'wl/shop/Deployment/web', kind: 'config', protocol: 'HTTP' },
    { id: 'wl/shop/Deployment/web->wl/shop/Deployment/api', source: 'wl/shop/Deployment/web', target: 'wl/shop/Deployment/api', kind: 'observed', protocol: 'HTTP' },
    { id: 'wl/shop/Deployment/api->wl/shop/Deployment/db', source: 'wl/shop/Deployment/api', target: 'wl/shop/Deployment/db', kind: 'inferred', protocol: 'PostgreSQL' },
    { id: 'wl/shop/Deployment/api->external/auth0', source: 'wl/shop/Deployment/api', target: 'external/auth0', kind: 'inferred', protocol: 'HTTPS' },
  ],
  domains: [
    {
      id: 'domain/ns/shop',
      name: 'shop',
      source: 'namespace',
      reason: 'Grouped by namespace shop',
      namespaces: ['shop'],
      nodeIds: ['entry/shop/ing', 'wl/shop/Deployment/web', 'wl/shop/Deployment/api', 'wl/shop/Deployment/db'],
      counts: { entry: 1, service: 2, worker: 0, data: 1, external: 0, platform: 0 },
      status: 'healthy',
    },
  ],
  platformSummary: { totalNodes: 1, groups: [{ name: 'kube-system', count: 1, nodeIds: ['wl/kube-system/Deployment/coredns'], reason: 'Platform' }] },
  trafficSource: 'istio',
  trafficActive: true,
  stats: { businessNodes: 4, platformNodes: 1, externalNodes: 1, domainCount: 1, observedEdges: 1, configEdges: 1, inferredEdges: 2, rawWorkloads: 4, collapsedCount: 0 },
  generatedAt: '2026-12-11T00:00:00Z',
}

describe('deriveArchView', () => {
  it('folds platform nodes by default and keeps business + external nodes', () => {
    const view = deriveArchView(sampleGraph, { layers: {}, hiddenIds: [] }, {
      focusedDomainId: null,
      enabledEdgeKinds: { observed: true, config: true, inferred: true },
      showPlatformNodes: false,
    })

    expect(view.platformNodes.map((n) => n.name)).toEqual(['coredns'])
    expect(view.visibleNodes.map((n) => n.name)).toEqual(['shop.acme.io', 'web', 'api', 'postgres', 'Auth0'])
    expect(view.visibleEdges).toHaveLength(4)
  })

  it('contracts transitive edges when a user hides an intermediary node', () => {
    const view = deriveArchView(
      sampleGraph,
      { layers: {}, hiddenIds: ['wl/shop/Deployment/api'] },
      {
        focusedDomainId: null,
        enabledEdgeKinds: { observed: true, config: true, inferred: true },
        showPlatformNodes: false,
      },
    )

    expect(view.visibleNodes.some((n) => n.name === 'api')).toBe(false)
    const contractedDb = view.visibleEdges.find(
      (e) => e.source === 'wl/shop/Deployment/web' && e.target === 'wl/shop/Deployment/db',
    )
    expect(contractedDb).toBeDefined()
    expect(contractedDb?.contracted).toBe(true)
    expect(contractedDb?.via).toEqual(['api'])
  })

  it('pulls in connected External nodes when focusing a domain', () => {
    const view = deriveArchView(sampleGraph, { layers: {}, hiddenIds: [] }, {
      focusedDomainId: 'domain/ns/shop',
      enabledEdgeKinds: { observed: true, config: true, inferred: true },
      showPlatformNodes: false,
    })

    expect(view.visibleNodes.some((n) => n.name === 'Auth0')).toBe(true)
  })

  it('promotes a platform node back to business via layer override', () => {
    const view = deriveArchView(
      sampleGraph,
      { layers: { 'wl/kube-system/Deployment/coredns': 'service' }, hiddenIds: [] },
      {
        focusedDomainId: null,
        enabledEdgeKinds: { observed: true, config: true, inferred: true },
        showPlatformNodes: false,
      },
    )

    expect(view.platformNodes).toHaveLength(0)
    const promoted = view.visibleNodes.find((n) => n.name === 'coredns')
    expect(promoted?.layer).toBe('service')
  })

  it('extracts a bounded N-hop ego subgraph around a focal node', () => {
    const ego1 = extractEgoSubgraph(sampleGraph.nodes, sampleGraph.edges, 'wl/shop/Deployment/web', 1, 10)
    const names = ego1.nodes.map((n) => n.name)
    expect(names).toContain('web')
    expect(names).toContain('shop.acme.io')
    expect(names).toContain('api')
    // Auth0 is 2 hops away from web (web -> api -> Auth0)
    expect(names).not.toContain('Auth0')
  })

  it('skips quadratic transitive edge contraction through a high-degree suppressed hub', () => {
    const hubId = 'wl/obs/Deployment/otel-collector'
    const nodes: ArchGraph['nodes'] = [
      { id: hubId, name: 'otel-collector', namespace: 'obs', kind: 'Deployment', layer: 'platform', status: 'healthy', reason: 'Platform' },
    ]
    const edges: ArchGraph['edges'] = []
    for (let i = 0; i < 20; i++) {
      const srcId = `wl/app/Deployment/svc-${i}`
      const dstId = `wl/app/Deployment/sink-${i}`
      nodes.push(
        { id: srcId, name: `svc-${i}`, namespace: 'app', kind: 'Deployment', layer: 'service', domainId: 'domain/ns/app', status: 'healthy', reason: 'Service' },
        { id: dstId, name: `sink-${i}`, namespace: 'app', kind: 'Deployment', layer: 'data', domainId: 'domain/ns/app', status: 'healthy', reason: 'Data' },
      )
      edges.push(
        { id: `${srcId}->${hubId}`, source: srcId, target: hubId, kind: 'observed', protocol: 'gRPC' },
        { id: `${hubId}->${dstId}`, source: hubId, target: dstId, kind: 'observed', protocol: 'gRPC' },
      )
    }
    const bigGraph: ArchGraph = {
      ...sampleGraph,
      nodes,
      edges,
      domains: [{ ...sampleGraph.domains[0], id: 'domain/ns/app', name: 'app', nodeIds: nodes.filter((n) => n.id !== hubId).map((n) => n.id) }],
    }
    const view = deriveArchView(bigGraph, { layers: {}, hiddenIds: [] }, {
      focusedDomainId: null,
      enabledEdgeKinds: { observed: true, config: true, inferred: true },
      showPlatformNodes: false,
    })
    // 20 * 20 = 400 > 64 -> must NOT synthesize 400 fake pairwise edges through the platform hub!
    expect(view.visibleEdges).toHaveLength(0)
  })

  it('selects top domains by inter-domain connectivity and size for Overview Map', () => {
    const domains = Array.from({ length: 40 }, (_, i) => ({
      ...sampleGraph.domains[0],
      id: `d-${i}`,
      name: `team-${i}`,
      nodeIds: Array.from({ length: i === 39 ? 5 : 2 }, (_, j) => `n-${i}-${j}`),
    }))
    const domainEdges = [{ source: 'd-38', target: 'd-39', linkCount: 10 }]
    const res = selectTopDomainsForMap(domains, domainEdges, 10)
    expect(res.domains).toHaveLength(10)
    expect(res.omittedCount).toBe(30)
    expect(res.domains[0].id).toBe('d-39')
    expect(res.domains[1].id).toBe('d-38')
  })

  it('handles null/empty domains safely without crashing and marks contracted edges as inferred', () => {
    const emptyGraph = { ...sampleGraph, nodes: [], edges: [], domains: null as unknown as ArchGraph['domains'] }
    const emptyView = deriveArchView(emptyGraph, { layers: {}, hiddenIds: [] }, {
      focusedDomainId: null,
      enabledEdgeKinds: { observed: true, config: true, inferred: true },
      showPlatformNodes: false,
    })
    expect(emptyView.domains).toEqual([])
    expect(emptyView.visibleNodes).toEqual([])

    // Hiding an intermediary whose incoming and outgoing edges are BOTH observed still produces 'inferred'
    // and propagates directionUnknown even when the undirected hop is stored in reversed endpoint order.
    const obsGraph: ArchGraph = {
      ...sampleGraph,
      edges: [
        { id: 'api->web', source: 'wl/shop/Deployment/api', target: 'wl/shop/Deployment/web', kind: 'observed', protocol: 'HTTP', directionUnknown: true },
        { id: 'api->db', source: 'wl/shop/Deployment/api', target: 'wl/shop/Deployment/db', kind: 'observed', protocol: 'PostgreSQL' },
      ],
    }
    const contractedView = deriveArchView(obsGraph, { layers: {}, hiddenIds: ['wl/shop/Deployment/api'] }, {
      focusedDomainId: null,
      enabledEdgeKinds: { observed: true, config: true, inferred: true },
      showPlatformNodes: false,
    })
    const edge = contractedView.visibleEdges.find(
      (e) =>
        (e.source === 'wl/shop/Deployment/web' && e.target === 'wl/shop/Deployment/db') ||
        (e.source === 'wl/shop/Deployment/db' && e.target === 'wl/shop/Deployment/web'),
    )
    expect(edge?.contracted).toBe(true)
    expect(edge?.kind).toBe('inferred')
    expect(edge?.directionUnknown).toBe(true)

    // Group focus retains cross-group data stores connected via an undirected edge
    // regardless of whether the data store is stored as source or target.
    const crossDomainGraph: ArchGraph = {
      ...sampleGraph,
      nodes: [
        { ...sampleGraph.nodes[1], id: 'wl/shop/Deployment/api', name: 'api', layer: 'service', domainId: 'domain/shop' },
        { ...sampleGraph.nodes[2], id: 'wl/a-data/StatefulSet/postgres', name: 'postgres', layer: 'data', domainId: 'domain/data' },
      ],
      domains: [
        { ...sampleGraph.domains[0], id: 'domain/shop', name: 'shop', nodeIds: ['wl/shop/Deployment/api'] },
        { ...sampleGraph.domains[0], id: 'domain/data', name: 'data', nodeIds: ['wl/a-data/StatefulSet/postgres'] },
      ],
      edges: [
        {
          id: 'wl/a-data/StatefulSet/postgres->wl/shop/Deployment/api',
          source: 'wl/a-data/StatefulSet/postgres',
          target: 'wl/shop/Deployment/api',
          kind: 'inferred',
          contracted: true,
          directionUnknown: true,
        },
      ],
    }
    const focusedView = deriveArchView(crossDomainGraph, { layers: {}, hiddenIds: [] }, {
      focusedDomainId: 'domain/shop',
      enabledEdgeKinds: { observed: true, config: true, inferred: true },
      showPlatformNodes: false,
    })
    expect(focusedView.visibleNodes.map((n) => n.name)).toContain('postgres')
    expect(focusedView.visibleEdges).toHaveLength(1)
  })
})
