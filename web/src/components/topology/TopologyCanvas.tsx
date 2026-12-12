import { useMemo, useState, type Dispatch, type SetStateAction } from 'react'
import {
  TopologyGraph,
  TopologySearch,
  TopologyBreadcrumb,
  TopologyFilterSidebar,
  TopologyControls,
  FreshnessControl,
  type FreshnessConnection,
} from '@skyhook-io/k8s-ui'
import type { Topology, TopologyNode, GroupingMode, NodeKind, TopologyMode } from '../../types'
import { RolloutPromoteHost } from '../rollouts/RolloutPromoteHost'
import { ArchitectureCanvas } from './ArchitectureCanvas'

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
  displayedTopology: Topology | null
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
  displayedTopology,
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
}: TopologyCanvasProps) {
  const [topologyPane, setTopologyPane] = useState<HTMLDivElement | null>(null)

  // Structural fingerprint of non-Pod SSE topology nodes so Architecture refreshes
  // only when workloads/services/routes change (never on noisy Pod/Event churn).
  const topologySyncSignal = useMemo(() => {
    const nodes = displayedTopology?.nodes
    if (!nodes || nodes.length === 0) return ''
    let count = 0
    let hash = 0
    for (const n of nodes) {
      if (n.kind === 'Pod' || n.kind === 'ReplicaSet' || n.kind === 'PodGroup') continue
      count++
      for (let i = 0; i < n.id.length; i++) {
        hash = (hash * 31 + n.id.charCodeAt(i)) | 0
      }
      hash = (hash * 31 + (n.status?.charCodeAt(0) ?? 0)) | 0
    }
    return `${count}:${hash}`
  }, [displayedTopology])

  if (topologyMode === 'architecture') {
    return (
      <ArchitectureCanvas
        namespaces={namespaces}
        topologyMode={topologyMode}
        onTopologyModeChange={onTopologyModeChange}
        groupingMode={groupingMode}
        onGroupingModeChange={onGroupingModeChange}
        showFleetMode={showFleetMode}
        onNavigateToTraffic={onNavigateToTraffic}
        onOpenResource={onNodeClick}
        onDownloadBlob={onDownloadBlob}
        connectionState={connectionState}
        topologyPaused={topologyPaused}
        onTogglePause={onTogglePause}
        topologySyncSignal={topologySyncSignal}
        clusterKey={clusterKey}
      />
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
                nodes={filteredTopology?.nodes ?? []}
                allNodes={displayedTopology?.nodes}
                viewModeLabel={topologyMode === 'fleet' ? 'Fleet' : topologyMode === 'traffic' ? 'Network Flow' : 'Resources'}
                onNodeSelect={onNodeClick}
                onZoomToNode={(id) => setTopologyFocus((prev) => ({ id, nonce: (prev?.nonce ?? 0) + 1 }))}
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
