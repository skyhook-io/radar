import { memo, useCallback, useEffect, useId, useMemo, useRef, useState, type KeyboardEvent } from 'react'
import {
  ReactFlow,
  ReactFlowProvider,
  Background,
  BackgroundVariant,
  Controls,
  Handle,
  MarkerType,
  Position,
  useReactFlow,
  useStore,
  useViewport,
  type Edge,
  type Node,
  type NodeProps,
} from '@xyflow/react'
import '@xyflow/react/dist/style.css'
import { loadElk } from '../../utils/elk'
import { clsx } from 'clsx'
import { ChevronRight, Search, X } from 'lucide-react'
import {
  DURATION_NORMAL,
  Input,
  PaneLoader,
  StatusDot,
  TRANSITION_MENU,
  Tooltip,
  overlayExitMs,
  overlayTransitionStyle,
  prefersReducedMotion,
  toneTextClass,
  useAnimatedUnmount,
} from '@skyhook-io/k8s-ui'
import type { KargoStageView, KargoWarehouseView } from '../../api/kargo'
import { stageFailing, stageSummary, warehouseError, warehouseStatus } from './presentation'
import {
  GROUP_FAILING_NAMES,
  READABLE_ZOOM,
  buildPipelineGraph,
  firstViewport,
  foldGroupSummary,
  graphBounds,
  mapHeight,
  nextFailing,
  outOfViewLabel,
  stagesOutOfView,
  selectionRevealKey,
  foldedGroupsOf,
  groupOfStage,
  matchStages,
  nodeSize,
  stageNodeId,
  warehouseNodeId,
  type PipelineGraph,
  type PipelineNode,
} from './pipelineGraph'

const elkOptions = {
  'elk.algorithm': 'layered',
  'elk.direction': 'RIGHT',
  'elk.spacing.nodeNode': '24',
  'elk.layered.spacing.nodeNodeBetweenLayers': '72',
  'elk.layered.spacing.edgeNodeBetweenLayers': '24',
  'elk.edgeRouting': 'ORTHOGONAL',
  'elk.layered.nodePlacement.strategy': 'NETWORK_SIMPLEX',
  'elk.layered.crossingMinimization.strategy': 'LAYER_SWEEP',
  // Keeps stages in pipeline order within a column, so a refetch with the same shape draws the same map.
  'elk.layered.considerModelOrder.strategy': 'NODES_AND_EDGES',
}

const EDGE_COLOR = 'var(--edge-manages)'
// SVG marker attributes don't resolve CSS variables; this is the same color.
const EDGE_MARKER_COLOR = '#64748b'
const FLASH_MS = 1600
const FOCUS_ZOOM = 1

interface MapActions {
  openStage: (name: string) => void
  openWarehouse: (name: string) => void
  expandGroup: (groupId: string) => void
  openStageInGroup: (name: string) => void
}

type PipelineNodeData = { item: PipelineNode; highlighted: boolean; dimmed: boolean; actions: MapActions; warehousesUnread?: string }

/** Stages and Warehouses a cause picked out in Needs attention; the rest of the map dims. */
export interface MapSelection { id: string; stages: string[]; warehouses: string[] }
type PipelineFlowNode = Node<PipelineNodeData, 'pipeline'>

interface Layout {
  key: string
  graph: PipelineGraph
  positions: Map<string, { x: number; y: number }>
}

type FocusRequest = { kind: 'stage'; name: string } | { kind: 'group'; members: string[]; warehouses?: string[] }

export function PipelineMap(props: {
  project: string
  stages: KargoStageView[]
  warehouses: KargoWarehouseView[]
  /** Why the project's Warehouses aren't all on the page, when they aren't: a Warehouse without its object then reads as not shown, not as missing. */
  warehousesUnread?: string
  focusStage?: string
  selection?: MapSelection
  onOpenStage: (name: string) => void
  onOpenWarehouse: (name: string) => void
  onLayoutUnavailable: (unavailable: boolean) => void
}) {
  return (
    <ReactFlowProvider>
      <PipelineMapInner key={props.project} {...props} />
    </ReactFlowProvider>
  )
}

