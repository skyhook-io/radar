import type { Node } from '@xyflow/react'
import { NODE_DIMENSIONS, DEFAULT_NODE_DIMENSIONS } from './K8sResourceNode'
import type { EdgeRoute } from './layout'
import type { NodeKind, TopologyEdge } from '../../types'

// What a relayout keeps from the picture before it: nodes stay where the user
// last saw them unless that would put a new node on top of one, and edges keep
// the routes that still start and end where their nodes are.

type NodeBox = { x: number; y: number; width: number; height: number }

function boxSize(n: Node): { width: number; height: number } {
  if (n.type === 'group') {
    const style = (n.style ?? {}) as { width?: unknown; height?: unknown }
    return { width: typeof style.width === 'number' ? style.width : 0, height: typeof style.height === 'number' ? style.height : 0 }
  }
  const kind = (n.data as { kind?: NodeKind }).kind
  return (kind && NODE_DIMENSIONS[kind]) || DEFAULT_NODE_DIMENSIONS
}

const intersects = (a: NodeBox, b: NodeBox) => a.x < b.x + b.width && b.x < a.x + a.width && a.y < b.y + b.height && b.y < a.y + a.height

// Whether any box of a overlaps any box of b, sweeping along x so a large
// graph isn't compared pair by pair.
function anyOverlap(a: NodeBox[], b: NodeBox[]): boolean {
  if (a.length === 0 || b.length === 0) return false
  const same = a === b
  const all = [...a.map(box => ({ box, side: 0 })), ...(same ? [] : b.map(box => ({ box, side: 1 })))].sort((p, q) => p.box.x - q.box.x)
  for (let i = 0; i < all.length; i++) {
    for (let j = i + 1; j < all.length && all[j].box.x < all[i].box.x + all[i].box.width; j++) {
      if ((same || all[i].side !== all[j].side) && intersects(all[i].box, all[j].box)) return true
    }
  }
  return false
}

/**
 * Whether keeping saved positions leaves boxes on top of each other: a node
 * without a saved position placed on one that kept its position, inside the
 * same group, or any two top-level boxes (groups, which can grow, and nodes
 * outside groups) overlapping.
 */
export function placementOverlaps(nodes: Node[], saved: Map<string, { x: number; y: number }>): boolean {
  const topLevel: NodeBox[] = []
  const byGroup = new Map<string, { fresh: NodeBox[]; held: NodeBox[] }>()
  for (const n of nodes) {
    if (n.type !== 'group' && n.type !== 'k8sResource') continue
    const box = { x: n.position.x, y: n.position.y, ...boxSize(n) }
    if (!n.parentId) {
      topLevel.push(box)
      continue
    }
    const members = byGroup.get(n.parentId) ?? { fresh: [], held: [] }
    ;(saved.has(n.id) ? members.held : members.fresh).push(box)
    byGroup.set(n.parentId, members)
  }
  if (anyOverlap(topLevel, topLevel)) return true
  for (const { fresh, held } of byGroup.values()) {
    if (anyOverlap(fresh, held)) return true
  }
  return false
}

/**
 * The route each edge is drawn along after a layout. A node kept at its saved
 * position instead of the one this layout gave it still sits where the
 * previous layout put it, so its edges keep the previous layout's routes; the
 * new routes would start or end somewhere else. A node inside a group moves
 * with the group.
 */
export function pickEdgeRoutes(
  edges: TopologyEdge[],
  laidOut: Node[],
  placed: Node[],
  fresh: Map<string, EdgeRoute>,
  previous: Map<string, EdgeRoute>,
): Map<string, EdgeRoute> {
  const kept = new Set<string>()
  for (let i = 0; i < placed.length; i++) {
    const a = placed[i].position
    const b = laidOut[i].position
    if (Math.abs(a.x - b.x) > 0.5 || Math.abs(a.y - b.y) > 0.5) kept.add(placed[i].id)
  }
  if (kept.size === 0) return fresh
  const parent = new Map(placed.map(n => [n.id, n.parentId]))
  const held = (id: string) => kept.has(id) || kept.has(parent.get(id) ?? '')
  const out = new Map<string, EdgeRoute>()
  for (const e of edges) {
    const route = held(e.source) || held(e.target) ? previous.get(e.id) : fresh.get(e.id)
    if (route) out.set(e.id, route)
  }
  return out
}
