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
import { ChevronRight, Maximize2, Pause, Play, ZoomIn } from 'lucide-react'
import { GraphExportButton, HorizontalWheelPan, PaneLoader, Tooltip } from '@skyhook-io/k8s-ui'
import type { ArchLensOverlay } from '../architectureModel'
import type { ArchDomain, ArchDomainEdge, ArchEdge, ArchNode } from '../architectureTypes'
import {
  DOMAIN_CARD_H,
  DOMAIN_CARD_W,
  MACRO_LOD_ZOOM,
  formatEdgeLabel,
} from './constants'
import {
  NODE_TYPES,
  describeArchNode,
  type ArchFlowNodeData,
  type DomainContainerData,
  type SystemDomainNodeData,
} from './ArchNodes'
import { computeGroupedLayout, computeSystemMapLayout } from './archLayout'
import {
  computeDomainLensRollup,
  computeExpandedDomains,
  projectSemanticEdges,
  type DomainBoxGeometry,
} from './semanticZoom'

function setsEqual(a: Set<string>, b: Set<string>): boolean {
  if (a.size !== b.size) return false
  for (const v of a) {
    if (!b.has(v)) return false
  }
  return true
}

export function SystemMapSurface({
  domains,
  totalDomainCount,
  omittedDomainCount,
  domainEdges,
  backboneNodes,
  externalNodes,
  domainTechs,
  onFocusDomain,
  onShowAllGroups,
  onSelectNode,
  onDownloadBlob,
  paused,
  onTogglePause,
}: {
  domains: ArchDomain[]
  totalDomainCount: number
  omittedDomainCount: number
  domainEdges: ArchDomainEdge[]
  backboneNodes: ArchNode[]
  externalNodes: ArchNode[]
  domainTechs: Map<string, string[]>
  onFocusDomain: (id: string) => void
  onShowAllGroups: () => void
  onSelectNode: (node: ArchNode | null) => void
  onDownloadBlob?: (blob: Blob, filename: string) => void
  paused: boolean
  onTogglePause: () => void
}) {
  const [nodes, setNodes, onNodesChange] = useNodesState<Node>([])
  const [edges, setEdges, onEdgesChange] = useEdgesState<Edge>([])
  const [layingOut, setLayingOut] = useState(false)
  const [layoutError, setLayoutError] = useState<string | null>(null)
  const [layoutRetry, setLayoutRetry] = useState(0)
  const [zoomTargetDomain, setZoomTargetDomain] = useState<ArchDomain | null>(null)
  const { fitView } = useReactFlow()
  const containerRef = useRef<HTMLDivElement>(null)
  const runRef = useRef(0)
  const lastLayoutKeyRef = useRef<string>('')
  const hasFittedRef = useRef(false)
  const divingRef = useRef<boolean>(false)
  const diveTimerRef = useRef<number | null>(null)
  const onFocusDomainRef = useRef(onFocusDomain)
  onFocusDomainRef.current = onFocusDomain

  const drillIntoDomain = useCallback(
    (id: string) => {
      if (divingRef.current) return
      divingRef.current = true
      setZoomTargetDomain(null)
      fitView({ nodes: [{ id }], padding: 0.25, duration: 180, maxZoom: 1.85 })
      diveTimerRef.current = window.setTimeout(() => {
        divingRef.current = false
        onFocusDomainRef.current(id)
      }, 160)
    },
    [fitView],
  )

  useEffect(() => {
    return () => {
      if (diveTimerRef.current !== null) {
        window.clearTimeout(diveTimerRef.current)
      }
    }
  }, [])

  const layoutKey = useMemo(() => {
    const dIds = domains.map((d) => `${d.id}:${[...d.nodeIds].sort().join('+')}`).sort().join(',')
    const bIds = backboneNodes.map((n) => n.id).sort().join(',')
    const xIds = externalNodes.map((n) => n.id).sort().join(',')
    const eIds = domainEdges.map((e) => `${e.id}:${e.source}->${e.target}`).sort().join(',')
    return `${dIds}|${bIds}|${xIds}|${eIds}`
  }, [domains, domainEdges, backboneNodes, externalNodes])

  useEffect(() => {
    if (lastLayoutKeyRef.current === layoutKey) {
      // Structure unchanged: refresh Overview domain status/techs, component nodes,
      // and domain-edge metrics/health in place so live refreshes and exports never go stale.
      const domById = new Map(domains.map((d) => [d.id, d]))
      const compById = new Map([...backboneNodes, ...externalNodes].map((n) => [n.id, n]))
      setNodes((prev) =>
        prev.map((n) => {
          if (n.type === 'systemDomain') {
            const fresh = domById.get(n.id)
            if (!fresh) return n
            const cur = n.data as SystemDomainNodeData
            const freshTechs = domainTechs.get(n.id) ?? []
            if (cur.domain === fresh && cur.techs === freshTechs) return n
            return { ...n, data: { ...cur, domain: fresh, techs: freshTechs } }
          }
          if (n.type === 'archComponent') {
            const fresh = compById.get(n.id)
            if (!fresh) return n
            const cur = n.data as ArchFlowNodeData
            if (cur.arch === fresh) return n
            return { ...n, data: { ...cur, arch: fresh } }
          }
          return n
        }),
      )
      const deById = new Map(domainEdges.map((e) => [e.id, e]))
      setEdges((prev) =>
        prev.flatMap((rfEdge) => {
          const fresh = deById.get(rfEdge.id)
          if (!fresh) return []
          const isObs = (fresh.observedCount ?? 0) > 0
          const stroke =
            fresh.health === 'error'
              ? 'var(--color-error, #EF4444)'
              : fresh.health === 'warning'
                ? 'var(--color-warning, #F59E0B)'
                : isObs
                  ? 'var(--accent)'
                  : 'var(--text-tertiary)'
          const labelParts = [`${fresh.linkCount} ${fresh.linkCount === 1 ? 'link' : 'links'}`]
          if (fresh.protocols && fresh.protocols.length > 0) labelParts.push(fresh.protocols.slice(0, 2).join('/'))
          return [{
            ...rfEdge,
            label: prev.length <= 16 ? labelParts.join(' · ') : undefined,
            markerEnd: fresh.directionUnknown
              ? undefined
              : { type: MarkerType.ArrowClosed, width: 14, height: 14, color: stroke },
            style: {
              ...rfEdge.style,
              stroke,
              strokeWidth: isObs ? 2.2 : 1.6,
              strokeDasharray: isObs ? undefined : '5 4',
              opacity: isObs ? 0.92 : 0.78,
            },
          }]
        }),
      )
      return
    }
    let cancelled = false
    const run = ++runRef.current
    if (lastLayoutKeyRef.current === '') setLayingOut(true)
    setLayoutError(null)
    computeSystemMapLayout(domains, domainEdges, backboneNodes, externalNodes, domainTechs, drillIntoDomain)
      .then(({ rfNodes, rfEdges }) => {
        if (cancelled || run !== runRef.current) return
        lastLayoutKeyRef.current = layoutKey
        setNodes(rfNodes)
        setEdges(rfEdges)
        setLayingOut(false)
        if (!hasFittedRef.current) {
          hasFittedRef.current = true
          requestAnimationFrame(() => fitView({ padding: 0.16, duration: 220, maxZoom: 1.15 }))
        }
      })
      .catch((err) => {
        console.error('[architecture] system map layout error:', err)
        if (!cancelled) {
          setLayingOut(false)
          setLayoutError(err instanceof Error ? err.message : 'Failed to lay out overview map')
        }
      })
    return () => {
      cancelled = true
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [layoutKey, layoutRetry, domains, domainEdges, backboneNodes, externalNodes, domainTechs, drillIntoDomain, setNodes, setEdges, fitView])

  // Contextual zoom cue on Overview: when the user zooms in over a group card
  // (zoom >= 1.35), highlight it and show a non-intrusive "Open <group>" pill.
  // Opening is always an explicit click/button action so zooming in to read labels
  // never hijacks the viewport unexpectedly.
  const handleViewportMove = useCallback(
    (event: MouseEvent | TouchEvent | null, viewport: Viewport) => {
      // Ignore programmatic fitView/setViewport animations (event is null).
      if (!event || divingRef.current) return
      if (viewport.zoom < 1.35) {
        if (zoomTargetDomain) setZoomTargetDomain(null)
        return
      }
      const rect = containerRef.current?.getBoundingClientRect()
      if (!rect || rect.width === 0 || rect.height === 0) return
      const cx = (rect.width / 2 - viewport.x) / viewport.zoom
      const cy = (rect.height / 2 - viewport.y) / viewport.zoom

      let closest: { domain: ArchDomain; dist: number } | null = null
      for (const n of nodes) {
        if (n.type !== 'systemDomain') continue
        const ncx = n.position.x + DOMAIN_CARD_W / 2
        const ncy = n.position.y + DOMAIN_CARD_H / 2
        const dx = Math.abs(cx - ncx)
        const dy = Math.abs(cy - ncy)
        if (dx <= DOMAIN_CARD_W * 0.85 && dy <= DOMAIN_CARD_H * 1.15) {
          const dist = Math.hypot(cx - ncx, cy - ncy)
          if (!closest || dist < closest.dist) {
            closest = { domain: (n.data as SystemDomainNodeData).domain, dist }
          }
        }
      }

      if (!closest) {
        if (zoomTargetDomain) setZoomTargetDomain(null)
        return
      }
      if (zoomTargetDomain?.id !== closest.domain.id) {
        setZoomTargetDomain(closest.domain)
      }
    },
    [nodes, zoomTargetDomain],
  )

  const displayNodes = useMemo(() => {
    const targetId = zoomTargetDomain?.id ?? null
    return nodes.map((n) => {
      if (n.type !== 'systemDomain') return n
      const d = n.data as SystemDomainNodeData
      const isTarget = n.id === targetId
      if (Boolean(d.zoomTarget) === isTarget) return n
      return { ...n, data: { ...d, zoomTarget: isTarget } }
    })
  }, [nodes, zoomTargetDomain])

  return (
    <div ref={containerRef} className="relative flex-1 w-full h-full">
      {layingOut && (
        <div className="absolute inset-0 z-10 flex items-center justify-center bg-theme-base/60 backdrop-blur-[1px]">
          <PaneLoader label="Laying out system map…" />
        </div>
      )}
      {layoutError && !layingOut && nodes.length === 0 && (
        <div className="absolute inset-0 z-10 flex items-center justify-center p-6 bg-theme-base/80">
          <div className="max-w-sm rounded-xl border border-theme-border bg-theme-surface p-5 text-center space-y-2">
            <p className="text-xs font-medium text-theme-text-primary">Could not lay out overview map</p>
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
      {omittedDomainCount > 0 && (
        <div className="absolute top-3 left-1/2 -translate-x-1/2 z-10 flex items-center gap-2 px-3 py-1.5 rounded-full border border-theme-border bg-theme-surface/95 backdrop-blur shadow-theme-sm text-[11px] text-theme-text-secondary">
          <span>
            Showing top <strong className="text-theme-text-primary">{domains.length}</strong> of{' '}
            {totalDomainCount} groups by activity
          </span>
          <button
            type="button"
            onClick={onShowAllGroups}
            className="font-medium text-accent-text hover:underline inline-flex items-center gap-0.5"
          >
            Browse all in Groups
            <ChevronRight className="w-3 h-3" />
          </button>
        </div>
      )}
      {zoomTargetDomain && (
        <div className="absolute bottom-16 left-1/2 -translate-x-1/2 z-10 flex items-center gap-2 px-3 py-1.5 rounded-full border border-skyhook-500/40 bg-theme-surface/95 backdrop-blur shadow-theme-md text-xs">
          <span className="text-theme-text-secondary">
            Viewing{' '}
            <strong className="text-theme-text-primary">{zoomTargetDomain.name}</strong>
          </span>
          <button
            type="button"
            onClick={() => drillIntoDomain(zoomTargetDomain.id)}
            className="font-medium text-accent-text hover:underline inline-flex items-center gap-0.5"
          >
            Open group
            <ChevronRight className="w-3.5 h-3.5" />
          </button>
        </div>
      )}
      <ReactFlow
        nodes={displayNodes}
        edges={edges}
        nodeTypes={NODE_TYPES}
        onNodesChange={onNodesChange}
        onEdgesChange={onEdgesChange}
        onMove={handleViewportMove}
        onNodeClick={(_, node) => {
          if (node.type === 'archComponent') {
            onSelectNode((node.data as ArchFlowNodeData).arch)
          }
        }}
        onPaneClick={() => onSelectNode(null)}
        minZoom={0.15}
        maxZoom={2.1}
        deleteKeyCode={null}
        proOptions={{ hideAttribution: true }}
        className="bg-theme-base"
      >
        <HorizontalWheelPan />
        <Background gap={22} size={1} color="var(--border-default)" />
        <Controls
          position="bottom-right"
          className="!mb-14 !mr-2 !bg-theme-surface !border-theme-border !shadow-theme-sm [&_button]:!bg-theme-surface [&_button]:!border-theme-border [&_button]:!text-theme-text-secondary [&_button:hover]:!bg-theme-hover"
        >
          <GraphExportButton
            defaultFilename="architecture-overview"
            title="Export architecture overview"
            onDownloadBlob={onDownloadBlob}
            describeNode={describeArchNode}
          />
          <Tooltip content={paused ? 'Resume live updates' : 'Pause live updates'} position="left">
            <button
              type="button"
              className={clsx('react-flow__controls-button', paused && '!text-amber-500')}
              onClick={onTogglePause}
            >
              {paused ? <Play className="w-3 h-3" /> : <Pause className="w-3 h-3" />}
            </button>
          </Tooltip>
        </Controls>
      </ReactFlow>
    </div>
  )
}

export function ArchitectureGraphSurface({
  visibleNodes,
  visibleEdges,
  domains,
  focusedDomainId,
  onFocusDomain,
  selectedNodeId,
  onSelectNode,
  onSelectEdge,
  externalHighlightedIds,
  lensOverlay,
  focusTarget,
  onFocusTargetConsumed,
  onDownloadBlob,
  paused,
  onTogglePause,
}: {
  visibleNodes: ArchNode[]
  visibleEdges: ArchEdge[]
  domains: ArchDomain[]
  focusedDomainId: string | null
  onFocusDomain: (id: string) => void
  selectedNodeId: string | null
  onSelectNode: (node: ArchNode | null) => void
  onSelectEdge: (edge: ArchEdge | null) => void
  externalHighlightedIds?: Set<string> | null
  lensOverlay?: ArchLensOverlay | null
  focusTarget?: { id?: string; domainId?: string; fitAll?: boolean; nonce: number } | null
  onFocusTargetConsumed?: (nonce: number) => void
  onDownloadBlob?: (blob: Blob, filename: string) => void
  paused: boolean
  onTogglePause: () => void
}) {
  const [nodes, setNodes, onNodesChange] = useNodesState<Node>([])
  const [edges, setEdges, onEdgesChange] = useEdgesState<Edge>([])
  const [hoveredId, setHoveredId] = useState<string | null>(null)
  const [layingOut, setLayingOut] = useState(false)
  const [layoutError, setLayoutError] = useState<string | null>(null)
  const [layoutRetry, setLayoutRetry] = useState(0)
  const [committedLayoutKey, setCommittedLayoutKey] = useState<string>('')
  const [autoZoomEnabled, setAutoZoomEnabled] = useState(true)
  const [expandedDomainIds, setExpandedDomainIds] = useState<Set<string>>(() => new Set())
  const [budgetCappedIds, setBudgetCappedIds] = useState<Set<string>>(() => new Set())
  const [zoomHudPct, setZoomHudPct] = useState<number>(100)
  const [domainGeoBase, setDomainGeoBase] = useState<DomainBoxGeometry[]>([])
  const [nodeToDomainId, setNodeToDomainId] = useState<Map<string, string>>(() => new Map())

  const { fitView, fitBounds, getViewport } = useReactFlow()
  const containerRef = useRef<HTMLDivElement>(null)
  // Semantic Level-of-Detail (LOD): only re-renders on crossing the zoom threshold.
  // Below 0.56x, secondary micro-badges & edge labels fade out cleanly with zero layout jump.
  const isMacroZoom = useStore((s) => s.transform[2] < MACRO_LOD_ZOOM)
  const layoutRunRef = useRef(0)
  const lastLayoutKeyRef = useRef<string>('')
  const lastFitScopeRef = useRef<string>('')
  const onFocusDomainRef = useRef(onFocusDomain)
  onFocusDomainRef.current = onFocusDomain
  const stableFocusDomain = useCallback((id: string) => onFocusDomainRef.current(id), [])
  const expandedIdsRef = useRef<Set<string>>(expandedDomainIds)
  expandedIdsRef.current = expandedDomainIds
  const budgetCappedRef = useRef<Set<string>>(budgetCappedIds)
  budgetCappedRef.current = budgetCappedIds
  const autoZoomRef = useRef(autoZoomEnabled)
  autoZoomRef.current = autoZoomEnabled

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
    const inv = Math.min(6, Math.max(1, 1 / Math.max(vp.zoom, 0.12)))
    containerRef.current?.style.setProperty('--arch-inv-zoom', inv.toFixed(3))

    const quantizedPct = Math.max(5, Math.round(vp.zoom * 20) * 5)
    setZoomHudPct((prev) => (prev === quantizedPct ? prev : quantizedPct))

    const geos = liveDomainGeoRef.current
    if (geos.length <= 1) return

    const rect = containerRef.current?.getBoundingClientRect()
    const res = computeExpandedDomains(
      geos,
      {
        x: vp.x,
        y: vp.y,
        zoom: vp.zoom,
        width: rect?.width ?? 0,
        height: rect?.height ?? 0,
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

  // Structural fingerprint: only re-run ELK when nodes/edges/domains actually change,
  // not on parent re-renders, hover, selection, or RPS ticks.
  const layoutKey = useMemo(() => {
    const nKey = visibleNodes.map((n) => `${n.id}:${n.layer}`).sort().join(',')
    const eKey = visibleEdges.map((e) => `${e.id}:${e.kind}`).sort().join(',')
    const dKey = domains.map((d) => `${d.id}:${[...d.nodeIds].sort().join('+')}`).sort().join(',')
    return `${focusedDomainId ?? ''}|${nKey}|${eKey}|${dKey}`
  }, [visibleNodes, visibleEdges, domains, focusedDomainId])

  // Compute ELK layout whenever graph structure changes
  useEffect(() => {
    if (lastLayoutKeyRef.current === layoutKey) {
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
      const showAllLabels = visibleEdges.length <= 10
      setEdges((prev) =>
        prev.flatMap((rfEdge) => {
          const fresh = edgeById.get(rfEdge.id)
          if (!fresh) return []
          const curData = rfEdge.data as { archEdge?: ArchEdge; fullLabel?: string } | undefined
          if (curData?.archEdge === fresh) return [rfEdge]
          const computedLabel = formatEdgeLabel(fresh)
          const isObs = fresh.kind === 'observed'
          const isInf = fresh.kind === 'inferred'
          const health = fresh.observed?.health
          const stroke =
            isObs && health === 'error'
              ? 'var(--color-error, #EF4444)'
              : isObs && health === 'warning'
                ? 'var(--color-warning, #F59E0B)'
                : isObs
                  ? 'var(--accent)'
                  : isInf
                    ? 'var(--text-tertiary)'
                    : 'var(--brand-500)'
          return [{
            ...rfEdge,
            label: showAllLabels && rfEdge.type !== 'default' ? computedLabel : undefined,
            markerEnd: fresh.directionUnknown
              ? undefined
              : { type: MarkerType.ArrowClosed, width: 13, height: 13, color: stroke },
            style: { ...rfEdge.style, stroke },
            data: { archEdge: fresh, fullLabel: computedLabel },
          }]
        }),
      )
      return
    }
    let cancelled = false
    const runId = ++layoutRunRef.current
    if (lastLayoutKeyRef.current === '') setLayingOut(true)
    setLayoutError(null)

    computeGroupedLayout(visibleNodes, visibleEdges, domains, focusedDomainId, stableFocusDomain)
      .then(({ rfNodes, rfEdges, domainGeometries, nodeToDomainId: n2d }) => {
        if (cancelled || runId !== layoutRunRef.current) return
        lastLayoutKeyRef.current = layoutKey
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
        if (lastFitScopeRef.current !== fitScope) {
          lastFitScopeRef.current = fitScope
          requestAnimationFrame(() => {
            fitView({ padding: 0.12, duration: 220, maxZoom: 1.15 })
            requestAnimationFrame(() => evaluateViewport(getViewport()))
          })
        } else {
          requestAnimationFrame(() => evaluateViewport(getViewport()))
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
    () => projectSemanticEdges(edges, visibleEdges, nodeToDomainId, expandedDomainIds, useSemanticZoom),
    [edges, visibleEdges, nodeToDomainId, expandedDomainIds, useSemanticZoom],
  )

  // Highlight connected neighborhood on hover, selection, or backbone rail hover.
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
    if (externalHighlightedIds && externalHighlightedIds.size > 0) {
      return externalHighlightedIds
    }
    if (!activeFocusId) return null
    const set = new Set<string>([activeFocusId])
    if (activeFocusId.startsWith('box:')) {
      for (const e of projectedEdges) {
        if (e.source === activeFocusId) set.add(e.target)
        if (e.target === activeFocusId) set.add(e.source)
      }
      return set
    }
    for (const e of visibleEdges) {
      if (e.source === activeFocusId) set.add(e.target)
      if (e.target === activeFocusId) set.add(e.source)
    }
    return set
  }, [activeFocusId, visibleEdges, projectedEdges, externalHighlightedIds])

  // Semantic-zoom node projection: collapsed domains mount ZERO child DOM nodes and
  // render their crisp zoom-compensated District Card with rolled-up Lens badges.
  const styledNodes = useMemo(() => {
    const out: Node[] = []
    for (const n of nodes) {
      if (n.type === 'domainBox') {
        const d = n.data as DomainContainerData
        const collapsed = useSemanticZoom && !expandedDomainIds.has(d.domain.id)
        const budgetCapped = collapsed && budgetCappedIds.has(d.domain.id)
        const lensRollup = collapsed ? computeDomainLensRollup(d.domain, lensOverlay) : undefined
        out.push({
          ...n,
          draggable: !collapsed,
          data: {
            ...d,
            collapsed,
            budgetCapped,
            lensRollup,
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
      if (n.type !== 'archComponent') {
        out.push(n)
        continue
      }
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
        out.push(n)
      } else {
        out.push({
          ...n,
          data: { ...d, dimmed, highlighted, selected, lensDeco },
        })
      }
    }
    return out
  }, [
    nodes,
    useSemanticZoom,
    expandedDomainIds,
    budgetCappedIds,
    neighborhood,
    activeFocusId,
    selectedNodeId,
    lensOverlay,
    stableZoomToDomain,
  ])

  const styledEdges = useMemo(() => {
    if (!activeFocusId) {
      if (!lensOverlay) {
        if (!isMacroZoom) return projectedEdges
        return projectedEdges.map((e) =>
          e.label && !e.id.startsWith('agg:') ? { ...e, label: undefined } : e,
        )
      }
      return projectedEdges.map((e) => {
        const deco = lensOverlay.edges.get(e.id)
        if (!deco) {
          return isMacroZoom && e.label && !e.id.startsWith('agg:') ? { ...e, label: undefined } : e
        }
        const stroke = deco.stroke ?? (e.style?.stroke as string | undefined)
        return {
          ...e,
          label: isMacroZoom ? undefined : (deco.label ?? e.label),
          markerEnd:
            e.markerEnd && typeof e.markerEnd === 'object' && stroke
              ? { ...e.markerEnd, color: stroke }
              : e.markerEnd,
          style: {
            ...e.style,
            ...(stroke ? { stroke } : {}),
            ...(deco.strokeWidth ? { strokeWidth: deco.strokeWidth } : {}),
            opacity: deco.dimmed ? 0.16 : 1,
          },
        }
      })
    }
    return projectedEdges.map((e) => {
      const touches = e.source === activeFocusId || e.target === activeFocusId
      const fullLabel = (e.data as { fullLabel?: string } | undefined)?.fullLabel
      const deco = lensOverlay?.edges.get(e.id)
      const stroke = touches ? (deco?.stroke ?? (e.style?.stroke as string | undefined)) : (e.style?.stroke as string | undefined)
      return {
        ...e,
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
  }, [projectedEdges, activeFocusId, isMacroZoom, lensOverlay])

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

  const expandedCount = useSemanticZoom ? expandedDomainIds.size : 0
  const totalDomainBoxes = liveDomainGeometries.length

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
      {useSemanticZoom && !layingOut && (
        <div className="absolute top-3 left-1/2 -translate-x-1/2 z-20 flex items-center gap-2 px-3 py-1.5 rounded-full border border-theme-border bg-theme-surface/95 backdrop-blur shadow-theme-md text-[11px]">
          <span className="inline-flex items-center gap-1.5 font-medium text-theme-text-primary tabular-nums">
            <ZoomIn className="w-3.5 h-3.5 text-skyhook-500 shrink-0" />
            {!autoZoomEnabled
              ? `All expanded · ${zoomHudPct}%`
              : expandedCount === 0
                ? `Cluster map · ${zoomHudPct}%`
                : expandedCount === totalDomainBoxes
                  ? `Detail view · ${zoomHudPct}%`
                  : `Exploring · ${zoomHudPct}% · ${expandedCount}/${totalDomainBoxes} groups`}
          </span>
          {autoZoomEnabled && expandedCount === 0 && (
            <span className="text-theme-text-tertiary hidden sm:inline">
              Scroll or click a group to zoom in
            </span>
          )}
          {expandedCount > 0 && (
            <Tooltip content="Zoom out to fit the whole cluster map" position="top">
              <button
                type="button"
                onClick={() => fitView({ padding: 0.12, duration: 380, maxZoom: 1.15 })}
                className="inline-flex items-center gap-1 px-2 py-0.5 rounded-full border border-theme-border bg-theme-well hover:bg-theme-hover text-theme-text-secondary hover:text-theme-text-primary transition-colors"
              >
                <Maximize2 className="w-3 h-3" />
                Fit map
              </button>
            </Tooltip>
          )}
          <Tooltip
            content={
              autoZoomEnabled
                ? 'Switch to static mode with all groups expanded'
                : 'Re-enable Google Maps style auto-expand on zoom'
            }
            position="top"
          >
            <button
              type="button"
              onClick={() => setAutoZoomEnabled((v) => !v)}
              className={clsx(
                'px-2 py-0.5 rounded-full border transition-colors font-medium',
                autoZoomEnabled
                  ? 'border-skyhook-500/45 bg-skyhook-500/12 text-accent-text hover:bg-skyhook-500/20'
                  : 'border-theme-border bg-theme-well text-theme-text-secondary hover:bg-theme-hover',
              )}
            >
              {autoZoomEnabled ? 'Auto-zoom: On' : 'Auto-zoom: Off'}
            </button>
          </Tooltip>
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
          onSelectNode(null)
          const ae = (edge.data as { archEdge?: ArchEdge } | undefined)?.archEdge ?? null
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
          className="!mb-14 !mr-2 !bg-theme-surface !border-theme-border !shadow-theme-sm [&_button]:!bg-theme-surface [&_button]:!border-theme-border [&_button]:!text-theme-text-secondary [&_button:hover]:!bg-theme-hover"
        >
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
              {paused ? <Play className="w-3 h-3" /> : <Pause className="w-3 h-3" />}
            </button>
          </Tooltip>
        </Controls>
      </ReactFlow>
    </div>
  )
}