function PipelineMapInner({ project, stages, warehouses, warehousesUnread, focusStage, selection, onOpenStage, onOpenWarehouse, onLayoutUnavailable }: Parameters<typeof PipelineMap>[0]) {
  const { setCenter, fitBounds, setViewport } = useReactFlow()
  const frameRef = useRef<HTMLDivElement>(null)
  const [expanded, setExpanded] = useState<ReadonlySet<string>>(() => new Set())
  const graph = useMemo(() => buildPipelineGraph(stages, warehouses, expanded), [stages, warehouses, expanded])

  // A new layout input only when the structure changes; text changes keep the drawn positions.
  const [layoutInput, setLayoutInput] = useState<{ key: string; graph: PipelineGraph } | null>(null)
  if (layoutInput?.key !== graph.structureKey) setLayoutInput({ key: graph.structureKey, graph })

  const [layout, setLayout] = useState<Layout | null>(null)
  const [elkUnavailable, setElkUnavailable] = useState(false)

  useEffect(() => {
    if (!layoutInput) return
    let cancelled = false
    const { nodes, edges } = layoutInput.graph
    const elkGraph = {
      id: 'root',
      layoutOptions: elkOptions,
      children: nodes.map((n) => ({
        id: n.id,
        ...nodeSize(n),
        ...(n.kind === 'warehouse' ? { layoutOptions: { 'elk.layered.layering.layerConstraint': 'FIRST' } } : {}),
      })),
      edges: edges.map((e) => ({ id: e.id, sources: [e.source], targets: [e.target] })),
    }
    loadElk()
      .then((elk) => elk.layout(elkGraph))
      .then((result) => {
        if (cancelled) return
        const positions = new Map((result.children ?? []).map((c) => [c.id, { x: c.x ?? 0, y: c.y ?? 0 }]))
        setLayout({ key: layoutInput.key, graph: layoutInput.graph, positions })
        setElkUnavailable(false)
      })
      .catch((error: unknown) => {
        if (cancelled) return
        // A grid of unplaced cards would read as the pipeline's shape; the parent lists the stages instead.
        console.error('Pipeline layout failed:', error)
        setElkUnavailable(true)
      })
    return () => { cancelled = true }
  }, [layoutInput])

  // Unmounting clears the report: a remounted map starts over and says so itself.
  useEffect(() => {
    onLayoutUnavailable(elkUnavailable)
    return () => onLayoutUnavailable(false)
  }, [elkUnavailable, onLayoutUnavailable])

  const current = layout?.key === graph.structureKey
  const shown = layout ? (current ? graph : layout.graph) : null

  const [highlight, setHighlight] = useState<{ name: string } | null>(null)
  useEffect(() => {
    if (!highlight) return
    const timer = window.setTimeout(() => setHighlight(null), FLASH_MS)
    return () => window.clearTimeout(timer)
  }, [highlight])

  const [focusRequest, setFocusRequest] = useState<FocusRequest | null>(null)
  const handledFocus = useRef<FocusRequest | null>(null)
  useEffect(() => {
    if (!focusRequest || handledFocus.current === focusRequest || !layout || !current) return
    // One frame so React Flow has drawn the nodes the viewport moves to.
    const frame = requestAnimationFrame(() => {
      handledFocus.current = focusRequest
      const duration = prefersReducedMotion() ? 0 : DURATION_NORMAL
      if (focusRequest.kind === 'stage') {
        const id = stageNodeId(focusRequest.name)
        const pos = layout.positions.get(id)
        const node = layout.graph.nodes.find((n) => n.id === id)
        if (!pos || !node) return
        const size = nodeSize(node)
        setCenter(pos.x + size.width / 2, pos.y + size.height / 2, { zoom: FOCUS_ZOOM, duration })
        // The middle of a map that is partly below the window's edge is off screen.
        frameRef.current?.scrollIntoView({ block: 'nearest', behavior: duration ? 'smooth' : 'auto' })
        setHighlight({ name: focusRequest.name })
        return
      }
      const ids = [...focusRequest.members.map(stageNodeId), ...(focusRequest.warehouses ?? []).map(warehouseNodeId)]
      const boxes = ids.flatMap((id) => {
        const pos = layout.positions.get(id)
        const node = layout.graph.nodes.find((n) => n.id === id)
        return pos && node ? [{ ...pos, ...nodeSize(node) }] : []
      })
      if (boxes.length === 0) return
      const x = Math.min(...boxes.map((b) => b.x))
      const y = Math.min(...boxes.map((b) => b.y))
      const width = Math.max(...boxes.map((b) => b.x + b.width)) - x
      const height = Math.max(...boxes.map((b) => b.y + b.height)) - y
      fitBounds({ x, y, width, height }, { padding: 0.2, duration })
    })
    return () => cancelAnimationFrame(frame)
  }, [focusRequest, layout, current, setCenter, fitBounds])

  // The first view, once per mount: the graph's top-left corner at a readable
  // size. A plain fit shrinks a long pipeline until no card can be read, and
  // centering leaves a short one floating in an empty frame. Refetches never move it.
  const bounds = useMemo(() => (layout ? graphBounds(layout.graph.nodes, layout.positions) : undefined), [layout])
  const placedFirstView = useRef(false)
  useEffect(() => {
    if (placedFirstView.current || !bounds || focusRequest) return
    const frame = frameRef.current
    if (!frame) return
    const raf = requestAnimationFrame(() => {
      placedFirstView.current = true
      setViewport(firstViewport(bounds, { width: frame.clientWidth, height: frame.clientHeight }))
    })
    return () => cancelAnimationFrame(raf)
  }, [bounds, focusRequest, setViewport])

  const revealStage = useCallback((name: string) => {
    const group = groupOfStage(graph.groups, name)
    if (group && !expanded.has(group.id)) setExpanded((prev) => new Set(prev).add(group.id))
    setFocusRequest({ kind: 'stage', name })
  }, [graph.groups, expanded])

  // The stage search found, marked until another is picked or the search is cleared.
  const [found, setFound] = useState<string | null>(null)
  const findStage = useCallback((name: string) => {
    setFound(name)
    revealStage(name)
  }, [revealStage])

  // The found stage is revealed the way a chosen cause is: when it is picked, and again when a refetch
  // folds it into a fan-out. Folding by hand doesn't bring it back, so the fold sticks.
  const [handledFound, setHandledFound] = useState<string | null>(null)
  const foundKey = found ? selectionRevealKey(found, graph) : null
  if (found && foundKey !== handledFound) {
    setHandledFound(foundKey)
    const folded = foldedGroupsOf(graph.groups, expanded, [found])
    if (folded.length) setExpanded((prev) => { const next = new Set(prev); for (const g of folded) next.add(g.id); return next })
  } else if (!found && handledFound) {
    setHandledFound(null)
  }

  const focusKey = focusStage && stages.some((s) => s.name === focusStage) ? `${project}\u0000${focusStage}` : null
  const [handledFocusKey, setHandledFocusKey] = useState<string | null>(null)
  if (focusKey && focusStage && focusKey !== handledFocusKey) {
    setHandledFocusKey(focusKey)
    const group = groupOfStage(graph.groups, focusStage)
    if (group && !expanded.has(group.id)) setExpanded((prev) => new Set(prev).add(group.id))
    setFocusRequest({ kind: 'stage', name: focusStage })
  }

  // A newly chosen cause unfolds the fan-outs its stages are in and frames them. So does a refetch that
  // changes which stages fold together; folding by hand doesn't, so it sticks.
  const [handledSelection, setHandledSelection] = useState<string | null>(null)
  const selectionKey = selection ? selectionRevealKey(selection.id, graph) : null
  if (selection && selectionKey !== handledSelection) {
    setHandledSelection(selectionKey)
    const folded = foldedGroupsOf(graph.groups, expanded, selection.stages)
    if (folded.length) setExpanded((prev) => { const next = new Set(prev); for (const g of folded) next.add(g.id); return next })
    setFocusRequest({ kind: 'group', members: selection.stages, warehouses: selection.warehouses })
  } else if (!selection && handledSelection) {
    setHandledSelection(null)
  }

  const actions = useMemo<MapActions>(() => ({
    openStage: onOpenStage,
    openWarehouse: onOpenWarehouse,
    expandGroup: (groupId) => {
      const group = graph.groups.find((g) => g.id === groupId)
      if (!group) return
      setExpanded((prev) => new Set(prev).add(groupId))
      setFocusRequest({ kind: 'group', members: group.members })
    },
    openStageInGroup: (name) => {
      revealStage(name)
      onOpenStage(name)
    },
  }), [onOpenStage, onOpenWarehouse, graph.groups, revealStage])

  const nodes = useMemo<PipelineFlowNode[]>(
    () => (shown && layout ? pipelineFlowNodes(shown, layout.positions, { marked: [highlight?.name, found], selection, actions, warehousesUnread }) : []),
    [shown, layout, highlight, found, actions, selection, warehousesUnread],
  )

  const dimmedIds = useMemo(() => new Set(nodes.filter((n) => n.data.dimmed).map((n) => n.id)), [nodes])

  const edges = useMemo<Edge[]>(() => (shown?.edges ?? []).map((e) => ({
    id: e.id,
    source: e.source,
    target: e.target,
    type: 'smoothstep',
    markerEnd: { type: MarkerType.ArrowClosed, color: EDGE_MARKER_COLOR, width: 14, height: 14 },
    style: { stroke: EDGE_COLOR, strokeWidth: 1.5, opacity: dimmedIds.has(e.source) || dimmedIds.has(e.target) ? 0.25 : 1 },
  })), [shown, dimmedIds])

  const anyFolded = graph.groups.some((g) => !expanded.has(g.id))
  const toggleFolds = () => setExpanded(anyFolded ? new Set(graph.groups.map((g) => g.id)) : new Set())

  if (elkUnavailable) return null

  return (
    <div className="flex flex-col gap-2">
      <div className="flex flex-wrap items-center gap-2">
        <StageSearch stages={stages} onChoose={findStage} onClear={() => setFound(null)} />
        {graph.groups.length > 0 && (
          <button
            type="button"
            onClick={toggleFolds}
            className="rounded-lg border border-theme-border bg-theme-surface px-2.5 py-1.5 text-xs text-theme-text-secondary hover:bg-theme-hover hover:text-theme-text-primary"
          >
            {anyFolded ? 'Unfold all' : 'Fold large fan-outs'}
          </button>
        )}
        {layout && shown && <OutOfView nodes={shown.nodes} positions={layout.positions} only={selection?.stages} />}
      </div>
      <div ref={frameRef} style={{ height: mapHeight(bounds) }} className="relative max-h-[min(70vh,640px)] overflow-hidden rounded-xl border border-theme-border bg-theme-base">
        {layout ? (
          <PipelineCanvas nodes={nodes} edges={edges} />
        ) : (
          <PaneLoader label="Laying out the pipeline…" className="absolute inset-0" />
        )}
      </div>
    </div>
  )
}

