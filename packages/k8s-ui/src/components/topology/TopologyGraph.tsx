import { type ReactNode, useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  ReactFlow,
  ReactFlowProvider,
  Background,
  Panel,
  useNodesState,
  useEdgesState,
  useReactFlow,
  useOnViewportChange,
  useNodes,
  type Node,
  type Edge,
  type NodeTypes,
  type EdgeTypes,
  type NodeChange,
  type Viewport,
  type FitViewOptions,
  BackgroundVariant,
  MarkerType,
} from '@xyflow/react'
import '@xyflow/react/dist/style.css'

import { AlertTriangle, ChevronsDownUp, ChevronsUpDown, Info, Layers, LayoutGrid, Maximize, Minus, Pause, Play, Plus, RotateCw, Shield } from 'lucide-react'
import { PaneLoader } from '../ui/PaneLoader'
import { Collapse, CollapseChevron, useDisclosure } from '../ui/Collapse'
import { TopologyOverlayBar } from './TopologyOverlayBar'
import { HorizontalWheelPan } from './HorizontalWheelPan'
import { Tooltip } from '../ui/Tooltip'
import { GraphExportButton } from './GraphExportButton'
import { describeTopologyNode } from './topology-export'
import { useRegisterShortcuts } from '../../hooks/useKeyboardShortcuts'

import { baseSubtitle, K8sResourceNode } from './K8sResourceNode'
import { GroupNode } from './GroupNode'
import { splitInternetByGroup } from './internet-groups'
import { NEUTRAL_OWNER, type WorkloadFocus } from '../../utils/workload-colors'
import { ownershipOf } from '../../utils/topology-neighborhood'
import { buildHierarchicalElkGraph, applyHierarchicalLayout, computeGroupHealth, getGroupKey, isGroupEffectivelyCollapsed, acquireLayoutWorker, releaseLayoutWorker, type GroupDisplayLevel, type EdgeRoute } from './layout'
import { ElkRoutedEdge } from './ElkRoutedEdge'
import { placementOverlaps, pickEdgeRoutes } from './layout-continuity'
import type { Topology, TopologyNode, TopologyEdge, ViewMode, GroupingMode, HealthStatus } from '../../types'
import { pluralize } from '../../utils/pluralize'
import { foldHash } from '../../utils/structure-hash'
import { nodeActivity, nodeChanging } from '../../utils/node-activity'
import { recordLayoutDuration, recordLayoutSkipped, recordStructureKeyDuration } from '../../perf'

// Edge colors by type
const EDGE_COLORS = {
  'routes-to': '#22c55e',  // Green for traffic flow
  'exposes': '#3b82f6',    // Blue for service exposure
  'manages': '#64748b',    // Gray for management relationships
  'configures': '#f59e0b', // Amber for config
  'uses': '#ec4899',       // Pink: autoscalers, mounted claims, dependencies
  'protects': '#8b5cf6',   // Violet for policies and disruption budgets
  'references': '#14b8a6', // Teal: links the org's relationship rules declare
} as const

function getEdgeColor(type: string, isTrafficView: boolean): string {
  if (isTrafficView) {
    // In traffic view, use green for all edges
    return '#22c55e'
  }
  return EDGE_COLORS[type as keyof typeof EDGE_COLORS] || '#64748b'
}

// Human-readable edge legend for the resources view (traffic view is all-green).
const EDGE_LEGEND: { label: string; color: string; dashed?: boolean }[] = [
  { label: 'manages', color: EDGE_COLORS['manages'] },
  { label: 'exposes', color: EDGE_COLORS['exposes'] },
  { label: 'configures', color: EDGE_COLORS['configures'] },
  { label: 'uses', color: EDGE_COLORS['uses'] },
  { label: 'protects', color: EDGE_COLORS['protects'] },
  { label: 'routes to', color: EDGE_COLORS['routes-to'] },
  { label: 'references', color: EDGE_COLORS['references'], dashed: true },
]

// Memoized edge style cache to avoid creating new objects on every render
const edgeStyleCache = new Map<string, React.CSSProperties>()

function getEdgeStyle(type: string, isTrafficView: boolean, isTrafficEdge: boolean, animated: boolean, partial: boolean, isRolloutTrafficEdge: boolean): React.CSSProperties {
  const cacheKey = `${type}-${isTrafficView}-${isTrafficEdge}-${animated}-${partial}-${isRolloutTrafficEdge}`
  let style = edgeStyleCache.get(cacheKey)
  if (!style) {
    const edgeColor = getEdgeColor(type, isTrafficView)
    const dashed = (isTrafficView && isTrafficEdge && animated) || (isRolloutTrafficEdge && animated)
    style = {
      stroke: edgeColor,
      strokeWidth: isTrafficView ? 2 : 1.5,
      // A rule's link is declared by the org, not observed: dotted, so it
      // reads apart from the solid lines Radar derives itself.
      strokeDasharray: partial ? '6 3' : dashed ? '5 5' : type === 'references' ? '2 3' : undefined,
    }
    edgeStyleCache.set(cacheKey, style)
  }
  return style
}

// A Rollout canary/stable (weighted) or blue-green active/preview Service
// edge — set server-side via a fixed label vocabulary (pkg/topology
// builder.go's "Check Rollouts" block). These carry a live traffic split
// worth animating even outside the separate Network Flow view, since that
// view doesn't build Rollout nodes/edges at all — this is the only place
// they render.
function isRolloutTrafficEdgeLabel(label: TopologyEdge['label']): boolean {
  return typeof label === 'string' && (label === 'Active' || label === 'Preview' || label.startsWith('Canary') || label.startsWith('Stable'))
}

// Reachability outcome → edge color/dash, set by the Reachability view via
// TopologyEdge.reachOutcome (distinct from policyEffect, a NetworkPolicy concept).
// Honest + DISTINCT: "blocked" (a CONSEQUENCE - downstream of a real break) is a gray
// DASH; "not-tested" (ABSENCE of probe data) is a lighter DOTTED line. Neither is ever
// a flowing/green edge that implies traffic crosses a break.
const REACH_COLORS: Record<string, string> = {
  verified: '#22c55e',
  reached: '#22c55e',
  unreachable: '#ef4444',
  blocked: '#94a3b8',
  'not-tested': '#cbd5e1',
}
const REACH_DASH: Record<string, string | undefined> = {
  reached: '5 4', // dashed green - reached, but only via the proxy (not real-traffic verified)
  blocked: '6 3', // dashed gray - a consequence of an upstream break
  'not-tested': '2 4', // dotted - we have no probe data, not a failure
}
function reachEdgeStyle(o: string): React.CSSProperties {
  return {
    stroke: REACH_COLORS[o] || '#94a3b8',
    strokeWidth: 2,
    strokeDasharray: REACH_DASH[o],
  }
}

// What an ownership edge's motion depends on, kept on the edge so a change in
// what its source's controller is doing restyles it in place, without a layout.
type ManagesEdgeMotion = {
  managesMotion: true
  // The resources the edge stands for: one, or several when a collapsed group
  // folds their edges into one.
  sourceIds: string[]
  animations: boolean
  isTrafficView: boolean
  isRolloutTrafficEdge: boolean
  carriesChange: boolean
} & Record<string, unknown>

function managesEdgeLook(m: ManagesEdgeMotion, carriesChange: boolean): Pick<Edge, 'animated' | 'style'> {
  const animated = m.animations && (m.isRolloutTrafficEdge || carriesChange)
  // A changing ownership edge dashes like a rollout traffic edge.
  return { animated, style: getEdgeStyle('manages', m.isTrafficView, false, animated, false, m.isRolloutTrafficEdge || carriesChange) }
}

// activitySignature is everything about a node's activity that its card, its
// group's counts or its edges show, clock included: two payloads that differ
// only in a renewed request's deadline or a pass's start differ here.
function activitySignature(data: unknown, now: number): string {
  const d = data as Record<string, unknown> | undefined
  const activity = nodeActivity(d, now)
  return activity ? JSON.stringify([activity.kind, d?.rollout, d?.awaiting, d?.inFlight]) : ''
}

// Threshold for disabling edge animations (performance optimization)
const EDGE_ANIMATION_THRESHOLD = 200

// Auto-collapse all namespace groups when cluster has more than this many namespaces
const LARGE_CLUSTER_NS_THRESHOLD = 5

// refreshManagesEdges restyles the ownership edges whose resources started or
// stopped carrying a change; the same array when none did.
export function refreshManagesEdges(edges: Edge[], changingIds: Set<string>): Edge[] {
  let changed = false
  const next = edges.map(edge => {
    const motion = edge.data as ManagesEdgeMotion | undefined
    if (!motion?.managesMotion) return edge
    const carriesChange = motion.sourceIds.some(id => changingIds.has(id))
    if (carriesChange === motion.carriesChange) return edge
    changed = true
    return { ...edge, ...managesEdgeLook(motion, carriesChange), data: { ...motion, carriesChange } }
  })
  return changed ? next : edges
}

// refreshGroupActivity updates collapsed groups' health and their in-progress
// and waiting counts (a rollout that stops moving because it failed must not
// leave its group reading idle and healthy), and the cards whose payload
// changed; the same array when nothing did.
export function refreshGroupActivity(nodes: Node[], byId: Map<string, TopologyNode>, groupMap: Map<string, string[]>, groupPrefix: string): Node[] {
  let changed = false
  const next = nodes.map(node => {
    if (node.type === 'group' && node.id.startsWith(groupPrefix)) {
      const members = groupMap.get(node.id.slice(groupPrefix.length))
      if (!members) return node
      const health = computeGroupHealth(members, byId)
      const data = node.data as Partial<typeof health>
      if (data.changingCount === health.changingCount && data.awaitingCount === health.awaitingCount && data.blockedCount === health.blockedCount &&
        data.worstStatus === health.worstStatus && data.unhealthyCount === health.unhealthyCount) return node
      changed = true
      return { ...node, data: { ...node.data, ...health } }
    }
    // The whole payload, not only its activity: a layout that lands late can
    // have painted an older one over a newer status.
    const wn = byId.get(node.id)
    if (!wn || (node.data?.nodeData === wn.data && node.data?.status === wn.status)) return node
    changed = true
    return { ...node, data: { ...node.data, status: wn.status, nodeData: wn.data } }
  })
  return changed ? next : nodes
}

