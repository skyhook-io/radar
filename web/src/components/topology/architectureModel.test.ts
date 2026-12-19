import { describe, expect, it } from 'vitest'
import {
  EMPTY_INFRA_VISIBILITY,
  computeBackboneQuietState,
  computeLensOverlay,
  deriveArchView,
  extractEgoSubgraph,
} from './architectureModel'
import { formatEdgeLabel, isHotObservedEdge, observedEdgeColor, observedEdgeWidth } from './architecture/constants'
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
  trafficSource: 'istio',
  trafficActive: true,
  stats: { businessNodes: 4, platformNodes: 1, externalNodes: 1, domainCount: 1, observedEdges: 1, configEdges: 1, inferredEdges: 2, collapsedCount: 0 },
  generatedAt: '2026-12-11T00:00:00Z',
}

describe('deriveArchView', () => {
  it('folds platform nodes by default and keeps business + external nodes', () => {
    const view = deriveArchView(sampleGraph, {
      focusedDomainId: null,
      enabledEdgeKinds: { observed: true, config: true, inferred: true },
    })

    expect(view.platformNodes.map((n) => n.name)).toEqual(['coredns'])
    expect(view.visibleNodes.map((n) => n.name)).toEqual(['shop.acme.io', 'web', 'api', 'postgres', 'Auth0'])
    expect(view.visibleEdges).toHaveLength(4)
  })

  it('pulls in connected External nodes when focusing a domain', () => {
    const view = deriveArchView(sampleGraph, {
      focusedDomainId: 'domain/ns/shop',
      enabledEdgeKinds: { observed: true, config: true, inferred: true },
    })

    expect(view.visibleNodes.some((n) => n.name === 'Auth0')).toBe(true)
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

  it('handles empty graphs cleanly and retains undirected cross-domain shortcuts when focusing a domain', () => {
    const emptyGraph = { ...sampleGraph, nodes: [], edges: [], domains: [] }
    const emptyView = deriveArchView(emptyGraph, {
      focusedDomainId: null,
      enabledEdgeKinds: { observed: true, config: true, inferred: true },
    })
    expect(emptyView.domains).toEqual([])
    expect(emptyView.visibleNodes).toEqual([])

    // Group focus retains cross-group data stores connected via an undirected server-contracted edge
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
    const focusedView = deriveArchView(crossDomainGraph, {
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
          recentChange: { timestamp: '2026-12-13T11:45:00Z', summary: 'Image updated' },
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
          recentChange: { timestamp: '2026-12-13T11:30:00Z', summary: 'Scaled to 3' },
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
      trafficStatus: 'active' as const,
      signalsIncluded: true,
      podsComplete: true,
      networkPoliciesComplete: true,
      cniPolicyCRDsDetected: true,
      changesAvailable: true,
      changesComplete: true,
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

    // Line filter awareness in Policy lens.
    const hiddenPolicy = computeLensOverlay('policy', nodes, edges, fullCov, { nowMs, hiddenEdgeKinds: { config: true } })!
    expect(hiddenPolicy.summaryParts[0]).toContain('hidden by line filter')

    // Live traffic overlays automatically on observed edges (golden-signal labels, volume width, hot error color).
    const obsEdge = edges.find((e) => e.id === 'e2')!
    const label = formatEdgeLabel(obsEdge)
    expect(label).toContain('20 rps')
    expect(label).toContain('10.0% err')
    expect(label).toContain('max p95 320ms')
    expect(isHotObservedEdge(obsEdge)).toBe(true)
    expect(observedEdgeColor(obsEdge)).toContain('color-error')
    expect(observedEdgeWidth(obsEdge, 20, 0)).toBeGreaterThan(3)
  })

  it('assigns revealed infrastructure into first-class namespace-grouped infra domains', () => {
    const graph: ArchGraph = {
      ...sampleGraph,
      nodes: [
        ...sampleGraph.nodes,
        { id: 'wl/monitoring/Deployment/vmagent', name: 'vmagent', namespace: 'monitoring', kind: 'Deployment', layer: 'platform', status: 'degraded', reason: 'Monitoring add-on' },
        { id: 'wl/monitoring/Deployment/vmalert', name: 'vmalert', namespace: 'monitoring', kind: 'Deployment', layer: 'platform', status: 'healthy', reason: 'Monitoring add-on' },
      ],
    }

    const revealedMonitoring = deriveArchView(graph, {
      focusedDomainId: null,
      enabledEdgeKinds: { observed: true, config: true, inferred: true },
      infraVisibility: { showAll: false, revealedGroups: ['monitoring'], revealedIds: [] },
    })
    expect(revealedMonitoring.platformNodes.map((n) => n.name).sort()).toEqual(['coredns', 'vmagent', 'vmalert'])
    expect(revealedMonitoring.visiblePlatformIds.has('wl/monitoring/Deployment/vmagent')).toBe(true)
    expect(revealedMonitoring.visiblePlatformIds.has('wl/monitoring/Deployment/vmalert')).toBe(true)
    expect(revealedMonitoring.visiblePlatformIds.has('wl/kube-system/Deployment/coredns')).toBe(false)

    // Revealed infrastructure is clustered into a first-class dom:infra:<ns> domain (never orphaned).
    const infraDom = revealedMonitoring.domains.find((d) => d.id === 'dom:infra:monitoring')
    expect(infraDom).toBeDefined()
    expect(infraDom?.source).toBe('infrastructure')
    expect(infraDom?.counts.platform).toBe(2)
    expect(infraDom?.status).toBe('degraded')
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
    const view = deriveArchView(infraOnlyGraph, {
      focusedDomainId: null,
      enabledEdgeKinds: { observed: true, config: true, inferred: true },
      infraVisibility: { showAll: false, revealedGroups: [], revealedIds: [] },
    })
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
    const foldedFocused = deriveArchView(graphWithVia, {
      focusedDomainId: 'domain/ns/shop',
      enabledEdgeKinds: { observed: true, config: true, inferred: true },
      infraVisibility: { showAll: false, revealedGroups: [], revealedIds: [] },
    })
    expect(foldedFocused.visibleEdges.map((e) => e.id)).toEqual(['web->api'])

    // 2. When envoy-proxy is revealed, focused shop pulls it in as a 1-hop connected infra neighbor
    //    AND replaces the redundant via shortcut with the actual 2-hop web->envoy->api path!
    const shownFocused = deriveArchView(graphWithVia, {
      focusedDomainId: 'domain/ns/shop',
      enabledEdgeKinds: { observed: true, config: true, inferred: true },
      infraVisibility: { showAll: true, revealedGroups: [], revealedIds: [] },
    })
    expect(shownFocused.visibleNodes.map((n) => n.name).sort()).toEqual(['api', 'envoy-proxy', 'web'])
    expect(shownFocused.visibleEdges.map((e) => e.id).sort()).toEqual(['envoy->api', 'web->envoy'])
  })

  it('reports hidden infra faults in Health lens and evaluates revealed platform workloads in Policy lens', () => {
    // Health & Changes lens surfaces hidden infrastructure faults honestly instead of claiming all healthy.
    const health = computeLensOverlay(
      'health',
      sampleGraph.nodes.filter((n) => n.layer !== 'platform'),
      sampleGraph.edges,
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

  it('preserves ungrouped sharedBackbones, auto-shows infra with Ingress, and tracks rendered vs revealed infra under focus', () => {
    // 1. Shared backbone stays ungrouped.
    const bbGraph: ArchGraph = {
      ...sampleGraph,
      nodes: [
        { id: 'bb-pg', name: 'shared-postgres', namespace: 'data', kind: 'StatefulSet', layer: 'data', sharedBackbone: true, status: 'healthy', reason: 'Shared DB' },
        { id: 'pay-svc', name: 'pay-api', namespace: 'payments', kind: 'Deployment', layer: 'service', domainId: 'dom:part-of:monitoring', status: 'healthy', reason: 'Service' },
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
    const bbView = deriveArchView(bbGraph, {
      focusedDomainId: null,
      enabledEdgeKinds: { observed: true, config: true, inferred: true },
    })
    expect(bbView.visibleNodes.find((n) => n.id === 'bb-pg')?.domainId).toBeUndefined()
    expect(bbView.domains.some((d) => d.nodeIds.includes('bb-pg'))).toBe(false)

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
    const monView = deriveArchView(monWithIngress, {
      focusedDomainId: null,
      enabledEdgeKinds: { observed: true, config: true, inferred: true },
    })
    expect(monView.autoShownInfra).toBe(true)
    expect(monView.visibleNodes.map((n) => n.id).sort()).toEqual(['ing-graf', 'wl-graf'])

    // 3. Focused domain distinguishes rendered visiblePlatformIds from globally revealedPlatformIds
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
    const focusedInfraView = deriveArchView(focusInfraGraph, {
      focusedDomainId: 'dom:shop',
      enabledEdgeKinds: { observed: true, config: true, inferred: true },
      infraVisibility: { showAll: true, revealedGroups: [], revealedIds: [] },
    })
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
    const shown = deriveArchView(graphWithStandalone, {
      focusedDomainId: null,
      enabledEdgeKinds: { observed: true, config: true, inferred: true },
      hideStandalone: false,
    })
    expect(shown.standaloneCount).toBe(1)
    expect(shown.hiddenStandaloneIds.size).toBe(0)
    expect(shown.visibleNodes.some((n) => n.id === 'wl/cron/CronJob/nightly-cleanup')).toBe(true)

    // With hideStandalone: true, standalone worker and its standalone-only domain are removed; connected nodes stay.
    const hidden = deriveArchView(graphWithStandalone, {
      focusedDomainId: null,
      enabledEdgeKinds: { observed: true, config: true, inferred: true },
      hideStandalone: true,
    })
    expect(hidden.standaloneCount).toBe(1)
    expect(Array.from(hidden.hiddenStandaloneIds)).toEqual(['wl/cron/CronJob/nightly-cleanup'])
    expect(hidden.visibleNodes.some((n) => n.id === 'wl/cron/CronJob/nightly-cleanup')).toBe(false)
    expect(hidden.visibleNodes.map((n) => n.name).sort()).toEqual(['Auth0', 'api', 'postgres', 'shop.acme.io', 'web'])
    expect(hidden.domains.some((d) => d.id === 'dom:cron')).toBe(false)

    // When a standalone platform component is revealed AND hideStandalone is on,
    // visiblePlatformIds excludes it truthfully so counts stay consistent.
    const hiddenWithInfra = deriveArchView(graphWithStandalone, {
      focusedDomainId: null,
      enabledEdgeKinds: { observed: true, config: true, inferred: true },
      infraVisibility: { showAll: false, revealedGroups: ['ops'], revealedIds: [] },
      hideStandalone: true,
    })
    expect(hiddenWithInfra.standaloneCount).toBe(2)
    expect(hiddenWithInfra.hiddenStandaloneIds.has('wl/ops/Deployment/solo-agent')).toBe(true)
    expect(hiddenWithInfra.visiblePlatformIds.has('wl/ops/Deployment/solo-agent')).toBe(false)
    expect(hiddenWithInfra.domains.some((d) => d.id === 'dom:infra:ops')).toBe(false)
  })

  it('retains directed data -> service edges in focused domain', () => {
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

    const focused = deriveArchView(brokerGraph, {
      focusedDomainId: 'domain/ns/shop',
      enabledEdgeKinds: { observed: true, config: true, inferred: true },
    })
    expect(focused.visibleNodes.some((n) => n.id === 'cr/messaging/Broker/events')).toBe(true)
    expect(focused.visibleEdges.some((e) => e.id === 'e-broker-api')).toBe(true)
  })

  it('surfaces hidden infra and standalone faults in Health & Changes summary', () => {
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
        hiddenStandaloneFaultCount: 3,
      },
    )
    expect(overlay).not.toBeNull()
    const summary = overlay!.summaryParts.join(' | ')
    expect(summary).toContain('+1 unhealthy/degraded in hidden Infrastructure')
    expect(summary).toContain('+3 in hidden standalone')
  })

  it('tracks true inbound backbone callers, marks fan-in edges quiet, and preserves Health/Traffic accuracy for shared hubs', () => {
    const sharedGraph: ArchGraph = {
      ...sampleGraph,
      trafficActive: true,
      trafficSource: 'hubble',
      nodes: [
        { id: 'entry-auth', name: 'auth.acme.dev', namespace: 'core', kind: 'Ingress', layer: 'entry', status: 'healthy', reason: 'Ingress' },
        { id: 'svc-a', name: 'orders', namespace: 'core', kind: 'Deployment', layer: 'service', status: 'healthy', reason: 'Service' },
        { id: 'svc-b', name: 'billing', namespace: 'core', kind: 'Deployment', layer: 'service', status: 'healthy', reason: 'Service' },
        { id: 'svc-c', name: 'checkout', namespace: 'core', kind: 'Deployment', layer: 'service', status: 'healthy', reason: 'Service' },
        {
          id: 'auth',
          name: 'auth-service',
          namespace: 'core',
          kind: 'Deployment',
          layer: 'service',
          sharedBackbone: true,
          callerCount: 9,
          badges: ['shared · 9 callers'],
          status: 'unhealthy',
          reason: 'Service',
          signals: { unhealthyPods: 2 },
        },
        { id: 'pg', name: 'postgres', namespace: 'data', kind: 'StatefulSet', layer: 'data', status: 'healthy', reason: 'DB' },
      ],
      edges: [
        { id: 'e-entry-auth', source: 'entry-auth', target: 'auth', kind: 'config', protocol: 'HTTP' },
        { id: 'e-a-auth', source: 'svc-a', target: 'auth', kind: 'observed', protocol: 'HTTP', observed: { requestRate: 12, errorRate: 2, health: 'error' } },
        { id: 'e-b-auth', source: 'svc-b', target: 'auth', kind: 'observed', protocol: 'HTTP', observed: { requestRate: 8, errorRate: 0, health: 'ok' } },
        { id: 'e-c-auth', source: 'svc-c', target: 'auth', kind: 'inferred', protocol: 'HTTP' },
        { id: 'e-auth-pg', source: 'auth', target: 'pg', kind: 'inferred', protocol: 'PostgreSQL' },
      ],
      domains: [],
    }

    const derived = deriveArchView(sharedGraph, {
      infraVisibility: EMPTY_INFRA_VISIBILITY,
      focusedDomainId: null,
      enabledEdgeKinds: { observed: true, config: true, inferred: true },
    })

    // Inbound business-workload callers exclude Ingress entry-auth and outbound dependency pg
    // (matching backend detectSharedBackbones: svc-a + svc-b + svc-c = 3),
    // and the rendered shared badge reflects the in-scope count (3) while preserving full-scope callerCount (9).
    const callers = derived.backboneCallers.get('auth')
    expect(callers?.size).toBe(3)
    expect(callers?.has('entry-auth')).toBe(false)
    expect(callers?.has('pg')).toBe(false)
    expect(derived.activeBackboneIds.has('auth')).toBe(true)
    const authNode = derived.visibleNodes.find((n) => n.id === 'auth')!
    expect(authNode.badges).toContain('shared · 3 callers')
    expect(authNode.callerCount).toBe(9)

    // Workload fan-in edges into auth are quiet; public entry route and outbound DB edge stay normal.
    expect(derived.quietEdgeIds.has('e-a-auth')).toBe(true)
    expect(derived.quietEdgeIds.has('e-b-auth')).toBe(true)
    expect(derived.quietEdgeIds.has('e-c-auth')).toBe(true)
    expect(derived.quietEdgeIds.has('e-entry-auth')).toBe(false)
    expect(derived.quietEdgeIds.has('e-auth-pg')).toBe(false)

    // Health & Changes traces impact upstream from unhealthy shared hub across observed & config edges.
    const health = computeLensOverlay('health', derived.visibleNodes, derived.visibleEdges, {
      servicesComplete: true,
      workloadsComplete: true,
      trafficStatus: 'active',
      signalsIncluded: true,
      podsComplete: true,
      changesAvailable: true,
    })!
    expect(health.nodes.get('auth')?.ring).toBe('error')
    expect(health.nodes.get('entry-auth')?.pill?.label).toBe('Impacted route')
    expect(health.nodes.get('svc-a')?.pill?.label).toBe('Upstream caller')
    expect(health.edges.get('e-a-auth')?.dimmed).toBeUndefined()
    expect(health.edges.get('e-a-auth')?.severity).toBe('error')

    // Hot observed error edge into shared hub surfaces golden-signal metrics automatically,
    // while healthy low-error traffic (e.g. 1 err/s at 1000 rps with health='ok') stays quiet.
    const hotEdge = derived.visibleEdges.find((e) => e.id === 'e-a-auth')!
    expect(isHotObservedEdge(hotEdge)).toBe(true)
    expect(formatEdgeLabel(hotEdge)).toContain('12 rps')
    expect(
      isHotObservedEdge({
        id: 'e-low-err',
        source: 'svc-a',
        target: 'auth',
        kind: 'observed',
        protocol: 'HTTP',
        observed: { requestRate: 1000, errorRate: 1, latencyP95Ms: 40, health: 'ok' },
      }),
    ).toBe(false)

    // Undirected edges (e.g. Beyla) targeting a shared hub count toward its fan-in (labeled
    // "peers" rather than "callers" when direction is unknown), while outbound undirected
    // edges from the shared hub to its own DB are never quieted.
    const undirectedQuiet = computeBackboneQuietState(
      sharedGraph.nodes,
      [
        { id: 'u1', source: 'svc-a', target: 'auth', kind: 'observed', directionUnknown: true },
        { id: 'u2', source: 'svc-b', target: 'auth', kind: 'observed', directionUnknown: true },
        { id: 'u3', source: 'svc-c', target: 'auth', kind: 'observed', directionUnknown: true },
        { id: 'u-out', source: 'auth', target: 'pg', kind: 'observed', directionUnknown: true },
      ],
    )
    expect(undirectedQuiet.activeBackboneIds.has('auth')).toBe(true)
    expect(undirectedQuiet.quietEdgeIds.has('u1')).toBe(true)
    expect(undirectedQuiet.quietEdgeIds.has('u-out')).toBe(false)
    expect(undirectedQuiet.nodes.find((n) => n.id === 'auth')?.badges).toContain('shared · 3 peers')

    // Recomputing quiet state after narrowing to a 1-hop ego subgraph around svc-a drops auth below
    // the >=3 fan-in threshold, un-quieting its single visible inbound edge and syncing the badge to 1 caller.
    const ego = extractEgoSubgraph(derived.visibleNodes, derived.visibleEdges, 'svc-a', 1)
    const egoQuiet = computeBackboneQuietState(ego.nodes, ego.edges)
    expect(egoQuiet.activeBackboneIds.has('auth')).toBe(false)
    expect(egoQuiet.quietEdgeIds.has('e-a-auth')).toBe(false)
    const egoAuth = egoQuiet.nodes.find((n) => n.id === 'auth')!
    expect(egoAuth.badges).toContain('shared · 1 caller')
  })
})
