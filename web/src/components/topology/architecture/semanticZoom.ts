import type { Edge } from '@xyflow/react'
import { MarkerType } from '@xyflow/react'
import type { ArchLensNodeDecoration, ArchLensOverlay } from '../architectureModel'
import type { ArchDomain, ArchEdge } from '../architectureTypes'
import { formatEdgeLabel, isHotObservedEdge } from './constants'

export interface DomainBoxGeometry {
  domainId: string
  x: number
  y: number
  width: number
  height: number
  nodeCount: number
}

interface ViewportRect {
  x: number
  y: number
  zoom: number
  width: number
  height: number
}

// Hysteresis thresholds so zooming across the boundary never flickers:
// - Expand when zoom >= EXPAND_ZOOM OR (zoom >= LARGE_EXPAND_ZOOM && screen box >= 260x155px)
// - Collapse only when zoom < COLLAPSE_ZOOM AND screen box < 190x115px (or out of padded viewport)
const SEMANTIC_EXPAND_ZOOM = 0.44
const SEMANTIC_LARGE_EXPAND_ZOOM = 0.32
const SEMANTIC_COLLAPSE_ZOOM = 0.34
const SEMANTIC_LARGE_COLLAPSE_ZOOM = 0.25
const SEMANTIC_EXPAND_MIN_SCREEN_W = 260
const SEMANTIC_EXPAND_MIN_SCREEN_H = 155
const SEMANTIC_COLLAPSE_MIN_SCREEN_W = 190
const SEMANTIC_COLLAPSE_MIN_SCREEN_H = 115
const SEMANTIC_VIEWPORT_PAD_PX = 240
const SEMANTIC_MAX_MOUNTED_NODES = 180
export const MAX_SEMANTIC_MAP_NODES = 600
export const MAX_SEMANTIC_MAP_DOMAINS = 120

interface SemanticExpansionResult {
  expandedIds: Set<string>
  budgetCappedIds: Set<string>
}

/**
 * Computes which domain boxes should be expanded in-place for the current viewport,
 * applying zoom hysteresis, viewport culling, and a mounted-child node budget so
 * panning & zooming over large clusters stays 60fps without layout jumps.
 */