// Build edges, handling collapsed groups
export function buildEdges(
  topologyEdges: TopologyEdge[],
  collapsedGroups: Set<string>,
  groupMap: Map<string, string[]>,
  groupingMode: GroupingMode,
  isTrafficView: boolean,
  nodeToGroup?: Map<string, string>,
  nodeCount?: number,
  groupLevels?: Map<string, GroupDisplayLevel>,
  smartDefaultActive = false,
  nodes?: TopologyNode[],
  edgeRoutes?: Map<string, EdgeRoute>,
): Edge[] {
  const edges: Edge[] = []
  const seenEdgeIds = new Set<string>() // O(1) duplicate detection
  const managesEdgeById = new Map<string, Edge>()

  // Disable animations for large graphs (performance optimization)
  const enableAnimations = (nodeCount ?? 0) < EDGE_ANIMATION_THRESHOLD

  // Build reverse lookup if not provided
  const nodeGroupMap = nodeToGroup || new Map<string, string>()
  if (!nodeToGroup) {
    for (const [groupKey, memberIds] of groupMap) {
      const groupId = `group-${groupingMode}-${groupKey}`
      for (const nodeId of memberIds) {
        nodeGroupMap.set(nodeId, groupId)
      }
    }
  }

  // nodeId -> trafficRole, so a Rollout->ReplicaSet or ReplicaSet/Rollout->Pod
  // ownership edge can animate too when it leads to a canary/stable/active/
  // preview node - the "active DAG" should read as a continuous path from the
  // Service all the way down to the pods actually serving that role, not stop
  // at the Rollout.
  const nodeTrafficRoleById = new Map<string, string>()
  // Nodes whose controller is changing them now: their ownership edges carry
  // the change (a rollout through its ReplicaSets and Pods, a GitOps pass to
  // what it applies).
  const changingIds = new Set<string>()
  const now = Date.now()
  if (nodes) {
    for (const n of nodes) {
      const role = (n.data as Record<string, unknown> | undefined)?.trafficRole
      if (typeof role === 'string' && role) {
        nodeTrafficRoleById.set(n.id, role)
      }
      if (nodeChanging(n.data as Record<string, unknown> | undefined, now)) changingIds.add(n.id)
    }
  }

  for (const edge of topologyEdges) {
    let source = edge.source
    let target = edge.target

    // If source is in a collapsed group, point to the group instead. Same
    // predicate as ELK node placement (isGroupEffectivelyCollapsed) so a
    // rendered edge never references a member hidden inside a chip.
    const sourceGroup = nodeGroupMap.get(source)
    if (sourceGroup && isGroupEffectivelyCollapsed(sourceGroup, collapsedGroups, groupLevels, smartDefaultActive)) {
      source = sourceGroup
    }

    // If target is in a collapsed group, point to the group instead
    const targetGroup = nodeGroupMap.get(target)
    if (targetGroup && isGroupEffectivelyCollapsed(targetGroup, collapsedGroups, groupLevels, smartDefaultActive)) {
      target = targetGroup
    }

    // Skip self-loops (both ends in same collapsed group)
    if (source === target) continue

    // Skip duplicate edges (O(1) with Set). Include the reachability outcome and
    // label in the key: two route edges between the same source/target/type but
    // with different outcomes (one verified, one unreachable) are DISTINCT routes -
    // collapsing them would drop the failing route from the diagram.
    const edgeId = `${source}-${target}-${edge.type}${edge.partial ? '-partial' : ''}${edge.reachOutcome ? `-${edge.reachOutcome}` : ''}${edge.label ? `-${edge.label}` : ''}`
    if (seenEdgeIds.has(edgeId)) {
      // A folded ownership edge carries a change if any resource behind it does.
      const folded = managesEdgeById.get(edgeId)
      const motion = folded?.data as ManagesEdgeMotion | undefined
      if (folded && motion && edge.type === 'manages') {
        motion.sourceIds.push(edge.source)
        if (!motion.carriesChange && changingIds.has(edge.source)) {
          motion.carriesChange = true
          Object.assign(folded, managesEdgeLook(motion, true))
        }
      }
      continue
    }
    seenEdgeIds.add(edgeId)

    const reach = edge.reachOutcome
    const edgeColor = reach ? (REACH_COLORS[reach] || '#94a3b8') : getEdgeColor(edge.type, isTrafficView)
    const isTrafficEdge = edge.type === 'routes-to' || edge.type === 'exposes'
    // Exposes: detected via the fixed label vocabulary (Canary/Stable/Active/
    // Preview) set server-side on Service->Rollout edges. Manages: the SAME
    // path continued down through Rollout->ReplicaSet and ReplicaSet/Rollout->
    // Pod ownership edges, detected via the target node's own trafficRole
    // (also set server-side) rather than a label, since an ownership edge
    // carries no label today and doesn't need one just for this.
    const isRolloutTrafficEdge =
      (edge.type === 'exposes' && isRolloutTrafficEdgeLabel(edge.label)) ||
      (edge.type === 'manages' && nodeTrafficRoleById.has(edge.target))
    // A reachability edge never animates (a dashed "blocked" must not look like flow).
    // Rollout canary/stable/active/preview edges animate regardless of view mode —
    // they only exist in the resources-view topology, so gating on isTrafficView
    // (the separate Network Flow view) would mean they never animate at all.
    const carriesChange = edge.type === 'manages' && changingIds.has(edge.source)
    const animated = enableAnimations && !reach && !edge.partial && (
      (isTrafficView && isTrafficEdge) || isRolloutTrafficEdge || carriesChange
    )
    const managesMotion: ManagesEdgeMotion | undefined = edge.type === 'manages' && !reach && !edge.partial
      ? { managesMotion: true, sourceIds: [edge.source], animations: enableAnimations, isTrafficView, isRolloutTrafficEdge, carriesChange }
      : undefined

    // An edge between two drawn nodes follows the route laid out around the
    // nodes; one redirected to a collapsed group has none and keeps the step
    // path.
    const route = source === edge.source && target === edge.target ? edgeRoutes?.get(edge.id) : undefined

    edges.push({
      id: edgeId,
      source,
      target,
      type: route ? 'elkRouted' : 'smoothstep',
      ...(route || managesMotion ? { data: { ...managesMotion, ...(route ? { route } : {}) } } : {}),
      animated,
      // labelTitle (declared route when the label shows an overridden tested
      // path) renders as a native SVG <title> tooltip inside React Flow's edge
      // text - keeps the declared path available without overwriting the label.
      label: edge.labelTitle
        ? (<>{edge.label}<title>{edge.labelTitle}</title></>)
        : (edge.label || undefined),
      markerEnd: {
        type: MarkerType.ArrowClosed,
        color: edgeColor,
        width: 12,
        height: 12,
      },
      style: reach ? reachEdgeStyle(reach) : managesMotion ? managesEdgeLook(managesMotion, carriesChange).style : getEdgeStyle(edge.type, isTrafficView, isTrafficEdge, animated, edge.partial === true, isRolloutTrafficEdge),
    })
    if (managesMotion) managesEdgeById.set(edgeId, edges[edges.length - 1])
  }

  return edges
}

const edgeTypes: EdgeTypes = { elkRouted: ElkRoutedEdge }

// Custom node types
// eslint-disable-next-line @typescript-eslint/no-explicit-any
const nodeTypes: NodeTypes = {
  k8sResource: K8sResourceNode as any,
  group: GroupNode as any,
}

interface TopologyGraphProps {
  topology: Topology | null
  viewMode: ViewMode
  groupingMode: GroupingMode
  hideGroupHeader?: boolean
  onNodeClick: (node: TopologyNode) => void
  selectedNodeId?: string
  /** Non-group node IDs to highlight with a calm anchor ring and lifted z-index when no node is explicitly selected (selectedNodeId takes precedence). */
  anchorNodeIds?: ReadonlySet<string>
  /** Show image export button in controls. Default: true */
  showExportButton?: boolean
  /** Saves an exported image instead of a browser download (desktop app). */
  onDownloadBlob?: (blob: Blob, filename: string) => void
  paused?: boolean
  onTogglePause?: () => void
  /** Called when user clicks "maximize" on a namespace group — sets namespace filter to just that namespace */
  onMaximizeNamespace?: (namespace: string) => void
  /** Serialized namespace filter — when this changes, reset groupLevels for fresh smart default */
  namespacesKey?: string
  /** Node to pan/zoom the canvas to. Bump focusNonce to re-trigger for the same id. */
  focusNodeId?: string
  /** Increment to request a focus on focusNodeId (lets the same node be re-focused). */
  focusNonce?: number
  /** Called once a focusNonce request has been consumed so remounts never replay old targets. */
  onFocusConsumed?: (nonce: number) => void
  /** Application graph hover-focus (see WorkloadFocus): when set, nodes outside
   *  the focused workload's neighborhood dim. Cheap node-data toggle — never
   *  re-layouts. */
  focusedOwnerId?: WorkloadFocus
  /** Hover a node → reports its TopologyNode (null on leave). Drives the rail's
   *  reciprocal highlight. */
  onNodeHover?: (node: TopologyNode | null) => void
  /** Toggle a stable Deployment's normally-collapsed ReplicaSet tier. */
  onToggleReplicaSets?: (ownerID: string) => void
  /** Padding reserved around fit-to-view operations for overlaid UI. */
  fitViewPadding?: FitViewOptions['padding']
  /** Fired once after the initial fitView settles for a newly populated graph (used by View Transitions to capture laid-out frames). */
  onGraphVisualReady?: () => void
  /** Host overlay content (e.g. a search + controls row), stacked above the
   *  topology's own status banners in the overlay bar. */
  children?: ReactNode
}

