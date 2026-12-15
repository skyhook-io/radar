import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { ReactFlowProvider } from '@xyflow/react'
import '@xyflow/react/dist/style.css'
import { clsx } from 'clsx'
import {
  AlertTriangle,
  ArrowLeft,
  Blocks,
  Boxes,
  ChevronRight,
  ExternalLink,
  Layers,
  LayoutGrid,
  Network,
  RefreshCw,
  RotateCcw,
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
import { fetchJSON, useRadarFeature } from '../../api/client'
import { getApiBase } from '../../api/config'
import {
  isRadarFeatureUnsupported,
  shouldRetryRadarQuery,
} from '../../api/radarFeatures'
import { COMMUNITY_SLACK_URL } from '../community'
import { openExternal } from '../../utils/navigation'
import {
  EMPTY_INFRA_VISIBILITY,
  computeLensOverlay,
  deriveArchView,
  extractEgoSubgraph,
  infraDomainIdForGroup,
  infraGroupKeyForNode,
  layerLabel,
  loadArchOverrides,
  saveArchOverrides,
  selectTopDomainsForMap,
  type InfraVisibility,
} from './architectureModel'
import type {
  ArchDomain,
  ArchDomainEdge,
  ArchEdge,
  ArchEdgeKind,
  ArchGraph,
  ArchLayer,
  ArchLens,
  ArchNode,
  ArchUserOverrides,
} from './architectureTypes'
import {
  MAX_EXPAND_ALL_NODES,
  MAX_GRAPH_NODES,
  MAX_OVERVIEW_DOMAINS,
  domainSourceLabel,
  edgeKindDisplay,
  roleDisplayName,
  statusDotClass,
} from './architecture/constants'
import { NodeIcon } from './architecture/ArchNodes'
import { ArchitectureGraphSurface, SystemMapSurface } from './architecture/ArchSurfaces'
import { ArchBottomOverlays, ArchInspectorPanel } from './architecture/ArchInspector'
import { MAX_SEMANTIC_MAP_DOMAINS, MAX_SEMANTIC_MAP_NODES } from './architecture/semanticZoom'

export interface ArchitectureCanvasProps {
  namespaces: string[]
  topologyMode: TopologyMode
  onTopologyModeChange: (mode: TopologyMode) => void
  groupingMode: GroupingMode
  onGroupingModeChange: (mode: GroupingMode) => void
  showArchitectureMode?: boolean
  showFleetMode: boolean
  onNavigateToTraffic?: () => void
  onOpenResource: (node: TopologyNode) => void
  onViewInResources?: (target: { kind: string; namespace?: string; name: string; group?: string }) => void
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
  onViewInResources,
  onDownloadBlob,
  connectionState,
  topologyPaused,
  onTogglePause,
  clusterKey,
}: ArchitectureCanvasProps) {
  const [paneContainer, setPaneContainer] = useState<HTMLDivElement | null>(null)
  const [focusTarget, setFocusTarget] = useState<{
    id?: string
    domainId?: string
    fitAll?: boolean
    nonce: number
  } | null>(null)
  const [searchParams, setSearchParams] = useSearchParams()
  const rawLens = searchParams.get('lens')
  const activeLens: ArchLens =
    rawLens === 'health' || rawLens === 'policy' || rawLens === 'traffic' ? rawLens : 'structure'
  const setActiveLens = useCallback(
    (lens: ArchLens, opts?: { openDiagram?: boolean }) => {
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev)
          if (lens === 'structure') next.delete('lens')
          else next.set('lens', lens)
          if (opts?.openDiagram && lens !== 'structure') {
            next.set('archView', 'graph')
          }
          return next
        },
        { replace: true },
      )
    },
    [setSearchParams],
  )

  const archFeature = useRadarFeature('architecture')
  const archSignalsFeature = useRadarFeature('architectureSignals')
  const apiBase = getApiBase()
  const nsKey = namespaces.join(',')
  const scopeKey = `${apiBase}|${clusterKey ?? ''}|${nsKey}`
  const isClusterReady = Boolean(clusterKey)

  const focusedDomainId = searchParams.get('domain') || null
  const archViewParam = searchParams.get('archView')
  const displayModeOverride: 'domainMap' | 'overview' | 'graph' | null =
    archViewParam === 'domainMap' || archViewParam === 'overview' || archViewParam === 'graph'
      ? archViewParam
      : null

  const [overrides, setOverrides] = useState<ArchUserOverrides>(() =>
    clusterKey ? loadArchOverrides(clusterKey) : { layers: {}, hiddenIds: [] },
  )
  useEffect(() => {
    if (!clusterKey) return
    setOverrides(loadArchOverrides(clusterKey))
  }, [clusterKey])

  const updateOverrides = useCallback(
    (updater: (prev: ArchUserOverrides) => ArchUserOverrides) => {
      if (!clusterKey) return
      setOverrides((prev) => {
        const next = updater(prev)
        saveArchOverrides(clusterKey, next)
        return next
      })
    },
    [clusterKey],
  )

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
  const [collapseBackbones, setCollapseBackbones] = useState(true)
  const [hoveredBackboneId, setHoveredBackboneId] = useState<string | null>(null)
  const [egoFocalId, setEgoFocalId] = useState<string | null>(null)
  const [egoHops, setEgoHops] = useState<number>(1)
  const [forceExpandAll, setForceExpandAll] = useState(false)
  const [enabledEdgeKinds, setEnabledEdgeKinds] = useState<Record<ArchEdgeKind, boolean>>({
    observed: true,
    config: true,
    inferred: true,
  })
  const [selectedNodeId, setSelectedNodeId] = useState<string | null>(null)
  const [selectedEdgeId, setSelectedEdgeId] = useState<string | null>(null)
  const [domainSearch, setDomainSearch] = useState('')
  const preserveSelectionOnDomainSwitchRef = useRef(false)

  const lensNeedsSignals = activeLens === 'health' || activeLens === 'policy'
  const signalsSupported = archSignalsFeature.support !== 'unsupported'
  const signalsCheckFailed = archSignalsFeature.support === 'unknown' && archSignalsFeature.capabilitiesFailed
  // Updated right after single-source displayMode calculation below so baseQuery never
  // double-polls alongside signalsQuery (even on automatically selected Diagrams).
  const wantsSignalsRef = useRef(false)
  const hasBaseGraphRef = useRef(false)

  const {
    data: baseGraphRaw,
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
  // visibility never silently kicks the user out of Diagram into Overview/Groups.
  const baseDerived = useMemo(() => {
    if (!baseGraphRaw) return null
    return deriveArchView(baseGraphRaw, overrides, {
      focusedDomainId,
      enabledEdgeKinds,
      infraVisibility: EMPTY_INFRA_VISIBILITY,
    })
  }, [baseGraphRaw, overrides, focusedDomainId, enabledEdgeKinds])

  const hasViewFilter =
    hideStandalone ||
    infraVisibility.showAll ||
    infraVisibility.revealedGroups.length > 0 ||
    infraVisibility.revealedIds.length > 0

  // Effective base derivation (including currently revealed infra & standalone filter) validates
  // explicit user view switches such as Overview when revealed infra supplies cross-group edges.
  const effectiveBaseDerived = useMemo(() => {
    if (!baseGraphRaw) return null
    if (!hasViewFilter && baseDerived) return baseDerived
    return deriveArchView(baseGraphRaw, overrides, {
      focusedDomainId,
      enabledEdgeKinds,
      infraVisibility,
      hideStandalone,
    })
  }, [
    baseGraphRaw,
    hasViewFilter,
    baseDerived,
    overrides,
    focusedDomainId,
    enabledEdgeKinds,
    infraVisibility,
    hideStandalone,
  ])

  const baseHasDomainEdges = (baseDerived?.domainEdges?.length ?? 0) > 0
  const effectiveHasDomainEdges = (effectiveBaseDerived?.domainEdges?.length ?? 0) > 0
  const autoDisplayMode: 'domainMap' | 'overview' | 'graph' = useMemo(() => {
    if (!baseDerived) return 'graph'
    if (focusedDomainId || namespaces.length === 1 || baseDerived.domains.length <= 1) return 'graph'
    // Spatial semantic zoom handles multi-domain clusters up to 600 nodes / 120 groups directly
    // on the interactive map (collapsed districts mount zero child nodes until zoomed in).
    if (
      baseDerived.domains.length <= MAX_SEMANTIC_MAP_DOMAINS &&
      baseDerived.visibleNodes.length <= MAX_SEMANTIC_MAP_NODES
    ) {
      return 'graph'
    }
    return baseHasDomainEdges && baseDerived.domains.length <= 36 ? 'domainMap' : 'overview'
  }, [baseDerived, focusedDomainId, namespaces.length, baseHasDomainEdges])

  // Validate saved URL archView against effective graph capabilities (including revealed infra).
  const validatedDisplayModeOverride =
    displayModeOverride === 'domainMap' && !effectiveHasDomainEdges ? null : displayModeOverride
  const displayMode = focusedDomainId
    ? 'graph'
    : (validatedDisplayModeOverride ?? autoDisplayMode)

  const wantsSignals =
    lensNeedsSignals &&
    signalsSupported &&
    !signalsCheckFailed &&
    Boolean(baseDerived) &&
    displayMode === 'graph'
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
      void refetch()
    } else if (topologyPaused && liveGraphExact && frozenSnapshot?.scopeKey !== snapshotKey) {
      setFrozenSnapshot({ scopeKey: snapshotKey, graph: liveGraphExact })
    }
    prevPausedRef.current = topologyPaused
  }, [topologyPaused, liveGraph, liveGraphExact, snapshotKey, frozenSnapshot?.scopeKey, refetch])

  const handleManualRefresh = useCallback(() => {
    if (archSignalsFeature.capabilitiesFailed) {
      void archSignalsFeature.refetchCapabilities()
    }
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
  }, [refetch, snapshotKey, archSignalsFeature])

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
    (mode: 'domainMap' | 'overview' | 'graph' | null, opts?: { replace?: boolean }) => {
      if (mode && mode !== 'graph') {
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
    }
  }, [nsKey, clusterKey, setSearchParams])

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
    if (graph === baseGraphRaw && effectiveBaseDerived) return effectiveBaseDerived
    return deriveArchView(graph, overrides, {
      focusedDomainId,
      enabledEdgeKinds,
      infraVisibility,
      hideStandalone,
    })
  }, [
    graph,
    baseGraphRaw,
    effectiveBaseDerived,
    overrides,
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

  const effectiveDomainEdges = useMemo(() => derived?.domainEdges ?? [], [derived])
  const hasDomainEdges = effectiveDomainEdges.length > 0

  const overviewMapSelection = useMemo(() => {
    if (!derived) {
      return {
        domains: [] as ArchDomain[],
        omittedCount: 0,
        backboneNodes: [] as ArchNode[],
        externalNodes: [] as ArchNode[],
        domainEdges: [] as ArchDomainEdge[],
      }
    }
    const sel = selectTopDomainsForMap(derived.domains, effectiveDomainEdges, MAX_OVERVIEW_DOMAINS)
    const keptDomainIds = new Set(sel.domains.map((d) => d.id))
    const touchedIds = new Set<string>(keptDomainIds)
    const filteredEdges = effectiveDomainEdges.filter(
      (e) => keptDomainIds.has(e.source) || keptDomainIds.has(e.target),
    )
    for (const e of filteredEdges) {
      touchedIds.add(e.source)
      touchedIds.add(e.target)
    }
    // Bound externals and backbones in Overview to only those touching the top domains
    // (capped at 24 externals so Overview never hands hundreds of external boxes to ELK).
    const backboneNodes = derived.backboneNodes.filter((b) => touchedIds.has(b.id)).slice(0, 16)
    const externalNodes = derived.visibleNodes
      .filter((n) => n.layer === 'external' && touchedIds.has(n.id))
      .slice(0, 24)
    const present = new Set<string>([
      ...sel.domains.map((d) => d.id),
      ...backboneNodes.map((b) => b.id),
      ...externalNodes.map((x) => x.id),
    ])
    return {
      domains: sel.domains,
      omittedCount: sel.omittedCount,
      backboneNodes,
      externalNodes,
      domainEdges: filteredEdges.filter((e) => present.has(e.source) && present.has(e.target)),
    }
  }, [derived, effectiveDomainEdges])

  // Only extract shared backbones into the top rail when they actually have >= 3 callers
  // in the current visible scope (so focusing a single group shows its DB/queue directly).
  const activeBackboneNodes = useMemo(() => {
    if (!derived) return [] as ArchNode[]
    return derived.backboneNodes.filter(
      (b) => (derived.backboneCallers.get(b.id)?.size ?? 0) >= 3,
    )
  }, [derived])

  // Compute Graph-mode nodes/edges after optional Shared Backbone extraction and Level-3 Ego safety valve.
  const graphView = useMemo(() => {
    if (!derived) {
      return { nodes: [] as ArchNode[], edges: [] as ArchEdge[], egoActive: false, totalBeforeEgo: 0, activeFocal: null as ArchNode | null }
    }
    let nodes = derived.visibleNodes
    let edges = derived.visibleEdges
    if (collapseBackbones && activeBackboneNodes.length > 0) {
      const bbSet = new Set(activeBackboneNodes.map((n) => n.id))
      nodes = nodes.filter((n) => !bbSet.has(n.id))
      edges = edges.filter((e) => !bbSet.has(e.source) && !bbSet.has(e.target))
    }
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
        const preferred = nodes.filter((n) => n.layer === 'service' || n.layer === 'entry')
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
        return { nodes: ego.nodes, edges: ego.edges, egoActive: true, totalBeforeEgo, activeFocal: focal }
      }
    }
    return { nodes, edges, egoActive: false, totalBeforeEgo, activeFocal: null }
  }, [derived, activeBackboneNodes, collapseBackbones, forceExpandAll, egoFocalId, egoHops, focusedDomainId])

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
        description: 'Default map of routes and links',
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
      {
        value: 'traffic',
        label: 'Traffic',
        description: graph?.trafficActive
          ? 'Live RPS, error rate, and max p95'
          : 'Live flow volume when traffic is active',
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
      return { infra: 0, rail: 0, standalone: 0, user: 0 }
    }
    const infra = derived.hiddenPlatformNodes.filter(isFaultyNode).length
    const rail = collapseBackbones ? activeBackboneNodes.filter(isFaultyNode).length : 0
    let standalone = 0
    if (hideStandalone && derived.hiddenStandaloneIds.size > 0) {
      for (const id of derived.hiddenStandaloneIds) {
        const n = derived.effectiveById.get(id)
        if (n && isFaultyNode(n)) standalone++
      }
    }
    const user = derived.hiddenUserNodes.filter(isFaultyNode).length
    return { infra, rail, standalone, user }
  }, [derived, collapseBackbones, activeBackboneNodes, hideStandalone, isFaultyNode])

  const lensOverlay = useMemo(
    () =>
      displayMode === 'graph' && graph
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
            hiddenRailFaultCount: hiddenFaultCounts.rail,
            hiddenStandaloneFaultCount: hiddenFaultCounts.standalone,
            hiddenUserFaultCount: hiddenFaultCounts.user,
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

  const handleSelectSystemNode = useCallback(
    (n: ArchNode | null) => {
      setSelectedEdge(null)
      setSelectedNode(n)
    },
    [setSelectedEdge, setSelectedNode],
  )

  const backboneHighlightSet = useMemo(() => {
    if (!hoveredBackboneId || !derived) return null
    return derived.backboneCallers.get(hoveredBackboneId) ?? null
  }, [hoveredBackboneId, derived])

  const domainTechsMap = useMemo(() => {
    const map = new Map<string, string[]>()
    if (!graph || !derived) return map
    const byId = new Map(graph.nodes.map((n) => [n.id, n]))
    for (const d of derived.domains) {
      const techs = new Set<string>()
      for (const id of d.nodeIds) {
        const n = byId.get(id)
        if (n?.tech && n.tech !== 'ingress') techs.add(n.tech)
      }
      map.set(d.id, Array.from(techs))
    }
    return map
  }, [graph, derived])

  const focusedDomain = useMemo(
    () => derived?.domains.find((d) => d.id === focusedDomainId) ?? null,
    [derived, focusedDomainId],
  )

  // If the URL has a ?domain= that no longer exists in the loaded cluster, clear it cleanly.
  useEffect(() => {
    if (derived && focusedDomainId && !derived.domains.some((d) => d.id === focusedDomainId)) {
      setFocusedDomainId(null, { replace: true })
    }
  }, [derived, focusedDomainId, setFocusedDomainId])

  const savedEditsCount =
    Object.keys(overrides.layers).length + overrides.hiddenIds.length

  // Adapt Architecture nodes for TopologySearch (`/` shortcut + jump-to-node across all zoom levels)
  const archNodeById = useMemo(() => {
    const m = new Map<string, ArchNode>()
    if (!graph) return m
    for (const n of graph.nodes) m.set(n.id, n)
    return m
  }, [graph])

  // Group non-user-hidden platform nodes by namespace for the Visibility panel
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
      derived.hiddenUserNodes.length === 0 &&
      derived.standaloneCount === 0 &&
      !hideStandalone &&
      savedEditsCount === 0
    ) {
      setShowPlatformDrawer(false)
    }
  }, [showPlatformDrawer, derived, hideStandalone, savedEditsCount])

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
            (displayMode !== 'graph' && Boolean(derived) && derived!.visibleNodes.length > MAX_GRAPH_NODES))

        if (shouldFocusTargetDomain && targetDomainId) {
          preserveSelectionOnDomainSwitchRef.current = true
          setEgoFocalId(eff.id)
          setForceExpandAll(false)
          setSearchParams(
            (prev) => {
              const next = new URLSearchParams(prev)
              next.set('domain', targetDomainId)
              next.set('archView', 'graph')
              return next
            },
            { replace: false },
          )
        } else if (focusedDomainId || displayMode !== 'graph') {
          preserveSelectionOnDomainSwitchRef.current = true
          setEgoFocalId(eff.id)
          setForceExpandAll(false)
          setSearchParams(
            (prev) => {
              const next = new URLSearchParams(prev)
              next.delete('domain')
              next.set('archView', 'graph')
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
      setFocusTarget((prev) => ({ id: eff.id, nonce: (prev?.nonce ?? 0) + 1 }))
    },
    [focusedDomainId, derived, connectsToFocusedDomain, displayMode, graphView, setSearchParams],
  )

  const setNodeLayer = useCallback(
    (nodeId: string, layer: ArchLayer) => {
      const rawNode = archNodeById.get(nodeId)
      const detected = rawNode?.layer
      const prevEff = derived?.effectiveById.get(nodeId)
      const wasAutoShown = Boolean(derived?.autoShownInfra)

      updateOverrides((prev) => {
        const nextLayers = { ...prev.layers }
        if (detected && layer === detected) {
          delete nextLayers[nodeId]
        } else {
          nextLayers[nodeId] = layer
        }
        return {
          ...prev,
          layers: nextLayers,
          hiddenIds: prev.hiddenIds.filter((id) => id !== nodeId),
        }
      })

      // Decouple Role from Visibility:
      // 1) Reclassifying a visible card to Infrastructure keeps it ephemerally revealed
      //    so it never vanishes out from under the Inspector.
      if (layer === 'platform') {
        setInfraVisibility((prev) => {
          if (prev.showAll || prev.revealedIds.includes(nodeId)) return prev
          return { ...prev, revealedIds: [...prev.revealedIds, nodeId] }
        })
      }
      // 2) Promoting a card out of Infrastructure inside an auto-shown infra scope preserves
      //    the remaining visible infrastructure instead of collapsing the rest of the screen.
      if (layer !== 'platform' && wasAutoShown) {
        setInfraVisibility((prev) =>
          prev.showAll ? prev : { showAll: true, revealedGroups: [], revealedIds: [] },
        )
      }
      // 3) Promoting a card while isolated on its dom:infra:<ns> group moves it out of that
      //    infra domain — preserve selection by switching to Diagram so the Inspector stays open.
      if (
        layer !== 'platform' &&
        prevEff?.layer === 'platform' &&
        focusedDomainId?.startsWith('dom:infra:')
      ) {
        preserveSelectionOnDomainSwitchRef.current = true
        setSearchParams(
          (prev) => {
            const next = new URLSearchParams(prev)
            next.delete('domain')
            next.set('archView', 'graph')
            return next
          },
          { replace: true },
        )
      }
    },
    [archNodeById, derived, focusedDomainId, updateOverrides, setSearchParams],
  )

  const restoreDetectedLayer = useCallback(
    (nodeId: string) => {
      const detected = archNodeById.get(nodeId)?.layer
      if (detected) {
        setNodeLayer(nodeId, detected)
        return
      }
      updateOverrides((prev) => {
        if (!(nodeId in prev.layers)) return prev
        const nextLayers = { ...prev.layers }
        delete nextLayers[nodeId]
        return { ...prev, layers: nextLayers }
      })
    },
    [archNodeById, setNodeLayer, updateOverrides],
  )

  const toggleHideNode = useCallback(
    (nodeId: string, hide: boolean) => {
      updateOverrides((prev) => ({
        ...prev,
        hiddenIds: hide
          ? Array.from(new Set([...prev.hiddenIds, nodeId]))
          : prev.hiddenIds.filter((id) => id !== nodeId),
      }))
      if (hide) {
        setSelectedNode(null)
      }
    },
    [updateOverrides, setSelectedNode],
  )

  const handleToggleHideStandalone = useCallback(() => {
    setHideStandalone((prev) => !prev)
    if (displayMode === 'graph') {
      setFocusTarget((prev) => ({ fitAll: true, nonce: (prev?.nonce ?? 0) + 1 }))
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
      if (displayMode === 'graph') {
        setFocusTarget((prev) => ({ fitAll: true, nonce: (prev?.nonce ?? 0) + 1 }))
      }
    } else {
      setInfraVisibility({ showAll: true, revealedGroups: [], revealedIds: [] })
      if (displayMode === 'graph' && !focusedDomainId) {
        setFocusTarget((prev) => ({ fitAll: true, nonce: (prev?.nonce ?? 0) + 1 }))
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
              next.set('archView', 'graph')
              return next
            },
            { replace: false },
          )
        }
        if (displayMode === 'graph' && (!focusedDomainId || !connectedToCurrent)) {
          setFocusTarget((prev) => ({ domainId: targetDomainId, nonce: (prev?.nonce ?? 0) + 1 }))
        }
      } else if (displayMode === 'graph') {
        setFocusTarget((prev) => ({ fitAll: true, nonce: (prev?.nonce ?? 0) + 1 }))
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
              next.set('archView', 'graph')
              return next
            },
            { replace: false },
          )
        }
        if (displayMode === 'graph') {
          setFocusTarget((prev) => ({ id: nodeId, nonce: (prev?.nonce ?? 0) + 1 }))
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
      if (displayMode === 'graph') {
        setFocusTarget((prev) => ({ fitAll: true, nonce: (prev?.nonce ?? 0) + 1 }))
      }
    },
    [handleToggleInfraNode, setSelectedNode, displayMode],
  )

  const handleRestoreUserHiddenNode = useCallback(
    (nodeId: string) => {
      const eff = derived?.effectiveById.get(nodeId)
      updateOverrides((prev) => ({
        ...prev,
        hiddenIds: prev.hiddenIds.filter((id) => id !== nodeId),
      }))
      if (eff?.layer === 'platform') {
        setInfraVisibility((prev) => ({
          ...prev,
          revealedIds: Array.from(new Set([...prev.revealedIds, nodeId])),
        }))
      }
      if (eff) {
        const visibleInCurrentFocus =
          !focusedDomainId ||
          eff.domainId === focusedDomainId ||
          connectsToFocusedDomain(new Set([nodeId]))
        if (displayMode === 'graph' && visibleInCurrentFocus) {
          setFocusTarget((prev) => ({ id: nodeId, nonce: (prev?.nonce ?? 0) + 1 }))
        }
      }
    },
    [derived, updateOverrides, focusedDomainId, connectsToFocusedDomain, displayMode],
  )

  const handleRestoreAllUserHidden = useCallback(() => {
    const scopeHiddenIds = new Set((derived?.hiddenUserNodes ?? []).map((n) => n.id))
    if (scopeHiddenIds.size === 0) return
    const platformRestoredIds = (derived?.hiddenUserNodes ?? [])
      .filter((n) => n.layer === 'platform')
      .map((n) => n.id)
    // Only restore components hidden in the CURRENT scope so filtering to namespace A
    // never silently wipes saved hides in namespace B.
    updateOverrides((prev) => ({
      ...prev,
      hiddenIds: prev.hiddenIds.filter((id) => !scopeHiddenIds.has(id)),
    }))
    if (platformRestoredIds.length > 0) {
      setInfraVisibility((prev) => ({
        ...prev,
        revealedIds: Array.from(new Set([...prev.revealedIds, ...platformRestoredIds])),
      }))
    }
  }, [derived, updateOverrides])

  const handleResetSavedEdits = useCallback(() => {
    updateOverrides(() => ({ layers: {}, hiddenIds: [] }))
    setSelectedNode(null)
  }, [updateOverrides, setSelectedNode])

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

  // Universal `/` search across ALL components in scope — including folded Infrastructure,
  // hidden standalone components, and user-hidden items — keeping data.namespace pure so
  // `namespace/name` queries match!
  const searchVisibleNodes = useMemo<TopologyNode[]>(() => {
    if (!derived) return []
    const hiddenSet = new Set(overrides.hiddenIds)
    const out: TopologyNode[] = []
    for (const n of derived.effectiveById.values()) {
      const isUserHidden = hiddenSet.has(n.id)
      const isFoldedInfra = !isUserHidden && n.layer === 'platform' && !derived.visiblePlatformIds.has(n.id)
      const isHiddenStandalone = !isUserHidden && derived.hiddenStandaloneIds.has(n.id)
      const visibilityBadge = isUserHidden
        ? 'Hidden by you'
        : isHiddenStandalone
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
  }, [derived, overrides.hiddenIds])

  const searchAllNodes = searchVisibleNodes

  const handleSearchSelect = useCallback(
    (node: TopologyNode) => {
      const eff = derived?.effectiveById.get(node.id) ?? archNodeById.get(node.id)
      if (!eff) return

      const isUserHidden = overrides.hiddenIds.includes(eff.id)
      if (isUserHidden) {
        updateOverrides((prev) => ({
          ...prev,
          hiddenIds: prev.hiddenIds.filter((id) => id !== eff.id),
        }))
      }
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
    [derived, archNodeById, overrides.hiddenIds, hideStandalone, updateOverrides, navigateToNode],
  )

  return (
    <div
      ref={setPaneContainer}
      className="relative flex flex-1 flex-col w-full h-full min-w-0 min-h-0 bg-theme-base overflow-hidden"
    >
      {/* Top toolbar — 3 distinct visual zones separated by subtle hairlines */}
      <div className="z-20 flex items-center justify-between gap-3 px-4 py-2 border-b border-theme-border bg-theme-surface/95 backdrop-blur flex-wrap">
        <div className="flex items-center gap-2.5 flex-wrap min-w-0">
          {/* Zone 1: Identity / Breadcrumb + passive status metadata (plain text, never pill-styled) */}
          <div className="flex items-center gap-2 min-w-0">
            {focusedDomain ? (
              <Tooltip content="Return to all groups (or press browser Back)" position="bottom">
                <button
                  type="button"
                  onClick={() => setFocusedDomainId(null)}
                  className="flex items-center gap-1.5 px-2 py-1 rounded-md text-xs font-medium text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-hover transition-colors"
                >
                  <ArrowLeft className="w-3.5 h-3.5" />
                  All Groups
                </button>
              </Tooltip>
            ) : (
              <div className="flex items-center gap-1.5 shrink-0">
                <span className="flex items-center text-skyhook-500 shrink-0" aria-hidden="true">
                  <Blocks className="w-4 h-4" />
                </span>
                <Tooltip
                  position="bottom"
                  delay={150}
                  className="!p-3 !max-w-[300px]"
                  content={
                    <div className="space-y-2 text-left leading-relaxed">
                      <div className="font-semibold text-theme-text-primary">
                        Architecture view (Beta)
                      </div>
                      <p className="text-[11px] text-theme-text-secondary">
                        Inferred from cluster routes, Services, app config, and live traffic when available.
                        Heuristics can miss links or misclassify custom workloads on some clusters — click any
                        card to adjust its role locally.
                      </p>
                      <div className="pt-1.5 border-t border-theme-border flex items-center gap-3 text-[11px]">
                        <button
                          type="button"
                          onClick={() => openExternal(COMMUNITY_SLACK_URL)}
                          className="inline-flex items-center gap-1 font-medium text-accent-text hover:underline"
                        >
                          Share feedback on Slack
                          <ExternalLink className="w-3 h-3" />
                        </button>
                        <button
                          type="button"
                          onClick={() =>
                            openExternal(
                              'https://github.com/skyhook-io/radar/issues/new?labels=enhancement&title=%5BArchitecture%5D+',
                            )
                          }
                          className="inline-flex items-center gap-1 text-theme-text-secondary hover:text-theme-text-primary hover:underline"
                        >
                          GitHub issue
                          <ExternalLink className="w-3 h-3" />
                        </button>
                      </div>
                    </div>
                  }
                >
                  <span tabIndex={0} className="cursor-help select-none">
                    <Badge tone="accent1" size="sm">Beta</Badge>
                  </span>
                </Tooltip>
              </div>
            )}

            {focusedDomain && (
              <div className="flex items-center gap-1.5 text-xs">
                <ChevronRight className="w-3.5 h-3.5 text-theme-text-tertiary" />
                <span className="font-semibold text-theme-text-primary">{focusedDomain.name}</span>
                {domainSourceLabel(focusedDomain.source) && (
                  <Badge tone="structural" size="sm">
                    {domainSourceLabel(focusedDomain.source)}
                  </Badge>
                )}
              </div>
            )}

            {derived && (
              <div className="flex items-center gap-1.5 text-[11px] text-theme-text-tertiary pl-0.5">
                <Tooltip
                  content={
                    graph?.stats.collapsedCount
                      ? `${derived.visibleNodes.length} components, ${derived.visibleEdges.length} connections (${graph.stats.collapsedCount} duplicates/shards combined)`
                      : `${derived.visibleNodes.length} components · ${derived.visibleEdges.length} connections`
                  }
                  position="bottom"
                >
                  <span className="tabular-nums whitespace-nowrap">
                    {derived.visibleNodes.length} nodes · {derived.visibleEdges.length} links
                  </span>
                </Tooltip>
                {graph && (() => {
                  const cov = graph.coverage
                  const hasPartial = Boolean(cov?.partialReasons && cov.partialReasons.length > 0)
                  const notConn = cov?.trafficStatus === 'not_connected'
                  const truncated = Boolean(cov?.truncatedFlows)
                  const label = graph.trafficActive
                    ? truncated
                      ? `Live (${graph.trafficSource}, sampled)`
                      : `Live (${graph.trafficSource})`
                    : hasPartial
                      ? 'Partial'
                      : 'Config only'
                  const tip = hasPartial
                    ? `${cov!.partialReasons!.join(' · ')}`
                    : graph.trafficActive
                      ? truncated
                        ? `Showing sampled live traffic from ${graph.trafficSource} (capped at 2,000 flows) combined with routes and inferred links.`
                        : `Showing live network traffic from ${graph.trafficSource} combined with routes and inferred links.`
                      : notConn
                        ? `${graph.trafficSource ?? 'Traffic source'} is installed but not connected — open Live Traffic to connect. Currently showing routes and inferred links.`
                        : 'Mapped from Ingress/Gateway routes, Services, and inferred app config (connect Hubble, Istio, or Caretta in Live Traffic to add live flows).'
                  return (
                    <>
                      <span>·</span>
                      <Tooltip content={tip} position="bottom">
                        <span className="inline-flex items-center gap-1.5 text-theme-text-secondary whitespace-nowrap cursor-help">
                          <span
                            className={clsx(
                              'h-1.5 w-1.5 rounded-full shrink-0',
                              hasPartial
                                ? 'bg-amber-500'
                                : graph.trafficActive
                                  ? 'bg-emerald-500'
                                  : 'bg-skyhook-500',
                            )}
                          />
                          {label}
                        </span>
                      </Tooltip>
                    </>
                  )
                })()}
              </div>
            )}
          </div>

          {/* Zone 2: View Switcher (segmented control, clearly separated from metadata) */}
          {derived && !focusedDomain && derived.domains.length > 1 && (
            <>
              <div className="h-4 w-px bg-theme-border shrink-0" aria-hidden="true" />
              <div
                className="flex items-center gap-0.5 p-0.5 rounded-lg bg-theme-well border border-theme-border"
                role="tablist"
                aria-label="Architecture view level"
              >
                {hasDomainEdges && (
                  <Tooltip
                    content="High-level map of how groups connect to each other and external services"
                    position="bottom"
                  >
                    <button
                      type="button"
                      role="tab"
                      aria-selected={displayMode === 'domainMap'}
                      onClick={() => setDisplayModeOverride('domainMap')}
                      className={clsx(
                        'flex items-center gap-1.5 px-2.5 py-1 text-[11px] rounded-md transition-colors',
                        displayMode === 'domainMap'
                          ? 'bg-theme-surface text-theme-text-primary shadow-theme-sm font-semibold'
                          : 'text-theme-text-secondary hover:text-theme-text-primary',
                      )}
                    >
                      <Boxes className="w-3.5 h-3.5" />
                      Overview
                    </button>
                  </Tooltip>
                )}
                <Tooltip content="Browse all application groups as searchable summary cards" position="bottom">
                  <button
                    type="button"
                    role="tab"
                    aria-selected={displayMode === 'overview'}
                    onClick={() => setDisplayModeOverride('overview')}
                    className={clsx(
                      'flex items-center gap-1.5 px-2.5 py-1 text-[11px] rounded-md transition-colors whitespace-nowrap',
                      displayMode === 'overview'
                        ? 'bg-theme-surface text-theme-text-primary shadow-theme-sm font-semibold'
                        : 'text-theme-text-secondary hover:text-theme-text-primary',
                    )}
                  >
                    <LayoutGrid className="w-3.5 h-3.5" />
                    Groups ({derived.domains.length})
                  </button>
                </Tooltip>
                <Tooltip content="See all services, databases, entries, and connections together" position="bottom">
                  <button
                    type="button"
                    role="tab"
                    aria-selected={displayMode === 'graph'}
                    onClick={() => setDisplayModeOverride('graph')}
                    className={clsx(
                      'flex items-center gap-1.5 px-2.5 py-1 text-[11px] rounded-md transition-colors whitespace-nowrap',
                      displayMode === 'graph'
                        ? 'bg-theme-surface text-theme-text-primary shadow-theme-sm font-semibold'
                        : 'text-theme-text-secondary hover:text-theme-text-primary',
                    )}
                  >
                    <Network className="w-3.5 h-3.5" />
                    Diagram
                  </button>
                </Tooltip>
              </div>
            </>
          )}

          {/* Zone 2b: Shared SelectMenu for mutually-exclusive Architecture lenses (accessible from Overview, Groups, and Diagram) */}
          {derived && (
            <>
              <div className="h-4 w-px bg-theme-border shrink-0" aria-hidden="true" />
              <SelectMenu
                ariaLabel="Architecture overlay lens"
                value={displayMode === 'graph' ? activeLens : 'structure'}
                options={lensOptions}
                onChange={(next) => {
                  const chosen =
                    next === 'health' || next === 'policy' || next === 'traffic' ? next : 'structure'
                  setActiveLens(chosen, { openDiagram: displayMode !== 'graph' && chosen !== 'structure' })
                }}
                className="w-[10.5rem] shrink-0"
              />
            </>
          )}

          {/* Zone 3: Line Filters (only when >=2 line types exist; flat legend-style toggles with line swatches) */}
          {(() => {
            if (!derived || displayMode !== 'graph') return null
            const presentKinds = (['observed', 'config', 'inferred'] as ArchEdgeKind[]).filter(
              (kind) => derived.edgeCounts[kind] > 0,
            )
            if (presentKinds.length < 2) return null
            return (
              <>
                <div className="h-4 w-px bg-theme-border shrink-0" aria-hidden="true" />
                <div className="flex items-center gap-1">
                  <span className="hidden 2xl:inline text-[11px] text-theme-text-tertiary mr-0.5">Lines:</span>
                  {presentKinds.map((kind) => {
                    const meta = edgeKindDisplay(kind)
                    const count = derived.edgeCounts[kind]
                    const active = enabledEdgeKinds[kind]
                    return (
                      <Tooltip
                        key={kind}
                        content={`${active ? 'Hide' : 'Show'} ${meta.label.toLowerCase()} — ${meta.tip}`}
                        position="bottom"
                      >
                        <button
                          type="button"
                          onClick={() =>
                            setEnabledEdgeKinds((prev) => ({ ...prev, [kind]: !prev[kind] }))
                          }
                          className={clsx(
                            'px-2 py-1 rounded-md text-[11px] transition-colors flex items-center gap-1.5',
                            active
                              ? 'text-theme-text-primary hover:bg-theme-hover font-medium'
                              : 'text-theme-text-disabled hover:text-theme-text-secondary hover:bg-theme-hover/50 line-through',
                          )}
                        >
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
                          <span className="text-[10px] text-theme-text-tertiary">{count}</span>
                        </button>
                      </Tooltip>
                    )
                  })}
                </div>
              </>
            )
          })()}
        </div>

        <div className="flex items-center gap-2">
          {derived && searchVisibleNodes.length > 0 && (
            <TopologySearch
              nodes={searchVisibleNodes}
              allNodes={searchAllNodes}
              viewModeLabel="Architecture"
              onNodeSelect={handleSearchSelect}
              overlayContainer={paneContainer}
            />
          )}
          <Tooltip content="Refresh architecture diagram" position="bottom">
            <button
              type="button"
              onClick={handleManualRefresh}
              disabled={isFetching}
              className="p-1.5 rounded-lg border border-theme-border bg-theme-surface text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-hover transition-colors disabled:opacity-50"
            >
              <RefreshCw className={clsx('w-3.5 h-3.5', isFetching && 'animate-spin')} />
            </button>
          </Tooltip>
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
                paused={topologyPaused}
                connectionState={connectionState}
              />
            }
          />
        </div>
      </div>

      {/* Shared Services Rail (keeps high fan-in hubs like auth/kafka from tangling the diagram) */}
      {derived && displayMode === 'graph' && activeBackboneNodes.length > 0 && (
        <div className="z-10 flex items-center justify-between gap-2 px-4 py-1.5 border-b border-theme-border bg-theme-well/80 text-xs flex-wrap">
          <div className="flex items-center gap-2 flex-wrap min-w-0">
            <Tooltip
              content="Services called by many components are kept here to avoid crossing lines. Hover one to highlight all its callers."
              position="bottom"
            >
              <span className="text-[11px] font-semibold text-theme-text-secondary shrink-0">
                Shared services:
              </span>
            </Tooltip>
            {activeBackboneNodes.map((b) => {
              const callerCount = derived.backboneCallers.get(b.id)?.size ?? b.callerCount ?? 0
              const active = hoveredBackboneId === b.id || selectedNode?.id === b.id
              return (
                <Tooltip
                  key={b.id}
                  content={`Hover to spotlight ${callerCount} ${callerCount === 1 ? 'caller' : 'callers'}; click for details`}
                  position="bottom"
                >
                  <button
                    type="button"
                    onMouseEnter={() => setHoveredBackboneId(b.id)}
                    onMouseLeave={() => setHoveredBackboneId(null)}
                    onClick={() => {
                      setSelectedEdge(null)
                      setSelectedNode(b)
                    }}
                    className={clsx(
                      'flex items-center gap-1.5 px-2.5 py-0.5 rounded-full border text-[11px] transition-colors',
                      active
                        ? 'bg-skyhook-600/15 border-skyhook-500 text-accent-text font-medium'
                        : 'bg-theme-surface border-theme-border text-theme-text-primary hover:border-skyhook-500/60',
                    )}
                  >
                    <span className={clsx('h-2 w-2 rounded-full shrink-0', statusDotClass(b.status))} />
                    <NodeIcon layer={b.layer} tech={b.tech} />
                    <span>{b.name}</span>
                    <span className="text-[10px] text-theme-text-tertiary">
                      · {callerCount} {callerCount === 1 ? 'caller' : 'callers'}
                    </span>
                  </button>
                </Tooltip>
              )
            })}
          </div>
          <button
            type="button"
            onClick={() => setCollapseBackbones((v) => !v)}
            className="text-[11px] text-theme-text-secondary hover:text-theme-text-primary underline underline-offset-2 shrink-0"
          >
            {collapseBackbones ? 'Show all lines' : 'Keep diagram clean'}
          </button>
        </div>
      )}

      {/* Active Lens Summary Strip (only shown when a non-default lens is active) */}
      {derived && displayMode === 'graph' && lensOverlay && (
        <div className="z-10 flex items-center justify-between gap-3 px-4 py-1.5 border-b border-theme-border bg-theme-well/80 text-xs flex-wrap">
          <div className="flex items-center gap-2 flex-wrap min-w-0">
            <Badge tone="accent1" size="sm">
              {activeLens === 'health'
                ? 'Health & Changes'
                : activeLens === 'policy'
                  ? 'Entry & Policy'
                  : 'Traffic'}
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
          <button
            type="button"
            onClick={() => setActiveLens('structure')}
            className="text-[11px] text-theme-text-secondary hover:text-theme-text-primary underline underline-offset-2 shrink-0"
          >
            Back to Structure
          </button>
        </div>
      )}

      {/* Level-3 Ego Focus Safety Valve Banner (when a single view exceeds MAX_GRAPH_NODES components) */}
      {derived && displayMode === 'graph' && graphView.egoActive && graphView.activeFocal && (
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

      {/* Stale-data notice when a background refresh fails (keeps the last good graph visible!) */}
      {error && graph && !isRadarFeatureUnsupported(error, 'architecture') && (
        <div className="z-10 flex items-center justify-between gap-2 px-4 py-1.5 border-b border-amber-500/30 bg-amber-500/10 text-xs">
          <span className="text-theme-text-primary">
            Refresh failed ({error instanceof Error ? error.message : 'unknown error'}) — showing last loaded architecture.
          </span>
          <button
            type="button"
            onClick={handleManualRefresh}
            className="text-[11px] font-medium text-accent-text hover:underline shrink-0"
          >
            Retry
          </button>
        </div>
      )}

      {/* Main Content Area */}
      <div className="relative flex-1 flex min-h-0 min-w-0">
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
        ) : (!isClusterReady || isLoading) && !graph ? (
          <div className="flex-1 flex items-center justify-center">
            <PaneLoader label="Analyzing cluster architecture…" />
          </div>
        ) : error && !graph ? (
          <div className="flex-1 flex items-center justify-center p-6">
            <div className="max-w-md rounded-xl border border-theme-border bg-theme-surface p-6 text-center">
              <p className="text-sm font-medium text-theme-text-primary mb-1">
                Could not load architecture
              </p>
              <p className="text-xs text-theme-text-secondary mb-4">
                {error instanceof Error ? error.message : 'Unknown error'}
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
                {graph?.coverage?.partialReasons?.some((r) => /No accessible namespaces/i.test(r))
                  ? 'No accessible namespaces'
                  : hideStandalone && derived && derived.standaloneCount > 0
                    ? `All ${derived.standaloneCount} components in this scope are standalone`
                    : derived && derived.hiddenUserNodes.length > 0
                      ? `All ${derived.hiddenUserNodes.length} components in this scope are hidden`
                      : 'No workloads in current scope'}
              </p>
              <p className="text-xs text-theme-text-secondary">
                {graph?.coverage?.partialReasons?.some((r) => /No accessible namespaces/i.test(r))
                  ? 'Your current account does not have read access to any namespaces in this scope.'
                  : hideStandalone && derived && derived.standaloneCount > 0
                    ? 'None of the components in this scope have detected links yet. Show standalone components to inspect them.'
                    : derived && derived.hiddenUserNodes.length > 0
                      ? 'You hid every component in this view. Restore them to bring the architecture diagram back.'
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
              ) : derived && derived.hiddenUserNodes.length > 0 ? (
                <button
                  type="button"
                  onClick={handleRestoreAllUserHidden}
                  className="btn-brand inline-flex items-center gap-1.5 px-3 py-1.5 text-xs mt-2"
                >
                  <RotateCcw className="w-3.5 h-3.5" />
                  Restore all hidden ({derived.hiddenUserNodes.length})
                </button>
              ) : null}
            </div>
          </div>
        ) : displayMode === 'domainMap' && graph ? (
          /* LEVEL-1 INTER-DOMAIN SYSTEM MAP (C4 Context Map with aggregated cross-domain arrows) */
          <ReactFlowProvider>
            <SystemMapSurface
              domains={overviewMapSelection.domains}
              totalDomainCount={derived.domains.length}
              omittedDomainCount={overviewMapSelection.omittedCount}
              domainEdges={overviewMapSelection.domainEdges}
              backboneNodes={overviewMapSelection.backboneNodes}
              externalNodes={overviewMapSelection.externalNodes}
              domainTechs={domainTechsMap}
              onFocusDomain={handleFocusDomain}
              onShowAllGroups={() => setDisplayModeOverride('overview')}
              onSelectNode={handleSelectSystemNode}
              onDownloadBlob={onDownloadBlob}
              paused={topologyPaused}
              onTogglePause={onTogglePause}
            />
          </ReactFlowProvider>
        ) : displayMode === 'overview' ? (
          /* GROUP OVERVIEW GRID (auto-used on large clusters with dozens of namespaces) */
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
                          {d.counts.platform > 0 && (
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
              onSelectNode={setSelectedNode}
              onSelectEdge={setSelectedEdge}
              externalHighlightedIds={backboneHighlightSet}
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
          detectedLayer={selectedNode ? archNodeById.get(selectedNode.id)?.layer : undefined}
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
          onViewInResources={onViewInResources}
          onSetNodeLayer={setNodeLayer}
          onRestoreDetectedLayer={restoreDetectedLayer}
          onFoldBackInfraNode={handleFoldBackInfraNode}
          onSetEgoFocalId={setEgoFocalId}
          onToggleHideNode={toggleHideNode}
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
            platformNodes={derived.platformNodes}
            visiblePlatformIds={derived.visiblePlatformIds}
            revealedPlatformIds={derived.revealedPlatformIds}
            hiddenUserNodes={derived.hiddenUserNodes}
            platformGroups={platformGroups}
            savedEditsCount={savedEditsCount}
            onSetShowLegend={setShowLegend}
            onSetShowPlatformDrawer={setShowPlatformDrawer}
            onToggleHideStandalone={handleToggleHideStandalone}
            onToggleShowAllInfra={handleToggleShowAllInfra}
            onToggleInfraGroup={handleToggleInfraGroup}
            onToggleInfraNode={handleToggleInfraNode}
            onFocusInfraNode={handleFocusInfraNode}
            onRestoreUserHiddenNode={handleRestoreUserHiddenNode}
            onRestoreAllUserHidden={handleRestoreAllUserHidden}
            onResetSavedEdits={handleResetSavedEdits}
          />
        )}
      </div>
    </div>
  )
}
