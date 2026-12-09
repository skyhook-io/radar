import { useState } from 'react'
import { clsx } from 'clsx'
import { Cpu } from 'lucide-react'
import {
  Badge,
  CertaintyGlyph,
  StatusDot,
  Tooltip,
  healthToSeverity,
  type StatusTone,
} from '@skyhook-io/k8s-ui'
import type {
  AcceleratorSharingMode,
  AttentionSeverity,
  CountFact,
  PhysicalGPUInventory,
} from '../../api/gpus'
import { ScreenEmptyState } from '../workspace/layout'

export function issueSeverityToTone(severity: AttentionSeverity): StatusTone {
  return severity === 'critical' ? 'unhealthy' : 'degraded'
}

export function IssueSeverityBadge({ severity }: { severity: AttentionSeverity }) {
  const tone = issueSeverityToTone(severity)
  return (
    <Badge severity={healthToSeverity(tone)} size="sm">
      {severity === 'critical' ? 'Critical' : 'Warning'}
    </Badge>
  )
}

export function SharingBadge({
  sharing,
  sharingFactor,
  migProfile,
}: {
  sharing: AcceleratorSharingMode
  sharingFactor?: number
  migProfile?: string
}) {
  switch (sharing) {
    case 'exclusive':
      return <span className="text-theme-text-tertiary">—</span>
    case 'mig':
      return (
        <Tooltip content="Hardware-isolated NVIDIA MIG partition; slices are counted in their own unit, never added to whole GPUs.">
          <span>
            <Badge tone="structural" size="sm">
              {migProfile ? `MIG ${migProfile}` : 'MIG'}
            </Badge>
          </span>
        </Tooltip>
      )
    case 'time_sliced':
      return (
        <Tooltip content="Time-sliced virtual shares over physical GPUs; shares are not dedicated physical cards.">
          <span>
            <Badge tone="note" size="sm">
              {sharingFactor && sharingFactor > 1
                ? `Time-sliced ${sharingFactor}×`
                : 'Time-sliced'}
            </Badge>
          </span>
        </Tooltip>
      )
    case 'mps':
      return (
        <Tooltip content="NVIDIA MPS shared slots over physical GPUs; shares are not dedicated physical cards.">
          <span>
            <Badge tone="note" size="sm">
              {sharingFactor && sharingFactor > 1 ? `MPS ${sharingFactor}×` : 'MPS'}
            </Badge>
          </span>
        </Tooltip>
      )
    case 'hami':
      return (
        <Tooltip content="HAMi virtual GPU units; counted in vGPUs, not physical cards.">
          <span>
            <Badge tone="note" size="sm">
              HAMi vGPU
            </Badge>
          </span>
        </Tooltip>
      )
    case 'dra':
      return (
        <Tooltip content="Advertised through Kubernetes Dynamic Resource Allocation (ResourceSlice).">
          <span>
            <Badge tone="structural" size="sm">
              DRA
            </Badge>
          </span>
        </Tooltip>
      )
    default:
      return (
        <Tooltip content="Node labels do not confirm whether these GPUs are exclusive or shared (time-slicing / single-mode MIG).">
          <span>
            <Badge tone="note" size="sm">
              Sharing unknown
            </Badge>
          </span>
        </Tooltip>
      )
  }
}

export function UnitQuantityCell({
  fact,
  unitLabel,
  title,
}: {
  fact: CountFact
  unitLabel?: string
  title?: string
}) {
  if (fact.certainty === 'unknown' || fact.value === null) {
    return (
      <span className="inline-flex items-center gap-1.5 font-mono text-xs text-theme-text-tertiary">
        <span>—</span>
        <CertaintyGlyph certainty="unknown" title={title ?? 'Unavailable with current access'} />
      </span>
    )
  }
  const formatted = fact.value.toLocaleString()
  return (
    <span className="inline-flex items-center gap-1.5 font-mono text-xs text-theme-text-primary tabular-nums">
      <span>
        {formatted}
        {unitLabel ? <span className="ml-1 font-sans text-theme-text-tertiary">{unitLabel}</span> : null}
      </span>
      {fact.certainty !== 'exact' && (
        <CertaintyGlyph
          certainty={fact.certainty}
          title={
            title ??
            (fact.certainty === 'lower_bound'
              ? 'Lower bound: some namespaces or nodes were not readable.'
              : 'Approximate bound.')
          }
        />
      )}
    </span>
  )
}

