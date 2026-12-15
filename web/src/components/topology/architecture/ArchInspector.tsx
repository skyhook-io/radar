import { useEffect, useMemo, useState } from 'react'
import { clsx } from 'clsx'
import {
  Activity,
  ArrowLeftRight,
  ArrowRight,
  ChevronDown,
  ChevronRight,
  Clock,
  ExternalLink,
  Eye,
  EyeOff,
  HelpCircle,
  Info,
  Layers,
  Network,
  RotateCcw,
  Search,
  Shield,
  X,
} from 'lucide-react'
import {
  Badge,
  Tooltip,
  TruncatedText,
  toneTextClass,
} from '@skyhook-io/k8s-ui'
import { formatRelativeAge } from '../architectureModel'
import type {
  ArchEdge,
  ArchGraph,
  ArchLayer,
  ArchLens,
  ArchNode,
} from '../architectureTypes'
import { edgeKindDisplay, roleDisplayName, statusDotClass } from './constants'
import { NodeIcon } from './ArchNodes'

export interface ArchConnectionEntry {
  edge: ArchEdge
  peer?: ArchNode
}

export interface ArchSelectedConnections {
  inbound: ArchConnectionEntry[]
  outbound: ArchConnectionEntry[]
  undirected: ArchConnectionEntry[]
}