// A pod group's children normally carry the health the server computed. Without
// it, the phase is honest for every state except Running: a crash-looping pod
// sits at Phase=Running with its container restarting, so that one case says
// unknown rather than repeating the bug this fallback exists behind.
export function phaseOnlyHealth(phase: string | undefined): HealthStatus {
  switch (phase) {
    case 'Failed':
      return 'unhealthy'
    case 'Pending':
      return 'degraded'
    case 'Succeeded':
      return 'neutral'
    default:
      return 'unknown'
  }
}

/** Replaces a PodGroup with its pods. A pod connects to its own owners
 *  (`ownerIds`) or, when the server sent none, to every owner of the group;
 *  an empty `ownerIds` connects it to none. */
export function expandPodGroup(
  topoNodes: TopologyNode[],
  topoEdges: TopologyEdge[],
  podGroupId: string,
): { nodes: TopologyNode[]; edges: TopologyEdge[] } {
  const podGroupNode = topoNodes.find(n => n.id === podGroupId && n.kind === 'PodGroup')
  if (!podGroupNode || !podGroupNode.data.pods) {
    return { nodes: topoNodes, edges: topoEdges }
  }

  const pods = podGroupNode.data.pods as Array<{
    name: string
    namespace: string
    phase: string
    restarts: number
    containers: number
    status?: HealthStatus
    terminating?: boolean
    // Present only when the group spans more than one owner (e.g. a
    // Rollout's canary + stable ReplicaSets) — the specific edge
    // source(s) that actually own this pod, from the backend's own
    // per-pod owner resolution. See pkg/topology/builder.go's
    // ownerKeyToSourceIDs.
    ownerIds?: string[]
    // The group's own trafficRole (podGroupNode.data.trafficRole) is only
    // set when every pod agrees — this is each pod's OWN role, so a mixed
    // canary/stable group still badges correctly once expanded.
    trafficRole?: string
  }>

  const edgesToGroup = topoEdges.filter(e => e.target === podGroupId)
  const sourceIds = edgesToGroup.map(e => e.source)
  // Homogeneous per build — resources-view feeds `manages` ownership
  // edges, traffic-view feeds `routes-to` Service edges — so any surviving
  // edge's type applies to the whole group.
  const edgeType = edgesToGroup[0]?.type ?? 'routes-to'

  const newNodes = topoNodes.filter(n => n.id !== podGroupId)
  const newEdges = topoEdges.filter(e => e.target !== podGroupId)

  for (const pod of pods) {
    const podId = `pod/${pod.namespace}/${pod.name}`
    newNodes.push({
      id: podId,
      kind: 'Pod',
      name: pod.name,
      // The server computes pod health; pkg/health tracks a crash loop across
      // the kubelet's Waiting->Running oscillation, which the phase alone
      // hides — a crash-looping pod sits at Phase=Running. Deriving it here
      // again would rebuild that logic in a second place and get it wrong.
      status: pod.status ?? phaseOnlyHealth(pod.phase),
      data: {
        ...podGroupNode.data,
        namespace: pod.namespace,
        phase: pod.phase,
        restarts: pod.restarts,
        containers: pod.containers,
        trafficRole: pod.trafficRole,
        terminating: pod.terminating ? 1 : 0,
        expandedFromGroup: podGroupId, // Track which group this came from
      },
    })

    // A group with a single owner has every source apply to every pod —
    // the common case. A mixed-owner group (pod.ownerIds present) instead
    // connects each pod only to the source(s) that are actually its own
    // owner, so e.g. a canary pod doesn't end up drawn as owned by the
    // stable ReplicaSet too.
    const podSourceIds = pod.ownerIds?.filter(id => sourceIds.includes(id)) ?? sourceIds
    // A mixed-owner group's shared sources (e.g. a Rollout, reached via
    // both a canary and a stable edge) can't be told apart by source id
    // alone once collapsed — both edges point at the same node id, just
    // with different labels. The pod's own trafficRole is unambiguous, so
    // an ownership edge derives its label from that directly rather than
    // trying to match back to one specific original edge.
    const label = podGroupNode.data.earlierJobRun ? edgesToGroup[0]?.label : edgeType === 'manages' && pod.trafficRole
      ? pod.trafficRole[0].toUpperCase() + pod.trafficRole.slice(1)
      : undefined
    for (const sourceId of podSourceIds) {
      newEdges.push({
        id: `${sourceId}-to-${podId}`,
        source: sourceId,
        target: podId,
        type: edgeType,
        ...(label ? { label } : {}),
      })
    }
  }

  return { nodes: newNodes, edges: newEdges }
}

