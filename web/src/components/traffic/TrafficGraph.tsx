import { useMemo, useEffect, useState, useCallback, useRef, type MutableRefObject } from 'react'
import {
  ReactFlow,
  Background,
  Controls,
  useNodesState,
  useEdgesState,
  useReactFlow,
  MarkerType,
  Handle,
  Position,
  type Node,
  type Edge,
  type NodeMouseHandler,
  type EdgeMouseHandler,
} from '@xyflow/react'
import '@xyflow/react/dist/style.css'
import type { ELK } from 'elkjs/lib/elk.bundled.js'
import type { AggregatedFlow, TrafficPortSource } from '../../types'
import { clsx } from 'clsx'
import { X, ArrowRight, Globe, Server, Activity, Puzzle, Crosshair } from 'lucide-react'
import { GraphExportButton, MiddleEllipsis, PaneLoader } from '@skyhook-io/k8s-ui'
import { isClusterAddon, type AddonMode } from './TrafficView'
import { SEVERITY_BADGE, SEVERITY_DOT, SEVERITY_TEXT } from '@skyhook-io/k8s-ui/utils/badge-colors'
import { getNamespaceColor } from '../../utils/traffic-colors'
import { Tooltip } from '../ui/Tooltip'
import { TrafficData } from './TrafficData'
import { describeTrafficNode } from './traffic-export'
import { dataByProtocol, protocolsOf, throughputLabel, totalDataByProtocol, protocolName, isRateBasedSource, reportsVolumeCounts, flowsHaveL7, isExternalKind, requestRateOf, errorRateOf, formatRate, formatConnections, formatVolume, MAX_VISIBLE_PORTS, displayVolume, latencyWeightOf, edgesOnPort, protocolLabel, portLabel, type TrafficFocus } from './trafficFilters'

// ELK is 1.5 MB; load it with the first traffic layout, not with the app.
let elkPromise: Promise<ELK> | null = null
function loadElk(): Promise<ELK> {
  elkPromise ??= import('elkjs/lib/elk.bundled.js')
    .then(({ default: ELKImpl }) => new ELKImpl({ algorithms: ['layered'] }))
    .catch((err) => {
      // Let a later layout try again where the browser refetches failed
      // modules. Chromium caches the failure until reload, so there the
      // graph stays unavailable until the user reloads.
      elkPromise = null
      throw err
    })
  return elkPromise
}

// ELK layout options for traffic graph
const elkOptions = {
  'elk.algorithm': 'layered',
  'elk.direction': 'RIGHT',
  'elk.spacing.nodeNode': '50',
  'elk.layered.spacing.nodeNodeBetweenLayers': '150',
  'elk.layered.spacing.edgeNodeBetweenLayers': '40',
  'elk.edgeRouting': 'ORTHOGONAL',
  'elk.layered.nodePlacement.strategy': 'NETWORK_SIMPLEX',
  'elk.layered.crossingMinimization.strategy': 'LAYER_SWEEP',
}

// Exported selection info for parent components (e.g., to filter flow list)
export interface TrafficGraphSelection {
  type: 'node' | 'edge'
  // For node: the node ID (ns/name or just name)
  // For edge: source and destination IDs
  nodeId?: string
  sourceId?: string
  destId?: string
  port?: number
  // The graph draws traffic of unknown direction, and likely overlay, as its own edge.
  directionUnknown?: boolean
  likelyOverlay?: boolean
}

interface TrafficGraphProps {
  flows: AggregatedFlow[]
  hotPathThreshold?: number
  showNamespaceGroups?: boolean
  serviceCategories?: Map<string, string>
  addonMode?: AddonMode
  trafficSource?: string
  /** The selection, owned by the view: the graph shows it and reports clicks. */
  selection?: TrafficGraphSelection | null
  onSelectionChange?: (selection: TrafficGraphSelection | null) => void
  /** Narrows the view to a node and its neighbors. */
  onFocus?: (focus: TrafficFocus) => void
  /** The focused node, which is not offered as a focus again. */
  focusedId?: string
  /** Whether the layout engine failed to load, in which case the graph draws
   *  nothing and the view lists the connections in its place. */
  onLayoutUnavailable: (unavailable: boolean) => void
  /** Seconds the byte figures cover, so an edge measured only in bytes can be
   *  labelled with its throughput. */
  windowSeconds: number
  /** Saves an exported image instead of a browser download (desktop app). */
  onDownloadBlob?: (blob: Blob, filename: string) => void
}

// Phase 2.1: Calculate edge width based on connection count (log scale)
function getEdgeWidth(connections: number): number {
  // 1K -> 1.5px, 10K -> 2.5px, 100K -> 3.5px, 1M -> 4.5px, 10M -> 5.5px
  return Math.min(6, Math.max(1.5, Math.log10(Math.max(connections, 1000)) - 1.5))
}

function formatLatency(ms: number): string {
  if (ms >= 1000) return `${(ms / 1000).toFixed(1)}s`
  if (ms >= 1) return `${ms.toFixed(1)}ms`
  return `${(ms * 1000).toFixed(0)}µs`
}

function latencyColor(ms: number): string {
  if (ms > 500) return SEVERITY_TEXT.error
  if (ms > 200) return SEVERITY_TEXT.warning
  if (ms > 50) return SEVERITY_TEXT.info
  return SEVERITY_TEXT.success
}

const STATUS_COLORS: Record<string, { bg: string; text: string }> = {
  '2xx': { bg: SEVERITY_DOT.success, text: SEVERITY_TEXT.success },
  '3xx': { bg: SEVERITY_DOT.info, text: SEVERITY_TEXT.info },
  '4xx': { bg: SEVERITY_DOT.warning, text: SEVERITY_TEXT.warning },
  '5xx': { bg: SEVERITY_DOT.error, text: SEVERITY_TEXT.error },
}

const VERDICT_BADGE: Record<string, string> = {
  forwarded: SEVERITY_BADGE.success,
  dropped: SEVERITY_BADGE.error,
  error: SEVERITY_BADGE.warning,
}

function StatusDistributionBar({ counts }: { counts: Record<string, number> }) {
  const total = Object.values(counts).reduce((a, b) => a + b, 0)
  if (total === 0) return null
  const order = ['2xx', '3xx', '4xx', '5xx']
  return (
    <div className="space-y-1">
      <div className="flex h-2 rounded overflow-hidden gap-px">
        {order.map(key => {
          const count = counts[key] ?? 0
          if (count === 0) return null
          const pct = (count / total) * 100
          return <div key={key} className={clsx('h-full', STATUS_COLORS[key]?.bg ?? 'bg-gray-500')} style={{ width: `${pct}%` }} />
        })}
      </div>
      <div className="flex flex-wrap gap-2 text-[10px]">
        {order.map(key => {
          const count = counts[key] ?? 0
          if (count === 0) return null
          return (
            <span key={key} className={STATUS_COLORS[key]?.text ?? 'text-gray-400'}>
              {key}: {count}
            </span>
          )
        })}
      </div>
    </div>
  )
}

// Port info with connection count
interface PortInfo {
  port: number
  connections: number
  /** Set when no edge observed this port: taken from a Service, or, on port 0, several Service ports. */
  portSource?: TrafficPortSource
}

interface TrafficNodeData extends Record<string, unknown> {
  label: string
  namespace?: string
  kind: string
  workload?: string
  workloadKind?: string
  connections?: number
  totalConnections?: number // Total connections for this node
  namespaceColor?: string // Background color for namespace grouping
  isHotPath?: boolean // Whether this node is on a hot path
  isFocused?: boolean // The endpoint the view is focused on
  isAddonNode?: boolean // Whether this is a cluster addon node
  serviceCategory?: string // For external nodes: database, cloud, etc.
  ports?: PortInfo[] // All inbound ports sorted by connection count
  nodeHeight?: number // Dynamic height based on ports
  connLabel?: string // Label for connections: "conn" or "req/s"
}

// Service category colors for external nodes
const SERVICE_CATEGORY_COLORS: Record<string, { bg: string; border: string; dot: string }> = {
  database: { bg: 'bg-violet-500/20', border: 'border-violet-500/50', dot: 'bg-violet-500' },
  cloud: { bg: 'bg-cyan-500/20', border: 'border-cyan-500/50', dot: 'bg-cyan-500' },
  monitoring: { bg: 'bg-lime-500/20', border: 'border-lime-500/50', dot: 'bg-lime-500' },
  payment: { bg: 'bg-emerald-500/20', border: 'border-emerald-500/50', dot: 'bg-emerald-500' },
  auth: { bg: 'bg-amber-500/20', border: 'border-amber-500/50', dot: 'bg-amber-500' },
  email: { bg: 'bg-pink-500/20', border: 'border-pink-500/50', dot: 'bg-pink-500' },
  messaging: { bg: 'bg-purple-500/20', border: 'border-purple-500/50', dot: 'bg-purple-500' },
  cache: { bg: 'bg-orange-500/20', border: 'border-orange-500/50', dot: 'bg-orange-500' },
  infra: { bg: 'bg-slate-500/20', border: 'border-slate-500/50', dot: 'bg-slate-500' },
  web: { bg: 'bg-blue-500/20', border: 'border-blue-500/50', dot: 'bg-blue-500' },
}

const NODE_WIDTH = 180
const NODE_BASE_HEIGHT = 56 // Base height without ports
const NODE_PORT_HEIGHT = 18 // Height per port row

