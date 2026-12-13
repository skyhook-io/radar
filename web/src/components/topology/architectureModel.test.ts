import { describe, expect, it } from 'vitest'
import { computeLensOverlay, deriveArchView, extractEgoSubgraph, selectTopDomainsForMap } from './architectureModel'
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

  it('computes Health & Changes, Entry & Policy, and Traffic lenses accurately', () => {
    const nowMs = Date.parse('2026-12-13T12:00:00Z')
    const nodes: ArchGraph['nodes'] = [
      { id: 'entry/shop', name: 'shop.example.com', kind: 'Ingress', layer: 'entry', status: 'healthy', reason: 'Ingress' },
      {
        id: 'wl/shop/api',
        name: 'api',
        kind: 'Deployment',
        layer: 'service',
        status: 'healthy',
        reason: 'Service',
        signals: {
          recentChange: { timestamp: '2026-12-13T11:45:00Z', summary: 'Image updated', eventType: 'update' },
          networkPolicy: { ingressIsolated: true, policyNames: ['allow-api'] },
        },
      },
      {
        id: 'wl/shop/db',
        name: 'postgres',
        kind: 'StatefulSet',
        layer: 'data',
        status: 'unhealthy',
        reason: 'Data',
        signals: {
          unhealthyPods: 1,
          privileged: true,
          networkPolicy: { ingressIsolated: false, egressIsolated: false },
        },
      },
      {
        id: 'wl/shop/worker',
        name: 'worker',
        kind: 'Deployment',
        layer: 'worker',
        status: 'healthy',
        reason: 'Worker',
        signals: {
          recentChange: { timestamp: '2026-12-13T11:30:00Z', summary: 'Scaled to 3', eventType: 'update' },
        },
      },
    ]
    const edges: ArchGraph['edges'] = [
      { id: 'e1', source: 'entry/shop', target: 'wl/shop/api', kind: 'config', protocol: 'HTTP' },
      {
        id: 'e2',
        source: 'wl/shop/api',
        target: 'wl/shop/db',
        kind: 'observed',
        protocol: 'PostgreSQL',
        observed: { requestRate: 20, errorRate: 2, latencyP95Ms: 320, health: 'error' },
      },
      // Inferred (env/KEDA) edge MUST NOT propagate incident impact or entry exposure.
      { id: 'e3', source: 'wl/shop/worker', target: 'wl/shop/db', kind: 'inferred', protocol: 'PostgreSQL' },
    ]
    const fullCov = {
      servicesComplete: true,
      workloadsComplete: true,
      trafficStatus: 'active',
      signalsIncluded: true,
      podsComplete: true,
      networkPoliciesComplete: true,
      cniPoliciesPresent: true,
      changesAvailable: true,
    }

    // Default structure lens returns null (zero visual mutation).
    expect(computeLensOverlay('structure', nodes, edges, undefined, { nowMs })).toBeNull()

    // Loading, capabilities-failed, and older-Radar availability states never emit false claims.
    const loadingHealth = computeLensOverlay('health', nodes, edges, { servicesComplete: true, workloadsComplete: true, trafficStatus: 'none' }, { nowMs, signalsLoading: true })!
    expect(loadingHealth.summaryParts[0]).toContain('Loading')
    expect(loadingHealth.summaryParts.join(' ')).not.toContain('healthy')
    const failedCaps = computeLensOverlay('health', nodes, edges, undefined, { nowMs, signalsCheckFailed: true })!
    expect(failedCaps.summaryParts[0]).toContain("Couldn't verify")
    const unsupportedPolicy = computeLensOverlay('policy', nodes, edges, undefined, { nowMs, signalsSupported: false })!
    expect(unsupportedPolicy.summaryParts[0]).toContain('newer Radar')
    const missingSignals = computeLensOverlay('policy', nodes, edges, { servicesComplete: true, workloadsComplete: true, trafficStatus: 'none' }, { nowMs })!
    expect(missingSignals.summaryParts[0]).toContain('unavailable')

    // Health & Changes: db is unhealthy -> traces across observed/config ONLY (api = 1-hop Upstream caller
    // preserving its recentChange suffix, entry/shop = 2-hop Transitive route); worker via inferred edge stays healthy.
    const health = computeLensOverlay('health', nodes, edges, fullCov, { nowMs })!
    expect(health.nodes.get('wl/shop/db')?.ring).toBe('error')
    expect(health.nodes.get('wl/shop/db')?.pill?.label).toBe('1 unhealthy pod')
    expect(health.nodes.get('wl/shop/api')?.pill?.label).toBe('Upstream caller · Changed 15m ago')
    expect(health.nodes.get('entry/shop')?.pill?.label).toBe('Transitive route')
    expect(health.nodes.get('wl/shop/worker')?.pill?.label).toBe('Changed 30m ago')
    expect(health.nodes.get('wl/shop/worker')?.ring).toBe('info')
    expect(health.edges.get('e3')?.dimmed).toBe(true)

    // Partial pod visibility never prints an unqualified healthy summary.
    const healthyNodes = nodes.map((n) => ({ ...n, status: 'healthy' as const, signals: undefined }))
    const partialHealth = computeLensOverlay('health', healthyNodes, edges, { ...fullCov, podsComplete: false }, { nowMs })!
    expect(partialHealth.summaryParts[0]).toContain('partial visibility')
    expect(partialHealth.caveat).toContain('Pod health visibility is restricted')

    // Entry & Policy: 1-hop direct entry backend (api) gets neutral K8s NetPol pill;
    // 2-hop downstream privileged postgres is NOT counted in entry exposure; rejected Gateway routes are excluded!
    const edgesWithRejected: ArchGraph['edges'] = [
      ...edges,
      { id: 'e-rej', source: 'entry/shop', target: 'wl/shop/db', kind: 'config', protocol: 'HTTP', routeRejected: true },
    ]
    const policy = computeLensOverlay('policy', nodes, edgesWithRejected, fullCov, { nowMs })!
    expect(policy.nodes.get('wl/shop/api')?.pill?.label).toBe('K8s NetPol (in)')
    expect(policy.nodes.get('wl/shop/api')?.pill?.tone).toBe('neutral')
    expect(policy.nodes.get('wl/shop/db')?.pill?.label).toBe('No K8s NetPol')
    expect(policy.summaryParts).toContain('1 entry backend')
    expect(policy.summaryParts).toContain('1 downstream')
    expect(policy.summaryParts).toContain('1 rejected route link excluded')
    expect(policy.summaryParts.join(' ')).not.toContain('privileged/hostNetwork entry backend')
    expect(policy.nodes.get('wl/shop/worker')?.dimmed).toBe(true)
    expect(policy.caveat).toContain('Cilium or Calico')

    // Withheld pod visibility in Entry & Policy explains withheld posture cleanly.
    const nodesNoSignals = nodes.map((n) => ({ ...n, signals: undefined }))
    const restrictedPolicy = computeLensOverlay('policy', nodesNoSignals, edges, { ...fullCov, podsComplete: false, networkPoliciesComplete: false }, { nowMs })!
    expect(restrictedPolicy.caveat).toContain('Pod visibility is restricted')

    // Line filter awareness in Traffic and Policy lenses.
    const hiddenTraffic = computeLensOverlay('traffic', nodes, edges, fullCov, { nowMs, hiddenEdgeKinds: { observed: true } })!
    expect(hiddenTraffic.summaryParts[0]).toContain('hidden by line filter')
    const hiddenPolicy = computeLensOverlay('policy', nodes, edges, fullCov, { nowMs, hiddenEdgeKinds: { config: true } })!
    expect(hiddenPolicy.summaryParts[0]).toContain('hidden by line filter')

    // Traffic: observed edge carries RPS + error % + max p95 label; non-observed edges are dimmed.
    const traffic = computeLensOverlay('traffic', nodes, edges, fullCov, { nowMs })!
    expect(traffic.edges.get('e2')?.label).toContain('20 rps')
    expect(traffic.edges.get('e2')?.label).toContain('10.0% err')
    expect(traffic.edges.get('e2')?.label).toContain('max p95 320ms')
    expect(traffic.edges.get('e1')?.dimmed).toBe(true)

    // Traffic empty states distinguish disconnected, error, and quiet window.
    const noObsEdges = edges.filter((e) => e.kind !== 'observed')
    expect(computeLensOverlay('traffic', nodes, noObsEdges, { ...fullCov, trafficStatus: 'not_connected' }, { nowMs })!.summaryParts[0]).toContain('No live traffic source connected')
    expect(computeLensOverlay('traffic', nodes, noObsEdges, { ...fullCov, trafficStatus: 'error' }, { nowMs })!.summaryParts[0]).toContain('Live traffic query failed')
    expect(computeLensOverlay('traffic', nodes, noObsEdges, { ...fullCov, trafficStatus: 'none' }, { nowMs })!.summaryParts[0]).toContain('No live flows observed')
  })
})