export function TopologyGraph({
  topology,
  viewMode,
  groupingMode,
  hideGroupHeader = false,
  onNodeClick,
  selectedNodeId,
  anchorNodeIds,
  showExportButton = true,
  onDownloadBlob,
  paused = false,
  onTogglePause,
  onMaximizeNamespace,
  namespacesKey = '',
  focusNodeId,
  focusNonce,
  onFocusConsumed,
  focusedOwnerId,
  onNodeHover,
  onToggleReplicaSets,
  fitViewPadding = 0.15,
  onGraphVisualReady,
  children,
}: TopologyGraphProps) {
  const isTrafficView = viewMode === 'traffic'
  const [nodes, setNodes, onNodesChangeBase] = useNodesState([] as Node[])
  const [edges, setEdges, onEdgesChange] = useEdgesState([] as Edge[])
  // Bumped each time an ELK layout lands; the visual-sync effect depends on it so a
  // probe that arrives mid-layout still gets its fresh styles re-applied afterward.
  const [layoutEpoch, setLayoutEpoch] = useState(0)

  // Keep the layout worker warm while Topology is mounted; releasing on unmount
  // arms the idle teardown grace window once the last consumer leaves.
  useEffect(() => {
    acquireLayoutWorker()
    return () => releaseLayoutWorker()
  }, [])

  // Wrap onNodesChange to track user-dragged positions so they survive re-layouts.
  const onNodesChange = useCallback((changes: NodeChange<Node>[]) => {
    onNodesChangeBase(changes)
    for (const change of changes) {
      if (change.type === 'position' && change.position) {
        savedPositionsRef.current.set(change.id, change.position)
      }
    }
  }, [onNodesChangeBase])
  // 3-level display: chip (compact) → cardGrid (workload cards) → topology (full graph)
  const [groupLevels, setGroupLevels] = useState<Map<string, GroupDisplayLevel>>(new Map())
  const [expandedPodGroups, setExpandedPodGroups] = useState<Set<string>>(new Set())

  // Derive collapsedGroups for ELK/edges: both 'chip' and 'cardGrid' are collapsed
  const collapsedGroups = useMemo(() => {
    const set = new Set<string>()
    for (const [id, level] of groupLevels) {
      if (level !== 'topology') set.add(id)
    }
    return set
  }, [groupLevels])
  const [layoutError, setLayoutError] = useState<string | null>(null)
  const [layoutRetryCount, setLayoutRetryCount] = useState(0)
  const [fitViewCounter, setFitViewCounter] = useState(0)
  const [isExporting, setIsExporting] = useState(false)
  const [showLegend, setShowLegend] = useState(false)
  // Only clusters with relationship rules draw references; the legend lists
  // the color only where the graph has one.
  const drawsReferences = useMemo(() => topology?.edges.some((e) => e.type === 'references') ?? false, [topology])
  const [warningsOpen, setWarningsOpen] = useState(false)
  const warningsDisclosure = useDisclosure(warningsOpen)
  const prevStructureRef = useRef<string>('')
  const layoutVersionRef = useRef(0) // Used to invalidate stale layout results
  // Saved node positions for preservation across topology updates.
  // Prevents every cluster change from re-running a full ELK layout (which shifts all nodes).
  const savedPositionsRef = useRef<Map<string, { x: number; y: number }>>(new Map())
  const prevRetryCountRef = useRef(0)
  const prevShapeRef = useRef('')
  // ELK's routes for the edges of the latest layout, by topology edge id.
  const edgeRoutesRef = useRef<Map<string, EdgeRoute>>(new Map())
  // Stores the current groupMap so collapse-all can reference group IDs without a stale closure
  const groupMapRef = useRef<Map<string, string[]>>(new Map())
  // Tracks whether the one-time smart default (collapse all for large clusters) has fired
  const hasAppliedSmartDefaultRef = useRef(false)
  // After layout completes for a single-group change, stores the group ID so
  // ViewportController can fitView to it (with correct timing — after setNodes)
  const fitToGroupAfterLayoutRef = useRef<string | null>(null)
  // Set by the bulk level controls (collapse/cards/expand all); fits the whole
  // graph once the relayout lands. A flag (not a counter) so the fit is keyed
  // to the post-relayout nodes update, not the click — the click fires before
  // the async ELK relayout, which would frame the pre-change layout.
  const fitAllAfterLayoutRef = useRef(false)

  // Reset group display levels when namespace filter changes (instant switching)
  const prevNamespacesKeyRef = useRef(namespacesKey)
  useEffect(() => {
    if (namespacesKey !== prevNamespacesKeyRef.current) {
      prevNamespacesKeyRef.current = namespacesKey
      setGroupLevels(new Map())
      hasAppliedSmartDefaultRef.current = false
      savedPositionsRef.current.clear()
      setFitViewCounter(c => c + 1)
    }
  }, [namespacesKey])

  // Changing grouping (By Namespace / By App / No Grouping) reorganizes the
  // whole graph, so re-frame it. Skip when a namespace change drove it — that
  // path already fits via the effect above (avoids a double fit).
  const prevGroupingModeRef = useRef(groupingMode)
  const prevNsKeyForGroupingRef = useRef(namespacesKey)
  useEffect(() => {
    const groupingChanged = groupingMode !== prevGroupingModeRef.current
    const nsChanged = namespacesKey !== prevNsKeyForGroupingRef.current
    prevGroupingModeRef.current = groupingMode
    prevNsKeyForGroupingRef.current = namespacesKey
    if (groupingChanged && !nsChanged) {
      fitAllAfterLayoutRef.current = true
    }
  }, [groupingMode, namespacesKey])

  // Set display level for a single group
  const handleSetLevel = useCallback((groupId: string, level: GroupDisplayLevel) => {
    setGroupLevels(prev => {
      const next = new Map(prev)
      next.set(groupId, level)
      return next
    })
    savedPositionsRef.current.clear()
    // After layout completes, ViewportController will fitView to this group
    fitToGroupAfterLayoutRef.current = groupId
  }, [])

  // Set all groups to a given level
  const setAllLevels = useCallback((level: GroupDisplayLevel) => {
    const next = new Map<string, GroupDisplayLevel>()
    for (const groupKey of groupMapRef.current.keys()) {
      next.set(`group-${groupingMode}-${groupKey}`, level)
    }
    setGroupLevels(next)
    savedPositionsRef.current.clear()
    // Re-frame the whole graph after the relayout — collapse/expand changes the
    // content bounds enough that the old viewport no longer fits it.
    fitAllAfterLayoutRef.current = true
  }, [groupingMode])

  // Expand pod group to show individual pods. Clear saved positions so ELK
  // re-lays out the whole graph from scratch — otherwise existing nodes snap
  // back to their saved spots while the newly-added pods get fresh ELK
  // coordinates, and the two coordinate spaces collide (overlapping nodes).
  // Re-fit afterwards since the expanded pods enlarge the content bounds.
  const handleExpandPodGroup = useCallback((podGroupId: string) => {
    setExpandedPodGroups(prev => new Set(prev).add(podGroupId))
    savedPositionsRef.current.clear()
    fitAllAfterLayoutRef.current = true
  }, [])

  // Collapse pod group back — same full relayout + re-fit (the graph shrinks).
  const handleCollapsePodGroup = useCallback((podGroupId: string) => {
    setExpandedPodGroups(prev => {
      const next = new Set(prev)
      next.delete(podGroupId)
      return next
    })
    savedPositionsRef.current.clear()
    fitAllAfterLayoutRef.current = true
  }, [])



  // Prepare topology data with expanded pod groups
  const { workingNodes, workingEdges } = useMemo(() => {
    if (!topology) {
      return { workingNodes: [] as TopologyNode[], workingEdges: [] as TopologyEdge[] }
    }

    let nodes = [...topology.nodes]
    let edges = [...topology.edges]

    // Expand pod groups
    for (const podGroupId of expandedPodGroups) {
      const result = expandPodGroup(nodes, edges, podGroupId)
      nodes = result.nodes
      edges = result.edges
    }

    // In traffic view with grouping, create per-group Internet nodes
    if (isTrafficView && groupingMode !== 'none') {
      const result = splitInternetByGroup(nodes, edges, groupingMode)
      nodes = result.nodes
      edges = result.edges
    }

    return { workingNodes: nodes, workingEdges: edges }
  }, [topology, expandedPodGroups, isTrafficView, groupingMode])

  // Handle card click in card-grid view — find the topology node and open drawer
  const handleCardClick = useCallback((nodeId: string) => {
    const topoNode = topology?.nodes.find(n => n.id === nodeId) || workingNodes.find(n => n.id === nodeId)
    if (topoNode) onNodeClick(topoNode)
  }, [topology, workingNodes, onNodeClick])

  // Expand the group containing a searched-but-collapsed node, then fit the
  // viewport to that group once the relayout lands. We fit to the GROUP (via
  // the existing fitToGroupAfterLayoutRef path) rather than centering on the
  // node directly: the node's absolute position isn't settled until ELK
  // finishes the async relayout, so a per-node center races it and lands on
  // stale coords. The node still carries data.selected, so it glows inside the
  // framed group.
  const expandGroupForNode = useCallback((nodeId: string): boolean => {
    if (groupingMode === 'none') return false
    const target = workingNodes.find(n => n.id === nodeId)
    if (!target) return false
    const groupKey = getGroupKey(target, groupingMode)
    if (!groupKey) return false
    const groupId = `group-${groupingMode}-${groupKey}`
    fitToGroupAfterLayoutRef.current = groupId
    savedPositionsRef.current.clear()
    setGroupLevels(prev => {
      if (prev.get(groupId) === 'topology') return prev
      const next = new Map(prev)
      next.set(groupId, 'topology')
      return next
    })
    return true
  }, [groupingMode, workingNodes])

  // Structure key for change detection — includes groupLevels so chip↔cardGrid triggers relayout.
  //
  // Uses an order-independent fold of per-ID hashes (see foldHash) instead of
  // sort+join. At thousands of nodes the join allocated tens of KB of string
  // every render (and the sort dominated for short ID arrays); the fold is
  // O(n) with constant memory and detects the same structural changes
  // (add/remove/rename) — combined with the element count in the key. Pure
  // reorders no longer trigger a layout, which is correct: ELK relayouts on
  // reorder were wasted work.
  const structureKey = useMemo(() => {
    const t0 = performance.now()
    const nodeHash = foldHash(workingNodes, n => n.id)
    const edgeHash = foldHash(workingEdges, e => `${e.source}->${e.target}:${e.type}`)
    const levelsHash = foldHash(Array.from(groupLevels.entries()), ([k, v]) => `${k}:${v}`)
    const expandedHash = foldHash(Array.from(expandedPodGroups), s => s)
    const key =
      `${viewMode}|${groupingMode}|${layoutRetryCount}` +
      `|n${workingNodes.length}:${nodeHash}` +
      `|e${workingEdges.length}:${edgeHash}` +
      `|l${groupLevels.size}:${levelsHash}` +
      `|x${expandedPodGroups.size}:${expandedHash}`
    recordStructureKeyDuration((performance.now() - t0) * 1000)
    return key
  }, [viewMode, workingNodes, workingEdges, groupLevels, expandedPodGroups, groupingMode, layoutRetryCount])

  // Layout when structure changes - use hierarchical ELK layout
  useEffect(() => {
    if (workingNodes.length === 0) {
      setNodes([])
      setEdges([])
      prevStructureRef.current = ''
      savedPositionsRef.current.clear() // Clear on context switch / topology reset
      hasAppliedSmartDefaultRef.current = false
      return
    }

    const structureChanged = structureKey !== prevStructureRef.current

    if (!structureChanged) {
      recordLayoutSkipped()
      return
    }

    // Detect explicit re-layout request (Retry button) — clear saved positions so
    // ELK computes a fresh layout from scratch instead of preserving old positions.
    const isRetry = layoutRetryCount !== prevRetryCountRef.current
    if (isRetry) {
      prevRetryCountRef.current = layoutRetryCount
      savedPositionsRef.current.clear()
    }

    // Positions and routes kept from another view or grouping belong to a
    // different picture: nodes would land at another group's offsets.
    const shapeKey = `${viewMode}|${groupingMode}`
    if (shapeKey !== prevShapeRef.current) {
      prevShapeRef.current = shapeKey
      savedPositionsRef.current.clear()
      edgeRoutesRef.current = new Map()
    }

    // For the initial layout (no saved positions yet) run ELK for all nodes.
    // For subsequent updates, preserve existing positions — only new nodes get
    // ELK-computed positions. This prevents the whole graph from shifting every
    // time the cluster adds a new resource.
    const isInitialLayout = savedPositionsRef.current.size === 0

    prevStructureRef.current = structureKey

    // Smart default: start all namespace groups as chips for large clusters.
    // Fires once per topology lifecycle (reset on context switch). Returns early
    // so the re-render with groupLevels set computes the actual layout.
    // Fleet mode: skip collapse — CAPI resources are already filtered, always show expanded
    if (!hasAppliedSmartDefaultRef.current && groupLevels.size === 0 && groupingMode === 'namespace' && !hideGroupHeader && viewMode !== 'fleet') {
      const uniqueNamespaces = new Set(workingNodes.map(n => n.data.namespace as string).filter(Boolean))
      if (uniqueNamespaces.size > LARGE_CLUSTER_NS_THRESHOLD) {
        hasAppliedSmartDefaultRef.current = true
        savedPositionsRef.current.clear()
        const levels = new Map<string, GroupDisplayLevel>()
        for (const ns of uniqueNamespaces) levels.set(`group-namespace-${ns}`, 'chip')
        setGroupLevels(levels)
        return
      }
      // Don't mark as applied when skipping — topology data may be stale (e.g., still
      // showing single-namespace data during a transition to all-namespaces). The real
      // all-namespace data will arrive and re-trigger this check.
    }

    // Increment version to invalidate any previous in-flight layout
    const thisLayoutVersion = ++layoutVersionRef.current

    // The smart-default chip pass only ever materializes namespace groups, so its
    // "no-entry group defaults to collapsed" semantics apply only in namespace
    // mode. Outside it (small clusters, app grouping) a no-entry group stays
    // expanded — see isGroupEffectivelyCollapsed.
    const smartDefaultActive = hasAppliedSmartDefaultRef.current && groupingMode === 'namespace'

    // Build hierarchical ELK graph
    const { elkGraph, groupMap, nodeToGroup } = buildHierarchicalElkGraph(
      workingNodes,
      workingEdges,
      groupingMode,
      collapsedGroups,
      groupLevels,
      smartDefaultActive
    )
    groupMapRef.current = groupMap

    // Apply layout and get positioned nodes
    const layoutStartMs = performance.now()
    applyHierarchicalLayout(
      elkGraph,
      workingNodes,
      workingEdges,
      groupMap,
      groupingMode,
      collapsedGroups,
      { onSetLevel: handleSetLevel, onCardClick: handleCardClick, onMaximizeNamespace },
      hideGroupHeader,
      groupLevels
    ).then(({ nodes: layoutedNodes, edgeRoutes, error }) => {
      // Check if a newer layout has started - if so, discard this stale result
      if (layoutVersionRef.current !== thisLayoutVersion) {
        return
      }

      // Handle layout errors
      if (error) {
        console.error('Layout error:', error)
        setLayoutError(error)
        return
      }
      setLayoutError(null)
      recordLayoutDuration(performance.now() - layoutStartMs, workingNodes.length, workingEdges.length)

      // Preserve positions for nodes that already have a saved position (i.e. were
      // present in a previous layout). New nodes use the ELK-computed position.
      // This prevents the whole graph from shifting every time the topology changes.
      // isInitialLayout is captured in the outer effect scope.
      const heldNodes = isInitialLayout
        ? layoutedNodes
        : layoutedNodes.map(node => {
            const saved = savedPositionsRef.current.get(node.id)
            return saved ? { ...node, position: saved } : node
          })
      // A new node is placed where this layout put it, which can be where a
      // kept node still sits (a second Pod beside the first, or kinds shown
      // again by a filter), and a group that grew can reach its neighbour.
      // Then the kept positions no longer make a picture, and the whole
      // layout is used.
      const relaidOut = !isInitialLayout && placementOverlaps(heldNodes, savedPositionsRef.current)
      const positionedNodes = relaidOut ? layoutedNodes : heldNodes

      edgeRoutesRef.current = pickEdgeRoutes(workingEdges, layoutedNodes, positionedNodes, edgeRoutes, edgeRoutesRef.current)

      // The ReactFlow fitView prop fires against the pre-layout canvas; once
      // the first ELK layout lands the content can sit off-center. Re-frame it,
      // and after a relayout that moved everything.
      if (isInitialLayout || relaidOut) {
        fitAllAfterLayoutRef.current = true
      }

      // Update saved positions: add/overwrite with positions from this layout run.
      // Remove stale entries for nodes no longer in the topology.
      const currentIds = new Set(positionedNodes.map(n => n.id))
      for (const id of savedPositionsRef.current.keys()) {
        if (!currentIds.has(id)) savedPositionsRef.current.delete(id)
      }
      for (const node of positionedNodes) {
        savedPositionsRef.current.set(node.id, node.position)
      }

      // Add expand/collapse handlers to pod-related nodes. Only PodGroups that
      // actually carry a per-pod array are expandable — summary-only orphan
      // nodes (summary mode) hold counts only, so they get no expand affordance.
      const nodesWithHandlers = positionedNodes.map(node => {
        const isPodGroup = node.data?.kind === 'PodGroup'
        const nodeData = node.data?.nodeData as Record<string, unknown> | undefined
        // The per-pod array lives on the backend node data (nodeData.pods).
        // Summary-only orphan nodes omit it, so they get no expand affordance.
        const podsArray = nodeData?.pods
        const isExpandablePodGroup = isPodGroup && Array.isArray(podsArray) && podsArray.length > 0
        const expandedFromGroup = nodeData?.expandedFromGroup as string | undefined

        return {
          ...node,
          data: {
            ...node.data,
            onExpand: isExpandablePodGroup ? handleExpandPodGroup : undefined,
            onCollapse: expandedFromGroup ? handleCollapsePodGroup : undefined,
            isExpanded: isExpandablePodGroup ? expandedPodGroups.has(node.id) : undefined,
            onToggleReplicaSets: nodeData?.replicaSetsExpandable ? onToggleReplicaSets : undefined,
          },
        }
      })

      setNodes(nodesWithHandlers)

      // Hide edges when all groups are collapsed — inter-namespace edges are noise in the overview.
      // Always show edges in single-namespace view (hideGroupHeader) since there's no group container.
      const hasAnyExpandedGroup = hideGroupHeader || nodesWithHandlers.some(n =>
        n.type === 'group' && (n.data as Record<string, unknown>)?.displayLevel === 'topology'
      )
      if (!hasAnyExpandedGroup && groupingMode !== 'none') {
        setEdges([])
      } else {
        const builtEdges = buildEdges(
          workingEdges,
          collapsedGroups,
          groupMap,
          groupingMode,
          isTrafficView,
          nodeToGroup,
          nodesWithHandlers.length,
          groupLevels,
          smartDefaultActive,
          workingNodes,
          edgeRoutesRef.current,
        )
        setEdges(builtEdges)
      }
      // Every landed layout bumps the epoch: the syncs below re-apply anything
      // that changed while it ran (the reachability restyle only in 'none').
      setLayoutEpoch(e => e + 1)
    }).catch((err) => {
      console.error('[TopologyGraph] Layout post-processing error:', err)
      setLayoutError(err instanceof Error ? err.message : String(err))
    })

    // No cleanup function - we use version-based invalidation instead
    // This prevents React's effect re-runs from canceling in-flight layouts
    // when the actual structure hasn't changed
  }, [workingNodes, workingEdges, structureKey, groupingMode, hideGroupHeader, collapsedGroups, groupLevels, handleSetLevel, handleCardClick, onMaximizeNamespace, isTrafficView, expandedPodGroups, handleExpandPodGroup, handleCollapsePodGroup, onToggleReplicaSets, setNodes, setEdges, layoutRetryCount])

  // Visual-only sync - no relayout. The layout effect above is guarded by
  // structureKey, which DELIBERATELY ignores node status + edge reachOutcome (a
  // recolor shouldn't pay for an ELK pass). But the Reachability diagram mutates
  // exactly those: clicking Run recolors an edge (e.g. not-tested → verified)
  // WITHOUT changing structure, so the layout effect skips and the new outcome
  // never reaches the canvas. Re-apply the visual attributes here, in place,
  // preserving ELK positions. Scoped to groupingMode 'none' (the reachability
  // view) - the grouped app topology rebuilds structure on each data refresh and
  // never relies on in-place restyle, so it stays untouched.
  const visualKey = useMemo(() => {
    if (groupingMode !== 'none') return ''
    const nodeStatus = foldHash(workingNodes, n => `${n.id}:${n.status}:${(n.data as { subtitleOverride?: unknown })?.subtitleOverride ?? ''}`)
    const edgeReach = foldHash(workingEdges, e => `${e.source}->${e.target}:${e.reachOutcome ?? ''}:${e.label ?? ''}`)
    return `${nodeStatus}|${edgeReach}`
  }, [groupingMode, workingNodes, workingEdges])

  useEffect(() => {
    if (groupingMode !== 'none' || prevStructureRef.current === '') return
    const byId = new Map(workingNodes.map(n => [n.id, n]))
    setNodes(prev => {
      let changed = false
      const next = prev.map(node => {
        const wn = byId.get(node.id)
        if (!wn) return node
        // Re-apply BOTH the status AND the latest node payload (nodeData) so a probe
        // updates the on-canvas subtitle (e.g. "not reached - break upstream") too,
        // not just the dot color. The detail panel reads the topology node directly,
        // but the rendered card reads node.data.nodeData - keep it fresh.
        if (node.data?.status === wn.status && node.data?.nodeData === wn.data) return node
        changed = true
        return { ...node, data: { ...node.data, status: wn.status, nodeData: wn.data } }
      })
      return changed ? next : prev
    })
    // nodeCount must be a real NODE count (buildEdges gates animations on it
    // for the large-graph performance safeguard) — workingNodes.length, not
    // the previous EDGES array's length. A tree-shaped graph commonly has
    // fewer edges than nodes, so using edge count here could report "under
    // the threshold" and re-enable animations on a graph that's actually
    // over it.
    setEdges(prev => (prev.length === 0 ? prev : buildEdges(workingEdges, collapsedGroups, groupMapRef.current ?? new Map(), groupingMode, isTrafficView, undefined, workingNodes.length, groupLevels, false, workingNodes, edgeRoutesRef.current)))
    // layoutEpoch is a dep so this re-applies AFTER any in-flight ELK layout lands -
    // a stale layout closure can't leave the canvas painted with pre-probe styles.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [visualKey, layoutEpoch])

  // Activity sync - no relayout. What a controller is doing (utils/node-activity)
  // changes without the graph's structure changing: a sync starts or finishes,
  // a rollout reaches a pause that waits for approval, or stops because it
  // failed. In every grouping mode, refresh the cards whose activity or
  // subtitle changed (a rollout's "3/4 ready" moves while its status stays),
  // the collapsed groups' health and counts, and which ownership edges carry a
  // change, in place.
  const activityKey = useMemo(() => {
    const now = Date.now()
    return foldHash(workingNodes, n => `${n.id}:${n.status}:${baseSubtitle(n.kind, n.data)}:${activitySignature(n.data, now)}`)
  }, [workingNodes])

  useEffect(() => {
    if (prevStructureRef.current === '') return
    const now = Date.now()
    const byId = new Map(workingNodes.map(n => [n.id, n]))
    setNodes(prev => refreshGroupActivity(prev, byId, groupMapRef.current, `group-${groupingMode}-`))
    const changingIds = new Set(workingNodes.filter(n => nodeChanging(n.data as Record<string, unknown> | undefined, now)).map(n => n.id))
    setEdges(prev => refreshManagesEdges(prev, changingIds))
    // layoutEpoch: re-apply after a layout lands with older data.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [activityKey, layoutEpoch])

  // Handle node click
  const handleNodeClick = useCallback(
    (_event: React.MouseEvent, node: Node) => {
      // Ignore clicks on group nodes
      if (node.type === 'group') return

      // First try to find in original topology
      let topologyNode = topology?.nodes.find(n => n.id === node.id)

      // If not found, check workingNodes (for expanded pods from PodGroup)
      if (!topologyNode) {
        topologyNode = workingNodes.find(n => n.id === node.id)
      }

      if (topologyNode) {
        onNodeClick(topologyNode)
      }
    },
    [topology, workingNodes, onNodeClick]
  )

  const handleNodeMouseEnter = useCallback(
    (_e: React.MouseEvent, node: Node) => {
      if (!onNodeHover || node.type === 'group') return
      const topologyNode =
        topology?.nodes.find(n => n.id === node.id) ?? workingNodes.find(n => n.id === node.id)
      if (topologyNode) onNodeHover(topologyNode)
    },
    [topology, workingNodes, onNodeHover]
  )
  const handleNodeMouseLeave = useCallback(() => onNodeHover?.(null), [onNodeHover])

  // Update selected & anchor-highlight state - only update nodes that actually changed
  useEffect(() => {
    setNodes(nds => {
      let changed = false
      const updated = nds.map(node => {
        if (node.type === 'group') return node
        const shouldBeSelected = node.id === selectedNodeId
        const shouldBeAnchored = !selectedNodeId && Boolean(anchorNodeIds?.has(node.id))
        const isCurrentlySelected = node.data?.selected ?? false
        const isCurrentlyAnchored = node.data?.anchored ?? false
        // Only act on actual transitions so group zIndex (-1) is never touched.
        if (shouldBeSelected !== isCurrentlySelected || shouldBeAnchored !== isCurrentlyAnchored) {
          changed = true
          return {
            ...node,
            // Lift selected (10) or anchored (5) leaf above siblings so its
            // outline isn't painted over; restore default on clear.
            zIndex: shouldBeSelected ? 10 : shouldBeAnchored ? 5 : undefined,
            data: {
              ...node.data,
              selected: shouldBeSelected,
              anchored: shouldBeAnchored,
            },
          }
        }
        return node // Return same reference if unchanged
      })
      return changed ? updated : nds // Return same array if nothing changed
    })
    // `nodes` is a dep so selection/anchor re-applies after a relayout introduces the
    // target node (e.g. search expands a collapsed group). Safe from loops: the
    // functional update returns the same array ref when nothing changed.
  }, [selectedNodeId, anchorNodeIds, setNodes, nodes])

  // Hover-focus dim (application graph): when a workload is focused, dim every
  // resource node not owned by it. A pure data toggle on the existing nodes —
  // positions are untouched, so it never re-runs the (expensive) ELK layout.
  useEffect(() => {
    setNodes(nds => {
      let changed = false
      const updated = nds.map(node => {
        if (node.type === 'group') return node
        const stamp = ownershipOf(node.data?.nodeData as Record<string, unknown> | undefined)
        // A focused workload lights its whole neighborhood (focusWorkloadIds);
        // the "Shared / unscoped" focus lights every neutral node.
        const inFocus =
          focusedOwnerId == null
            ? true
            : focusedOwnerId === NEUTRAL_OWNER
              ? stamp.ownerWorkloadId == null
              : stamp.focusWorkloadIds.includes(focusedOwnerId)
        const shouldDim = focusedOwnerId != null && !inFocus
        if (!!node.data?.dimmed === shouldDim) return node
        changed = true
        return { ...node, data: { ...node.data, dimmed: shouldDim } }
      })
      return changed ? updated : nds
    })
  }, [focusedOwnerId, setNodes, nodes])

  // Data-only topology updates must repaint existing nodes without forcing an
  // ELK relayout. Structure hashing deliberately ignores status and metadata;
  // keep the React Flow node payload in sync on that fast path.
  useEffect(() => {
    const topologyById = new Map(workingNodes.map(node => [node.id, node]))
    setNodes(nds => {
      let changed = false
      const updated = nds.map(node => {
        if (node.type === 'group') return node
        const topologyNode = topologyById.get(node.id)
        if (!topologyNode) return node
        const nodeData = topologyNode.data as Record<string, unknown>
        const pods = nodeData.pods
        const isExpandablePodGroup = topologyNode.kind === 'PodGroup' && Array.isArray(pods) && pods.length > 0
        const expandedFromGroup = nodeData.expandedFromGroup as string | undefined
        const onExpand = isExpandablePodGroup ? handleExpandPodGroup : undefined
        const onCollapse = expandedFromGroup ? handleCollapsePodGroup : undefined
        const isExpanded = isExpandablePodGroup ? expandedPodGroups.has(node.id) : undefined
        const toggleReplicaSets = nodeData.replicaSetsExpandable ? onToggleReplicaSets : undefined
        if (
          node.data?.kind === topologyNode.kind &&
          node.data?.name === topologyNode.name &&
          node.data?.status === topologyNode.status &&
          node.data?.nodeData === topologyNode.data &&
          node.data?.onExpand === onExpand &&
          node.data?.onCollapse === onCollapse &&
          node.data?.isExpanded === isExpanded &&
          node.data?.onToggleReplicaSets === toggleReplicaSets
        ) return node
        changed = true
        return {
          ...node,
          data: {
            ...node.data,
            kind: topologyNode.kind,
            name: topologyNode.name,
            status: topologyNode.status,
            nodeData: topologyNode.data,
            onExpand,
            onCollapse,
            isExpanded,
            onToggleReplicaSets: toggleReplicaSets,
          },
        }
      })
      return changed ? updated : nds
    })
  }, [workingNodes, expandedPodGroups, handleExpandPodGroup, handleCollapsePodGroup, onToggleReplicaSets, setNodes])

  if (!topology) {
    return <PaneLoader label="Loading topology…" className="absolute inset-0" />
  }

  if (topology.nodes.length === 0) {
    return (
      <div className="absolute inset-0 flex items-center justify-center text-theme-text-secondary">
        <div className="text-center">
          <p className="text-lg">No resources found</p>
          <p className="text-sm mt-2">
            Select a namespace or check your cluster connection
          </p>
        </div>
      </div>
    )
  }

  // Show layout error if we have topology data but layout failed
  if (layoutError && nodes.length === 0) {
    return (
      <div className="absolute inset-0 flex items-center justify-center text-theme-text-secondary">
        <div className="text-center max-w-md">
          <p className="text-lg text-amber-400">Layout Error</p>
          <p className="text-sm mt-2">
            Failed to compute topology layout. The graph has {topology.nodes.length} nodes.
          </p>
          <p className="text-xs mt-2 text-theme-text-tertiary font-mono bg-theme-surface-secondary p-2 rounded">
            {layoutError}
          </p>
          <button
            onClick={() => {
              setLayoutError(null)
              setLayoutRetryCount(c => c + 1)
            }}
            className="mt-4 inline-flex items-center gap-2 px-3 py-1.5 text-sm bg-theme-surface hover:bg-theme-elevated border border-theme-border rounded-lg transition-colors"
          >
            <RotateCw className="w-4 h-4" />
            Retry Layout
          </button>
        </div>
      </div>
    )
  }

  return (
    <ReactFlowProvider>
      {/* Overlay bar: status banners lead (a partial-data/RBAC warning must read
          before the user trusts the graph), host children stack below. Flex
          column so nothing overlaps. Banners de-absoluted — the bar owns position/z. */}
      <TopologyOverlayBar>
        {/* Warning banner for partial topology data */}
        {topology?.warnings && topology.warnings.length > 0 && (() => {
          const rbacWarnings = topology.warnings.filter(w => w.includes('RBAC not granted'))
          const viewWarnings = topology.warnings.filter(w => w.startsWith('Topology view:'))
          const otherWarnings = topology.warnings.filter(w => !w.includes('RBAC not granted') && !w.startsWith('Topology view:'))
          const isAllRbac = otherWarnings.length === 0 && viewWarnings.length === 0
          const isViewLimited = otherWarnings.length === 0 && rbacWarnings.length === 0 && viewWarnings.length > 0
          return (
            <div className={`pointer-events-auto ${isViewLimited ? 'max-w-xl' : 'w-full'} ${isAllRbac ? 'bg-amber-500/10 border-amber-500/20' : 'bg-amber-500/10 border-amber-500/30'} border rounded-lg p-2 backdrop-blur-sm`}>
              <div className="flex items-start gap-2">
                {isAllRbac ? (
                  <Shield className="w-4 h-4 text-amber-400 shrink-0 mt-0.5" />
                ) : (
                  <AlertTriangle className="w-4 h-4 text-amber-500 shrink-0 mt-0.5" />
                )}
                <div className="text-sm">
                  <span className="font-medium text-amber-400">
                    {isAllRbac ? 'Limited Access:' : isViewLimited ? 'View limited:' : 'Warning:'}
                  </span>
                  <span className="text-theme-text-secondary ml-1">
                    {isAllRbac
                      ? `${pluralize(rbacWarnings.length, 'resource type')} not accessible due to RBAC restrictions.`
                      : isViewLimited
                        ? 'Large retained run history is summarized to keep the graph readable.'
                        : 'Some resources failed to load. Data may be incomplete.'}
                  </span>
                  <button
                    {...warningsDisclosure.buttonProps}
                    type="button"
                    onClick={() => setWarningsOpen((v) => !v)}
                    className="mt-1 flex items-center gap-1 text-xs text-amber-400/80 hover:text-amber-400"
                  >
                    <CollapseChevron open={warningsOpen} inheritColor className="h-3 w-3" />
                    Show details ({topology.warnings.length})
                  </button>
                  <Collapse open={warningsOpen} id={warningsDisclosure.panelId}>
                    <ul className="mt-1 text-xs text-theme-text-tertiary space-y-0.5">
                      {rbacWarnings.length > 0 && otherWarnings.length > 0 && (
                        <li className="text-amber-400/60 font-medium mt-1">RBAC restrictions:</li>
                      )}
                      {rbacWarnings.map((w, i) => (
                        <li key={`rbac-${i}`} className="font-mono">{w}</li>
                      ))}
                      {viewWarnings.length > 0 && (rbacWarnings.length > 0 || otherWarnings.length > 0) && (
                        <li className="text-amber-400/60 font-medium mt-1">View limits:</li>
                      )}
                      {viewWarnings.map((w, i) => (
                        <li key={`view-${i}`} className="font-mono">{w}</li>
                      ))}
                      {otherWarnings.length > 0 && (rbacWarnings.length > 0 || viewWarnings.length > 0) && (
                        <li className="text-amber-400/60 font-medium mt-1">Other warnings:</li>
                      )}
                      {otherWarnings.map((w, i) => (
                        <li key={`other-${i}`} className="font-mono">{w}</li>
                      ))}
                    </ul>
                  </Collapse>
                </div>
              </div>
            </div>
          )
        })()}
        {/* Layout error banner - shown even when stale nodes exist */}
        {layoutError && nodes.length > 0 && (
          <div className="w-full pointer-events-auto bg-red-500/10 border border-red-500/30 rounded-lg p-2 backdrop-blur-sm">
            <div className="flex items-start gap-2">
              <AlertTriangle className="w-4 h-4 text-red-500 shrink-0 mt-0.5" />
              <div className="text-sm">
                <span className="font-medium text-red-400">Layout Error:</span>
                <span className="text-theme-text-secondary ml-1">
                  Failed to update layout. Showing previous view.
                </span>
                <p className="mt-1 text-xs text-theme-text-tertiary font-mono">{layoutError}</p>
              </div>
            </div>
          </div>
        )}
        {children}
      </TopologyOverlayBar>
      {/* Summary-mode pill — pod tier collapsed to per-workload/service counts */}
      {topology?.summaryMode && (
        <div className="absolute bottom-3 left-1/2 -translate-x-1/2 z-10 flex items-center gap-1.5 bg-blue-500/10 border border-blue-500/30 rounded-full px-3 py-1 backdrop-blur-sm">
          <Layers className="w-3.5 h-3.5 text-blue-400 shrink-0" />
          <span className="text-xs text-theme-text-secondary">
            Summary view — pods collapsed to counts. Filter to a smaller namespace to see individual pods.
          </span>
        </div>
      )}
      <ReactFlow
        nodes={nodes}
        edges={edges}
        onNodesChange={onNodesChange}
        onEdgesChange={onEdgesChange}
        onNodeClick={handleNodeClick}
        onNodeMouseEnter={handleNodeMouseEnter}
        onNodeMouseLeave={handleNodeMouseLeave}
        nodeTypes={nodeTypes}
        edgeTypes={edgeTypes}
        fitView
        fitViewOptions={{ padding: fitViewPadding }}
        minZoom={0.1}
        maxZoom={2}
        proOptions={{ hideAttribution: true }}
        onlyRenderVisibleElements={!isExporting}
      >
        <HorizontalWheelPan />
        <Background variant={BackgroundVariant.Dots} gap={20} size={1} color="#334155" />
        {/* Bottom-left controls. Two distinct pills with a gap rather than one
            long strip: a viewport group (zoom/fit/export/pause) and, only when
            grouping is active, a level-of-detail group. */}
        <Panel position="bottom-left" className="flex flex-col items-start gap-2">
          {groupingMode !== 'none' && (
            <div className="react-flow__controls overflow-hidden" style={{ position: 'static', margin: 0 }}>
              {!hideGroupHeader && (
                <Tooltip content="Collapse all groups" delay={100} position="right">
                  <button
                    className="react-flow__controls-button"
                    onClick={() => setAllLevels('chip')}
                  >
                    <ChevronsDownUp className="w-3.5 h-3.5" />
                  </button>
                </Tooltip>
              )}
              <Tooltip content="All workload cards" delay={100} position="right">
                <button
                  className="react-flow__controls-button"
                  onClick={() => setAllLevels('cardGrid')}
                >
                  <LayoutGrid className="w-3.5 h-3.5" />
                </button>
              </Tooltip>
              <Tooltip content="Expand all groups" delay={100} position="right">
                <button
                  className="react-flow__controls-button"
                  onClick={() => setAllLevels('topology')}
                >
                  <ChevronsUpDown className="w-3.5 h-3.5" />
                </button>
              </Tooltip>
            </div>
          )}
          <div className="react-flow__controls overflow-hidden" style={{ position: 'static', margin: 0 }}>
            <CustomControlButtons
              showExportButton={showExportButton}
              onDownloadBlob={onDownloadBlob}
              paused={paused}
              onTogglePause={onTogglePause}
              onExportingChange={setIsExporting}
              fitViewPadding={fitViewPadding}
            />
          </div>
          {!isTrafficView && (
            <>
              {showLegend && (
                <div className="rounded-md border border-theme-border bg-theme-raised/95 px-3 py-2 shadow-theme-md backdrop-blur">
                  <div className="mb-1.5 text-[10px] font-semibold uppercase tracking-wide text-theme-text-tertiary">Edge colors</div>
                  <div className="flex flex-col gap-1">
                    {EDGE_LEGEND.filter((e) => e.label !== 'references' || drawsReferences).map((e) => (
                      <div key={e.label} className="flex items-center gap-2 text-[11px] text-theme-text-secondary">
                        <span className="inline-block h-0.5 w-5 rounded-full" style={e.dashed ? { backgroundImage: `repeating-linear-gradient(90deg, ${e.color} 0 2px, transparent 2px 5px)` } : { background: e.color }} />
                        {e.label}
                      </div>
                    ))}
                  </div>
                </div>
              )}
              <div className="react-flow__controls overflow-hidden" style={{ position: 'static', margin: 0 }}>
                <Tooltip content="Edge color legend" delay={100} position="right">
                  <button className="react-flow__controls-button" onClick={() => setShowLegend((v) => !v)}>
                    <Info className="w-3.5 h-3.5" />
                  </button>
                </Tooltip>
              </div>
            </>
          )}
        </Panel>
        <ViewportController
          viewMode={viewMode}
          layoutRetryCount={layoutRetryCount}
          fitViewCounter={fitViewCounter}
          fitToGroupAfterLayoutRef={fitToGroupAfterLayoutRef}
          fitAllAfterLayoutRef={fitAllAfterLayoutRef}
          focusNodeId={focusNodeId}
          focusNonce={focusNonce}
          onFocusConsumed={onFocusConsumed}
          onRequestExpandForNode={expandGroupForNode}
          fitViewPadding={fitViewPadding}
          onGraphVisualReady={onGraphVisualReady}
        />
      </ReactFlow>
    </ReactFlowProvider>
  )
}

// Custom control buttons — replaces ReactFlow defaults so we can use our Tooltip component
function CustomControlButtons({
  showExportButton,
  onDownloadBlob,
  paused,
  onTogglePause,
  onExportingChange,
  fitViewPadding,
}: {
  showExportButton: boolean
  onDownloadBlob?: (blob: Blob, filename: string) => void
  paused: boolean
  onTogglePause?: () => void
  onExportingChange: (v: boolean) => void
  fitViewPadding: FitViewOptions['padding']
}) {
  const { zoomIn, zoomOut, fitView } = useReactFlow()
  const TIP = 100
  return (
    <>
      <Tooltip content="Zoom in" delay={TIP} position="right">
        <button className="react-flow__controls-button" onClick={() => zoomIn({ duration: 200 })}>
          <Plus className="w-3 h-3" />
        </button>
      </Tooltip>
      <Tooltip content="Zoom out" delay={TIP} position="right">
        <button className="react-flow__controls-button" onClick={() => zoomOut({ duration: 200 })}>
          <Minus className="w-3 h-3" />
        </button>
      </Tooltip>
      <Tooltip content="Fit view" delay={TIP} position="right">
        <button className="react-flow__controls-button" onClick={() => fitView({ padding: fitViewPadding, duration: 400 })}>
          <Maximize className="w-3 h-3" />
        </button>
      </Tooltip>
      {showExportButton && (
        <GraphExportButton
          defaultFilename="topology"
          title="Export topology"
          onExportingChange={onExportingChange}
          onDownloadBlob={onDownloadBlob}
          describeNode={describeTopologyNode}
        />
      )}
      {onTogglePause && (
        <Tooltip content={paused ? 'Resume live updates' : 'Pause live updates'} delay={TIP} position="right">
          <button
            className={`react-flow__controls-button ${paused ? 'text-amber-400' : ''}`}
            onClick={onTogglePause}
          >
            {paused ? <Play className="w-3 h-3" /> : <Pause className="w-3 h-3" />}
          </button>
        </Tooltip>
      )}
    </>
  )
}

// Animation duration for viewport transitions
const VIEWPORT_ANIMATION_DURATION = 400

// Inner component to handle animated viewport transitions and zoom-based CSS variables
// Must be inside ReactFlow to use useReactFlow hook
function ViewportController({
  viewMode,
  layoutRetryCount,
  fitViewCounter = 0,
  fitToGroupAfterLayoutRef,
  fitAllAfterLayoutRef,
  focusNodeId,
  focusNonce = 0,
  onFocusConsumed,
  onRequestExpandForNode,
  fitViewPadding,
  onGraphVisualReady,
}: {
  viewMode: string
  layoutRetryCount: number
  fitViewCounter?: number
  fitToGroupAfterLayoutRef?: React.MutableRefObject<string | null>
  fitAllAfterLayoutRef?: React.MutableRefObject<boolean>
  focusNodeId?: string
  focusNonce?: number
  onFocusConsumed?: (nonce: number) => void
  onRequestExpandForNode?: (nodeId: string) => boolean
  fitViewPadding: FitViewOptions['padding']
  onGraphVisualReady?: () => void
}) {
  const { fitView, zoomIn, zoomOut, setViewport, getViewport, getInternalNode, setCenter } = useReactFlow()
  const nodes = useNodes() // Reactive hook to watch node changes
  const onGraphVisualReadyRef = useRef(onGraphVisualReady)
  onGraphVisualReadyRef.current = onGraphVisualReady

  // Pan/zoom the viewport so a single node is centered.
  const centerOnNode = useCallback((nodeId: string): boolean => {
    const node = getInternalNode(nodeId)
    if (!node) return false
    const { x, y } = node.internals.positionAbsolute
    const w = node.measured?.width ?? 0
    const h = node.measured?.height ?? 0
    setCenter(x + w / 2, y + h / 2, { zoom: 1.2, duration: VIEWPORT_ANIMATION_DURATION })
    return true
  }, [getInternalNode, setCenter])
  const prevViewModeRef = useRef<string>(viewMode)
  const prevRetryCountRef = useRef(layoutRetryCount)
  const prevFitViewCounterRef = useRef(fitViewCounter)
  const prevFocusNonceRef = useRef<number>(0)
  const prevNodesLengthRef = useRef(0)
  const pendingInitialFitRef = useRef(false)

  // Topology keyboard shortcuts
  useRegisterShortcuts([
    {
      id: 'topology-fit-view',
      keys: 'f',
      description: 'Fit graph to screen',
      category: 'Topology',
      scope: 'topology',
      handler: () => fitView({ padding: fitViewPadding, duration: VIEWPORT_ANIMATION_DURATION }),
    },
    {
      id: 'topology-zoom-in',
      keys: '+',
      description: 'Zoom in',
      category: 'Topology',
      scope: 'topology',
      handler: () => zoomIn({ duration: 200 }),
    },
    {
      id: 'topology-zoom-in-equals',
      keys: '=',
      description: 'Zoom in',
      category: 'Topology',
      scope: 'topology',
      handler: () => zoomIn({ duration: 200 }),
    },
    {
      id: 'topology-zoom-out',
      keys: '-',
      description: 'Zoom out',
      category: 'Topology',
      scope: 'topology',
      handler: () => zoomOut({ duration: 200 }),
    },
    {
      id: 'topology-reset-zoom',
      keys: '0',
      description: 'Reset zoom',
      category: 'Topology',
      scope: 'topology',
      handler: () => setViewport({ x: 0, y: 0, zoom: 1 }, { duration: 200 }),
    },
  ])

  // Update CSS variables for header offset and scale based on zoom
  // This allows child nodes to move up when header shrinks (zoomed in)
  // and allows GroupNode to use CSS var instead of useViewport() (prevents re-renders)
  const updateZoomOffset = useCallback((viewport: Viewport) => {
    const { zoom } = viewport
    // Match the headerScale formula from GroupNode
    // Min 0.5 = header never shrinks below 50%, formula 0.7/zoom = less aggressive scaling
    const headerScale = Math.max(0.5, Math.min(1, 0.7 / zoom))
    // At scale 1.0, offset is 0. At scale 0.5, offset is ~35px (header shrinks by ~35px)
    const headerOffset = (1 - headerScale) * 70
    document.documentElement.style.setProperty('--group-header-offset', `${-headerOffset}px`)
    document.documentElement.style.setProperty('--group-header-scale', String(headerScale))
  }, [])

  // Use ReactFlow's viewport change hook instead of polling
  useOnViewportChange({
    onChange: updateZoomOffset,
  })

  // Update on initial mount
  useEffect(() => {
    updateZoomOffset(getViewport())
  }, [updateZoomOffset, getViewport])

  // Fit view only on intentional changes: initial load, namespace/view switch, explicit retry.
  // Background topology updates (new pods, status changes) must NOT trigger fitView —
  // doing so would cause the viewport to zoom/pan every few seconds in active clusters.
  // Preserves `pendingInitialFitRef` across cleanup so a nodes.length change before the
  // scheduled fit executes (or in a background tab) never silently drops the initial fit.
  useEffect(() => {
    const hasPendingFocus = Boolean(
      focusNodeId && focusNonce > 0 && focusNonce !== prevFocusNonceRef.current,
    )
    if (nodes.length === 0) {
      pendingInitialFitRef.current = false
    } else if (prevNodesLengthRef.current === 0 && !hasPendingFocus) {
      pendingInitialFitRef.current = true
    }

    const viewModeChanged = viewMode !== prevViewModeRef.current
    const retryRequested = layoutRetryCount !== prevRetryCountRef.current
    const fitViewRequested = fitViewCounter !== prevFitViewCounterRef.current

    prevNodesLengthRef.current = nodes.length
    prevViewModeRef.current = viewMode
    prevRetryCountRef.current = layoutRetryCount
    prevFitViewCounterRef.current = fitViewCounter

    const needsInitialFit = pendingInitialFitRef.current && nodes.length > 0 && !hasPendingFocus
    if (needsInitialFit || viewModeChanged || retryRequested || fitViewRequested) {
      let cancelled = false
      let rafId = 0
      const runFit = () => {
        if (cancelled) return
        const isInitialFit = pendingInitialFitRef.current && nodes.length > 0
        pendingInitialFitRef.current = false
        Promise.resolve(
          fitView({
            padding: fitViewPadding,
            duration: isInitialFit ? 0 : VIEWPORT_ANIMATION_DURATION,
          }),
        ).then(() => {
          if (cancelled || !isInitialFit || !onGraphVisualReadyRef.current) return
          rafId = requestAnimationFrame(() => {
            if (!cancelled) onGraphVisualReadyRef.current?.()
          })
        })
      }
      const timeoutId = setTimeout(runFit, needsInitialFit ? 0 : 10)
      return () => {
        cancelled = true
        clearTimeout(timeoutId)
        if (rafId) cancelAnimationFrame(rafId)
      }
    }
  }, [viewMode, layoutRetryCount, fitViewCounter, nodes.length, fitView, fitViewPadding, focusNodeId, focusNonce])

  // Pan/zoom to a single searched or deep-linked node. Waits until nodes are laid out
  // so fresh mounts (e.g. Architecture -> View in Resources) center cleanly after render.
  // Mark prevFocusNonceRef inside the rAF callback so a dependency change cancelling the
  // pending frame retries cleanly instead of silently dropping onFocusConsumed.
  useEffect(() => {
    if (focusNonce <= 0 || focusNonce === prevFocusNonceRef.current) return
    if (!focusNodeId) {
      prevFocusNonceRef.current = focusNonce
      onFocusConsumed?.(focusNonce)
      return
    }
    if (nodes.length === 0) return
    const frameId = requestAnimationFrame(() => {
      prevFocusNonceRef.current = focusNonce
      if (!centerOnNode(focusNodeId) && !onRequestExpandForNode?.(focusNodeId)) {
        fitView({ padding: fitViewPadding, duration: 0 })
      }
      onFocusConsumed?.(focusNonce)
    })
    return () => cancelAnimationFrame(frameId)
  }, [focusNonce, focusNodeId, nodes.length, centerOnNode, onRequestExpandForNode, onFocusConsumed, fitView, fitViewPadding])

  // After a single-group expand/collapse, fit the viewport to that group, once
  // the relayout has SETTLED. Debounced (reschedules on each nodes update) so
  // it frames the final positions, not an intermediate layout — and so the
  // group's nodes are measured when fitView reads their bounds.
  useEffect(() => {
    if (!fitToGroupAfterLayoutRef?.current) return
    const targetGroupId = fitToGroupAfterLayoutRef.current
    const id = setTimeout(() => {
      fitToGroupAfterLayoutRef.current = null
      const targetNodes = nodes.filter(n => n.id === targetGroupId || n.parentId === targetGroupId)
      if (targetNodes.length > 0) {
        fitView({
          nodes: targetNodes.map(n => ({ id: n.id })),
          padding: 0.2,
          duration: VIEWPORT_ANIMATION_DURATION,
          maxZoom: 1.5,
        })
      }
    }, 250)
    return () => clearTimeout(id)
  }, [nodes, fitView, fitToGroupAfterLayoutRef])

  // After a bulk level change (collapse/cards/expand all), fit the whole graph
  // once the relayout has SETTLED. The expand relayout lands in phases, so a
  // fit on the first nodes update frames an intermediate (compact) layout.
  // Debounce instead: each nodes update reschedules, so the fit fires only
  // after nodes stop changing, then clears the flag.
  useEffect(() => {
    if (!fitAllAfterLayoutRef?.current) return
    const id = setTimeout(() => {
      fitAllAfterLayoutRef.current = false
      fitView({ padding: fitViewPadding, duration: VIEWPORT_ANIMATION_DURATION })
    }, 250)
    return () => clearTimeout(id)
  }, [nodes, fitView, fitAllAfterLayoutRef, fitViewPadding])

  return null
}