// Custom node component
export function TrafficNode({ data }: { data: TrafficNodeData }) {
  const isExternal = isExternalKind(data.kind)
  const isInternet = data.kind === 'Internet'
  const isAddonInternet = data.kind === 'AddonInternet' // Separate internet for addon traffic
  const isAddon = data.kind === 'Addon'
  const isAddonNode = data.isAddonNode // Node is part of addon group
  const categoryColors = data.serviceCategory ? SERVICE_CATEGORY_COLORS[data.serviceCategory] : null
  const hasNamespaceColor = !isExternal && !isInternet && !isAddon && !isAddonNode && !isAddonInternet && data.namespaceColor

  return (
    <div
      className={clsx(
        'px-3 py-2 rounded-lg border shadow-sm relative transition-all',
        isAddonInternet
          ? 'bg-purple-500/30 border-purple-400/50' // Purple internet for addons (outside group)
          : isInternet
            ? 'bg-sky-500/20 border-sky-500/50'
            : isAddon
              ? 'bg-purple-500/20 border-purple-500/50'
              : isAddonNode
                ? 'bg-purple-900/60 border-purple-500/50'
                : isExternal
                  ? categoryColors
                    ? `${categoryColors.bg} ${categoryColors.border}`
                    : 'bg-yellow-500/10 border-yellow-500/30'
                  : hasNamespaceColor
                    ? 'border-white/20'
                    : 'bg-theme-surface border-theme-border',
        data.isFocused ? 'ring-2 ring-skyhook-500' : data.isHotPath && 'ring-2 ring-orange-500/50'
      )}
      style={{
        width: NODE_WIDTH,
        backgroundColor: hasNamespaceColor ? data.namespaceColor : undefined,
      }}
    >
      {/* Handles for edge connections */}
      <Handle type="target" position={Position.Left} className="!bg-gray-400 !w-2 !h-2" />
      <Handle type="source" position={Position.Right} className="!bg-gray-400 !w-2 !h-2" />

      <div className="flex items-center gap-2">
        {isAddonInternet ? (
          <Globe className="w-4 h-4 text-purple-400 shrink-0" />
        ) : isInternet ? (
          <Globe className="w-4 h-4 text-sky-400 shrink-0" />
        ) : isAddon ? (
          <div className="w-2 h-2 rounded-full shrink-0 bg-purple-500" />
        ) : isAddonNode ? (
          <div className="w-2 h-2 rounded-full shrink-0 bg-purple-400" />
        ) : (
          <div
            className={clsx(
              'w-2 h-2 rounded-full shrink-0',
              data.isHotPath
                ? 'bg-orange-500'
                : isExternal
                  ? categoryColors?.dot || 'bg-yellow-500'
                  : 'bg-green-500'
            )}
          />
        )}
        <div className="flex-1 min-w-0">
          {/* Middle-cut: workloads of one release share a long prefix and differ only at the end.
              MiddleEllipsis exposes only the cut text, so screen readers get the full name instead. */}
          <span className="sr-only">{data.label}</span>
          <div aria-hidden="true">
            <MiddleEllipsis text={data.label} title={data.label} className={clsx(
              'text-sm font-medium',
              isAddonInternet ? 'text-purple-300' : isInternet ? 'text-sky-300' : (isAddon || isAddonNode) ? 'text-purple-200' : hasNamespaceColor ? 'text-white' : 'text-theme-text-primary'
            )} />
          </div>
          {data.namespace ? (
            <div className={clsx(
              'text-xs truncate',
              (hasNamespaceColor || isAddonNode) ? 'text-white/70' : 'text-theme-text-tertiary'
            )}>
              {data.namespace}
            </div>
          ) : isAddonInternet ? (
            <div className="text-xs text-purple-400/70 truncate">
              Inbound traffic
            </div>
          ) : isInternet ? (
            <div className="text-xs text-sky-400/70 truncate">
              Inbound traffic
            </div>
          ) : isAddon ? (
            <div className="text-xs text-purple-400/70 truncate">
              Monitoring, logging, etc.
            </div>
          ) : isExternal && data.serviceCategory && (
            <div className="text-xs text-theme-text-tertiary truncate capitalize">
              {data.serviceCategory}
            </div>
          )}
        </div>
      </div>
      {data.workload && data.workload !== data.label && (
        <div className={clsx(
          'text-xs mt-1 truncate',
          hasNamespaceColor ? 'text-white/70' : 'text-theme-text-tertiary'
        )}>
          {data.workload}
        </div>
      )}
      {/* Ports section */}
      {data.ports && data.ports.filter(p => portLabel(p.port, p.portSource) !== null).length > 0 && (
        <div className="mt-1.5 space-y-0.5">
          {data.ports.filter(p => portLabel(p.port, p.portSource) !== null).slice(0, MAX_VISIBLE_PORTS).map((portInfo) => (
            <div key={portInfo.port} className="flex items-center justify-between gap-1 text-xs">
              <span className={clsx(
                'font-mono',
                (hasNamespaceColor || isAddonNode) ? 'text-cyan-300' : 'text-blue-600 dark:text-blue-300'
              )}>
                :{portLabel(portInfo.port, portInfo.portSource)}
              </span>
              {/* A port serving traffic with no HTTP has no request rate to show, and
                  "0" beside the port reads as an idle port rather than an unmeasured
                  one. The port itself is still worth listing. */}
              {portInfo.connections > 0 && (
                <span className={clsx(
                  'truncate',
                  data.isHotPath
                    ? 'text-orange-400'
                    : (hasNamespaceColor || isAddonNode)
                      ? 'text-white/60'
                      : 'text-theme-text-tertiary'
                )}>
                  {formatVolume(portInfo.connections, data.connLabel === 'req/s')}{data.connLabel === 'req/s' ? '/s' : ''}
                </span>
              )}
            </div>
          ))}
          {data.ports.filter(p => portLabel(p.port, p.portSource) !== null).length > MAX_VISIBLE_PORTS && (
            <div className={clsx(
              'text-xs',
              (hasNamespaceColor || isAddonNode) ? 'text-white/50' : 'text-theme-text-tertiary'
            )}>
              +{data.ports.filter(p => portLabel(p.port, p.portSource) !== null).length - MAX_VISIBLE_PORTS} more
            </div>
          )}
        </div>
      )}
      {/* Total connections (only if no ports shown, or all ports are 0) */}
      {(!data.ports || data.ports.filter(p => portLabel(p.port, p.portSource) !== null).length === 0) && data.totalConnections != null && data.totalConnections > 0 && (
        <div className="mt-1">
          <span className={clsx(
            'text-xs truncate',
            data.isHotPath
              ? 'text-orange-400 font-medium'
              : (hasNamespaceColor || isAddonNode)
                ? 'text-white/70'
                : 'text-theme-text-tertiary'
          )}>
            {formatVolume(data.totalConnections, data.connLabel === 'req/s')} {data.connLabel || 'conn'}
          </span>
        </div>
      )}
    </div>
  )
}

// Legend component
// The HTTP, DNS and 5xx lines appear only when the flows carry that detail: a
// source that sees connections only can never draw them.
function TrafficLegend({ showL7 }: { showL7: boolean }) {
  return (
    // Clears the graph controls, which sit in the same corner.
    <div className="absolute bottom-2 left-14 bg-theme-raised border border-theme-border rounded-lg p-2.5 text-xs z-10 shadow-lg max-w-xs">
      <div className="font-medium text-theme-text-primary mb-2">Legend</div>
      <div className="space-y-1.5">
        <div className="flex items-center gap-2">
          <svg width="24" height="8" className="shrink-0">
            <line x1="0" y1="4" x2="24" y2="4" stroke="#f97316" strokeWidth="2" strokeDasharray="4 2" />
          </svg>
          <span className="text-theme-text-secondary">Hot path (top 10%)</span>
        </div>
        {showL7 && (
        <div className="flex items-center gap-2">
          <svg width="24" height="8" className="shrink-0">
            <line x1="0" y1="4" x2="24" y2="4" stroke="#3b82f6" strokeWidth="2" />
          </svg>
          <span className="text-theme-text-secondary">HTTP / gRPC</span>
        </div>
        )}
        <div className="flex items-center gap-2">
          <svg width="24" height="8" className="shrink-0" aria-hidden="true">
            <line x1="0" y1="4" x2="20" y2="4" stroke="currentColor" strokeWidth="2" className="text-theme-text-tertiary" />
            <polygon points="20,1 24,4 20,7" className="fill-theme-text-tertiary" />
          </svg>
          <span className="text-theme-text-secondary">Arrow = who opened it</span>
        </div>
        <div className="flex items-center gap-2">
          <svg width="24" height="8" className="shrink-0" aria-hidden="true">
            <line x1="0" y1="4" x2="24" y2="4" stroke="currentColor" strokeWidth="2" className="text-theme-text-tertiary" />
          </svg>
          <span className="text-theme-text-secondary">No arrow = direction unknown</span>
        </div>
        {showL7 && (
          <>
            <div className="flex items-center gap-2">
              <svg width="24" height="8" className="shrink-0">
                <line x1="0" y1="4" x2="24" y2="4" stroke="#06b6d4" strokeWidth="2" />
              </svg>
              <span className="text-theme-text-secondary">DNS</span>
            </div>
            <div className="flex items-center gap-2">
              <svg width="24" height="8" className="shrink-0">
                <line x1="0" y1="4" x2="24" y2="4" stroke="#ef4444" strokeWidth="2" />
              </svg>
              <span className="text-theme-text-secondary">Errors (5xx)</span>
            </div>
          </>
        )}
        <div className="flex items-center gap-2">
          <svg width="24" height="8" className="shrink-0">
            <line x1="0" y1="4" x2="24" y2="4" stroke="#ef4444" strokeWidth="2" strokeDasharray="6 3" />
          </svg>
          <span className="text-theme-text-secondary">Dropped</span>
        </div>
        <div className="flex items-center gap-2">
          <svg width="24" height="8" className="shrink-0">
            <line x1="0" y1="4" x2="24" y2="4" stroke="#6b7280" strokeWidth="2" />
          </svg>
          <span className="text-theme-text-secondary">TCP</span>
        </div>
        <div className="pt-1.5 border-t border-theme-border text-theme-text-tertiary italic">
          Thicker = more traffic
        </div>
      </div>

    </div>
  )
}

// Selection state types
type SelectionType = 'node' | 'edge' | null
interface Selection {
  type: SelectionType
  id: string
  data?: TrafficNodeData | EdgeData
}

interface EdgeData {
  source: string
  target: string
  port: number
  connections: number
  protocol: string
  flow?: AggregatedFlow
}

