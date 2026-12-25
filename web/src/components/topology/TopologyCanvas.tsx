import { Suspense, lazy, useCallback, useMemo, useRef, useState, type Dispatch, type SetStateAction } from 'react'
import { clsx } from 'clsx'
import { ArrowLeft, SlidersHorizontal } from 'lucide-react'
import {
  TopologyGraph,
  TopologySearch,
  TopologyBreadcrumb,
  TopologyFilterSidebar,
  TopologyControls,
  FreshnessControl,
  PaneLoader,
  Tooltip,
  type FreshnessConnection,
} from '@skyhook-io/k8s-ui'
import { seedNodeIds } from '@skyhook-io/k8s-ui/utils/topology-neighborhood'
import type { Topology, TopologyNode, GroupingMode, NodeKind, TopologyMode } from '../../types'
import { RolloutPromoteHost } from '../rollouts/RolloutPromoteHost'
import type { ArchK8sScope } from './architecture/archK8sScope'

const ArchitectureCanvas = lazy(() =>
  import('./ArchitectureCanvas').then((m) => ({ default: m.ArchitectureCanvas })),
)

export interface TopologyCanvasProps {
  isMobile: boolean
  filterSidebarCollapsed: boolean
  onToggleFilterSidebar: () => void
  filterSidebarNodes: TopologyNode[]
  sidebarKinds: Set<NodeKind>
  onToggleKind: (kind: NodeKind) => void
  onShowAllKinds: () => void
  onHideAllKinds: () => void
  hiddenKinds?: string[]
  onEnableHiddenKind: (kind: string) => void
  topologyWithAudit: Topology | null
  filteredTopology: Topology | null
  /** What the Topology screen's search lists: the nodes in view, with the runs a run group box stands for. */
  searchNodes: TopologyNode[]
  displayedTopology: Topology | null
  scopedTopology?: Topology | null
  archK8sScope?: ArchK8sScope | null
  onInspectK8sScope?: (scope: ArchK8sScope) => void
  onBackToArchitecture?: () => void
  onClearArchK8sScope?: () => void
  onGraphVisualReady?: () => void
  restoreArchSelection?: { nodeId: string | null; nonce: number } | null
  onRestoreArchSelectionConsumed?: (nonce: number) => void
  topologyMode: TopologyMode
  onTopologyModeChange: (mode: TopologyMode) => void
  groupingMode: GroupingMode
  effectiveGroupingMode: GroupingMode
  onGroupingModeChange: (mode: GroupingMode) => void
  hideGroupHeader: boolean
  hasNamespaceFilter: boolean
  showPolicyEffect: boolean
  onShowPolicyEffectChange: (show: boolean) => void
  showFleetMode: boolean
  onNavigateToTraffic?: () => void
  onNodeClick: (node: TopologyNode) => void
  selectedNodeId?: string
  onDownloadBlob?: (blob: Blob, filename: string) => void
  topologyPaused: boolean
  onTogglePause: () => void
  namespaces: string[]
  onSelectNamespace: (ns: string) => void
  onClearNamespace: () => void
  topologyFocus: { id: string; nonce: number } | null
  setTopologyFocus: Dispatch<SetStateAction<{ id: string; nonce: number } | null>>
  connectionState?: FreshnessConnection
  clusterKey?: string
  showArchitectureMode?: boolean
}