export function PhysicalInventorySummary({ inventory }: { inventory: PhysicalGPUInventory }) {
  const observed = inventory.observedGpuNodes
  if (!observed) return null
  const provable = inventory.provableNodes ?? 0
  const unprovable = Math.max(0, observed - provable)
  const nodesText = `${observed} ${observed === 1 ? 'node' : 'nodes'}`
  if (inventory.total.certainty === 'unknown' || inventory.total.value === null) {
    return (
      <span className="inline-flex items-center gap-1.5 text-xs text-theme-text-tertiary">
        <span>Physical GPU count unconfirmed across {nodesText}</span>
        <CertaintyGlyph
          certainty="unknown"
          title="Node labels do not declare physical card counts (e.g. nvidia.com/gpu.count), so scheduler units are shown per class without assuming physical cards."
        />
      </span>
    )
  }
  const count = inventory.total.value.toLocaleString()
  const noun = inventory.total.value === 1 ? 'physical GPU' : 'physical GPUs'
  const lowerBound = inventory.total.certainty !== 'exact'
  return (
    <span className="inline-flex items-center gap-1.5 text-xs text-theme-text-secondary">
      <span className="font-mono text-theme-text-primary">
        {lowerBound ? '≥' : ''}
        {count}
      </span>{' '}
      <span>
        {noun} on {nodesText}
      </span>
      {lowerBound && (
        <CertaintyGlyph
          certainty={inventory.total.certainty}
          title={`Provable on ${provable} of ${observed} GPU nodes; ${unprovable} lack physical card count labels.`}
        />
      )}
    </span>
  )
}

export function DeviceHealthDot({
  ready,
  unschedulable,
  hasIssues,
  nodeAccessible,
  isPool,
}: {
  ready?: boolean
  unschedulable?: boolean
  hasIssues: boolean
  nodeAccessible: boolean
  isPool?: boolean
}) {
  if (isPool) {
    if (hasIssues) {
      return (
        <span className="inline-flex items-center gap-1.5 text-xs text-theme-text-primary">
          <StatusDot tone="degraded" size="sm" />
          <span>Attention</span>
        </span>
      )
    }
    return (
      <span className="inline-flex items-center gap-1.5 text-xs text-theme-text-secondary">
        <StatusDot tone="healthy" size="sm" />
        <span>DRA pool</span>
      </span>
    )
  }
  if (!nodeAccessible) {
    return (
      <span className="inline-flex items-center gap-1.5 text-xs text-theme-text-tertiary">
        <StatusDot tone="unknown" size="sm" />
        <span>Node unreadable</span>
      </span>
    )
  }
  if (ready === false) {
    return (
      <span className="inline-flex items-center gap-1.5 text-xs text-theme-text-primary">
        <StatusDot tone="unhealthy" size="sm" />
        <span>NotReady</span>
      </span>
    )
  }
  if (hasIssues) {
    return (
      <span className="inline-flex items-center gap-1.5 text-xs text-theme-text-primary">
        <StatusDot tone="degraded" size="sm" />
        <span>Attention</span>
      </span>
    )
  }
  if (unschedulable) {
    return (
      <span className="inline-flex items-center gap-1.5 text-xs text-theme-text-secondary">
        <StatusDot tone="degraded" size="sm" />
        <span>Cordoned</span>
      </span>
    )
  }
  if (ready === true) {
    return (
      <span className="inline-flex items-center gap-1.5 text-xs text-theme-text-secondary">
        <StatusDot tone="healthy" size="sm" />
        <span>Ready</span>
      </span>
    )
  }
  return (
    <span className="inline-flex items-center gap-1.5 text-xs text-theme-text-tertiary">
      <StatusDot tone="unknown" size="sm" />
      <span>Unknown</span>
    </span>
  )
}

