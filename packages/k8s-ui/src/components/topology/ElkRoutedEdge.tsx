import { memo } from 'react'
import { BaseEdge, getSmoothStepPath, type EdgeProps } from '@xyflow/react'
import type { EdgeRoute } from './layout'

// How far an endpoint of ELK's route may sit from the handle React Flow draws
// it at. ELK attaches an edge anywhere along a node's side, so the vertical
// allowance is about half a node; a node moved since the layout (dragged, or
// kept at a saved position) misses it and falls back to a step path.
const X_TOLERANCE = 6
const Y_TOLERANCE = 60
const CORNER_RADIUS = 6
const JOG = 10
// Narrower than a node, so a bend this close to a node's side is in the gap
// beside it, not past the next layer.
const ADJACENT_GAP = 150

export interface ElkRoutedEdgeData extends Record<string, unknown> {
  route?: EdgeRoute
}

/** A route that still starts and ends at this edge's handles. */
export function routeFits(route: EdgeRoute, sourceX: number, sourceY: number, targetX: number, targetY: number): boolean {
  const first = route.points[0]
  const last = route.points[route.points.length - 1]
  if (!first || !last || route.points.length < 2) return false
  // A route leaving its node backwards or straight up or down can't be joined
  // to a side handle without crossing the card.
  const firstBend = route.points[1]
  const lastBend = route.points[route.points.length - 2]
  if (route.points.length === 2 ? last.x <= first.x : firstBend.x <= first.x || lastBend.x >= last.x) return false
  return Math.abs(first.x - sourceX) <= X_TOLERANCE && Math.abs(last.x - targetX) <= X_TOLERANCE &&
    Math.abs(first.y - sourceY) <= Y_TOLERANCE && Math.abs(last.y - targetY) <= Y_TOLERANCE
}

/**
 * ELK's route, joined to the handles. ELK attaches an edge anywhere along a
 * node's side, a little above or below the handle. A first or last bend that
 * lies in the gap next to the node is reached at the handle's height, since
 * that gap holds no node; a bend further away (a run that crosses a layer
 * through a slot ELK kept free) is joined by a short jog beside the node, so
 * the run itself stays where ELK put it. A straight route between adjacent
 * layers is a straight line or a single step between the handles.
 */
export function routePoints(route: EdgeRoute, sourceX: number, sourceY: number, targetX: number, targetY: number): Array<{ x: number; y: number }> {
  const pts = route.points
  if (pts.length === 2 && targetX >= sourceX && targetX - sourceX <= ADJACENT_GAP) {
    const x = (sourceX + targetX) / 2
    return simplify([{ x: sourceX, y: sourceY }, { x, y: sourceY }, { x, y: targetY }, { x: targetX, y: targetY }])
  }
  const first = pts[0]
  const last = pts[pts.length - 1]
  const firstBend = pts[1]
  const lastBend = pts[pts.length - 2]
  const head = firstBend.x >= sourceX && firstBend.x - sourceX <= ADJACENT_GAP
    ? [{ x: sourceX, y: sourceY }, { x: firstBend.x, y: sourceY }]
    : jog(sourceX, sourceY, first.y, Math.min(JOG, (firstBend.x - first.x) / 2))
  const tail = lastBend.x <= targetX && targetX - lastBend.x <= ADJACENT_GAP
    ? [{ x: lastBend.x, y: targetY }, { x: targetX, y: targetY }]
    : jog(targetX, targetY, last.y, -Math.min(JOG, (last.x - lastBend.x) / 2)).reverse()
  return simplify([...head, ...pts.slice(1, -1), ...tail])
}

// From a handle, a few pixels out and over to the height ELK attached the edge.
function jog(x: number, handleY: number, routeY: number, dx: number): Array<{ x: number; y: number }> {
  return [{ x, y: handleY }, { x: x + dx, y: handleY }, { x: x + dx, y: routeY }]
}

// Drops repeated points and points in the middle of a straight run.
function simplify(points: Array<{ x: number; y: number }>): Array<{ x: number; y: number }> {
  const out: Array<{ x: number; y: number }> = []
  for (const p of points) {
    const prev = out[out.length - 1]
    if (prev && Math.abs(prev.x - p.x) < 0.5 && Math.abs(prev.y - p.y) < 0.5) continue
    const before = out[out.length - 2]
    if (prev && before && ((Math.abs(before.x - prev.x) < 0.5 && Math.abs(prev.x - p.x) < 0.5) || (Math.abs(before.y - prev.y) < 0.5 && Math.abs(prev.y - p.y) < 0.5))) {
      out[out.length - 1] = p
      continue
    }
    out.push(p)
  }
  return out
}