export function computeExpandedDomains(
  boxes: DomainBoxGeometry[],
  viewport: ViewportRect,
  prevExpanded: Set<string>,
  options: {
    autoZoomEnabled: boolean
    maxMountedNodes?: number
  },
): SemanticExpansionResult {
  if (!options.autoZoomEnabled) {
    return {
      expandedIds: new Set(boxes.map((b) => b.domainId)),
      budgetCappedIds: new Set(),
    }
  }

  const maxNodes = options.maxMountedNodes ?? SEMANTIC_MAX_MOUNTED_NODES
  const zoom = Math.max(viewport.zoom, 0.05)
  const hasViewportSize = viewport.width > 0 && viewport.height > 0

  // Visible flow-space rectangle with generous screen-space padding so domains
  // pre-expand smoothly just before panning into view.
  const padFlow = SEMANTIC_VIEWPORT_PAD_PX / zoom
  const viewLeft = -viewport.x / zoom - padFlow
  const viewTop = -viewport.y / zoom - padFlow
  const viewRight = (viewport.width - viewport.x) / zoom + padFlow
  const viewBottom = (viewport.height - viewport.y) / zoom + padFlow
  const viewCenterX = hasViewportSize ? (viewport.width / 2 - viewport.x) / zoom : 0
  const viewCenterY = hasViewportSize ? (viewport.height / 2 - viewport.y) / zoom : 0

  const candidates: Array<{ box: DomainBoxGeometry; distSq: number }> = []

  for (const box of boxes) {
    if (hasViewportSize) {
      const intersects =
        box.x + box.width >= viewLeft &&
        box.x <= viewRight &&
        box.y + box.height >= viewTop &&
        box.y <= viewBottom
      if (!intersects) continue
    }

    const screenW = box.width * zoom
    const screenH = box.height * zoom
    const wasExpanded = prevExpanded.has(box.domainId)

    const shouldExpand = wasExpanded
      ? zoom >= SEMANTIC_COLLAPSE_ZOOM ||
        (zoom >= SEMANTIC_LARGE_COLLAPSE_ZOOM &&
          screenW >= SEMANTIC_COLLAPSE_MIN_SCREEN_W &&
          screenH >= SEMANTIC_COLLAPSE_MIN_SCREEN_H) ||
        (screenW >= 280 && screenH >= 160)
      : zoom >= SEMANTIC_EXPAND_ZOOM ||
        (zoom >= SEMANTIC_LARGE_EXPAND_ZOOM &&
          screenW >= SEMANTIC_EXPAND_MIN_SCREEN_W &&
          screenH >= SEMANTIC_EXPAND_MIN_SCREEN_H) ||
        (screenW >= 360 && screenH >= 200)

    if (shouldExpand) {
      const cx = box.x + box.width / 2
      const cy = box.y + box.height / 2
      const dx = cx - viewCenterX
      const dy = cy - viewCenterY
      candidates.push({ box, distSq: dx * dx + dy * dy })
    }
  }

  // Prioritize domains closest to viewport center when enforcing the mounted-node cap.
  candidates.sort((a, b) => a.distSq - b.distSq || a.box.domainId.localeCompare(b.box.domainId))

  const expandedIds = new Set<string>()
  const budgetCappedIds = new Set<string>()
  let mountedNodes = 0

  for (const { box } of candidates) {
    // Always allow at least the closest focused domain to expand even if it alone is large.
    if (expandedIds.size > 0 && mountedNodes + box.nodeCount > maxNodes) {
      budgetCappedIds.add(box.domainId)
      continue
    }
    expandedIds.add(box.domainId)
    mountedNodes += box.nodeCount
  }

  return { expandedIds, budgetCappedIds }
}

export interface DomainLensRollup {
  ring?: ArchLensNodeDecoration['ring']
  pill?: ArchLensNodeDecoration['pill']
  dimmed: boolean
}

const RING_PRIORITY: Record<NonNullable<ArchLensNodeDecoration['ring']>, number> = {
  error: 5,
  warning: 4,
  info: 3,
  accent: 2,
  success: 1,
}

/**
 * Rolls up child node lens decorations onto a collapsed district card so
 * unhealthy / recently-changed / unprotected districts stand out at cluster zoom.
 */
export function computeDomainLensRollup(
  domain: ArchDomain,
  lensOverlay?: ArchLensOverlay | null,
): DomainLensRollup | undefined {
  if (!lensOverlay || domain.nodeIds.length === 0) return undefined

  let worstRing: ArchLensNodeDecoration['ring'] | undefined
  let worstPriority = 0
  let errorCount = 0
  let warningCount = 0
  let infoCount = 0
  let accentCount = 0
  let anyActive = false
  let sampleLabel = ''

  for (const nid of domain.nodeIds) {
    const deco = lensOverlay.nodes.get(nid)
    // When an overlay only marks dimmed entries for inactive nodes, an absent entry means active.
    if (!deco) {
      anyActive = true
      continue
    }
    if (!deco.dimmed) anyActive = true
    if (deco.ring) {
      const p = RING_PRIORITY[deco.ring]
      if (p > worstPriority) {
        worstPriority = p
        worstRing = deco.ring
        if (deco.pill?.label) sampleLabel = deco.pill.label
      }
      if (deco.ring === 'error') errorCount++
      else if (deco.ring === 'warning') warningCount++
      else if (deco.ring === 'info') infoCount++
      else if (deco.ring === 'accent') accentCount++
    }
  }

  if (!worstRing) {
    return { dimmed: !anyActive }
  }

  let pill: ArchLensNodeDecoration['pill'] | undefined
  if (errorCount > 0) {
    pill = {
      label: errorCount === 1 && sampleLabel ? sampleLabel : `${errorCount} issues`,
      tone: 'error',
      tip: `${errorCount} ${errorCount === 1 ? 'component' : 'components'} with critical signals in this group`,
    }
  } else if (warningCount > 0) {
    pill = {
      label: warningCount === 1 && sampleLabel ? sampleLabel : `${warningCount} warnings`,
      tone: 'warning',
      tip: `${warningCount} ${warningCount === 1 ? 'component' : 'components'} with warnings in this group`,
    }
  } else if (infoCount > 0) {
    pill = {
      label: infoCount === 1 && sampleLabel ? sampleLabel : `${infoCount} changed`,
      tone: 'info',
      tip: `${infoCount} ${infoCount === 1 ? 'component' : 'components'} with recent changes in this group`,
    }
  } else if (accentCount > 0) {
    pill = {
      label: accentCount === 1 && sampleLabel ? sampleLabel : `${accentCount} active`,
      tone: 'info',
      tip: `${accentCount} ${accentCount === 1 ? 'component' : 'components'} highlighted by the active lens`,
    }
  }

  return {
    ring: worstRing,
    pill,
    dimmed: !anyActive,
  }
}