/** The map's nodes as React Flow draws them, each at its laid-out position. */
export function pipelineFlowNodes(
  graph: PipelineGraph,
  positions: Layout['positions'],
  { marked, selection, actions, warehousesUnread }: { marked: (string | null | undefined)[]; selection?: MapSelection; actions: MapActions; warehousesUnread?: string },
): PipelineFlowNode[] {
  return graph.nodes.flatMap((item) => {
    const position = positions.get(item.id)
    if (!position) return []
    const size = nodeSize(item)
    return [{
      id: item.id,
      type: 'pipeline' as const,
      position,
      width: size.width,
      height: size.height,
      data: { item, highlighted: item.kind === 'stage' && marked.includes(item.stage.name), dimmed: isDimmed(item, selection), actions, warehousesUnread },
    }]
  })
}

/**
 * The canvas: pans and zooms, nodes stay where the layout put them. React Flow
 * turns pointer events off on nodes that can't be dragged or selected, so each
 * node's content turns them back on (PipelineNodeView).
 */
export function PipelineCanvas({ nodes, edges }: { nodes: PipelineFlowNode[]; edges: Edge[] }) {
  return (
    <ReactFlow
      nodes={nodes}
      edges={edges}
      nodeTypes={nodeTypes}
      nodesDraggable={false}
      nodesConnectable={false}
      nodesFocusable={false}
      edgesFocusable={false}
      elementsSelectable={false}
      zoomOnDoubleClick={false}
      fitViewOptions={{ padding: 0.1, maxZoom: 1 }}
      minZoom={0.15}
      maxZoom={1.5}
      proOptions={{ hideAttribution: true }}
    >
      <Background variant={BackgroundVariant.Dots} gap={20} size={1} className="opacity-40" />
      <Controls showInteractive={false} />
    </ReactFlow>
  )
}

