import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import {
  Background,
  Controls,
  Handle,
  MarkerType,
  Position,
  ReactFlow,
  ReactFlowProvider,
  useEdgesState,
  useNodesState,
  useReactFlow,
  useStore,
  type Edge,
  type Node,
  type NodeProps,
  type Viewport,
} from '@xyflow/react'
import '@xyflow/react/dist/style.css'
import type { ELK, ElkNode } from 'elkjs/lib/elk.bundled.js'
import { clsx } from 'clsx'
import {
  Activity,
  AlertTriangle,
  ArrowLeft,
  ArrowLeftRight,
  ArrowRight,
  Blocks,
  Boxes,
  ChevronRight,
  Clock,
  Cloud,
  Cog,
  Database,
  ExternalLink,
  Eye,
  EyeOff,
  Globe,
  GripVertical,
  HelpCircle,
  Info,
  Layers,
  LayoutGrid,
  Network,
  Pause,
  Play,
  RefreshCw,
  RotateCcw,
  Server,
  Shield,
  X,
} from 'lucide-react'
import {
  Badge,
  GraphExportButton,
  type GraphExportButtonProps,
  PaneLoader,
  RadarUpgradeNote,
  SelectMenu,
  type SelectMenuOption,
  Tooltip,
  TopologyControls,
  TopologySearch,
  TruncatedText,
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
  computeLensOverlay,
  deriveArchView,
  extractEgoSubgraph,
  formatRelativeAge,
  layerLabel,
  loadArchOverrides,
  saveArchOverrides,
  selectTopDomainsForMap,
  type ArchLensNodeDecoration,
  type ArchLensOverlay,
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

let elkPromise: Promise<ELK> | null = null
function loadElk(): Promise<ELK> {
  elkPromise ??= import('elkjs/lib/elk.bundled.js')
    .then(({ default: ELKImpl }) => new ELKImpl())
    .catch((err) => {
      elkPromise = null
      throw err
    })
  return elkPromise
}

const NODE_W = 244
const ENTRY_NODE_W = 296
const NODE_H = 78
const DOMAIN_CARD_W = 248
const DOMAIN_CARD_H = 92
const DOMAIN_PAD_X = 28
const DOMAIN_PAD_TOP = 56
const DOMAIN_PAD_BOTTOM = 28
const MIN_DOMAIN_W = 350
const MAX_GRAPH_NODES = 220
const MAX_EXPAND_ALL_NODES = 450
const MAX_OVERVIEW_DOMAINS = 32
const FAST_ELK_NODE_THRESHOLD = 36
const MACRO_LOD_ZOOM = 0.56

function nodeWidth(n: ArchNode): number {
  return n.layer === 'entry' ? ENTRY_NODE_W : NODE_W
}

function roleDisplayName(layer: ArchLayer): string {
  switch (layer) {
    case 'entry':
      return 'Public Entry'
    case 'service':
      return 'App Service'
    case 'worker':
      return 'Background Worker'
    case 'data':
      return 'Data Store'
    case 'external':
      return 'External Service'
    case 'platform':
      return 'Infrastructure'
  }
}

function edgeKindDisplay(kind: ArchEdgeKind): { label: string; short: string; tip: string } {
  switch (kind) {
    case 'observed':
      return {
        label: 'Live traffic',
        short: 'Live',
        tip: 'Observed directly from live cluster network traffic (Hubble, Istio, etc.)',
      }
    case 'config':
      return {
        label: 'Routing rules',
        short: 'Route',
        tip: 'Configured via Kubernetes Ingress, Gateway HTTPRoute, or LoadBalancer rules',
      }
    case 'inferred':
      return {
        label: 'Inferred links',
        short: 'Inferred',
        tip: 'Inferred from environment variables, ConfigMaps, or transitive paths across hidden infrastructure',
      }
  }
}

function domainSourceLabel(source: string): string | null {
  switch (source) {
    case 'namespace':
      return null // Plain namespace needs no extra label pill
    case 'helm':
      return 'Helm'
    case 'gitops':
      return 'GitOps'
    case 'part-of':
      return 'App group'
    case 'traffic-community':
      return 'Auto-grouped'
    case 'namespace-prefix':
      return 'Grouped'
    case 'declaration':
      return 'Custom'
    default:
      return source
  }
}

function statusDotClass(status: string): string {
  switch (status) {
    case 'healthy':
      return 'bg-emerald-500'
    case 'degraded':
      return 'bg-amber-500'
    case 'unhealthy':
      return 'bg-red-500'
    default:
      return 'bg-slate-400'
  }
}

function NodeIcon({ layer, tech }: { layer: ArchLayer; tech?: string }) {
  const cls = 'w-4 h-4 shrink-0 text-theme-text-secondary'
  if (layer === 'entry') return <Globe className={clsx(cls, 'text-indigo-500')} />
  if (layer === 'data') return <Database className={clsx(cls, 'text-emerald-500')} />
  if (layer === 'external') {
    if (tech === 'auth') return <Shield className={clsx(cls, 'text-purple-500')} />
    return <Cloud className={clsx(cls, 'text-purple-500')} />
  }
  if (layer === 'worker') return <Cog className={clsx(cls, 'text-amber-500')} />
  if (layer === 'platform') return <Layers className={cls} />
  return <Server className={clsx(cls, 'text-skyhook-500')} />
}

interface ArchFlowNodeData extends Record<string, unknown> {
  arch: ArchNode
  dimmed: boolean
  highlighted: boolean
  selected: boolean
  lensDeco?: ArchLensNodeDecoration
}

function lensRingClass(ring?: ArchLensNodeDecoration['ring']): string {
  switch (ring) {
    case 'error':
      return 'ring-2 ring-rose-500/75 shadow-theme-md'
    case 'warning':
      return 'ring-2 ring-amber-500/70 shadow-theme-md'
    case 'info':
      return 'ring-2 ring-sky-500/60 shadow-theme-md'
    case 'success':
      return 'ring-1 ring-emerald-500/60 shadow-theme-sm'
    case 'accent':
      return 'ring-2 ring-accent/70 shadow-theme-md'
    default:
      return ''
  }
}

function LensPillBadge({ pill }: { pill: NonNullable<ArchLensNodeDecoration['pill']> }) {
  const severity =
    pill.tone === 'error'
      ? 'error'
      : pill.tone === 'warning'
        ? 'warning'
        : pill.tone === 'success'
          ? 'success'
          : pill.tone === 'info'
            ? 'info'
            : undefined
  return (
    <Tooltip content={pill.tip} position="top">
      <span className="inline-flex">
        <Badge severity={severity} tone={severity ? undefined : 'structural'} size="sm">
          {pill.label}
        </Badge>
      </span>
    </Tooltip>
  )
}

function ArchComponentNode({ data }: NodeProps<Node<ArchFlowNodeData>>) {
  const { arch, dimmed, highlighted, selected, lensDeco } = data
  const replicas =
    arch.desiredReplicas && arch.desiredReplicas > 0
      ? `${arch.readyReplicas ?? 0}/${arch.desiredReplicas}`
      : null
  const extraBadges = (arch.badges ?? [])
    .filter((b) => b !== arch.kind && b !== 'Gateway')
    .slice(0, 2)
  const lensPill = lensDeco?.pill

  const stateRing = selected
    ? 'ring-2 ring-skyhook-500/40 shadow-theme-md'
    : highlighted
      ? 'ring-1 ring-skyhook-400/60 shadow-theme-md'
      : lensDeco?.ring
        ? lensRingClass(lensDeco.ring)
        : 'shadow-theme-sm hover:shadow-theme-md'

  // 1. PUBLIC ENTRY (Ingress / HTTPRoute / Gateway / LoadBalancer) -> Indigo pill capsule, outgoing-only
  if (arch.layer === 'entry') {
    return (
      <div
        className={clsx(
          'w-[296px] min-h-[70px] rounded-[32px] border-[1.5px] px-3.5 py-2 transition-all cursor-pointer select-none flex items-center gap-2.5',
          'bg-indigo-50/90 dark:bg-indigo-950/60 border-indigo-400/75 dark:border-indigo-400/55',
          selected && 'border-indigo-500',
          stateRing,
          dimmed && 'opacity-25',
        )}
      >
        <Handle
          type="source"
          position={Position.Right}
          className="!w-2.5 !h-2.5 !bg-indigo-500 !border-2 !border-theme-surface"
        />
        <div className="w-8 h-8 rounded-full bg-indigo-500/15 dark:bg-indigo-400/20 flex items-center justify-center shrink-0">
          <Globe className="w-4 h-4 text-indigo-600 dark:text-indigo-300" />
        </div>
        <div className="min-w-0 flex-1">
          <div className="flex items-center justify-between gap-1.5">
            <span className="text-[9px] font-semibold uppercase tracking-wider text-indigo-600 dark:text-indigo-300">
              Public Entry
            </span>
            <Tooltip content={`Status: ${arch.status}`}>
              <span className={clsx('block h-2 w-2 rounded-full shrink-0', statusDotClass(arch.status))} />
            </Tooltip>
          </div>
          <TruncatedText text={arch.name} className="text-xs [.arch-macro-lod_&]:text-[13px] font-semibold text-theme-text-primary transition-[font-size]" />
          <div className="flex items-center gap-1 mt-0.5 flex-wrap [.arch-macro-lod_&]:opacity-0 transition-opacity duration-150">
            <span className="text-[10px] text-theme-text-tertiary truncate">{arch.kind}</span>
            {lensPill && <LensPillBadge pill={lensPill} />}
            {extraBadges.slice(0, 2).map((b) => (
              <Badge
                key={b}
                severity={b === 'No backend' ? 'error' : b === '0 ready' ? 'warning' : undefined}
                tone={b === 'No backend' || b === '0 ready' ? undefined : 'accent2'}
                size="sm"
              >
                {b}
              </Badge>
            ))}
          </div>
        </div>
      </div>
    )
  }

  // 2. EXTERNAL / 3RD-PARTY SERVICE -> Dashed purple cloud-boundary card, incoming-only
  if (arch.layer === 'external') {
    const ExtIcon = arch.tech === 'auth' ? Shield : Cloud
    return (
      <div
        className={clsx(
          'w-[244px] min-h-[72px] rounded-2xl border-2 border-dashed px-3 py-2 transition-all cursor-pointer select-none flex items-center gap-2.5',
          'bg-purple-50/85 dark:bg-purple-950/45 border-purple-400/80 dark:border-purple-400/60',
          selected && 'border-purple-500',
          stateRing,
          dimmed && 'opacity-25',
        )}
      >
        <Handle
          type="target"
          position={Position.Left}
          className="!w-2.5 !h-2.5 !bg-purple-500 !border-2 !border-theme-surface"
        />
        <div className="w-8 h-8 rounded-full bg-purple-500/15 dark:bg-purple-400/20 flex items-center justify-center shrink-0">
          <ExtIcon className="w-4 h-4 text-purple-600 dark:text-purple-300" />
        </div>
        <div className="min-w-0 flex-1">
          <div className="text-[9px] font-semibold uppercase tracking-wider text-purple-600 dark:text-purple-300">
            External Service
          </div>
          <TruncatedText text={arch.name} className="text-xs [.arch-macro-lod_&]:text-[13px] font-semibold text-theme-text-primary transition-[font-size]" />
          <div className="text-[10px] text-theme-text-tertiary truncate [.arch-macro-lod_&]:opacity-0 transition-opacity duration-150">
            {arch.tech && arch.tech !== 'external' ? arch.tech : 'Outside cluster'}
          </div>
        </div>
      </div>
    )
  }

  // 3. DATA STORE (Database / Cache / Queue / Search) -> Emerald cylinder silhouette
  if (arch.layer === 'data') {
    return (
      <div
        className={clsx(
          'relative w-[244px] min-h-[78px] rounded-t-[20px] rounded-b-[16px] border-[1.5px] overflow-hidden transition-all cursor-pointer select-none',
          'bg-emerald-50/85 dark:bg-emerald-950/45 border-emerald-500/65 dark:border-emerald-400/55',
          selected && 'border-emerald-500',
          stateRing,
          dimmed && 'opacity-25',
        )}
      >
        <Handle
          type="target"
          position={Position.Left}
          className="!w-2.5 !h-2.5 !bg-emerald-500 !border-2 !border-theme-surface"
        />
        <Handle
          type="source"
          position={Position.Right}
          className="!w-2.5 !h-2.5 !bg-emerald-500 !border-2 !border-theme-surface"
        />
        {/* Cylinder top dome strip */}
        <div className="h-3.5 w-full bg-emerald-500/15 dark:bg-emerald-400/20 border-b border-emerald-500/35 dark:border-emerald-400/30 rounded-b-[50%]" />
        <div className="px-3 pt-1.5 pb-2">
          <div className="flex items-start justify-between gap-2">
            <div className="flex items-center gap-2 min-w-0 flex-1">
              <Database className="w-4 h-4 text-emerald-600 dark:text-emerald-300 shrink-0" />
              <div className="min-w-0 flex-1">
                <TruncatedText text={arch.name} className="text-xs [.arch-macro-lod_&]:text-[13px] font-semibold text-theme-text-primary transition-[font-size]" />
                <div className="text-[10px] font-medium uppercase tracking-wide text-emerald-700 dark:text-emerald-300 truncate [.arch-macro-lod_&]:opacity-0 transition-opacity duration-150">
                  {arch.tech || 'Data Store'}
                </div>
              </div>
            </div>
            <Tooltip content={`Status: ${arch.status}`}>
              <span className={clsx('mt-1 block h-2 w-2 rounded-full shrink-0', statusDotClass(arch.status))} />
            </Tooltip>
          </div>
          {(replicas || extraBadges.length > 0 || lensPill) && (
            <div className="mt-1.5 flex items-center gap-1 flex-wrap [.arch-macro-lod_&]:opacity-0 transition-opacity duration-150">
              {lensPill && <LensPillBadge pill={lensPill} />}
              {replicas && (
                <Badge tone="structural" size="sm">
                  {replicas}
                </Badge>
              )}
              {extraBadges.map((b) => (
                <Badge key={b} tone="accent3" size="sm">
                  {b}
                </Badge>
              ))}
            </div>
          )}
        </div>
      </div>
    )
  }

  // 4. WORKER / BATCH JOB -> Warm amber dashed-border utility card
  if (arch.layer === 'worker') {
    const kicker = arch.kind === 'CronJob' ? 'Scheduled Job' : arch.kind === 'Job' ? 'Batch Job' : 'Worker'
    return (
      <div
        className={clsx(
          'w-[244px] min-h-[74px] rounded-lg border-[1.5px] border-dashed border-l-[4px] border-l-solid px-3 py-2 transition-all cursor-pointer select-none',
          'bg-amber-50/80 dark:bg-amber-950/35 border-amber-500/60 dark:border-amber-400/50 border-l-amber-500',
          selected && 'border-amber-500',
          stateRing,
          dimmed && 'opacity-25',
        )}
      >
        <Handle
          type="target"
          position={Position.Left}
          className="!w-2 !h-2 !bg-amber-500 !border-theme-surface"
        />
        <Handle
          type="source"
          position={Position.Right}
          className="!w-2 !h-2 !bg-amber-500 !border-theme-surface"
        />
        <div className="flex items-start justify-between gap-2">
          <div className="flex items-center gap-2 min-w-0 flex-1">
            <div className="w-7 h-7 rounded-md bg-amber-500/15 dark:bg-amber-400/20 flex items-center justify-center shrink-0">
              <Cog className="w-4 h-4 text-amber-600 dark:text-amber-300" />
            </div>
            <div className="min-w-0 flex-1">
              <div className="text-[9px] font-semibold uppercase tracking-wider text-amber-700 dark:text-amber-300">
                {kicker}
              </div>
              <TruncatedText text={arch.name} className="text-xs [.arch-macro-lod_&]:text-[13px] font-semibold text-theme-text-primary transition-[font-size]" />
            </div>
          </div>
          <Tooltip content={`Status: ${arch.status}`}>
            <span className={clsx('mt-1 block h-2 w-2 rounded-full shrink-0', statusDotClass(arch.status))} />
          </Tooltip>
        </div>
        {(replicas || extraBadges.length > 0 || lensPill) && (
          <div className="mt-1.5 flex items-center gap-1 flex-wrap [.arch-macro-lod_&]:opacity-0 transition-opacity duration-150">
            {lensPill && <LensPillBadge pill={lensPill} />}
            {replicas && (
              <Badge tone="structural" size="sm">
                {replicas}
              </Badge>
            )}
            {extraBadges.map((b) => (
              <Badge key={b} tone="note" size="sm">
                {b}
              </Badge>
            ))}
          </div>
        )}
      </div>
    )
  }

  // 5. PLATFORM (when explicitly shown on canvas) -> Muted flat dashed slate card
  if (arch.layer === 'platform') {
    return (
      <div
        className={clsx(
          'w-[244px] min-h-[70px] rounded-lg border border-dashed border-theme-border-light bg-theme-well px-3 py-2 transition-all cursor-pointer select-none opacity-85',
          stateRing,
          dimmed && 'opacity-25',
        )}
      >
        <Handle type="target" position={Position.Left} className="!w-2 !h-2 !bg-theme-border !border-theme-surface" />
        <Handle type="source" position={Position.Right} className="!w-2 !h-2 !bg-theme-border !border-theme-surface" />
        <div className="flex items-start justify-between gap-2">
          <div className="flex items-center gap-2 min-w-0 flex-1">
            <Layers className="w-4 h-4 text-theme-text-tertiary shrink-0" />
            <div className="min-w-0 flex-1">
              <div className="text-[9px] font-semibold uppercase tracking-wider text-theme-text-tertiary">
                Infrastructure
              </div>
              <TruncatedText text={arch.name} className="text-xs font-medium text-theme-text-secondary" />
            </div>
          </div>
          <span className={clsx('mt-1 h-2 w-2 rounded-full shrink-0', statusDotClass(arch.status))} />
        </div>
      </div>
    )
  }

  // 6. APP SERVICE (default solid visual anchor) -> Crisp elevated surface with strong brand left stripe
  return (
    <div
      className={clsx(
        'w-[244px] min-h-[74px] rounded-xl border border-l-[4px] border-l-skyhook-500 bg-theme-surface px-3 py-2 transition-all cursor-pointer select-none',
        selected
          ? 'border-skyhook-500'
          : highlighted
            ? 'border-skyhook-400/80'
            : 'border-theme-border-light hover:border-skyhook-400/60',
        stateRing,
        dimmed && 'opacity-25',
      )}
    >
      <Handle
        type="target"
        position={Position.Left}
        className="!w-2 !h-2 !bg-skyhook-500 !border-theme-surface"
      />
      <Handle
        type="source"
        position={Position.Right}
        className="!w-2 !h-2 !bg-skyhook-500 !border-theme-surface"
      />
      <div className="flex items-start justify-between gap-2">
        <div className="flex items-center gap-2 min-w-0 flex-1">
          <div className="w-7 h-7 rounded-lg bg-skyhook-500/12 dark:bg-skyhook-400/15 flex items-center justify-center shrink-0">
            <Server className="w-4 h-4 text-skyhook-600 dark:text-skyhook-400" />
          </div>
          <div className="min-w-0 flex-1">
            <TruncatedText text={arch.name} className="text-xs [.arch-macro-lod_&]:text-[13px] font-semibold text-theme-text-primary transition-[font-size]" />
            <div className="text-[11px] text-theme-text-tertiary truncate [.arch-macro-lod_&]:opacity-0 transition-opacity duration-150">
              {arch.tech
                ? `${arch.tech}${arch.namespace ? ` · ${arch.namespace}` : ''}`
                : arch.namespace || 'App Service'}
            </div>
          </div>
        </div>
        <Tooltip content={`Status: ${arch.status}`}>
          <span className={clsx('mt-1 block h-2 w-2 rounded-full shrink-0', statusDotClass(arch.status))} />
        </Tooltip>
      </div>

      {(replicas || extraBadges.length > 0 || lensPill) && (
        <div className="mt-1.5 flex items-center gap-1 flex-wrap [.arch-macro-lod_&]:opacity-0 transition-opacity duration-150">
          {lensPill && <LensPillBadge pill={lensPill} />}
          {replicas && (
            <Badge tone="structural" size="sm">
              {replicas}
            </Badge>
          )}
          {extraBadges.map((b) => (
            <Badge key={b} tone="note" size="sm">
              {b}
            </Badge>
          ))}
        </div>
      )}
    </div>
  )
}

interface DomainContainerData extends Record<string, unknown> {
  domain: ArchDomain
  width: number
  height: number
  onFocusDomain: (id: string) => void
}

function DomainContainerNode({ data }: NodeProps<Node<DomainContainerData>>) {
  const { domain, width, height, onFocusDomain } = data
  const sourceBadge = domainSourceLabel(domain.source)
  return (
    <div
      style={{ width, height }}
      className="rounded-2xl border-[1.5px] border-slate-300/95 dark:border-slate-600/80 bg-theme-surface/65 dark:bg-theme-surface/40 shadow-theme-sm pointer-events-auto"
    >
      <div className="domain-drag-handle flex items-center justify-between gap-2 px-3 py-2 rounded-t-[15px] bg-theme-elevated/95 dark:bg-theme-elevated/90 border-b border-slate-300/85 dark:border-slate-600/75 cursor-grab active:cursor-grabbing">
        <div className="flex items-center gap-1.5 min-w-0">
          <Tooltip content="Drag header to move this group">
            <GripVertical className="w-3.5 h-3.5 text-theme-text-tertiary shrink-0" />
          </Tooltip>
          <span className={clsx('h-2 w-2 rounded-full shrink-0', statusDotClass(domain.status))} />
          <TruncatedText text={domain.name} className="text-xs font-semibold text-theme-text-primary" />
          {sourceBadge && width >= 360 && (
            <Badge tone="structural" size="sm">
              {sourceBadge}
            </Badge>
          )}
          <span className="text-[11px] text-theme-text-tertiary whitespace-nowrap shrink-0">
            · {domain.nodeIds.length}
          </span>
        </div>
        <Tooltip content={`Zoom into ${domain.name} alone`}>
          <button
            type="button"
            onClick={(e) => {
              e.stopPropagation()
              onFocusDomain(domain.id)
            }}
            className="px-2 py-0.5 rounded-md text-[11px] font-medium text-accent-text hover:bg-theme-hover flex items-center gap-0.5 shrink-0 transition-colors"
          >
            Zoom in
            <ChevronRight className="w-3 h-3" />
          </button>
        </Tooltip>
      </div>
    </div>
  )
}

interface SystemDomainNodeData extends Record<string, unknown> {
  domain: ArchDomain
  techs: string[]
  onFocusDomain: (id: string) => void
  zoomTarget?: boolean
}

function SystemDomainNode({ data }: NodeProps<Node<SystemDomainNodeData>>) {
  const { domain, techs, onFocusDomain, zoomTarget } = data
  return (
    <div
      onClick={() => onFocusDomain(domain.id)}
      className={clsx(
        'w-[248px] min-h-[92px] rounded-xl border border-l-[3px] border-l-skyhook-500 bg-theme-surface hover:border-skyhook-500/70 hover:shadow-theme-md px-3.5 py-2.5 shadow-theme-sm transition-all cursor-pointer select-none',
        zoomTarget ? 'border-skyhook-500 ring-2 ring-skyhook-500/35 shadow-theme-md' : 'border-theme-border',
      )}
    >
      <Handle type="target" position={Position.Left} className="!w-2 !h-2 !bg-theme-border !border-theme-surface" />
      <Handle type="source" position={Position.Right} className="!w-2 !h-2 !bg-theme-border !border-theme-surface" />
      <div className="flex items-start justify-between gap-2">
        <div className="flex items-center gap-2 min-w-0 flex-1">
          <span className={clsx('h-2 w-2 rounded-full shrink-0', statusDotClass(domain.status))} />
          <TruncatedText text={domain.name} className="text-xs font-semibold text-theme-text-primary" />
        </div>
        <ChevronRight className="w-3.5 h-3.5 text-theme-text-tertiary shrink-0" />
      </div>
      <div className="mt-1">
        <TruncatedText
          text={`${domain.nodeIds.length} ${domain.nodeIds.length === 1 ? 'component' : 'components'}${domainSourceLabel(domain.source) ? ` · ${domainSourceLabel(domain.source)}` : ''}`}
          tooltip={domain.reason}
          className="text-[11px] text-theme-text-tertiary"
        />
      </div>
      <div className="mt-2 flex items-center gap-1 flex-wrap">
        {domain.counts.service > 0 && <Badge tone="accent1" size="sm">{domain.counts.service} svc</Badge>}
        {domain.counts.worker > 0 && <Badge tone="note" size="sm">{domain.counts.worker} wrk</Badge>}
        {domain.counts.data > 0 && <Badge tone="accent3" size="sm">{domain.counts.data} data</Badge>}
        {techs.slice(0, 2).map((t) => (
          <Badge key={t} tone="structural" size="sm">{t}</Badge>
        ))}
      </div>
    </div>
  )
}

const NODE_TYPES = {
  archComponent: ArchComponentNode,
  domainBox: DomainContainerNode,
  systemDomain: SystemDomainNode,
}

function formatEdgeLabel(e: ArchEdge): string | undefined {
  const parts: string[] = []
  if (e.protocol) parts.push(e.protocol)
  if (e.kind === 'observed' && e.observed) {
    if (e.observed.requestRate && e.observed.requestRate > 0) {
      parts.push(`${e.observed.requestRate.toFixed(1)}/s`)
    } else if (e.observed.connections && e.observed.connections > 0) {
      parts.push(`${e.observed.connections} conn`)
    }
  }
  if (e.contracted && e.via && e.via.length > 0) {
    parts.push(`via ${e.via[0]}`)
  }
  return parts.length > 0 ? parts.join(' · ') : undefined
}

async function layoutSingleGraph(
  nodes: ArchNode[],
  edges: ArchEdge[],
): Promise<Map<string, { x: number; y: number }>> {
  const elk = await loadElk()
  const nodeIds = new Set(nodes.map((n) => n.id))
  const validEdges = edges.filter((e) => nodeIds.has(e.source) && nodeIds.has(e.target))

  // Pin only Entry (left), Data (right), and External (far right), letting ELK
  // place intermediate Services and Workers naturally by call depth!
  const elkNodes: ElkNode[] = nodes.map((n) => {
    const layoutOptions: Record<string, string> = {}
    if (n.layer === 'entry' || n.badges?.includes('edge-entry')) {
      layoutOptions['elk.layered.layering.layerConstraint'] = 'FIRST'
    } else if (n.layer === 'external') {
      layoutOptions['elk.layered.layering.layerConstraint'] = 'LAST'
    } else if (n.layer === 'data') {
      // If any external node exists, put data slightly before LAST via partition
      layoutOptions['elk.partitioning.partition'] = '3'
    } else if (n.layer === 'service' || n.layer === 'worker') {
      layoutOptions['elk.partitioning.partition'] = '1'
    }
    return {
      id: n.id,
      width: nodeWidth(n),
      height: NODE_H,
      layoutOptions,
    }
  })

  // Adaptive ELK placement: NETWORK_SIMPLEX looks sharpest on <=36 nodes (<50ms),
  // while BRANDES_KOEPF + thoroughness=1 avoids super-cubic blowup on larger domains
  // (~50x faster: 160 nodes in ~100ms instead of ~5s).
  const useFastPlacement = nodes.length > FAST_ELK_NODE_THRESHOLD
  const elkGraph: ElkNode = {
    id: 'root',
    layoutOptions: {
      'elk.algorithm': 'layered',
      'elk.direction': 'RIGHT',
      'elk.edgeRouting': 'ORTHOGONAL',
      'elk.spacing.nodeNode': '36',
      'elk.layered.spacing.nodeNodeBetweenLayers': '128',
      'elk.layered.spacing.edgeNodeBetweenLayers': '36',
      'elk.layered.nodePlacement.strategy': useFastPlacement ? 'BRANDES_KOEPF' : 'NETWORK_SIMPLEX',
      'elk.layered.crossingMinimization.strategy': 'LAYER_SWEEP',
      ...(useFastPlacement ? { 'elk.layered.thoroughness': '1' } : {}),
      'elk.partitioning.activate': 'true',
      'elk.separateConnectedComponents': 'true',
      'elk.spacing.componentComponent': '44',
    },
    children: elkNodes,
    edges: validEdges.map((e) => ({
      id: e.id,
      sources: [e.source],
      targets: [e.target],
    })),
  }

  const laid = await elk.layout(elkGraph)
  const positions = new Map<string, { x: number; y: number }>()
  for (const child of laid.children ?? []) {
    positions.set(child.id, { x: child.x ?? 0, y: child.y ?? 0 })
  }
  return positions
}

async function computeGroupedLayout(
  visibleNodes: ArchNode[],
  visibleEdges: ArchEdge[],
  domains: ArchDomain[],
  focusedDomainId: string | null,
  onFocusDomain: (id: string) => void,
): Promise<{
  rfNodes: Node[]
  rfEdges: Edge[]
}> {
  const byId = new Map(visibleNodes.map((n) => [n.id, n]))
  // Only use domain container boxes when multiple domains exist AND they aren't mostly
  // 1-node scraps (e.g. a cross-domain Ego neighborhood touching 20 namespaces).
  const activeDomainCount = domains.filter((d) => d.nodeIds.some((id) => byId.has(id))).length
  const useDomainBoxes =
    !focusedDomainId &&
    activeDomainCount > 1 &&
    visibleNodes.length / activeDomainCount >= 1.8

  const rfNodes: Node[] = []

  if (!useDomainBoxes) {
    const pos = await layoutSingleGraph(visibleNodes, visibleEdges)
    for (const n of visibleNodes) {
      const p = pos.get(n.id) ?? { x: 0, y: 0 }
      rfNodes.push({
        id: n.id,
        type: 'archComponent',
        position: p,
        data: { arch: n, dimmed: false, highlighted: false, selected: false },
      })
    }
  } else {
    // Two-phase layout: lay out each domain internally, then pack domain containers
    // in a tidy 2-column grid with external/unassigned nodes on the right rail.
    const assignedIds = new Set<string>()
    const domainBoxes: Array<{
      domain: ArchDomain
      nodes: ArchNode[]
      relPos: Map<string, { x: number; y: number }>
      width: number
      height: number
    }> = []

    for (const d of domains) {
      const dNodes = d.nodeIds.map((id) => byId.get(id)).filter((n): n is ArchNode => !!n)
      if (dNodes.length === 0) continue
      const dSet = new Set(dNodes.map((n) => n.id))
      for (const id of dSet) assignedIds.add(id)
      const dEdges = visibleEdges.filter((e) => dSet.has(e.source) && dSet.has(e.target))

      const relPos = await layoutSingleGraph(dNodes, dEdges)
      let minX = Infinity
      let minY = Infinity
      let maxX = -Infinity
      let maxY = -Infinity
      for (const n of dNodes) {
        const p = relPos.get(n.id) ?? { x: 0, y: 0 }
        minX = Math.min(minX, p.x)
        minY = Math.min(minY, p.y)
        maxX = Math.max(maxX, p.x + nodeWidth(n))
        maxY = Math.max(maxY, p.y + NODE_H)
      }
      if (!Number.isFinite(minX)) {
        minX = 0
        minY = 0
        maxX = NODE_W
        maxY = NODE_H
      }
      // Normalize relative coords inside box padding
      const norm = new Map<string, { x: number; y: number }>()
      for (const n of dNodes) {
        const p = relPos.get(n.id) ?? { x: 0, y: 0 }
        norm.set(n.id, {
          x: p.x - minX + DOMAIN_PAD_X,
          y: p.y - minY + DOMAIN_PAD_TOP,
        })
      }
      domainBoxes.push({
        domain: d,
        nodes: dNodes,
        relPos: norm,
        width: Math.max(MIN_DOMAIN_W, maxX - minX + DOMAIN_PAD_X * 2),
        height: maxY - minY + DOMAIN_PAD_TOP + DOMAIN_PAD_BOTTOM,
      })
    }

    // General Left-to-Right macro layout across domain containers & External nodes:
    // Because every card flows Left -> Right (incoming handle left, outgoing handle right),
    // any domain or external service called by another domain (e.g. staging -> redis,
    // prod -> clickhouse -> AWS S3) is placed in a column to the RIGHT of its callers
    // and vertically aligned to the average Y of those callers.
    const extras = visibleNodes.filter((n) => !assignedIds.has(n.id))
    const extraIdSet = new Set(extras.map((n) => n.id))
    const nodeToDomainId = new Map<string, string>()
    for (const box of domainBoxes) {
      for (const n of box.nodes) nodeToDomainId.set(n.id, box.domain.id)
    }

    // Count directed macro edges between domains (and domain -> extras).
    const domPairWeight = new Map<string, number>()
    const domOutboundCount = new Map<string, number>()
    const domInboundCount = new Map<string, number>()
    const extraCallerDoms = new Map<string, Set<string>>()

    for (const e of visibleEdges) {
      const sDom = nodeToDomainId.get(e.source)
      const tDom = nodeToDomainId.get(e.target)
      if (sDom && tDom && sDom !== tDom) {
        const k = `${sDom}=>${tDom}`
        domPairWeight.set(k, (domPairWeight.get(k) ?? 0) + 1)
      } else if (sDom && extraIdSet.has(e.target)) {
        domOutboundCount.set(sDom, (domOutboundCount.get(sDom) ?? 0) + 1)
        const set = extraCallerDoms.get(e.target) ?? new Set<string>()
        set.add(sDom)
        extraCallerDoms.set(e.target, set)
      }
    }

    // Build acyclic macro calls between domains (breaking 2-cycles by heavier direction).
    const domCallsDom = new Map<string, string[]>()
    for (const [key, w] of domPairWeight.entries()) {
      const [sDom, tDom] = key.split('=>')
      const rev = domPairWeight.get(`${tDom}=>${sDom}`) ?? 0
      if (w > rev || (w === rev && sDom < tDom)) {
        const list = domCallsDom.get(sDom) ?? []
        list.push(tDom)
        domCallsDom.set(sDom, list)
        domOutboundCount.set(sDom, (domOutboundCount.get(sDom) ?? 0) + w)
        domInboundCount.set(tDom, (domInboundCount.get(tDom) ?? 0) + w)
      }
    }

    // Compute longest-path topological rank for domains (0 = upstream/app, >=1 = downstream dependency).
    const domRank = new Map<string, number>()
    for (const b of domainBoxes) domRank.set(b.domain.id, 0)
    for (let iter = 0; iter < domainBoxes.length; iter++) {
      let changed = false
      for (const [sDom, targets] of domCallsDom.entries()) {
        const sr = domRank.get(sDom) ?? 0
        for (const tDom of targets) {
          const nextR = Math.min(3, sr + 1)
          if (nextR > (domRank.get(tDom) ?? 0)) {
            domRank.set(tDom, nextR)
            changed = true
          }
        }
      }
      if (!changed) break
    }

    const hasMacroCrossEdges =
      domCallsDom.size > 0 || extraCallerDoms.size > 0

    type MacroItem =
      | { kind: 'domain'; box: (typeof domainBoxes)[number]; width: number; height: number; id: string }
      | { kind: 'extra'; node: ArchNode; width: number; height: number; id: string }

    const GAP_X = 96
    const GAP_Y = 52
    const itemsByCol = new Map<number, MacroItem[]>()
    const domCol = new Map<string, number>()
    const pushItem = (col: number, item: MacroItem) => {
      const list = itemsByCol.get(col) ?? []
      list.push(item)
      itemsByCol.set(col, list)
    }

    let firstDownstreamCol = 1
    let lastConnectedCol = -1
    if (!hasMacroCrossEdges) {
      // Purely disconnected domains: balance across a compact multi-column grid
      // (2 cols for small clusters, scaling up to 5 cols for 25–75+ namespaces).
      const numCols = Math.min(5, Math.max(2, Math.ceil(Math.sqrt(domainBoxes.length))))
      const colH = Array.from({ length: numCols }, () => 0)
      for (const box of domainBoxes) {
        let bestCol = 0
        for (let c = 1; c < numCols; c++) {
          if (colH[c] < colH[bestCol]) bestCol = c
        }
        domCol.set(box.domain.id, bestCol)
        pushItem(bestCol, { kind: 'domain', box, width: box.width, height: box.height, id: box.domain.id })
        colH[bestCol] += box.height + GAP_Y
      }
      firstDownstreamCol = numCols
      for (const n of extras) {
        pushItem(numCols, { kind: 'extra', node: n, width: NODE_W, height: NODE_H, id: n.id })
      }
    } else {
      const rootStandalone = domainBoxes.filter(
        (b) => (domRank.get(b.domain.id) ?? 0) === 0 && (domOutboundCount.get(b.domain.id) ?? 0) === 0,
      )
      const rootCallers = domainBoxes.filter(
        (b) => (domRank.get(b.domain.id) ?? 0) === 0 && (domOutboundCount.get(b.domain.id) ?? 0) > 0,
      )
      // For small clusters (<= 4 standalone groups), keep standalone groups in col 0
      // beside callers. For large clusters with many standalone groups (> 4), place the
      // connected architecture first and tile standalone groups into a balanced grid to
      // the right so the diagram stays compact instead of forming a 20,000px vertical strip.
      const tileStandaloneRight = rootStandalone.length > 4
      const hasLeftStandaloneCol = !tileStandaloneRight && rootStandalone.length > 0 && rootCallers.length > 0
      const callerCol = hasLeftStandaloneCol ? 1 : 0
      firstDownstreamCol = callerCol + 1

      if (!tileStandaloneRight) {
        for (const box of rootStandalone) {
          domCol.set(box.domain.id, 0)
          pushItem(0, { kind: 'domain', box, width: box.width, height: box.height, id: box.domain.id })
        }
      }
      for (const box of rootCallers) {
        domCol.set(box.domain.id, callerCol)
        pushItem(callerCol, { kind: 'domain', box, width: box.width, height: box.height, id: box.domain.id })
        lastConnectedCol = Math.max(lastConnectedCol, callerCol)
      }
      for (const box of domainBoxes) {
        const r = domRank.get(box.domain.id) ?? 0
        if (r === 0) continue
        const c = callerCol + r
        domCol.set(box.domain.id, c)
        pushItem(c, { kind: 'domain', box, width: box.width, height: box.height, id: box.domain.id })
        lastConnectedCol = Math.max(lastConnectedCol, c)
      }
      // Place each External node in the column immediately to the right of its rightmost caller domain
      // (so staging -> redis AND staging -> MongoDB Atlas share the same clean right-hand tier,
      // while prod -> clickhouse -> AWS S3 flows naturally across 3 tiers!).
      for (const n of extras) {
        const callers = extraCallerDoms.get(n.id)
        let c = firstDownstreamCol
        if (callers && callers.size > 0) {
          let maxCallerCol = 0
          for (const cd of callers) {
            maxCallerCol = Math.max(maxCallerCol, domCol.get(cd) ?? callerCol)
          }
          c = maxCallerCol + 1
        }
        pushItem(c, { kind: 'extra', node: n, width: NODE_W, height: NODE_H, id: n.id })
        lastConnectedCol = Math.max(lastConnectedCol, c)
      }

      if (tileStandaloneRight && rootStandalone.length > 0) {
        const baseCol = Math.max(firstDownstreamCol, lastConnectedCol + 1)
        const numCols = Math.min(5, Math.max(2, Math.ceil(Math.sqrt(rootStandalone.length))))
        const colH = Array.from({ length: numCols }, () => 0)
        // Put larger / internally connected standalone groups first so they sit at top-left of the grid.
        const sortedStandalone = [...rootStandalone].sort(
          (a, b) => b.nodes.length - a.nodes.length || a.domain.name.localeCompare(b.domain.name),
        )
        for (const box of sortedStandalone) {
          let bestCol = 0
          for (let c = 1; c < numCols; c++) {
            if (colH[c] < colH[bestCol]) bestCol = c
          }
          const colIdx = baseCol + bestCol
          domCol.set(box.domain.id, colIdx)
          pushItem(colIdx, { kind: 'domain', box, width: box.width, height: box.height, id: box.domain.id })
          colH[bestCol] += box.height + GAP_Y
        }
      }
    }

    // Lay out columns left-to-right, aligning downstream domains & External nodes vertically
    // with the average Y of their callers from earlier columns.
    const sortedCols = Array.from(itemsByCol.keys()).sort((a, b) => a - b)
    const absYByNodeId = new Map<string, number>()
    let curX = 0

    for (const col of sortedCols) {
      const items = itemsByCol.get(col) ?? []
      if (items.length === 0) continue
      const colWidth = Math.max(...items.map((it) => it.width))

      const shouldAlignToCallers =
        hasMacroCrossEdges && col >= firstDownstreamCol && (lastConnectedCol < 0 || col <= lastConnectedCol)
      const ordered = items.map((item, idx) => {
        if (!shouldAlignToCallers) return { item, targetY: idx * 100 }
        let sum = 0
        let cnt = 0
        if (item.kind === 'extra') {
          for (const e of visibleEdges) {
            if (e.target === item.node.id && absYByNodeId.has(e.source)) {
              sum += absYByNodeId.get(e.source)!
              cnt++
            }
          }
        } else {
          const memberSet = new Set(item.box.nodes.map((n) => n.id))
          for (const e of visibleEdges) {
            if (memberSet.has(e.target) && !memberSet.has(e.source) && absYByNodeId.has(e.source)) {
              sum += absYByNodeId.get(e.source)!
              cnt++
            }
          }
        }
        const targetY = cnt > 0 ? sum / cnt : idx * (NODE_H + 34)
        return { item, targetY }
      })
      if (shouldAlignToCallers) {
        ordered.sort((a, b) => a.targetY - b.targetY || a.item.id.localeCompare(b.item.id))
      }

      let nextMinY = 0
      for (const { item, targetY } of ordered) {
        const gap = item.kind === 'extra' ? 30 : GAP_Y
        const y = shouldAlignToCallers ? Math.max(nextMinY, Math.round(targetY)) : nextMinY
        if (item.kind === 'domain') {
          const box = item.box
          const boxNodeId = `box:${box.domain.id}`
          rfNodes.push({
            id: boxNodeId,
            type: 'domainBox',
            position: { x: curX, y },
            zIndex: -1,
            draggable: true,
            dragHandle: '.domain-drag-handle',
            selectable: false,
            data: {
              domain: box.domain,
              width: box.width,
              height: box.height,
              onFocusDomain,
            },
          })
          for (const n of box.nodes) {
            const rel = box.relPos.get(n.id) ?? { x: DOMAIN_PAD_X, y: DOMAIN_PAD_TOP }
            absYByNodeId.set(n.id, y + rel.y)
            rfNodes.push({
              id: n.id,
              type: 'archComponent',
              parentId: boxNodeId,
              extent: 'parent',
              position: rel,
              data: { arch: n, dimmed: false, highlighted: false, selected: false },
            })
          }
        } else {
          absYByNodeId.set(item.node.id, y)
          rfNodes.push({
            id: item.node.id,
            type: 'archComponent',
            position: { x: curX, y },
            data: { arch: item.node, dimmed: false, highlighted: false, selected: false },
          })
        }
        nextMinY = y + item.height + gap
      }
      curX += colWidth + GAP_X
    }
  }

  // Track which domain each node belongs to so cross-domain wires use smooth curved
  // beziers at calm idle opacity (brightening on hover) instead of sharp orthogonal
  // rulers cutting across namespace headers.
  const domOfNode = new Map<string, string>()
  if (useDomainBoxes) {
    for (const d of domains) {
      for (const id of d.nodeIds) domOfNode.set(id, d.id)
    }
  }

  const showAllEdgeLabels = visibleEdges.length <= 10
  const rfEdges: Edge[] = visibleEdges.map((e) => {
    const isObserved = e.kind === 'observed'
    const isInferred = e.kind === 'inferred'
    const isCrossDomain =
      useDomainBoxes && domOfNode.get(e.source) !== domOfNode.get(e.target)
    const health = e.observed?.health
    const stroke =
      isObserved && health === 'error'
        ? 'var(--status-error, #EF4444)'
        : isObserved && health === 'warning'
          ? 'var(--status-warning, #F59E0B)'
          : isObserved
            ? 'var(--accent)'
            : isInferred
              ? 'var(--text-tertiary)'
              : 'var(--brand-500)'
    const computedLabel = formatEdgeLabel(e)

    return {
      id: e.id,
      source: e.source,
      target: e.target,
      type: isCrossDomain ? 'default' : 'smoothstep',
      // Keep observed traffic SOLID (animated in ReactFlow forces a dashed stroke
      // which blurs the visual distinction from dashed inferred static edges).
      animated: false,
      label: showAllEdgeLabels && !isCrossDomain ? computedLabel : undefined,
      labelStyle: {
        fontSize: 10,
        fontWeight: 500,
        fill: 'var(--text-secondary)',
      },
      labelBgStyle: {
        fill: 'var(--bg-raised)',
        fillOpacity: 0.94,
      },
      labelBgPadding: [5, 3] as [number, number],
      labelBgBorderRadius: 4,
      // Unoriented conversations (e.g. Beyla flows without confirmed initiator) render
      // without an arrowhead so the diagram never asserts a fabricated caller direction.
      markerEnd: e.directionUnknown
        ? undefined
        : {
            type: MarkerType.ArrowClosed,
            width: 13,
            height: 13,
            color: stroke,
          },
      style: {
        stroke,
        strokeWidth: isObserved ? 2.2 : e.contracted ? 1.8 : 1.5,
        strokeDasharray: isInferred || e.contracted ? '5 4' : undefined,
        opacity: isCrossDomain ? (isObserved ? 0.65 : 0.42) : isObserved ? 0.95 : 0.82,
      },
      data: { archEdge: e, fullLabel: computedLabel },
    }
  })

  return { rfNodes, rfEdges }
}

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
  onDownloadBlob?: (blob: Blob, filename: string) => void
  connectionState?: FreshnessConnection
  topologyPaused: boolean
  onTogglePause: () => void
  clusterKey?: string
}