// Details panel component
function DetailsPanel({
  selection,
  onClose,
  onFocus,
  flows,
  isRateBased,
  hasVolumeCounts,
}: {
  selection: Selection
  onClose: () => void
  onFocus?: () => void
  flows: AggregatedFlow[]
  // True for sources that measure a rate rather than counting connections —
  // Istio and Beyla both do. Changes the wording and the /s suffix.
  isRateBased: boolean
  hasVolumeCounts: boolean
}) {
  if (!selection) return null

  const isNode = selection.type === 'node'
  const nodeData = isNode ? (selection.data as TrafficNodeData) : null
  const edgeData = !isNode ? (selection.data as EdgeData) : null
  const edgeDataFigures = edgeData?.flow ? dataByProtocol(edgeData.flow) : []
  const edgeProtocolKeys = edgeData?.flow ? protocolsOf(edgeData.flow) : []
  const edgeProtocols = edgeProtocolKeys.map(protocolName).join(' + ')
  const edgeL7 = edgeData?.flow?.l7Protocol
  const distinctL7 = edgeL7 && edgeL7.toLowerCase() !== 'mixed' && !edgeProtocolKeys.some(p => p.toLowerCase() === edgeL7.toLowerCase())

  // Find related flows for node
  const relatedFlows = isNode
    ? flows.filter(f => {
        const sourceId = f.source.namespace ? `${f.source.namespace}/${f.source.name}` : f.source.name
        const destId = f.destination.namespace ? `${f.destination.namespace}/${f.destination.name}` : f.destination.name
        return (f.source.kind !== 'SkipEdge' && sourceId === selection.id) ||
          (f.destination.kind !== 'SkipEdge' && destId === selection.id)
      })
    : []

  // Categorize flows by direction
  const incomingFlows = relatedFlows.filter(f => {
    const destId = f.destination.namespace ? `${f.destination.namespace}/${f.destination.name}` : f.destination.name
    return f.destination.kind !== 'SkipEdge' && destId === selection.id
  })
  const outgoingFlows = relatedFlows.filter(f => {
    const sourceId = f.source.namespace ? `${f.source.namespace}/${f.source.name}` : f.source.name
    return f.source.kind !== 'SkipEdge' && sourceId === selection.id
  })

  // Compute aggregate stats for node
  const nodeStats = isNode ? {
    data: totalDataByProtocol(relatedFlows),
    protocols: relatedFlows.reduce((acc, f) => {
      const proto = protocolName(f.protocol || 'tcp')
      acc[proto] = (acc[proto] || 0) + displayVolume(f, isRateBased)
      return acc
    }, {} as Record<string, number>),
    lastSeen: relatedFlows.reduce((latest, f) => {
      if (!f.lastSeen) return latest
      return !latest || f.lastSeen > latest ? f.lastSeen : latest
    }, null as string | null),
    flowCount: relatedFlows.reduce((sum, f) => sum + (f.flowCount || 1), 0),
    totalRequests: relatedFlows.reduce((sum, f) => sum + requestRateOf(f), 0),
    totalErrors: relatedFlows.reduce((sum, f) => sum + errorRateOf(f), 0),
    l7Protocols: relatedFlows.reduce((acc, f) => {
      if (f.l7Protocol) acc.add(f.l7Protocol)
      return acc
    }, new Set<string>()),
    // Percentiles of separate edges do not combine into a node percentile, so
    // the node shows the slowest edge's P95 as that edge's, named.
    slowestP95: (() => {
      let slowest: AggregatedFlow | undefined
      for (const f of relatedFlows) {
        if (f.latencyP95Ms && (!slowest || f.latencyP95Ms > slowest.latencyP95Ms!)) slowest = f
      }
      return slowest && { ms: slowest.latencyP95Ms!, edge: `${slowest.source.workload || slowest.source.name} → ${slowest.destination.workload || slowest.destination.name}` }
    })(),
    // A metric-based source reports only an average per edge. The node's is
    // those averages weighted by the traffic each stands for, so a slow trickle
    // does not stand for a node that answers almost everything quickly.
    avgLatencyMs: (() => {
      const total = relatedFlows.reduce((sum, f) => sum + latencyWeightOf(f), 0)
      if (total === 0) return undefined
      return relatedFlows.reduce((sum, f) => sum + (f.avgLatencyMs ?? 0) * latencyWeightOf(f), 0) / total
    })(),
    // Aggregate HTTP status distribution
    httpStatusCounts: relatedFlows.reduce((acc, f) => {
      if (f.httpStatusCounts) {
        for (const [k, v] of Object.entries(f.httpStatusCounts)) {
          acc[k] = (acc[k] || 0) + v
        }
      }
      return acc
    }, {} as Record<string, number>),
    // Aggregate verdict counts
    verdictCounts: relatedFlows.reduce((acc, f) => {
      if (f.verdictCounts) {
        for (const [k, v] of Object.entries(f.verdictCounts)) {
          acc[k] = (acc[k] || 0) + v
        }
      }
      return acc
    }, {} as Record<string, number>),
  } : null

  return (
    <div className="absolute top-2 right-2 w-80 max-h-[calc(100%-1rem)] bg-theme-raised border border-theme-border rounded-lg shadow-xl overflow-hidden flex flex-col z-50">
      {/* Header */}
      <div className="flex items-center justify-between px-3 py-2 border-b border-theme-border bg-theme-elevated">
        <div className="flex items-center gap-2">
          {isNode ? (
            nodeData?.kind === 'Internet' ? (
              <Globe className="h-4 w-4 text-sky-400" />
            ) : nodeData?.kind === 'Addon' ? (
              <Server className="h-4 w-4 text-purple-400" />
            ) : nodeData && isExternalKind(nodeData.kind) ? (
              <Globe className="h-4 w-4 text-yellow-500" />
            ) : (
              <Server className="h-4 w-4 text-blue-500" />
            )
          ) : (
            <Activity className="h-4 w-4 text-green-500" />
          )}
          <span className="text-sm font-medium text-theme-text-primary">
            {isNode ? (nodeData?.kind === 'Internet' ? 'Internet Traffic' : nodeData?.kind === 'Addon' ? 'Cluster Addons' : 'Service Details') : 'Connection Details'}
          </span>
        </div>
        <div className="flex items-center gap-1">
          {onFocus && (
            <Tooltip content="Show only this and what it talks to">
              <button
                type="button"
                onClick={onFocus}
                className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded text-[11px] text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-hover"
              >
                <Crosshair className="h-3.5 w-3.5" /> Focus
              </button>
            </Tooltip>
          )}
          <button
            onClick={onClose}
            aria-label="Close"
            className="p-1 rounded hover:bg-theme-hover text-theme-text-secondary"
          >
            <X className="h-4 w-4" />
          </button>
        </div>
      </div>

      {/* Content */}
      <div className="flex-1 overflow-y-auto p-3 space-y-3">
        {isNode && nodeData && (
          <>
            {/* Node info */}
            <div className="space-y-1">
              <div className="text-sm font-medium text-theme-text-primary">{nodeData.label}</div>
              {nodeData.namespace && (
                <div className="text-xs text-theme-text-secondary">
                  Namespace: <span className="text-theme-text-primary">{nodeData.namespace}</span>
                </div>
              )}
              <div className="text-xs text-theme-text-secondary">
                Type: <span className={clsx(
                  'px-1.5 py-0.5 rounded text-[10px]',
                  nodeData.kind === 'Internet'
                    ? 'bg-sky-500/20 text-sky-400'
                    : nodeData.kind === 'Addon'
                      ? 'bg-purple-500/20 text-purple-400'
                      : isExternalKind(nodeData.kind)
                        ? 'bg-yellow-500/20 text-yellow-400'
                        : 'bg-blue-500/20 text-blue-400'
                )}>{nodeData.kind === 'Addon' ? 'Cluster Addons' : nodeData.workloadKind || nodeData.kind}</span>
              </div>
              {nodeData.workload && nodeData.workload !== nodeData.label && (
                <div className="text-xs text-theme-text-secondary">
                  Workload: <span className="text-theme-text-primary">{nodeData.workload}</span>
                </div>
              )}
              {nodeData.serviceCategory && (
                <div className="text-xs text-theme-text-secondary">
                  Service: <span className="text-theme-text-primary capitalize">{nodeData.serviceCategory}</span>
                </div>
              )}
              {nodeData.totalConnections != null && nodeData.totalConnections > 0 && (
                <div className="text-xs text-theme-text-secondary">
                  {isRateBased ? 'Total request rate' : 'Total connections'}: <span className="text-theme-text-primary font-medium">
                    {formatVolume(nodeData.totalConnections, isRateBased)}{isRateBased ? '/s' : ''}
                  </span>
                </div>
              )}
            </div>

            {/* Stats grid */}
            {nodeStats && (nodeStats.data.some(e => e.sent > 0 || e.recv > 0) || nodeStats.lastSeen || nodeStats.totalRequests > 0) && (
              <div className="grid grid-cols-2 gap-2">
                {nodeStats.data.some(e => e.sent > 0 || e.recv > 0) && (
                  <div className="p-2 rounded bg-theme-elevated text-xs">
                    <div className="text-theme-text-tertiary">Data transferred</div>
                    <div className="text-theme-text-primary font-medium"><TrafficData entries={nodeStats.data} /></div>
                  </div>
                )}
                {nodeStats.flowCount > 1 && (
                  <div className="p-2 rounded bg-theme-elevated text-xs">
                    <div className="text-theme-text-tertiary">Raw flows</div>
                    <div className="text-theme-text-primary font-medium">{nodeStats.flowCount.toLocaleString()}</div>
                  </div>
                )}
                {nodeStats.totalRequests > 0 && (
                  <div className="p-2 rounded bg-theme-elevated text-xs">
                    <div className="text-theme-text-tertiary">Requests</div>
                    <div className="text-theme-text-primary font-medium">{formatRate(nodeStats.totalRequests)}/s</div>
                  </div>
                )}
                {nodeStats.totalErrors > 0 && (
                  <div className="p-2 rounded bg-red-500/10 border border-red-500/30 text-xs">
                    <div className="text-red-400">Errors (5xx)</div>
                    <div className="text-red-400 font-medium">
                      {formatRate(nodeStats.totalErrors)}/s
                      {nodeStats.totalRequests > 0 && (
                        <span className="text-red-300 ml-1">
                          ({((nodeStats.totalErrors / nodeStats.totalRequests) * 100).toFixed(1)}%)
                        </span>
                      )}
                    </div>
                  </div>
                )}
                {Object.keys(nodeStats.protocols).length > 0 && (
                  <div className="p-2 rounded bg-theme-elevated text-xs col-span-2">
                    <div className="text-theme-text-tertiary mb-1">Protocols</div>
                    <div className="flex flex-wrap gap-1.5">
                      {nodeStats.l7Protocols.size > 0 && Array.from(nodeStats.l7Protocols).map(proto => (
                        <span key={`l7-${proto}`} className={clsx('inline-flex items-center gap-1 px-1.5 py-0.5 rounded badge', SEVERITY_BADGE.info)}>
                          <span className="font-medium">{proto}</span>
                        </span>
                      ))}
                      {Object.entries(nodeStats.protocols)
                        .sort((a, b) => b[1] - a[1])
                        .map(([proto, count]) => (
                          <span key={proto} className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded bg-theme-bg text-theme-text-secondary">
                            <span className="font-medium">{proto}</span>
                            {!((isRateBased || !hasVolumeCounts) && !count) &&<span className="text-theme-text-tertiary">{formatVolume(count, isRateBased)}{isRateBased ? '/s' : ''}</span>}
                          </span>
                        ))}
                    </div>
                  </div>
                )}
              </div>
            )}

            {/* Node latency */}
            {nodeStats?.avgLatencyMs && (
              <div className="pt-1">
                <div className="text-[10px] text-theme-text-tertiary mb-1">Latency across its edges</div>
                <div className="flex flex-col gap-0.5 text-xs">
                  <span className={clsx('font-medium', latencyColor(nodeStats.avgLatencyMs))}>
                    Avg: {formatLatency(nodeStats.avgLatencyMs)}
                  </span>
                  {nodeStats.slowestP95 && (
                    <span className="text-theme-text-secondary min-w-0 truncate">
                      Slowest edge P95: <span className={clsx('font-medium', latencyColor(nodeStats.slowestP95.ms))}>{formatLatency(nodeStats.slowestP95.ms)}</span>
                      <span className="text-theme-text-tertiary"> ({nodeStats.slowestP95.edge})</span>
                    </span>
                  )}
                </div>
              </div>
            )}

            {/* Node HTTP status distribution */}
            {nodeStats?.httpStatusCounts && Object.keys(nodeStats.httpStatusCounts).length > 0 && (
              <div className="pt-1">
                <div className="text-[10px] text-theme-text-tertiary mb-1">HTTP Status</div>
                <StatusDistributionBar counts={nodeStats.httpStatusCounts} />
              </div>
            )}

            {/* Node verdict summary */}
            {nodeStats?.verdictCounts && (nodeStats.verdictCounts.dropped ?? 0) > 0 && (
              <div className="pt-1">
                <div className="flex flex-wrap gap-1">
                  {Object.entries(nodeStats.verdictCounts).map(([verdict, count]) => (
                    <span
                      key={verdict}
                      className={clsx('inline-flex items-center gap-1 px-1.5 py-0.5 rounded text-[10px] font-medium',
                        VERDICT_BADGE[verdict] ?? SEVERITY_BADGE.neutral
                      )}
                    >
                      {verdict}: {count}
                    </span>
                  ))}
                </div>
              </div>
            )}

            {/* Incoming connections */}
            {incomingFlows.length > 0 && (
              <div className="space-y-1">
                <div className="text-xs font-medium text-theme-text-secondary uppercase tracking-wide">
                  Incoming ({incomingFlows.length})
                </div>
                <div className="space-y-1.5 max-h-48 overflow-y-auto">
                  {incomingFlows
                    .sort((a, b) => b.connections - a.connections)
                    .map((flow, i) => (
                    <div key={i} className="text-xs p-2 rounded bg-theme-elevated space-y-1">
                      <div className="flex items-center gap-1.5">
                        <span className="text-theme-text-primary truncate flex-1">
                          {flow.source.name}
                        </span>
                        {/* Same rule as the canvas and the edge panel: an edge nobody
                            could orient is not drawn with an arrow. */}
                        {flow.directionUnknown ? (
                          <Tooltip content="Neither end was reported as the initiator">
                            <span className="text-theme-text-tertiary shrink-0">&mdash;</span>
                          </Tooltip>
                        ) : (
                          <ArrowRight className="h-3 w-3 text-theme-text-tertiary shrink-0" />
                        )}
                        {portLabel(flow.port, flow.portSource) && (
                          <span className="text-blue-400 font-mono">:{portLabel(flow.port, flow.portSource)}</span>
                        )}
                      </div>
                      <div className="flex items-center gap-2 text-[10px]">
                        <span className="px-1 py-0.5 rounded bg-theme-bg text-theme-text-tertiary">
                          {protocolName(flow.protocol || 'tcp')}
                        </span>
                        {flow.connections > 0 && (
                          <span className="text-theme-text-secondary">
                            {formatVolume(displayVolume(flow, isRateBased), isRateBased)} {isRateBased ? 'req/s' : 'conn'}
                          </span>
                        )}
                        {(flow.bytesSent > 0 || flow.bytesRecv > 0) && (
                          <span className="text-theme-text-tertiary">
                            <TrafficData entries={dataByProtocol(flow)} compact />
                          </span>
                        )}
                        {flow.errorCount != null && flow.errorCount > 0 && (
                          <span className="text-red-400">
                            {isRateBased ? `${formatRate(errorRateOf(flow))} err/s` : `${formatConnections(flow.errorCount)} err`}
                          </span>
                        )}
                      </div>
                    </div>
                  ))}
                </div>
              </div>
            )}

            {/* Outgoing connections */}
            {outgoingFlows.length > 0 && (
              <div className="space-y-1">
                <div className="text-xs font-medium text-theme-text-secondary uppercase tracking-wide">
                  Outgoing ({outgoingFlows.length})
                </div>
                <div className="space-y-1.5 max-h-48 overflow-y-auto">
                  {outgoingFlows
                    .sort((a, b) => b.connections - a.connections)
                    .map((flow, i) => (
                    <div key={i} className="text-xs p-2 rounded bg-theme-elevated space-y-1">
                      <div className="flex items-center gap-1.5">
                        {flow.directionUnknown ? (
                          <Tooltip content="Neither end was reported as the initiator">
                            <span className="text-theme-text-tertiary shrink-0">&mdash;</span>
                          </Tooltip>
                        ) : (
                          <ArrowRight className="h-3 w-3 text-theme-text-tertiary shrink-0" />
                        )}
                        <span className="text-theme-text-primary truncate flex-1">
                          {flow.destination.name}
                        </span>
                        {portLabel(flow.port, flow.portSource) && (
                          <span className="text-blue-400 font-mono">:{portLabel(flow.port, flow.portSource)}</span>
                        )}
                      </div>
                      <div className="flex items-center gap-2 text-[10px]">
                        <span className="px-1 py-0.5 rounded bg-theme-bg text-theme-text-tertiary">
                          {protocolName(flow.protocol || 'tcp')}
                        </span>
                        {flow.connections > 0 && (
                          <span className="text-theme-text-secondary">
                            {formatVolume(displayVolume(flow, isRateBased), isRateBased)} {isRateBased ? 'req/s' : 'conn'}
                          </span>
                        )}
                        {(flow.bytesSent > 0 || flow.bytesRecv > 0) && (
                          <span className="text-theme-text-tertiary">
                            <TrafficData entries={dataByProtocol(flow)} compact />
                          </span>
                        )}
                        {flow.errorCount != null && flow.errorCount > 0 && (
                          <span className="text-red-400">
                            {isRateBased ? `${formatRate(errorRateOf(flow))} err/s` : `${formatConnections(flow.errorCount)} err`}
                          </span>
                        )}
                      </div>
                    </div>
                  ))}
                </div>
              </div>
            )}
          </>
        )}

        {!isNode && edgeData && (
          <>
            {/* Edge/Flow info */}
            <div className="space-y-2">
              <div className="flex items-center gap-2 text-sm">
                <span className="text-theme-text-primary truncate">{edgeData.source.split('/').pop()}</span>
                {edgeData.flow?.directionUnknown ? (
                  // The graph omits the arrowhead on this edge because nothing
                  // established which end opened the conversation. An arrow here
                  // would assert exactly what the graph is declining to claim.
                  <Tooltip content="Neither end was reported as the initiator">
                    <span className="text-theme-text-tertiary shrink-0">&mdash;</span>
                  </Tooltip>
                ) : (
                  <ArrowRight className="h-4 w-4 text-theme-text-tertiary shrink-0" />
                )}
                <span className="text-theme-text-primary truncate">{edgeData.target.split('/').pop()}</span>
              </div>

              <div className="grid grid-cols-2 gap-2 text-xs">
                {portLabel(edgeData.port, edgeData.flow?.portSource) && (
                  <div className="p-2 rounded bg-theme-elevated">
                    <div className="text-theme-text-tertiary">Port</div>
                    <div className="text-theme-text-primary font-medium">{portLabel(edgeData.port, edgeData.flow?.portSource)}</div>
                  </div>
                )}
                <div className="p-2 rounded bg-theme-elevated">
                  <div className="text-theme-text-tertiary">Protocol</div>
                  <div className="text-theme-text-primary font-medium">
                    {edgeProtocolKeys.length > 1
                      ? distinctL7 ? protocolLabel(protocolName(edgeL7), edgeProtocols) : edgeProtocols
                      : protocolLabel(edgeData.flow?.l7Protocol && protocolName(edgeData.flow.l7Protocol), protocolName(edgeData.protocol))}
                  </div>
                </div>
                {(edgeData.connections > 0 || (!isRateBased && !(edgeData.flow && (edgeData.flow.bytesSent > 0 || edgeData.flow.bytesRecv > 0)))) && (
                  // Rate-based sources and bytes-only sources (like Caretta) report
                  // no count here; showing "0" beside megabytes of Data reads as no
                  // traffic rather than unmeasured count.
                  <div className="p-2 rounded bg-theme-elevated">
                    <div className="text-theme-text-tertiary">{isRateBased ? 'Request Rate' : 'Connections'}</div>
                    <div className="text-theme-text-primary font-medium">
                      {formatVolume(edgeData.flow ? displayVolume(edgeData.flow, isRateBased) : edgeData.connections, isRateBased)}{isRateBased ? '/s' : ''}
                    </div>
                  </div>
                )}
                {edgeData.flow && (edgeData.flow.bytesSent > 0 || edgeData.flow.bytesRecv > 0) && (
                  <div className={clsx('p-2 rounded bg-theme-elevated', edgeDataFigures.length > 1 && 'col-span-2')}>
                    <div className="text-theme-text-tertiary">{edgeDataFigures.length > 1 ? 'Data by protocol' : 'Data'}</div>
                    <div className="text-theme-text-primary font-medium">
                      <TrafficData entries={edgeDataFigures} directional explainOverlap />
                    </div>
                  </div>
                )}
                {/* Where the Request Rate above already is this figure, it isn't repeated. */}
                {edgeData.flow && requestRateOf(edgeData.flow) > 0 && !(isRateBased && edgeData.flow.requestRate) && (
                  <div className="p-2 rounded bg-theme-elevated">
                    <div className="text-theme-text-tertiary">Requests</div>
                    <div className="text-theme-text-primary font-medium">
                      {formatRate(requestRateOf(edgeData.flow))}/s
                    </div>
                  </div>
                )}
                {edgeData.flow && errorRateOf(edgeData.flow) > 0 && (
                  <div className="p-2 rounded bg-red-500/10 border border-red-500/30">
                    <div className="text-red-400">Errors (5xx)</div>
                    <div className="text-red-400 font-medium">
                      {formatRate(errorRateOf(edgeData.flow))}/s
                      {requestRateOf(edgeData.flow) > 0 && (
                        <span className="text-red-300 ml-1">
                          ({((errorRateOf(edgeData.flow) / requestRateOf(edgeData.flow)) * 100).toFixed(1)}%)
                        </span>
                      )}
                    </div>
                  </div>
                )}
              </div>

              {/* Latency percentiles */}
              {edgeData.flow && (edgeData.flow.latencyP50Ms || edgeData.flow.latencyP95Ms || edgeData.flow.latencyP99Ms) ? (
                <div className="pt-2 border-t border-theme-border">
                  <div className="text-[10px] text-theme-text-tertiary mb-1.5">Latency</div>
                  <div className="grid grid-cols-3 gap-1.5 text-xs">
                    {[
                      { label: 'P50', value: edgeData.flow.latencyP50Ms },
                      { label: 'P95', value: edgeData.flow.latencyP95Ms },
                      { label: 'P99', value: edgeData.flow.latencyP99Ms },
                    ].map(({ label, value }) => (
                      <div key={label} className="p-1.5 rounded bg-theme-elevated text-center">
                        <div className="text-theme-text-tertiary text-[9px]">{label}</div>
                        <div className={clsx('font-medium', latencyColor(value ?? 0))}>
                          {value ? formatLatency(value) : '—'}
                        </div>
                      </div>
                    ))}
                  </div>
                </div>
              ) : edgeData.flow?.avgLatencyMs ? (
                // The source measured an average, not a distribution: there is
                // no P95 to show, and repeating the average under that label
                // would present it as one.
                <div className="pt-2 border-t border-theme-border">
                  <div className="text-[10px] text-theme-text-tertiary mb-1.5">Latency</div>
                  <div className="grid grid-cols-3 gap-1.5 text-xs">
                    <div className="p-1.5 rounded bg-theme-elevated text-center">
                      <div className="text-theme-text-tertiary text-[9px]">Avg</div>
                      <div className={clsx('font-medium', latencyColor(edgeData.flow.avgLatencyMs))}>
                        {formatLatency(edgeData.flow.avgLatencyMs)}
                      </div>
                    </div>
                  </div>
                </div>
              ) : null}

              {/* HTTP status distribution */}
              {edgeData.flow?.httpStatusCounts && Object.keys(edgeData.flow.httpStatusCounts).length > 0 && (
                <div className="pt-2 border-t border-theme-border">
                  <div className="text-[10px] text-theme-text-tertiary mb-1.5">HTTP Status</div>
                  <StatusDistributionBar counts={edgeData.flow.httpStatusCounts} />
                </div>
              )}

              {/* Top HTTP paths */}
              {edgeData.flow?.topHTTPPaths && edgeData.flow.topHTTPPaths.length > 0 && (
                <div className="pt-2 border-t border-theme-border">
                  <div className="text-[10px] text-theme-text-tertiary mb-1.5">Top Paths</div>
                  <div className="space-y-1 max-h-40 overflow-y-auto">
                    {edgeData.flow.topHTTPPaths.map((p, i) => (
                      <div key={i} className="flex items-center gap-1.5 text-[10px]">
                        <span className={clsx('shrink-0 px-1 py-0.5 rounded badge font-medium', SEVERITY_BADGE.info)}>{p.method}</span>
                        <Tooltip content={p.path} wrapperClassName="min-w-0 flex-1">
                        <span className="text-theme-text-primary truncate flex-1">{p.path || '/'}</span>
                        </Tooltip>
                        <span className="shrink-0 text-theme-text-secondary">{p.count}</span>
                        {p.avgMs ? <span className="shrink-0 text-theme-text-tertiary">{formatLatency(p.avgMs)}</span> : null}
                        {p.errorPct ? <span className={clsx('shrink-0', p.errorPct > 10 ? SEVERITY_TEXT.error : SEVERITY_TEXT.warning)}>{p.errorPct.toFixed(0)}%err</span> : null}
                      </div>
                    ))}
                  </div>
                </div>
              )}

              {/* Top DNS queries */}
              {edgeData.flow?.topDNSQueries && edgeData.flow.topDNSQueries.length > 0 && (
                <div className="pt-2 border-t border-theme-border">
                  <div className="text-[10px] text-theme-text-tertiary mb-1.5">DNS Queries</div>
                  <div className="space-y-1 max-h-40 overflow-y-auto">
                    {edgeData.flow.topDNSQueries.map((q, i) => (
                      <div key={i} className="flex items-center gap-1.5 text-[10px]">
                        <Tooltip content={q.query} wrapperClassName="min-w-0 flex-1">
                        <span className="text-theme-text-primary truncate flex-1">{q.query}</span>
                        </Tooltip>
                        <span className="shrink-0 text-theme-text-secondary">{q.count}</span>
                        {q.nxCount ? <span className={clsx('shrink-0', SEVERITY_TEXT.warning)}>NX:{q.nxCount}</span> : null}
                        {q.avgTTL ? <span className="shrink-0 text-theme-text-tertiary">TTL:{q.avgTTL}s</span> : null}
                      </div>
                    ))}
                  </div>
                </div>
              )}

              {/* Verdict breakdown */}
              {edgeData.flow?.verdictCounts && Object.keys(edgeData.flow.verdictCounts).length > 1 && (
                <div className="pt-2 border-t border-theme-border">
                  <div className="text-[10px] text-theme-text-tertiary mb-1.5">Verdicts</div>
                  <div className="flex flex-wrap gap-1">
                    {Object.entries(edgeData.flow.verdictCounts).map(([verdict, count]) => (
                      <span
                        key={verdict}
                        className={clsx('inline-flex items-center gap-1 px-1.5 py-0.5 rounded text-[10px] font-medium',
                          verdict === 'forwarded' ? 'bg-green-500/20 text-green-300' :
                          verdict === 'dropped' ? 'bg-red-500/20 text-red-300' :
                          'bg-orange-500/20 text-orange-300'
                        )}
                      >
                        {verdict}: {count}
                      </span>
                    ))}
                  </div>
                  {edgeData.flow.dropReasons && Object.keys(edgeData.flow.dropReasons).length > 0 && (
                    <div className="mt-1 space-y-0.5">
                      {Object.entries(edgeData.flow.dropReasons).map(([reason, count]) => (
                        <div key={reason} className={clsx('text-[9px] pl-1', SEVERITY_TEXT.error)}>
                          {reason}: {count}
                        </div>
                      ))}
                    </div>
                  )}
                </div>
              )}

              {edgeData.flow && (
                <div className="space-y-1 pt-2 border-t border-theme-border">
                  <div className="text-xs text-theme-text-secondary">
                    {edgeData.flow.directionUnknown ? 'Endpoint' : 'Source'}: <span className="text-theme-text-primary">{edgeData.flow.source.name}</span>
                    {edgeData.flow.source.namespace && (
                      <span className="text-theme-text-tertiary"> ({edgeData.flow.source.namespace})</span>
                    )}
                  </div>
                  <div className="text-xs text-theme-text-secondary">
                    {edgeData.flow.directionUnknown ? 'Endpoint' : 'Destination'}: <span className="text-theme-text-primary">{edgeData.flow.destination.name}</span>
                    {edgeData.flow.destination.namespace && (
                      <span className="text-theme-text-tertiary"> ({edgeData.flow.destination.namespace})</span>
                    )}
                  </div>
                  {edgeData.flow.directionUnknown && (
                    <div className="text-xs text-theme-text-tertiary mt-1">
                      Which endpoint opened this conversation was not reported, so the
                      two are listed in a fixed order rather than as caller and callee.
                    </div>
                  )}
                  {edgeData.flow.destination.kind.toLowerCase() === 'external' && (
                    <div className="text-xs text-yellow-400 mt-1">
                      External service
                    </div>
                  )}
                </div>
              )}
            </div>
          </>
        )}
      </div>
    </div>
  )
}