/**
 * Says how many failing stages are outside the frame, so panning never hides
 * a failure, and centers the next one at a readable size: a long pipeline
 * can't be fitted whole at any size its cards can be read. With a cause
 * picked it counts and steps through that cause's stages only.
 */
function OutOfView({ nodes, positions, only }: { nodes: PipelineNode[]; positions: Layout['positions']; only?: string[] }) {
  const viewport = useViewport()
  const width = useStore((s) => s.width)
  const height = useStore((s) => s.height)
  const { setCenter } = useReactFlow()
  const out = width && height ? stagesOutOfView(nodes, positions, viewport, { width, height }, only) : []
  const count = out.reduce((n, o) => n + o.count, 0)
  if (count === 0) return null
  const next = nextFailing(out, { x: (width / 2 - viewport.x) / viewport.zoom, y: (height / 2 - viewport.y) / viewport.zoom })!
  return (
    <button
      type="button"
      onClick={() => setCenter(next.x, next.y, { zoom: Math.max(viewport.zoom, READABLE_ZOOM), duration: prefersReducedMotion() ? 0 : DURATION_NORMAL })}
      className="rounded-lg border border-theme-border bg-theme-surface px-2.5 py-1.5 text-xs hover:bg-theme-hover"
    >
      <span className={only ? 'text-theme-text-primary' : 'text-semantic-error'}>{outOfViewLabel(count, !!only)}</span>
      <span className="text-theme-text-secondary"> · Show next</span>
    </button>
  )
}

