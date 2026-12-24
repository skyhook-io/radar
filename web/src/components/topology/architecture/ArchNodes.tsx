import { memo } from 'react'
import { Handle, Position, type Node, type NodeProps } from '@xyflow/react'
import { clsx } from 'clsx'
import {
  ChevronRight,
  Cloud,
  Cog,
  Database,
  Globe,
  GripVertical,
  Layers,
  Network,
  Server,
  Shield,
} from 'lucide-react'
import {
  Badge,
  type GraphExportButtonProps,
  Tooltip,
  TruncatedText,
} from '@skyhook-io/k8s-ui'
import type { ArchLensNodeDecoration } from '../architectureModel'
import type { ArchDomain, ArchLayer, ArchNode } from '../architectureTypes'
import {
  domainSourceLabel,
  mapExportStatus,
  roleDisplayName,
  statusDotClass,
} from './constants'
import type { DomainLensRollup } from './semanticZoom'
import { isExternalArchNode } from './archK8sScope'

export function NodeIcon({ layer, tech }: { layer: ArchLayer; tech?: string }) {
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

export interface ArchFlowNodeData extends Record<string, unknown> {
  arch: ArchNode
  dimmed: boolean
  highlighted: boolean
  selected: boolean
  lensDeco?: ArchLensNodeDecoration
  quietLinesActive?: boolean
  onInspectK8s?: (node: ArchNode) => void
}

function CardK8sExpandButton({
  arch,
  selected,
  onInspectK8s,
  insetRight = 'right-2',
}: {
  arch: ArchNode
  selected: boolean
  onInspectK8s?: (node: ArchNode) => void
  insetRight?: string
}) {
  if (!onInspectK8s || isExternalArchNode(arch)) return null
  return (
    <div
      className={clsx(
        'absolute bottom-1.5 z-10 transition-opacity duration-150 [.arch-macro-lod_&]:hidden',
        insetRight,
        selected
          ? 'opacity-100 pointer-events-auto'
          : 'opacity-0 pointer-events-none group-hover:opacity-100 group-hover:pointer-events-auto focus-within:opacity-100 focus-within:pointer-events-auto',
      )}
    >
      <button
        type="button"
        aria-label={`Inspect K8s objects for ${arch.name}`}
        onMouseDown={(e) => e.stopPropagation()}
        onPointerDown={(e) => e.stopPropagation()}
        onClick={(e) => {
          e.stopPropagation()
          onInspectK8s(arch)
        }}
        className="nodrag nopan inline-flex items-center gap-1 px-1.5 py-0.5 rounded-md border border-skyhook-500/45 bg-theme-surface/95 backdrop-blur-sm shadow-theme-sm text-[10px] font-medium text-accent-text hover:bg-skyhook-600 hover:text-white hover:border-skyhook-600 transition-colors"
      >
        <Network className="w-2.5 h-2.5 shrink-0" />
        <span>K8s</span>
      </button>
    </div>
  )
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

function ArchExtraBadge({
  badge,
  defaultTone,
  clusterCallerCount,
  quietLinesActive = false,
}: {
  badge: string
  defaultTone: 'accent2' | 'accent3' | 'note'
  clusterCallerCount?: number
  quietLinesActive?: boolean
}) {
  if (badge === 'shared' || badge.startsWith('shared ·')) {
    const inScopeMatch = /^shared · (\d+) /.exec(badge)
    const inScope = inScopeMatch ? Number(inScopeMatch[1]) : undefined
    const scopeNote =
      inScope !== undefined && clusterCallerCount && clusterCallerCount > inScope
        ? ` (${inScope} in this view, ${clusterCallerCount} in full scope)`
        : ''
    const linesNote = quietLinesActive
      ? 'inbound lines stay hidden until you hover or select this card or a caller (or turn on Shared lines).'
      : 'inbound lines are currently shown.'
    return (
      <Tooltip
        content={`High fan-in shared service${scopeNote} — ${linesNote}`}
        position="top"
      >
        <span className="inline-flex">
          <Badge tone="accent1" size="sm">
            {badge}
          </Badge>
        </span>
      </Tooltip>
    )
  }
  return (
    <Badge tone={defaultTone} size="sm">
      {badge}
    </Badge>
  )
}

export function ArchComponentNode({ data }: NodeProps<Node<ArchFlowNodeData>>) {
  const { arch, dimmed, highlighted, selected, lensDeco, quietLinesActive, onInspectK8s } = data
  const replicas =
    arch.desiredReplicas && arch.desiredReplicas > 0
      ? `${arch.readyReplicas ?? 0}/${arch.desiredReplicas}`
      : null
  const extraBadges = (arch.badges ?? [])
    .filter((b) => b !== arch.kind && b !== 'Gateway')
    .sort((a, b) => {
      const aShared = a === 'shared' || a.startsWith('shared ·') ? 0 : 1
      const bShared = b === 'shared' || b.startsWith('shared ·') ? 0 : 1
      return aShared - bShared
    })
    .slice(0, 2)
  const lensPill = lensDeco?.pill

  // Preserve severe analytical rings (error/warning) even while highlighted as a neighbor
  const hasSevereLensRing = lensDeco?.ring === 'error' || lensDeco?.ring === 'warning'
  const stateRing = selected
    ? 'ring-2 ring-skyhook-500/40 shadow-theme-md'
    : hasSevereLensRing
      ? lensRingClass(lensDeco?.ring)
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
          'arch-bloom-in relative group w-[296px] min-h-[70px] rounded-[32px] border-[1.5px] px-3.5 py-2 transition-all cursor-pointer select-none flex items-center gap-2.5',
          'bg-indigo-50/90 dark:bg-indigo-950/60 border-indigo-400/75 dark:border-indigo-400/55',
          selected && 'border-indigo-500',
          stateRing,
          dimmed && 'opacity-25',
        )}
      >
        <CardK8sExpandButton arch={arch} selected={selected} onInspectK8s={onInspectK8s} insetRight="right-4" />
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
          'arch-bloom-in w-[244px] min-h-[72px] rounded-2xl border-2 border-dashed px-3 py-2 transition-all cursor-pointer select-none flex items-center gap-2.5',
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
          'arch-bloom-in relative group w-[244px] min-h-[78px] rounded-t-[20px] rounded-b-[16px] border-[1.5px] overflow-hidden transition-all cursor-pointer select-none',
          'bg-emerald-50/85 dark:bg-emerald-950/45 border-emerald-500/65 dark:border-emerald-400/55',
          selected && 'border-emerald-500',
          stateRing,
          dimmed && 'opacity-25',
        )}
      >
        <CardK8sExpandButton arch={arch} selected={selected} onInspectK8s={onInspectK8s} />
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
                <ArchExtraBadge
                  key={b}
                  badge={b}
                  defaultTone="accent3"
                  clusterCallerCount={arch.callerCount}
                  quietLinesActive={quietLinesActive}
                />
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
          'arch-bloom-in relative group w-[244px] min-h-[74px] rounded-lg border-[1.5px] border-dashed border-l-[4px] [border-left-style:solid] px-3 py-2 transition-all cursor-pointer select-none',
          'bg-amber-50/80 dark:bg-amber-950/35 border-amber-500/60 dark:border-amber-400/50 border-l-amber-500',
          selected && 'border-amber-500',
          stateRing,
          dimmed && 'opacity-25',
        )}
      >
        <CardK8sExpandButton arch={arch} selected={selected} onInspectK8s={onInspectK8s} />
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
          <div className="mt-1.5 flex items-center gap-1 flex-nowrap overflow-hidden [.arch-macro-lod_&]:opacity-0 transition-opacity duration-150">
            {lensPill && <LensPillBadge pill={lensPill} />}
            {replicas && (
              <Badge tone="structural" size="sm">
                {replicas}
              </Badge>
            )}
            {extraBadges
              .filter((b) => !lensPill || b === 'shared' || b.startsWith('shared ·'))
              .slice(0, 2)
              .map((b) => (
                <ArchExtraBadge
                  key={b}
                  badge={b}
                  defaultTone="note"
                  clusterCallerCount={arch.callerCount}
                  quietLinesActive={quietLinesActive}
                />
              ))}
          </div>
        )}
      </div>
    )
  }

  // 5. PLATFORM (when revealed on canvas) -> Quiet dashed slate card with full diagnostic fidelity
  if (arch.layer === 'platform') {
    return (
      <div
        className={clsx(
          'arch-bloom-in relative group w-[244px] min-h-[72px] rounded-lg border border-dashed border-slate-400/70 dark:border-slate-500/65 border-l-[3px] border-l-slate-400 dark:border-l-slate-500 bg-theme-well/95 px-3 py-2 transition-all cursor-pointer select-none',
          selected && 'border-skyhook-500',
          stateRing,
          dimmed && 'opacity-25',
        )}
      >
        <CardK8sExpandButton arch={arch} selected={selected} onInspectK8s={onInspectK8s} />
        <Handle type="target" position={Position.Left} className="!w-2 !h-2 !bg-slate-400 !border-theme-surface" />
        <Handle type="source" position={Position.Right} className="!w-2 !h-2 !bg-slate-400 !border-theme-surface" />
        <div className="flex items-start justify-between gap-2">
          <div className="flex items-center gap-2 min-w-0 flex-1">
            <div className="w-7 h-7 rounded-md bg-slate-500/12 dark:bg-slate-400/15 flex items-center justify-center shrink-0">
              <Layers className="w-4 h-4 text-theme-text-secondary" />
            </div>
            <div className="min-w-0 flex-1">
              <div className="text-[9px] font-semibold uppercase tracking-wider text-theme-text-tertiary">
                Infrastructure
              </div>
              <TruncatedText text={arch.name} className="text-xs [.arch-macro-lod_&]:text-[13px] font-semibold text-theme-text-primary transition-[font-size]" />
              <div className="text-[10px] text-theme-text-tertiary truncate [.arch-macro-lod_&]:opacity-0 transition-opacity duration-150">
                {arch.tech
                  ? `${arch.tech}${arch.kind ? ` · ${arch.kind}` : ''}`
                  : arch.kind || arch.namespace}
              </div>
            </div>
          </div>
          <Tooltip content={`Status: ${arch.status}`}>
            <span className={clsx('mt-1 block h-2 w-2 rounded-full shrink-0', statusDotClass(arch.status))} />
          </Tooltip>
        </div>
        {(replicas || extraBadges.length > 0 || lensPill) && (
          <div className="mt-1.5 flex items-center gap-1 flex-nowrap overflow-hidden [.arch-macro-lod_&]:opacity-0 transition-opacity duration-150">
            {lensPill && <LensPillBadge pill={lensPill} />}
            {replicas && (
              <Badge tone="structural" size="sm">
                {replicas}
              </Badge>
            )}
            {extraBadges
              .filter((b) => !lensPill || b === 'shared' || b.startsWith('shared ·'))
              .slice(0, 2)
              .map((b) => (
                <ArchExtraBadge
                  key={b}
                  badge={b}
                  defaultTone="note"
                  clusterCallerCount={arch.callerCount}
                  quietLinesActive={quietLinesActive}
                />
              ))}
          </div>
        )}
      </div>
    )
  }

  // 6. APP SERVICE (default solid visual anchor) -> Crisp elevated surface with strong brand left stripe
  return (
    <div
      className={clsx(
        'arch-bloom-in relative group w-[244px] min-h-[74px] rounded-xl border border-l-[4px] border-l-skyhook-500 bg-theme-surface px-3 py-2 transition-all cursor-pointer select-none',
        selected
          ? 'border-skyhook-500'
          : highlighted
            ? 'border-skyhook-400/80'
            : 'border-theme-border-light hover:border-skyhook-400/60',
        stateRing,
        dimmed && 'opacity-25',
      )}
    >
      <CardK8sExpandButton arch={arch} selected={selected} onInspectK8s={onInspectK8s} />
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
            <ArchExtraBadge
              key={b}
              badge={b}
              defaultTone="note"
              clusterCallerCount={arch.callerCount}
              quietLinesActive={quietLinesActive}
            />
          ))}
        </div>
      )}
    </div>
  )
}