// Group container node component for addon grouping
function AddonGroupNode({ data }: { data: { width: number; height: number } }) {
  return (
    <div
      className="rounded-xl border-2 border-dashed border-purple-500/50 bg-purple-950/40 cursor-move"
      style={{ width: data.width, height: data.height }}
    >
      {/* Handle for incoming edges (left side, vertically centered) */}
      <Handle
        type="target"
        position={Position.Left}
        className="!bg-purple-400 !w-3 !h-3 !border-2 !border-purple-600"
        style={{ top: '50%' }}
      />
      {/* Handle for outgoing edges (right side) */}
      <Handle
        type="source"
        position={Position.Right}
        className="!bg-purple-400 !w-3 !h-3 !border-2 !border-purple-600"
        style={{ top: '50%' }}
      />
      {/* Label at top */}
      <div className="absolute top-2 left-3 flex items-center gap-1.5 px-2 py-1 rounded-md bg-purple-500/30 border border-purple-500/40">
        <Puzzle className="w-3.5 h-3.5 text-purple-400" />
        <span className="text-xs font-medium text-purple-300">Cluster Addons</span>
      </div>
    </div>
  )
}

const nodeTypes = {
  traffic: TrafficNode,
  addonGroup: AddonGroupNode,
}

// Fits the view once nodes have been laid out. Module-scope (not defined inside
// TrafficGraph's render) so it keeps a stable identity — otherwise it remounts
// every render and its effect churns. Must render inside <ReactFlow> for the
// useReactFlow() context; the trigger state is passed in as props.
function FitViewOnChange({
  shouldFitViewRef,
  layoutedNodes,
}: {
  shouldFitViewRef: MutableRefObject<boolean>
  layoutedNodes: Node<TrafficNodeData>[]
}) {
  const { fitView } = useReactFlow()

  useEffect(() => {
    if (shouldFitViewRef.current && layoutedNodes.length > 0) {
      // Small delay to ensure nodes are rendered
      const timer = setTimeout(() => {
        fitView({ padding: 0.2, duration: 200 })
        shouldFitViewRef.current = false
      }, 50)
      return () => clearTimeout(timer)
    }
  }, [fitView, layoutedNodes, shouldFitViewRef])

  return null
}

