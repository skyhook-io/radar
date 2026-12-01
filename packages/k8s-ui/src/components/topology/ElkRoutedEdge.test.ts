import { describe, it, expect, beforeAll } from 'vitest'
import { routeFits, routePoints, roundedPath } from './ElkRoutedEdge'
import { buildHierarchicalElkGraph, applyHierarchicalLayout, setLayoutEngine, leaveGroup, groupLanes, packLabels } from './layout'
import { NODE_DIMENSIONS, DEFAULT_NODE_DIMENSIONS } from './K8sResourceNode'
import type { TopologyNode, TopologyEdge, NodeKind } from '../../types'

type Point = { x: number; y: number }

function isOrthogonal(points: Point[]): boolean {
  return points.every((p, i) => i === 0 || p.x === points[i - 1].x || p.y === points[i - 1].y)
}

describe('routePoints', () => {
  it('draws a straight route between adjacent layers as a step between the handles', () => {
    const pts = routePoints({ points: [{ x: 100, y: 50 }, { x: 185, y: 50 }] }, 100, 42, 185, 42)
    expect(pts).toEqual([{ x: 100, y: 42 }, { x: 185, y: 42 }])
  })

  it('keeps the height of a straight route that crosses a layer, jogging beside each node', () => {
    // ELK ran this edge below a node in the middle layer; drawing it at the
    // handles' height would cross that node.
    const pts = routePoints({ points: [{ x: 302, y: 313 }, { x: 865, y: 313 }] }, 304, 286, 862, 295)
    expect(pts[0]).toEqual({ x: 304, y: 286 })
    expect(pts[pts.length - 1]).toEqual({ x: 862, y: 295 })
    const run = pts.find((p, i) => i > 0 && p.y === 313 && pts[i - 1].y === 313)
    expect(run).toBeDefined()
    expect(isOrthogonal(pts)).toBe(true)
  })

  it('reaches bends in the gap beside a node at the handle height', () => {
    const route = { points: [{ x: 100, y: 60 }, { x: 140, y: 60 }, { x: 140, y: 200 }, { x: 185, y: 200 }] }
    const pts = routePoints(route, 100, 42, 185, 210)
    expect(pts).toEqual([{ x: 100, y: 42 }, { x: 140, y: 42 }, { x: 140, y: 210 }, { x: 185, y: 210 }])
  })
})

describe('routeFits rejects routes that leave a node backwards', () => {
  it('falls back for a first bend behind the source', () => {
    expect(routeFits({ points: [{ x: 300, y: 50 }, { x: 200, y: 50 }, { x: 200, y: 200 }, { x: 500, y: 200 }] }, 300, 50, 500, 200)).toBe(false)
  })
})

describe('routeFits', () => {
  const route = { points: [{ x: 100, y: 60 }, { x: 185, y: 60 }] }
  it('accepts handles where the layout put the nodes', () => {
    expect(routeFits(route, 100, 42, 185, 42)).toBe(true)
  })
  it('rejects a node moved since the layout', () => {
    expect(routeFits(route, 160, 42, 185, 42)).toBe(false)
    expect(routeFits(route, 100, 300, 185, 42)).toBe(false)
  })
})

describe('roundedPath', () => {
  it('rounds each corner without overshooting short segments', () => {
    const d = roundedPath([{ x: 0, y: 0 }, { x: 4, y: 0 }, { x: 4, y: 20 }])
    expect(d).toBe('M 0 0 L 2 0 Q 4 0 4 2 L 4 20')
  })
})

function node(id: string, kind: NodeKind, ns: string): TopologyNode {
  return { id, kind, name: id.split('/')[2] ?? id, status: 'healthy', data: { namespace: ns } }
}