function isDimmed(item: PipelineNode, selection: MapSelection | undefined): boolean {
  if (!selection) return false
  if (item.kind === 'stage') return !selection.stages.includes(item.stage.name)
  if (item.kind === 'warehouse') return !selection.warehouses.includes(item.name)
  return !item.stages.some((s) => selection.stages.includes(s.name))
}

const HANDLE_CLASS = '!h-px !w-px !min-h-0 !min-w-0 !border-0 !bg-transparent'

function Handles() {
  return (
    <>
      <Handle type="target" position={Position.Left} isConnectable={false} className={HANDLE_CLASS} />
      <Handle type="source" position={Position.Right} isConnectable={false} className={HANDLE_CLASS} />
    </>
  )
}

const PipelineNodeView = memo(function PipelineNodeView({ data }: NodeProps<PipelineFlowNode>) {
  const { item, highlighted, dimmed, actions, warehousesUnread } = data
  return (
    <div className={clsx('pointer-events-auto h-full w-full transition-opacity', dimmed && 'opacity-30')}>
      <Handles />
      {item.kind === 'warehouse' && <WarehouseCard name={item.name} warehouse={item.warehouse} unread={warehousesUnread} onOpen={actions.openWarehouse} />}
      {item.kind === 'stage' && <StageCard stage={item.stage} highlighted={highlighted} onOpen={actions.openStage} />}
      {item.kind === 'group' && (
        <GroupCard
          label={item.group.label}
          stages={item.stages}
          onExpand={() => actions.expandGroup(item.group.id)}
          onOpenStage={actions.openStageInGroup}
        />
      )}
    </div>
  )
})

const nodeTypes = { pipeline: PipelineNodeView }

function WarehouseCard({ name, warehouse, unread, onOpen }: { name: string; warehouse?: KargoWarehouseView; unread?: string; onOpen: (name: string) => void }) {
  const status = warehouse ? warehouseStatus(warehouse) : undefined
  const error = warehouse ? warehouseError(warehouse) : undefined
  const tone = status?.level ?? 'unknown'
  // Without its object: either the project's Warehouses couldn't all be read, or no Warehouse has this name.
  const statusText = status?.text ?? (unread ? 'Status not shown' : 'Not found')
  const missing = unread ? `${unread}, so this warehouse’s status isn’t shown.` : `A stage takes versions from ${name}, but this project has no warehouse with that name.`
  const statusLine = (
    <span className={clsx('flex min-w-0 items-center gap-1.5 text-xs', toneTextClass(tone))}>
      <StatusDot tone={tone} />
      <span className="truncate">{statusText}</span>
    </span>
  )
  return (
    <button
      type="button"
      onClick={() => onOpen(name)}
      aria-label={`Warehouse ${name}: ${statusText}`}
      className="flex h-full w-full flex-col justify-center gap-0.5 rounded-lg border border-theme-border bg-theme-surface px-3 text-left shadow-theme-sm hover:bg-theme-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
    >
      <span className="truncate text-xs text-theme-text-tertiary">Warehouse</span>
      <span className="flex min-w-0 items-center justify-between gap-2">
        <span className="truncate text-sm font-medium text-theme-text-primary">{name}</span>
        {error ? <Tooltip content={error}>{statusLine}</Tooltip> : !warehouse ? <Tooltip content={missing}>{statusLine}</Tooltip> : statusLine}
      </span>
    </button>
  )
}