/** An orthogonal SVG path through points with rounded corners. */
export function roundedPath(points: Array<{ x: number; y: number }>, radius = CORNER_RADIUS): string {
  if (points.length === 0) return ''
  let d = `M ${points[0].x} ${points[0].y}`
  for (let i = 1; i < points.length - 1; i++) {
    const prev = points[i - 1]
    const p = points[i]
    const next = points[i + 1]
    const r = Math.min(radius, Math.hypot(p.x - prev.x, p.y - prev.y) / 2, Math.hypot(next.x - p.x, next.y - p.y) / 2)
    const inX = p.x - Math.sign(p.x - prev.x) * r
    const inY = p.y - Math.sign(p.y - prev.y) * r
    const outX = p.x + Math.sign(next.x - p.x) * r
    const outY = p.y + Math.sign(next.y - p.y) * r
    d += ` L ${inX} ${inY} Q ${p.x} ${p.y} ${outX} ${outY}`
  }
  const end = points[points.length - 1]
  return `${d} L ${end.x} ${end.y}`
}

// The middle of the longest segment, where a label without an ELK position goes.
function labelPoint(points: Array<{ x: number; y: number }>): { x: number; y: number } {
  let best = { x: points[0].x, y: points[0].y }
  let bestLen = -1
  for (let i = 1; i < points.length; i++) {
    const len = Math.hypot(points[i].x - points[i - 1].x, points[i].y - points[i - 1].y)
    if (len > bestLen) {
      bestLen = len
      best = { x: (points[i].x + points[i - 1].x) / 2, y: (points[i].y + points[i - 1].y) / 2 }
    }
  }
  return best
}

// ELK puts a label beside its segment; the canvas draws labels on the line.
// The point on the drawn path nearest ELK's label, if one runs beside it.
function onPath(points: Array<{ x: number; y: number }>, p: { x: number; y: number }): { x: number; y: number } | undefined {
  const BESIDE = 16
  for (let i = 1; i < points.length; i++) {
    const a = points[i - 1]
    const b = points[i]
    if (a.y === b.y && Math.abs(p.y - a.y) <= BESIDE && p.x >= Math.min(a.x, b.x) && p.x <= Math.max(a.x, b.x)) return { x: p.x, y: a.y }
    if (a.x === b.x && Math.abs(p.x - a.x) <= BESIDE && p.y >= Math.min(a.y, b.y) && p.y <= Math.max(a.y, b.y)) return { x: a.x, y: p.y }
  }
  return undefined
}

/**
 * Draws an edge along the route ELK laid out for it, so it passes between
 * nodes instead of through them. Without a usable route it draws the step path
 * the canvas uses for every other edge.
 */
export const ElkRoutedEdge = memo(function ElkRoutedEdge(props: EdgeProps) {
  const { sourceX, sourceY, targetX, targetY, sourcePosition, targetPosition, data, markerEnd, style, label, labelStyle, labelShowBg, labelBgStyle, labelBgPadding, labelBgBorderRadius, interactionWidth } = props
  const route = (data as ElkRoutedEdgeData | undefined)?.route
  let path: string
  let labelX: number
  let labelY: number
  if (route && routeFits(route, sourceX, sourceY, targetX, targetY)) {
    const points = routePoints(route, sourceX, sourceY, targetX, targetY)
    path = roundedPath(points)
    // ELK's label position, unless the line was moved off it next to a node.
    const at = (route.label && onPath(points, route.label)) ?? labelPoint(points)
    labelX = at.x
    labelY = at.y
  } else {
    ;[path, labelX, labelY] = getSmoothStepPath({ sourceX, sourceY, targetX, targetY, sourcePosition, targetPosition })
  }
  return (
    <BaseEdge
      path={path}
      markerEnd={markerEnd}
      style={style}
      label={label}
      labelX={labelX}
      labelY={labelY}
      labelStyle={labelStyle}
      labelShowBg={labelShowBg}
      labelBgStyle={labelBgStyle}
      labelBgPadding={labelBgPadding}
      labelBgBorderRadius={labelBgBorderRadius}
      interactionWidth={interactionWidth}
    />
  )
})