function mapExportStatus(status: string): 'healthy' | 'degraded' | 'unhealthy' | 'unknown' {
  if (status === 'healthy' || status === 'degraded' || status === 'unhealthy') return status
  return 'unknown'
}

const describeArchNode: NonNullable<GraphExportButtonProps['describeNode']> = ({ type, data }) => {
  if (type === 'domainBox') {
    const d = (data as DomainContainerData).domain
    return {
      shape: 'group',
      kind: 'Namespace',
      name: d.name,
      tone: 'namespace',
      count: d.nodeIds.length,
    }
  }
  if (type === 'systemDomain') {
    const d = (data as SystemDomainNodeData).domain
    return {
      shape: 'resource',
      kind: 'Application',
      name: d.name,
      kindLabel: domainSourceLabel(d.source) ?? 'Group',
      detail: `${d.nodeIds.length} ${d.nodeIds.length === 1 ? 'component' : 'components'}`,
      status: mapExportStatus(d.status),
      accent: '#4A7CC9',
    }
  }
  if (type === 'archComponent') {
    const arch = (data as ArchFlowNodeData).arch
    const replicas =
      arch.desiredReplicas && arch.desiredReplicas > 0
        ? `${arch.readyReplicas ?? 0}/${arch.desiredReplicas}`
        : undefined
    switch (arch.layer) {
      case 'entry':
        return {
          shape: 'resource',
          kind: arch.kind,
          name: arch.name,
          kindLabel: 'Public Entry',
          detail: arch.kind,
          status: mapExportStatus(arch.status),
          accent: '#6366F1',
          tint: { color: '#6366F1', opacity: 0.08 },
          icon: Globe,
        }
      case 'external':
        return {
          shape: 'resource',
          kind: 'External',
          name: arch.name,
          kindLabel: 'External Service',
          detail: arch.tech && arch.tech !== 'external' ? arch.tech : 'Outside cluster',
          category: arch.tech,
          accent: '#A855F7',
          tint: { color: '#A855F7', opacity: 0.08 },
          icon: arch.tech === 'auth' ? Shield : Cloud,
        }
      case 'data':
        return {
          shape: 'resource',
          kind: arch.kind,
          name: arch.name,
          kindLabel: (arch.tech || 'Data Store').toUpperCase(),
          detail: replicas ?? arch.namespace,
          status: mapExportStatus(arch.status),
          accent: '#10B981',
          tint: { color: '#10B981', opacity: 0.08 },
          icon: Database,
        }
      case 'worker':
        return {
          shape: 'resource',
          kind: arch.kind,
          name: arch.name,
          kindLabel: arch.kind === 'CronJob' ? 'Scheduled Job' : 'Worker',
          detail: replicas ?? arch.namespace,
          status: mapExportStatus(arch.status),
          accent: '#F59E0B',
          tint: { color: '#F59E0B', opacity: 0.08 },
          icon: Cog,
        }
      default:
        return {
          shape: 'resource',
          kind: arch.kind,
          name: arch.name,
          kindLabel: roleDisplayName(arch.layer),
          detail: replicas ? `${replicas}${arch.namespace ? ` · ${arch.namespace}` : ''}` : arch.namespace,
          status: mapExportStatus(arch.status),
          accent: '#4A7CC9',
          icon: Server,
        }
    }
  }
  return null
}