export function ArchInspectorPanel({
  selectedNode,
  selectedEdge,
  detectedLayer,
  canFoldBackInfra,
  visibleNodes,
  selectedConnections,
  activeLens,
  graph,
  signalsSupported,
  signalsCheckFailed,
  signalsFetching,
  egoActive,
  activeFocalId,
  onCloseNode,
  onCloseEdge,
  onOpenResourceDrawer,
  onViewInResources,
  onSetNodeLayer,
  onRestoreDetectedLayer,
  onFoldBackInfraNode,
  onSetEgoFocalId,
  onToggleHideNode,
}: {
  selectedNode: ArchNode | null
  selectedEdge: ArchEdge | null
  detectedLayer?: ArchLayer
  canFoldBackInfra?: boolean
  visibleNodes: ArchNode[]
  selectedConnections: ArchSelectedConnections
  activeLens: ArchLens
  graph?: ArchGraph
  signalsSupported: boolean
  signalsCheckFailed: boolean
  signalsFetching: boolean
  egoActive: boolean
  activeFocalId?: string
  onCloseNode: () => void
  onCloseEdge: () => void
  onOpenResourceDrawer: (kind: string, namespace: string | undefined, name: string, group?: string) => void
  onViewInResources?: (target: { kind: string; namespace?: string; name: string; group?: string }) => void
  onSetNodeLayer: (nodeId: string, layer: ArchLayer) => void
  onRestoreDetectedLayer: (nodeId: string) => void
  onFoldBackInfraNode?: (nodeId: string) => void
  onSetEgoFocalId: (nodeId: string) => void
  onToggleHideNode: (nodeId: string, hide: boolean) => void
}) {
  if (!selectedNode && !selectedEdge) return null

  return (
    <div className="shrink-0 z-20 w-80 max-w-[40vw] border-l border-theme-border bg-theme-surface flex flex-col overflow-hidden pb-14">
      {selectedNode ? (
        <>
          <div className="flex items-start justify-between gap-2 px-3.5 py-3 border-b border-theme-border">
            <div className="flex items-start gap-2 min-w-0">
              <NodeIcon layer={selectedNode.layer} tech={selectedNode.tech} />
              <div className="min-w-0">
                <div className="text-xs font-semibold text-theme-text-primary break-words">
                  {selectedNode.name}
                </div>
                <div className="text-[11px] text-theme-text-tertiary">
                  {selectedNode.kind}
                  {selectedNode.namespace ? ` · ${selectedNode.namespace}` : ''}
                </div>
              </div>
            </div>
            <button
              type="button"
              onClick={onCloseNode}
              className="p-1 rounded-md text-theme-text-tertiary hover:text-theme-text-primary hover:bg-theme-hover"
            >
              <X className="w-3.5 h-3.5" />
            </button>
          </div>

          <div className="flex-1 overflow-y-auto p-3.5 space-y-3.5 text-xs">
            {/* Role & plain explanation */}
            <div className="rounded-lg bg-theme-well border border-theme-border p-2.5 space-y-1">
              <div className="flex items-center gap-1.5 text-[11px] font-medium text-theme-text-secondary">
                <Info className="w-3.5 h-3.5 text-skyhook-500 shrink-0" />
                Role: {roleDisplayName(selectedNode.layer)}
              </div>
              <p className="text-[11px] text-theme-text-primary leading-relaxed">
                {selectedNode.reason}
              </p>
            </div>

            {/* Deployed by / container details */}
            {(selectedNode.provenance?.managedBy ||
              selectedNode.provenance?.helmChart ||
              selectedNode.provenance?.image) && (
              <div className="space-y-1">
                <div className="text-[11px] font-medium text-theme-text-secondary">
                  Deployed by
                </div>
                <div className="space-y-1 text-[11px] text-theme-text-tertiary">
                  {selectedNode.provenance.managedBy && (
                    <div>
                      Source:{' '}
                      <span className="text-theme-text-primary font-medium">
                        {selectedNode.provenance.managedBy}
                      </span>
                    </div>
                  )}
                  {selectedNode.provenance.helmChart && (
                    <div>
                      Helm chart:{' '}
                      <span className="font-mono text-theme-text-primary">
                        {selectedNode.provenance.helmChart}
                      </span>
                    </div>
                  )}
                  {selectedNode.provenance.image && (
                    <div className="break-all">
                      Container:{' '}
                      <span className="font-mono text-[10px] text-theme-text-primary">
                        {selectedNode.provenance.image}
                      </span>
                    </div>
                  )}
                </div>
              </div>
            )}

            {/* Recent Meaningful Change (Health & Changes lens or when loaded) */}
            {selectedNode.signals?.recentChange && (
              <div className="rounded-lg bg-sky-500/8 border border-sky-500/25 p-2.5 space-y-1">
                <div className="flex items-center justify-between gap-2 text-[11px] font-medium text-theme-text-primary">
                  <span className="inline-flex items-center gap-1.5">
                    <Clock className="w-3.5 h-3.5 text-sky-500" />
                    Recent change
                  </span>
                  <span className="text-[10px] text-theme-text-tertiary">
                    {formatRelativeAge(selectedNode.signals.recentChange.timestamp)}
                  </span>
                </div>
                <div className="text-[11px] text-theme-text-secondary break-words">
                  {selectedNode.signals.recentChange.summary}
                </div>
              </div>
            )}

            {/* Kubernetes NetworkPolicy posture (Entry & Policy lens or when loaded) */}
            {(selectedNode.signals?.networkPolicy ||
              selectedNode.signals?.privileged ||
              selectedNode.signals?.hostNetwork ||
              (activeLens === 'policy' && selectedNode.layer !== 'entry' && selectedNode.layer !== 'external')) && (
              <div className="rounded-lg bg-theme-well border border-theme-border p-2.5 space-y-1.5">
                <div className="flex items-center justify-between gap-2 text-[11px] font-medium text-theme-text-primary flex-wrap">
                  <span className="inline-flex items-center gap-1.5">
                    <Shield className="w-3.5 h-3.5 text-theme-text-secondary" />
                    Kubernetes NetworkPolicy
                  </span>
                  <div className="flex items-center gap-1">
                    {selectedNode.signals?.privileged && (
                      <Badge severity="error" size="sm">Privileged</Badge>
                    )}
                    {selectedNode.signals?.hostNetwork && (
                      <Badge severity="warning" size="sm">Host network</Badge>
                    )}
                  </div>
                </div>
                {!signalsSupported ? (
                  <div className="text-[11px] text-theme-text-tertiary">
                    Upgrade Radar on this cluster to inspect Kubernetes NetworkPolicy coverage.
                  </div>
                ) : signalsCheckFailed ? (
                  <div className="text-[11px] text-theme-text-tertiary">
                    Couldn&apos;t verify Radar signal support. Refresh to try again.
                  </div>
                ) : !graph?.coverage?.signalsIncluded ? (
                  <div className="text-[11px] text-theme-text-tertiary">
                    {signalsFetching ? 'Loading NetworkPolicy signals…' : 'NetworkPolicy signals unavailable.'}
                  </div>
                ) : selectedNode.signals?.networkPolicy ? (
                  (selectedNode.signals.networkPolicy.policyNames?.length ?? 0) > 0 ? (
                    <div className="space-y-1">
                      <div className="text-[11px] text-theme-text-secondary">
                        {selectedNode.signals.networkPolicy.ingressIsolated &&
                        selectedNode.signals.networkPolicy.egressIsolated
                          ? 'Selected by core NetworkPolicy (Ingress and Egress policyTypes)'
                          : selectedNode.signals.networkPolicy.ingressIsolated
                            ? 'Selected by core NetworkPolicy (Ingress policyType)'
                            : 'Selected by core NetworkPolicy (Egress policyType)'}
                        {selectedNode.signals.networkPolicy.mixedReplicas
                          ? ' — selection differs across replicas'
                          : ''}
                      </div>
                      <div className="flex flex-wrap gap-1 pt-0.5">
                        {selectedNode.signals.networkPolicy.policyNames!.map((npName) => (
                          <button
                            key={npName}
                            type="button"
                            onClick={() =>
                              onOpenResourceDrawer('NetworkPolicy', selectedNode.namespace, npName, 'networking.k8s.io')
                            }
                            className="inline-flex items-center gap-1 px-2 py-0.5 rounded-md bg-theme-surface border border-theme-border hover:border-skyhook-500/60 text-[10px] font-mono text-theme-text-primary transition-colors"
                          >
                            {npName}
                            <ExternalLink className="w-2.5 h-2.5 text-theme-text-tertiary" />
                          </button>
                        ))}
                      </div>
                    </div>
                  ) : (
                    <div className={clsx('text-[11px]', toneTextClass('degraded'))}>
                      No matching core Kubernetes NetworkPolicy on live pods.
                    </div>
                  )
                ) : selectedNode.signals?.hostNetwork ? (
                  <div className={clsx('text-[11px]', toneTextClass('degraded'))}>
                    Uses hostNetwork — core Kubernetes NetworkPolicies do not apply to host-networked pods.
                  </div>
                ) : !graph?.coverage?.podsComplete ? (
                  <div className="text-[11px] text-theme-text-tertiary">
                    Pod visibility is restricted or incomplete — NetworkPolicy evaluation is unavailable for this workload.
                  </div>
                ) : !graph?.coverage?.networkPoliciesComplete ? (
                  <div className="text-[11px] text-theme-text-tertiary">
                    NetworkPolicy visibility is restricted or still syncing for this scope.
                  </div>
                ) : (
                  <div className="text-[11px] text-theme-text-tertiary">
                    No live non-hostNetwork pods to evaluate core NetworkPolicy selectors against.
                  </div>
                )}
                {graph?.coverage?.cniPoliciesPresent && (
                  <div className="text-[10px] text-theme-text-tertiary">
                    Cilium or Calico policy CRDs are detected on this cluster and may enforce additional rules.
                  </div>
                )}
              </div>
            )}

            {/* Detected SDK / Credential Hints (Inspector-only, never clutters Structure graph) */}
            {selectedNode.externalHints && selectedNode.externalHints.length > 0 && (
              <div className="space-y-1.5">
                <div className="text-[11px] font-medium text-theme-text-secondary">
                  Detected SDK / API hints ({selectedNode.externalHints.length})
                </div>
                <div className="flex flex-wrap gap-1">
                  {selectedNode.externalHints.map((h) => (
                    <Tooltip
                      key={`${h.provider}:${h.envName}`}
                      content={`Detected from env var ${h.envName} (no secret values are read)`}
                      position="top"
                    >
                      <span className="inline-flex">
                        <Badge tone="structural" size="sm">
                          {h.provider}
                        </Badge>
                      </span>
                    </Tooltip>
                  ))}
                </div>
              </div>
            )}

            {/* Grouped / underlying K8s resources + View in Resources deep-link */}
            {((selectedNode.members && selectedNode.members.length > 0) ||
              (onViewInResources && selectedNode.layer !== 'external' && selectedNode.kind !== 'External')) && (
              <div className="space-y-1.5">
                {selectedNode.members && selectedNode.members.length > 0 && (
                  <>
                    <div className="text-[11px] font-medium text-theme-text-secondary">
                      {selectedNode.members.length > 1
                        ? `Combined resources (${selectedNode.members.length})`
                        : 'Open in Kubernetes'}
                    </div>
                    <div className="space-y-1">
                      {selectedNode.members.map((m) => (
                        <button
                          key={`${m.group ?? ''}/${m.kind}/${m.namespace ?? ''}/${m.name}`}
                          type="button"
                          onClick={() => onOpenResourceDrawer(m.kind, m.namespace, m.name, m.group)}
                          className="w-full flex items-center justify-between gap-2 px-2 py-1.5 rounded-lg bg-theme-well hover:bg-theme-hover text-left transition-colors"
                        >
                          <div className="min-w-0 flex-1">
                            <div className="text-[11px] font-medium text-theme-text-primary truncate">
                              {m.name}
                            </div>
                            <div className="text-[10px] text-theme-text-tertiary">
                              {m.kind}
                              {m.version ? ` · ${m.version}` : ''}
                            </div>
                          </div>
                          <ExternalLink className="w-3 h-3 text-theme-text-tertiary shrink-0" />
                        </button>
                      ))}
                    </div>
                  </>
                )}
                {onViewInResources && selectedNode.layer !== 'external' && selectedNode.kind !== 'External' && (
                  <Tooltip
                    content="Switch to Resources view centered on this workload's Services, ReplicaSets, Pods, and ConfigMaps"
                    position="top"
                    wrapperClassName="w-full block"
                  >
                    <button
                      type="button"
                      onClick={() => {
                        const members = selectedNode.members ?? []
                        const sev: Record<string, number> = { unhealthy: 3, degraded: 2, healthy: 1, neutral: 0 }
                        const primary =
                          members.length > 1
                            ? [...members].sort((a, b) => (sev[b.status ?? 'neutral'] ?? 0) - (sev[a.status ?? 'neutral'] ?? 0))[0]
                            : members[0]
                        onViewInResources({
                          kind: primary?.kind ?? selectedNode.kind,
                          namespace: primary?.namespace ?? selectedNode.namespace,
                          name: primary?.name ?? selectedNode.name,
                          group: primary?.group,
                        })
                      }}
                      className="w-full flex items-center justify-between gap-2 px-2.5 py-1.5 rounded-lg border border-theme-border bg-theme-surface hover:border-skyhook-500/60 hover:bg-theme-hover text-[11px] font-medium text-accent-text transition-colors"
                    >
                      <span className="inline-flex items-center gap-1.5">
                        <Network className="w-3.5 h-3.5 shrink-0" />
                        View in Resources
                      </span>
                      <ArrowRight className="w-3.5 h-3.5 shrink-0" />
                    </button>
                  </Tooltip>
                )}
              </div>
            )}

            {/* Connections */}
            {(selectedConnections.inbound.length > 0 ||
              selectedConnections.outbound.length > 0 ||
              selectedConnections.undirected.length > 0) && (
              <div className="space-y-2">
                {selectedConnections.inbound.length > 0 && (
                  <div className="space-y-1">
                    <div className="text-[11px] font-medium text-theme-text-secondary">
                      Called by ({selectedConnections.inbound.length})
                    </div>
                    {selectedConnections.inbound.map(({ edge, peer }) => {
                      const km = edgeKindDisplay(edge.kind)
                      return (
                        <div
                          key={edge.id}
                          className="rounded-lg bg-theme-well px-2.5 py-1.5 space-y-0.5"
                        >
                          <div className="flex items-center justify-between gap-2 min-w-0">
                            <TruncatedText
                              text={peer?.name ?? edge.source}
                              className="text-[11px] font-medium text-theme-text-primary"
                            />
                            <Tooltip content={km.tip} position="left" wrapperClassName="shrink-0">
                              <Badge tone={edge.kind === 'observed' ? 'accent1' : 'structural'} size="sm">
                                {km.short}
                              </Badge>
                            </Tooltip>
                          </div>
                          {edge.evidence?.[0] && (
                            <div className="text-[10px] text-theme-text-tertiary break-words">
                              {edge.evidence[0]}
                            </div>
                          )}
                        </div>
                      )
                    })}
                  </div>
                )}

                {selectedConnections.outbound.length > 0 && (
                  <div className="space-y-1">
                    <div className="text-[11px] font-medium text-theme-text-secondary">
                      Calls ({selectedConnections.outbound.length})
                    </div>
                    {selectedConnections.outbound.map(({ edge, peer }) => {
                      const km = edgeKindDisplay(edge.kind)
                      return (
                        <div
                          key={edge.id}
                          className="rounded-lg bg-theme-well px-2.5 py-1.5 space-y-0.5"
                        >
                          <div className="flex items-center justify-between gap-2 min-w-0">
                            <TruncatedText
                              text={peer?.name ?? edge.target}
                              className="text-[11px] font-medium text-theme-text-primary"
                            />
                            <Tooltip content={km.tip} position="left" wrapperClassName="shrink-0">
                              <Badge tone={edge.kind === 'observed' ? 'accent1' : 'structural'} size="sm">
                                {km.short}
                              </Badge>
                            </Tooltip>
                          </div>
                          {edge.evidence?.[0] && (
                            <div className="text-[10px] text-theme-text-tertiary break-words">
                              {edge.evidence[0]}
                            </div>
                          )}
                        </div>
                      )
                    })}
                  </div>
                )}

                {selectedConnections.undirected.length > 0 && (
                  <div className="space-y-1">
                    <div className="text-[11px] font-medium text-theme-text-secondary">
                      Connected — direction unconfirmed ({selectedConnections.undirected.length})
                    </div>
                    {selectedConnections.undirected.map(({ edge, peer }) => {
                      const km = edgeKindDisplay(edge.kind)
                      const peerFallback = edge.source === selectedNode.id ? edge.target : edge.source
                      return (
                        <div
                          key={edge.id}
                          className="rounded-lg bg-theme-well px-2.5 py-1.5 space-y-0.5"
                        >
                          <div className="flex items-center justify-between gap-2 min-w-0">
                            <TruncatedText
                              text={peer?.name ?? peerFallback}
                              className="text-[11px] font-medium text-theme-text-primary"
                            />
                            <Tooltip content={km.tip} position="left" wrapperClassName="shrink-0">
                              <Badge tone={edge.kind === 'observed' ? 'accent1' : 'structural'} size="sm">
                                {km.short}
                              </Badge>
                            </Tooltip>
                          </div>
                          {edge.evidence?.[0] && (
                            <div className="text-[10px] text-theme-text-tertiary break-words">
                              {edge.evidence[0]}
                            </div>
                          )}
                        </div>
                      )
                    })}
                  </div>
                )}
              </div>
            )}

            {/* Role classification & Visibility controls (cleanly decoupled) */}
            <div className="pt-2 border-t border-theme-border space-y-2.5">
              {selectedNode.layer !== 'entry' && selectedNode.layer !== 'external' && (
                <div className="space-y-1.5">
                  <div className="flex items-center justify-between gap-2">
                    <div>
                      <div className="text-[11px] font-medium text-theme-text-secondary">
                        Role
                      </div>
                      <div className="text-[10px] text-theme-text-tertiary">
                        Correct if auto-detection got this wrong (saved locally)
                      </div>
                    </div>
                    {detectedLayer && detectedLayer !== selectedNode.layer && (
                      <button
                        type="button"
                        onClick={() => onRestoreDetectedLayer(selectedNode.id)}
                        className="text-[10px] font-medium text-accent-text hover:underline shrink-0"
                      >
                        Use detected
                      </button>
                    )}
                  </div>
                  <div className="grid grid-cols-2 gap-1.5">
                    {(
                      [
                        { layer: 'service', label: 'App Service', tip: 'Classify as a request-serving service' },
                        { layer: 'worker', label: 'Worker', tip: 'Classify as an async worker or scheduled job' },
                        { layer: 'data', label: 'Data Store', tip: 'Classify as a database, cache, or queue' },
                        { layer: 'platform', label: 'Infrastructure', tip: 'Classify as cluster add-on or platform tooling (folded by default)' },
                      ] as { layer: ArchLayer; label: string; tip: string }[]
                    ).map(({ layer: l, label, tip }) => (
                      <Tooltip key={l} content={tip} position="top" wrapperClassName="block w-full">
                        <button
                          type="button"
                          onClick={() => onSetNodeLayer(selectedNode.id, l)}
                          disabled={selectedNode.layer === l}
                          className={clsx(
                            'w-full px-2 py-1 rounded-md text-[11px] border transition-colors text-center',
                            selectedNode.layer === l
                              ? 'bg-skyhook-600/15 border-skyhook-500/40 text-accent-text font-medium cursor-default'
                              : 'bg-theme-surface border-theme-border text-theme-text-secondary hover:bg-theme-hover hover:text-theme-text-primary',
                          )}
                        >
                          {label}
                        </button>
                      </Tooltip>
                    ))}
                  </div>
                </div>
              )}

              {egoActive && selectedNode.id !== activeFocalId && (
                <button
                  type="button"
                  onClick={() => onSetEgoFocalId(selectedNode.id)}
                  className="w-full flex items-center justify-center gap-1.5 px-2.5 py-1.5 rounded-lg border border-skyhook-500/50 bg-skyhook-600/10 hover:bg-skyhook-600/20 text-[11px] font-medium text-accent-text transition-colors"
                >
                  <Network className="w-3.5 h-3.5" />
                  Focus diagram around this
                </button>
              )}

              {canFoldBackInfra && onFoldBackInfraNode ? (
                <Tooltip
                  content="Folds this infrastructure component back into the Infrastructure panel without adding a permanent hide"
                  position="top"
                  wrapperClassName="block w-full"
                >
                  <button
                    type="button"
                    onClick={() => onFoldBackInfraNode(selectedNode.id)}
                    className="w-full flex items-center justify-center gap-1.5 px-2.5 py-1.5 rounded-lg border border-theme-border bg-theme-surface hover:bg-theme-hover text-[11px] font-medium text-theme-text-secondary hover:text-theme-text-primary transition-colors"
                  >
                    <EyeOff className="w-3.5 h-3.5" />
                    Fold back into Infrastructure
                  </button>
                </Tooltip>
              ) : (
                <Tooltip
                  content="Hides this component from the diagram (saved locally; restore anytime from the Visibility panel)"
                  position="top"
                  wrapperClassName="block w-full"
                >
                  <button
                    type="button"
                    onClick={() => onToggleHideNode(selectedNode.id, true)}
                    className="w-full flex flex-col items-center justify-center gap-0.5 px-2.5 py-1.5 rounded-lg border border-theme-border bg-theme-surface hover:bg-theme-hover text-theme-text-secondary hover:text-theme-text-primary transition-colors"
                  >
                    <span className="flex items-center gap-1.5 text-[11px] font-medium">
                      <EyeOff className="w-3.5 h-3.5" />
                      Hide from diagram
                    </span>
                    <span className="text-[10px] text-theme-text-tertiary">
                      Direct paths through it are kept where possible
                    </span>
                  </button>
                </Tooltip>
              )}
            </div>
          </div>
        </>
      ) : selectedEdge ? (
        <>
          <div className="flex items-start justify-between gap-2 px-3.5 py-3 border-b border-theme-border">
            <div className="flex items-center gap-1.5 min-w-0">
              <Activity className="w-4 h-4 text-skyhook-500 shrink-0" />
              <span className="text-xs font-semibold text-theme-text-primary">
                Connection Details
              </span>
            </div>
            <button
              type="button"
              onClick={onCloseEdge}
              className="p-1 rounded-md text-theme-text-tertiary hover:text-theme-text-primary hover:bg-theme-hover"
            >
              <X className="w-3.5 h-3.5" />
            </button>
          </div>
          <div className="p-3.5 space-y-3 text-xs overflow-y-auto">
            <div className="flex items-center gap-1.5 flex-wrap text-theme-text-primary font-medium">
              <span>
                {visibleNodes.find((n) => n.id === selectedEdge.source)?.name ??
                  selectedEdge.source}
              </span>
              {selectedEdge.directionUnknown ? (
                <ArrowLeftRight className="w-3.5 h-3.5 text-theme-text-tertiary" />
              ) : (
                <ArrowRight className="w-3.5 h-3.5 text-theme-text-tertiary" />
              )}
              <span>
                {visibleNodes.find((n) => n.id === selectedEdge.target)?.name ??
                  selectedEdge.target}
              </span>
            </div>
            <div className="flex items-center gap-1.5 flex-wrap">
              <Tooltip content={edgeKindDisplay(selectedEdge.kind).tip} position="top">
                <Badge tone={selectedEdge.kind === 'observed' ? 'accent1' : 'structural'} size="sm">
                  {edgeKindDisplay(selectedEdge.kind).label}
                </Badge>
              </Tooltip>
              {selectedEdge.protocol && (
                <Badge protocol={selectedEdge.protocol} size="sm">
                  {selectedEdge.protocol}
                </Badge>
              )}
              {selectedEdge.port ? (
                <Badge tone="structural" size="sm">
                  :{selectedEdge.port}
                </Badge>
              ) : null}
              {selectedEdge.directionUnknown && (
                <Badge tone="note" size="sm">
                  Direction unconfirmed
                </Badge>
              )}
            </div>
            {selectedEdge.observed ? (
              <div className="rounded-lg bg-theme-well border border-theme-border p-2.5 grid grid-cols-2 gap-2 text-[11px]">
                {selectedEdge.observed.requestRate ? (
                  <div>
                    <div className="text-[10px] text-theme-text-tertiary">Request rate</div>
                    <div className="font-medium text-theme-text-primary tabular-nums">
                      {selectedEdge.observed.requestRate >= 10
                        ? `${Math.round(selectedEdge.observed.requestRate)} req/s`
                        : `${selectedEdge.observed.requestRate.toFixed(1)} req/s`}
                    </div>
                  </div>
                ) : null}
                {selectedEdge.observed.connections ? (
                  <div>
                    <div className="text-[10px] text-theme-text-tertiary">Connections</div>
                    <div className="font-medium text-theme-text-primary tabular-nums">
                      {selectedEdge.observed.connections.toLocaleString()}
                    </div>
                  </div>
                ) : null}
                {selectedEdge.observed.requestRate && selectedEdge.observed.errorRate ? (
                  <div>
                    <div className="text-[10px] text-theme-text-tertiary">Error rate</div>
                    <div className="font-medium text-red-500 tabular-nums">
                      {((selectedEdge.observed.errorRate / selectedEdge.observed.requestRate) * 100).toFixed(1)}%
                    </div>
                  </div>
                ) : null}
                {selectedEdge.observed.latencyP95Ms ? (
                  <div>
                    <div className="text-[10px] text-theme-text-tertiary">Max p95 latency</div>
                    <div className="font-medium text-theme-text-primary tabular-nums">
                      {Math.round(selectedEdge.observed.latencyP95Ms)} ms
                    </div>
                  </div>
                ) : null}
              </div>
            ) : activeLens === 'traffic' ? (
              <div className="rounded-lg bg-theme-well border border-theme-border p-2.5 text-[11px] text-theme-text-tertiary">
                {graph?.coverage?.trafficStatus === 'not_connected'
                  ? 'No live traffic source is connected (known from cluster config or inference).'
                  : graph?.coverage?.trafficStatus === 'error'
                    ? 'Live traffic query failed — retry to inspect flow metrics for this link.'
                    : 'Not observed in this live traffic window (known from cluster config or inference).'}
              </div>
            ) : null}
            {selectedEdge.via && selectedEdge.via.length > 0 && (
              <div className="rounded-lg bg-theme-well border border-theme-border p-2.5 text-[11px] text-theme-text-secondary">
                Traffic passes through hidden intermediary:{' '}
                <span className="font-medium text-theme-text-primary">
                  {selectedEdge.via.join(' → ')}
                </span>
              </div>
            )}
            {selectedEdge.evidence && selectedEdge.evidence.length > 0 && (
              <div className="space-y-1">
                <div className="text-[11px] font-medium text-theme-text-secondary">
                  How we detected this
                </div>
                <ul className="space-y-1">
                  {selectedEdge.evidence.map((ev) => (
                    <li
                      key={ev}
                      className="rounded-md bg-theme-well px-2 py-1 text-[11px] text-theme-text-primary font-mono break-words"
                    >
                      {ev}
                    </li>
                  ))}
                </ul>
              </div>
            )}
          </div>
        </>
      ) : null}
    </div>
  )
}

