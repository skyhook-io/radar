import { describe, expect, it } from 'vitest'
import type { Edge } from '@xyflow/react'
import type { ArchDomain, ArchEdge } from '../architectureTypes'
import type { ArchLensOverlay } from '../architectureModel'
import {
  computeDomainLensRollup,
  computeExpandedDomains,
  projectSemanticEdges,
  type DomainBoxGeometry,
} from './semanticZoom'

describe('semanticZoom', () => {
  const smallBox: DomainBoxGeometry = {
    domainId: 'dom:small',
    x: 0,
    y: 0,
    width: 350,
    height: 165,
    nodeCount: 2,
  }
  const largeBox: DomainBoxGeometry = {
    domainId: 'dom:staging',
    x: 500,
    y: 0,
    width: 960,
    height: 540,
    nodeCount: 12,
  }

  it('keeps domains collapsed at macro zoom and blooms large districts earlier than tiny ones', () => {
    // At zoom=0.22, largeBox screenW=211 (<260) -> both collapsed
    const macro = computeExpandedDomains(
      [smallBox, largeBox],
      { x: 0, y: 0, zoom: 0.22, width: 1200, height: 800 },
      new Set(),
      { autoZoomEnabled: true },
    )
    expect(macro.expandedIds.size).toBe(0)

    // At zoom=0.35, largeBox screenW=336 (>=260) & screenH=189 (>=155) blooms first,
    // while smallBox screenW=122 stays collapsed until zoom >= 0.44.
    const mid = computeExpandedDomains(
      [smallBox, largeBox],
      { x: 0, y: 0, zoom: 0.35, width: 1200, height: 800 },
      macro.expandedIds,
      { autoZoomEnabled: true },
    )
    expect(mid.expandedIds.has('dom:staging')).toBe(true)
    expect(mid.expandedIds.has('dom:small')).toBe(false)

    // At zoom=0.46, both in-viewport domains are expanded.
    const close = computeExpandedDomains(
      [smallBox, largeBox],
      { x: 0, y: 0, zoom: 0.46, width: 1200, height: 800 },
      mid.expandedIds,
      { autoZoomEnabled: true },
    )
    expect(close.expandedIds.has('dom:staging')).toBe(true)
    expect(close.expandedIds.has('dom:small')).toBe(true)
  })

  it('applies hysteresis so zooming slightly down does not flicker', () => {
    // Already expanded smallBox stays expanded at zoom=0.38 (between 0.34 collapse and 0.44 expand).
    const stay = computeExpandedDomains(
      [smallBox],
      { x: 0, y: 0, zoom: 0.38, width: 1200, height: 800 },
      new Set(['dom:small']),
      { autoZoomEnabled: true },
    )
    expect(stay.expandedIds.has('dom:small')).toBe(true)

    // A previously collapsed smallBox stays collapsed at the exact same zoom=0.38.
    const stayCollapsed = computeExpandedDomains(
      [smallBox],
      { x: 0, y: 0, zoom: 0.38, width: 1200, height: 800 },
      new Set(),
      { autoZoomEnabled: true },
    )
    expect(stayCollapsed.expandedIds.has('dom:small')).toBe(false)

    // Below 0.34, smallBox collapses cleanly.
    const collapsed = computeExpandedDomains(
      [smallBox],
      { x: 0, y: 0, zoom: 0.3, width: 1200, height: 800 },
      new Set(['dom:small']),
      { autoZoomEnabled: true },
    )
    expect(collapsed.expandedIds.has('dom:small')).toBe(false)
  })

  it('enforces viewport culling and mounted-node budget closest to viewport center', () => {
    const boxes: DomainBoxGeometry[] = [
      { domainId: 'dom:center', x: 400, y: 300, width: 400, height: 200, nodeCount: 10 },
      { domainId: 'dom:near', x: 900, y: 300, width: 400, height: 200, nodeCount: 10 },
      { domainId: 'dom:far-offscreen', x: 5000, y: 5000, width: 400, height: 200, nodeCount: 5 },
    ]
    const res = computeExpandedDomains(
      boxes,
      { x: 0, y: 0, zoom: 0.8, width: 1200, height: 800 },
      new Set(),
      { autoZoomEnabled: true, maxMountedNodes: 15 },
    )
    expect(res.expandedIds.has('dom:center')).toBe(true)
    expect(res.budgetCappedIds.has('dom:near')).toBe(true)
    expect(res.expandedIds.has('dom:far-offscreen')).toBe(false)
  })

  it('projects internal, hybrid, and domain-to-domain aggregated edges cleanly', () => {
    const visibleEdges: ArchEdge[] = [
      { id: 'e-internal', source: 'a1', target: 'a2', kind: 'config', protocol: 'HTTP' },
      { id: 'e-cross-1', source: 'a1', target: 'b1', kind: 'inferred', protocol: 'Redis' },
      { id: 'e-cross-2', source: 'a2', target: 'b1', kind: 'observed', protocol: 'Redis' },
      { id: 'e-ext', source: 'a1', target: 'ext-s3', kind: 'inferred', protocol: 'HTTPS' },
    ]
    const baseRf: Edge[] = visibleEdges.map((e) => ({
      id: e.id,
      source: e.source,
      target: e.target,
    }))
    const nodeToDom = new Map([
      ['a1', 'dom:a'],
      ['a2', 'dom:a'],
      ['b1', 'dom:b'],
    ])

    // 1. Both domains collapsed -> internal hidden, 2 cross edges aggregated into 1 box:a->box:b edge,
    // and box:a->ext-s3 aggregated.
    const bothCollapsed = projectSemanticEdges(baseRf, visibleEdges, nodeToDom, new Set(), true)
    expect(bothCollapsed.map((e) => `${e.source}->${e.target}`).sort()).toEqual([
      'box:dom:a->box:dom:b',
      'box:dom:a->ext-s3',
    ])
    const crossAgg = bothCollapsed.find((e) => e.target === 'box:dom:b')
    expect(crossAgg?.label).toBe('2 links · Redis')

    // 2. dom:a expanded, dom:b collapsed -> internal edge restored, a1->ext-s3 restored,
    // and a1->box:dom:b + a2->box:dom:b connect expanded children to collapsed dom:b!
    const aExpanded = projectSemanticEdges(baseRf, visibleEdges, nodeToDom, new Set(['dom:a']), true)
    expect(aExpanded.map((e) => `${e.source}->${e.target}`).sort()).toEqual([
      'a1->a2',
      'a1->box:dom:b',
      'a1->ext-s3',
      'a2->box:dom:b',
    ])

    // 3. Both expanded -> exact original edges restored!
    const bothExpanded = projectSemanticEdges(
      baseRf,
      visibleEdges,
      nodeToDom,
      new Set(['dom:a', 'dom:b']),
      true,
    )
    expect(bothExpanded).toHaveLength(4)
  })

  it('rolls up worst lens severity onto collapsed district cards', () => {
    const domain: ArchDomain = {
      id: 'dom:staging',
      name: 'staging',
      source: 'namespace',
      reason: 'Namespace staging',
      status: 'degraded',
      nodeIds: ['n1', 'n2'],
      counts: { entry: 0, service: 2, worker: 0, data: 0, external: 0, platform: 0 },
    }
    const overlay: ArchLensOverlay = {
      lens: 'health',
      nodes: new Map([
        ['n1', { ring: 'error', pill: { label: 'CrashLoop', tone: 'error', tip: 'crashing' } }],
        ['n2', { dimmed: true }],
      ]),
      edges: new Map(),
      summaryParts: ['1 issue'],
    }
    const rollup = computeDomainLensRollup(domain, overlay)
    expect(rollup?.ring).toBe('error')
    expect(rollup?.pill?.label).toBe('CrashLoop')
    expect(rollup?.dimmed).toBe(false)
  })

  it('does not dim collapsed domains when active Traffic lens members are omitted from overlay.nodes', () => {
    const domain: ArchDomain = {
      id: 'dom:shop',
      name: 'shop',
      source: 'namespace',
      reason: 'Namespace shop',
      status: 'healthy',
      nodeIds: ['active-svc', 'idle-svc'],
      counts: { entry: 0, service: 2, worker: 0, data: 0, external: 0, platform: 0 },
    }
    const overlay: ArchLensOverlay = {
      lens: 'health',
      nodes: new Map([['idle-svc', { dimmed: true }]]),
      edges: new Map(),
      summaryParts: ['1 active'],
    }
    const rollup = computeDomainLensRollup(domain, overlay)
    expect(rollup?.dimmed).toBe(false)

    // When ALL nodes in the domain are explicitly dimmed, the collapsed domain IS dimmed.
    const allDimmedOverlay: ArchLensOverlay = {
      lens: 'health',
      nodes: new Map([
        ['active-svc', { dimmed: true }],
        ['idle-svc', { dimmed: true }],
      ]),
      edges: new Map(),
      summaryParts: ['0 active'],
    }
    expect(computeDomainLensRollup(domain, allDimmedOverlay)?.dimmed).toBe(true)
  })

  it('marks aggregated edges as quiet only when every constituent edge is quiet, and propagates hotObserved', () => {
    const edges: ArchEdge[] = [
      { id: 'e-q1', source: 'a1', target: 'b1', kind: 'inferred', protocol: 'HTTP' },
      { id: 'e-q2', source: 'a2', target: 'b1', kind: 'observed', protocol: 'HTTP', observed: { requestRate: 10, errorRate: 2, health: 'error' } },
      { id: 'e-normal', source: 'a1', target: 'c1', kind: 'inferred', protocol: 'Redis' },
      { id: 'e-q3', source: 'a2', target: 'c1', kind: 'inferred', protocol: 'HTTP' },
    ]
    const baseRf: Edge[] = edges.map((e) => ({ id: e.id, source: e.source, target: e.target }))
    const nodeToDom = new Map([
      ['a1', 'dom:a'],
      ['a2', 'dom:a'],
      ['b1', 'dom:b'],
      ['c1', 'dom:c'],
    ])
    const quiet = new Set(['e-q1', 'e-q2', 'e-q3'])
    const projected = projectSemanticEdges(baseRf, edges, nodeToDom, new Set(), true, quiet)
    const ab = projected.find((e) => e.id === 'agg:box:dom:a=>box:dom:b')
    const ac = projected.find((e) => e.id === 'agg:box:dom:a=>box:dom:c')
    expect((ab?.data as { quiet?: boolean })?.quiet).toBe(true)
    expect((ab?.data as { hotObserved?: boolean })?.hotObserved).toBe(true)
    expect((ab?.data as { constituentEdgeIds?: string[] })?.constituentEdgeIds).toEqual(['e-q1', 'e-q2'])
    expect((ac?.data as { quiet?: boolean })?.quiet).toBe(false)
    expect((ac?.data as { hotObserved?: boolean })?.hotObserved).toBe(false)
  })

  it('preserves amber warning stroke on collapsed aggregated edges when a constituent observed edge has high p95 latency', () => {
    const edges: ArchEdge[] = [
      {
        id: 'e-slow',
        source: 'a1',
        target: 'b1',
        kind: 'observed',
        protocol: 'HTTP',
        observed: { requestRate: 14, errorRate: 0, latencyP95Ms: 320, health: 'ok' },
      },
    ]
    const baseRf: Edge[] = [{ id: 'e-slow', source: 'a1', target: 'b1' }]
    const nodeToDom = new Map([
      ['a1', 'dom:a'],
      ['b1', 'dom:b'],
    ])
    const projected = projectSemanticEdges(baseRf, edges, nodeToDom, new Set(), true)
    const ab = projected.find((e) => e.id === 'agg:box:dom:a=>box:dom:b')
    expect(ab?.style?.stroke).toBe('var(--color-warning, #F59E0B)')
    expect((ab?.data as { hotObserved?: boolean })?.hotObserved).toBe(true)
  })
})