function stageVersion(stage: KargoStageView): string | undefined {
  if (stage.current.length === 0) return undefined
  return stage.current.map((f) => [f.alias, f.versions.join(', ')].filter(Boolean).join(' · ') || f.name.slice(0, 7)).join('; ')
}

function StageCard({ stage, highlighted, onOpen }: { stage: KargoStageView; highlighted: boolean; onOpen: (name: string) => void }) {
  const summary = stageSummary(stage)
  const failing = stageFailing(stage)
  const version = stageVersion(stage)
  const summaryLine = <span className={clsx('block truncate text-xs', toneTextClass(summary.tone))}>{summary.brief ?? summary.text}</span>
  return (
    <button
      type="button"
      onClick={() => onOpen(stage.name)}
      aria-label={`Stage ${stage.name}: ${summary.text}`}
      className={clsx(
        'flex h-full w-full flex-col justify-center gap-0.5 rounded-lg border border-theme-border bg-theme-surface px-3 text-left shadow-theme-sm hover:bg-theme-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent',
        failing && 'border-l-2 border-l-semantic-error',
        highlighted && 'ring-2 ring-accent',
      )}
    >
      <span className="flex min-w-0 items-center gap-2">
        <StatusDot tone={summary.tone} size="md" />
        <span className="truncate text-sm font-medium text-theme-text-primary">{stage.name}</span>
      </span>
      {version
        ? <span className="block truncate text-xs text-theme-text-secondary">{version}</span>
        : !stage.controlFlow && <span className="block truncate text-xs text-theme-text-tertiary">No version yet</span>}
      {summary.detail ? <Tooltip content={summary.full ?? summary.detail} wrapperClassName="block min-w-0">{summaryLine}</Tooltip> : summaryLine}
    </button>
  )
}

function GroupCard({ label, stages, onExpand, onOpenStage }: { label: string; stages: KargoStageView[]; onExpand: () => void; onOpenStage: (name: string) => void }) {
  const summary = foldGroupSummary(stages)
  const named = summary.failing.slice(0, GROUP_FAILING_NAMES)
  const more = summary.failing.length - named.length
  return (
    <div
      className={clsx(
        'flex h-full w-full flex-col gap-1 rounded-lg border border-theme-border bg-theme-surface px-3 py-2.5 shadow-theme-sm',
        summary.failing.length > 0 && 'border-l-2 border-l-semantic-error',
      )}
    >
      <button
        type="button"
        onClick={onExpand}
        aria-expanded={false}
        aria-label={`${label}. Show each stage`}
        className="flex min-w-0 items-center gap-2 rounded text-left hover:text-accent-text focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
      >
        <StatusDot tone={summary.tone} size="md" />
        <span className="truncate text-sm font-medium text-theme-text-primary">{label}</span>
        <ChevronRight className="ml-auto h-3.5 w-3.5 shrink-0 text-theme-text-tertiary" aria-hidden />
      </button>
      <div className="flex min-w-0 gap-x-1.5 overflow-hidden whitespace-nowrap text-xs">
        {summary.counts.map((c, i) => {
          const text = <span className={toneTextClass(c.tone)}>{c.label}</span>
          return (
            <span key={c.key} className="whitespace-nowrap">
              {i > 0 && <span className="mr-1.5 text-theme-text-tertiary" aria-hidden>·</span>}
              {c.detail ? <Tooltip content={c.detail}>{text}</Tooltip> : text}
            </span>
          )
        })}
      </div>
      {named.map((name) => (
        <button
          key={name}
          type="button"
          onClick={() => onOpenStage(name)}
          className="flex min-w-0 items-center gap-1.5 rounded text-left text-xs hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
        >
          <StatusDot tone="unhealthy" />
          <span className="truncate text-theme-text-primary">{name}</span>
        </button>
      ))}
      {more > 0 && (
        <button type="button" onClick={onExpand} className="text-left text-xs text-accent-text hover:underline">
          and {more} more failing
        </button>
      )}
    </div>
  )
}

