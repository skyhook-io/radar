import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  Background,
  Controls,
  MarkerType,
  ReactFlow,
  useEdgesState,
  useNodesState,
  useReactFlow,
  useStore,
  type Edge,
  type Node,
  type Viewport,
} from '@xyflow/react'
import { clsx } from 'clsx'
import { Maximize2, Pause, Play, ZoomIn } from 'lucide-react'
import { GraphExportButton, HorizontalWheelPan, PaneLoader, Tooltip, useToastRightInset } from '@skyhook-io/k8s-ui'
import {
  isSevereLensEdgeDeco,
  type ArchLensEdgeDecoration,
  type ArchLensOverlay,
} from '../architectureModel'
import type { ArchDomain, ArchEdge, ArchNode } from '../architectureTypes'
import {
  MACRO_LOD_ZOOM,
  formatEdgeLabel,
  isHotObservedEdge,
  observedEdgeColor,
  observedEdgeWidth,
} from './constants'
import {
  NODE_TYPES,
  describeArchNode,
  type ArchFlowNodeData,
  type DomainContainerData,
} from './ArchNodes'
import { computeGroupedLayout } from './archLayout'
import {
  computeDomainLensRollup,
  computeExpandedDomains,
  projectSemanticEdges,
  type DomainBoxGeometry,
} from './semanticZoom'

interface CachedArchLayout {
  layoutKey: string
  rfNodes: Node[]
  rfEdges: Edge[]
  domainGeometries: DomainBoxGeometry[]
  nodeToDomainId: Map<string, string>
  viewport: Viewport | null
}

let lastArchLayoutCache: CachedArchLayout | null = null

function setsEqual(a: Set<string>, b: Set<string>): boolean {
  if (a.size !== b.size) return false
  for (const v of a) {
    if (!b.has(v)) return false
  }
  return true
}