async function computeSystemMapLayout(
  domains: ArchDomain[],
  domainEdges: ArchDomainEdge[],
  backboneNodes: ArchNode[],
  externalNodes: ArchNode[],
  domainTechs: Map<string, string[]>,
  onFocusDomain: (id: string) => void,
): Promise<{ rfNodes: Node[]; rfEdges: Edge[] }> {
  const elk = await loadElk()
  const rfNodes: Node[] = []
  const elkNodes: ElkNode[] = []
  const presentIds = new Set<string>()

  for (const d of domains) {
    presentIds.add(d.id)
    elkNodes.push({
      id: d.id,
      width: DOMAIN_CARD_W,
      height: DOMAIN_CARD_H,
      layoutOptions: { 'elk.partitioning.partition': '1' },
    })
  }
  for (const b of backboneNodes) {
    presentIds.add(b.id)
    elkNodes.push({
      id: b.id,
      width: NODE_W,
      height: NODE_H,
      layoutOptions: { 'elk.partitioning.partition': '2' },
    })
  }
  for (const x of externalNodes) {
    presentIds.add(x.id)
    elkNodes.push({
      id: x.id,
      width: NODE_W,
      height: NODE_H,
      layoutOptions: { 'elk.layered.layering.layerConstraint': 'LAST' },
    })
  }

  const validEdges = domainEdges.filter((e) => presentIds.has(e.source) && presentIds.has(e.target))
  const laid = await elk.layout({
    id: 'sys-root',
    layoutOptions: {
      'elk.algorithm': 'layered',
      'elk.direction': 'RIGHT',
      'elk.edgeRouting': 'ORTHOGONAL',
      'elk.spacing.nodeNode': '40',
      'elk.layered.spacing.nodeNodeBetweenLayers': '140',
      'elk.layered.nodePlacement.strategy': 'BRANDES_KOEPF',
      'elk.layered.thoroughness': '3',
      'elk.partitioning.activate': 'true',
      'elk.separateConnectedComponents': 'true',
      'elk.spacing.componentComponent': '48',
    },
    children: elkNodes,
    edges: validEdges.map((e) => ({ id: e.id, sources: [e.source], targets: [e.target] })),
  })

  const pos = new Map<string, { x: number; y: number }>()
  for (const c of laid.children ?? []) {
    pos.set(c.id, { x: c.x ?? 0, y: c.y ?? 0 })
  }

  for (const d of domains) {
    rfNodes.push({
      id: d.id,
      type: 'systemDomain',
      position: pos.get(d.id) ?? { x: 0, y: 0 },
      data: { domain: d, techs: domainTechs.get(d.id) ?? [], onFocusDomain },
    })
  }
  for (const n of [...backboneNodes, ...externalNodes]) {
    rfNodes.push({
      id: n.id,
      type: 'archComponent',
      position: pos.get(n.id) ?? { x: 0, y: 0 },
      data: { arch: n, dimmed: false, highlighted: false, selected: false },
    })
  }

  const rfEdges: Edge[] = validEdges.map((e) => {
    const isObs = (e.observedCount ?? 0) > 0
    const stroke =
      e.health === 'error'
        ? 'var(--status-error, #EF4444)'
        : e.health === 'warning'
          ? 'var(--status-warning, #F59E0B)'
          : isObs
            ? 'var(--accent)'
            : 'var(--text-tertiary)'
    const labelParts = [`${e.linkCount} ${e.linkCount === 1 ? 'link' : 'links'}`]
    if (e.protocols && e.protocols.length > 0) labelParts.push(e.protocols.slice(0, 2).join('/'))
    return {
      id: e.id,
      source: e.source,
      target: e.target,
      type: 'smoothstep',
      label: validEdges.length <= 16 ? labelParts.join(' · ') : undefined,
      labelStyle: { fontSize: 10, fontWeight: 500, fill: 'var(--text-secondary)' },
      labelBgStyle: { fill: 'var(--bg-raised)', fillOpacity: 0.94 },
      labelBgPadding: [5, 3] as [number, number],
      labelBgBorderRadius: 4,
      markerEnd: e.directionUnknown
        ? undefined
        : { type: MarkerType.ArrowClosed, width: 14, height: 14, color: stroke },
      style: {
        stroke,
        strokeWidth: isObs ? 2.2 : 1.6,
        strokeDasharray: isObs ? undefined : '5 4',
        opacity: isObs ? 0.92 : 0.78,
      },
    }
  })

  return { rfNodes, rfEdges }
}

