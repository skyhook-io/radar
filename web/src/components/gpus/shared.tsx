import { useState } from 'react'
import { clsx } from 'clsx'
import { Cpu } from 'lucide-react'
import {
  Badge,
  CertaintyGlyph,
  StatusDot,
  Tooltip,
  pluralNoun,
} from '@skyhook-io/k8s-ui'
import type {
  AcceleratorSharingMode,
  CountFact,
  GPUDeviceRow,
  PhysicalGPUInventory,
} from '../../api/gpus'
import { INCOMPLETE_COVERAGE_STATES, type WorkspaceKindCoverage } from '../workspace/coverage'
import { ScreenEmptyState } from '../workspace/layout'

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

// Singular forms for the plural unitLabel values emitted by pkg/accelerators/keys.go
// (UnitPlural) plus the UI's "GPU units" label. Unknown or raw resource-key labels
// (e.g. "nvidia.com/gpu", "gpu.intel.com/i915") are returned unchanged.
const SINGULAR_UNIT_LABELS: Record<string, string> = {
  GPUs: 'GPU',
  'GPU units': 'GPU unit',
  'MIG slices': 'MIG slice',
  shares: 'share',
  vGPUs: 'vGPU',
  'DRA devices': 'DRA device',
  'DRA claims': 'DRA claim',
  'Neuron devices': 'Neuron device',
  NeuronCores: 'NeuronCore',
  'TPU chips': 'TPU chip',
  'Gaudi cards': 'Gaudi card',
  units: 'unit',
}

export function formatUnitNoun(unitLabel: string, count: number | null | undefined): string {
  if (count === 1 && Object.prototype.hasOwnProperty.call(SINGULAR_UNIT_LABELS, unitLabel)) {
    return SINGULAR_UNIT_LABELS[unitLabel]
  }
  return unitLabel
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
      <span className="inline-flex max-w-full items-center gap-1.5 font-mono text-xs leading-5 text-theme-text-tertiary">
        <span>—</span>
        <span className="inline-flex shrink-0 items-center">
          <CertaintyGlyph certainty="unknown" title={title ?? 'Unavailable with current access'} />
        </span>
      </span>
    )
  }
  const formatted = fact.value.toLocaleString()
  const displayUnit = unitLabel ? formatUnitNoun(unitLabel, fact.value) : undefined
  return (
    <span className="inline-flex max-w-full items-center gap-1.5 font-mono text-xs leading-5 text-theme-text-primary tabular-nums">
      <span className="min-w-0 [overflow-wrap:anywhere]">
        {formatted}
        {displayUnit ? <span className="ml-1 font-sans text-theme-text-tertiary">{displayUnit}</span> : null}
      </span>
      {fact.certainty !== 'exact' && (
        <span className="inline-flex shrink-0 items-center">
          <CertaintyGlyph
            certainty={fact.certainty}
            title={
              title ??
              (fact.certainty === 'lower_bound'
                ? 'Lower bound: some namespaces or nodes were not readable.'
                : 'Approximate bound.')
            }
          />
        </span>
      )}
    </span>
  )
}

export function PhysicalInventorySummary({ inventory }: { inventory: PhysicalGPUInventory }) {
  const observed = inventory.observedGpuNodes
  if (!observed) return null
  const provable = inventory.provableNodes ?? 0
  const unprovable = Math.max(0, observed - provable)
  const nodesText = `${observed} ${pluralNoun(observed, 'node')}`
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
  const noun = pluralNoun(inventory.total.value, 'physical GPU')
  const lowerBound = inventory.total.certainty !== 'exact'
  return (
    <span className="inline-flex items-center gap-1.5 text-xs text-theme-text-secondary">
      <span className="whitespace-nowrap font-mono text-theme-text-primary">
        {lowerBound ? '≥' : ''}
        {count}
      </span>{' '}
      <span>
        {noun} on {nodesText}
      </span>
      {lowerBound && (
        <CertaintyGlyph
          certainty={inventory.total.certainty}
          title={`Provable on ${provable} of ${observed} GPU ${pluralNoun(observed, 'node')}; ${unprovable} ${unprovable === 1 ? 'lacks' : 'lack'} physical card count labels.`}
        />
      )}
    </span>
  )
}