function StageSearch({ stages, onChoose, onClear }: { stages: KargoStageView[]; onChoose: (name: string) => void; onClear: () => void }) {
  const [query, setQuery] = useState('')
  const [focused, setFocused] = useState(false)
  const [active, setActive] = useState(0)
  const inputRef = useRef<HTMLInputElement>(null)
  const listId = useId()
  const results = useMemo(() => matchStages(stages, query), [stages, query])
  const open = focused && query.trim() !== ''
  const { shouldRender, isOpen } = useAnimatedUnmount(open, overlayExitMs('menu'))
  const activeIndex = Math.min(active, Math.max(results.length - 1, 0))

  // An emptied box drops the mark on the stage it found.
  const setText = (text: string) => {
    setQuery(text)
    setActive(0)
    if (text === '') onClear()
  }

  const choose = (name: string) => {
    setQuery(name)
    setActive(0)
    inputRef.current?.blur()
    onChoose(name)
  }

  const onKeyDown = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'Escape') {
      if (query) setText('')
      else inputRef.current?.blur()
      return
    }
    if (results.length === 0) return
    if (e.key === 'ArrowDown') {
      e.preventDefault()
      setActive(Math.min(activeIndex + 1, results.length - 1))
    } else if (e.key === 'ArrowUp') {
      e.preventDefault()
      setActive(Math.max(activeIndex - 1, 0))
    } else if (e.key === 'Enter') {
      e.preventDefault()
      choose(results[activeIndex].name)
    }
  }

  return (
    <div className="relative w-72">
      <Search className="pointer-events-none absolute left-2.5 top-1/2 h-4 w-4 -translate-y-1/2 text-theme-text-tertiary" aria-hidden />
      <Input
        ref={inputRef}
        role="combobox"
        aria-label="Find a stage"
        aria-expanded={open}
        aria-controls={listId}
        aria-autocomplete="list"
        aria-activedescendant={open && results.length > 0 ? `${listId}-${activeIndex}` : undefined}
        value={query}
        placeholder="Find a stage"
        onChange={(e) => setText(e.target.value)}
        onFocus={() => setFocused(true)}
        onBlur={() => setFocused(false)}
        onKeyDown={onKeyDown}
        className="w-full rounded-lg border border-theme-border bg-theme-elevated py-1.5 pl-8 pr-7 text-sm text-theme-text-primary placeholder:text-theme-text-tertiary focus:border-accent focus:outline-none"
      />
      {query && (
        <button
          type="button"
          aria-label="Clear search"
          onMouseDown={(e) => e.preventDefault()}
          onClick={() => setText('')}
          className="absolute right-2 top-1/2 -translate-y-1/2 text-theme-text-tertiary hover:text-theme-text-primary"
        >
          <X className="h-3.5 w-3.5" />
        </button>
      )}
      {shouldRender && (
        <div
          id={listId}
          role="listbox"
          inert={!open || undefined}
          className={clsx(
            'absolute left-0 top-full z-20 mt-1 max-h-72 w-[22rem] origin-top-left overflow-y-auto rounded-lg border border-theme-border bg-theme-surface py-1 shadow-theme-lg',
            TRANSITION_MENU,
            isOpen ? 'scale-100 opacity-100' : 'scale-[0.97] opacity-0',
            !open && 'pointer-events-none',
          )}
          style={overlayTransitionStyle(isOpen, 'menu')}
        >
          {results.length === 0 && <div className="px-3 py-2 text-sm text-theme-text-tertiary">No stage matches “{query.trim()}”</div>}
          {results.map((s, i) => {
            const summary = stageSummary(s)
            return (
              <div
                key={s.name}
                id={`${listId}-${i}`}
                role="option"
                aria-selected={i === activeIndex}
                onMouseDown={(e) => e.preventDefault()}
                onMouseEnter={() => setActive(i)}
                onClick={() => choose(s.name)}
                className={clsx('flex cursor-pointer items-center gap-2 px-3 py-1.5', i === activeIndex && 'bg-theme-hover')}
              >
                <StatusDot tone={summary.tone} />
                <span className="truncate text-sm text-theme-text-primary">{s.name}</span>
                <span className={clsx('ml-auto shrink-0 truncate text-xs', toneTextClass(summary.tone))}>{summary.text}</span>
              </div>
            )
          })}
        </div>
      )}
    </div>
  )
}