function edgeSelection(edge: Edge, flow: AggregatedFlow | undefined): Selection {
  return {
    type: 'edge',
    id: edge.id,
    data: {
      source: edge.source,
      target: edge.target,
      port: flow?.port || 0,
      connections: flow?.connections || 0,
      protocol: flow?.protocol || 'tcp',
      flow,
    },
  }
}

// The Internet node and the addon group stand for many endpoints at once.
function isFocusable(id: string, data: TrafficNodeData | undefined): boolean {
  return id !== 'addon-group' && !!data?.kind && data.kind !== 'Internet' && data.kind !== 'Addon' && data.kind !== 'AddonInternet'
}

// A pair can carry both oriented and unoriented traffic at the same port, and the
// backend keeps those as separate aggregates because no single answer about the
// direction is right for both. Without the suffix they would share an edge id and
// one would silently replace the other. Only unoriented edges are suffixed, so
// every id a source that always orients its flows produces is unchanged.
function trafficEdgeId(sourceId: string, destId: string, flow: AggregatedFlow): string {
  // The server keeps likely-overlay traffic apart from the rest between the same nodes.
  return `${sourceId}->${destId}:${flow.port}${flow.directionUnknown ? ':unoriented' : ''}${flow.likelyOverlay ? ':overlay' : ''}`
}