export function ArchitectureGraphSurface({
  clusterKey,
  visibleNodes,
  visibleEdges,
  domains,
  focusedDomainId,
  onFocusDomain,
  selectedNodeId,
  selectedEdgeId,
  onSelectNode,
  onSelectEdge,
  onInspectNodeK8s,
  onGraphVisualReady,
  quietEdgeIds,
  showSharedLines = false,
  lensOverlay,
  focusTarget,
  onFocusTargetConsumed,
  onDownloadBlob,
  paused,
  onTogglePause,
}: {
  clusterKey?: string
  visibleNodes: ArchNode[]
  visibleEdges: ArchEdge[]
  domains: ArchDomain[]
  focusedDomainId: string | null
  onFocusDomain: (id: string) => void
  selectedNodeId: string | null
  selectedEdgeId?: string | null
  onSelectNode: (node: ArchNode | null) => void
  onSelectEdge: (edge: ArchEdge | null) => void
  onInspectNodeK8s?: (node: ArchNode) => void
  onGraphVisualReady?: () => void
  quietEdgeIds?: Set<string>
  showSharedLines?: boolean
  lensOverlay?: ArchLensOverlay | null
  focusTarget?: { id?: string; domainId?: string; fitAll?: boolean; nonce: number } | null
  onFocusTargetConsumed?: (nonce: number) => void
  onDownloadBlob?: (blob: Blob, filename: string) => void
  paused: boolean
  onTogglePause: () => void
}) {
  // Structural fingerprint: only re-run ELK when cluster, nodes/edges/domains, display
  // names/subtitles, or quiet-edge membership actually change — never on hover, selection,
  // RPS ticks, or toggling Show shared lines.
  const layoutKey = useMemo(() => {
    const nKey = visibleNodes
      .map((n) => `${n.id}:${n.layer}:${n.name}:${n.namespace ?? ''}:${n.tech ?? ''}:${n.kind}`)
      .sort()
      .join(',')
    const eKey = visibleEdges
      .map((e) => `${e.id}:${e.kind}${quietEdgeIds?.has(e.id) ? ':q' : ''}`)
      .sort()
      .join(',')
    const dKey = domains
      .map((d) => `${d.id}:${d.name}:${[...d.nodeIds].sort().join('+')}`)
      .sort()
      .join(',')
    return `${clusterKey ?? ''}|${focusedDomainId ?? ''}|${nKey}|${eKey}|${dKey}`
  }, [clusterKey, visibleNodes, visibleEdges, domains, focusedDomainId, quietEdgeIds])

  const initialCachedLayout =
    lastArchLayoutCache && lastArchLayoutCache.layoutKey === layoutKey ? lastArchLayoutCache : null

  const [nodes, setNodes, onNodesChange] = useNodesState<Node>(
    initialCachedLayout?.rfNodes ?? [],
  )
  const [edges, setEdges, onEdgesChange] = useEdgesState<Edge>(
    initialCachedLayout?.rfEdges ?? [],
  )
  const [hoveredId, setHoveredId] = useState<string | null>(null)
  const [layingOut, setLayingOut] = useState(false)
  const [layoutError, setLayoutError] = useState<string | null>(null)
  const [layoutRetry, setLayoutRetry] = useState(0)
  const [committedLayoutKey, setCommittedLayoutKey] = useState<string>(
    () => initialCachedLayout?.layoutKey ?? '',
  )
  const [autoZoomEnabled, setAutoZoomEnabled] = useState(true)
  const [expandedDomainIds, setExpandedDomainIds] = useState<Set<string>>(() => new Set())
  const [budgetCappedIds, setBudgetCappedIds] = useState<Set<string>>(() => new Set())
  const [domainGeoBase, setDomainGeoBase] = useState<DomainBoxGeometry[]>(
    () => initialCachedLayout?.domainGeometries ?? [],
  )
  const [nodeToDomainId, setNodeToDomainId] = useState<Map<string, string>>(
    () => initialCachedLayout?.nodeToDomainId ?? new Map(),
  )

  const { fitView, fitBounds, getViewport, setViewport } = useReactFlow()
  useToastRightInset(useStore((s) => s.domNode))
  const containerRef = useRef<HTMLDivElement>(null)
  // Cache container dimensions via ResizeObserver so 60fps onMove pan/zoom never triggers
  // a forced synchronous layout reflow (style write -> getBoundingClientRect read).
  const containerSizeRef = useRef<{ width: number; height: number }>({ width: 0, height: 0 })
  const lastInvZoomRef = useRef<string>('')
  useEffect(() => {
    const el = containerRef.current
    if (!el) return
    const updateSize = (width: number, height: number) => {
      containerSizeRef.current = { width, height }
    }
    const rect = el.getBoundingClientRect()
    updateSize(rect.width, rect.height)
    if (typeof ResizeObserver === 'undefined') return
    const ro = new ResizeObserver((entries) => {
      const box = entries[0]?.contentRect
      if (box) updateSize(box.width, box.height)
    })
    ro.observe(el)
    return () => ro.disconnect()
  }, [])
  // Semantic Level-of-Detail (LOD): only re-renders on crossing the zoom threshold.
  // Below 0.56x, secondary micro-badges & edge labels fade out cleanly with zero layout jump.
  const isMacroZoom = useStore((s) => s.transform[2] < MACRO_LOD_ZOOM)
  const layoutRunRef = useRef(0)
  const lastLayoutKeyRef = useRef<string>(initialCachedLayout?.layoutKey ?? '')
  const prevObsMaxRef = useRef<{ rate: number; conns: number }>({ rate: 0, conns: 0 })
  const lastFitScopeRef = useRef<string>('')
  const restoredFromCacheRef = useRef<boolean>(Boolean(initialCachedLayout))
  const onFocusDomainRef = useRef(onFocusDomain)
  onFocusDomainRef.current = onFocusDomain
  const stableFocusDomain = useCallback((id: string) => onFocusDomainRef.current(id), [])
  const expandedIdsRef = useRef<Set<string>>(expandedDomainIds)
  expandedIdsRef.current = expandedDomainIds
  const budgetCappedRef = useRef<Set<string>>(budgetCappedIds)
  budgetCappedRef.current = budgetCappedIds
  const autoZoomRef = useRef(autoZoomEnabled)
  autoZoomRef.current = autoZoomEnabled

  // Save latest viewport on unmount so Back from K8s drill-down restores exact pan/zoom.
  useEffect(() => {
    return () => {
      if (lastArchLayoutCache && lastArchLayoutCache.layoutKey === lastLayoutKeyRef.current) {
        lastArchLayoutCache = { ...lastArchLayoutCache, viewport: getViewport() }
      }
    }
  }, [getViewport])

  // Keep domain geometry coordinates synced with any user drag of DomainContainerNodes.
  const liveDomainGeometries = useMemo<DomainBoxGeometry[]>(() => {
    if (domainGeoBase.length === 0) return []
    const posById = new Map<string, { x: number; y: number }>()
    for (const n of nodes) {
      if (n.type === 'domainBox') posById.set(n.id, n.position)
    }
    return domainGeoBase.map((g) => {
      const p = posById.get(`box:${g.domainId}`)
      return p ? { ...g, x: p.x, y: p.y } : g
    })
  }, [domainGeoBase, nodes])
  const liveDomainGeoRef = useRef<DomainBoxGeometry[]>(liveDomainGeometries)
  liveDomainGeoRef.current = liveDomainGeometries

  const useSemanticZoom = liveDomainGeometries.length > 1

  const evaluateViewport = useCallback((vp: Viewport) => {
    // 60fps CSS-only zoom compensation for collapsed district labels (zero React re-renders).
    // Only touch the CSS custom property when the value actually changes so panning (constant zoom)
    // never invalidates styles across the full React Flow DOM subtree.
    const inv = Math.min(6, Math.max(1, 1 / Math.max(vp.zoom, 0.12)))
    const invStr = inv.toFixed(3)
    if (invStr !== lastInvZoomRef.current) {
      lastInvZoomRef.current = invStr
      containerRef.current?.style.setProperty('--arch-inv-zoom', invStr)
    }

    const geos = liveDomainGeoRef.current
    if (geos.length <= 1) return

    let { width, height } = containerSizeRef.current
    if (width === 0 && height === 0 && containerRef.current) {
      const rect = containerRef.current.getBoundingClientRect()
      width = rect.width
      height = rect.height
      containerSizeRef.current = { width, height }
    }
    const res = computeExpandedDomains(
      geos,
      {
        x: vp.x,
        y: vp.y,
        zoom: vp.zoom,
        width,
        height,
      },
      expandedIdsRef.current,
      { autoZoomEnabled: autoZoomRef.current },
    )
    if (!setsEqual(res.expandedIds, expandedIdsRef.current)) {
      expandedIdsRef.current = res.expandedIds
      setExpandedDomainIds(res.expandedIds)
    }
    if (!setsEqual(res.budgetCappedIds, budgetCappedRef.current)) {
      budgetCappedRef.current = res.budgetCappedIds
      setBudgetCappedIds(res.budgetCappedIds)
    }
  }, [])

  const zoomToDomain = useCallback(
    (domainId: string) => {
      const box = liveDomainGeoRef.current.find((g) => g.domainId === domainId)
      if (!box) {
        onFocusDomainRef.current(domainId)
        return
      }
      const pad = box.width < 520 ? 0.36 : 0.16
      fitBounds(
        { x: box.x, y: box.y, width: box.width, height: box.height },
        { padding: pad, duration: 380 },
      )
    },
    [fitBounds],
  )
  const zoomToDomainRef = useRef(zoomToDomain)
  zoomToDomainRef.current = zoomToDomain
  const stableZoomToDomain = useCallback((id: string) => zoomToDomainRef.current(id), [])
  const onInspectNodeK8sRef = useRef(onInspectNodeK8s)
  onInspectNodeK8sRef.current = onInspectNodeK8s
  const onGraphVisualReadyRef = useRef(onGraphVisualReady)
  onGraphVisualReadyRef.current = onGraphVisualReady
  const hasInspectNodeK8s = Boolean(onInspectNodeK8s)
  const stableInspectNodeK8s = useCallback((node: ArchNode) => {
    onInspectNodeK8sRef.current?.(node)
  }, [])

  // Compute ELK layout whenever graph structure changes
  useEffect(() => {
    if (lastLayoutKeyRef.current === layoutKey) {
      if (restoredFromCacheRef.current) {
        restoredFromCacheRef.current = false
        const savedVp = lastArchLayoutCache?.viewport
        const fitScope = `${focusedDomainId ?? '__all__'}|${nodes.length > 0 ? 'nonempty' : 'empty'}`
        lastFitScopeRef.current = fitScope
        requestAnimationFrame(() => {
          if (savedVp) {
            setViewport(savedVp, { duration: 0 })
          } else {
            fitView({ padding: 0.12, duration: 0, maxZoom: 1.15 })
          }
          evaluateViewport(savedVp ?? getViewport())
          onGraphVisualReadyRef.current?.()
        })
      }
      // Structure unchanged: refresh node AND edge data (status/replicas/metrics/labels) in place
      // without flashing or re-running ELK.
      const byId = new Map(visibleNodes.map((n) => [n.id, n]))
      const domById = new Map(domains.map((d) => [d.id, d]))
      setNodes((prev) =>
        prev.map((n) => {
          if (n.type === 'domainBox') {
            const cur = n.data as DomainContainerData
            const freshDom = domById.get(cur.domain.id)
            if (!freshDom || cur.domain === freshDom) return n
            return { ...n, data: { ...cur, domain: freshDom } }
          }
          if (n.type !== 'archComponent') return n
          const fresh = byId.get(n.id)
          if (!fresh) return n
          const cur = n.data as ArchFlowNodeData
          if (cur.arch === fresh) return n
          return { ...n, data: { ...cur, arch: fresh } }
        }),
      )
      const edgeById = new Map(visibleEdges.map((e) => [e.id, e]))
      let maxObsRate = 0
      let maxObsConns = 0
      for (const e of visibleEdges) {
        if (e.kind === 'observed' && e.observed) {
          if ((e.observed.requestRate ?? 0) > maxObsRate) maxObsRate = e.observed.requestRate!
          if ((e.observed.connections ?? 0) > maxObsConns) maxObsConns = e.observed.connections!
        }
      }
      const obsScaleChanged =
        prevObsMaxRef.current.rate !== maxObsRate || prevObsMaxRef.current.conns !== maxObsConns
      prevObsMaxRef.current = { rate: maxObsRate, conns: maxObsConns }
      const layoutEdgeCount = quietEdgeIds && quietEdgeIds.size > 0
        ? visibleEdges.reduce((acc, e) => acc + (quietEdgeIds.has(e.id) ? 0 : 1), 0)
        : visibleEdges.length
      const showAllLabels = layoutEdgeCount <= 10
      setEdges((prev) =>
        prev.flatMap((rfEdge) => {
          const fresh = edgeById.get(rfEdge.id)
          if (!fresh) return []
          const isQuiet = Boolean(quietEdgeIds?.has(fresh.id))
          const isHotObs = isHotObservedEdge(fresh)
          const isObs = fresh.kind === 'observed'
          const curData = rfEdge.data as { archEdge?: ArchEdge; fullLabel?: string; quiet?: boolean; hotObserved?: boolean } | undefined
          if (
            curData?.archEdge === fresh &&
            curData?.quiet === isQuiet &&
            curData?.hotObserved === isHotObs &&
            !(isObs && obsScaleChanged)
          ) {
            return [rfEdge]
          }
          const computedLabel = formatEdgeLabel(fresh)
          const isInf = fresh.kind === 'inferred'
          const isCrossDomain = rfEdge.type === 'default'
          const stroke = isObs
            ? observedEdgeColor(fresh)
            : isInf
              ? 'var(--text-tertiary)'
              : 'var(--brand-500)'
          return [{
            ...rfEdge,
            label: ((showAllLabels && !isCrossDomain && !isQuiet) || isHotObs) ? computedLabel : undefined,
            labelStyle: {
              fontSize: 10,
              fontWeight: isHotObs ? 600 : 500,
              fill: isHotObs ? stroke : 'var(--text-secondary)',
            },
            markerEnd: fresh.directionUnknown
              ? undefined
              : { type: MarkerType.ArrowClosed, width: 13, height: 13, color: stroke },
            style: {
              ...rfEdge.style,
              stroke,
              strokeWidth: isObs
                ? observedEdgeWidth(fresh, maxObsRate, maxObsConns)
                : fresh.contracted
                  ? 1.8
                  : 1.5,
              opacity: isHotObs ? 0.98 : isCrossDomain ? (isObs ? 0.72 : 0.42) : isObs ? 0.95 : 0.82,
            },
            data: { archEdge: fresh, fullLabel: computedLabel, quiet: isQuiet, hotObserved: isHotObs },
          }]
        }),
      )
      return
    }
    let cancelled = false
    const runId = ++layoutRunRef.current
    if (lastLayoutKeyRef.current === '') setLayingOut(true)
    setLayoutError(null)

    computeGroupedLayout(visibleNodes, visibleEdges, domains, focusedDomainId, stableFocusDomain, quietEdgeIds)
      .then(({ rfNodes, rfEdges, domainGeometries, nodeToDomainId: n2d }) => {
        if (cancelled || runId !== layoutRunRef.current) return
        lastLayoutKeyRef.current = layoutKey
        lastArchLayoutCache = {
          layoutKey,
          rfNodes,
          rfEdges,
          domainGeometries,
          nodeToDomainId: n2d,
          viewport: null,
        }
        setDomainGeoBase(domainGeometries)
        liveDomainGeoRef.current = domainGeometries
        setNodeToDomainId(n2d)
        setNodes(rfNodes)
        setEdges(rfEdges)
        setCommittedLayoutKey(layoutKey)
        setLayingOut(false)
        // Fit viewport on initial render or when focused domain switches, but preserve
        // user pan/zoom across live background refreshes of the same scope.
        const fitScope = `${focusedDomainId ?? '__all__'}|${rfNodes.length > 0 ? 'nonempty' : 'empty'}`
        const isInitialFit = lastFitScopeRef.current === ''
        if (lastFitScopeRef.current !== fitScope) {
          lastFitScopeRef.current = fitScope
          requestAnimationFrame(() => {
            fitView({ padding: 0.12, duration: isInitialFit ? 0 : 220, maxZoom: 1.15 })
            requestAnimationFrame(() => {
              evaluateViewport(getViewport())
              if (rfNodes.length > 0) onGraphVisualReadyRef.current?.()
            })
          })
        } else {
          requestAnimationFrame(() => {
            evaluateViewport(getViewport())
            if (rfNodes.length > 0) onGraphVisualReadyRef.current?.()
          })
        }
      })
      .catch((err) => {
        console.error('[architecture] layout error:', err)
        if (!cancelled) {
          setLayingOut(false)
          setLayoutError(err instanceof Error ? err.message : 'Failed to lay out architecture diagram')
        }
      })

    return () => {
      cancelled = true
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [layoutKey, layoutRetry, visibleNodes, visibleEdges, domains, stableFocusDomain, setNodes, setEdges, fitView, getViewport, evaluateViewport])

  // Re-evaluate semantic expansion whenever Auto-zoom is toggled.
  useEffect(() => {
    evaluateViewport(getViewport())
  }, [autoZoomEnabled, evaluateViewport, getViewport])

  const projectedEdges = useMemo(
    () => projectSemanticEdges(edges, visibleEdges, nodeToDomainId, expandedDomainIds, useSemanticZoom, quietEdgeIds),
    [edges, visibleEdges, nodeToDomainId, expandedDomainIds, useSemanticZoom, quietEdgeIds],
  )

  // Highlight connected neighborhood on hover or selection (across both individual cards
  // and collapsed semantic-zoom groups, including quiet shared-service edges).
  // If the selected node belongs to a collapsed semantic-zoom district, map focus
  // onto its district box so the macro view still highlights its cross-district links.
  const rawFocusId = hoveredId ?? selectedNodeId
  const activeFocusId = useMemo(() => {
    if (!rawFocusId || !useSemanticZoom || rawFocusId.startsWith('box:')) return rawFocusId
    const domId = nodeToDomainId.get(rawFocusId)
    if (domId && !expandedDomainIds.has(domId)) return `box:${domId}`
    return rawFocusId
  }, [rawFocusId, useSemanticZoom, nodeToDomainId, expandedDomainIds])
  const neighborhood = useMemo(() => {
    if (!activeFocusId) return null
    const set = new Set<string>([activeFocusId])
    for (const e of projectedEdges) {
      if (e.source === activeFocusId) set.add(e.target)
      if (e.target === activeFocusId) set.add(e.source)
    }
    return set
  }, [activeFocusId, projectedEdges])

  // Precompute collapsed district lens rollups independently of hover/selection so
  // mouseenter/mouseleave never recomputes rollups or clones unchanged domainBox nodes.
  const domainLensRollups = useMemo(() => {
    const map = new Map<string, ReturnType<typeof computeDomainLensRollup>>()
    if (!useSemanticZoom || !lensOverlay) return map
    for (const n of nodes) {
      if (n.type !== 'domainBox') continue
      const d = n.data as DomainContainerData
      if (!expandedDomainIds.has(d.domain.id)) {
        map.set(d.domain.id, computeDomainLensRollup(d.domain, lensOverlay))
      }
    }
    return map
  }, [nodes, useSemanticZoom, expandedDomainIds, lensOverlay])

  // Track which collapsed domain boxes actually have visible incoming/outgoing cross-domain
  // edges. Kept independent of activeFocusId so hover never invalidates projectedNodes
  // or clones DomainContainerNode objects.
  const domainEdgeHandles = useMemo(() => {
    const inbound = new Set<string>()
    const outbound = new Set<string>()
    if (!useSemanticZoom) return { inbound, outbound }
    for (const e of projectedEdges) {
      const meta = e.data as
        | { quiet?: boolean; hotObserved?: boolean; constituentEdgeIds?: string[] }
        | undefined
      const quietHidden =
        !showSharedLines &&
        Boolean(meta?.quiet) &&
        !meta?.hotObserved &&
        !(selectedEdgeId && (e.id === selectedEdgeId || meta?.constituentEdgeIds?.includes(selectedEdgeId))) &&
        !(lensOverlay && (() => {
          const direct = lensOverlay.edges.get(e.id)
          if (isSevereLensEdgeDeco(direct)) return true
          return Boolean(
            meta?.constituentEdgeIds?.some((cid) => isSevereLensEdgeDeco(lensOverlay.edges.get(cid))),
          )
        })())
      if (quietHidden) continue
      if (e.target.startsWith('box:')) inbound.add(e.target)
      if (e.source.startsWith('box:')) outbound.add(e.source)
    }
    return { inbound, outbound }
  }, [projectedEdges, useSemanticZoom, showSharedLines, selectedEdgeId, lensOverlay])

  // Targets whose inbound quiet lines are currently hidden (drives accurate shared-badge tooltip).
  const quietTargetIds = useMemo(() => {
    const set = new Set<string>()
    if (showSharedLines || !quietEdgeIds || quietEdgeIds.size === 0) return set
    for (const e of visibleEdges) {
      if (!quietEdgeIds.has(e.id)) continue
      if (isHotObservedEdge(e)) continue
      if (isSevereLensEdgeDeco(lensOverlay?.edges.get(e.id))) continue
      set.add(e.target)
    }
    return set
  }, [showSharedLines, quietEdgeIds, visibleEdges, lensOverlay])

  // Semantic-zoom node projection: collapsed domains mount ZERO child DOM nodes and
  // render their crisp zoom-compensated District Card with rolled-up Lens badges.
  // Memoized separately from hover/selection so mouseenter/mouseleave never re-projects
  // or clones domainBox nodes (zero DomainContainerNode re-renders on hover).
  const projectedNodes = useMemo(() => {
    const out: Node[] = []
    for (const n of nodes) {
      if (n.type === 'domainBox') {
        const d = n.data as DomainContainerData
        const collapsed = useSemanticZoom && !expandedDomainIds.has(d.domain.id)
        const budgetCapped = collapsed && budgetCappedIds.has(d.domain.id)
        const lensRollup = collapsed ? domainLensRollups.get(d.domain.id) : undefined
        const hasInbound = collapsed && domainEdgeHandles.inbound.has(n.id)
        const hasOutbound = collapsed && domainEdgeHandles.outbound.has(n.id)
        const draggable = !collapsed
        out.push({
          ...n,
          draggable,
          data: {
            ...d,
            collapsed,
            budgetCapped,
            lensRollup,
            hasInbound,
            hasOutbound,
            onFocusDomain: stableFocusDomain,
            onZoomToDomain: stableZoomToDomain,
          },
        })
        continue
      }
      if (useSemanticZoom && n.parentId && n.parentId.startsWith('box:')) {
        const parentDomId = n.parentId.slice(4)
        if (!expandedDomainIds.has(parentDomId)) {
          continue
        }
      }
      if (n.type === 'archComponent') {
        const d = n.data as ArchFlowNodeData
        const quietLinesActive = quietTargetIds.has(n.id)
        const nextInspect = hasInspectNodeK8s ? stableInspectNodeK8s : undefined
        if (Boolean(d.quietLinesActive) !== quietLinesActive || d.onInspectK8s !== nextInspect) {
          out.push({ ...n, data: { ...d, quietLinesActive, onInspectK8s: nextInspect } })
          continue
        }
      }
      out.push(n)
    }
    return out
  }, [
    nodes,
    useSemanticZoom,
    expandedDomainIds,
    budgetCappedIds,
    domainLensRollups,
    domainEdgeHandles,
    quietTargetIds,
    stableFocusDomain,
    stableZoomToDomain,
    hasInspectNodeK8s,
    stableInspectNodeK8s,
  ])

  const styledNodes = useMemo(() => {
    if (!neighborhood && !selectedNodeId && !lensOverlay) {
      return projectedNodes
    }
    let changed = false
    const out = projectedNodes.map((n) => {
      if (n.type === 'domainBox') {
        const d = n.data as DomainContainerData
        if (!d.collapsed) return n
        const dimmed = neighborhood ? !neighborhood.has(n.id) : false
        const highlighted = !!neighborhood && neighborhood.has(n.id) && n.id !== activeFocusId
        if (Boolean(d.dimmed) === dimmed && Boolean(d.highlighted) === highlighted) {
          return n
        }
        changed = true
        return {
          ...n,
          data: { ...d, dimmed, highlighted },
        }
      }
      if (n.type !== 'archComponent') return n
      const d = n.data as ArchFlowNodeData
      const lensDeco = lensOverlay?.nodes.get(n.id)
      const dimmed = neighborhood ? !neighborhood.has(n.id) : Boolean(lensDeco?.dimmed)
      const highlighted = !!neighborhood && neighborhood.has(n.id) && n.id !== activeFocusId
      const selected = n.id === selectedNodeId
      if (
        d.dimmed === dimmed &&
        d.highlighted === highlighted &&
        d.selected === selected &&
        d.lensDeco === lensDeco
      ) {
        return n
      }
      changed = true
      return {
        ...n,
        data: { ...d, dimmed, highlighted, selected, lensDeco },
      }
    })
    return changed ? out : projectedNodes
  }, [projectedNodes, neighborhood, activeFocusId, selectedNodeId, lensOverlay])

  const styledEdges = useMemo(() => {
    const edgeMeta = (e: Edge) =>
      e.data as
        | { quiet?: boolean; hotObserved?: boolean; fullLabel?: string; constituentEdgeIds?: string[] }
        | undefined
    const isEdgeQuiet = (e: Edge) => !showSharedLines && Boolean(edgeMeta(e)?.quiet)
    const isEdgeSelected = (e: Edge) => {
      if (!selectedEdgeId) return false
      if (e.id === selectedEdgeId) return true
      return Boolean(edgeMeta(e)?.constituentEdgeIds?.includes(selectedEdgeId))
    }
    const decoRank = (d: ArchLensEdgeDecoration) => {
      if (d.severity === 'error') return 4
      if (d.severity === 'warning') return 3
      return 2
    }
    const edgeLensDeco = (e: Edge): ArchLensEdgeDecoration | undefined => {
      if (!lensOverlay) return undefined
      const direct = lensOverlay.edges.get(e.id)
      if (direct) return direct
      const constituent = edgeMeta(e)?.constituentEdgeIds
      if (!constituent || constituent.length === 0) return undefined
      // Reduce constituent edge decorations by severity (error > warning > highlighted > dimmed)
      // and avoid applying a single constituent's specific label (e.g. "Route rejected") to a mixed bundle.
      let best: ArchLensEdgeDecoration | undefined
      let bestRank = 0
      let nonDimmedCount = 0
      let allShareBestLabel = true
      let anyDimmed = false
      for (const cid of constituent) {
        const d = lensOverlay.edges.get(cid)
        if (d && !d.dimmed) {
          nonDimmedCount++
          const rank = decoRank(d)
          if (!best || rank > bestRank || (rank === bestRank && (d.strokeWidth ?? 0) > (best.strokeWidth ?? 0))) {
            best = d
            bestRank = rank
          }
        } else if (d?.dimmed) {
          anyDimmed = true
        }
      }
      if (!best) return anyDimmed ? { dimmed: true } : undefined
      if (best.label && constituent.length > 1) {
        if (nonDimmedCount !== constituent.length) {
          allShareBestLabel = false
        } else {
          for (const cid of constituent) {
            if (lensOverlay.edges.get(cid)?.label !== best.label) {
              allShareBestLabel = false
              break
            }
          }
        }
      }
      return allShareBestLabel ? best : { ...best, label: undefined }
    }
    // Preserve live traffic error/warning stroke colors under non-severe lens decorations
    // (e.g. Entry & Policy's accent stroke must not overwrite an observed error or >=250ms warning).
    const resolveEdgeStroke = (
      e: Edge,
      meta: { hotObserved?: boolean } | undefined,
      deco: ArchLensEdgeDecoration | undefined,
    ): string | undefined => {
      const base = e.style?.stroke as string | undefined
      if (!deco?.stroke) return base
      if (meta?.hotObserved && !isSevereLensEdgeDeco(deco)) return base
      return deco.stroke
    }

    if (!activeFocusId) {
      if (!lensOverlay) {
        return projectedEdges.map((e) => {
          const meta = edgeMeta(e)
          const isSelected = isEdgeSelected(e)
          const hidden = isEdgeQuiet(e) && !meta?.hotObserved && !isSelected
          const label = isSelected
            ? (meta?.fullLabel ?? e.label)
            : isMacroZoom && e.label && !e.id.startsWith('agg:')
              ? undefined
              : e.label
          if (Boolean(e.hidden) === hidden && e.label === label && !isSelected) return e
          return {
            ...e,
            hidden,
            label,
            ...(isSelected
              ? { style: { ...e.style, opacity: 1, strokeWidth: Math.max(Number(e.style?.strokeWidth ?? 2.4), 2.4) } }
              : {}),
          }
        })
      }
      return projectedEdges.map((e) => {
        const meta = edgeMeta(e)
        const deco = edgeLensDeco(e)
        const isSelected = isEdgeSelected(e)
        const severeLens = isSevereLensEdgeDeco(deco)
        const lensSurfaces = Boolean(severeLens || meta?.hotObserved || isSelected)
        if (isEdgeQuiet(e) && !lensSurfaces) {
          return e.hidden ? e : { ...e, hidden: true }
        }
        if (!deco && !isSelected) {
          const label = isMacroZoom && e.label && !e.id.startsWith('agg:') ? undefined : e.label
          if (!e.hidden && e.label === label) return e
          return { ...e, hidden: false, label }
        }
        const stroke = resolveEdgeStroke(e, meta, deco)
        return {
          ...e,
          hidden: false,
          label: isSelected ? (deco?.label ?? meta?.fullLabel ?? e.label) : isMacroZoom ? undefined : (deco?.label ?? e.label),
          markerEnd:
            e.markerEnd && typeof e.markerEnd === 'object' && stroke
              ? { ...e.markerEnd, color: stroke }
              : e.markerEnd,
          style: {
            ...e.style,
            ...(stroke ? { stroke } : {}),
            ...(deco?.strokeWidth ? { strokeWidth: deco.strokeWidth } : {}),
            opacity: isSelected ? 1 : deco?.dimmed ? 0.16 : 1,
          },
        }
      })
    }
    return projectedEdges.map((e) => {
      const meta = edgeMeta(e)
      const deco = edgeLensDeco(e)
      const isSelected = isEdgeSelected(e)
      const touches = e.source === activeFocusId || e.target === activeFocusId || isSelected
      const severeLens = isSevereLensEdgeDeco(deco)
      if (isEdgeQuiet(e) && !touches && !meta?.hotObserved && !severeLens) {
        return e.hidden ? e : { ...e, hidden: true }
      }
      const fullLabel = meta?.fullLabel
      const stroke = touches ? resolveEdgeStroke(e, meta, deco) : (e.style?.stroke as string | undefined)
      return {
        ...e,
        hidden: false,
        label: touches ? (deco?.label ?? fullLabel) : undefined,
        markerEnd:
          touches && e.markerEnd && typeof e.markerEnd === 'object' && stroke
            ? { ...e.markerEnd, color: stroke }
            : e.markerEnd,
        style: {
          ...e.style,
          ...(touches && stroke ? { stroke } : {}),
          opacity: touches ? 1 : 0.14,
          strokeWidth: touches ? Math.max(deco?.strokeWidth ?? 2.6, 2.4) : 1.2,
        },
      }
    })
  }, [projectedEdges, activeFocusId, selectedEdgeId, isMacroZoom, lensOverlay, showSharedLines])

  // Pan & zoom smoothly to a node, domain, or full map chosen via Search or Visibility drawer —
  // waits until the matching layoutKey has committed so fitAll/fitBounds never run against
  // stale geometry, and notifies the parent once consumed so remounts never replay old targets.
  const consumedFocusNonceRef = useRef<number>(0)
  useEffect(() => {
    if (!focusTarget || focusTarget.nonce === consumedFocusNonceRef.current) return
    if (committedLayoutKey !== layoutKey) return
    if (focusTarget.fitAll) {
      consumedFocusNonceRef.current = focusTarget.nonce
      onFocusTargetConsumed?.(focusTarget.nonce)
      if (nodes.length === 0) return
      requestAnimationFrame(() => {
        fitView({ padding: 0.12, duration: 360, maxZoom: 1.15 })
        requestAnimationFrame(() => evaluateViewport(getViewport()))
      })
      return
    }
    if (focusTarget.domainId) {
      const box = liveDomainGeoRef.current.find((g) => g.domainId === focusTarget.domainId)
      consumedFocusNonceRef.current = focusTarget.nonce
      onFocusTargetConsumed?.(focusTarget.nonce)
      if (!box) return
      const pad = box.width < 520 ? 0.36 : 0.16
      requestAnimationFrame(() => {
        fitBounds({ x: box.x, y: box.y, width: box.width, height: box.height }, { padding: pad, duration: 380 })
        requestAnimationFrame(() => evaluateViewport(getViewport()))
      })
      return
    }
    if (!focusTarget.id) {
      consumedFocusNonceRef.current = focusTarget.nonce
      onFocusTargetConsumed?.(focusTarget.nonce)
      return
    }
    const targetNode = nodes.find((n) => n.id === focusTarget.id)
    consumedFocusNonceRef.current = focusTarget.nonce
    onFocusTargetConsumed?.(focusTarget.nonce)
    if (!targetNode) return
    const parentDomId = targetNode.parentId?.startsWith('box:') ? targetNode.parentId.slice(4) : null
    if (parentDomId && !expandedIdsRef.current.has(parentDomId)) {
      const next = new Set(expandedIdsRef.current)
      next.add(parentDomId)
      expandedIdsRef.current = next
      setExpandedDomainIds(next)
      // Wait a frame for the newly expanded child node to mount, then center on the node itself.
      requestAnimationFrame(() => {
        requestAnimationFrame(() => {
          fitView({ nodes: [{ id: focusTarget.id! }], padding: 0.65, maxZoom: 1.15, duration: 380 })
        })
      })
      return
    }
    requestAnimationFrame(() => {
      fitView({ nodes: [{ id: focusTarget.id! }], padding: 0.65, maxZoom: 1.15, duration: 350 })
    })
  }, [focusTarget, committedLayoutKey, layoutKey, nodes, fitView, fitBounds, evaluateViewport, getViewport, onFocusTargetConsumed])

  return (
    <div ref={containerRef} className={clsx('relative flex-1 w-full h-full', isMacroZoom && 'arch-macro-lod')}>
      {layingOut && (
        <div className="absolute inset-0 z-10 flex items-center justify-center bg-theme-base/60 backdrop-blur-[1px]">
          <PaneLoader label="Laying out architecture…" />
        </div>
      )}
      {layoutError && !layingOut && nodes.length === 0 && (
        <div className="absolute inset-0 z-10 flex items-center justify-center p-6 bg-theme-base/80">
          <div className="max-w-sm rounded-xl border border-theme-border bg-theme-surface p-5 text-center space-y-2">
            <p className="text-xs font-medium text-theme-text-primary">Could not lay out architecture diagram</p>
            <p className="text-[11px] text-theme-text-secondary">{layoutError}</p>
            <button
              type="button"
              onClick={() => {
                lastLayoutKeyRef.current = ''
                setLayoutRetry((r) => r + 1)
              }}
              className="btn-brand px-3 py-1 text-xs"
            >
              Retry layout
            </button>
          </div>
        </div>
      )}
      <ReactFlow
        nodes={styledNodes}
        edges={styledEdges}
        nodeTypes={NODE_TYPES}
        onNodesChange={onNodesChange}
        onEdgesChange={onEdgesChange}
        onMove={(ev, vp) => {
          if (ev) evaluateViewport(vp)
        }}
        onMoveEnd={(_, vp) => evaluateViewport(vp)}
        onNodeMouseEnter={(_, node) => {
          if (node.type === 'archComponent') {
            setHoveredId(node.id)
          } else if (node.type === 'domainBox' && (node.data as DomainContainerData).collapsed) {
            setHoveredId(node.id)
          }
        }}
        onNodeMouseLeave={() => setHoveredId(null)}
        onNodeClick={(_, node) => {
          if (node.type !== 'archComponent') return
          onSelectEdge(null)
          onSelectNode((node.data as ArchFlowNodeData).arch)
        }}
        onEdgeClick={(_, edge) => {
          const ae = (edge.data as { archEdge?: ArchEdge } | undefined)?.archEdge ?? null
          // Multi-link aggregated bundles have no single-edge inspector; avoid wiping an open inspector.
          if (!ae && edge.id.startsWith('agg:')) return
          onSelectNode(null)
          onSelectEdge(ae)
        }}
        onPaneClick={() => {
          onSelectNode(null)
          onSelectEdge(null)
        }}
        minZoom={0.06}
        maxZoom={1.8}
        deleteKeyCode={null}
        proOptions={{ hideAttribution: true }}
        className="bg-theme-base"
      >
        <HorizontalWheelPan />
        <Background gap={22} size={1} color="var(--border-default)" />
        <Controls
          position="bottom-right"
          showFitView={false}
          className="!mb-14 !mr-2 !bg-theme-surface !border-theme-border !shadow-theme-sm [&_button]:!bg-theme-surface [&_button]:!border-theme-border [&_button]:!text-theme-text-secondary [&_button:hover]:!bg-theme-hover"
        >
          <Tooltip content="Fit map to view" position="left">
            <button
              type="button"
              aria-label="Fit map to view"
              className="react-flow__controls-button"
              onClick={() => fitView({ padding: 0.12, duration: 380, maxZoom: 1.15 })}
            >
              <Maximize2 className="w-3 h-3 !fill-none" />
            </button>
          </Tooltip>
          {useSemanticZoom && (
            <Tooltip
              content={
                autoZoomEnabled
                  ? 'Expand groups on zoom: On — click to expand all groups statically'
                  : 'Expand groups on zoom: Off — click to expand groups automatically on zoom'
              }
              position="left"
            >
              <button
                type="button"
                aria-label="Toggle expand groups on zoom"
                aria-pressed={autoZoomEnabled}
                className={clsx(
                  'react-flow__controls-button',
                  autoZoomEnabled && '!text-skyhook-500',
                )}
                onClick={() => setAutoZoomEnabled((v) => !v)}
              >
                <ZoomIn className="w-3 h-3 !fill-none" />
              </button>
            </Tooltip>
          )}
          <GraphExportButton
            defaultFilename="architecture"
            title="Export architecture"
            onDownloadBlob={onDownloadBlob}
            describeNode={describeArchNode}
          />
          <Tooltip content={paused ? 'Resume live updates' : 'Pause live updates'} position="left">
            <button
              type="button"
              className={clsx('react-flow__controls-button', paused && '!text-amber-500')}
              onClick={onTogglePause}
            >
              {paused ? <Play className="w-3 h-3 !fill-none" /> : <Pause className="w-3 h-3 !fill-none" />}
            </button>
          </Tooltip>
        </Controls>
      </ReactFlow>
    </div>
  )
}
