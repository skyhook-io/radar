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

  it('keeps platformNodes and hiddenUserNodes disjoint and assigns first-class infra domains', () => {
    const graph: ArchGraph = {
      ...sampleGraph,
      nodes: [
        ...sampleGraph.nodes,
        { id: 'wl/monitoring/Deployment/vmagent', name: 'vmagent', namespace: 'monitoring', kind: 'Deployment', layer: 'platform', status: 'degraded', reason: 'Monitoring add-on' },
        { id: 'wl/monitoring/Deployment/vmalert', name: 'vmalert', namespace: 'monitoring', kind: 'Deployment', layer: 'platform', status: 'healthy', reason: 'Monitoring add-on' },
      ],
    }

    // Hiding a platform node moves it to hiddenUserNodes ONLY (never double-counted in platformNodes).
    const hiddenOne = deriveArchView(
      graph,
      { layers: {}, hiddenIds: ['wl/monitoring/Deployment/vmalert'] },
      {
        focusedDomainId: null,
        enabledEdgeKinds: { observed: true, config: true, inferred: true },
        infraVisibility: { showAll: false, revealedGroups: ['monitoring'], revealedIds: [] },
      },
    )
    expect(hiddenOne.hiddenUserNodes.map((n) => n.name)).toEqual(['vmalert'])
    expect(hiddenOne.platformNodes.map((n) => n.name).sort()).toEqual(['coredns', 'vmagent'])
    expect(hiddenOne.visiblePlatformIds.has('wl/monitoring/Deployment/vmagent')).toBe(true)
    expect(hiddenOne.visiblePlatformIds.has('wl/kube-system/Deployment/coredns')).toBe(false)

    // Revealed infrastructure is clustered into a first-class dom:infra:<ns> domain (never orphaned).
    const infraDom = hiddenOne.domains.find((d) => d.id === 'dom:infra:monitoring')
    expect(infraDom).toBeDefined()
    expect(infraDom?.source).toBe('infrastructure')
    expect(infraDom?.counts.platform).toBe(1)
    expect(infraDom?.status).toBe('degraded')

    // Promoting a platform node without a server domainId assigns a namespace domain (never orphaned).
    const promoted = deriveArchView(
      graph,
      { layers: { 'wl/monitoring/Deployment/vmagent': 'service' }, hiddenIds: [] },
      {
        focusedDomainId: null,
        enabledEdgeKinds: { observed: true, config: true, inferred: true },
        infraVisibility: { showAll: false, revealedGroups: [], revealedIds: [] },
      },
    )
    const promotedNode = promoted.visibleNodes.find((n) => n.name === 'vmagent')
    expect(promotedNode?.domainId).toBe('dom:ns:monitoring')
    expect(promoted.domains.some((d) => d.id === 'dom:ns:monitoring' && d.counts.service === 1)).toBe(true)
  })

  it('auto-reveals infrastructure when scope has only platform workloads (no empty wall)', () => {
    const infraOnlyGraph: ArchGraph = {
      ...sampleGraph,
      nodes: [
        { id: 'wl/kube-system/Deployment/coredns', name: 'coredns', namespace: 'kube-system', kind: 'Deployment', layer: 'platform', status: 'healthy', reason: 'Platform' },
        { id: 'wl/kube-system/DaemonSet/kube-proxy', name: 'kube-proxy', namespace: 'kube-system', kind: 'DaemonSet', layer: 'platform', status: 'healthy', reason: 'Platform' },
      ],
      edges: [],
      domains: [],
    }
    const view = deriveArchView(
      infraOnlyGraph,
      { layers: {}, hiddenIds: [] },
      {
        focusedDomainId: null,
        enabledEdgeKinds: { observed: true, config: true, inferred: true },
        infraVisibility: { showAll: false, revealedGroups: [], revealedIds: [] },
      },
    )
    expect(view.autoShownInfra).toBe(true)
    expect(view.visibleNodes.map((n) => n.name).sort()).toEqual(['coredns', 'kube-proxy'])
    expect(view.domains.map((d) => d.id)).toEqual(['dom:infra:kube-system'])
  })

  it('retains server-contracted via edges inside focused domains and pulls in 1-hop revealed infra', () => {
    const graphWithVia: ArchGraph = {
      ...sampleGraph,
      nodes: [
        { id: 'wl/shop/Deployment/web', name: 'web', namespace: 'shop', kind: 'Deployment', layer: 'service', domainId: 'domain/ns/shop', status: 'healthy', reason: 'Service' },
        { id: 'wl/shop/Deployment/api', name: 'api', namespace: 'shop', kind: 'Deployment', layer: 'service', domainId: 'domain/ns/shop', status: 'healthy', reason: 'Service' },
        { id: 'wl/envoy/Deployment/proxy', name: 'envoy-proxy', namespace: 'envoy', kind: 'Deployment', layer: 'platform', status: 'healthy', reason: 'Proxy' },
      ],
      edges: [
        // Server contracted web -> envoy-proxy -> api into a shortcut edge with via:['envoy-proxy']
        { id: 'web->api', source: 'wl/shop/Deployment/web', target: 'wl/shop/Deployment/api', kind: 'observed', contracted: true, via: ['envoy-proxy'] },
        // Raw edges through envoy-proxy also exist when envoy-proxy is shown
        { id: 'web->envoy', source: 'wl/shop/Deployment/web', target: 'wl/envoy/Deployment/proxy', kind: 'observed' },
        { id: 'envoy->api', source: 'wl/envoy/Deployment/proxy', target: 'wl/shop/Deployment/api', kind: 'observed' },
      ],
      domains: [
        {
          id: 'domain/ns/shop',
          name: 'shop',
          source: 'namespace',
          reason: 'Namespace shop',
          namespaces: ['shop'],
          nodeIds: ['wl/shop/Deployment/web', 'wl/shop/Deployment/api'],
          counts: { entry: 0, service: 2, worker: 0, data: 0, external: 0, platform: 0 },
          status: 'healthy',
        },
      ],
    }

    // 1. When envoy-proxy is folded, focused shop keeps the contracted web->api shortcut.
    const foldedFocused = deriveArchView(
      graphWithVia,
      { layers: {}, hiddenIds: [] },
      {
        focusedDomainId: 'domain/ns/shop',
        enabledEdgeKinds: { observed: true, config: true, inferred: true },
        infraVisibility: { showAll: false, revealedGroups: [], revealedIds: [] },
      },
    )
    expect(foldedFocused.visibleEdges.map((e) => e.id)).toEqual(['web->api'])

    // 2. When envoy-proxy is revealed, focused shop pulls it in as a 1-hop connected infra neighbor
    //    AND replaces the redundant via shortcut with the actual 2-hop web->envoy->api path!
    const shownFocused = deriveArchView(
      graphWithVia,
      { layers: {}, hiddenIds: [] },
      {
        focusedDomainId: 'domain/ns/shop',
        enabledEdgeKinds: { observed: true, config: true, inferred: true },
        infraVisibility: { showAll: true, revealedGroups: [], revealedIds: [] },
      },
    )
    expect(shownFocused.visibleNodes.map((n) => n.name).sort()).toEqual(['api', 'envoy-proxy', 'web'])
    expect(shownFocused.visibleEdges.map((e) => e.id).sort()).toEqual(['envoy->api', 'web->envoy'])
  })

  it('contracts 2-hop chains across adjacent hidden nodes and reports hidden infra faults in Health lens', () => {
    const chainGraph: ArchGraph = {
      ...sampleGraph,
      nodes: [
        { id: 'a', name: 'frontend', namespace: 'app', kind: 'Deployment', layer: 'service', domainId: 'dom:app', status: 'healthy', reason: 'Service' },
        { id: 'b', name: 'hop1', namespace: 'app', kind: 'Deployment', layer: 'service', domainId: 'dom:app', status: 'healthy', reason: 'Service' },
        { id: 'c', name: 'hop2', namespace: 'app', kind: 'Deployment', layer: 'service', domainId: 'dom:app', status: 'healthy', reason: 'Service' },
        { id: 'd', name: 'db', namespace: 'app', kind: 'StatefulSet', layer: 'data', domainId: 'dom:app', status: 'healthy', reason: 'Data' },
      ],
      edges: [
        { id: 'a->b', source: 'a', target: 'b', kind: 'observed' },
        { id: 'b->c', source: 'b', target: 'c', kind: 'observed' },
        { id: 'c->d', source: 'c', target: 'd', kind: 'observed' },
      ],
      domains: [
        { ...sampleGraph.domains[0], id: 'dom:app', name: 'app', nodeIds: ['a', 'b', 'c', 'd'] },
      ],
    }

    const view = deriveArchView(
      chainGraph,
      { layers: {}, hiddenIds: ['b', 'c'] },
      {
        focusedDomainId: null,
        enabledEdgeKinds: { observed: true, config: true, inferred: true },
      },
    )
    const contracted = view.visibleEdges.find((e) => e.source === 'a' && e.target === 'd')
    expect(contracted).toBeDefined()
    expect(contracted?.via).toEqual(['hop1', 'hop2'])

    // Health & Changes lens surfaces hidden infrastructure faults honestly instead of claiming all healthy.
    const health = computeLensOverlay(
      'health',
      view.visibleNodes,
      view.visibleEdges,
      { servicesComplete: true, workloadsComplete: true, trafficStatus: 'none', signalsIncluded: true, podsComplete: true },
      { hiddenInfraFaultCount: 2 },
    )!
    expect(health.summaryParts.join(' ')).toContain('2 unhealthy/degraded in hidden Infrastructure')

    // Entry & Policy lens evaluates revealed platform workloads instead of silently skipping them.
    const entryPlatformNodes: ArchGraph['nodes'] = [
      { id: 'ing', name: 'grafana.example.com', kind: 'Ingress', layer: 'entry', status: 'healthy', reason: 'Ingress' },
      {
        id: 'graf',
        name: 'grafana',
        kind: 'Deployment',
        layer: 'platform',
        status: 'healthy',
        reason: 'Platform',
        signals: { networkPolicy: { ingressIsolated: false, egressIsolated: false } },
      },
    ]
    const entryPlatformEdges: ArchGraph['edges'] = [
      { id: 'ing->graf', source: 'ing', target: 'graf', kind: 'config' },
    ]
    const policy = computeLensOverlay(
      'policy',
      entryPlatformNodes,
      entryPlatformEdges,
      { servicesComplete: true, workloadsComplete: true, trafficStatus: 'none', signalsIncluded: true, podsComplete: true, networkPoliciesComplete: true },
    )!
    expect(policy.nodes.get('graf')?.pill?.label).toBe('Entry backend · No K8s NetPol')
    expect(policy.summaryParts).toContain('1 entry backend')
  })

  it('preserves ungrouped sharedBackbones, avoids display-name domain hijacking, auto-shows infra with Ingress, bounds 2-hop hubs, and tracks rendered vs revealed infra under focus', () => {
    // 1. Shared backbone stays ungrouped and promoted node never joins an unrelated part-of domain
    //    whose display name happens to match the namespace.
    const bbGraph: ArchGraph = {
      ...sampleGraph,
      nodes: [
        { id: 'bb-pg', name: 'shared-postgres', namespace: 'data', kind: 'StatefulSet', layer: 'data', sharedBackbone: true, status: 'healthy', reason: 'Shared DB' },
        { id: 'pay-svc', name: 'pay-api', namespace: 'payments', kind: 'Deployment', layer: 'service', domainId: 'dom:part-of:monitoring', status: 'healthy', reason: 'Service' },
        { id: 'mon-app', name: 'vmagent', namespace: 'monitoring', kind: 'Deployment', layer: 'platform', status: 'healthy', reason: 'Platform' },
      ],
      edges: [],
      domains: [
        {
          id: 'dom:part-of:monitoring',
          name: 'monitoring',
          source: 'part-of',
          reason: 'part-of=monitoring in payments',
          namespaces: ['payments'],
          nodeIds: ['pay-svc'],
          counts: { entry: 0, service: 1, worker: 0, data: 0, external: 0, platform: 0 },
          status: 'healthy',
        },
      ],
    }
    const bbView = deriveArchView(
      bbGraph,
      { layers: { 'mon-app': 'service' }, hiddenIds: [] },
      {
        focusedDomainId: null,
        enabledEdgeKinds: { observed: true, config: true, inferred: true },
      },
    )
    expect(bbView.visibleNodes.find((n) => n.id === 'bb-pg')?.domainId).toBeUndefined()
    expect(bbView.domains.some((d) => d.nodeIds.includes('bb-pg'))).toBe(false)
    expect(bbView.visibleNodes.find((n) => n.id === 'mon-app')?.domainId).toBe('dom:ns:monitoring')

    // 2. Ingress (entry) in an infra-only namespace (e.g. monitoring) must NOT disable autoShownInfra.
    const monWithIngress: ArchGraph = {
      ...sampleGraph,
      nodes: [
        { id: 'ing-graf', name: 'grafana.acme.io', namespace: 'monitoring', kind: 'Ingress', layer: 'entry', domainId: 'dom:ns:monitoring', status: 'healthy', reason: 'Ingress' },
        { id: 'wl-graf', name: 'grafana', namespace: 'monitoring', kind: 'Deployment', layer: 'platform', status: 'healthy', reason: 'Platform' },
      ],
      edges: [{ id: 'ing->graf', source: 'ing-graf', target: 'wl-graf', kind: 'config' }],
      domains: [],
    }
    const monView = deriveArchView(
      monWithIngress,
      { layers: {}, hiddenIds: [] },
      { focusedDomainId: null, enabledEdgeKinds: { observed: true, config: true, inferred: true } },
    )
    expect(monView.autoShownInfra).toBe(true)
    expect(monView.visibleNodes.map((n) => n.id).sort()).toEqual(['ing-graf', 'wl-graf'])

    // 3. 2-hop hub fan-out guard blocks 20 callers -> hidden X -> hidden Y -> 20 sinks (400 > 64).
    const twoHopNodes: ArchGraph['nodes'] = [
      { id: 'hub-x', name: 'hub-x', namespace: 'infra', kind: 'Deployment', layer: 'platform', status: 'healthy', reason: 'Platform' },
      { id: 'hub-y', name: 'hub-y', namespace: 'infra', kind: 'Deployment', layer: 'platform', status: 'healthy', reason: 'Platform' },
    ]
    const twoHopEdges: ArchGraph['edges'] = [
      { id: 'x->y', source: 'hub-x', target: 'hub-y', kind: 'observed' },
    ]
    for (let i = 0; i < 20; i++) {
      twoHopNodes.push(
        { id: `src-${i}`, name: `src-${i}`, namespace: 'app', kind: 'Deployment', layer: 'service', domainId: 'dom:app', status: 'healthy', reason: 'Service' },
        { id: `dst-${i}`, name: `dst-${i}`, namespace: 'app', kind: 'Deployment', layer: 'data', domainId: 'dom:app', status: 'healthy', reason: 'Data' },
      )
      twoHopEdges.push(
        { id: `src-${i}->x`, source: `src-${i}`, target: 'hub-x', kind: 'observed' },
        { id: `y->dst-${i}`, source: 'hub-y', target: `dst-${i}`, kind: 'observed' },
      )
    }
    const twoHopView = deriveArchView(
      { ...sampleGraph, nodes: twoHopNodes, edges: twoHopEdges, domains: [] },
      { layers: {}, hiddenIds: [] },
      { focusedDomainId: null, enabledEdgeKinds: { observed: true, config: true, inferred: true } },
    )
    expect(twoHopView.visibleEdges).toHaveLength(0)

    // 4. Focused domain distinguishes rendered visiblePlatformIds from globally revealedPlatformIds
    //    and retains unrendered infra in hiddenPlatformNodes so Health warnings stay truthful.
    const focusInfraGraph: ArchGraph = {
      ...sampleGraph,
      nodes: [
        { id: 'app-a', name: 'app-a', namespace: 'shop', kind: 'Deployment', layer: 'service', domainId: 'dom:shop', status: 'healthy', reason: 'Service' },
        { id: 'inf-conn', name: 'envoy', namespace: 'envoy', kind: 'Deployment', layer: 'platform', status: 'healthy', reason: 'Platform' },
        { id: 'inf-other', name: 'broken-add-on', namespace: 'kube-system', kind: 'Deployment', layer: 'platform', status: 'unhealthy', reason: 'Platform' },
      ],
      edges: [{ id: 'a->envoy', source: 'app-a', target: 'inf-conn', kind: 'observed' }],
      domains: [
        { ...sampleGraph.domains[0], id: 'dom:shop', name: 'shop', nodeIds: ['app-a'] },
      ],
    }
    const focusedInfraView = deriveArchView(
      focusInfraGraph,
      { layers: {}, hiddenIds: [] },
      {
        focusedDomainId: 'dom:shop',
        enabledEdgeKinds: { observed: true, config: true, inferred: true },
        infraVisibility: { showAll: true, revealedGroups: [], revealedIds: [] },
      },
    )
    expect(Array.from(focusedInfraView.revealedPlatformIds).sort()).toEqual(['inf-conn', 'inf-other'])
    expect(Array.from(focusedInfraView.visiblePlatformIds)).toEqual(['inf-conn'])
    expect(focusedInfraView.hiddenPlatformNodes.map((n) => n.id)).toEqual(['inf-other'])
  })

  it('filters standalone (0-edge) components cleanly when hideStandalone is enabled', () => {
    const graphWithStandalone: ArchGraph = {
      ...sampleGraph,
      nodes: [
        ...sampleGraph.nodes,
        {
          id: 'wl/cron/CronJob/nightly-cleanup',
          name: 'nightly-cleanup',
          namespace: 'cron',
          kind: 'CronJob',
          layer: 'worker',
          domainId: 'dom:cron',
          status: 'healthy',
          reason: 'Worker',
        },
        {
          id: 'wl/ops/Deployment/solo-agent',
          name: 'solo-agent',
          namespace: 'ops',
          kind: 'Deployment',
          layer: 'platform',
          status: 'healthy',
          reason: 'Platform',
        },
      ],
      domains: [
        ...sampleGraph.domains,
        {
          ...sampleGraph.domains[0],
          id: 'dom:cron',
          name: 'cron',
          source: 'namespace',
          namespaces: ['cron'],
          status: 'healthy',
          nodeIds: ['wl/cron/CronJob/nightly-cleanup'],
          counts: { entry: 0, service: 0, worker: 1, data: 0, external: 0, platform: 0 },
        },
      ],
    }

    // With hideStandalone: false, standaloneCount reports the 1 visible standalone worker (platform still hidden).
    const shown = deriveArchView(
      graphWithStandalone,
      { layers: {}, hiddenIds: [] },
      { focusedDomainId: null, enabledEdgeKinds: { observed: true, config: true, inferred: true }, hideStandalone: false },
    )
    expect(shown.standaloneCount).toBe(1)
    expect(shown.hiddenStandaloneIds.size).toBe(0)
    expect(shown.visibleNodes.some((n) => n.id === 'wl/cron/CronJob/nightly-cleanup')).toBe(true)

    // With hideStandalone: true, standalone worker and its standalone-only domain are removed; connected nodes stay.
    const hidden = deriveArchView(
      graphWithStandalone,
      { layers: {}, hiddenIds: [] },
      { focusedDomainId: null, enabledEdgeKinds: { observed: true, config: true, inferred: true }, hideStandalone: true },
    )
    expect(hidden.standaloneCount).toBe(1)
    expect(Array.from(hidden.hiddenStandaloneIds)).toEqual(['wl/cron/CronJob/nightly-cleanup'])
    expect(hidden.visibleNodes.some((n) => n.id === 'wl/cron/CronJob/nightly-cleanup')).toBe(false)
    expect(hidden.visibleNodes.map((n) => n.name).sort()).toEqual(['Auth0', 'api', 'postgres', 'shop.acme.io', 'web'])
    expect(hidden.domains.some((d) => d.id === 'dom:cron')).toBe(false)

    // When a standalone platform component is revealed AND hideStandalone is on,
    // visiblePlatformIds excludes it truthfully so counts stay consistent.
    const hiddenWithInfra = deriveArchView(
      graphWithStandalone,
      { layers: {}, hiddenIds: [] },
      {
        focusedDomainId: null,
        enabledEdgeKinds: { observed: true, config: true, inferred: true },
        infraVisibility: { showAll: false, revealedGroups: ['ops'], revealedIds: [] },
        hideStandalone: true,
      },
    )
    expect(hiddenWithInfra.standaloneCount).toBe(2)
    expect(hiddenWithInfra.hiddenStandaloneIds.has('wl/ops/Deployment/solo-agent')).toBe(true)
    expect(hiddenWithInfra.visiblePlatformIds.has('wl/ops/Deployment/solo-agent')).toBe(false)
    expect(hiddenWithInfra.domains.some((d) => d.id === 'dom:infra:ops')).toBe(false)
  })

  it('retains directed data -> service edges in focused domain and keeps unmeasured domainEdge health undefined', () => {
    const brokerGraph: ArchGraph = {
      ...sampleGraph,
      nodes: [
        ...sampleGraph.nodes,
        {
          id: 'cr/messaging/Broker/events',
          name: 'events',
          namespace: 'messaging',
          kind: 'Broker',
          layer: 'data',
          domainId: 'dom:messaging',
          status: 'healthy',
          reason: 'Knative Broker',
        },
      ],
      edges: [
        ...sampleGraph.edges,
        {
          id: 'e-broker-api',
          source: 'cr/messaging/Broker/events',
          target: 'wl/shop/Deployment/api',
          kind: 'config',
          protocol: 'CloudEvents',
          evidence: ['Knative Trigger'],
        },
      ],
      domains: [
        ...sampleGraph.domains,
        {
          id: 'dom:messaging',
          name: 'messaging',
          source: 'namespace',
          reason: 'Namespace messaging',
          namespaces: ['messaging'],
          nodeIds: ['cr/messaging/Broker/events'],
          counts: { entry: 0, service: 0, worker: 0, data: 1, external: 0, platform: 0 },
          status: 'healthy',
        },
      ],
    }

    const focused = deriveArchView(
      brokerGraph,
      { layers: {}, hiddenIds: [] },
      { focusedDomainId: 'domain/ns/shop', enabledEdgeKinds: { observed: true, config: true, inferred: true } },
    )
    expect(focused.visibleNodes.some((n) => n.id === 'cr/messaging/Broker/events')).toBe(true)
    expect(focused.visibleEdges.some((e) => e.id === 'e-broker-api')).toBe(true)

    const crossDom = focused.domainEdges.find((e) => e.source === 'dom:messaging' && e.target === 'domain/ns/shop')
    expect(crossDom).toBeDefined()
    expect(crossDom?.health).toBeUndefined()
  })

  it('surfaces hidden rail, standalone, and user-hidden faults in Health & Changes summary', () => {
    const overlay = computeLensOverlay(
      'health',
      sampleGraph.nodes.filter((n) => n.layer !== 'platform'),
      sampleGraph.edges,
      {
        servicesComplete: true,
        workloadsComplete: true,
        trafficStatus: 'none',
        signalsIncluded: true,
        podsComplete: true,
        changesAvailable: true,
      },
      {
        hiddenInfraFaultCount: 1,
        hiddenRailFaultCount: 2,
        hiddenStandaloneFaultCount: 3,
        hiddenUserFaultCount: 1,
      },
    )
    expect(overlay).not.toBeNull()
    const summary = overlay!.summaryParts.join(' | ')
    expect(summary).toContain('+1 unhealthy/degraded in hidden Infrastructure')
    expect(summary).toContain('+2 in Shared services rail')
    expect(summary).toContain('+3 in hidden standalone')
    expect(summary).toContain('+1 in hidden components')
  })
})
