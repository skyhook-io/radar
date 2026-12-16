import { describe, it, expect } from 'vitest'
import type { Node } from '@xyflow/react'
import { placementOverlaps, pickEdgeRoutes } from './layout-continuity'
import type { TopologyEdge } from '../../types'

function resource(id: string, x: number, y: number, parentId?: string): Node {
  return { id, type: 'k8sResource', position: { x, y }, data: { kind: 'Pod' }, ...(parentId ? { parentId } : {}) }
}

function group(id: string, x: number, y: number): Node {
  return { id, type: 'group', position: { x, y }, data: {} }
}

function sized(n: Node, width: number, height: number): Node {
  return { ...n, style: { width, height } }
}

describe('placementOverlaps', () => {
  it('flags a new node placed on a node that kept its position', () => {
    const nodes = [group('g', 100, 100), resource('old', 30, 40, 'g'), resource('new', 50, 60, 'g')]
    expect(placementOverlaps(nodes, new Map([['old', { x: 30, y: 40 }]]))).toBe(true)
  })

  it('accepts a new node placed clear of the kept ones', () => {
    const nodes = [group('g', 100, 100), resource('old', 30, 40, 'g'), resource('new', 30, 400, 'g')]
    expect(placementOverlaps(nodes, new Map([['old', { x: 30, y: 40 }]]))).toBe(false)
  })

  it('compares a node only with nodes of its own group', () => {
    const nodes = [sized(group('a', 0, 0), 400, 300), sized(group('b', 2000, 0), 400, 300), resource('old', 30, 40, 'a'), resource('new', 30, 40, 'b')]
    expect(placementOverlaps(nodes, new Map([['old', { x: 30, y: 40 }]]))).toBe(false)
  })

  it('flags a group that grew into its neighbour', () => {
    const nodes = [sized(group('a', 0, 0), 400, 500), sized(group('b', 0, 400), 400, 300)]
    expect(placementOverlaps(nodes, new Map([['a', { x: 0, y: 0 }], ['b', { x: 0, y: 400 }]]))).toBe(true)
  })

  it('accepts groups and ungrouped nodes that sit apart', () => {
    const nodes = [sized(group('a', 0, 0), 400, 300), sized(group('b', 0, 400), 400, 300), resource('loose', 600, 0)]
    expect(placementOverlaps(nodes, new Map())).toBe(false)
  })
})

describe('pickEdgeRoutes', () => {
  const edges: TopologyEdge[] = [
    { id: 'a-b', source: 'a', target: 'b', type: 'manages' },
    { id: 'b-c', source: 'b', target: 'c', type: 'manages' },
  ]
  const fresh = new Map([['a-b', { points: [{ x: 1, y: 1 }, { x: 2, y: 1 }] }], ['b-c', { points: [{ x: 3, y: 3 }, { x: 4, y: 3 }] }]])
  const previous = new Map([['a-b', { points: [{ x: 9, y: 9 }, { x: 10, y: 9 }] }]])

  it('uses this layout\'s routes when every node is where it put them', () => {
    const laidOut = [resource('a', 0, 0), resource('b', 300, 0), resource('c', 600, 0)]
    expect(pickEdgeRoutes(edges, laidOut, laidOut.map(n => ({ ...n, position: { ...n.position } })), fresh, previous)).toBe(fresh)
  })

  it('keeps the previous route for an edge whose node kept an older position', () => {
    const laidOut = [resource('a', 0, 0), resource('b', 300, 0), resource('c', 600, 0)]
    const placed = [resource('a', 0, 50), resource('b', 300, 0), resource('c', 600, 0)]
    const routes = pickEdgeRoutes(edges, laidOut, placed, fresh, previous)
    expect(routes.get('a-b')).toBe(previous.get('a-b'))
    expect(routes.get('b-c')).toBe(fresh.get('b-c'))
  })
})