export function TopologyCanvas({
  isMobile,
  filterSidebarCollapsed,
  onToggleFilterSidebar,
  filterSidebarNodes,
  sidebarKinds,
  onToggleKind,
  onShowAllKinds,
  onHideAllKinds,
  hiddenKinds,
  onEnableHiddenKind,
  topologyWithAudit,
  filteredTopology,
  searchNodes,
  displayedTopology,
  scopedTopology,
  archK8sScope,
  onInspectK8sScope,
  onBackToArchitecture,
  onClearArchK8sScope,
  onGraphVisualReady,
  restoreArchSelection,
  onRestoreArchSelectionConsumed,
  topologyMode,
  onTopologyModeChange,
  groupingMode,
  effectiveGroupingMode,
  onGroupingModeChange,
  hideGroupHeader,
  hasNamespaceFilter,
  showPolicyEffect,
  onShowPolicyEffectChange,
  showFleetMode,
  onNavigateToTraffic,
  onNodeClick,
  selectedNodeId,
  onDownloadBlob,
  topologyPaused,
  onTogglePause,
  namespaces,
  onSelectNamespace,
  onClearNamespace,
  topologyFocus,
  setTopologyFocus,
  connectionState,
  clusterKey,
  showArchitectureMode = true,
}: TopologyCanvasProps) {
  const [topologyPane, setTopologyPane] = useState<HTMLDivElement | null>(null)
  const [scopedContainer, setScopedContainer] = useState<HTMLDivElement | null>(null)
  const [scopedFiltersOpenKey, setScopedFiltersOpenKey] = useState<string | null>(null)
  const focusSeqRef = useRef(0)

  const requestTopologyFocus = useCallback(
    (id: string) => {
      focusSeqRef.current += 1
      setTopologyFocus({ id, nonce: focusSeqRef.current })
    },
    [setTopologyFocus],
  )

  const handleFocusConsumed = useCallback(
    (nonce: number) => {
      setTopologyFocus((prev) => (prev && prev.nonce === nonce ? null : prev))
    },
    [setTopologyFocus],
  )

  const scopedAnchorNodeIds = useMemo(() => {
    if (archK8sScope?.kind !== 'component' || !scopedTopology) return undefined
    const ids = seedNodeIds(scopedTopology, archK8sScope.seeds)
    return ids.length > 0 ? new Set(ids) : undefined
  }, [archK8sScope, scopedTopology])

  if (topologyMode === 'architecture') {
    return (
      <Suspense
        fallback={
          <div className="flex-1 flex items-center justify-center">
            <PaneLoader label="Loading architecture…" />
          </div>
        }
      >
        <ArchitectureCanvas
          namespaces={namespaces}
          topologyMode={topologyMode}
          onTopologyModeChange={onTopologyModeChange}
          groupingMode={groupingMode}
          onGroupingModeChange={onGroupingModeChange}
          showArchitectureMode={showArchitectureMode}
          showFleetMode={showFleetMode}
          onNavigateToTraffic={onNavigateToTraffic}
          onOpenResource={onNodeClick}
          onInspectK8sScope={onInspectK8sScope}
          onGraphVisualReady={onGraphVisualReady}
          restoreSelection={restoreArchSelection}
          onRestoreSelectionConsumed={onRestoreArchSelectionConsumed}
          onDownloadBlob={onDownloadBlob}
          connectionState={connectionState}
          topologyPaused={topologyPaused}
          onTogglePause={onTogglePause}
          clusterKey={clusterKey}
        />
      </Suspense>
    )
  }

  // Architecture → K8s drill-down: unified 53px top toolbar matching ArchitectureCanvas
  // (no floating controls jumping around, and left Filters sidebar collapsed by default).
  if (archK8sScope) {
    const scopeKey = `${archK8sScope.kind}:${archK8sScope.label}`
    const scopedFiltersOpen = scopedFiltersOpenKey === scopeKey
    const scopedObjectCount = filteredTopology?.nodes.length
    const hasHiddenScopedObjects =
      scopedTopology != null &&
      filteredTopology != null &&
      scopedTopology.nodes.length > filteredTopology.nodes.length

    return (
      <div
        ref={setScopedContainer}
        className="relative flex flex-1 flex-col w-full h-full min-w-0 min-h-0 bg-theme-base overflow-hidden"
      >
        {/* Matching single-row 53px top toolbar (zero height jump from Architecture) */}
        <div className="z-30 flex items-center justify-between gap-2 px-3 h-[53px] shrink-0 border-b border-theme-border bg-theme-surface/95 backdrop-blur">
          <div className="flex items-center gap-2 min-w-0">
            {onBackToArchitecture && (
              <Tooltip content="Return to Architecture (or press browser Back)" position="bottom">
                <button
                  type="button"
                  onClick={onBackToArchitecture}
                  className="inline-flex items-center gap-1.5 px-2 py-1.5 rounded-lg text-xs font-medium text-accent-text hover:bg-theme-hover transition-colors whitespace-nowrap shrink-0"
                >
                  <ArrowLeft className="w-3.5 h-3.5 shrink-0" />
                  <span>Architecture</span>
                </button>
              </Tooltip>
            )}
            <span className="h-4 w-px bg-theme-border shrink-0" aria-hidden="true" />
            <div className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-lg bg-theme-well border border-theme-border text-xs min-w-0">
              <strong className="font-semibold text-theme-text-primary truncate max-w-[180px]">
                {archK8sScope.label}
              </strong>
              {scopedObjectCount !== undefined && (
                <span className="text-theme-text-tertiary tabular-nums whitespace-nowrap shrink-0">
                  · {scopedObjectCount} K8s
                </span>
              )}
            </div>
            {onClearArchK8sScope && (
              <Tooltip
                content="Exit neighborhood scope and view the full cluster Resources graph"
                position="bottom"
              >
                <button
                  type="button"
                  onClick={onClearArchK8sScope}
                  className="px-2 py-1 rounded-md text-xs font-medium text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-hover transition-colors whitespace-nowrap shrink-0"
                >
                  Show all
                </button>
              </Tooltip>
            )}
          </div>

          <div className="flex items-center gap-2 shrink-0">
            <TopologySearch
              nodes={filteredTopology?.nodes ?? []}
              allNodes={scopedTopology?.nodes ?? displayedTopology?.nodes}
              viewModeLabel="K8s objects"
              onNodeSelect={onNodeClick}
              onZoomToNode={requestTopologyFocus}
              overlayContainer={scopedContainer}
            />
            <Tooltip
              content={scopedFiltersOpen ? 'Hide kind filters' : 'Filter Kubernetes resource kinds'}
              position="bottom"
            >
              <button
                type="button"
                aria-pressed={scopedFiltersOpen}
                onClick={() =>
                  setScopedFiltersOpenKey((prev) => (prev === scopeKey ? null : scopeKey))
                }
                className={clsx(
                  'inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg border text-xs font-medium transition-colors whitespace-nowrap',
                  scopedFiltersOpen
                    ? 'border-skyhook-500/60 bg-skyhook-600/10 text-accent-text'
                    : 'border-theme-border bg-theme-surface text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-hover',
                )}
              >
                <SlidersHorizontal className="w-3.5 h-3.5 shrink-0" />
                <span>Filters</span>
                {hasHiddenScopedObjects && (
                  <span className="h-1.5 w-1.5 rounded-full bg-skyhook-500 shrink-0" />
                )}
              </button>
            </Tooltip>
            <FreshnessControl
              mode="auto"
              compact
              paused={topologyPaused}
              connectionState={connectionState}
            />
            <div className="inline-flex items-center rounded-lg border border-theme-border bg-theme-well p-0.5 text-xs">
              <button
                type="button"
                onClick={() => (onBackToArchitecture ? onBackToArchitecture() : onTopologyModeChange('architecture'))}
                className="px-2.5 py-1 rounded-md font-medium text-theme-text-secondary hover:text-theme-text-primary transition-colors"
              >
                Architecture
              </button>
              <button
                type="button"
                aria-current="page"
                className="px-2.5 py-1 rounded-md font-medium bg-skyhook-600 text-white shadow-sm cursor-default"
              >
                Resources
              </button>
            </div>
          </div>
        </div>

        {/* Scoped K8s canvas (sidebar collapsed by default; opens on demand via Filters) */}
        <div className="arch-k8s-transition-pane relative flex flex-1 min-w-0 min-h-0">
          {scopedFiltersOpen && (
            <div className={isMobile ? 'absolute inset-y-0 left-0 z-20 flex shadow-theme-lg' : 'contents'}>
              <TopologyFilterSidebar
                nodes={filterSidebarNodes}
                visibleKinds={sidebarKinds}
                onToggleKind={onToggleKind}
                onShowAll={onShowAllKinds}
                onHideAll={onHideAllKinds}
                collapsed={false}
                onToggleCollapse={() => setScopedFiltersOpenKey(null)}
                hiddenKinds={hiddenKinds}
                onEnableHiddenKind={onEnableHiddenKind}
              />
            </div>
          )}

          <div ref={setTopologyPane} className="flex-1 relative min-w-0 min-h-0">
            {filteredTopology && filteredTopology.nodes.length === 0 ? (
              <div className="absolute inset-0 flex items-center justify-center p-6">
                <div className="max-w-md rounded-xl border border-theme-border bg-theme-surface p-6 text-center space-y-2 shadow-theme-sm">
                  <p className="text-sm font-medium text-theme-text-primary">
                    {hasHiddenScopedObjects
                      ? `All ${scopedTopology?.nodes.length ?? 0} objects for "${archK8sScope.label}" are hidden by filters`
                      : `No Kubernetes objects matched "${archK8sScope.label}"`}
                  </p>
                  <p className="text-xs text-theme-text-secondary">
                    {hasHiddenScopedObjects
                      ? 'Reset kind filters to display the hidden Kubernetes objects in this neighborhood.'
                      : 'The underlying resources may have been removed or are outside the current visibility scope.'}
                  </p>
                  <div className="flex items-center justify-center gap-2 pt-2 flex-wrap">
                    {hasHiddenScopedObjects && (
                      <button
                        type="button"
                        onClick={onShowAllKinds}
                        className="btn-brand px-3 py-1.5 text-xs"
                      >
                        Reset filters
                      </button>
                    )}
                    {onClearArchK8sScope && (
                      <button
                        type="button"
                        onClick={onClearArchK8sScope}
                        className={hasHiddenScopedObjects ? 'btn-brand-muted px-3 py-1.5 text-xs' : 'btn-brand px-3 py-1.5 text-xs'}
                      >
                        Show all resources
                      </button>
                    )}
                    {onBackToArchitecture && (
                      <button
                        type="button"
                        onClick={onBackToArchitecture}
                        className="btn-brand-muted px-3 py-1.5 text-xs"
                      >
                        Back to Architecture
                      </button>
                    )}
                  </div>
                </div>
              </div>
            ) : (
              <RolloutPromoteHost>
                <TopologyGraph
                  topology={topologyWithAudit}
                  viewMode={topologyMode}
                  groupingMode={effectiveGroupingMode}
                  hideGroupHeader={hideGroupHeader}
                  onNodeClick={onNodeClick}
                  selectedNodeId={
                    selectedNodeId && filteredTopology?.nodes.some((n) => n.id === selectedNodeId)
                      ? selectedNodeId
                      : undefined
                  }
                  anchorNodeIds={scopedAnchorNodeIds}
                  onDownloadBlob={onDownloadBlob}
                  paused={topologyPaused}
                  onTogglePause={onTogglePause}
                  onMaximizeNamespace={onSelectNamespace}
                  namespacesKey={`${namespaces.join(',')}|arch:${scopeKey}`}
                  focusNodeId={topologyFocus?.id}
                  focusNonce={topologyFocus?.nonce}
                  onFocusConsumed={handleFocusConsumed}
                  onGraphVisualReady={onGraphVisualReady}
                />
              </RolloutPromoteHost>
            )}
          </div>
        </div>
      </div>
    )
  }

  return (
    <div className={isMobile ? 'relative flex flex-1 min-w-0 min-h-0' : 'contents'}>
      {/* Filter sidebar. On phones, expanded it overlays the graph
          instead of squeezing it. */}
      <div className={isMobile && !filterSidebarCollapsed ? 'absolute inset-y-0 left-0 z-20 flex shadow-theme-lg' : 'contents'}>
        <TopologyFilterSidebar
          nodes={filterSidebarNodes}
          visibleKinds={sidebarKinds}
          onToggleKind={onToggleKind}
          onShowAll={onShowAllKinds}
          onHideAll={onHideAllKinds}
          collapsed={filterSidebarCollapsed}
          onToggleCollapse={onToggleFilterSidebar}
          hiddenKinds={hiddenKinds}
          onEnableHiddenKind={onEnableHiddenKind}
        />
      </div>

      <div ref={setTopologyPane} className="flex-1 relative">
        <RolloutPromoteHost>
        <TopologyGraph
          topology={topologyWithAudit}
          viewMode={topologyMode}
          groupingMode={effectiveGroupingMode}
          hideGroupHeader={hideGroupHeader}
          onNodeClick={onNodeClick}
          selectedNodeId={selectedNodeId}
          onDownloadBlob={onDownloadBlob}
          paused={topologyPaused}
          onTogglePause={onTogglePause}
          onMaximizeNamespace={onSelectNamespace}
          namespacesKey={namespaces.join(',')}
          focusNodeId={topologyFocus?.id}
          focusNonce={topologyFocus?.nonce}
          onFocusConsumed={handleFocusConsumed}
        >
          {/* Overlay row: left column (namespace breadcrumb over search)
              + controls. items-start pins the controls to the top even
              when the breadcrumb grows the left column; w-full so
              justify-between spans the canvas. Phones: the controls
              wrap below the search instead of running off the canvas. */}
          <div className="flex w-full items-start justify-between gap-2 phone:flex-wrap">
            <div className="flex flex-col items-start gap-2">
              {namespaces.length === 1 && (
                <TopologyBreadcrumb
                  namespace={namespaces[0]}
                  onClear={onClearNamespace}
                />
              )}
              <TopologySearch
                nodes={searchNodes}
                allNodes={displayedTopology?.nodes}
                viewModeLabel={topologyMode === 'fleet' ? 'Fleet' : 'Resources'}
                onNodeSelect={onNodeClick}
                onZoomToNode={requestTopologyFocus}
                overlayContainer={topologyPane}
              />
            </div>
            <TopologyControls
              viewMode={topologyMode}
              onViewModeChange={onTopologyModeChange}
              groupingMode={groupingMode}
              onGroupingModeChange={onGroupingModeChange}
              showNoGrouping={hasNamespaceFilter}
              showPolicyEffect={showPolicyEffect}
              onShowPolicyEffectChange={onShowPolicyEffectChange}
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
        </TopologyGraph>
        </RolloutPromoteHost>
      </div>
    </div>
  )
}
