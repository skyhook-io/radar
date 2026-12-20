import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { ReactFlowProvider } from '@xyflow/react'
import '@xyflow/react/dist/style.css'
import { clsx } from 'clsx'
import {
  AlertTriangle,
  ArrowLeft,
  ArrowRight,
  Boxes,
  Check,
  ChevronDown,
  ChevronRight,
  Layers,
  LayoutGrid,
  Network,
} from 'lucide-react'
import {
  Badge,
  PaneLoader,
  RadarUpgradeNote,
  SelectMenu,
  type SelectMenuOption,
  Tooltip,
  TopologyControls,
  TopologySearch,
  toneTextClass,
  type FreshnessConnection,
  FreshnessControl,
} from '@skyhook-io/k8s-ui'
import type { GroupingMode, TopologyMode, TopologyNode } from '../../types'
import { fetchJSON, useClusterInfo, useRadarFeature } from '../../api/client'
import { getApiBase } from '../../api/config'
import {
  isRadarFeatureUnsupported,
  shouldRetryRadarQuery,
} from '../../api/radarFeatures'
import {
  EMPTY_INFRA_VISIBILITY,
  computeBackboneQuietState,
  computeLensOverlay,
  deriveArchView,
  extractEgoSubgraph,
  infraDomainIdForGroup,
  infraGroupKeyForNode,
  isSevereLensEdgeDeco,
  layerLabel,
  type InfraVisibility,
} from './architectureModel'
import type {
  ArchEdge,
  ArchEdgeKind,
  ArchGraph,
  ArchLens,
  ArchNode,
} from './architectureTypes'
import {
  MAX_EXPAND_ALL_NODES,
  MAX_GRAPH_NODES,
  domainSourceLabel,
  edgeKindDisplay,
  isHotObservedEdge,
  roleDisplayName,
  statusDotClass,
} from './architecture/constants'
import { ArchitectureGraphSurface } from './architecture/ArchSurfaces'
import { ArchBottomOverlays, ArchInspectorPanel } from './architecture/ArchInspector'
import {
  distinctNamespacesForSeeds,
  seedsForArchDomain,
  seedsForArchNode,
  seedsForArchNodes,
  type ArchK8sScope,
} from './architecture/archK8sScope'
import { computeCanvasZoomRect } from './architecture/archZoomTransition'
import { MAX_SEMANTIC_MAP_DOMAINS, MAX_SEMANTIC_MAP_NODES } from './architecture/semanticZoom'

interface ArchitectureCanvasProps {
  namespaces: string[]
  topologyMode: TopologyMode
  onTopologyModeChange: (mode: TopologyMode) => void
  groupingMode: GroupingMode
  onGroupingModeChange: (mode: GroupingMode) => void
  showArchitectureMode?: boolean
  showFleetMode: boolean
  onNavigateToTraffic?: () => void
  onOpenResource: (node: TopologyNode) => void
  onInspectK8sScope?: (scope: ArchK8sScope) => void
  onGraphVisualReady?: () => void
  restoreSelection?: { nodeId: string | null; nonce: number } | null
  onRestoreSelectionConsumed?: (nonce: number) => void
  onDownloadBlob?: (blob: Blob, filename: string) => void
  connectionState?: FreshnessConnection
  topologyPaused: boolean
  onTogglePause: () => void
  clusterKey?: string
}

