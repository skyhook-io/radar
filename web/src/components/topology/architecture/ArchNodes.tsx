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
}

export function lensRingClass(ring?: ArchLensNodeDecoration['ring']): string {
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

export function LensPillBadge({ pill }: { pill: NonNullable<ArchLensNodeDecoration['pill']> }) {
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

export function ArchComponentNode({ data }: NodeProps<Node<ArchFlowNodeData>>) {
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
          'arch-bloom-in w-[296px] min-h-[70px] rounded-[32px] border-[1.5px] px-3.5 py-2 transition-all cursor-pointer select-none flex items-center gap-2.5',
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
          'arch-bloom-in relative w-[244px] min-h-[78px] rounded-t-[20px] rounded-b-[16px] border-[1.5px] overflow-hidden transition-all cursor-pointer select-none',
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
          'arch-bloom-in w-[244px] min-h-[74px] rounded-lg border-[1.5px] border-dashed border-l-[4px] [border-left-style:solid] px-3 py-2 transition-all cursor-pointer select-none',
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
          <div className="mt-1.5 flex items-center gap-1 flex-nowrap overflow-hidden [.arch-macro-lod_&]:opacity-0 transition-opacity duration-150">
            {lensPill && <LensPillBadge pill={lensPill} />}
            {replicas && (
              <Badge tone="structural" size="sm">
                {replicas}
              </Badge>
            )}
            {!lensPill &&
              extraBadges.slice(0, 2).map((b) => (
                <Badge key={b} tone="note" size="sm">
                  {b}
                </Badge>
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
          'arch-bloom-in w-[244px] min-h-[72px] rounded-lg border border-dashed border-slate-400/70 dark:border-slate-500/65 border-l-[3px] border-l-slate-400 dark:border-l-slate-500 bg-theme-well/95 px-3 py-2 transition-all cursor-pointer select-none',
          selected && 'border-skyhook-500',
          stateRing,
          dimmed && 'opacity-25',
        )}
      >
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
            {!lensPill &&
              extraBadges.slice(0, 2).map((b) => (
                <Badge key={b} tone="note" size="sm">
                  {b}
                </Badge>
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
        'arch-bloom-in w-[244px] min-h-[74px] rounded-xl border border-l-[4px] border-l-skyhook-500 bg-theme-surface px-3 py-2 transition-all cursor-pointer select-none',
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

export interface DomainContainerData extends Record<string, unknown> {
  domain: ArchDomain
  width: number
  height: number
  techs?: string[]
  collapsed?: boolean
  budgetCapped?: boolean
  lensRollup?: DomainLensRollup
  onFocusDomain: (id: string) => void
  onZoomToDomain?: (id: string) => void
}

export function DomainContainerNode({ data }: NodeProps<Node<DomainContainerData>>) {
  const {
    domain,
    width,
    height,
    techs = [],
    collapsed = false,
    budgetCapped = false,
    lensRollup,
    onFocusDomain,
    onZoomToDomain,
  } = data
  const sourceBadge = domainSourceLabel(domain.source)
  const isInfraGroup = domain.source === 'infrastructure'
  // Compact single-line face for small 1-2 node districts so their name gets ~2x larger typography at macro zoom.
  const isCompactDistrict = height < 240 || domain.nodeIds.length <= 2
  // Cap zoom-compensated scale so the district summary never overflows its real bounding box.
  const maxFitScale = isCompactDistrict
    ? Math.max(1, Math.min(width / 208, height / 70, 3.0))
    : Math.max(1, Math.min(width / 244, height / 122, 5.2))
  const scaleExpr = `min(var(--arch-inv-zoom, 1), ${maxFitScale.toFixed(2)})`
  const innerMaxWidthExpr = `calc(${Math.max(180, Math.round(width - 24))}px / ${scaleExpr})`

  if (collapsed) {
    return (
      <div
        style={{ width, height }}
        onClick={(e) => {
          e.stopPropagation()
          if (onZoomToDomain) onZoomToDomain(domain.id)
          else onFocusDomain(domain.id)
        }}
        className={clsx(
          'relative rounded-2xl border-2 border-l-[6px] shadow-theme-sm hover:shadow-theme-md transition-all duration-200 cursor-pointer select-none flex items-center justify-center overflow-hidden pointer-events-auto',
          isInfraGroup
            ? 'border-dashed bg-theme-well/95 hover:bg-theme-surface'
            : 'bg-theme-surface/95 hover:bg-theme-surface',
          lensRollup?.ring
            ? clsx('border-theme-border', lensRingClass(lensRollup.ring))
            : isInfraGroup
              ? 'border-slate-400/75 dark:border-theme-border-light border-l-slate-400 dark:border-l-slate-500 hover:border-slate-500'
              : 'border-slate-300/95 dark:border-theme-border-light border-l-skyhook-500 hover:border-skyhook-500/80',
          lensRollup?.dimmed && 'opacity-30',
        )}
      >
        <Handle
          type="target"
          position={Position.Left}
          className={clsx('!w-3 !h-3 !border-2 !border-theme-surface', isInfraGroup ? '!bg-slate-400' : '!bg-skyhook-500')}
        />
        <Handle
          type="source"
          position={Position.Right}
          className={clsx('!w-3 !h-3 !border-2 !border-theme-surface', isInfraGroup ? '!bg-slate-400' : '!bg-skyhook-500')}
        />
        {/* Zoom-compensated Google Maps District face: uses full box width + 2-line wrap so names don't clip */}
        {isCompactDistrict ? (
          <div
            style={{
              transform: `scale(${scaleExpr})`,
              maxWidth: innerMaxWidthExpr,
            }}
            className="flex flex-col items-center gap-1 px-2.5 py-1.5 origin-center transition-transform duration-75"
          >
            <div className="flex items-center gap-1.5 max-w-full">
              {isInfraGroup && <Layers className="w-3 h-3 text-theme-text-tertiary shrink-0" />}
              <span className={clsx('h-2.5 w-2.5 rounded-full shrink-0', statusDotClass(domain.status))} />
              <span className="text-[12px] leading-tight font-bold text-theme-text-primary line-clamp-2 break-words">
                {domain.name}
              </span>
              <span className="text-[10px] font-semibold text-theme-text-tertiary shrink-0">
                {domain.nodeIds.length}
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
              minWidth: 216,
              maxWidth: innerMaxWidthExpr,
            }}
            className="flex flex-col gap-1.5 px-3 py-2.5 text-left origin-center transition-transform duration-75"
          >
            <div className="flex items-center justify-between gap-1.5">
              <div className="flex items-center gap-1.5 min-w-0 flex-1">
                {isInfraGroup && <Layers className="w-3.5 h-3.5 text-theme-text-tertiary shrink-0" />}
                <span className={clsx('h-2.5 w-2.5 rounded-full shrink-0', statusDotClass(domain.status))} />
                <span className="text-[13px] leading-tight font-bold text-theme-text-primary line-clamp-2 break-words">
                  {domain.name}
                </span>
              </div>
              <ChevronRight className="w-3.5 h-3.5 text-theme-text-tertiary shrink-0" />
            </div>

            <div className="text-[11px] text-theme-text-secondary truncate">
              {domain.nodeIds.length} {domain.nodeIds.length === 1 ? 'component' : 'components'}
              {sourceBadge ? ` · ${sourceBadge}` : ''}
            </div>

            <div className="flex items-center gap-1 flex-wrap">
              {lensRollup?.pill && <LensPillBadge pill={lensRollup.pill} />}
              {domain.counts.entry > 0 && <Badge tone="accent2" size="sm">{domain.counts.entry} entry</Badge>}
              {domain.counts.service > 0 && <Badge tone="accent1" size="sm">{domain.counts.service} svc</Badge>}
              {domain.counts.worker > 0 && <Badge tone="note" size="sm">{domain.counts.worker} wrk</Badge>}
              {domain.counts.data > 0 && <Badge tone="accent3" size="sm">{domain.counts.data} data</Badge>}
              {domain.counts.platform > 0 && <Badge tone="structural" size="sm">{domain.counts.platform} infra</Badge>}
              {techs.slice(0, 2).map((t) => (
                <Badge key={t} tone="structural" size="sm">{t}</Badge>
              ))}
            </div>

            <div className="text-[10px] text-accent-text/90 font-medium pt-0.5">
              {budgetCapped ? 'Zoom closer to expand' : 'Zoom or click to explore'}
            </div>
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

export interface SystemDomainNodeData extends Record<string, unknown> {
  domain: ArchDomain
  techs: string[]
  onFocusDomain: (id: string) => void
  zoomTarget?: boolean
}

export function SystemDomainNode({ data }: NodeProps<Node<SystemDomainNodeData>>) {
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
        {domain.counts.platform > 0 && <Badge tone="structural" size="sm">{domain.counts.platform} infra</Badge>}
        {techs.slice(0, 2).map((t) => (
          <Badge key={t} tone="structural" size="sm">{t}</Badge>
        ))}
      </div>
    </div>
  )
}

export const NODE_TYPES = {
  archComponent: ArchComponentNode,
  domainBox: DomainContainerNode,
  systemDomain: SystemDomainNode,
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