export interface DomainTopComponent {
  name: string
  layer: ArchLayer
  status: string
}

export interface DomainContainerData extends Record<string, unknown> {
  domain: ArchDomain
  width: number
  height: number
  techs?: string[]
  topComponents?: DomainTopComponent[]
  collapsed?: boolean
  budgetCapped?: boolean
  hasInbound?: boolean
  hasOutbound?: boolean
  dimmed?: boolean
  highlighted?: boolean
  lensRollup?: DomainLensRollup
  onFocusDomain: (id: string) => void
  onZoomToDomain?: (id: string) => void
}

function layerChipDotClass(layer: ArchLayer, status: string): string {
  if (status === 'unhealthy' || status === 'error') return 'bg-red-500'
  if (status === 'degraded' || status === 'warning') return 'bg-amber-500'
  switch (layer) {
    case 'entry':
      return 'bg-indigo-500'
    case 'data':
      return 'bg-emerald-500'
    case 'worker':
      return 'bg-amber-500'
    case 'platform':
      return 'bg-slate-400'
    default:
      return 'bg-skyhook-500'
  }
}

function DomainContainerNode({ data }: NodeProps<Node<DomainContainerData>>) {
  const {
    domain,
    width,
    height,
    techs = [],
    topComponents = [],
    collapsed = false,
    budgetCapped = false,
    hasInbound = false,
    hasOutbound = false,
    dimmed = false,
    highlighted = false,
    lensRollup,
    onFocusDomain,
    onZoomToDomain,
  } = data
  const sourceBadge = domainSourceLabel(domain.source)
  const isInfraGroup = domain.source === 'infrastructure'
  const isPureDataGroup =
    !isInfraGroup &&
    domain.counts.data > 0 &&
    domain.counts.service === 0 &&
    domain.counts.entry === 0 &&
    domain.counts.worker === 0

  // Compact face for small 1-2 node districts so their name gets maximum readable typography at macro zoom.
  const isCompactDistrict = height < 240 || domain.nodeIds.length <= 2
  // Large collapsed groups have generous interior space — populate them with top component chips
  // (prioritizing degraded/entry/high-caller workloads) so users immediately see what's inside.
  const showComponentPreview =
    !isCompactDistrict &&
    domain.nodeIds.length >= 6 &&
    width >= 680 &&
    height >= 280 &&
    topComponents.length > 0
  const maxPreviewChips = width >= 980 ? 6 : 4
  const previewChips = showComponentPreview ? topComponents.slice(0, maxPreviewChips) : []
  const previewRemainder = showComponentPreview ? Math.max(0, domain.nodeIds.length - previewChips.length) : 0

  // Content-aware fit scale: size each district's label to use its real box dimensions
  // without overflowing or truncating (avoids tiny text inside 1-4 node boxes while keeping
  // huge boxes from turning into oversized billboards).
  let maxFitScale: number
  if (isCompactDistrict) {
    const iconExtra = isInfraGroup || isPureDataGroup ? 18 : 0
    const w1 = Math.max(94, domain.name.length * 7.6 + 64 + iconExtra)
    const h1 = lensRollup?.pill ? 68 : 42
    const w2 = Math.max(108, Math.ceil(domain.name.length / 2) * 8.0 + 64 + iconExtra)
    const h2 = lensRollup?.pill ? 86 : 62
    const fit1 = Math.min((width - 28) / w1, (height - 22) / h1)
    const fit2 = Math.min((width - 28) / w2, (height - 22) / h2)
    maxFitScale = Math.max(1, Math.min(Math.max(fit1, fit2), 3.8))
  } else if (showComponentPreview) {
    const targetW = width >= 980 ? 310 : 250
    const previewRows = Math.ceil((previewChips.length + (previewRemainder > 0 ? 1 : 0)) / (width >= 980 ? 3 : 2))
    const targetH = (domain.name.length > 22 ? 106 : 90) + 14 + previewRows * 24 + (budgetCapped ? 18 : 0)
    maxFitScale = Math.max(1, Math.min((width - 40) / targetW, (height - 32) / targetH, 4.0))
  } else {
    const badgeCount =
      (domain.counts.entry > 0 ? 1 : 0) +
      (domain.counts.service > 0 ? 1 : 0) +
      (domain.counts.worker > 0 ? 1 : 0) +
      (domain.counts.data > 0 ? 1 : 0) +
      ((domain.counts.platform ?? 0) > 0 ? 1 : 0) +
      Math.min(2, techs.length) +
      (lensRollup?.pill ? 1 : 0)
    const estBadgeW = Math.min(250, Math.max(125, badgeCount * 58))
    const estNameW = Math.min(250, Math.max(145, domain.name.length * 8.2 + 48))
    const estW = Math.max(162, estNameW, estBadgeW)
    const estH = (domain.name.length > 22 ? 104 : 88) + (budgetCapped ? 18 : 0)
    maxFitScale = Math.max(1, Math.min((width - 36) / estW, (height - 28) / estH, 4.4))
  }
  const scaleExpr = `min(var(--arch-inv-zoom, 1), ${maxFitScale.toFixed(2)})`
  const innerMaxWidthExpr = `calc(${Math.max(92, Math.round(width - 24))}px / ${scaleExpr})`

  if (collapsed) {
    const accentHandle = isInfraGroup
      ? '!bg-slate-400'
      : isPureDataGroup
        ? '!bg-emerald-500'
        : '!bg-skyhook-500'
    const kicker = isInfraGroup
      ? 'INFRASTRUCTURE'
      : isPureDataGroup
        ? 'DATA STORE GROUP'
        : sourceBadge
          ? sourceBadge.toUpperCase()
          : 'GROUP'

    return (
      <div
        style={{ width, height }}
        onClick={(e) => {
          e.stopPropagation()
          if (onZoomToDomain) onZoomToDomain(domain.id)
          else onFocusDomain(domain.id)
        }}
        className={clsx(
          'group relative rounded-2xl border-[1.5px] transition-all duration-200 cursor-pointer select-none flex items-center justify-center pointer-events-auto',
          'shadow-[0_6px_0_-2px_var(--bg-elevated),0_6px_0_-0.5px_var(--border-light),0_12px_24px_-12px_rgba(15,23,42,0.16)]',
          'hover:shadow-[0_6px_0_-2px_var(--bg-elevated),0_6px_0_-0.5px_var(--accent),0_14px_28px_-12px_rgba(15,23,42,0.22)]',
          isInfraGroup
            ? 'border-dashed bg-theme-well/95 hover:bg-theme-surface'
            : isPureDataGroup
              ? 'bg-emerald-50/75 dark:bg-emerald-950/40 hover:bg-emerald-50/95 dark:hover:bg-emerald-950/55'
              : 'bg-theme-surface hover:bg-theme-raised',
          lensRollup?.ring
            ? clsx('border-theme-border', lensRingClass(lensRollup.ring))
            : highlighted
              ? 'border-skyhook-500 ring-2 ring-skyhook-400/50'
              : isInfraGroup
                ? 'border-slate-400/75 dark:border-theme-border-light hover:border-slate-500'
                : isPureDataGroup
                  ? 'border-emerald-500/55 dark:border-emerald-400/45 hover:border-emerald-500'
                  : 'border-theme-border-light hover:border-accent',
          (dimmed || lensRollup?.dimmed) && 'opacity-30',
        )}
      >
        <Handle
          type="target"
          position={Position.Left}
          className={clsx(
            hasInbound
              ? clsx('!w-3 !h-3 !border-2 !border-theme-surface', accentHandle)
              : '!opacity-0 !pointer-events-none !w-2 !h-2',
          )}
        />
        <Handle
          type="source"
          position={Position.Right}
          className={clsx(
            hasOutbound
              ? clsx('!w-3 !h-3 !border-2 !border-theme-surface', accentHandle)
              : '!opacity-0 !pointer-events-none !w-2 !h-2',
          )}
        />
        {/* Zoom-compensated Layered Stack face: uses real box dimensions + 2-line wrap so names stay crisp and never clip */}
        {isCompactDistrict ? (
          <div
            style={{
              transform: `scale(${scaleExpr})`,
              maxWidth: innerMaxWidthExpr,
            }}
            className="flex flex-col items-center gap-1 px-2.5 py-1.5 origin-center transition-transform duration-75"
          >
            <div className="flex items-center justify-center gap-1.5 max-w-full">
              {isInfraGroup && <Layers className="w-3.5 h-3.5 text-theme-text-tertiary shrink-0" />}
              {isPureDataGroup && <Database className="w-3.5 h-3.5 text-emerald-600 dark:text-emerald-400 shrink-0" />}
              <span className={clsx('h-2 w-2 rounded-full shrink-0', statusDotClass(domain.status))} />
              <span className="text-[12.5px] leading-snug font-semibold text-theme-text-primary text-center line-clamp-2 break-words">
                {domain.name}
                <span className="ml-1.5 whitespace-nowrap text-[10.5px] font-mono font-normal text-theme-text-tertiary">
                  ·&nbsp;{domain.nodeIds.length}
                </span>
              </span>
            </div>
            {lensRollup?.pill && (
              <div className="flex items-center gap-1">
                <LensPillBadge pill={lensRollup.pill} />
              </div>
            )}
          </div>
        ) : (
          <div
            style={{
              transform: `scale(${scaleExpr})`,
              minWidth: showComponentPreview ? (width >= 980 ? 290 : 230) : 156,
              maxWidth: innerMaxWidthExpr,
            }}
            className="flex flex-col gap-1.5 px-3.5 py-2.5 text-left origin-center transition-transform duration-75"
          >
            <div className="flex items-center justify-between gap-2.5">
              <span className="text-[9px] font-semibold uppercase tracking-wider text-theme-text-tertiary whitespace-nowrap">
                {kicker} · {domain.nodeIds.length} {domain.nodeIds.length === 1 ? 'component' : 'components'}
              </span>
              <span className={clsx('h-2 w-2 rounded-full shrink-0', statusDotClass(domain.status))} />
            </div>

            <div className="flex items-center justify-between gap-2">
              <div className="flex items-center gap-1.5 min-w-0">
                {isInfraGroup && <Layers className="w-3.5 h-3.5 text-theme-text-tertiary shrink-0" />}
                {isPureDataGroup && <Database className="w-3.5 h-3.5 text-emerald-600 dark:text-emerald-400 shrink-0" />}
                <span className="text-[13.5px] leading-tight font-bold text-theme-text-primary line-clamp-2 break-words">
                  {domain.name}
                </span>
              </div>
              <ChevronRight className="w-3.5 h-3.5 text-theme-text-tertiary group-hover:text-accent-text shrink-0 transition-colors" />
            </div>

            <div className="flex items-center gap-1 flex-wrap pt-0.5">
              {lensRollup?.pill && <LensPillBadge pill={lensRollup.pill} />}
              {domain.counts.entry > 0 && <Badge tone="accent2" size="sm">{domain.counts.entry} entry</Badge>}
              {domain.counts.service > 0 && <Badge tone="accent1" size="sm">{domain.counts.service} svc</Badge>}
              {domain.counts.worker > 0 && <Badge tone="note" size="sm">{domain.counts.worker} wrk</Badge>}
              {domain.counts.data > 0 && <Badge tone="accent3" size="sm">{domain.counts.data} data</Badge>}
              {(domain.counts.platform ?? 0) > 0 && <Badge tone="structural" size="sm">{domain.counts.platform} infra</Badge>}
              {techs.slice(0, 2).map((t) => (
                <Badge key={t} tone="structural" size="sm">{t}</Badge>
              ))}
            </div>

            {showComponentPreview && (
              <div className="mt-1 pt-2 border-t border-theme-border/60 flex items-center gap-1 flex-wrap">
                {previewChips.map((c) => (
                  <span
                    key={c.name}
                    className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded-md bg-theme-well/90 border border-theme-border/70 text-[10px] font-mono text-theme-text-secondary max-w-[126px]"
                  >
                    <span className={clsx('h-1.5 w-1.5 rounded-full shrink-0', layerChipDotClass(c.layer, c.status))} />
                    <span className="truncate">{c.name}</span>
                  </span>
                ))}
                {previewRemainder > 0 && (
                  <span className="px-1 text-[10px] font-medium text-theme-text-tertiary whitespace-nowrap">
                    +{previewRemainder} more
                  </span>
                )}
              </div>
            )}

            {budgetCapped && (
              <div className="text-[10px] text-theme-text-tertiary font-medium pt-0.5">
                Zoom closer to expand
              </div>
            )}
          </div>
        )}
      </div>
    )
  }

  return (
    <div
      style={{ width, height }}
      className={clsx(
        'relative rounded-2xl border-[1.5px] shadow-theme-sm transition-colors duration-200 pointer-events-auto',
        isInfraGroup
          ? 'border-dashed border-slate-400/75 dark:border-theme-border-light bg-theme-well/65 dark:bg-theme-well/40'
          : 'border-slate-300/95 dark:border-theme-border-light bg-theme-surface/65 dark:bg-theme-surface/45',
      )}
    >
      <Handle
        type="target"
        position={Position.Left}
        className="!opacity-0 !pointer-events-none !w-2 !h-2"
      />
      <Handle
        type="source"
        position={Position.Right}
        className="!opacity-0 !pointer-events-none !w-2 !h-2"
      />
      <div
        className={clsx(
          'domain-drag-handle flex items-center justify-between gap-2 px-3 py-2 rounded-t-[15px] border-b cursor-grab active:cursor-grabbing',
          isInfraGroup
            ? 'bg-theme-well/95 border-slate-400/60 dark:border-theme-border'
            : 'bg-theme-elevated/95 dark:bg-theme-elevated/90 border-slate-300/85 dark:border-theme-border',
        )}
      >
        <div className="flex items-center gap-1.5 min-w-0">
          <Tooltip content="Drag header to move this group">
            <GripVertical className="w-3.5 h-3.5 text-theme-text-tertiary shrink-0" />
          </Tooltip>
          {isInfraGroup && <Layers className="w-3.5 h-3.5 text-theme-text-tertiary shrink-0" />}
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
        <Tooltip content={`Isolate ${domain.name} on its own diagram`}>
          <button
            type="button"
            onClick={(e) => {
              e.stopPropagation()
              onFocusDomain(domain.id)
            }}
            className="px-2 py-0.5 rounded-md text-[11px] font-medium text-accent-text hover:bg-theme-hover flex items-center gap-0.5 shrink-0 transition-colors"
          >
            Isolate
            <ChevronRight className="w-3 h-3" />
          </button>
        </Tooltip>
      </div>
    </div>
  )
}

export const NODE_TYPES = {
  archComponent: memo(ArchComponentNode),
  domainBox: memo(DomainContainerNode),
}

export const describeArchNode: NonNullable<GraphExportButtonProps['describeNode']> = ({ type, data }) => {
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
