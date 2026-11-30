import { describe, it, expect, beforeAll } from 'vitest'
import { routeFits, routePoints, roundedPath } from './ElkRoutedEdge'
import { buildHierarchicalElkGraph, applyHierarchicalLayout, setLayoutEngine } from './layout'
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

  it('lays out a kind without its own dimensions at the size it renders', () => {
    const nodes = [node('app/shop/checkout', 'InternalApp' as NodeKind, 'shop')]
    const { elkGraph } = buildHierarchicalElkGraph(nodes, [], 'namespace', new Set())
    const member = elkGraph.children[0].children?.[0]
    expect({ width: member?.width, height: member?.height }).toEqual(DEFAULT_NODE_DIMENSIONS)
  })
})
