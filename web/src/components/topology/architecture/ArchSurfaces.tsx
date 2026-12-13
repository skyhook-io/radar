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
import { ChevronRight, Pause, Play } from 'lucide-react'
import { GraphExportButton, PaneLoader, Tooltip } from '@skyhook-io/k8s-ui'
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
  type SystemDomainNodeData,
} from './ArchNodes'
import { computeGroupedLayout, computeSystemMapLayout } from './archLayout'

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
    const dIds = domains.map((d) => `${d.id}:${d.nodeIds.length}`).sort().join(',')
    const bIds = backboneNodes.map((n) => n.id).sort().join(',')
    const xIds = externalNodes.map((n) => n.id).sort().join(',')
    const eIds = domainEdges.map((e) => `${e.source}->${e.target}`).sort().join(',')
    return `${dIds}|${bIds}|${xIds}|${eIds}`
  }, [domains, domainEdges, backboneNodes, externalNodes])

  useEffect(() => {
    if (lastLayoutKeyRef.current === layoutKey && layoutRetry === 0) {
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
        prev.map((rfEdge) => {
          const fresh = deById.get(rfEdge.id)
          if (!fresh) return rfEdge
          const isObs = (fresh.observedCount ?? 0) > 0
          const stroke =
            fresh.health === 'error'
              ? 'var(--status-error, #EF4444)'
              : fresh.health === 'warning'
                ? 'var(--status-warning, #F59E0B)'
                : isObs
                  ? 'var(--accent)'
                  : 'var(--text-tertiary)'
          const labelParts = [`${fresh.linkCount} ${fresh.linkCount === 1 ? 'link' : 'links'}`]
          if (fresh.protocols && fresh.protocols.length > 0) labelParts.push(fresh.protocols.slice(0, 2).join('/'))
          return {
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
          }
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
        proOptions={{ hideAttribution: true }}
        className="bg-theme-base"
      >
        <Background gap={22} size={1} color="var(--border-default)" />
        <Controls
          position="bottom-right"
          className="!mb-14 !mr-2 !bg-theme-surface !border-theme-border !shadow-theme-sm [&>button]:!bg-theme-surface [&>button]:!border-theme-border [&>button]:!text-theme-text-secondary [&>button:hover]:!bg-theme-hover"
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
  focusTarget?: { id: string; nonce: number } | null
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
  const { fitView } = useReactFlow()
  // Semantic Level-of-Detail (LOD): only re-renders on crossing the zoom threshold.
  // Below 0.56x, secondary micro-badges & edge labels fade out cleanly with zero layout jump.
  const isMacroZoom = useStore((s) => s.transform[2] < MACRO_LOD_ZOOM)
  const layoutRunRef = useRef(0)
  const lastLayoutKeyRef = useRef<string>('')
  const lastFitScopeRef = useRef<string>('')
  const onFocusDomainRef = useRef(onFocusDomain)
  onFocusDomainRef.current = onFocusDomain
  const stableFocusDomain = useCallback((id: string) => onFocusDomainRef.current(id), [])

  // Structural fingerprint: only re-run ELK when nodes/edges/domains actually change,
  // not on parent re-renders, hover, selection, or RPS ticks.
  const layoutKey = useMemo(() => {
    const nKey = visibleNodes.map((n) => `${n.id}:${n.layer}`).sort().join(',')
    const eKey = visibleEdges.map((e) => `${e.source}->${e.target}`).sort().join(',')
    const dKey = domains.map((d) => `${d.id}:${d.nodeIds.length}`).sort().join(',')
    return `${focusedDomainId ?? ''}|${nKey}|${eKey}|${dKey}`
  }, [visibleNodes, visibleEdges, domains, focusedDomainId])

  // Compute ELK layout whenever graph structure changes
  useEffect(() => {
    if (lastLayoutKeyRef.current === layoutKey && layoutRetry === 0) {
      // Structure unchanged: refresh node AND edge data (status/replicas/metrics/labels) in place
      // without flashing or re-running ELK.
      const byId = new Map(visibleNodes.map((n) => [n.id, n]))
      setNodes((prev) =>
        prev.map((n) => {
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
        prev.map((rfEdge) => {
          const fresh = edgeById.get(rfEdge.id)
          if (!fresh) return rfEdge
          const curData = rfEdge.data as { archEdge?: ArchEdge; fullLabel?: string } | undefined
          if (curData?.archEdge === fresh) return rfEdge
          const computedLabel = formatEdgeLabel(fresh)
          const isObs = fresh.kind === 'observed'
          const isInf = fresh.kind === 'inferred'
          const health = fresh.observed?.health
          const stroke =
            isObs && health === 'error'
              ? 'var(--status-error, #EF4444)'
              : isObs && health === 'warning'
                ? 'var(--status-warning, #F59E0B)'
                : isObs
                  ? 'var(--accent)'
                  : isInf
                    ? 'var(--text-tertiary)'
                    : 'var(--brand-500)'
          return {
            ...rfEdge,
            label: showAllLabels && rfEdge.type !== 'default' ? computedLabel : undefined,
            markerEnd: fresh.directionUnknown
              ? undefined
              : { type: MarkerType.ArrowClosed, width: 13, height: 13, color: stroke },
            style: { ...rfEdge.style, stroke },
            data: { archEdge: fresh, fullLabel: computedLabel },
          }
        }),
      )
      return
    }
    let cancelled = false
    const runId = ++layoutRunRef.current
    if (lastLayoutKeyRef.current === '') setLayingOut(true)
    setLayoutError(null)

    computeGroupedLayout(visibleNodes, visibleEdges, domains, focusedDomainId, stableFocusDomain)
      .then(({ rfNodes, rfEdges }) => {
        if (cancelled || runId !== layoutRunRef.current) return
        lastLayoutKeyRef.current = layoutKey
        setNodes(rfNodes)
        setEdges(rfEdges)
        setLayingOut(false)
        // Fit viewport on initial render or when focused domain switches, but preserve
        // user pan/zoom across live background refreshes of the same scope.
        const fitScope = `${focusedDomainId ?? '__all__'}|${rfNodes.length > 0 ? 'nonempty' : 'empty'}`
        if (lastFitScopeRef.current !== fitScope) {
          lastFitScopeRef.current = fitScope
          requestAnimationFrame(() => {
            fitView({ padding: 0.16, duration: 220, maxZoom: 1.15 })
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
  }, [layoutKey, layoutRetry, visibleNodes, visibleEdges, stableFocusDomain, setNodes, setEdges, fitView])

  // Highlight connected neighborhood on hover, selection, or backbone rail hover
  const activeFocusId = hoveredId ?? selectedNodeId
  const neighborhood = useMemo(() => {
    if (externalHighlightedIds && externalHighlightedIds.size > 0) {
      return externalHighlightedIds
    }
    if (!activeFocusId) return null
    const set = new Set<string>([activeFocusId])
    for (const e of visibleEdges) {
      if (e.source === activeFocusId) set.add(e.target)
      if (e.target === activeFocusId) set.add(e.source)
    }
    return set
  }, [activeFocusId, visibleEdges, externalHighlightedIds])

  const styledNodes = useMemo(() => {
    return nodes.map((n) => {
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
      return {
        ...n,
        data: { ...d, dimmed, highlighted, selected, lensDeco },
      }
    })
  }, [nodes, neighborhood, activeFocusId, selectedNodeId, lensOverlay])

  const styledEdges = useMemo(() => {
    if (!activeFocusId) {
      if (!lensOverlay) {
        if (!isMacroZoom) return edges
        return edges.map((e) => (e.label ? { ...e, label: undefined } : e))
      }
      return edges.map((e) => {
        const deco = lensOverlay.edges.get(e.id)
        if (!deco) {
          return isMacroZoom && e.label ? { ...e, label: undefined } : e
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
    return edges.map((e) => {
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
  }, [edges, activeFocusId, isMacroZoom, lensOverlay])

  // Pan & zoom smoothly to a node chosen via TopologySearch — consumed ONCE per search
  // selection so later background refreshes never hijack the user's viewport.
  const consumedFocusNonceRef = useRef<number>(0)
  useEffect(() => {
    if (!focusTarget || focusTarget.nonce === consumedFocusNonceRef.current) return
    const targetExists = nodes.some((n) => n.id === focusTarget.id)
    if (!targetExists) return
    consumedFocusNonceRef.current = focusTarget.nonce
    requestAnimationFrame(() => {
      fitView({ nodes: [{ id: focusTarget.id }], padding: 0.65, maxZoom: 1.15, duration: 350 })
    })
  }, [focusTarget, nodes, fitView])

  return (
    <div className={clsx('relative flex-1 w-full h-full', isMacroZoom && 'arch-macro-lod')}>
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
        onNodeMouseEnter={(_, node) => {
          if (node.type === 'archComponent') setHoveredId(node.id)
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
        minZoom={0.15}
        maxZoom={1.8}
        proOptions={{ hideAttribution: true }}
        className="bg-theme-base"
      >
        <Background gap={22} size={1} color="var(--border-default)" />
        <Controls
          position="bottom-right"
          className="!mb-14 !mr-2 !bg-theme-surface !border-theme-border !shadow-theme-sm [&>button]:!bg-theme-surface [&>button]:!border-theme-border [&>button]:!text-theme-text-secondary [&>button:hover]:!bg-theme-hover"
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