export function TrafficGraph({ flows, hotPathThreshold = 0, showNamespaceGroups = false, serviceCategories, addonMode = 'show', trafficSource = '', selection: viewSelection, onSelectionChange, onFocus, focusedId, onLayoutUnavailable, windowSeconds, onDownloadBlob }: TrafficGraphProps) {
  // Beyla is rate-based too: its Connections field carries requests per second,
  // not a connection count, so it needs the same label Istio gets.
  const isRateBased = isRateBasedSource(trafficSource)
  const hasVolumeCounts = reportsVolumeCounts(trafficSource)
  const connLabel = isRateBased ? 'req/s' : 'conn'
  const [layoutedNodes, setLayoutedNodes] = useState<Node<TrafficNodeData>[]>([])
  const [layoutedEdges, setLayoutedEdges] = useState<Edge[]>([])
  const [selection, setSelection] = useState<Selection | null>(null)
  const [elkUnavailable, setElkUnavailable] = useState(false)

  // Store flow data by edge ID for click handler lookup
  const flowByEdgeId = useMemo(() => {
    const map = new Map<string, AggregatedFlow>()
    flows.forEach(flow => {
      const sourceId = flow.source.namespace
        ? `${flow.source.namespace}/${flow.source.name}`
        : flow.source.name
      const destId = flow.destination.namespace
        ? `${flow.destination.namespace}/${flow.destination.name}`
        : flow.destination.name
      const edgeId = flow.destination.kind === 'AddonGroupTarget'
        ? `${sourceId}->addon-group`
        : flow.source.kind === 'AddonGroupSource'
          ? `addon-group->${destId}`
          : trafficEdgeId(sourceId, destId, flow)
      map.set(edgeId, flow)
    })
    return map
  }, [flows])

  // Build nodes and edges from flows
  const { rawNodes, rawEdges, addonGroupEdge, addonGroupOutEdge } = useMemo(() => {
    const nodeMap = new Map<string, Node<TrafficNodeData>>()
    const edgeList: Edge[] = []
    const connectionCounts = new Map<string, number>() // Count of edges per node
    const totalConnections = new Map<string, number>() // Sum of connections per node
    const hotNodes = new Set<string>() // Nodes on hot paths

    // Track primary port for each node (most common destination port)
    const nodePorts = new Map<string, Map<number, number>>() // nodeId -> port -> connection count
    const observedPorts = new Set<string>() // `${nodeId}|${port}` seen on an edge that observed it
    const multiplePorts = new Set<string>() // nodes an edge reached on several possible Service ports

    // Count connections per node
    flows.forEach((flow) => {
      const sourceId = flow.source.namespace
        ? `${flow.source.namespace}/${flow.source.name}`
        : flow.source.name
      const destId = flow.destination.namespace
        ? `${flow.destination.namespace}/${flow.destination.name}`
        : flow.destination.name

      // A placeholder retains volume only for the endpoint outside the virtual edge.
      const volume = displayVolume(flow, isRateBased)
      if (flow.source.kind !== 'SkipEdge') {
        connectionCounts.set(sourceId, (connectionCounts.get(sourceId) || 0) + 1)
        totalConnections.set(sourceId, (totalConnections.get(sourceId) || 0) + volume)
        if (flow.connections >= hotPathThreshold && hotPathThreshold > 0) hotNodes.add(sourceId)
      }
      if (flow.destination.kind !== 'SkipEdge') {
        connectionCounts.set(destId, (connectionCounts.get(destId) || 0) + 1)
        totalConnections.set(destId, (totalConnections.get(destId) || 0) + volume)

        if (!nodePorts.has(destId)) nodePorts.set(destId, new Map())
        const portCounts = nodePorts.get(destId)!
        portCounts.set(flow.port, (portCounts.get(flow.port) || 0) + volume)
        if (!flow.portSource) observedPorts.add(`${destId}|${flow.port}`)
        if (flow.portSource === 'serviceMultiple') multiplePorts.add(destId)
        if (flow.connections >= hotPathThreshold && hotPathThreshold > 0) hotNodes.add(destId)
      }
    })

    // Get all ports for a node, sorted by connection count (descending)
    const getAllPorts = (nodeId: string): PortInfo[] => {
      const ports = nodePorts.get(nodeId)
      if (!ports || ports.size === 0) return []
      const portList: PortInfo[] = []
      ports.forEach((connections, port) => {
        const portSource: TrafficPortSource | undefined = port === 0
          ? (multiplePorts.has(nodeId) ? 'serviceMultiple' : undefined)
          : (observedPorts.has(`${nodeId}|${port}`) ? undefined : 'service')
        portList.push({ port, connections, ...(portSource && { portSource }) })
      })
      // Sort by connection count descending
      return portList.sort((a, b) => b.connections - a.connections)
    }

    // Calculate node height based on number of ports
    const getNodeHeight = (ports: PortInfo[]): number => {
      if (ports.length === 0) return NODE_BASE_HEIGHT
      const visiblePorts = Math.min(ports.length, MAX_VISIBLE_PORTS)
      const hasMore = ports.length > MAX_VISIBLE_PORTS
      return NODE_BASE_HEIGHT + (visiblePorts * NODE_PORT_HEIGHT) + (hasMore ? NODE_PORT_HEIGHT : 0)
    }

    // Track if we have an edge to the addon group (for internet → group)
    let addonGroupEdge: { connections: number; flow: AggregatedFlow } | null = null
    // Track if we have an edge from the addon group (for group → kubernetes)
    let addonGroupOutEdge: { connections: number; flow: AggregatedFlow; targetId: string } | null = null

    flows.forEach((flow) => {
      // Special case: AddonGroupTarget is a virtual node - edge goes to the group itself
      const isAddonGroupTarget = flow.destination.kind === 'AddonGroupTarget'
      // Special case: AddonGroupSource means edge comes from the group
      const isAddonGroupSource = flow.source.kind === 'AddonGroupSource'
      // Special case: SkipEdge means create the node but don't create an edge
      const skipEdgeSource = flow.source.kind === 'SkipEdge'
      const skipEdgeDest = flow.destination.kind === 'SkipEdge'

      // Compute IDs
      const sourceId = flow.source.namespace
        ? `${flow.source.namespace}/${flow.source.name}`
        : flow.source.name
      const destId = flow.destination.namespace
        ? `${flow.destination.namespace}/${flow.destination.name}`
        : flow.destination.name

      // Create source node (skip for SkipEdge and AddonGroupSource)
      if (!skipEdgeSource && !isAddonGroupSource && !nodeMap.has(sourceId)) {
        const isAddonInternet = flow.source.kind === 'AddonInternet'
        // AddonInternet stays OUTSIDE the group - it's a separate internet entry point
        const sourceIsAddon = addonMode === 'group' && isClusterAddon(flow.source.name, flow.source.namespace)
        // Source nodes don't have inbound ports displayed (they're the source)
        nodeMap.set(sourceId, {
          id: sourceId,
          type: 'traffic',
          position: { x: 0, y: 0 },
          data: {
            label: isAddonInternet ? 'Internet' : flow.source.name, // Display "Internet" for addon internet
            namespace: flow.source.namespace,
            kind: isAddonInternet ? 'AddonInternet' : flow.source.kind, // Keep AddonInternet kind for styling
            workload: flow.source.workload,
            workloadKind: flow.source.workloadKind,
            connections: connectionCounts.get(sourceId),
            totalConnections: totalConnections.get(sourceId),
            namespaceColor: showNamespaceGroups && !sourceIsAddon ? getNamespaceColor(flow.source.namespace) : undefined,
            isHotPath: hotNodes.has(sourceId),
            isAddonNode: sourceIsAddon, // AddonInternet is NOT an addon node
            serviceCategory: isExternalKind(flow.source.kind) ? serviceCategories?.get(flow.source.name) : undefined,
            nodeHeight: NODE_BASE_HEIGHT,
            connLabel,
          },
        })
      }

      // For AddonGroupTarget, store for creating edge to group later
      if (isAddonGroupTarget) {
        addonGroupEdge = { connections: flow.connections, flow }
        return // Don't create node or regular edge
      }

      // For AddonGroupSource, store for creating edge from group later
      if (isAddonGroupSource) {
        // We still need to create the destination node (kubernetes)
        if (!nodeMap.has(destId)) {
          const destPorts = getAllPorts(destId)
          nodeMap.set(destId, {
            id: destId,
            type: 'traffic',
            position: { x: 0, y: 0 },
            data: {
              label: flow.destination.name,
              namespace: flow.destination.namespace,
              kind: flow.destination.kind,
              workload: flow.destination.workload,
              workloadKind: flow.destination.workloadKind,
              connections: connectionCounts.get(destId),
              totalConnections: totalConnections.get(destId),
              namespaceColor: showNamespaceGroups ? getNamespaceColor(flow.destination.namespace) : undefined,
              isHotPath: hotNodes.has(destId),
              isAddonNode: false,
              serviceCategory: undefined,
              ports: destPorts,
              nodeHeight: getNodeHeight(destPorts),
              connLabel,
            },
          })
        }
        // Store for group edge creation
        addonGroupOutEdge = { connections: flow.connections, flow, targetId: destId }
        return
      }

      // Create destination node (skip for SkipEdge dest - handled above or by source flow)
      if (!nodeMap.has(destId) && !skipEdgeDest) {
        const destIsAddon = addonMode === 'group' && isClusterAddon(flow.destination.name, flow.destination.namespace)
        const destPorts = getAllPorts(destId)
        nodeMap.set(destId, {
          id: destId,
          type: 'traffic',
          position: { x: 0, y: 0 },
          data: {
            label: flow.destination.name,
            namespace: flow.destination.namespace,
            kind: flow.destination.kind,
            workload: flow.destination.workload,
            workloadKind: flow.destination.workloadKind,
            connections: connectionCounts.get(destId),
            totalConnections: totalConnections.get(destId),
            namespaceColor: showNamespaceGroups && !destIsAddon ? getNamespaceColor(flow.destination.namespace) : undefined,
            isHotPath: hotNodes.has(destId),
            isAddonNode: destIsAddon,
            serviceCategory: isExternalKind(flow.destination.kind) ? serviceCategories?.get(flow.destination.name) : undefined,
            ports: destPorts,
            nodeHeight: getNodeHeight(destPorts),
            connLabel,
          },
        })
      }

      // Skip creating edge for SkipEdge flows (they're just for node creation)
      if (skipEdgeSource || skipEdgeDest) {
        return
      }

      // Create edge with visual encoding (Phase 2.1, 2.2, 2.3)
      const edgeId = trafficEdgeId(sourceId, destId, flow)
      const isHotEdge = flow.connections >= hotPathThreshold && hotPathThreshold > 0
      const hasErrors = (flow.errorCount ?? 0) > 0

      // Phase 2.3: Hot path styling (orange for hot, red for errors, blue for http/grpc, cyan for dns, gray for others)
      const hasDrops = (flow.verdictCounts?.dropped ?? 0) > 0
      const strokeColor = hasErrors
        ? '#ef4444'  // red-500 for error flows
        : isHotEdge
          ? '#f97316'  // orange-500
          : flow.l7Protocol === 'HTTP' || flow.l7Protocol === 'gRPC'
            ? '#3b82f6'  // blue-500
            : flow.l7Protocol === 'DNS'
              ? '#06b6d4'  // cyan-500
              : '#6b7280'  // gray-500

      // Phase 2.1: Edge width based on connection count
      const strokeWidth = getEdgeWidth(flow.connections)

      // Phase 2.2: Edge label - connection count with unit suffix + L7 details
      const connStr = isRateBased
        ? `${formatRate(displayVolume(flow, isRateBased))}/s`
        : formatConnections(flow.connections)
      const l7Label = flow.l7Protocol ? `${flow.l7Protocol} · ` : ''
      const edgeLatency = flow.latencyP50Ms || flow.avgLatencyMs
      const latencyLabel = edgeLatency ? ` · ${formatLatency(edgeLatency)}` : ''
      // errorCount is a rate for a rate-based source, exactly like connections above.
      // Without the suffix a destination failing once a second reads as one error.
      const errorLabel = hasErrors
        ? ` · ${isRateBased ? `${formatRate(errorRateOf(flow))} err/s` : `${formatConnections(flow.errorCount ?? 0)} err`}`
        : ''
      // Sources that measure only bytes on TCP edges (Istio TCP, Beyla TCP,
      // Caretta) report connections=0; draw throughput rather than "0".
      const bytesOnly = !flow.connections && (isRateBased || !hasVolumeCounts)
      const countLabel = bytesOnly ? '' : connStr
      const throughput = bytesOnly ? throughputLabel(flow, windowSeconds) : ''
      const edgeLabel = [throughput || l7Label + countLabel, latencyLabel, errorLabel]
        .join('')
        .replace(/^ · /, '')

      edgeList.push({
        id: edgeId,
        source: sourceId,
        target: destId,
        // React Flow's default is "Edge from A to B", which states a direction this
        // edge is deliberately drawn without. Assistive technology should hear the
        // same uncertainty the missing arrowhead conveys.
        ariaLabel: flow.directionUnknown
          ? `Connection between ${sourceId} and ${destId}, direction unknown`
          : `Edge from ${sourceId} to ${destId}`,
        type: 'smoothstep',
        animated: isHotEdge, // Animate hot paths
        label: edgeLabel,
        labelBgStyle: {
          fill: hasErrors ? '#7f1d1d' : isHotEdge ? '#7c2d12' : '#1f2937', // red-900, orange-900, gray-800
          fillOpacity: 0.9,
        },
        labelStyle: {
          fontSize: 10,
          fill: hasErrors ? '#fecaca' : isHotEdge ? '#fed7aa' : '#d1d5db', // red-200, orange-200, gray-300
          fontWeight: (isHotEdge || hasErrors) ? 600 : 400,
        },
        style: {
          strokeWidth,
          stroke: strokeColor,
          ...(hasDrops && { strokeDasharray: '6 3' }),
        },
        // No arrowhead when the initiator is unknown. Beyla labels both halves of a
        // UDP conversation the same way, so an arrow would be asserting something
        // the data does not say; the edge still carries the traffic in both
        // directions.
        ...(flow.directionUnknown
          ? {}
          : {
              markerEnd: {
                type: MarkerType.ArrowClosed,
                width: 16,
                height: 16,
                color: strokeColor,
              },
            }),
      })
    })

    return {
      rawNodes: Array.from(nodeMap.values()),
      rawEdges: edgeList,
      addonGroupEdge, // Pass this for adding after group is created
      addonGroupOutEdge, // Pass this for adding group → kubernetes edge
    }
  }, [flows, hotPathThreshold, showNamespaceGroups, serviceCategories, addonMode, isRateBased, hasVolumeCounts, connLabel, windowSeconds])

  // Apply ELK layout
  const applyLayout = useCallback(async (claim: () => boolean) => {
    if (rawNodes.length === 0) {
      setLayoutedNodes([])
      setLayoutedEdges([])
      setElkUnavailable(false)
      return
    }

    const elkGraph = {
      id: 'root',
      layoutOptions: elkOptions,
      children: rawNodes.map(node => ({
        id: node.id,
        width: NODE_WIDTH,
        height: node.data.nodeHeight || NODE_BASE_HEIGHT,
      })),
      edges: rawEdges.map(edge => ({
        id: edge.id,
        sources: [edge.source],
        targets: [edge.target],
      })),
    }

    // Store the addon group edge info for later
    const groupEdgeInfo = addonGroupEdge
    const groupOutEdgeInfo = addonGroupOutEdge

    let elk: ELK
    try {
      elk = await loadElk()
    } catch (error) {
      if (!claim()) return
      // A grid of the raw nodes would drop the grouped-addon edges and read as
      // the real traffic, so the view lists the connections instead.
      console.error('ELK failed to load:', error)
      setElkUnavailable(true)
      return
    }

    try {
      const layoutResult = await elk.layout(elkGraph)
      if (!claim()) return

      // Index ELK's positioned children by id once — a .find() per node here is
      // O(nodes²) and bites on dense traffic graphs.
      const elkPositions = new Map((layoutResult.children ?? []).map(n => [n.id, n]))

      // Apply positions from ELK to nodes
      let positionedNodes = rawNodes.map(node => {
        const elkNode = elkPositions.get(node.id)
        return {
          ...node,
          position: {
            x: elkNode?.x || 0,
            y: elkNode?.y || 0,
          },
        }
      })

      // If grouping addons, create a parent group node and set parentId on children
      let finalNodes: Node[] = positionedNodes
      if (addonMode === 'group') {
        const addonNodeIds = new Set(positionedNodes.filter(n => n.data.isAddonNode).map(n => n.id))

        if (addonNodeIds.size > 0) {
          // Calculate bounding box of addon nodes
          const padding = 24
          const labelHeight = 28
          let minX = Infinity, minY = Infinity, maxX = -Infinity, maxY = -Infinity

          positionedNodes.forEach(node => {
            if (!addonNodeIds.has(node.id)) return
            const x = node.position.x
            const y = node.position.y
            const width = NODE_WIDTH
            const height = node.data.nodeHeight || NODE_BASE_HEIGHT
            minX = Math.min(minX, x)
            minY = Math.min(minY, y)
            maxX = Math.max(maxX, x + width)
            maxY = Math.max(maxY, y + height)
          })

          const groupX = minX - padding
          const groupY = minY - padding - labelHeight
          const groupWidth = maxX - minX + padding * 2
          const groupHeight = maxY - minY + padding * 2 + labelHeight

          // Create the group node
          const groupNode: Node = {
            id: 'addon-group',
            type: 'addonGroup',
            position: { x: groupX, y: groupY },
            data: {
              width: groupWidth,
              height: groupHeight,
            },
            style: { width: groupWidth, height: groupHeight },
            draggable: true,
            selectable: true,
          }

          // Update addon nodes to be children of the group (positions relative to group)
          positionedNodes = positionedNodes.map(node => {
            if (addonNodeIds.has(node.id)) {
              return {
                ...node,
                parentId: 'addon-group',
                extent: 'parent' as const,
                position: {
                  x: node.position.x - groupX,
                  y: node.position.y - groupY,
                },
              }
            }
            return node
          })

          finalNodes = [groupNode, ...positionedNodes]
        }
      }

      // Build final edges list
      const finalEdges = [...rawEdges]

      // Add edge from addon-internet to addon-group if we have one
      if (addonMode === 'group' && groupEdgeInfo) {
        const { connections, flow: groupFlow } = groupEdgeInfo
        const sourceId = 'addon-internet'
        const isHotEdge = connections >= hotPathThreshold && hotPathThreshold > 0

        finalEdges.push({
          id: `${sourceId}->addon-group`,
          source: sourceId,
          target: 'addon-group',
          type: 'smoothstep',
          animated: isHotEdge,
          label: (isRateBased || !hasVolumeCounts) && !connections ? throughputLabel(groupFlow, windowSeconds) : isRateBased ? `${formatRate(displayVolume(groupFlow, isRateBased))}/s` : formatConnections(connections),
          labelBgStyle: {
            fill: '#581c87', // purple-900
            fillOpacity: 0.9,
          },
          labelStyle: {
            fontSize: 10,
            fill: '#e9d5ff', // purple-200
            fontWeight: 500,
          },
          style: {
            strokeWidth: getEdgeWidth(connections),
            stroke: '#a855f7', // purple-500
          },
          markerEnd: {
            type: MarkerType.ArrowClosed,
            width: 16,
            height: 16,
            color: '#a855f7',
          },
        })
      }

      // Add edge from addon-group to kubernetes if we have one
      if (addonMode === 'group' && groupOutEdgeInfo) {
        const { connections, targetId, flow: groupFlow } = groupOutEdgeInfo
        const isHotEdge = connections >= hotPathThreshold && hotPathThreshold > 0

        finalEdges.push({
          id: `addon-group->${targetId}`,
          source: 'addon-group',
          target: targetId,
          type: 'smoothstep',
          animated: isHotEdge,
          label: (isRateBased || !hasVolumeCounts) && !connections ? throughputLabel(groupFlow, windowSeconds) : isRateBased ? `${formatRate(displayVolume(groupFlow, isRateBased))}/s` : formatConnections(connections),
          labelBgStyle: {
            fill: '#581c87', // purple-900
            fillOpacity: 0.9,
          },
          labelStyle: {
            fontSize: 10,
            fill: '#e9d5ff', // purple-200
            fontWeight: 500,
          },
          style: {
            strokeWidth: getEdgeWidth(connections),
            stroke: '#a855f7', // purple-500
          },
          markerEnd: {
            type: MarkerType.ArrowClosed,
            width: 16,
            height: 16,
            color: '#a855f7',
          },
        })
      }

      // eslint-disable-next-line @typescript-eslint/no-explicit-any
      setLayoutedNodes(finalNodes as any)
      setLayoutedEdges(finalEdges)
      setElkUnavailable(false)
    } catch (error) {
      if (!claim()) return
      console.error('ELK layout error:', error)
      // Fallback to simple layout
      const positionedNodes = rawNodes.map((node, index) => ({
        ...node,
        position: {
          x: 100 + (index % 3) * 250,
          y: 50 + Math.floor(index / 3) * 100,
        },
      }))
      setLayoutedNodes(positionedNodes)
      setLayoutedEdges(rawEdges)
      setElkUnavailable(false)
    }
  }, [rawNodes, rawEdges, addonMode, addonGroupEdge, addonGroupOutEdge, hotPathThreshold, isRateBased, hasVolumeCounts, windowSeconds])

  // Run layout when flows change. Runs install their results in the order
  // they started, so a fast-changing graph still lands each layout instead of
  // a newer run discarding every one in flight; a run that finishes after a
  // newer one already installed, or after unmount, is dropped.
  const layoutRunRef = useRef(0)
  const installedRunRef = useRef(0)
  const mountedRef = useRef(true)
  useEffect(() => {
    mountedRef.current = true
    return () => { mountedRef.current = false }
  }, [])
  useEffect(() => {
    const run = ++layoutRunRef.current
    applyLayout(() => {
      if (!mountedRef.current || run < installedRunRef.current) return false
      installedRunRef.current = run
      return true
    })
  }, [applyLayout])

  // Unmounting clears the report: a remounted graph starts over and says so itself.
  useEffect(() => {
    onLayoutUnavailable(elkUnavailable)
    return () => onLayoutUnavailable(false)
  }, [elkUnavailable, onLayoutUnavailable])

  // The first layout waits for the ELK chunk; later ones keep the drawn graph.
  const firstLayoutPending = rawNodes.length > 0 && layoutedNodes.length === 0 && !elkUnavailable

  const [nodes, setNodes, onNodesChange] = useNodesState(layoutedNodes)
  const [edges, setEdges, onEdgesChange] = useEdgesState(layoutedEdges)

  // Track if we need to fit view after layout
  const shouldFitViewRef = useRef(false)
  const prevFlowCountRef = useRef(flows.length)

  // Drawn per pod, a focused workload is each of its pods.
  const displayNodes = useMemo(() => {
    if (!focusedId) return nodes
    const isFocus = (n: Node<TrafficNodeData>) => n.id === focusedId ||
      (n.data.kind === 'Pod' && !!n.data.workload && `${n.data.namespace ?? ''}/${n.data.workload}` === focusedId)
    return nodes.map(n => (isFocus(n) ? { ...n, data: { ...n.data, isFocused: true } } : n))
  }, [nodes, focusedId])

  // A new focus is a different graph even when it has as many edges.
  const prevFocusRef = useRef(focusedId)
  if (prevFocusRef.current !== focusedId) {
    prevFocusRef.current = focusedId
    shouldFitViewRef.current = true
  }

  // The view owns the selection: it is set from outside the graph too (the
  // connections table selects an edge). The details are read
  // from the current layout, so a refresh updates them and a node that is no
  // longer drawn closes them.
  useEffect(() => {
    if (viewSelection === undefined) return
    if (!viewSelection) {
      setSelection(null)
      return
    }
    if (viewSelection.type === 'node' && viewSelection.nodeId) {
      const node = layoutedNodes.find(n => n.id === viewSelection.nodeId)
      setSelection(node ? { type: 'node', id: node.id, data: node.data } : null)
      return
    }
    const between = layoutedEdges.filter(e =>
      e.source === viewSelection.sourceId && e.target === viewSelection.destId &&
      !!flowByEdgeId.get(e.id)?.directionUnknown === !!viewSelection.directionUnknown &&
      !!flowByEdgeId.get(e.id)?.likelyOverlay === !!viewSelection.likelyOverlay)
    const [edge] = edgesOnPort(between, e => flowByEdgeId.get(e.id), viewSelection.port)
    setSelection(edge ? edgeSelection(edge, flowByEdgeId.get(edge.id)) : null)
  }, [viewSelection, layoutedNodes, layoutedEdges, flowByEdgeId])

  // Update nodes and edges when layout changes
  useEffect(() => {
    // Check if flow count changed (filter/namespace change)
    if (flows.length !== prevFlowCountRef.current) {
      shouldFitViewRef.current = true
      prevFlowCountRef.current = flows.length
    }
    setNodes(layoutedNodes)
    setEdges(layoutedEdges)
  }, [layoutedNodes, layoutedEdges, setNodes, setEdges, flows.length])

  // Click handlers
  const onNodeClick: NodeMouseHandler<Node<TrafficNodeData>> = useCallback((_event, node) => {
    setSelection({
      type: 'node',
      id: node.id,
      data: node.data,
    })
    onSelectionChange?.({ type: 'node', nodeId: node.id })
  }, [onSelectionChange])

  const onEdgeClick: EdgeMouseHandler<Edge> = useCallback((_event, edge) => {
    const flow = flowByEdgeId.get(edge.id)
    setSelection(edgeSelection(edge, flow))
    onSelectionChange?.({ type: 'edge', sourceId: edge.source, destId: edge.target, port: flow?.port, directionUnknown: !!flow?.directionUnknown, ...(flow?.likelyOverlay && { likelyOverlay: true }) })
  }, [flowByEdgeId, onSelectionChange])

  const onPaneClick = useCallback(() => {
    setSelection(null)
    onSelectionChange?.(null)
  }, [onSelectionChange])

  // Still mounted so later refreshes retry the engine where the browser
  // refetches a failed module.
  if (elkUnavailable) return null

  return (
    <div className="w-full h-full relative">
      <ReactFlow
        nodes={displayNodes}
        edges={edges}
        onNodesChange={onNodesChange}
        onEdgesChange={onEdgesChange}
        onNodeClick={onNodeClick}
        onEdgeClick={onEdgeClick}
        onPaneClick={onPaneClick}
        nodeTypes={nodeTypes}
        defaultEdgeOptions={{
          type: 'smoothstep',
          style: { strokeWidth: 2, stroke: '#6b7280' },
        }}
        fitView
        fitViewOptions={{ padding: 0.2 }}
        proOptions={{ hideAttribution: true }}
        minZoom={0.1}
        maxZoom={2}
        edgesReconnectable={false}
        nodesConnectable={false}
      >
        <Background />
        <Controls>
          <GraphExportButton defaultFilename="traffic" title="Export traffic" onDownloadBlob={onDownloadBlob} describeNode={describeTrafficNode} />
        </Controls>
        <FitViewOnChange shouldFitViewRef={shouldFitViewRef} layoutedNodes={layoutedNodes} />
      </ReactFlow>

      {firstLayoutPending && <PaneLoader label="Laying out traffic…" className="absolute inset-0" />}

      {/* Legend */}
      <TrafficLegend showL7={flowsHaveL7(flows)} />

      {/* Details panel */}
      {selection && (
        <DetailsPanel
          selection={selection}
          onClose={onPaneClick}
          onFocus={onFocus && selection.type === 'node' && selection.id !== focusedId && isFocusable(selection.id, selection.data as TrafficNodeData)
            ? () => {
                // The id is "ns/name"; an endpoint with no namespace is its
                // name alone, which may hold a slash of its own.
                const ns = (selection.data as TrafficNodeData).namespace || undefined
                onFocus({ namespace: ns, name: ns ? selection.id.slice(ns.length + 1) : selection.id })
              }
            : undefined}
          flows={flows}
          isRateBased={isRateBased}
          hasVolumeCounts={hasVolumeCounts}
        />
      )}
    </div>
  )
}