export function DeviceHealthDot({
  ready,
  unschedulable,
  pending,
  hasIssues,
  nodeAccessible,
  isPool,
  poolIncomplete,
  poolDuplicate,
}: {
  ready?: boolean
  unschedulable?: boolean
  pending?: GPUDeviceRow['nodePending']
  hasIssues: boolean
  nodeAccessible: boolean
  isPool?: boolean
  poolIncomplete?: boolean
  poolDuplicate?: boolean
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
    if (poolDuplicate) {
      return (
        <span className="inline-flex items-center gap-1.5 text-xs text-theme-text-secondary">
          <StatusDot tone="degraded" size="sm" />
          <span>Duplicate device names</span>
        </span>
      )
    }
    if (poolIncomplete) {
      return (
        <span className="inline-flex items-center gap-1.5 text-xs text-theme-text-secondary">
          <StatusDot tone="degraded" size="sm" />
          <span>Publishing</span>
        </span>
      )
    }
    return (
      <span className="inline-flex items-center gap-1.5 text-xs text-theme-text-secondary">
        <StatusDot tone="neutral" size="sm" />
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
  if (pending) {
    return (
      <span className="inline-flex items-center gap-1.5 text-xs text-theme-text-primary">
        <StatusDot tone={pending.level} size="sm" />
        <span>{pending.label}</span>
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

const GPU_INVENTORY_COVERAGE_KEYS = [
  'nodes',
  'pods',
  'resourceSlices',
  'resourceClaims',
  'kueueWorkloads',
] as const

export function GPUUndiscoveredState({
  coverage,
  unresolvedDemand = false,
}: {
  coverage?: Record<string, WorkspaceKindCoverage>
  unresolvedDemand?: boolean
}) {
  const coverageStates = GPU_INVENTORY_COVERAGE_KEYS.map((k) => coverage?.[k]?.state)
  const syncing = coverageStates.some((s) => s === 'syncing')
  const coverageIncomplete = coverageStates.some((s) =>
    Boolean(s && INCOMPLETE_COVERAGE_STATES.has(s)),
  )
  if (syncing) {
    return (
      <ScreenEmptyState
        icon={Cpu}
        title="Loading GPU inventory"
        detail="Cluster GPU caches are still syncing. GPU classes will appear automatically once inventory is ready."
      />
    )
  }
  if (coverageIncomplete) {
    return (
      <ScreenEmptyState
        icon={Cpu}
        title="Could not verify GPU inventory"
        detail="No GPUs were found in what Radar can read, but visibility into one or more GPU sources (Nodes, Pods, DRA, or Kueue) is limited with your current permissions or scope."
      />
    )
  }
  if (unresolvedDemand) {
    return (
      <ScreenEmptyState
        icon={Cpu}
        title="Could not verify GPU inventory"
        detail="No confirmed GPU nodes or allocations were found yet, but active Pods or waiting Kueue Workloads reference unresolved DRA claims or DeviceClasses whose device type is pending classification."
      />
    )
  }
  return (
    <ScreenEmptyState
      icon={Cpu}
      title="No GPUs detected"
      detail="Radar shows the GPUs view when a cluster has GPU nodes, active GPU Pods, active Kueue GPU Workloads, or populated GPU DRA devices/claims visible to you."
    />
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
  loading = false,
  pageSize,
  onOffset,
}: {
  offset: number
  count?: number
  total?: number
  hasMore: boolean
  loading?: boolean
  pageSize: number
  onOffset: (offset: number) => void
}) {
  if (offset === 0 && !hasMore) return null
  const prevOffset =
    count === 0 && total !== undefined
      ? Math.max(0, Math.min(offset - pageSize, Math.floor(Math.max(total - 1, 0) / pageSize) * pageSize))
      : Math.max(0, offset - pageSize)
  const nextPending = loading && !hasMore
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
          disabled={!hasMore && !loading}
          aria-disabled={nextPending || undefined}
          onClick={() => {
            if (!loading && hasMore) onOffset(offset + pageSize)
          }}
          className={clsx(
            'btn-secondary px-3 py-1 text-xs font-medium disabled:opacity-40',
            nextPending && 'opacity-40',
          )}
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
    fetchStatus?: 'fetching' | 'paused' | 'idle'
    error: unknown
    refetch: () => unknown
  },
  resetKey = '',
) {
  const [lastError, setLastError] = useState<{ error: unknown; key: string } | null>(null)
  const hasSavedError = lastError !== null && lastError.key === resetKey

  if (query.data) {
    if (lastError !== null) setLastError(null)
  } else if (query.isError) {
    if (!hasSavedError || lastError.error !== query.error) {
      setLastError({ error: query.error, key: resetKey })
    }
  } else if (lastError !== null && (!hasSavedError || (!query.isFetching && query.fetchStatus !== 'paused'))) {
    setLastError(null)
  }

  const paused = !query.data && hasSavedError && query.fetchStatus === 'paused'
  const showError = Boolean(!query.data && (query.isError || (hasSavedError && (query.isFetching || paused))))
  const retrying = Boolean(showError && query.isFetching && !paused)

  return {
    showError,
    error: query.isError ? query.error : hasSavedError ? lastError.error : undefined,
    retrying,
    paused,
    retry: () => {
      void query.refetch()
    },
  }
}

export function LoadErrorState({
  title,
  error,
  fallback,
  retrying = false,
  paused = false,
  onRetry,
}: {
  title: string
  error: unknown
  fallback: string
  retrying?: boolean
  paused?: boolean
  onRetry: () => void
}) {
  const busy = retrying || paused
  const label = paused ? 'Waiting for network…' : retrying ? 'Retrying…' : 'Retry'
  const statusText = paused ? 'Waiting for network…' : retrying ? 'Retrying request…' : ''
  return (
    <ScreenEmptyState
      icon={Cpu}
      title={title}
      detail={error instanceof Error ? error.message : fallback}
      action={
        <>
          <button
            type="button"
            aria-disabled={busy || undefined}
            aria-busy={retrying || undefined}
            onClick={() => {
              if (!busy) onRetry()
            }}
            className={clsx('btn-brand mt-4 px-4 py-2 text-sm font-medium', busy && 'opacity-50')}
          >
            {label}
          </button>
          <span role="status" className="sr-only">
            {statusText}
          </span>
        </>
      }
    />
  )
}