export function ArchBottomOverlays({
  showLegend,
  showPlatformDrawer,
  showAllInfra,
  autoShownInfra,
  focusedDomainName,
  hideStandalone,
  standaloneCount,
  platformNodes,
  visiblePlatformIds,
  revealedPlatformIds,
  hiddenUserNodes,
  platformGroups,
  savedEditsCount,
  onSetShowLegend,
  onSetShowPlatformDrawer,
  onToggleHideStandalone,
  onToggleShowAllInfra,
  onToggleInfraGroup,
  onToggleInfraNode,
  onFocusInfraNode,
  onRestoreUserHiddenNode,
  onRestoreAllUserHidden,
  onResetSavedEdits,
}: {
  showLegend: boolean
  showPlatformDrawer: boolean
  showAllInfra: boolean
  autoShownInfra: boolean
  focusedDomainName?: string | null
  hideStandalone: boolean
  standaloneCount: number
  platformNodes: ArchNode[]
  visiblePlatformIds: Set<string>
  revealedPlatformIds: Set<string>
  hiddenUserNodes: ArchNode[]
  platformGroups: Array<{ name: string; nodes: ArchNode[]; status: ArchNode['status'] }>
  savedEditsCount: number
  onSetShowLegend: (v: boolean | ((prev: boolean) => boolean)) => void
  onSetShowPlatformDrawer: (v: boolean | ((prev: boolean) => boolean)) => void
  onToggleHideStandalone: () => void
  onToggleShowAllInfra: () => void
  onToggleInfraGroup: (groupName: string, show: boolean) => void
  onToggleInfraNode: (nodeId: string, show: boolean) => void
  onFocusInfraNode: (node: ArchNode) => void
  onRestoreUserHiddenNode: (nodeId: string) => void
  onRestoreAllUserHidden: () => void
  onResetSavedEdits: () => void
}) {
  const [drawerQuery, setDrawerQuery] = useState('')
  const [groupExpansionOverrides, setGroupExpansionOverrides] = useState<Record<string, boolean>>({})

  // Reset filter & manual collapse overrides when closing the drawer so reopening starts fresh.
  useEffect(() => {
    if (!showPlatformDrawer) {
      setDrawerQuery('')
      setGroupExpansionOverrides({})
    }
  }, [showPlatformDrawer])

  // Close open popovers on Escape only when no higher-priority overlay (e.g. `/` search) handled it.
  useEffect(() => {
    if (!showPlatformDrawer && !showLegend) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !e.defaultPrevented) {
        onSetShowPlatformDrawer(false)
        onSetShowLegend(false)
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [showPlatformDrawer, showLegend, onSetShowPlatformDrawer, onSetShowLegend])

  const q = drawerQuery.trim().toLowerCase()
  const filteredPlatformGroups = useMemo(() => {
    if (!q) {
      return platformGroups.map((g) => ({ ...g, totalNodes: g.nodes }))
    }
    return platformGroups
      .map((g) => {
        if (g.name.toLowerCase().includes(q)) return { ...g, totalNodes: g.nodes }
        const matching = g.nodes.filter(
          (n) => n.name.toLowerCase().includes(q) || n.reason.toLowerCase().includes(q),
        )
        return matching.length > 0 ? { ...g, nodes: matching, totalNodes: g.nodes } : null
      })
      .filter((g): g is NonNullable<typeof g> => g !== null)
  }, [platformGroups, q])

  const filteredHiddenUser = useMemo(() => {
    if (!q) return hiddenUserNodes
    return hiddenUserNodes.filter(
      (n) =>
        n.name.toLowerCase().includes(q) ||
        (n.namespace ?? '').toLowerCase().includes(q),
    )
  }, [hiddenUserNodes, q])

  const shownInfraCount = visiblePlatformIds.size
  const enabledInfraCount = revealedPlatformIds.size
  const hiddenInfraCount = Math.max(0, platformNodes.length - shownInfraCount)
  const hiddenInfraFaultStatus: ArchNode['status'] | null = useMemo(() => {
    let worst: ArchNode['status'] | null = null
    for (const n of platformNodes) {
      if (visiblePlatformIds.has(n.id)) continue
      if (n.status === 'unhealthy') return 'unhealthy'
      if (n.status === 'degraded') worst = 'degraded'
    }
    return worst
  }, [platformNodes, visiblePlatformIds])

  const hasPanelItems =
    platformNodes.length > 0 ||
    hiddenUserNodes.length > 0 ||
    savedEditsCount > 0 ||
    standaloneCount > 0 ||
    hideStandalone
  const defaultExpanded = q.length > 0 || platformGroups.length <= 3

  return (
    <div className="absolute bottom-3 left-3 z-20 flex flex-col items-start gap-2 max-w-[calc(100%-120px)]">
      {showLegend && (
        <div className="w-[330px] max-w-[90vw] rounded-xl border border-theme-border bg-theme-raised shadow-theme-lg p-3.5 text-xs space-y-2.5">
          <div className="flex items-center justify-between">
            <span className="font-semibold text-theme-text-primary">Diagram Key</span>
            <button
              type="button"
              onClick={() => onSetShowLegend(false)}
              className="p-0.5 rounded text-theme-text-tertiary hover:text-theme-text-primary"
            >
              <X className="w-3.5 h-3.5" />
            </button>
          </div>
          <div className="space-y-1.5 text-[11px]">
            <div className="flex items-center gap-2.5">
              <span className="w-7 h-4 rounded-full border-[1.5px] border-indigo-400 bg-indigo-50 dark:bg-indigo-950/60 shrink-0" />
              <span className="text-theme-text-primary font-medium w-24 shrink-0">Public Entry</span>
              <span className="text-theme-text-tertiary">Ingress / Gateway URL</span>
            </div>
            <div className="flex items-center gap-2.5">
              <span className="w-7 h-4 rounded border border-theme-border-light border-l-[3px] border-l-skyhook-500 bg-theme-surface shrink-0" />
              <span className="text-theme-text-primary font-medium w-24 shrink-0">App Service</span>
              <span className="text-theme-text-tertiary">API or web app</span>
            </div>
            <div className="flex items-center gap-2.5">
              <span className="w-7 h-4 rounded border border-dashed border-amber-500 border-l-[3px] border-l-solid bg-amber-50 dark:bg-amber-950/40 shrink-0" />
              <span className="text-theme-text-primary font-medium w-24 shrink-0">Worker / Job</span>
              <span className="text-theme-text-tertiary">Async or scheduled task</span>
            </div>
            <div className="flex items-center gap-2.5">
              <span className="w-7 h-4 rounded-t-[8px] rounded-b-[5px] border-[1.5px] border-emerald-500 bg-emerald-50 dark:bg-emerald-950/45 shrink-0" />
              <span className="text-theme-text-primary font-medium w-24 shrink-0">Data Store</span>
              <span className="text-theme-text-tertiary">Database, cache, queue</span>
            </div>
            <div className="flex items-center gap-2.5">
              <span className="w-7 h-4 rounded-lg border-2 border-dashed border-purple-400 bg-purple-50 dark:bg-purple-950/45 shrink-0" />
              <span className="text-theme-text-primary font-medium w-24 shrink-0">External</span>
              <span className="text-theme-text-tertiary">Third-party / outside cluster</span>
            </div>
            <div className="flex items-center gap-2.5">
              <span className="w-7 h-4 rounded border border-dashed border-slate-400 border-l-[3px] border-l-slate-400 bg-theme-well shrink-0" />
              <span className="text-theme-text-primary font-medium w-24 shrink-0">Infrastructure</span>
              <span className="text-theme-text-tertiary">Cluster add-on / controller</span>
            </div>
          </div>
          <div className="pt-2 border-t border-theme-border space-y-1 text-[11px] text-theme-text-secondary">
            <div className="flex items-center gap-2">
              <span className="w-6 border-t-2 border-skyhook-500 shrink-0" />
              <span>Solid line — live traffic or routing rule</span>
            </div>
            <div className="flex items-center gap-2">
              <span className="w-6 border-t-2 border-dashed border-theme-text-tertiary shrink-0" />
              <span>Dashed line — detected from app config</span>
            </div>
            <div className="text-[10px] text-theme-text-tertiary pt-1">
              Tip: Side-scroll or drag to pan. Click a card to inspect or change its role.
            </div>
          </div>
        </div>
      )}

      {showPlatformDrawer && hasPanelItems && (
        <div className="w-[410px] max-w-[92vw] max-h-[60vh] rounded-xl border border-theme-border bg-theme-raised shadow-theme-lg flex flex-col overflow-hidden">
          <div className="flex items-center justify-between gap-2 px-3.5 py-2.5 border-b border-theme-border">
            <div className="flex items-center gap-2 min-w-0">
              <Layers className="w-4 h-4 text-theme-text-secondary shrink-0" />
              <span className="text-xs font-semibold text-theme-text-primary truncate">
                {platformNodes.length > 0 ? 'Infrastructure & Visibility' : 'Hidden Components'}
              </span>
            </div>
            <button
              type="button"
              onClick={() => onSetShowPlatformDrawer(false)}
              className="p-1 rounded-md text-theme-text-tertiary hover:text-theme-text-primary hover:bg-theme-hover"
            >
              <X className="w-3.5 h-3.5" />
            </button>
          </div>

          {(platformNodes.length > 4 || hiddenUserNodes.length > 4 || drawerQuery.length > 0) && (
            <div className="px-3 py-2 border-b border-theme-border-subtle">
              <div className="relative">
                <Search className="w-3.5 h-3.5 text-theme-text-tertiary absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none" />
                <input
                  type="text"
                  value={drawerQuery}
                  onChange={(e) => {
                    setDrawerQuery(e.target.value)
                    setGroupExpansionOverrides({})
                  }}
                  placeholder="Filter by component or namespace…"
                  className="w-full pl-8 pr-7 py-1 text-[11px] rounded-lg bg-theme-field border border-theme-border text-theme-text-primary placeholder:text-theme-text-tertiary focus:outline-none focus:border-skyhook-500"
                />
                {drawerQuery && (
                  <button
                    type="button"
                    aria-label="Clear filter"
                    onClick={() => {
                      setDrawerQuery('')
                      setGroupExpansionOverrides({})
                    }}
                    className="absolute right-2 top-1/2 -translate-y-1/2 text-theme-text-tertiary hover:text-theme-text-primary"
                  >
                    <X className="w-3 h-3" />
                  </button>
                )}
              </div>
            </div>
          )}

          <div className="flex-1 overflow-y-auto p-3 space-y-3 text-xs">
            {/* Section 0: Standalone (unlinked) components filter */}
            {(standaloneCount > 0 || hideStandalone) && (
              <div className="flex items-center justify-between gap-2 px-2.5 py-2 rounded-lg border border-theme-border-subtle bg-theme-well/60">
                <div className="min-w-0">
                  <div className="text-[11px] font-semibold text-theme-text-primary">
                    Standalone components
                  </div>
                  <div className="text-[10px] text-theme-text-tertiary">
                    {standaloneCount === 0
                      ? 'No unlinked components in view'
                      : hideStandalone
                        ? `${standaloneCount} unlinked ${standaloneCount === 1 ? 'component' : 'components'} hidden`
                        : `${standaloneCount} with no detected links`}
                  </div>
                </div>
                <button
                  type="button"
                  aria-pressed={hideStandalone}
                  onClick={onToggleHideStandalone}
                  className={clsx(
                    'px-2.5 py-1 rounded-md text-[11px] font-medium border shrink-0 transition-colors',
                    hideStandalone
                      ? 'border-skyhook-500/40 bg-skyhook-600/12 text-accent-text hover:bg-skyhook-600/20'
                      : 'border-theme-border bg-theme-surface hover:border-skyhook-500 hover:text-accent-text text-theme-text-secondary',
                  )}
                >
                  {hideStandalone ? 'Show' : 'Hide'}
                </button>
              </div>
            )}

            {/* Section 1: Infrastructure (pure ephemeral visibility — never reclassifies roles!) */}
            {platformNodes.length > 0 && (
              <div className="space-y-2">
                <div className="flex items-center justify-between gap-2">
                  <div className="text-[11px] font-semibold text-theme-text-secondary">
                    Infrastructure{' '}
                    <span className="font-normal text-theme-text-tertiary">
                      {focusedDomainName && enabledInfraCount > shownInfraCount
                        ? `(${shownInfraCount} in ${focusedDomainName} · ${enabledInfraCount}/${platformNodes.length} enabled)`
                        : `(${shownInfraCount}/${platformNodes.length} shown)`}
                    </span>
                  </div>
                  {autoShownInfra ? (
                    <Badge tone="structural" size="sm">Auto-shown</Badge>
                  ) : (
                    <button
                      type="button"
                      onClick={onToggleShowAllInfra}
                      className="px-2 py-0.5 rounded-md text-[11px] font-medium border border-theme-border bg-theme-surface hover:bg-theme-hover text-theme-text-primary transition-colors"
                    >
                      {showAllInfra || enabledInfraCount === platformNodes.length ? 'Hide all' : 'Show all'}
                    </button>
                  )}
                </div>

                {filteredPlatformGroups.length === 0 ? (
                  <div className="text-[11px] text-theme-text-tertiary py-1">
                    No matching infrastructure components.
                  </div>
                ) : (
                  <div className="space-y-1">
                    {filteredPlatformGroups.map((g) => {
                      const enabledInGroup = g.totalNodes.filter((n) => revealedPlatformIds.has(n.id)).length
                      const shownInGroup = g.totalNodes.filter((n) => visiblePlatformIds.has(n.id)).length
                      const allGroupEnabled = enabledInGroup === g.totalNodes.length
                      const isFilteredSubset = g.nodes.length < g.totalNodes.length
                      const isExpanded =
                        g.name in groupExpansionOverrides
                          ? groupExpansionOverrides[g.name]
                          : defaultExpanded
                      return (
                        <div key={g.name} className="rounded-lg border border-theme-border-subtle bg-theme-well/60 overflow-hidden">
                          <div className="flex items-center justify-between gap-2 px-2.5 py-1.5">
                            <button
                              type="button"
                              aria-expanded={isExpanded}
                              onClick={() => {
                                setGroupExpansionOverrides((prev) => ({
                                  ...prev,
                                  [g.name]: !isExpanded,
                                }))
                              }}
                              className="flex items-center gap-1.5 min-w-0 flex-1 text-left"
                            >
                              {isExpanded ? (
                                <ChevronDown className="w-3.5 h-3.5 text-theme-text-tertiary shrink-0" />
                              ) : (
                                <ChevronRight className="w-3.5 h-3.5 text-theme-text-tertiary shrink-0" />
                              )}
                              <span className={clsx('h-2 w-2 rounded-full shrink-0', statusDotClass(g.status))} />
                              <span className="text-[11px] font-semibold text-theme-text-primary truncate">
                                {g.name}
                              </span>
                              <span className="text-[10px] text-theme-text-tertiary whitespace-nowrap shrink-0">
                                {isFilteredSubset
                                  ? `${g.nodes.length}/${g.totalNodes.length} matched`
                                  : shownInGroup > 0
                                    ? `${shownInGroup}/${g.totalNodes.length} shown`
                                    : enabledInGroup > 0
                                      ? `${enabledInGroup}/${g.totalNodes.length} enabled`
                                      : `${g.totalNodes.length}`}
                              </span>
                            </button>
                            {!autoShownInfra && (
                              <button
                                type="button"
                                aria-label={
                                  allGroupEnabled
                                    ? `Hide all ${g.totalNodes.length} components in ${g.name}`
                                    : `Show all ${g.totalNodes.length} components in ${g.name}`
                                }
                                onClick={() => onToggleInfraGroup(g.name, !allGroupEnabled)}
                                className={clsx(
                                  'px-2 py-0.5 rounded-md text-[11px] border shrink-0 transition-colors',
                                  allGroupEnabled
                                    ? 'border-skyhook-500/40 bg-skyhook-600/12 text-accent-text hover:bg-skyhook-600/20'
                                    : 'border-theme-border bg-theme-surface hover:border-skyhook-500 hover:text-accent-text text-theme-text-secondary',
                                )}
                              >
                                {allGroupEnabled ? 'Hide' : 'Show'}
                              </button>
                            )}
                          </div>

                          {isExpanded && (
                            <div className="px-2 pb-2 pt-0.5 space-y-1 border-t border-theme-border-subtle/70">
                              {g.nodes.map((n) => {
                                const isEnabled = revealedPlatformIds.has(n.id)
                                return (
                                  <div
                                    key={n.id}
                                    className="flex items-center justify-between gap-2 px-2 py-1 rounded-md bg-theme-surface/80 hover:bg-theme-hover/60 transition-colors"
                                  >
                                    <button
                                      type="button"
                                      onClick={() => onFocusInfraNode(n)}
                                      className="flex items-center gap-1.5 min-w-0 flex-1 text-left"
                                    >
                                      <span className={clsx('h-1.5 w-1.5 rounded-full shrink-0', statusDotClass(n.status))} />
                                      <div className="min-w-0 flex-1">
                                        <div className="text-[11px] font-medium text-theme-text-primary truncate">
                                          {n.name}
                                        </div>
                                        <TruncatedText
                                          text={n.reason}
                                          className="text-[10px] text-theme-text-tertiary"
                                        />
                                      </div>
                                    </button>
                                    {!autoShownInfra && (
                                      <button
                                        type="button"
                                        aria-label={isEnabled ? `Hide ${n.name}` : `Show ${n.name}`}
                                        onClick={() => onToggleInfraNode(n.id, !isEnabled)}
                                        className={clsx(
                                          'px-2 py-0.5 rounded-md text-[10px] border shrink-0 transition-colors',
                                          isEnabled
                                            ? 'border-skyhook-500/40 bg-skyhook-600/12 text-accent-text hover:bg-skyhook-600/20'
                                            : 'border-theme-border bg-theme-surface hover:border-skyhook-500 hover:text-accent-text text-theme-text-secondary',
                                        )}
                                      >
                                        {isEnabled ? 'Hide' : 'Show'}
                                      </button>
                                    )}
                                  </div>
                                )
                              })}
                            </div>
                          )}
                        </div>
                      )
                    })}
                  </div>
                )}
              </div>
            )}

            {/* Section 2: Explicitly hidden by user (disjoint from Infrastructure) */}
            {filteredHiddenUser.length > 0 && (
              <div className="space-y-1.5 pt-1">
                <div className="flex items-center justify-between gap-2">
                  <div className="text-[11px] font-semibold text-theme-text-secondary">
                    Hidden by you ({hiddenUserNodes.length})
                  </div>
                  {hiddenUserNodes.length > 1 && (
                    <button
                      type="button"
                      onClick={onRestoreAllUserHidden}
                      className="text-[11px] font-medium text-accent-text hover:underline"
                    >
                      Restore all
                    </button>
                  )}
                </div>
                {filteredHiddenUser.map((n) => (
                  <div
                    key={n.id}
                    className="flex items-center justify-between gap-2 px-2.5 py-1.5 rounded-lg bg-theme-well"
                  >
                    <div className="min-w-0">
                      <div className="text-[11px] font-medium text-theme-text-primary truncate">
                        {n.name}
                      </div>
                      <div className="text-[10px] text-theme-text-tertiary truncate">
                        {n.namespace ? `${n.namespace} · ` : ''}{roleDisplayName(n.layer)}
                      </div>
                    </div>
                    <button
                      type="button"
                      onClick={() => onRestoreUserHiddenNode(n.id)}
                      className="flex items-center gap-1 px-2 py-0.5 rounded-md text-[11px] bg-theme-surface border border-theme-border hover:bg-theme-hover text-theme-text-primary shrink-0"
                    >
                      <Eye className="w-3 h-3" />
                      Restore
                    </button>
                  </div>
                ))}
              </div>
            )}
          </div>

          {savedEditsCount > 0 && (
            <div className="flex items-center justify-between gap-2 px-3.5 py-2 border-t border-theme-border bg-theme-well/60 text-[11px]">
              <span className="text-theme-text-tertiary">
                {savedEditsCount} saved {savedEditsCount === 1 ? 'edit' : 'edits'} for this cluster
              </span>
              <button
                type="button"
                onClick={onResetSavedEdits}
                className="inline-flex items-center gap-1 font-medium text-theme-text-secondary hover:text-theme-text-primary transition-colors"
              >
                <RotateCcw className="w-3 h-3" />
                Reset edits
              </button>
            </div>
          )}
        </div>
      )}

      <div className="flex items-center gap-2 flex-wrap">
        {hasPanelItems && (
          <Tooltip
            disabled={showPlatformDrawer}
            content={
              platformNodes.length > 0
                ? hiddenInfraFaultStatus
                  ? `Show or hide cluster add-ons and controllers (${hiddenInfraFaultStatus} items currently hidden)`
                  : 'Show or hide cluster add-ons, controllers, and user-hidden items'
                : hiddenUserNodes.length > 0
                  ? 'Restore components you hid from this diagram'
                  : 'Manage or reset your saved role overrides for this cluster'
            }
            position="top"
          >
            <button
              type="button"
              onClick={() => {
                onSetShowLegend(false)
                onSetShowPlatformDrawer((v) => !v)
              }}
              className={clsx(
                'flex items-center gap-2 px-3 py-1.5 rounded-xl border backdrop-blur shadow-theme-sm transition-colors text-xs',
                showPlatformDrawer
                  ? 'border-skyhook-500 bg-skyhook-600/12 text-theme-text-primary'
                  : 'border-theme-border bg-theme-surface/95 hover:bg-theme-hover',
              )}
            >
              <Layers className="w-3.5 h-3.5 text-theme-text-secondary shrink-0" />
              <span className="font-medium text-theme-text-primary">
                {platformNodes.length > 0
                  ? 'Infrastructure'
                  : hideStandalone && standaloneCount > 0
                    ? 'Visibility'
                    : hiddenUserNodes.length > 0
                      ? 'Hidden'
                      : savedEditsCount > 0
                        ? 'Edits'
                        : 'Visibility'}
              </span>
              {hiddenInfraFaultStatus && (
                <span
                  role="img"
                  className={clsx('h-2 w-2 rounded-full shrink-0', statusDotClass(hiddenInfraFaultStatus))}
                  aria-label={`Hidden infrastructure has ${hiddenInfraFaultStatus} components`}
                />
              )}
              {platformNodes.length > 0 && (
                <Badge
                  tone={shownInfraCount > 0 ? 'accent1' : 'structural'}
                  size="sm"
                >
                  {hiddenInfraCount === 0
                    ? `${shownInfraCount} shown`
                    : shownInfraCount > 0
                      ? `${shownInfraCount}/${platformNodes.length} shown`
                      : `${hiddenInfraCount} hidden`}
                </Badge>
              )}
              {hideStandalone && standaloneCount > 0 && (
                <Badge tone="accent1" size="sm">
                  {standaloneCount} standalone hidden
                </Badge>
              )}
              {hiddenUserNodes.length > 0 && (
                <Badge tone="note" size="sm">
                  {hiddenUserNodes.length} hidden by you
                </Badge>
              )}
              {platformNodes.length === 0 && hiddenUserNodes.length === 0 && !(hideStandalone && standaloneCount > 0) && savedEditsCount > 0 && (
                <Badge tone="structural" size="sm">
                  {savedEditsCount}
                </Badge>
              )}
              {platformNodes.length > 0 && shownInfraCount === 0 && !(hideStandalone && standaloneCount > 0) && (
                <span className="text-[11px] text-theme-text-tertiary hidden sm:inline truncate max-w-[200px]">
                  {platformGroups
                    .slice(0, 3)
                    .map((g) => g.name)
                    .join(', ')}
                  {platformGroups.length > 3 ? ` +${platformGroups.length - 3}` : ''}
                </span>
              )}
            </button>
          </Tooltip>
        )}

        <Tooltip disabled={showLegend} content="See what each shape and line style means" position="top">
          <button
            type="button"
            onClick={() => {
              onSetShowPlatformDrawer(false)
              onSetShowLegend((v) => !v)
            }}
            className={clsx(
              'flex items-center gap-1.5 px-2.5 py-1.5 rounded-xl border shadow-theme-sm transition-colors text-xs',
              showLegend
                ? 'border-skyhook-500 bg-skyhook-600/15 text-accent-text font-medium'
                : 'border-theme-border bg-theme-surface/95 backdrop-blur text-theme-text-secondary hover:bg-theme-hover hover:text-theme-text-primary',
            )}
          >
            <HelpCircle className="w-3.5 h-3.5 shrink-0" />
            <span>Key</span>
          </button>
        </Tooltip>
      </div>
    </div>
  )
}