describe('ELK routes in a laid-out topology', () => {
  beforeAll(() => setLayoutEngine('main-thread'))

  it('routes edges around the nodes they do not connect, inside and between groups', async () => {
    const nodes: TopologyNode[] = [
      node('app/shop/checkout', 'InternalApp' as NodeKind, 'shop'),
      node('service/shop/checkout-svc', 'Service', 'shop'),
      node('deployment/shop/checkout', 'Deployment', 'shop'),
      node('service/data/redis', 'Service', 'data'),
    ]
    const edges: TopologyEdge[] = [
      { id: 'serves', source: 'app/shop/checkout', target: 'service/shop/checkout-svc', type: 'uses', label: 'serves' },
      { id: 'manages', source: 'app/shop/checkout', target: 'deployment/shop/checkout', type: 'manages' },
      { id: 'exposes', source: 'service/shop/checkout-svc', target: 'deployment/shop/checkout', type: 'exposes' },
      { id: 'calls', source: 'app/shop/checkout', target: 'service/data/redis', type: 'uses', label: 'calls' },
    ]
    const { elkGraph, groupMap } = buildHierarchicalElkGraph(nodes, edges, 'namespace', new Set())
    const { positions, edgeRoutes } = await applyHierarchicalLayout(
      elkGraph, nodes, edges, groupMap, 'namespace', new Set(),
      { onSetLevel: () => {}, onCardClick: () => {} },
    )
    expect([...edgeRoutes.keys()].sort()).toEqual(['calls', 'exposes', 'manages', 'serves'])
    expect(edgeRoutes.get('serves')?.label).toBeDefined()

    const box = (id: string) => {
      const p = positions.get(id)!
      const kind = nodes.find(n => n.id === id)!.kind
      const d = NODE_DIMENSIONS[kind] ?? DEFAULT_NODE_DIMENSIONS
      return { x: p.x, y: p.y, w: d.width, h: d.height }
    }
    for (const edge of edges) {
      const route = edgeRoutes.get(edge.id)!
      expect(isOrthogonal(route.points)).toBe(true)
      for (const other of nodes) {
        if (other.id === edge.source || other.id === edge.target) continue
        const b = box(other.id)
        for (let i = 1; i < route.points.length; i++) {
          const a = route.points[i - 1]
          const c = route.points[i]
          const crossesX = Math.max(a.x, c.x) > b.x && Math.min(a.x, c.x) < b.x + b.w
          const crossesY = Math.max(a.y, c.y) > b.y && Math.min(a.y, c.y) < b.y + b.h
          expect(crossesX && crossesY, `${edge.id} segment ${i} crosses ${other.id}`).toBe(false)
        }
      }
    }
  })

  it('routes an edge between two groups around a group laid out between them', async () => {
    const nodes: TopologyNode[] = [
      node('deployment/a/one', 'Deployment', 'a'),
      ...['x', 'y', 'z', 'w'].map(n => node(`deployment/b/${n}`, 'Deployment', 'b')),
      node('deployment/c/three', 'Deployment', 'c'),
    ]
    const edges: TopologyEdge[] = [
      { id: 'a-b', source: 'deployment/a/one', target: 'deployment/b/x', type: 'uses' },
      { id: 'b-c', source: 'deployment/b/w', target: 'deployment/c/three', type: 'uses' },
      { id: 'a-c', source: 'deployment/a/one', target: 'deployment/c/three', type: 'uses' },
    ]
    const { elkGraph, groupMap } = buildHierarchicalElkGraph(nodes, edges, 'namespace', new Set())
    const { nodes: rendered, edgeRoutes } = await applyHierarchicalLayout(
      elkGraph, nodes, edges, groupMap, 'namespace', new Set(),
      { onSetLevel: () => {}, onCardClick: () => {} },
    )
    const b = rendered.find(n => n.id === 'group-namespace-b')!
    const box = { x: b.position.x, y: b.position.y, w: Number(b.style?.width), h: Number(b.style?.height) }
    const route = edgeRoutes.get('a-c')
    expect(route).toBeDefined()
    expect(isOrthogonal(route!.points)).toBe(true)
    for (let i = 1; i < route!.points.length; i++) {
      const p = route!.points[i - 1]
      const q = route!.points[i]
      const crossesX = Math.max(p.x, q.x) > box.x && Math.min(p.x, q.x) < box.x + box.w
      const crossesY = Math.max(p.y, q.y) > box.y && Math.min(p.y, q.y) < box.y + box.h
      expect(crossesX && crossesY, `segment ${i} crosses group b`).toBe(false)
    }
  })

  it('lays out a kind without its own dimensions at the size it renders', () => {
    const nodes = [node('app/shop/checkout', 'InternalApp' as NodeKind, 'shop')]
    const { elkGraph } = buildHierarchicalElkGraph(nodes, [], 'namespace', new Set())
    const member = elkGraph.children[0].children?.[0]
    expect({ width: member?.width, height: member?.height }).toEqual(DEFAULT_NODE_DIMENSIONS)
  })

  it('leaves a group between packed cards rather than through the card packed below', () => {
    const source = { x: 0, y: 0, width: 200, height: 56 }
    const besideRow = { x: 300, y: 0, width: 200, height: 56 }
    const packedBelow = { x: 210, y: 80, width: 200, height: 56 }
    const boxes = [source, besideRow, packedBelow]
    const points = leaveGroup({ x: 200, y: 28 }, 520, 250, groupLanes(boxes, -12, 300, 12), 12)
    expect(isOrthogonal(points)).toBe(true)
    expect(points[points.length - 1]).toEqual({ x: 520, y: 250 })
    for (const b of [besideRow, packedBelow]) {
      for (let i = 1; i < points.length; i++) {
        const p = points[i - 1]
        const q = points[i]
        const crossesX = Math.max(p.x, q.x) > b.x && Math.min(p.x, q.x) < b.x + b.width
        const crossesY = Math.max(p.y, q.y) > b.y && Math.min(p.y, q.y) < b.y + b.height
        expect(crossesX && crossesY, `segment ${i} crosses the card at ${b.x},${b.y}`).toBe(false)
      }
    }
    // The lane between the two rows, not the bottom margin.
    expect(points.some(p => p.y === 68)).toBe(true)
  })

  it('gives edges with the same label on a shared corridor one spot, and other labels their own', async () => {
    const nodes: TopologyNode[] = [
      ...['x', 'y', 'z'].map(n => node(`deployment/a/${n}`, 'Deployment', 'a')),
      node('deployment/b/issuer', 'Deployment', 'b'),
      node('deployment/b/other', 'Deployment', 'b'),
    ]
    const edges: TopologyEdge[] = [
      ...['x', 'y', 'z'].map(n => ({ id: `${n}-issuer`, source: `deployment/a/${n}`, target: 'deployment/b/issuer', type: 'uses' as const, label: 'issuer' })),
      { id: 'x-other', source: 'deployment/a/x', target: 'deployment/b/other', type: 'uses', label: 'calls' },
    ]
    const { elkGraph, groupMap } = buildHierarchicalElkGraph(nodes, edges, 'namespace', new Set())
    const { edgeRoutes } = await applyHierarchicalLayout(
      elkGraph, nodes, edges, groupMap, 'namespace', new Set(),
      { onSetLevel: () => {}, onCardClick: () => {} },
    )
    const issuer = ['x', 'y', 'z'].map(n => edgeRoutes.get(`${n}-issuer`)!)
    const other = edgeRoutes.get('x-other')!
    // The three issuer labels go to one spot and read as one; the calls label has its own.
    expect(issuer[0].label).toBeDefined()
    expect(new Set(issuer.map(r => JSON.stringify(r.label))).size).toBe(1)
    expect(other.label).toBeDefined()
    expect(other.label).not.toEqual(issuer[0].label)
  })

  it('packs labels along a corridor with room for each label, longest segment first', () => {
    const path = [{ x: 0, y: 0 }, { x: 120, y: 0 }, { x: 120, y: 400 }]
    const widths = [60, 60, 60, 60]
    const spots = packLabels(path, widths)
    expect(spots).toHaveLength(4)
    // The 400px vertical segment takes them first: one label height plus a gap apart.
    expect(spots.every(p => p.x === 120)).toBe(true)
    const ys = spots.map(p => p.y).sort((a, b) => a - b)
    for (let i = 1; i < ys.length; i++) expect(ys[i] - ys[i - 1]).toBeGreaterThanOrEqual(24)
    // On a horizontal segment, centres are half of each label plus its gap apart.
    const flat = packLabels([{ x: 0, y: 0 }, { x: 300, y: 0 }], [80, 100])
    expect(Math.abs(flat[1].x - flat[0].x)).toBeCloseTo(98)
    // A label too long for any segment does not keep smaller ones off a segment they fit on.
    const mixed = packLabels([{ x: 0, y: 0 }, { x: 200, y: 0 }, { x: 200, y: 10 }, { x: 350, y: 10 }], [300, 60, 60])
    expect(mixed[1].y).toBe(mixed[2].y)
    expect(Math.abs(mixed[2].x - mixed[1].x)).toBeGreaterThanOrEqual(68)
    expect(mixed[0].y).not.toBe(mixed[1].y)
    // An oversized label never pushes a fitting one off its segment, and every centre stays on the path.
    const crowded = packLabels([{ x: 0, y: 0 }, { x: 200, y: 0 }], [60, 300])
    expect(crowded[0].x).toBeCloseTo(34)
    // The oversized label starts after the fitting one rather than reaching back over it more than it must.
    expect(crowded[1].x).toBeCloseTo(200)
    const wide = packLabels([{ x: 0, y: 0 }, { x: 200, y: 0 }], [60, 150])
    expect(wide[1].x - (150 + 8) / 2).toBeGreaterThanOrEqual(wide[0].x + (60 + 8) / 2 - 0.5)
    for (const p of [...crowded, ...packLabels([{ x: 0, y: 0 }, { x: 100, y: 0 }], [120, 120])]) {
      expect(p.x).toBeGreaterThanOrEqual(0)
      expect(p.x).toBeLessThanOrEqual(200)
    }
  })
})