/**
 * Where a server page sits in the whole list. A page past the end — the list
 * shrank while it was open — says so instead of a backwards range.
 */
export function pageRangeText({ offset, count, total }: { offset: number; count: number; total: number }): string {
  if (count === 0) return `No rows on this page · ${total} in total`
  return `Showing ${offset + 1}–${offset + count} of ${total}`
}

export function OffsetPager({
  offset,
  count,
  total,
  hasMore,
  pageSize,
  onOffset,
}: {
  offset: number
  count?: number
  total?: number
  hasMore: boolean
  pageSize: number
  onOffset: (offset: number) => void
}) {
  if (offset === 0 && !hasMore) return null
  const prevOffset =
    count === 0 && total !== undefined
      ? Math.max(0, Math.min(offset - pageSize, Math.floor(Math.max(total - 1, 0) / pageSize) * pageSize))
      : Math.max(0, offset - pageSize)
  return (
    <div className="flex items-center justify-between pt-1 text-xs text-theme-text-tertiary">
      <span>
        {count !== undefined && total !== undefined
          ? pageRangeText({ offset, count, total })
          : ''}
      </span>
      <div className="flex items-center gap-2">
        <button
          type="button"
          disabled={offset === 0}
          onClick={() => onOffset(prevOffset)}
          className="btn-secondary px-3 py-1 text-xs font-medium disabled:opacity-40"
        >
          Previous
        </button>
        <button
          type="button"
          disabled={!hasMore}
          onClick={() => onOffset(offset + pageSize)}
          className="btn-secondary px-3 py-1 text-xs font-medium disabled:opacity-40"
        >
          Next
        </button>
      </div>
    </div>
  )
}

export function ListSkeleton({ label = 'Loading' }: { label?: string } = {}) {
  return (
    <div role="status" aria-busy="true" aria-label={label} className="space-y-3">
      {[1, 2, 3].map((i) => (
        <div key={i} className="h-14 animate-pulse rounded-xl border border-theme-border bg-theme-surface" />
      ))}
    </div>
  )
}

export function useRetriableLoadError(
  query: {
    data: unknown
    isError: boolean
    isFetching: boolean
    error: unknown
    refetch: () => unknown
  },
  resetKey = '',
) {
  const [pending, setPending] = useState<{ error: unknown; key: string } | null>(null)
  const isRetrying = pending !== null && pending.key === resetKey && !query.data
  if (pending !== null && (pending.key !== resetKey || Boolean(query.data))) {
    setPending(null)
  }
  const retry = () => {
    const entry = { error: query.error, key: resetKey }
    setPending(entry)
    void Promise.resolve(query.refetch()).finally(() => {
      setPending((current) => (current === entry ? null : current))
    })
  }
  return {
    showError: Boolean(!query.data && (query.isError || isRetrying)),
    error: query.isError ? query.error : pending?.error,
    retrying: isRetrying || (query.isError && query.isFetching),
    retry,
  }
}

export function LoadErrorState({
  title,
  error,
  fallback,
  retrying = false,
  onRetry,
}: {
  title: string
  error: unknown
  fallback: string
  retrying?: boolean
  onRetry: () => void
}) {
  return (
    <ScreenEmptyState
      icon={Cpu}
      title={title}
      detail={error instanceof Error ? error.message : fallback}
      action={
        <>
          <button
            type="button"
            aria-disabled={retrying || undefined}
            aria-busy={retrying || undefined}
            onClick={() => {
              if (!retrying) onRetry()
            }}
            className={clsx('btn-brand mt-4 px-4 py-2 text-sm font-medium', retrying && 'opacity-50')}
          >
            {retrying ? 'Retrying…' : 'Retry'}
          </button>
          <span role="status" className="sr-only">
            {retrying ? 'Retrying request…' : ''}
          </span>
        </>
      }
    />
  )
}