/**
 * Projects component edges onto the current semantic-zoom view:
 * - Internal edges of collapsed domains are hidden.
 * - Internal edges of expanded domains & edges between two expanded/external nodes pass through verbatim.
 * - Any edge touching a collapsed domain is rerouted to its `box:<domainId>` node and aggregated
 *   by (effSource, effTarget) so macro zoom renders clean, zero-spaghetti district connections.
 */
export function projectSemanticEdges(
  baseRfEdges: Edge[],
  visibleEdges: ArchEdge[],
  nodeToDomainId: Map<string, string>,
  expandedDomainIds: Set<string>,
  useSemanticZoom: boolean,
  quietEdgeIds?: Set<string>,
): Edge[] {
  if (!useSemanticZoom) return baseRfEdges

  const baseById = new Map(baseRfEdges.map((e) => [e.id, e]))
  const passThrough: Edge[] = []

  interface AggBucket {
    source: string
    target: string
    count: number
    observedCount: number
    configCount: number
    protocols: Set<string>
    health: 'error' | 'warning' | 'ok' | undefined
    allDirectionUnknown: boolean
    allQuiet: boolean
    anyHotObserved: boolean
    requestRateSum: number
    edges: ArchEdge[]
  }
  const aggBuckets = new Map<string, AggBucket>()

  for (const ae of visibleEdges) {
    const srcDom = nodeToDomainId.get(ae.source)
    const dstDom = nodeToDomainId.get(ae.target)
    const srcCollapsed = Boolean(srcDom && !expandedDomainIds.has(srcDom))
    const dstCollapsed = Boolean(dstDom && !expandedDomainIds.has(dstDom))

    // Hide internal edges inside a collapsed domain.
    if (srcDom && srcDom === dstDom && srcCollapsed) {
      continue
    }

    // Both endpoints are visible individually -> keep original React Flow edge verbatim.
    if (!srcCollapsed && !dstCollapsed) {
      const orig = baseById.get(ae.id)
      if (orig) passThrough.push(orig)
      continue
    }

    const effSource = srcCollapsed ? `box:${srcDom}` : ae.source
    const effTarget = dstCollapsed ? `box:${dstDom}` : ae.target
    if (effSource === effTarget) continue

    const key = `${effSource}=>${effTarget}`
    let bucket = aggBuckets.get(key)
    if (!bucket) {
      bucket = {
        source: effSource,
        target: effTarget,
        count: 0,
        observedCount: 0,
        configCount: 0,
        protocols: new Set<string>(),
        health: undefined,
        allDirectionUnknown: true,
        allQuiet: Boolean(quietEdgeIds && quietEdgeIds.size > 0),
        anyHotObserved: false,
        requestRateSum: 0,
        edges: [],
      }
      aggBuckets.set(key, bucket)
    }
    bucket.count++
    bucket.edges.push(ae)
    if (!quietEdgeIds?.has(ae.id)) bucket.allQuiet = false
    if (isHotObservedEdge(ae)) bucket.anyHotObserved = true
    if (ae.kind === 'observed') bucket.observedCount++
    if (ae.kind === 'config') bucket.configCount++
    if (ae.protocol) bucket.protocols.add(ae.protocol)
    if (!ae.directionUnknown) bucket.allDirectionUnknown = false
    if (ae.observed?.requestRate) bucket.requestRateSum += ae.observed.requestRate
    const h = ae.observed?.health
    const highLatency = (ae.observed?.latencyP95Ms ?? 0) >= 250
    if (h === 'error') bucket.health = 'error'
    else if ((h === 'warning' || highLatency) && bucket.health !== 'error') bucket.health = 'warning'
    else if (h === 'ok' && !bucket.health) bucket.health = 'ok'
  }

  let visibleAggCount = 0
  for (const bucket of aggBuckets.values()) {
    if (!bucket.allQuiet || bucket.anyHotObserved) visibleAggCount++
  }
  const aggEdges: Edge[] = []

  for (const bucket of aggBuckets.values()) {
    const isObs = bucket.observedCount > 0
    const isCfg = !isObs && bucket.configCount > 0
    const stroke =
      isObs && bucket.health === 'error'
        ? 'var(--color-error, #EF4444)'
        : isObs && bucket.health === 'warning'
          ? 'var(--color-warning, #F59E0B)'
          : isObs
            ? 'var(--accent)'
            : isCfg
              ? 'var(--brand-500)'
              : 'var(--text-tertiary)'

    const protos = Array.from(bucket.protocols).slice(0, 2)
    let label: string | undefined
    if (bucket.count === 1) {
      label = formatEdgeLabel(bucket.edges[0])
    } else {
      const parts = [`${bucket.count} links`]
      if (protos.length > 0) parts.push(protos.join('/'))
      else if (bucket.requestRateSum > 0) parts.push(`${bucket.requestRateSum.toFixed(1)}/s`)
      label = parts.join(' · ')
    }

    const bothCollapsed = bucket.source.startsWith('box:') && bucket.target.startsWith('box:')
    const showLabel = (visibleAggCount <= 18 && bothCollapsed && !bucket.allQuiet) || bucket.anyHotObserved

    aggEdges.push({
      id: `agg:${bucket.source}=>${bucket.target}`,
      source: bucket.source,
      target: bucket.target,
      type: 'default',
      animated: false,
      label: showLabel ? label : undefined,
      labelStyle: {
        fontSize: 11,
        fontWeight: 600,
        fill: 'var(--text-secondary)',
      },
      labelBgStyle: {
        fill: 'var(--bg-raised)',
        fillOpacity: 0.94,
      },
      labelBgPadding: [6, 3] as [number, number],
      labelBgBorderRadius: 5,
      markerEnd: bucket.allDirectionUnknown
        ? undefined
        : {
            type: MarkerType.ArrowClosed,
            width: bothCollapsed ? 15 : 13,
            height: bothCollapsed ? 15 : 13,
            color: stroke,
          },
      style: {
        stroke,
        strokeWidth: bothCollapsed ? (isObs ? 2.8 : 2.0) : isObs ? 2.2 : 1.5,
        strokeDasharray: !isObs && !isCfg ? '6 4' : undefined,
        opacity: bothCollapsed ? (isObs ? 0.9 : 0.72) : isObs ? 0.75 : 0.52,
      },
      data: {
        archEdge: bucket.count === 1 ? bucket.edges[0] : undefined,
        fullLabel: label,
        aggregatedCount: bucket.count,
        quiet: bucket.allQuiet,
        hotObserved: bucket.anyHotObserved,
        constituentEdgeIds: bucket.edges.map((e) => e.id),
      },
    })
  }

  return [...passThrough, ...aggEdges]
}