export function ArchitectureCanvas({
  namespaces,
  topologyMode,
  onTopologyModeChange,
  groupingMode,
  onGroupingModeChange,
  showArchitectureMode = true,
  showFleetMode,
  onNavigateToTraffic,
  onOpenResource,
  onInspectK8sScope,
  onGraphVisualReady,
  restoreSelection,
  onRestoreSelectionConsumed,
  onDownloadBlob,
  connectionState,
  topologyPaused,
  onTogglePause,
  clusterKey,
}: ArchitectureCanvasProps) {
  const [paneContainer, setPaneContainer] = useState<HTMLDivElement | null>(null)
  const canvasPaneRef = useRef<HTMLDivElement | null>(null)
  const focusNonceRef = useRef(0)
  const [focusTarget, setFocusTarget] = useState<{
    id?: string
    domainId?: string
    fitAll?: boolean
    nonce: number
  } | null>(null)
  const [searchParams, setSearchParams] = useSearchParams()
  const rawLens = searchParams.get('lens')
  const activeLens: ArchLens =
    rawLens === 'health' || rawLens === 'policy' ? rawLens : 'structure'
  const setActiveLens = useCallback(
    (lens: ArchLens) => {
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev)
          if (lens === 'structure') next.delete('lens')
          else next.set('lens', lens)
          return next
        },
        { replace: true },
      )
    },
    [setSearchParams],
  )

  const archFeature = useRadarFeature('architecture')
  const archSignalsFeature = useRadarFeature('architectureSignals')
  const { error: clusterInfoError, refetch: refetchClusterInfo } = useClusterInfo()
  const apiBase = getApiBase()
  const nsKey = namespaces.join(',')
  const scopeKey = `${apiBase}|${clusterKey ?? ''}|${nsKey}`
  const isClusterReady = Boolean(clusterKey)

  const focusedDomainId = searchParams.get('domain') || null
  const archViewParam = searchParams.get('archView')
  const displayModeOverride: 'groups' | 'diagram' | null =
    archViewParam === 'groups' || archViewParam === 'diagram'
      ? archViewParam
      : null

  const [showPlatformDrawer, setShowPlatformDrawer] = useState(false)
  const [showLegend, setShowLegend] = useState(false)
  const [hideStandalone, setHideStandalone] = useState(false)
  // If loaded directly via an infrastructure domain deep link (?domain=dom:infra:<ns>),
  // auto-reveal that infra group for this visit so reload preserves focus cleanly.
  const [infraVisibility, setInfraVisibility] = useState<InfraVisibility>(() => {
    const initialDomain = searchParams.get('domain')
    if (initialDomain?.startsWith('dom:infra:')) {
      const groupName = initialDomain.slice('dom:infra:'.length)
      if (groupName) {
        return { showAll: false, revealedGroups: [groupName], revealedIds: [] }
      }
    }
    return EMPTY_INFRA_VISIBILITY
  })

  // Also reveal target infra group when browser Back/Forward navigates to ?domain=dom:infra:<ns>.
  useEffect(() => {
    if (!focusedDomainId?.startsWith('dom:infra:')) return
    const groupName = focusedDomainId.slice('dom:infra:'.length)
    if (!groupName) return
    setInfraVisibility((prev) => {
      if (prev.showAll || prev.revealedGroups.includes(groupName)) return prev
      return { ...prev, revealedGroups: [...prev.revealedGroups, groupName] }
    })
  }, [focusedDomainId])
  const [showSharedLines, setShowSharedLines] = useState(false)
  const [showLinesMenu, setShowLinesMenu] = useState(false)
  const linesMenuRef = useRef<HTMLDivElement>(null)
  const linesTriggerRef = useRef<HTMLButtonElement>(null)
  const [showViewMenu, setShowViewMenu] = useState(false)
  const viewMenuRef = useRef<HTMLDivElement>(null)
  const viewTriggerRef = useRef<HTMLButtonElement>(null)
  const [egoFocalId, setEgoFocalId] = useState<string | null>(null)
  const [egoHops, setEgoHops] = useState<number>(1)
  const [forceExpandAll, setForceExpandAll] = useState(false)
  const [enabledEdgeKinds, setEnabledEdgeKinds] = useState<Record<ArchEdgeKind, boolean>>({
    observed: true,
    config: true,
    inferred: true,
  })
  const [selectedNodeId, setSelectedNodeId] = useState<string | null>(
    () => restoreSelection?.nodeId ?? null,
  )
  const [selectedEdgeId, setSelectedEdgeId] = useState<string | null>(null)
  const [domainSearch, setDomainSearch] = useState('')
  const preserveSelectionOnDomainSwitchRef = useRef(Boolean(restoreSelection?.nodeId))

  const consumedRestoreNonceRef = useRef<number>(0)
  useEffect(() => {
    if (!restoreSelection || restoreSelection.nonce === consumedRestoreNonceRef.current) return
    consumedRestoreNonceRef.current = restoreSelection.nonce
    if (restoreSelection.nodeId) {
      preserveSelectionOnDomainSwitchRef.current = true
      setSelectedNodeId(restoreSelection.nodeId)
      setSelectedEdgeId(null)
    }
    onRestoreSelectionConsumed?.(restoreSelection.nonce)
  }, [restoreSelection, onRestoreSelectionConsumed])

  const lensNeedsSignals = activeLens === 'health' || activeLens === 'policy'
  const signalsSupported = archSignalsFeature.support !== 'unsupported'
  const signalsCheckFailed = archSignalsFeature.support === 'unknown' && archSignalsFeature.capabilitiesFailed
  // Updated right after single-source displayMode calculation below so baseQuery never
  // double-polls alongside signalsQuery (even on automatically selected Diagrams).
  const wantsSignalsRef = useRef(false)
  const hasBaseGraphRef = useRef(false)

  const {
    data: baseGraphRaw,
    dataUpdatedAt: baseUpdatedAt,
    isLoading: baseLoading,
    isFetching: baseFetching,
    error: baseError,
    refetch: refetchBase,
  } = useQuery<ArchGraph>({
    queryKey: ['architecture', apiBase, clusterKey ?? '', nsKey, 'base', ...archFeature.gatedKey],
    queryFn: ({ signal }) =>
      archFeature.guard(() => {
        const qs = new URLSearchParams()
        if (namespaces.length > 0) qs.set('namespaces', namespaces.join(','))
        const suffix = qs.toString() ? `?${qs.toString()}` : ''
        return fetchJSON<ArchGraph>(`/architecture${suffix}`, { signal })
      }),
    enabled:
      isClusterReady &&
      archFeature.support !== 'unsupported' &&
      !(wantsSignalsRef.current && hasBaseGraphRef.current),
    staleTime: 15_000,
    refetchInterval: () => (topologyPaused || wantsSignalsRef.current ? false : 30_000),
    refetchOnWindowFocus: false,
    retry: shouldRetryRadarQuery,
  })
  hasBaseGraphRef.current = Boolean(baseGraphRaw)

  // Business-only base derivation drives autoDisplayMode so toggling Infrastructure
  // visibility never silently kicks the user out of Diagram into Groups.
  const baseDerived = useMemo(() => {
    if (!baseGraphRaw) return null
    return deriveArchView(baseGraphRaw, {
      focusedDomainId,
      enabledEdgeKinds,
      infraVisibility: EMPTY_INFRA_VISIBILITY,
    })
  }, [baseGraphRaw, focusedDomainId, enabledEdgeKinds])

  const hasViewFilter =
    hideStandalone ||
    infraVisibility.showAll ||
    infraVisibility.revealedGroups.length > 0 ||
    infraVisibility.revealedIds.length > 0

  const autoDisplayMode: 'groups' | 'diagram' = useMemo(() => {
    if (!baseDerived) return 'diagram'
    if (focusedDomainId || namespaces.length === 1 || baseDerived.domains.length <= 1) return 'diagram'
    // Spatial semantic zoom handles multi-domain clusters up to 600 nodes / 120 groups directly
    // on the interactive map (collapsed districts mount zero child nodes until zoomed in).
    if (
      baseDerived.domains.length <= MAX_SEMANTIC_MAP_DOMAINS &&
      baseDerived.visibleNodes.length <= MAX_SEMANTIC_MAP_NODES
    ) {
      return 'diagram'
    }
    return 'groups'
  }, [baseDerived, focusedDomainId, namespaces.length])

  const displayMode = focusedDomainId
    ? 'diagram'
    : (displayModeOverride ?? autoDisplayMode)

  const wantsSignals =
    lensNeedsSignals &&
    signalsSupported &&
    !signalsCheckFailed &&
    Boolean(baseDerived) &&
    displayMode === 'diagram'
  wantsSignalsRef.current = wantsSignals

  // Refresh the base graph when exiting a signals-backed lens (since base polling was paused
  // while signals polled) so returning to Structure never displays a stale snapshot.
  const prevWantsSignalsRef = useRef(wantsSignals)
  useEffect(() => {
    if (prevWantsSignalsRef.current && !wantsSignals && !topologyPaused && isClusterReady) {
      void refetchBase()
    }
    prevWantsSignalsRef.current = wantsSignals
  }, [wantsSignals, topologyPaused, isClusterReady, refetchBase])

  const {
    data: signalsGraphRaw,
    dataUpdatedAt: signalsUpdatedAt,
    isFetching: signalsFetching,
    error: signalsError,
    refetch: refetchSignals,
  } = useQuery<ArchGraph>({
    queryKey: [
      'architecture',
      apiBase,
      clusterKey ?? '',
      nsKey,
      'signals',
      ...archFeature.gatedKey,
      ...archSignalsFeature.gatedKey,
    ],
    queryFn: ({ signal }) =>
      archFeature.guard(() =>
        archSignalsFeature.guard(() => {
          const qs = new URLSearchParams()
          if (namespaces.length > 0) qs.set('namespaces', namespaces.join(','))
          qs.set('signals', '1')
          return fetchJSON<ArchGraph>(`/architecture?${qs.toString()}`, { signal })
        }),
      ),
    enabled:
      isClusterReady &&
      archFeature.support !== 'unsupported' &&
      archSignalsFeature.support === 'supported' &&
      wantsSignals,
    staleTime: 15_000,
    refetchInterval: topologyPaused ? false : 30_000,
    refetchOnWindowFocus: false,
    retry: shouldRetryRadarQuery,
  })

  // Keep the base graph visible while ?signals=1 loads so toggling a lens never flashes
  // a loading screen or drops pan/zoom; computeLensOverlay handles the honest loading strip.
  const liveGraph = wantsSignals ? (signalsGraphRaw ?? baseGraphRaw) : baseGraphRaw
  const liveGraphExact = wantsSignals ? signalsGraphRaw : baseGraphRaw
  const isLoading = baseLoading
  const isFetching = wantsSignals ? signalsFetching : baseFetching
  const error = wantsSignals ? (signalsError ?? baseError) : baseError
  const refetch = wantsSignals ? refetchSignals : refetchBase

  // Freeze the presented snapshot while Paused (even if an in-flight response lands
  // or deferred_ready triggers an invalidation). Key by cluster+namespace+signals scope so
  // switching namespace/cluster or toggling into a signals-backed lens while Paused shows
  // the newly selected scope instead of stale data.
  const snapshotKey = `${scopeKey}|${wantsSignals ? 'signals' : 'base'}`
  const [frozenSnapshot, setFrozenSnapshot] = useState<{ scopeKey: string; graph: ArchGraph } | undefined>(undefined)
  const prevPausedRef = useRef(topologyPaused)
  const latestPausedRef = useRef(topologyPaused)
  latestPausedRef.current = topologyPaused
  const scopeEpochRef = useRef(0)
  const latestScopeKeyRef = useRef(snapshotKey)
  if (latestScopeKeyRef.current !== snapshotKey) {
    latestScopeKeyRef.current = snapshotKey
    scopeEpochRef.current++
  }
  useEffect(() => {
    if (topologyPaused && !prevPausedRef.current) {
      setFrozenSnapshot(liveGraph ? { scopeKey: snapshotKey, graph: liveGraph } : undefined)
    } else if (!topologyPaused && prevPausedRef.current) {
      setFrozenSnapshot(undefined)
      if (isClusterReady && archFeature.support !== 'unsupported') {
        void refetch()
      }
    } else if (topologyPaused && liveGraphExact && frozenSnapshot?.scopeKey !== snapshotKey) {
      setFrozenSnapshot({ scopeKey: snapshotKey, graph: liveGraphExact })
    }
    prevPausedRef.current = topologyPaused
  }, [topologyPaused, liveGraph, liveGraphExact, snapshotKey, frozenSnapshot?.scopeKey, isClusterReady, archFeature.support, refetch])

  const handleManualRefresh = useCallback(() => {
    if (archSignalsFeature.capabilitiesFailed) {
      void archSignalsFeature.refetchCapabilities()
    }
    if (!isClusterReady) {
      void refetchClusterInfo()
      return
    }
    if (archFeature.support === 'unsupported') return
    const reqScope = snapshotKey
    const reqEpoch = scopeEpochRef.current
    void refetch().then((res) => {
      if (
        !res.isError &&
        res.status === 'success' &&
        latestPausedRef.current &&
        latestScopeKeyRef.current === reqScope &&
        scopeEpochRef.current === reqEpoch &&
        res.data
      ) {
        setFrozenSnapshot({ scopeKey: reqScope, graph: res.data })
      }
    })
  }, [isClusterReady, refetchClusterInfo, archFeature.support, refetch, snapshotKey, archSignalsFeature])

  const activeFrozen = frozenSnapshot?.scopeKey === snapshotKey ? frozenSnapshot.graph : undefined
  const graph = topologyPaused ? (activeFrozen ?? liveGraph) : liveGraph

  const setFocusedDomainId = useCallback(
    (id: string | null, opts?: { replace?: boolean }) => {
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev)
          if (id) next.set('domain', id)
          else next.delete('domain')
          return next
        },
        { replace: opts?.replace ?? false },
      )
    },
    [setSearchParams],
  )

  const setDisplayModeOverride = useCallback(
    (mode: 'groups' | 'diagram' | null, opts?: { replace?: boolean }) => {
      if (mode && mode !== 'diagram') {
        setFocusTarget(null)
      }
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev)
          if (mode) next.set('archView', mode)
          else next.delete('archView')
          return next
        },
        { replace: opts?.replace ?? false },
      )
    },
    [setSearchParams],
  )

  // Reset domain focus & ego state ONLY when namespace filter or confirmed cluster actually changes
  // (never on initial undefined -> real clusterKey load, so shared deep links ?domain=&archView= survive!).
  const prevScopeRef = useRef<string | null>(clusterKey ? `${clusterKey}|${nsKey}` : null)
  useEffect(() => {
    if (!clusterKey) return
    const cur = `${clusterKey}|${nsKey}`
    if (prevScopeRef.current === null) {
      prevScopeRef.current = cur
      return
    }
    if (prevScopeRef.current !== cur) {
      prevScopeRef.current = cur
      setSearchParams(
        (prev) => {
          if (!prev.has('domain') && !prev.has('archView')) return prev
          const next = new URLSearchParams(prev)
          next.delete('domain')
          next.delete('archView')
          return next
        },
        { replace: true },
      )
      setSelectedNodeId(null)
      setSelectedEdgeId(null)
      setEgoFocalId(null)
      setForceExpandAll(false)
      setInfraVisibility(EMPTY_INFRA_VISIBILITY)
      setHideStandalone(false)
      setShowPlatformDrawer(false)
      setShowSharedLines(false)
      setShowLinesMenu(false)
      setShowViewMenu(false)
    }
  }, [nsKey, clusterKey, setSearchParams])

  // Close compact toolbar popovers on click-outside (capture phase for React Flow canvas) or Escape
  useEffect(() => {
    if (!showLinesMenu && !showViewMenu) return
    const onDown = (e: MouseEvent) => {
      if (showLinesMenu && linesMenuRef.current && !linesMenuRef.current.contains(e.target as Node)) {
        setShowLinesMenu(false)
      }
      if (showViewMenu && viewMenuRef.current && !viewMenuRef.current.contains(e.target as Node)) {
        setShowViewMenu(false)
      }
    }
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        if (showLinesMenu) {
          setShowLinesMenu(false)
          linesTriggerRef.current?.focus()
        }
        if (showViewMenu) {
          setShowViewMenu(false)
          viewTriggerRef.current?.focus()
        }
      }
    }
    // Use capture phase so clicks on the React Flow / d3-zoom canvas (which stop
    // bubbling via stopImmediatePropagation) still dismiss the popover cleanly.
    document.addEventListener('mousedown', onDown, true)
    window.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('mousedown', onDown, true)
      window.removeEventListener('keydown', onKey)
    }
  }, [showLinesMenu, showViewMenu])

  // Reset ego & selection when switching focused domain (unless triggered by `/` search
  // or panel focus, which explicitly sets target selection + ego focal for the destination).
  useEffect(() => {
    if (preserveSelectionOnDomainSwitchRef.current) {
      preserveSelectionOnDomainSwitchRef.current = false
      return
    }
    setEgoFocalId(null)
    setForceExpandAll(false)
    setSelectedNodeId(null)
    setSelectedEdgeId(null)
    setFocusTarget(null)
  }, [focusedDomainId])

  const derived = useMemo(() => {
    if (!graph) return null
    if (graph === baseGraphRaw && !hasViewFilter && baseDerived) return baseDerived
    return deriveArchView(graph, {
      focusedDomainId,
      enabledEdgeKinds,
      infraVisibility,
      hideStandalone,
    })
  }, [
    graph,
    baseGraphRaw,
    hasViewFilter,
    baseDerived,
    focusedDomainId,
    enabledEdgeKinds,
    infraVisibility,
    hideStandalone,
  ])

  const selectedNode = useMemo<ArchNode | null>(() => {
    if (!selectedNodeId || !derived) return null
    return derived.visibleNodes.find((n) => n.id === selectedNodeId) ?? null
  }, [selectedNodeId, derived])

  const selectedEdge = useMemo<ArchEdge | null>(() => {
    if (!selectedEdgeId || !derived) return null
    return derived.visibleEdges.find((e) => e.id === selectedEdgeId) ?? null
  }, [selectedEdgeId, derived])

  // Clear stale selection IDs if the selected item is no longer visible (e.g. hidden,
  // folded back into Infrastructure, or removed on live refresh).
  useEffect(() => {
    if (preserveSelectionOnDomainSwitchRef.current || !derived) return
    if (selectedNodeId && !derived.visibleNodes.some((n) => n.id === selectedNodeId)) {
      setSelectedNodeId(null)
    }
    if (selectedEdgeId && !derived.visibleEdges.some((e) => e.id === selectedEdgeId)) {
      setSelectedEdgeId(null)
    }
  }, [derived, selectedNodeId, selectedEdgeId])

  const setSelectedNode = useCallback((node: ArchNode | null) => {
    setSelectedNodeId(node?.id ?? null)
  }, [])

  const setSelectedEdge = useCallback((edge: ArchEdge | null) => {
    setSelectedEdgeId(edge?.id ?? null)
  }, [])

  // Compute Graph-mode nodes/edges after Level-3 Ego safety valve.
  // Shared backbones stay in the graph as normal cards (with quiet inbound edges)
  // so lenses, search, and selection remain 100% accurate.
  const graphView = useMemo(() => {
    if (!derived) {
      return {
        nodes: [] as ArchNode[],
        edges: [] as ArchEdge[],
        quietEdgeIds: new Set<string>(),
        egoActive: false,
        totalBeforeEgo: 0,
        activeFocal: null as ArchNode | null,
      }
    }
    const nodes = derived.visibleNodes
    const edges = derived.visibleEdges
    const totalBeforeEgo = nodes.length
    const isMultiDomainSemantic = !focusedDomainId && derived.domains.length > 1 && derived.domains.length <= MAX_SEMANTIC_MAP_DOMAINS
    const effectiveMaxNodes = isMultiDomainSemantic ? MAX_SEMANTIC_MAP_NODES : MAX_GRAPH_NODES
    const canExpandAll = totalBeforeEgo <= Math.max(MAX_EXPAND_ALL_NODES, effectiveMaxNodes)
    if ((!forceExpandAll || !canExpandAll) && nodes.length > effectiveMaxNodes) {
      // Pick focal node: user-chosen, or highest-degree Entry/Service workload
      // (avoid centering on an External service or shared DB with dozens of callers,
      // which creates a 1-hop star instead of a meaningful service architecture slice).
      let focal = egoFocalId ? nodes.find((n) => n.id === egoFocalId) ?? null : null
      if (!focal) {
        const deg = new Map<string, number>()
        for (const e of edges) {
          deg.set(e.source, (deg.get(e.source) ?? 0) + 1)
          deg.set(e.target, (deg.get(e.target) ?? 0) + 1)
        }
        const preferred = nodes.filter((n) => (n.layer === 'service' && !n.sharedBackbone) || n.layer === 'entry')
        const pool = preferred.length > 0 ? preferred : nodes
        const sorted = [...pool].sort((a, b) => {
          const da = (deg.get(a.id) ?? 0) + (a.layer === 'service' ? 2 : 0)
          const db = (deg.get(b.id) ?? 0) + (b.layer === 'service' ? 2 : 0)
          return db - da || a.name.localeCompare(b.name)
        })
        focal = sorted[0] ?? null
      }
      if (focal) {
        const ego = extractEgoSubgraph(nodes, edges, focal.id, egoHops, MAX_GRAPH_NODES)
        const egoQuiet = computeBackboneQuietState(ego.nodes, ego.edges)
        return {
          nodes: egoQuiet.nodes,
          edges: ego.edges,
          quietEdgeIds: egoQuiet.quietEdgeIds,
          egoActive: true,
          totalBeforeEgo,
          activeFocal: focal,
        }
      }
    }
    return {
      nodes,
      edges,
      quietEdgeIds: derived.quietEdgeIds,
      egoActive: false,
      totalBeforeEgo,
      activeFocal: null,
    }
  }, [derived, forceExpandAll, egoFocalId, egoHops, focusedDomainId])

  const handleFocusDomain = useCallback(
    (id: string) => {
      setFocusedDomainId(id, { replace: false })
      setSelectedNode(null)
      setSelectedEdge(null)
    },
    [setFocusedDomainId, setSelectedNode, setSelectedEdge],
  )

  const lensOptions = useMemo<SelectMenuOption[]>(
    () => [
      {
        value: 'structure',
        label: 'Structure',
        description: graph?.trafficActive
          ? 'Default map with live traffic overlaid'
          : 'Default map of routes and links',
      },
      {
        value: 'health',
        label: 'Health & Changes',
        description: 'Faulty pods, impact, and 24h changes',
      },
      {
        value: 'policy',
        label: 'Entry & Policy',
        description: 'Direct entry backends and K8s NetPol',
      },
    ],
    [graph?.trafficActive],
  )

  const isFaultyNode = useCallback(
    (n: ArchNode) =>
      n.status === 'unhealthy' ||
      n.status === 'degraded' ||
      (n.signals?.unhealthyPods ?? 0) > 0 ||
      (n.signals?.degradedPods ?? 0) > 0,
    [],
  )

  const hiddenFaultCounts = useMemo(() => {
    if (!derived) {
      return { infra: 0, standalone: 0 }
    }
    const infra = derived.hiddenPlatformNodes.filter(isFaultyNode).length
    let standalone = 0
    if (hideStandalone && derived.hiddenStandaloneIds.size > 0) {
      for (const id of derived.hiddenStandaloneIds) {
        const n = derived.effectiveById.get(id)
        if (n && isFaultyNode(n)) standalone++
      }
    }
    return { infra, standalone }
  }, [derived, hideStandalone, isFaultyNode])

  const lensOverlay = useMemo(
    () =>
      displayMode === 'diagram' && graph
        ? computeLensOverlay(activeLens, graphView.nodes, graphView.edges, graph.coverage, {
            signalsLoading:
              wantsSignals &&
              !graph.coverage?.signalsIncluded &&
              !signalsCheckFailed &&
              (signalsFetching ||
                (archSignalsFeature.support === 'unknown' && !signalsCheckFailed) ||
                (archSignalsFeature.support === 'supported' && !signalsGraphRaw && !signalsError)),
            signalsSupported,
            signalsCheckFailed,
            signalsError: Boolean(wantsSignals && signalsError && !graph.coverage?.signalsIncluded),
            scopeFiltered: graphView.egoActive || Boolean(focusedDomainId),
            trafficActive: graph.trafficActive,
            hiddenInfraFaultCount: hiddenFaultCounts.infra,
            hiddenStandaloneFaultCount: hiddenFaultCounts.standalone,
            hiddenEdgeKinds: {
              observed: !enabledEdgeKinds.observed,
              config: !enabledEdgeKinds.config,
              inferred: !enabledEdgeKinds.inferred,
            },
          })
        : null,
    [
      displayMode,
      graph,
      activeLens,
      graphView.nodes,
      graphView.edges,
      graphView.egoActive,
      focusedDomainId,
      wantsSignals,
      signalsFetching,
      signalsGraphRaw,
      archSignalsFeature.support,
      signalsSupported,
      signalsCheckFailed,
      signalsError,
      hiddenFaultCounts,
      enabledEdgeKinds.observed,
      enabledEdgeKinds.config,
      enabledEdgeKinds.inferred,
    ],
  )

  const focusedDomain = useMemo(
    () => derived?.domains.find((d) => d.id === focusedDomainId) ?? null,
    [derived, focusedDomainId],
  )

  const toolbarK8sTarget = useMemo(() => {
    if (!derived || displayMode !== 'diagram') return null
    if (focusedDomain) {
      const seeds = seedsForArchDomain(focusedDomain, derived.visibleNodes)
      if (seeds.length === 0) return null
      return {
        label: `domain: ${focusedDomain.name}`,
        displayName: focusedDomain.name,
        domainId: focusedDomain.id,
        seeds,
      }
    }
    if (derived.domains.length === 1) {
      const only = derived.domains[0]
      const seeds = seedsForArchDomain(only, derived.visibleNodes)
      if (seeds.length === 0) return null
      return {
        label: `domain: ${only.name}`,
        displayName: only.name,
        domainId: null,
        seeds,
      }
    }
    if (namespaces.length === 1) {
      const seeds = seedsForArchNodes(derived.visibleNodes, {
        includePlatform: derived.autoShownInfra,
      })
      if (seeds.length === 0) return null
      return {
        label: `namespace: ${namespaces[0]}`,
        displayName: namespaces[0],
        domainId: null,
        seeds,
      }
    }
    return null
  }, [derived, displayMode, focusedDomain, namespaces])

  const handleInspectComponentK8s = useCallback(
    (node: ArchNode) => {
      if (!onInspectK8sScope) return
      const seeds = seedsForArchNode(node)
      if (seeds.length === 0) return
      const zoomRect = computeCanvasZoomRect(canvasPaneRef.current, node.id)
      onInspectK8sScope({
        kind: 'component',
        label: node.name,
        seeds,
        namespaces: distinctNamespacesForSeeds(seeds),
        returnContext: {
          domainId: focusedDomainId,
          archView: displayModeOverride,
          lens: activeLens,
          selectedNodeId: node.id,
          zoomRect,
        },
      })
    },
    [onInspectK8sScope, focusedDomainId, displayModeOverride, activeLens],
  )

  const handleInspectToolbarK8s = useCallback(() => {
    if (!onInspectK8sScope || !toolbarK8sTarget) return
    // When viewing an isolated full-pane domain, use centered 36% portal rect;
    // otherwise try the domain box element (falling back cleanly to centered rect).
    const zoomTargetId = focusedDomain ? null : toolbarK8sTarget.domainId
    const zoomRect = computeCanvasZoomRect(canvasPaneRef.current, zoomTargetId)
    onInspectK8sScope({
      kind: 'domain',
      label: toolbarK8sTarget.label,
      seeds: toolbarK8sTarget.seeds,
      namespaces: distinctNamespacesForSeeds(toolbarK8sTarget.seeds),
      returnContext: {
        domainId: toolbarK8sTarget.domainId ?? focusedDomainId,
        archView: displayModeOverride,
        lens: activeLens,
        selectedNodeId: selectedNode?.id ?? null,
        zoomRect,
      },
    })
  }, [
    onInspectK8sScope,
    toolbarK8sTarget,
    focusedDomain,
    focusedDomainId,
    displayModeOverride,
    activeLens,
    selectedNode?.id,
  ])

  // If the URL has a ?domain= that no longer exists in the loaded cluster, clear it cleanly.
  useEffect(() => {
    if (derived && focusedDomainId && !derived.domains.some((d) => d.id === focusedDomainId)) {
      setFocusedDomainId(null, { replace: true })
    }
  }, [derived, focusedDomainId, setFocusedDomainId])

  // Adapt Architecture nodes for TopologySearch (`/` shortcut + jump-to-node across all zoom levels)
  const archNodeById = useMemo(() => {
    const m = new Map<string, ArchNode>()
    if (!graph) return m
    for (const n of graph.nodes) m.set(n.id, n)
    return m
  }, [graph])

  // Group platform nodes by namespace for the Visibility panel
  const platformGroups = useMemo(() => {
    if (!derived) return []
    const severity: Record<ArchNode['status'], number> = {
      unhealthy: 3,
      degraded: 2,
      healthy: 1,
      neutral: 0,
    }
    const groups = new Map<string, { nodes: ArchNode[]; status: ArchNode['status'] }>()
    for (const n of derived.platformNodes) {
      const k = infraGroupKeyForNode(n)
      const entry = groups.get(k) ?? { nodes: [], status: 'neutral' as ArchNode['status'] }
      entry.nodes.push(n)
      if ((severity[n.status] ?? 0) > (severity[entry.status] ?? 0)) {
        entry.status = n.status
      }
      groups.set(k, entry)
    }
    return Array.from(groups.entries())
      .map(([name, { nodes, status }]) => ({
        name,
        status,
        nodes: [...nodes].sort((a, b) => a.name.localeCompare(b.name)),
      }))
      .sort((a, b) => b.nodes.length - a.nodes.length || a.name.localeCompare(b.name))
  }, [derived])

  // Close drawer cleanly if nothing remains to manage inside it
  useEffect(() => {
    if (
      showPlatformDrawer &&
      derived &&
      derived.platformNodes.length === 0 &&
      derived.standaloneCount === 0 &&
      !hideStandalone
    ) {
      setShowPlatformDrawer(false)
    }
  }, [showPlatformDrawer, derived, hideStandalone])

  const handleFocusTargetConsumed = useCallback((nonce: number) => {
    setFocusTarget((prev) => (prev && prev.nonce === nonce ? null : prev))
  }, [])

  // Helper: check if any candidate node IDs connect directly to the currently focused domain.
  const connectsToFocusedDomain = useCallback(
    (candidateIds: Set<string>): boolean => {
      if (!focusedDomainId || !graph || !derived) return false
      const inFocused = new Set<string>()
      for (const n of derived.effectiveById.values()) {
        if (n.domainId === focusedDomainId) inFocused.add(n.id)
      }
      for (const id of candidateIds) {
        if (inFocused.has(id)) return true
      }
      for (const e of graph.edges) {
        if (e.contracted) continue
        if (inFocused.has(e.source) && candidateIds.has(e.target)) return true
        if (inFocused.has(e.target) && candidateIds.has(e.source)) return true
      }
      return false
    },
    [focusedDomainId, graph, derived],
  )

  // Shared navigation helper used by BOTH universal `/` search and Visibility panel focus.
  const navigateToNode = useCallback(
    (eff: ArchNode) => {
      const targetDomainId = eff.domainId
      const staysInFocused =
        Boolean(focusedDomainId) &&
        (targetDomainId === focusedDomainId ||
          Boolean(derived?.visibleNodes.some((n) => n.id === eff.id)) ||
          connectsToFocusedDomain(new Set([eff.id])))

      if (!staysInFocused) {
        const shouldFocusTargetDomain =
          Boolean(targetDomainId) &&
          (Boolean(focusedDomainId) ||
            (displayMode !== 'diagram' && Boolean(derived) && derived!.visibleNodes.length > MAX_GRAPH_NODES))

        if (shouldFocusTargetDomain && targetDomainId) {
          preserveSelectionOnDomainSwitchRef.current = true
          setEgoFocalId(eff.id)
          setForceExpandAll(false)
          setSearchParams(
            (prev) => {
              const next = new URLSearchParams(prev)
              next.set('domain', targetDomainId)
              next.set('archView', 'diagram')
              return next
            },
            { replace: false },
          )
        } else if (focusedDomainId || displayMode !== 'diagram') {
          preserveSelectionOnDomainSwitchRef.current = true
          setEgoFocalId(eff.id)
          setForceExpandAll(false)
          setSearchParams(
            (prev) => {
              const next = new URLSearchParams(prev)
              next.delete('domain')
              next.set('archView', 'diagram')
              return next
            },
            { replace: false },
          )
        } else if (graphView.egoActive && !graphView.nodes.some((n) => n.id === eff.id)) {
          setEgoFocalId(eff.id)
        }
      } else if (graphView.egoActive && !graphView.nodes.some((n) => n.id === eff.id)) {
        setEgoFocalId(eff.id)
      }

      setSelectedEdgeId(null)
      setSelectedNodeId(eff.id)
      setFocusTarget({ id: eff.id, nonce: ++focusNonceRef.current })
    },
    [focusedDomainId, derived, connectsToFocusedDomain, displayMode, graphView, setSearchParams],
  )

  const handleToggleHideStandalone = useCallback(() => {
    setHideStandalone((prev) => !prev)
    if (displayMode === 'diagram') {
      setFocusTarget({ fitAll: true, nonce: ++focusNonceRef.current })
    }
  }, [displayMode])

  const handleToggleShowAllInfra = useCallback(() => {
    const currentlyAllEnabled =
      infraVisibility.showAll ||
      (derived !== null &&
        derived.platformNodes.length > 0 &&
        derived.revealedPlatformIds.size === derived.platformNodes.length)
    if (currentlyAllEnabled) {
      setInfraVisibility(EMPTY_INFRA_VISIBILITY)
      if (displayMode === 'diagram') {
        setFocusTarget({ fitAll: true, nonce: ++focusNonceRef.current })
      }
    } else {
      setInfraVisibility({ showAll: true, revealedGroups: [], revealedIds: [] })
      if (displayMode === 'diagram' && !focusedDomainId) {
        setFocusTarget({ fitAll: true, nonce: ++focusNonceRef.current })
      }
    }
  }, [infraVisibility.showAll, derived, displayMode, focusedDomainId])

  const handleToggleInfraGroup = useCallback(
    (groupName: string, show: boolean) => {
      const targetDomainId = infraDomainIdForGroup(groupName)
      const allGroupNames = platformGroups.map((g) => g.name)
      const groupNodeIds = new Set(
        (platformGroups.find((g) => g.name === groupName)?.nodes ?? []).map((n) => n.id),
      )

      setInfraVisibility((prev) => {
        if (show) {
          const nextGroups = Array.from(new Set([...prev.revealedGroups, groupName]))
          const nextIds = prev.revealedIds.filter((id) => !groupNodeIds.has(id))
          return { showAll: false, revealedGroups: nextGroups, revealedIds: nextIds }
        }
        if (prev.showAll) {
          return {
            showAll: false,
            revealedGroups: allGroupNames.filter((g) => g !== groupName),
            revealedIds: [],
          }
        }
        return {
          showAll: false,
          revealedGroups: prev.revealedGroups.filter((g) => g !== groupName),
          revealedIds: prev.revealedIds.filter((id) => !groupNodeIds.has(id)),
        }
      })

      if (show) {
        const connectedToCurrent = connectsToFocusedDomain(groupNodeIds)
        if (focusedDomainId && focusedDomainId !== targetDomainId && !connectedToCurrent) {
          setSearchParams(
            (prev) => {
              const next = new URLSearchParams(prev)
              next.delete('domain')
              next.set('archView', 'diagram')
              return next
            },
            { replace: false },
          )
        }
        if (displayMode === 'diagram' && (!focusedDomainId || !connectedToCurrent)) {
          setFocusTarget({ domainId: targetDomainId, nonce: ++focusNonceRef.current })
        }
      } else if (displayMode === 'diagram') {
        setFocusTarget({ fitAll: true, nonce: ++focusNonceRef.current })
      }
    },
    [platformGroups, focusedDomainId, connectsToFocusedDomain, setSearchParams, displayMode],
  )

  const handleToggleInfraNode = useCallback(
    (nodeId: string, show: boolean) => {
      const node = derived?.platformNodes.find((n) => n.id === nodeId)
      const groupName = node ? infraGroupKeyForNode(node) : null
      const allGroupNames = platformGroups.map((g) => g.name)
      const groupNodes = groupName
        ? (platformGroups.find((g) => g.name === groupName)?.nodes ?? [])
        : []

      setInfraVisibility((prev) => {
        if (show) {
          if (prev.showAll || (groupName && prev.revealedGroups.includes(groupName))) {
            return prev
          }
          return {
            ...prev,
            revealedIds: Array.from(new Set([...prev.revealedIds, nodeId])),
          }
        }
        if (prev.showAll) {
          const otherGroups = groupName
            ? allGroupNames.filter((g) => g !== groupName)
            : allGroupNames
          const siblingIds = groupNodes.filter((n) => n.id !== nodeId).map((n) => n.id)
          return {
            showAll: false,
            revealedGroups: otherGroups,
            revealedIds: siblingIds,
          }
        }
        if (groupName && prev.revealedGroups.includes(groupName)) {
          const siblingIds = groupNodes.filter((n) => n.id !== nodeId).map((n) => n.id)
          return {
            showAll: false,
            revealedGroups: prev.revealedGroups.filter((g) => g !== groupName),
            revealedIds: Array.from(new Set([...prev.revealedIds, ...siblingIds])).filter(
              (id) => id !== nodeId,
            ),
          }
        }
        return {
          ...prev,
          revealedIds: prev.revealedIds.filter((id) => id !== nodeId),
        }
      })

      if (show) {
        const connectedToCurrent = connectsToFocusedDomain(new Set([nodeId]))
        if (focusedDomainId && node?.domainId && node.domainId !== focusedDomainId && !connectedToCurrent) {
          setSearchParams(
            (prev) => {
              const next = new URLSearchParams(prev)
              next.delete('domain')
              next.set('archView', 'diagram')
              return next
            },
            { replace: false },
          )
        }
        if (displayMode === 'diagram') {
          setFocusTarget({ id: nodeId, nonce: ++focusNonceRef.current })
        }
      }
    },
    [derived, platformGroups, focusedDomainId, connectsToFocusedDomain, setSearchParams, displayMode],
  )

  const handleFocusInfraNode = useCallback(
    (node: ArchNode) => {
      if (derived && !derived.revealedPlatformIds.has(node.id)) {
        setInfraVisibility((prev) => ({
          ...prev,
          revealedIds: Array.from(new Set([...prev.revealedIds, node.id])),
        }))
      }
      navigateToNode(node)
    },
    [derived, navigateToNode],
  )

  const handleFoldBackInfraNode = useCallback(
    (nodeId: string) => {
      handleToggleInfraNode(nodeId, false)
      setSelectedNode(null)
      if (displayMode === 'diagram') {
        setFocusTarget({ fitAll: true, nonce: ++focusNonceRef.current })
      }
    },
    [handleToggleInfraNode, setSelectedNode, displayMode],
  )

  const openResourceDrawer = useCallback(
    (kind: string, namespace: string | undefined, name: string, group?: string) => {
      if (kind === 'External') return
      onOpenResource({
        id: `${kind.toLowerCase()}/${namespace ?? ''}/${name}`,
        kind: kind as TopologyNode['kind'],
        name,
        status: 'healthy',
        data: {
          namespace: namespace ?? '',
          ...(group ? { apiVersion: `${group}/v1` } : {}),
        },
      })
    },
    [onOpenResource],
  )

  // Look up inbound/outbound/undirected connections for selected node
  const selectedConnections = useMemo(() => {
    if (!selectedNode || !derived) return { inbound: [], outbound: [], undirected: [] }
    const byId = new Map(derived.visibleNodes.map((n) => [n.id, n]))
    const inbound = derived.visibleEdges
      .filter((e) => e.target === selectedNode.id && !e.directionUnknown)
      .map((e) => ({ edge: e, peer: byId.get(e.source) }))
    const outbound = derived.visibleEdges
      .filter((e) => e.source === selectedNode.id && !e.directionUnknown)
      .map((e) => ({ edge: e, peer: byId.get(e.target) }))
    const undirected = derived.visibleEdges
      .filter((e) => (e.source === selectedNode.id || e.target === selectedNode.id) && Boolean(e.directionUnknown))
      .map((e) => ({ edge: e, peer: byId.get(e.source === selectedNode.id ? e.target : e.source) }))
    return { inbound, outbound, undirected }
  }, [selectedNode, derived])

  const filteredOverviewDomains = useMemo(() => {
    if (!derived) return []
    const q = domainSearch.trim().toLowerCase()
    if (!q) return derived.domains
    return derived.domains.filter(
      (d) =>
        d.name.toLowerCase().includes(q) ||
        d.namespaces?.some((ns) => ns.toLowerCase().includes(q)),
    )
  }, [derived, domainSearch])

  // Compute domain-level tech hints and effective edge counts for Overview cards in O(N + E)
  // (critical for large 1,000-5,000 service clusters with hundreds of domains).
  const domainMeta = useMemo(() => {
    if (!derived) return new Map<string, { techs: string[]; edgeCount: number }>()
    const nodeById = new Map(derived.visibleNodes.map((n) => [n.id, n]))
    const domainByNodeId = new Map<string, string>()
    const techsByDomain = new Map<string, Set<string>>()
    const edgeCountByDomain = new Map<string, number>()

    for (const d of derived.domains) {
      const techs = new Set<string>()
      for (const id of d.nodeIds) {
        domainByNodeId.set(id, d.id)
        const n = nodeById.get(id)
        if (n?.tech && n.tech !== 'ingress') techs.add(n.tech)
      }
      techsByDomain.set(d.id, techs)
      edgeCountByDomain.set(d.id, 0)
    }

    for (const e of derived.visibleEdges) {
      const srcDom = domainByNodeId.get(e.source)
      const dstDom = domainByNodeId.get(e.target)
      if (srcDom) edgeCountByDomain.set(srcDom, (edgeCountByDomain.get(srcDom) ?? 0) + 1)
      if (dstDom && dstDom !== srcDom) {
        edgeCountByDomain.set(dstDom, (edgeCountByDomain.get(dstDom) ?? 0) + 1)
      }
    }

    const map = new Map<string, { techs: string[]; edgeCount: number }>()
    for (const d of derived.domains) {
      map.set(d.id, {
        techs: Array.from(techsByDomain.get(d.id) ?? []).slice(0, 4),
        edgeCount: edgeCountByDomain.get(d.id) ?? 0,
      })
    }
    return map
  }, [derived])

  // Universal `/` search across ALL components in scope — including folded Infrastructure
  // and hidden standalone components — keeping data.namespace pure so `namespace/name` queries match!
  const searchVisibleNodes = useMemo<TopologyNode[]>(() => {
    if (!derived) return []
    const out: TopologyNode[] = []
    for (const n of derived.effectiveById.values()) {
      const isFoldedInfra = n.layer === 'platform' && !derived.visiblePlatformIds.has(n.id)
      const isHiddenStandalone = derived.hiddenStandaloneIds.has(n.id)
      const visibilityBadge = isHiddenStandalone
        ? 'Standalone (hidden)'
        : isFoldedInfra
          ? 'Infrastructure (hidden)'
          : undefined
      out.push({
        id: n.id,
        kind: (n.kind === 'External' ? 'Internet' : n.kind) as TopologyNode['kind'],
        name: n.name,
        status: (n.status === 'healthy' || n.status === 'degraded' || n.status === 'unhealthy'
          ? n.status
          : 'unknown') as TopologyNode['status'],
        data: {
          namespace: n.namespace || roleDisplayName(n.layer),
          ...(visibilityBadge ? { visibilityBadge } : {}),
        },
      })
    }
    return out
  }, [derived])

  const searchAllNodes = searchVisibleNodes

  const handleSearchSelect = useCallback(
    (node: TopologyNode) => {
      const eff = derived?.effectiveById.get(node.id) ?? archNodeById.get(node.id)
      if (!eff) return

      if (hideStandalone && derived?.hiddenStandaloneIds.has(eff.id)) {
        setHideStandalone(false)
      }
      if (eff.layer === 'platform' && derived && !derived.revealedPlatformIds.has(eff.id)) {
        setInfraVisibility((prev) => ({
          ...prev,
          revealedIds: Array.from(new Set([...prev.revealedIds, eff.id])),
        }))
      }
      navigateToNode(eff)
    },
    [derived, archNodeById, hideStandalone, navigateToNode],
  )

  return (
    <div
      ref={setPaneContainer}
      className="relative flex flex-1 flex-col w-full h-full min-w-0 min-h-0 bg-theme-base overflow-hidden"
    >
      {/* Top toolbar — single clean row at 1280px+ matching Resources left/right spatial parity */}
      <div className="@container/archbar z-30 flex items-center justify-between gap-2 px-3 py-1.5 border-b border-theme-border bg-theme-surface/95 backdrop-blur flex-wrap">
        <div className="flex items-center gap-2 min-w-0 flex-wrap">
          {/* Zone 1: Local Find (same left position as Resources TopologySearch) */}
          {derived && searchVisibleNodes.length > 0 && (
            <TopologySearch
              nodes={searchVisibleNodes}
              allNodes={searchAllNodes}
              viewModeLabel="Architecture"
              onNodeSelect={handleSearchSelect}
              overlayContainer={paneContainer}
            />
          )}

          {/* Zone 2: Isolated-group breadcrumb OR compact Diagram/Groups presentation dropdown */}
          {focusedDomain ? (
            <div className="flex items-center gap-1.5 text-xs min-w-0">
              <Tooltip content="Return to all groups (or press browser Back)" position="bottom">
                <button
                  type="button"
                  onClick={() => setFocusedDomainId(null)}
                  className="flex items-center gap-1 px-2 py-1 rounded-md text-xs font-medium text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-hover transition-colors whitespace-nowrap"
                >
                  <ArrowLeft className="w-3.5 h-3.5" />
                  All Groups
                </button>
              </Tooltip>
              <ChevronRight className="w-3.5 h-3.5 text-theme-text-tertiary shrink-0" />
              <span className="font-semibold text-theme-text-primary truncate max-w-[180px]">
                {focusedDomain.name}
              </span>
              {domainSourceLabel(focusedDomain.source) && (
                <Badge tone="structural" size="sm">
                  {domainSourceLabel(focusedDomain.source)}
                </Badge>
              )}
              {onInspectK8sScope && toolbarK8sTarget && (
                <Tooltip
                  content={`Inspect Kubernetes objects for ${toolbarK8sTarget.displayName} (${toolbarK8sTarget.seeds.length} ${toolbarK8sTarget.seeds.length === 1 ? 'workload' : 'workloads'} + Services, Pods, Routes, and Config)`}
                  position="bottom"
                >
                  <button
                    type="button"
                    onClick={handleInspectToolbarK8s}
                    className="ml-1 inline-flex items-center gap-1.5 px-2.5 py-1 rounded-lg border border-skyhook-500/40 bg-skyhook-600/8 hover:border-skyhook-500/70 hover:bg-skyhook-600/15 text-xs font-medium text-accent-text transition-colors whitespace-nowrap"
                  >
                    <Network className="w-3.5 h-3.5 shrink-0" />
                    <span>View K8s Objects</span>
                    <ArrowRight className="w-3.5 h-3.5 shrink-0" />
                  </button>
                </Tooltip>
              )}
            </div>
          ) : derived && derived.domains.length > 1 ? (
            <div className="flex items-center gap-1.5 shrink-0">
              <div ref={viewMenuRef} className="relative shrink-0">
                <Tooltip
                  content="Switch between interactive Diagram and searchable Groups grid"
                  position="bottom"
                  disabled={showViewMenu}
                  preserveWrapperWhenDisabled
                >
                  <button
                    ref={viewTriggerRef}
                    type="button"
                    onClick={() => {
                      setShowLinesMenu(false)
                      setShowViewMenu((v) => !v)
                    }}
                    aria-expanded={showViewMenu}
                    aria-haspopup="menu"
                    className={clsx(
                      'flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg border text-xs font-medium transition-colors whitespace-nowrap',
                      showViewMenu
                        ? 'border-skyhook-500/60 bg-skyhook-600/10 text-accent-text'
                        : 'border-theme-border bg-theme-surface text-theme-text-primary hover:bg-theme-hover',
                    )}
                  >
                    {displayMode === 'groups' ? (
                      <LayoutGrid className="w-3.5 h-3.5 text-theme-text-secondary" />
                    ) : (
                      <Network className="w-3.5 h-3.5 text-theme-text-secondary" />
                    )}
                    <span>
                      {displayMode === 'groups' ? `Groups (${derived.domains.length})` : 'Diagram'}
                    </span>
                    <ChevronDown className="w-3 h-3 opacity-70" />
                  </button>
                </Tooltip>
                {showViewMenu && (
                  <div
                    role="menu"
                    className="absolute left-0 top-full mt-1.5 z-40 min-w-[200px] rounded-xl border border-theme-border bg-theme-raised shadow-theme-lg p-1 space-y-0.5"
                  >
                    <button
                      type="button"
                      role="menuitemradio"
                      aria-checked={displayMode === 'diagram'}
                      onClick={() => {
                        setDisplayModeOverride('diagram')
                        setShowViewMenu(false)
                      }}
                      className={clsx(
                        'w-full flex items-center justify-between gap-2 px-2.5 py-1.5 rounded-lg text-xs transition-colors text-left',
                        displayMode === 'diagram'
                          ? 'bg-skyhook-600/12 text-accent-text font-medium'
                          : 'text-theme-text-primary hover:bg-theme-hover',
                      )}
                    >
                      <span className="flex items-center gap-2">
                        <Network className="w-3.5 h-3.5" />
                        <span>Diagram</span>
                      </span>
                      {displayMode === 'diagram' && <Check className="w-3.5 h-3.5 shrink-0" />}
                    </button>
                    <button
                      type="button"
                      role="menuitemradio"
                      aria-checked={displayMode === 'groups'}
                      onClick={() => {
                        setDisplayModeOverride('groups')
                        setShowViewMenu(false)
                      }}
                      className={clsx(
                        'w-full flex items-center justify-between gap-2 px-2.5 py-1.5 rounded-lg text-xs transition-colors text-left',
                        displayMode === 'groups'
                          ? 'bg-skyhook-600/12 text-accent-text font-medium'
                          : 'text-theme-text-primary hover:bg-theme-hover',
                      )}
                    >
                      <span className="flex items-center gap-2">
                        <LayoutGrid className="w-3.5 h-3.5" />
                        <span>Groups ({derived.domains.length})</span>
                      </span>
                      {displayMode === 'groups' && <Check className="w-3.5 h-3.5 shrink-0" />}
                    </button>
                  </div>
                )}
              </div>
              {onInspectK8sScope && toolbarK8sTarget && (
                <Tooltip
                  content={`Inspect Kubernetes objects for ${toolbarK8sTarget.displayName} (${toolbarK8sTarget.seeds.length} ${toolbarK8sTarget.seeds.length === 1 ? 'workload' : 'workloads'} + Services, Pods, Routes, and Config)`}
                  position="bottom"
                >
                  <button
                    type="button"
                    onClick={handleInspectToolbarK8s}
                    className="inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg border border-skyhook-500/40 bg-skyhook-600/8 hover:border-skyhook-500/70 hover:bg-skyhook-600/15 text-xs font-medium text-accent-text transition-colors whitespace-nowrap"
                  >
                    <Network className="w-3.5 h-3.5 shrink-0" />
                    <span>View K8s Objects</span>
                    <ArrowRight className="w-3.5 h-3.5 shrink-0" />
                  </button>
                </Tooltip>
              )}
            </div>
          ) : onInspectK8sScope && toolbarK8sTarget ? (
            <Tooltip
              content={`Inspect Kubernetes objects for ${toolbarK8sTarget.displayName} (${toolbarK8sTarget.seeds.length} ${toolbarK8sTarget.seeds.length === 1 ? 'workload' : 'workloads'} + Services, Pods, Routes, and Config)`}
              position="bottom"
            >
              <button
                type="button"
                onClick={handleInspectToolbarK8s}
                className="inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg border border-skyhook-500/40 bg-skyhook-600/8 hover:border-skyhook-500/70 hover:bg-skyhook-600/15 text-xs font-medium text-accent-text transition-colors whitespace-nowrap shrink-0"
              >
                <Network className="w-3.5 h-3.5 shrink-0" />
                <span>View K8s Objects</span>
                <ArrowRight className="w-3.5 h-3.5 shrink-0" />
              </button>
            </Tooltip>
          ) : null}

          {/* Zone 3: Investigative lens text tabs (understated underline so Architecture|Resources stays the sole blue pill) */}
          {derived && displayMode === 'diagram' && (
            <>
              <div className="h-4 w-px bg-theme-border shrink-0" aria-hidden="true" />
              <div
                className="hidden @[960px]/archbar:flex items-center gap-1 shrink-0"
                role="group"
                aria-label="Architecture overlay lens"
              >
                {([
                  { value: 'structure' as ArchLens, short: 'Structure' },
                  { value: 'health' as ArchLens, short: 'Health' },
                  { value: 'policy' as ArchLens, short: 'Entry & Policy' },
                ]).map((tab) => {
                  const opt = lensOptions.find((o) => o.value === tab.value)
                  const selected = activeLens === tab.value
                  return (
                    <Tooltip
                      key={tab.value}
                      content={opt?.description ?? tab.short}
                      position="bottom"
                    >
                      <button
                        type="button"
                        aria-pressed={selected}
                        onClick={() => setActiveLens(tab.value)}
                        className={clsx(
                          'px-2 py-1.5 text-xs border-b-2 transition-colors whitespace-nowrap -mb-[1px]',
                          selected
                            ? 'border-skyhook-500 text-theme-text-primary font-semibold'
                            : 'border-transparent text-theme-text-secondary hover:text-theme-text-primary hover:border-theme-border-light',
                        )}
                      >
                        {tab.short}
                      </button>
                    </Tooltip>
                  )
                })}
              </div>
              <div className="@[960px]/archbar:hidden shrink-0">
                <SelectMenu
                  ariaLabel="Architecture overlay lens"
                  value={activeLens}
                  options={lensOptions}
                  onChange={(next) => {
                    const chosen =
                      next === 'health' || next === 'policy' ? next : 'structure'
                    setActiveLens(chosen)
                  }}
                  className="w-[9.5rem]"
                />
              </div>
            </>
          )}

          {/* Zone 4: Lines filter & shared-service lines popover (consistent at all widths) */}
          {(() => {
            if (!derived || displayMode !== 'diagram') return null
            const presentKinds = (['observed', 'config', 'inferred'] as ArchEdgeKind[]).filter(
              (kind) => derived.edgeCounts[kind] > 0 || !enabledEdgeKinds[kind],
            )
            // Count only quiet edges that are actually hidden (excluding hot observed traffic
            // and severe lens highlights that auto-surface even when Shared lines are off).
            let hiddenQuietEdgeCount = 0
            if (graphView.quietEdgeIds.size > 0) {
              for (const e of graphView.edges) {
                if (!graphView.quietEdgeIds.has(e.id)) continue
                if (isHotObservedEdge(e)) continue
                if (isSevereLensEdgeDeco(lensOverlay?.edges.get(e.id))) continue
                hiddenQuietEdgeCount++
              }
            }
            const showSharedControl = hiddenQuietEdgeCount > 0 || (showSharedLines && graphView.quietEdgeIds.size > 0)
            const anyKindDisabled = presentKinds.some((k) => !enabledEdgeKinds[k])
            if (presentKinds.length < 2 && !anyKindDisabled && !showSharedControl) return null

            return (
              <div ref={linesMenuRef} className="relative shrink-0">
                <Tooltip
                  content={
                    hiddenQuietEdgeCount > 0 && !showSharedLines
                      ? `Filter line types (${hiddenQuietEdgeCount} shared-service ${hiddenQuietEdgeCount === 1 ? 'line' : 'lines'} quiet until hovered/selected)`
                      : 'Filter line types and shared-service lines'
                  }
                  position="bottom"
                  disabled={showLinesMenu}
                  preserveWrapperWhenDisabled
                >
                  <button
                    ref={linesTriggerRef}
                    type="button"
                    onClick={() => {
                      setShowViewMenu(false)
                      setShowLinesMenu((v) => !v)
                    }}
                    aria-expanded={showLinesMenu}
                    aria-haspopup="true"
                    className={clsx(
                      'flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg border text-xs transition-colors whitespace-nowrap',
                      showLinesMenu || anyKindDisabled || showSharedLines
                        ? 'border-skyhook-500/60 bg-skyhook-600/10 text-accent-text font-medium'
                        : 'border-theme-border bg-theme-surface text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-hover',
                    )}
                  >
                    <span>Lines</span>
                    {(anyKindDisabled || showSharedLines) && (
                      <span className="h-1.5 w-1.5 rounded-full bg-skyhook-500 shrink-0" />
                    )}
                    <ChevronDown className="w-3 h-3 opacity-70" />
                  </button>
                </Tooltip>
                {showLinesMenu && (
                  <div className="absolute left-0 top-full mt-1.5 z-40 min-w-[230px] rounded-xl border border-theme-border bg-theme-raised shadow-theme-lg p-1.5 space-y-0.5">
                    {presentKinds.map((kind) => {
                      const meta = edgeKindDisplay(kind)
                      const count = derived.edgeCounts[kind]
                      const active = enabledEdgeKinds[kind]
                      return (
                        <Tooltip
                          key={kind}
                          content={`${active ? 'Hide' : 'Show'} ${meta.label.toLowerCase()} — ${meta.tip}`}
                          position="right"
                          wrapperClassName="block w-full"
                        >
                          <button
                            type="button"
                            aria-pressed={active}
                            onClick={() =>
                              setEnabledEdgeKinds((prev) => ({ ...prev, [kind]: !prev[kind] }))
                            }
                            className={clsx(
                              'w-full px-2.5 py-1.5 rounded-lg text-xs transition-colors flex items-center justify-between gap-2 whitespace-nowrap',
                              active
                                ? 'text-theme-text-primary hover:bg-theme-hover font-medium'
                                : 'text-theme-text-disabled hover:text-theme-text-secondary hover:bg-theme-hover/50 line-through',
                            )}
                          >
                            <span className="flex items-center gap-2">
                              <span
                                className={clsx(
                                  'w-3.5 border-t-2 shrink-0',
                                  kind === 'observed'
                                    ? 'border-skyhook-500'
                                    : kind === 'config'
                                      ? 'border-skyhook-500/80'
                                      : 'border-dashed border-theme-text-tertiary',
                                  !active && 'opacity-35',
                                )}
                              />
                              <span>{meta.short}</span>
                            </span>
                            <span className="text-[11px] text-theme-text-tertiary tabular-nums">{count}</span>
                          </button>
                        </Tooltip>
                      )
                    })}
                    {showSharedControl && (
                      <div className="border-t border-theme-border-subtle mt-1.5 pt-2 px-2 pb-1 space-y-1.5">
                        <div className="text-[11px] font-medium text-theme-text-primary">
                          Shared-service lines
                        </div>
                        <p className="text-[11px] leading-snug text-theme-text-tertiary">
                          {showSharedLines
                            ? `Showing all ${graphView.quietEdgeIds.size} high fan-in lines into shared services.`
                            : `${hiddenQuietEdgeCount} ${hiddenQuietEdgeCount === 1 ? 'line is' : 'lines are'} quiet to reduce clutter. Hover or select a card to reveal.`}
                        </p>
                        <button
                          type="button"
                          aria-pressed={showSharedLines}
                          onClick={() => setShowSharedLines((v) => !v)}
                          className={clsx(
                            'w-full px-2.5 py-1.5 rounded-lg text-[11px] font-medium border transition-colors text-center',
                            showSharedLines
                              ? 'border-skyhook-500/50 bg-skyhook-600/12 text-accent-text hover:bg-skyhook-600/20'
                              : 'border-theme-border bg-theme-surface text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-hover',
                          )}
                        >
                          {showSharedLines ? 'Hide shared-service lines' : 'Always show shared-service lines'}
                        </button>
                      </div>
                    )}
                  </div>
                )}
              </div>
            )
          })()}
        </div>

        {/* Right cluster: Evidence source + compact Freshness/Refresh + Primary Topology mode switch */}
        <div className="flex items-center gap-2 shrink-0">
          {graph && (() => {
            const cov = graph.coverage
            const hasPartial = Boolean(cov?.partialReasons && cov.partialReasons.length > 0)
            const tStatus = cov?.trafficStatus
            const notConn = tStatus === 'not_connected'
            const trafficErr = tStatus === 'error'
            // Backend emits trafficStatus: 'none' with trafficSource set when a collector
            // is connected and returns 0 flows in the current scope/window (collectors.go).
            const trafficConnectedQuiet =
              !graph.trafficActive &&
              (tStatus === 'active' || (tStatus === 'none' && Boolean(graph.trafficSource)))
            const truncated = tStatus === 'truncated'
            const canConnectTraffic =
              !graph.trafficActive && !trafficConnectedQuiet && !trafficErr && Boolean(onNavigateToTraffic)
            const label = graph.trafficActive
              ? truncated
                ? `Live (${graph.trafficSource}, sampled)`
                : `Live (${graph.trafficSource})`
              : trafficErr
                ? 'Traffic error'
                : trafficConnectedQuiet
                  ? `Live (${graph.trafficSource}, quiet)`
                  : hasPartial
                    ? 'Partial'
                    : 'Config only'
            const tipText = hasPartial
              ? `${cov!.partialReasons!.join(' · ')}`
              : graph.trafficActive
                ? truncated
                  ? `Showing sampled live traffic from ${graph.trafficSource} (partial window) combined with routes and inferred links.`
                  : `Showing live network traffic from ${graph.trafficSource} overlaid automatically on routes and inferred links.`
                : trafficErr
                  ? 'Live traffic query failed — showing routes and inferred links until traffic recovers.'
                  : trafficConnectedQuiet
                    ? `${graph.trafficSource ?? 'Live traffic'} is connected, with 0 observed flows in this scope/window. Showing routes and inferred links.`
                    : notConn
                      ? graph.trafficSource
                        ? canConnectTraffic
                          ? `${graph.trafficSource} is detected but not connected — click to open Live Traffic and overlay RPS, error rate, and latency.`
                          : `${graph.trafficSource} is detected but not connected — open Live Traffic to overlay RPS, error rate, and latency.`
                        : canConnectTraffic
                          ? 'No live traffic source connected — click to open Live Traffic and overlay RPS, error rate, and latency.'
                          : 'No live traffic source connected — showing routes and inferred app config.'
                      : canConnectTraffic
                        ? 'Mapped from Ingress/Gateway routes, Services, and inferred app config. Click to connect Hubble, Istio, Beyla, or Caretta and overlay live traffic automatically.'
                        : 'Mapped from Ingress/Gateway routes, Services, and inferred app config. Connect Hubble, Istio, Beyla, or Caretta to overlay live traffic automatically.'
            const statusDotClass =
              hasPartial || trafficErr
                ? 'bg-amber-500'
                : graph.trafficActive || trafficConnectedQuiet
                  ? 'bg-emerald-500'
                  : null
            return (
              <Tooltip content={tipText} position="bottom" delay={120}>
                {canConnectTraffic ? (
                  <button
                    type="button"
                    onClick={onNavigateToTraffic}
                    aria-label={`${label} — connect Live Traffic`}
                    className="inline-flex items-center gap-1.5 px-2 py-1 rounded-md text-xs text-theme-text-secondary hover:text-accent-text hover:bg-theme-hover whitespace-nowrap transition-colors"
                  >
                    {statusDotClass && <span className={clsx('h-1.5 w-1.5 rounded-full shrink-0', statusDotClass)} />}
                    <span>{label}</span>
                  </button>
                ) : (
                  <span
                    tabIndex={0}
                    aria-label={label}
                    className="inline-flex items-center gap-1.5 px-1.5 py-1 text-xs text-theme-text-secondary whitespace-nowrap cursor-help"
                  >
                    {statusDotClass && <span className={clsx('h-1.5 w-1.5 rounded-full shrink-0', statusDotClass)} />}
                    <span>{label}</span>
                  </span>
                )}
              </Tooltip>
            )
          })()}

          <TopologyControls
            viewMode={topologyMode}
            onViewModeChange={onTopologyModeChange}
            groupingMode={groupingMode}
            onGroupingModeChange={onGroupingModeChange}
            showArchitectureMode={showArchitectureMode}
            showFleetMode={showFleetMode}
            onNavigateToTraffic={onNavigateToTraffic}
            leadingSlot={
              <FreshnessControl
                mode="auto"
                compact
                dataUpdatedAt={wantsSignals ? (signalsUpdatedAt || baseUpdatedAt) : baseUpdatedAt}
                isFetching={isFetching}
                onRefresh={handleManualRefresh}
                paused={topologyPaused}
                connectionState={connectionState}
                refreshFailed={Boolean(error && graph && !isRadarFeatureUnsupported(error, 'architecture'))}
              />
            }
          />
        </div>
      </div>

      {/* Active Lens Summary Strip (only shown when a non-default lens is active) */}
      {derived && displayMode === 'diagram' && lensOverlay && (
        <div className="z-10 flex items-center gap-2 px-4 py-1.5 border-b border-theme-border bg-theme-well/80 text-xs flex-wrap">
          <Badge tone="accent1" size="sm">
            {activeLens === 'health' ? 'Health & Changes' : 'Entry & Policy'}
          </Badge>
          <span className="text-[11px] font-medium text-theme-text-primary">
            {lensOverlay.summaryParts.join(' · ')}
          </span>
          {lensOverlay.caveat && (
            <span className={clsx('inline-flex items-center gap-1 text-[11px]', toneTextClass('degraded'))}>
              <AlertTriangle className="w-3 h-3 shrink-0" />
              {lensOverlay.caveat}
            </span>
          )}
          {wantsSignals && signalsFetching && graph?.coverage?.signalsIncluded && (
            <span className="text-[10px] text-theme-text-tertiary">Refreshing signals…</span>
          )}
        </div>
      )}

      {/* Level-3 Ego Focus Safety Valve Banner (when a single view exceeds MAX_GRAPH_NODES components) */}
      {derived && displayMode === 'diagram' && graphView.egoActive && graphView.activeFocal && (
        <div className="z-10 flex items-center justify-between gap-2 px-4 py-1.5 border-b border-theme-border bg-theme-surface text-xs flex-wrap">
          <div className="flex items-center gap-2 flex-wrap">
            <Badge tone="note" size="sm">Large scope ({graphView.totalBeforeEgo} components)</Badge>
            <span className="text-theme-text-secondary">
              Showing {egoHops}-hop neighborhood of{' '}
              <strong className="text-theme-text-primary">{graphView.activeFocal.name}</strong>
              {' '}({graphView.nodes.length} shown)
            </span>
          </div>
          <div className="flex items-center gap-1.5">
            <select
              value={graphView.activeFocal.id}
              onChange={(e) => setEgoFocalId(e.target.value)}
              className="px-2 py-0.5 text-[11px] rounded-md bg-theme-field border border-theme-border text-theme-text-primary max-w-[200px]"
              aria-label="Center neighborhood on component"
            >
              {(() => {
                const opts = derived.visibleNodes.slice(0, 120)
                if (!opts.some((n) => n.id === graphView.activeFocal!.id)) {
                  opts.unshift(graphView.activeFocal!)
                }
                return opts.map((n) => (
                  <option key={n.id} value={n.id}>
                    {n.name} ({layerLabel(n.layer)})
                  </option>
                ))
              })()}
            </select>
            {[1, 2].map((h) => (
              <button
                key={h}
                type="button"
                onClick={() => setEgoHops(h)}
                className={clsx(
                  'px-2 py-0.5 rounded-md text-[11px] border',
                  egoHops === h
                    ? 'bg-skyhook-600/15 border-skyhook-500 text-accent-text font-medium'
                    : 'bg-theme-surface border-theme-border text-theme-text-secondary',
                )}
              >
                {h} {h === 1 ? 'hop' : 'hops'}
              </button>
            ))}
            {graphView.totalBeforeEgo <= MAX_EXPAND_ALL_NODES ? (
              <button
                type="button"
                onClick={() => setForceExpandAll(true)}
                className="px-2 py-0.5 rounded-md text-[11px] border border-theme-border bg-theme-surface hover:bg-theme-hover text-theme-text-secondary"
              >
                Expand all ({graphView.totalBeforeEgo})
              </button>
            ) : (
              <Tooltip
                content={`Full diagrams are capped at ${MAX_EXPAND_ALL_NODES} components to keep panning smooth. Use Search (/), pick a group, or filter by namespace to explore all ${graphView.totalBeforeEgo}.`}
                position="bottom"
              >
                <span className="px-2 py-0.5 rounded-md text-[11px] border border-theme-border-subtle bg-theme-well text-theme-text-tertiary cursor-help">
                  Use Groups or / to explore all {graphView.totalBeforeEgo}
                </span>
              </Tooltip>
            )}
          </div>
        </div>
      )}

      {/* Slim info strip when an infrastructure-only namespace filter auto-reveals its workloads */}
      {derived && derived.autoShownInfra && (
        <div className="z-10 flex items-center gap-2 px-4 py-1.5 border-b border-theme-border bg-theme-well/70 text-[11px] text-theme-text-secondary">
          <Layers className="w-3.5 h-3.5 text-theme-text-tertiary shrink-0" />
          <span>
            Showing infrastructure in{' '}
            <strong className="font-medium text-theme-text-primary">
              {namespaces.length === 1 ? namespaces[0] : 'current scope'}
            </strong>
            {' '}— no application workloads in this scope.
          </span>
        </div>
      )}

      {/* Main Content Area */}
      <div
        ref={canvasPaneRef}
        className="arch-k8s-transition-pane relative flex-1 flex min-h-0 min-w-0"
      >
        {archFeature.support === 'unsupported' || isRadarFeatureUnsupported(error, 'architecture') ? (
          <div className="flex-1 flex items-center justify-center p-6">
            <div className="max-w-md space-y-3 text-center">
              <RadarUpgradeNote
                requirement={
                  archFeature.upgrade ?? { feature: 'Architecture views' }
                }
              />
              <div className="flex items-center justify-center gap-2">
                <button
                  type="button"
                  onClick={() => onTopologyModeChange('traffic')}
                  className="btn-brand px-3 py-1.5 text-xs"
                >
                  Open Network Flow
                </button>
                <button
                  type="button"
                  onClick={() => onTopologyModeChange('resources')}
                  className="btn-brand-muted px-3 py-1.5 text-xs"
                >
                  Switch to Resources
                </button>
              </div>
            </div>
          </div>
        ) : (!isClusterReady && !clusterInfoError && !graph) || (isLoading && !graph) ? (
          <div className="flex-1 flex items-center justify-center">
            <PaneLoader label="Analyzing cluster architecture…" />
          </div>
        ) : (error || (!isClusterReady && clusterInfoError)) && !graph ? (
          <div className="flex-1 flex items-center justify-center p-6">
            <div className="max-w-md rounded-xl border border-theme-border bg-theme-surface p-6 text-center">
              <p className="text-sm font-medium text-theme-text-primary mb-1">
                Could not load architecture
              </p>
              <p className="text-xs text-theme-text-secondary mb-4">
                {(error ?? clusterInfoError) instanceof Error
                  ? (error ?? clusterInfoError)!.message
                  : 'Unknown error'}
              </p>
              <button
                type="button"
                onClick={handleManualRefresh}
                className="btn-brand px-3 py-1.5 text-xs"
              >
                Retry
              </button>
            </div>
          </div>
        ) : !derived || (derived.visibleNodes.length === 0 && derived.domains.length === 0) ? (
          <div className="flex-1 flex items-center justify-center p-6">
            <div className="max-w-md rounded-xl border border-theme-border bg-theme-surface p-6 text-center space-y-2">
              <Boxes className="w-8 h-8 mx-auto text-theme-text-tertiary" />
              <p className="text-sm font-medium text-theme-text-primary">
                {graph?.coverage?.partialReasons?.some((r) => /No accessible namespaces?/i.test(r))
                  ? 'No accessible namespaces'
                  : hideStandalone && derived && derived.standaloneCount > 0
                    ? `All ${derived.standaloneCount} components in this scope are standalone`
                    : 'No workloads in current scope'}
              </p>
              <p className="text-xs text-theme-text-secondary">
                {graph?.coverage?.partialReasons?.some((r) => /No accessible namespaces?/i.test(r))
                  ? 'Your current account does not have read access to any namespaces in this scope.'
                  : hideStandalone && derived && derived.standaloneCount > 0
                    ? 'None of the components in this scope have detected links yet. Show standalone components to inspect them.'
                    : 'Select another namespace or switch to Resources to inspect all Kubernetes objects.'}
              </p>
              {hideStandalone && derived && derived.standaloneCount > 0 ? (
                <button
                  type="button"
                  onClick={handleToggleHideStandalone}
                  className="btn-brand inline-flex items-center gap-1.5 px-3 py-1.5 text-xs mt-2"
                >
                  Show standalone ({derived.standaloneCount})
                </button>
              ) : null}
            </div>
          </div>
        ) : displayMode === 'groups' ? (
          /* GROUP OVERVIEW GRID (auto-used on mega clusters with >120 groups or >600 components) */
          <div className="flex-1 overflow-y-auto p-6 pb-24">
            <div className="max-w-7xl mx-auto space-y-4">
              <div className="flex items-center justify-between gap-4 flex-wrap">
                <div>
                  <h2 className="text-sm font-semibold text-theme-text-primary">
                    Application Groups ({derived.domains.length})
                  </h2>
                  <p className="text-xs text-theme-text-secondary mt-0.5">
                    Grouped automatically by app labels, GitOps releases, and namespaces. Click any group to inspect its architecture diagram.
                  </p>
                </div>
                <input
                  type="text"
                  value={domainSearch}
                  onChange={(e) => setDomainSearch(e.target.value)}
                  placeholder="Filter groups or namespaces…"
                  className="w-64 px-3 py-1.5 text-xs rounded-lg bg-theme-field border border-theme-border text-theme-text-primary placeholder:text-theme-text-tertiary focus:outline-none focus:border-skyhook-500"
                />
              </div>

              <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4 gap-3.5">
                {filteredOverviewDomains.map((d) => {
                  const meta = domainMeta.get(d.id)
                  const isInfraGroup = d.source === 'infrastructure'
                  return (
                    <button
                      key={d.id}
                      type="button"
                      onClick={() => setFocusedDomainId(d.id)}
                      className={clsx(
                        'group text-left rounded-xl border p-4 transition-all flex flex-col justify-between gap-3 hover:border-skyhook-500/60 hover:shadow-theme-md',
                        isInfraGroup
                          ? 'border-dashed border-theme-border bg-theme-well/60'
                          : 'border-theme-border bg-theme-surface',
                      )}
                    >
                      <div className="space-y-2">
                        <div className="flex items-start justify-between gap-2">
                          <div className="flex items-center gap-2 min-w-0">
                            <span
                              className={clsx(
                                'h-2.5 w-2.5 rounded-full shrink-0',
                                statusDotClass(d.status),
                              )}
                            />
                            {isInfraGroup && (
                              <Layers className="w-3.5 h-3.5 text-theme-text-tertiary shrink-0" />
                            )}
                            <span className="text-sm font-semibold text-theme-text-primary truncate group-hover:text-accent-text transition-colors">
                              {d.name}
                            </span>
                          </div>
                          <ChevronRight className="w-4 h-4 text-theme-text-tertiary group-hover:text-accent-text shrink-0" />
                        </div>

                        <p className="text-[11px] text-theme-text-tertiary line-clamp-2">
                          {d.reason}
                        </p>

                        <div className="flex items-center gap-1.5 flex-wrap pt-0.5">
                          {d.counts.entry > 0 && (
                            <Badge tone="accent2" size="sm">
                              {d.counts.entry} entry
                            </Badge>
                          )}
                          {d.counts.service > 0 && (
                            <Badge tone="accent1" size="sm">
                              {d.counts.service} {d.counts.service === 1 ? 'service' : 'services'}
                            </Badge>
                          )}
                          {d.counts.worker > 0 && (
                            <Badge tone="note" size="sm">
                              {d.counts.worker} {d.counts.worker === 1 ? 'worker' : 'workers'}
                            </Badge>
                          )}
                          {d.counts.data > 0 && (
                            <Badge tone="accent3" size="sm">
                              {d.counts.data} data
                            </Badge>
                          )}
                          {(d.counts.platform ?? 0) > 0 && (
                            <Badge tone="structural" size="sm">
                              {d.counts.platform} infra
                            </Badge>
                          )}
                        </div>
                      </div>

                      <div className="flex items-center justify-between gap-2 pt-2 border-t border-theme-border-subtle text-[11px] text-theme-text-tertiary">
                        <div className="flex items-center gap-1 flex-wrap min-w-0">
                          {meta && meta.techs.length > 0 ? (
                            meta.techs.map((t) => (
                              <span
                                key={t}
                                className="px-1.5 py-0.5 rounded bg-theme-well text-theme-text-secondary font-mono text-[10px]"
                              >
                                {t}
                              </span>
                            ))
                          ) : (
                            <span className="truncate">
                              {d.namespaces && d.namespaces.length > 1
                                ? `${d.namespaces.length} namespaces`
                                : d.namespaces?.[0] ?? ''}
                            </span>
                          )}
                        </div>
                        {meta && meta.edgeCount > 0 && (
                          <span className="shrink-0">
                            {meta.edgeCount} {meta.edgeCount === 1 ? 'link' : 'links'}
                          </span>
                        )}
                      </div>
                    </button>
                  )
                })}
              </div>
            </div>
          </div>
        ) : (
          /* INTERACTIVE ARCHITECTURE GRAPH */
          <ReactFlowProvider>
            <ArchitectureGraphSurface
              visibleNodes={graphView.nodes}
              visibleEdges={graphView.edges}
              domains={derived.domains}
              focusedDomainId={focusedDomainId}
              onFocusDomain={handleFocusDomain}
              selectedNodeId={selectedNode?.id ?? null}
              selectedEdgeId={selectedEdge?.id ?? null}
              onSelectNode={setSelectedNode}
              onSelectEdge={setSelectedEdge}
              onInspectNodeK8s={onInspectK8sScope ? handleInspectComponentK8s : undefined}
              onGraphVisualReady={onGraphVisualReady}
              quietEdgeIds={graphView.quietEdgeIds}
              showSharedLines={showSharedLines}
              lensOverlay={lensOverlay}
              focusTarget={focusTarget}
              onFocusTargetConsumed={handleFocusTargetConsumed}
              onDownloadBlob={onDownloadBlob}
              paused={topologyPaused}
              onTogglePause={onTogglePause}
            />
          </ReactFlowProvider>
        )}

        {/* Right-side Inspector Panel (docked flex sibling so it never obscures nodes or Controls) */}
        <ArchInspectorPanel
          selectedNode={selectedNode}
          selectedEdge={selectedEdge}
          canFoldBackInfra={Boolean(
            selectedNode && selectedNode.layer === 'platform' && !derived?.autoShownInfra,
          )}
          visibleNodes={derived?.visibleNodes ?? []}
          selectedConnections={selectedConnections}
          activeLens={activeLens}
          graph={graph}
          signalsSupported={signalsSupported}
          signalsCheckFailed={signalsCheckFailed}
          signalsFetching={signalsFetching}
          egoActive={graphView.egoActive}
          activeFocalId={graphView.activeFocal?.id}
          onCloseNode={() => setSelectedNode(null)}
          onCloseEdge={() => setSelectedEdge(null)}
          onOpenResourceDrawer={openResourceDrawer}
          onInspectK8sGraph={onInspectK8sScope ? handleInspectComponentK8s : undefined}
          onSelectPeerNode={navigateToNode}
          onFoldBackInfraNode={handleFoldBackInfraNode}
          onSetEgoFocalId={setEgoFocalId}
        />

        {/* Bottom-Left Infrastructure & Visibility Panel + Diagram Key */}
        {derived && (
          <ArchBottomOverlays
            showLegend={showLegend}
            showPlatformDrawer={showPlatformDrawer}
            showAllInfra={infraVisibility.showAll}
            autoShownInfra={derived.autoShownInfra}
            focusedDomainName={focusedDomain?.name ?? null}
            hideStandalone={hideStandalone}
            standaloneCount={derived.standaloneCount}
            nodeCount={derived.visibleNodes.length}
            edgeCount={derived.visibleEdges.length}
            collapsedCount={graph?.stats.collapsedCount}
            platformNodes={derived.platformNodes}
            visiblePlatformIds={derived.visiblePlatformIds}
            revealedPlatformIds={derived.revealedPlatformIds}
            platformGroups={platformGroups}
            onSetShowLegend={setShowLegend}
            onSetShowPlatformDrawer={setShowPlatformDrawer}
            onToggleHideStandalone={handleToggleHideStandalone}
            onToggleShowAllInfra={handleToggleShowAllInfra}
            onToggleInfraGroup={handleToggleInfraGroup}
            onToggleInfraNode={handleToggleInfraNode}
            onFocusInfraNode={handleFocusInfraNode}
          />
        )}
      </div>
    </div>
  )
}