function SystemMapSurface({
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

function ArchitectureGraphSurface({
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
  onDownloadBlob,
  connectionState,
  topologyPaused,
  onTogglePause,
  clusterKey,
}: ArchitectureCanvasProps) {
  const [paneContainer, setPaneContainer] = useState<HTMLDivElement | null>(null)
  const [focusTarget, setFocusTarget] = useState<{ id: string; nonce: number } | null>(null)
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
        { replace: false },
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
  const [showPlatformOnCanvas, setShowPlatformOnCanvas] = useState(false)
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
    enabled: isClusterReady && archFeature.support !== 'unsupported',
    staleTime: 15_000,
    refetchInterval: () => (topologyPaused || wantsSignalsRef.current ? false : 30_000),
    refetchOnWindowFocus: false,
    retry: shouldRetryRadarQuery,
  })

  // Single source of truth for displayMode derived from the edited base graph
  // (signals never change node/edge/domain topology, so baseDerived == rendered displayMode).
  const baseDerived = useMemo(() => {
    if (!baseGraphRaw) return null
    return deriveArchView(baseGraphRaw, overrides, {
      focusedDomainId,
      enabledEdgeKinds,
      showPlatformNodes: showPlatformOnCanvas,
    })
  }, [baseGraphRaw, overrides, focusedDomainId, enabledEdgeKinds, showPlatformOnCanvas])

  const baseHasDomainEdges = (baseDerived?.domainEdges?.length ?? 0) > 0
  const autoDisplayMode: 'domainMap' | 'overview' | 'graph' = useMemo(() => {
    if (!baseDerived) return 'graph'
    if (focusedDomainId || namespaces.length === 1 || baseDerived.domains.length <= 1) return 'graph'
    if (baseDerived.domains.length > 12 || baseDerived.visibleNodes.length > 65) {
      return baseHasDomainEdges && baseDerived.domains.length <= 36 ? 'domainMap' : 'overview'
    }
    return 'graph'
  }, [baseDerived, focusedDomainId, namespaces.length, baseHasDomainEdges])

  // Validate saved URL archView against current graph capabilities (e.g. if Overview
  // has no cross-group links after edits or namespace narrowing, fall back cleanly).
  // Never let a remembered ?lens= hijack large-cluster Overview / Groups autoDisplayMode.
  const validatedDisplayModeOverride =
    displayModeOverride === 'domainMap' && !baseHasDomainEdges ? null : displayModeOverride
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
    }
  }, [nsKey, clusterKey, setSearchParams])

  // Reset ego & selection when switching focused domain (unless triggered by `/` search,
  // which explicitly sets target selection + ego focal for the destination domain).
  useEffect(() => {
    if (preserveSelectionOnDomainSwitchRef.current) {
      preserveSelectionOnDomainSwitchRef.current = false
      return
    }
    setEgoFocalId(null)
    setForceExpandAll(false)
    setSelectedNodeId(null)
    setSelectedEdgeId(null)
  }, [focusedDomainId])

  const derived = useMemo(() => {
    if (!graph) return null
    if (graph === baseGraphRaw && baseDerived) return baseDerived
    return deriveArchView(graph, overrides, {
      focusedDomainId,
      enabledEdgeKinds,
      showPlatformNodes: showPlatformOnCanvas,
    })
  }, [graph, baseGraphRaw, baseDerived, overrides, focusedDomainId, enabledEdgeKinds, showPlatformOnCanvas])

  const selectedNode = useMemo<ArchNode | null>(() => {
    if (!selectedNodeId) return null
    return (
      derived?.visibleNodes.find((n) => n.id === selectedNodeId) ??
      derived?.platformNodes.find((n) => n.id === selectedNodeId) ??
      graph?.nodes?.find((n) => n.id === selectedNodeId) ??
      null
    )
  }, [selectedNodeId, derived, graph])

  const selectedEdge = useMemo<ArchEdge | null>(() => {
    if (!selectedEdgeId) return null
    return (
      derived?.visibleEdges.find((e) => e.id === selectedEdgeId) ??
      graph?.edges?.find((e) => e.id === selectedEdgeId) ??
      null
    )
  }, [selectedEdgeId, derived, graph])

  const setSelectedNode = useCallback((node: ArchNode | null) => {
    setSelectedNodeId(node?.id ?? null)
  }, [])

  const setSelectedEdge = useCallback((edge: ArchEdge | null) => {
    setSelectedEdgeId(edge?.id ?? null)
  }, [])

  const effectiveDomainEdges = derived?.domainEdges ?? []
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
    const canExpandAll = totalBeforeEgo <= MAX_EXPAND_ALL_NODES
    if ((!forceExpandAll || !canExpandAll) && nodes.length > MAX_GRAPH_NODES) {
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
  }, [derived, activeBackboneNodes, collapseBackbones, forceExpandAll, egoFocalId, egoHops])

  const handleFocusDomain = useCallback(
    (id: string) => {
      setFocusedDomainId(id, { replace: false })
      setSelectedNode(null)
      setSelectedEdge(null)
    },
    [setFocusedDomainId],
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
      enabledEdgeKinds.observed,
      enabledEdgeKinds.config,
      enabledEdgeKinds.inferred,
    ],
  )

  const handleSelectSystemNode = useCallback((n: ArchNode | null) => {
    setSelectedEdge(null)
    setSelectedNode(n)
  }, [])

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

  const hasOverrides =
    Object.keys(overrides.layers).length > 0 || overrides.hiddenIds.length > 0

  const setNodeLayer = useCallback(
    (nodeId: string, layer: ArchLayer) => {
      updateOverrides((prev) => ({
        ...prev,
        layers: { ...prev.layers, [nodeId]: layer },
        hiddenIds: prev.hiddenIds.filter((id) => id !== nodeId),
      }))
      if (layer === 'platform') {
        setSelectedNode(null)
      }
    },
    [updateOverrides],
  )

  const toggleHideNode = useCallback(
    (nodeId: string, hide: boolean) => {
      updateOverrides((prev) => ({
        ...prev,
        hiddenIds: hide
          ? Array.from(new Set([...prev.hiddenIds, nodeId]))
          : prev.hiddenIds.filter((id) => id !== nodeId),
      }))
      if (hide) setSelectedNode(null)
    },
    [updateOverrides],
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

  // Compute domain-level tech hints and effective edge counts for Overview cards
  const domainMeta = useMemo(() => {
    if (!derived) return new Map<string, { techs: string[]; edgeCount: number }>()
    const nodeById = new Map(derived.visibleNodes.map((n) => [n.id, n]))
    const map = new Map<string, { techs: string[]; edgeCount: number }>()
    for (const d of derived.domains) {
      const techs = new Set<string>()
      const idSet = new Set(d.nodeIds)
      for (const id of d.nodeIds) {
        const n = nodeById.get(id)
        if (n?.tech && n.tech !== 'ingress') techs.add(n.tech)
      }
      let edgeCount = 0
      for (const e of derived.visibleEdges) {
        if (idSet.has(e.source) || idSet.has(e.target)) {
          edgeCount++
        }
      }
      map.set(d.id, { techs: Array.from(techs).slice(0, 4), edgeCount })
    }
    return map
  }, [derived])

  // Group folded platform nodes for the drawer
  const platformGroups = useMemo(() => {
    if (!derived) return []
    const groups = new Map<string, ArchNode[]>()
    for (const n of derived.platformNodes) {
      const k = n.namespace || 'cluster'
      const list = groups.get(k) ?? []
      list.push(n)
      groups.set(k, list)
    }
    return Array.from(groups.entries())
      .map(([name, nodes]) => ({ name, nodes }))
      .sort((a, b) => b.nodes.length - a.nodes.length || a.name.localeCompare(b.name))
  }, [derived])

  // Adapt Architecture nodes for TopologySearch (`/` shortcut + jump-to-node across all zoom levels)
  const archNodeById = useMemo(() => {
    const m = new Map<string, ArchNode>()
    if (!graph) return m
    for (const n of graph.nodes) m.set(n.id, n)
    return m
  }, [graph])

  // Search across ALL authorized business components (not limited to the currently
  // focused group) so `/` always finds and jumps cleanly across groups and Ego views.
  const searchVisibleNodes = useMemo<TopologyNode[]>(() => {
    if (!graph) return []
    const hiddenSet = new Set(overrides.hiddenIds)
    const rawNodes = Array.isArray(graph.nodes) ? graph.nodes : []
    return rawNodes
      .filter((n) => {
        if (hiddenSet.has(n.id)) return false
        const effLayer = overrides.layers[n.id] ?? n.layer
        return showPlatformOnCanvas || effLayer !== 'platform'
      })
      .map((n) => ({
        id: n.id,
        kind: (n.kind === 'External' ? 'Internet' : n.kind) as TopologyNode['kind'],
        name: n.name,
        status: (n.status === 'healthy' || n.status === 'degraded' || n.status === 'unhealthy'
          ? n.status
          : 'unknown') as TopologyNode['status'],
        data: { namespace: n.namespace || roleDisplayName(overrides.layers[n.id] ?? n.layer) },
      }))
  }, [graph, overrides, showPlatformOnCanvas])

  const searchAllNodes = useMemo<TopologyNode[]>(() => {
    if (!graph) return []
    return graph.nodes.map((n) => ({
      id: n.id,
      kind: (n.kind === 'External' ? 'Internet' : n.kind) as TopologyNode['kind'],
      name: n.name,
      status: (n.status === 'healthy' || n.status === 'degraded' || n.status === 'unhealthy'
        ? n.status
        : 'unknown') as TopologyNode['status'],
      data: { namespace: n.namespace || roleDisplayName(n.layer) },
    }))
  }, [graph])

  const handleSearchSelect = useCallback(
    (node: TopologyNode) => {
      const arch = archNodeById.get(node.id)
      if (!arch) return
      // If searching from Overview/Groups, or from a DIFFERENT focused group, navigate
      // cleanly into the node's group (or Full Diagram) while preserving selection + Ego focal.
      const needsDomainSwitch =
        (focusedDomainId && arch.domainId && arch.domainId !== focusedDomainId) ||
        (displayMode !== 'graph' && arch.domainId && derived && derived.visibleNodes.length > MAX_GRAPH_NODES)

      if (needsDomainSwitch && arch.domainId) {
        preserveSelectionOnDomainSwitchRef.current = true
        setEgoFocalId(arch.id)
        setForceExpandAll(false)
        setFocusedDomainId(arch.domainId)
      } else if (displayMode !== 'graph') {
        setEgoFocalId(arch.id)
        setDisplayModeOverride('graph')
      } else if (graphView.egoActive && !graphView.nodes.some((n) => n.id === arch.id)) {
        setEgoFocalId(arch.id)
      }
      setSelectedEdgeId(null)
      setSelectedNodeId(arch.id)
      setFocusTarget((prev) => ({ id: arch.id, nonce: (prev?.nonce ?? 0) + 1 }))
    },
    [archNodeById, focusedDomainId, displayMode, derived, graphView, setFocusedDomainId, setDisplayModeOverride],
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

          {hasOverrides && (
            <>
              <div className="h-4 w-px bg-theme-border shrink-0" aria-hidden="true" />
              <Tooltip content="Reset your custom role changes and hidden items for this cluster" position="bottom">
                <button
                  type="button"
                  onClick={() => {
                    updateOverrides(() => ({ layers: {}, hiddenIds: [] }))
                    setSelectedNode(null)
                  }}
                  className="flex items-center gap-1 px-2 py-1 rounded-md text-[11px] text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-hover transition-colors"
                >
                  <RotateCcw className="w-3 h-3" />
                  Reset edits
                </button>
              </Tooltip>
            </>
          )}
        </div>

        <div className="flex items-center gap-2">
          {derived && derived.visibleNodes.length > 0 && (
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
                  : 'No business workloads in current scope'}
              </p>
              <p className="text-xs text-theme-text-secondary">
                {graph?.coverage?.partialReasons?.some((r) => /No accessible namespaces/i.test(r))
                  ? 'Your current account does not have read access to any namespaces in this scope.'
                  : derived && derived.platformNodes.length > 0
                    ? `${derived.platformNodes.length} platform/add-on workloads were folded away. Inspect them below or switch to a business namespace.`
                    : 'Select another namespace or switch to Resources to inspect all Kubernetes objects.'}
              </p>
              {derived && derived.platformNodes.length > 0 && (
                <button
                  type="button"
                  onClick={() => setShowPlatformDrawer(true)}
                  className="btn-brand-muted px-3 py-1.5 text-xs mt-2"
                >
                  Inspect {derived.platformNodes.length} Platform Workloads
                </button>
              )}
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
                  return (
                    <button
                      key={d.id}
                      type="button"
                      onClick={() => setFocusedDomainId(d.id)}
                      className="group text-left rounded-xl border border-theme-border bg-theme-surface hover:border-skyhook-500/60 hover:shadow-theme-md p-4 transition-all flex flex-col justify-between gap-3"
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
              onDownloadBlob={onDownloadBlob}
              paused={topologyPaused}
              onTogglePause={onTogglePause}
            />
          </ReactFlowProvider>
        )}

        {/* Right-side Inspector Panel (docked flex sibling so it never obscures nodes or Controls) */}
        {(selectedNode || selectedEdge) && (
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
                    onClick={() => setSelectedNode(null)}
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
                                    openResourceDrawer('NetworkPolicy', selectedNode.namespace, npName, 'networking.k8s.io')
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

                  {/* Grouped / underlying K8s resources */}
                  {selectedNode.members && selectedNode.members.length > 0 && (
                    <div className="space-y-1.5">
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
                            onClick={() => openResourceDrawer(m.kind, m.namespace, m.name, m.group)}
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

                  {/* One-click customize role & hide */}
                  <div className="pt-2 border-t border-theme-border space-y-2">
                    <div>
                      <div className="text-[11px] font-medium text-theme-text-secondary">
                        Change role
                      </div>
                      <div className="text-[10px] text-theme-text-tertiary">
                        Adjust if auto-detection got this wrong (saved locally)
                      </div>
                    </div>
                    <div className="grid grid-cols-2 gap-1.5">
                      {(
                        [
                          { layer: 'service', label: 'App Service', tip: 'Show as a standard request-serving service' },
                          { layer: 'worker', label: 'Worker', tip: 'Show as an async worker or scheduled job' },
                          { layer: 'data', label: 'Data Store', tip: 'Show as a database, cache, or queue' },
                          { layer: 'platform', label: 'Hide as Infra', tip: 'Move out of the diagram into the Infrastructure drawer below' },
                        ] as { layer: ArchLayer; label: string; tip: string }[]
                      ).map(({ layer: l, label, tip }) => (
                        <Tooltip key={l} content={tip} position="top" wrapperClassName="block w-full">
                          <button
                            type="button"
                            onClick={() => setNodeLayer(selectedNode.id, l)}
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

                    {graphView.egoActive && selectedNode.id !== graphView.activeFocal?.id && (
                      <button
                        type="button"
                        onClick={() => setEgoFocalId(selectedNode.id)}
                        className="w-full flex items-center justify-center gap-1.5 px-2.5 py-1.5 rounded-lg border border-skyhook-500/50 bg-skyhook-600/10 hover:bg-skyhook-600/20 text-[11px] font-medium text-accent-text transition-colors"
                      >
                        <Network className="w-3.5 h-3.5" />
                        Focus diagram around this
                      </button>
                    )}

                    <Tooltip
                      content="Removes this card from the diagram and draws a direct arrow between anything calling it and anything it calls"
                      position="top"
                      wrapperClassName="block w-full"
                    >
                      <button
                        type="button"
                        onClick={() => toggleHideNode(selectedNode.id, true)}
                        className="w-full flex flex-col items-center justify-center gap-0.5 px-2.5 py-1.5 rounded-lg border border-theme-border bg-theme-surface hover:bg-theme-hover text-theme-text-secondary hover:text-theme-text-primary transition-colors"
                      >
                        <span className="flex items-center gap-1.5 text-[11px] font-medium">
                          <EyeOff className="w-3.5 h-3.5" />
                          Hide from diagram
                        </span>
                        <span className="text-[10px] text-theme-text-tertiary">
                          Keeps upstream → downstream arrows connected
                        </span>
                      </button>
                    </Tooltip>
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
                    onClick={() => setSelectedEdge(null)}
                    className="p-1 rounded-md text-theme-text-tertiary hover:text-theme-text-primary hover:bg-theme-hover"
                  >
                    <X className="w-3.5 h-3.5" />
                  </button>
                </div>
                <div className="p-3.5 space-y-3 text-xs overflow-y-auto">
                  <div className="flex items-center gap-1.5 flex-wrap text-theme-text-primary font-medium">
                    <span>
                      {derived?.visibleNodes.find((n) => n.id === selectedEdge.source)?.name ??
                        selectedEdge.source}
                    </span>
                    {selectedEdge.directionUnknown ? (
                      <ArrowLeftRight className="w-3.5 h-3.5 text-theme-text-tertiary" />
                    ) : (
                      <ArrowRight className="w-3.5 h-3.5 text-theme-text-tertiary" />
                    )}
                    <span>
                      {derived?.visibleNodes.find((n) => n.id === selectedEdge.target)?.name ??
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
        )}

        {/* Bottom-Left Infrastructure Drawer + Visual Legend */}
        {derived && (
          <div className="absolute bottom-3 left-3 z-20 flex flex-col items-start gap-2 max-w-[calc(100%-120px)]">
            {showLegend && (
              <div className="w-[330px] max-w-[90vw] rounded-xl border border-theme-border bg-theme-raised shadow-theme-lg p-3.5 text-xs space-y-2.5">
                <div className="flex items-center justify-between">
                  <span className="font-semibold text-theme-text-primary">Diagram Key</span>
                  <button
                    type="button"
                    onClick={() => setShowLegend(false)}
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
                    Tip: Drag any group header to rearrange boxes. Click a card to inspect or change its role.
                  </div>
                </div>
              </div>
            )}

            {showPlatformDrawer && (derived.platformNodes.length > 0 || derived.hiddenUserNodes.length > 0) && (
              <div className="w-[400px] max-w-[90vw] max-h-[55vh] rounded-xl border border-theme-border bg-theme-raised shadow-theme-lg flex flex-col overflow-hidden">
                <div className="flex items-center justify-between gap-2 px-3.5 py-2.5 border-b border-theme-border">
                  <div className="flex items-center gap-2">
                    <Layers className="w-4 h-4 text-theme-text-secondary" />
                    <span className="text-xs font-semibold text-theme-text-primary">
                      Hidden Infrastructure ({derived.platformNodes.length + derived.hiddenUserNodes.length})
                    </span>
                  </div>
                  <div className="flex items-center gap-1.5">
                    <button
                      type="button"
                      onClick={() => setShowPlatformOnCanvas((v) => !v)}
                      className="px-2 py-0.5 rounded-md text-[11px] border border-theme-border bg-theme-surface hover:bg-theme-hover text-theme-text-secondary"
                    >
                      {showPlatformOnCanvas ? 'Hide again' : 'Show all on diagram'}
                    </button>
                    <button
                      type="button"
                      onClick={() => setShowPlatformDrawer(false)}
                      className="p-1 rounded-md text-theme-text-tertiary hover:text-theme-text-primary hover:bg-theme-hover"
                    >
                      <X className="w-3.5 h-3.5" />
                    </button>
                  </div>
                </div>

                <div className="flex-1 overflow-y-auto p-3 space-y-3 text-xs">
                  {derived.hiddenUserNodes.length > 0 && (
                    <div className="space-y-1.5">
                      <div className="text-[11px] font-semibold text-theme-text-secondary">
                        Hidden by you ({derived.hiddenUserNodes.length})
                      </div>
                      {derived.hiddenUserNodes.map((n) => (
                        <div
                          key={n.id}
                          className="flex items-center justify-between gap-2 px-2.5 py-1.5 rounded-lg bg-theme-well"
                        >
                          <div className="min-w-0">
                            <div className="text-[11px] font-medium text-theme-text-primary truncate">
                              {n.name}
                            </div>
                            <div className="text-[10px] text-theme-text-tertiary truncate">
                              {n.namespace}
                            </div>
                          </div>
                          <button
                            type="button"
                            onClick={() => toggleHideNode(n.id, false)}
                            className="flex items-center gap-1 px-2 py-0.5 rounded-md text-[11px] bg-theme-surface border border-theme-border hover:bg-theme-hover text-theme-text-primary shrink-0"
                          >
                            <Eye className="w-3 h-3" />
                            Show
                          </button>
                        </div>
                      ))}
                    </div>
                  )}

                  {platformGroups.map((g) => (
                    <div key={g.name} className="space-y-1">
                      <div className="flex items-center justify-between text-[11px] font-semibold text-theme-text-secondary">
                        <span>{g.name}</span>
                        <span className="text-theme-text-tertiary font-normal">{g.nodes.length}</span>
                      </div>
                      <div className="space-y-1">
                        {g.nodes.map((n) => (
                          <div
                            key={n.id}
                            className="flex items-center justify-between gap-2 px-2.5 py-1.5 rounded-lg bg-theme-well"
                          >
                            <div className="min-w-0 flex-1">
                              <div className="text-[11px] font-medium text-theme-text-primary truncate">
                                {n.name}
                              </div>
                              <TruncatedText
                                text={n.reason}
                                className="text-[10px] text-theme-text-tertiary"
                              />
                            </div>
                            <Tooltip content="Show this component as an App Service on the diagram" position="left">
                              <button
                                type="button"
                                onClick={() => setNodeLayer(n.id, 'service')}
                                className="px-2 py-0.5 rounded-md text-[11px] bg-theme-surface border border-theme-border hover:border-skyhook-500 hover:text-accent-text text-theme-text-secondary shrink-0 transition-colors"
                              >
                                Show in diagram
                              </button>
                            </Tooltip>
                          </div>
                        ))}
                      </div>
                    </div>
                  ))}
                </div>
              </div>
            )}

            <div className="flex items-center gap-2 flex-wrap">
              {(derived.platformNodes.length > 0 || derived.hiddenUserNodes.length > 0) && (
                <Tooltip
                  content="Cluster add-ons and system controllers hidden to keep your app architecture clean"
                  position="top"
                >
                  <button
                    type="button"
                    onClick={() => {
                      setShowLegend(false)
                      setShowPlatformDrawer((v) => !v)
                    }}
                    className="flex items-center gap-2 px-3 py-1.5 rounded-xl border border-theme-border bg-theme-surface/95 backdrop-blur shadow-theme-sm hover:bg-theme-hover transition-colors text-xs"
                  >
                    <Layers className="w-3.5 h-3.5 text-theme-text-secondary shrink-0" />
                    <span className="font-medium text-theme-text-primary">
                      Infrastructure
                    </span>
                    <Badge tone="structural" size="sm">
                      {derived.platformNodes.length + derived.hiddenUserNodes.length} hidden
                    </Badge>
                    <span className="text-[11px] text-theme-text-tertiary hidden sm:inline truncate max-w-[220px]">
                      {platformGroups
                        .slice(0, 3)
                        .map((g) => g.name)
                        .join(', ')}
                      {platformGroups.length > 3 ? ` +${platformGroups.length - 3}` : ''}
                    </span>
                  </button>
                </Tooltip>
              )}

              <Tooltip content="See what each shape and line style means" position="top">
                <button
                  type="button"
                  onClick={() => {
                    setShowPlatformDrawer(false)
                    setShowLegend((v) => !v)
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
        )}
      </div>
    </div>
  )
}
