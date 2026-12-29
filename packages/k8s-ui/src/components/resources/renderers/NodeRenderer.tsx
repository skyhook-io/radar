import { Server, HardDrive, Globe, Activity, ExternalLink, Gauge, AlertTriangle } from 'lucide-react'
import { clsx } from 'clsx'
import { Section, PropertyList, Property, ConditionsSection, AlertBanner } from '../../ui/drawer-components'
import { Disclosure } from '../../ui/Disclosure'
import { Badge } from '../../ui/Badge'
import { CertaintyGlyph, type Certainty } from '../../facts/certainty'
import { MetricsChart } from '../../ui/MetricsChart'
import { ResourceBar } from '../../ui/ResourceBar'
import { WithTooltip } from '../../ui/Tooltip'
import {
  formatCPUString,
  formatMemoryString,
  formatRelativeAgeTime,
  parseCPUToNanocores,
  parseMemoryToBytes,
  parseQuantity,
  parseQuantityToNumber,
} from '../../../utils/format'
import {
  getAcceleratorKindLabel,
  getAcceleratorSharingLabel,
  getExtendedCapacityRows,
  isAcceleratorCountKey,
  type ExtendedCapacityRow,
} from '../../../utils/extended-resources'
import { getNodeLifecycle } from '../../../utils/node-lifecycle'
import { pluralize } from '../../../utils/pluralize'
import { describeNodePodCoverage, formatExactRequestPercent } from '../../../utils/node-requests'
import type { DrainPlan } from '../../shared/DrainPlanDialog'
import type { MetricsDataPoint, NodeAllocatedResources } from '../../../types/core'
import type { RadarUpgradeRequirement } from '../../../types/fetch-error'
import { MetricsUnavailableNotice } from './MetricsUnavailableNotice'
import { NoneVisible } from '../node-metric-cells'
import { NodeGPUTelemetryStrip, type GPUTelemetryInput, type NodeGPUAdvisoryInput } from '../GPUTelemetryStrip'

function trimTrailingPeriods(value: string): string {
  let end = value.length
  while (end > 0 && value.charCodeAt(end - 1) === 46) {
    end--
  }
  return end === value.length ? value : value.slice(0, end)
}

interface NodeRendererProps {
  data: any
  relationships?: { pods?: any[] }
  expanded?: boolean
  onViewPods?: () => void
  metrics?: { usage?: { cpu: string; memory: string }; timestamp?: string }
  metricsHistory?: { dataPoints?: MetricsDataPoint[]; collectionError?: string; metricsUnavailableReason?: string; metricsUnavailableDiagnosis?: string }
  metricsUnavailable?: boolean
  hideMetricsServer?: boolean
  allocated?: NodeAllocatedResources
  allocatedLoading?: boolean
  allocatedUnavailable?: boolean
  allocatedError?: string
  allocatedUnsupported?: boolean
  allocatedUpgrade?: RadarUpgradeRequirement
  /** Show summed Pod limits under requests; leave off for a Radar that doesn't report them. */
  showLimits?: boolean
  removalPlan?: DrainPlan
  removalPlanLoading?: boolean
  removalPlanError?: string
  /** Measured DCGM readings; omit to hide the section (no GPUs, or an older Radar). */
  gpuTelemetry?: GPUTelemetryInput
  /** The GPU efficiency advisory per device; omit while the operator has it off. */
  gpuAdvisory?: NodeGPUAdvisoryInput
}

// NVSentinel's fault quarantine records a cordon it applied with
// quarantineHealthEventIsCordoned, and one that was already there with
// quarantineHealthEventCordonPreExisting (which it leaves in place on
// recovery). An empty or "[]" quarantineHealthEvent means no quarantine. Its
// cordon-by label is not used: the prefix is configurable and the label may
// outlive an uncordon.
function cordonedByNVSentinel(annotations: Record<string, string>): boolean {
  const quarantine = (annotations.quarantineHealthEvent ?? '').trim()
  return quarantine !== '' && quarantine !== '[]' &&
    annotations.quarantineHealthEventIsCordoned === 'True' &&
    annotations.quarantineHealthEventCordonPreExisting === undefined
}

const UNKNOWN_STRIPE_STYLE = {
  backgroundImage:
    'repeating-linear-gradient(-45deg, transparent, transparent 3px, var(--border-light) 3px, var(--border-light) 5px)',
} as const

// Helper to handle undefined values
function formatMemory(value: string | undefined): string {
  if (!value) return '-'
  return formatMemoryString(value)
}

// Format storage values the same way as memory
function formatStorage(value: string | undefined): string {
  return formatMemory(value)
}

function upgradeNoteText(upgrade?: RadarUpgradeRequirement): string {
  if (upgrade?.minimumVersion) {
    return `Node allocated resources need Radar ${upgrade.minimumVersion} or newer.`
  }
  return 'Node allocated resources need a newer Radar.'
}

function DeviceMeter({
  label,
  allocatable,
  requested,
  certainty,
  isShared,
  unsupported,
  unavailable,
}: {
  label: string
  allocatable: number
  requested: number
  certainty: Certainty | undefined
  isShared: boolean
  unsupported: boolean
  unavailable: boolean
}) {
  if (!Number.isFinite(allocatable) || allocatable <= 0) return null

  const clampedRequested = Math.max(0, Math.min(requested, allocatable))
  const discrete = !isShared && Number.isInteger(allocatable) && allocatable <= 16

  if (discrete) {
    const requestedSlots = certainty === 'exact' || certainty === 'lower_bound'
      ? Math.round(clampedRequested)
      : 0
    const unknownSlots = allocatable - requestedSlots
    const ariaLabel = unsupported
      ? `${label}: needs newer Radar to show requested count of ${allocatable}`
      : unavailable
        ? `${label}: requested count unavailable of ${allocatable}`
        : certainty === 'exact'
          ? `${label}: ${requested} of ${allocatable} requested`
          : certainty === 'lower_bound'
            ? unknownSlots > 0
              ? `${label}: at least ${requested} of ${allocatable} requested, ${unknownSlots} unknown`
              : `${label}: at least ${requested} of ${allocatable} requested`
            : `${label}: requested count unknown of ${allocatable}`

    return (
      <div
        role="img"
        aria-label={ariaLabel}
        className="flex gap-1 my-1.5"
      >
        {Array.from({ length: allocatable }, (_, i) => {
          const isRequested = i < requestedSlots
          const isUnknown = unsupported || unavailable || certainty === undefined || certainty === 'unknown' || (certainty === 'lower_bound' && !isRequested)
          return (
            <span
              key={i}
              style={isUnknown && !isRequested ? UNKNOWN_STRIPE_STYLE : undefined}
              className={clsx(
                'h-2 flex-1 rounded-[3px]',
                isRequested
                  ? 'bg-accent'
                  : isUnknown
                    ? 'bg-theme-elevated border border-theme-border-light'
                    : 'bg-theme-elevated border border-theme-border',
              )}
            />
          )
        })}
      </div>
    )
  }

  const reqPct = certainty === 'exact' || certainty === 'lower_bound'
    ? Math.max(0, Math.min(100, (clampedRequested / allocatable) * 100))
    : 0
  const remainderUnknown = unsupported || unavailable || certainty === undefined || certainty === 'unknown' || certainty === 'lower_bound'
  const barAriaLabel = unsupported
    ? `${label}: needs newer Radar to show requested count of ${allocatable}`
    : unavailable
      ? `${label}: requested count unavailable of ${allocatable}`
      : certainty === 'exact'
        ? `${label}: ${requested} of ${allocatable} requested`
        : certainty === 'lower_bound'
          ? `${label}: at least ${requested} of ${allocatable} requested`
          : `${label}: requested count unavailable of ${allocatable}`

  return (
    <div
      role="img"
      aria-label={barAriaLabel}
      className="h-1.5 w-full rounded-full bg-theme-elevated border border-theme-border-subtle overflow-hidden flex my-1.5"
    >
      {reqPct > 0 && (
        <div
          className="h-full bg-accent"
          style={{ width: `${reqPct}%` }}
        />
      )}
      {remainderUnknown && reqPct < 100 && (
        <div
          className="h-full flex-1"
          style={UNKNOWN_STRIPE_STYLE}
        />
      )}
    </div>
  )
}

// Format a CPU/memory lower bound without ever rounding upward (so "≥ X" is
// always mathematically <= the visible sum) and without emitting "<0.01 cores"
// beside "≥". Integer step division avoids IEEE-754 scaling drift (e.g. 0.29 * 100 = 28.999999999999996).
function formatLowerBoundCPU(raw: string): string {
  const nanocores = parseCPUToNanocores(raw)
  if (!Number.isFinite(nanocores) || nanocores <= 0) return '0 cores'
  if (nanocores >= 1_000_000_000) {
    const tenths = Math.floor(nanocores / 100_000_000)
    const formatted = tenths % 10 === 0 ? String(tenths / 10) : (tenths / 10).toFixed(1)
    return `${formatted} cores`
  }
  if (nanocores >= 10_000_000) {
    const hundredths = Math.floor(nanocores / 10_000_000)
    return `${(hundredths / 100).toFixed(2)} cores`
  }
  return raw
}

function formatLowerBoundMemory(raw: string): string {
  const bytes = parseMemoryToBytes(raw)
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B'
  const gib = 1024 ** 3
  const mib = 1024 ** 2
  if (bytes >= gib) {
    if (bytes >= 10 * gib) {
      const tenths = bytes <= Number.MAX_SAFE_INTEGER / 10
        ? Math.floor((bytes * 10) / gib)
        : Math.floor((bytes / gib) * 10)
      return `${(tenths / 10).toFixed(1)} GiB`
    }
    const hundredths = bytes <= Number.MAX_SAFE_INTEGER / 100
      ? Math.floor((bytes * 100) / gib)
      : Math.floor((bytes / gib) * 100)
    return `${(hundredths / 100).toFixed(2)} GiB`
  }
  if (bytes >= mib) {
    return `${Math.floor(bytes / mib)} MiB`
  }
  if (bytes >= 1024) {
    return `${Math.floor(bytes / 1024)} KiB`
  }
  return `${Math.floor(bytes)} B`
}

function NodeInUseLabel({ hasAllocatable }: { hasAllocatable: boolean }) {
  const tip = hasAllocatable
    ? 'Live whole-node usage from metrics-server vs. allocatable (includes system daemons).'
    : 'Live whole-node usage from metrics-server (includes system daemons).'
  return (
    <div className="text-[10px] text-theme-text-tertiary">
      <WithTooltip tip={tip}>
        <span
          tabIndex={0}
          role="note"
          aria-label={`In Use: ${tip}`}
          className="cursor-help border-b border-dotted border-theme-text-tertiary focus-visible:outline focus-visible:outline-2 focus-visible:outline-skyhook-500"
        >
          In Use
        </span>
      </WithTooltip>
    </div>
  )
}

function exactRequestMarker(
  allocated: NodeAllocatedResources | undefined,
  resourceKey: 'cpu' | 'memory',
  allocValue: number,
  parseValue: (value: string) => number,
  formatValue: (value: string) => string,
): { markerPercent: number; formatted: string; percentLabel: string } | undefined {
  if (allocated?.certainty !== 'exact' || !(allocValue > 0)) return undefined
  const rawRequested = allocated.requests[resourceKey] ?? '0'
  const reqVal = parseValue(rawRequested)
  if (!Number.isFinite(reqVal) || reqVal <= 0) return undefined
  const percentLabel = formatExactRequestPercent(reqVal, allocValue)
  if (!percentLabel) return undefined
  return {
    markerPercent: Math.min(100, (reqVal / allocValue) * 100),
    formatted: formatValue(rawRequested),
    percentLabel,
  }
}

function NodePodsCapacityCard({
  capacityPods,
  allocatablePods,
  observedPods,
  allocated,
  allocatedLoading,
  allocatedUnavailable,
  allocatedError,
  allocatedUnsupported,
}: {
  capacityPods?: string
  allocatablePods?: string
  observedPods?: number
  allocated?: NodeAllocatedResources
  allocatedLoading?: boolean
  allocatedUnavailable?: boolean
  allocatedError?: string
  allocatedUnsupported?: boolean
}) {
  const podsCapNum = capacityPods !== undefined ? parseQuantity(capacityPods) : null
  const podsCapFmt = podsCapNum !== null ? String(podsCapNum) : (capacityPods ?? '-')
  const podsAllocNum = allocatablePods !== undefined ? parseQuantity(allocatablePods) : null
  const podsAllocFmt = podsAllocNum !== null ? String(podsAllocNum) : (allocatablePods ?? '-')

  const errorTitle = allocatedError
    ? `Pod requests unavailable: ${allocatedError}`
    : 'Pod requests unavailable — failed to load scheduled requests.'

  let body: React.ReactNode
  if (allocatedUnsupported || (!allocated && !allocatedLoading && !allocatedUnavailable)) {
    body = (
      <div>
        <div className="text-sm font-semibold text-theme-text-primary tabular-nums">
          {observedPods !== undefined ? observedPods : '-'}
          <span className="text-xs font-normal text-theme-text-tertiary"> / {podsAllocFmt} alloc</span>
        </div>
        <div className="text-[11px] text-theme-text-tertiary">observed in scope</div>
      </div>
    )
  } else if (allocatedLoading && !allocated && !allocatedUnavailable) {
    body = (
      <div>
        <div className="text-sm font-semibold text-theme-text-primary tabular-nums">
          <span className="font-mono text-theme-text-tertiary">
            <span aria-hidden="true">–</span>
            <span className="sr-only">Pods scheduled: loading</span>
          </span>
          <span className="text-xs font-normal text-theme-text-tertiary"> / {podsAllocFmt} alloc</span>
        </div>
        <div className="text-[11px] text-theme-text-tertiary">scheduled</div>
      </div>
    )
  } else if (allocatedUnavailable || !allocated || allocated.certainty === 'unknown') {
    const coverageDetail = allocated && allocated.certainty !== 'exact'
      ? describeNodePodCoverage(allocated.certainty, allocated.podCoverage)
      : undefined
    const unavailableTitle = allocatedUnavailable ? errorTitle : coverageDetail
    body = (
      <div>
        <div className="inline-flex items-center gap-1 text-sm font-semibold text-theme-text-secondary tabular-nums">
          <CertaintyGlyph certainty="unknown" title={unavailableTitle} />
          <span>Unavailable</span>
        </div>
        <div className="text-[11px] text-theme-text-tertiary">{podsAllocFmt} alloc</div>
      </div>
    )
  } else if (allocated.certainty === 'lower_bound') {
    const rawPods = allocated.requests.pods
    const podsNum = rawPods !== undefined ? parseQuantityToNumber(rawPods) : 0
    const coverageDetail = describeNodePodCoverage(allocated.certainty, allocated.podCoverage)
    if (!Number.isFinite(podsNum) || podsNum <= 0) {
      body = (
        <div>
          <NoneVisible of="Pods scheduled" note={coverageDetail} />
          <div className="text-[11px] text-theme-text-tertiary">{podsAllocFmt} alloc</div>
        </div>
      )
    } else {
      const lowerBoundTitle = `Pods scheduled: at least ${podsNum}. ${coverageDetail}`
      body = (
        <div>
          <div className="inline-flex items-center gap-1 text-sm font-semibold text-theme-text-primary tabular-nums">
            <CertaintyGlyph certainty="lower_bound" title={lowerBoundTitle} />
            <span>
              {podsNum}
              <span className="text-xs font-normal text-theme-text-tertiary"> / {podsAllocFmt} alloc</span>
            </span>
          </div>
          <div className="text-[11px] text-theme-text-tertiary">visible in scope</div>
        </div>
      )
    }
  } else {
    const rawPods = allocated.requests.pods
    const podsNum = rawPods !== undefined ? parseQuantityToNumber(rawPods) : 0
    const podsPct = podsAllocNum !== null && podsAllocNum > 0
      ? formatExactRequestPercent(podsNum, podsAllocNum)
      : null
    const pctPart = podsPct !== null ? ` · ${podsPct} of allocatable` : ''
    const exactTitle = `Scheduled non-terminal Pods${pctPart}`
    const exactAriaLabel = `Pods scheduled: ${podsNum}${podsAllocNum !== null ? ` of ${podsAllocFmt}` : ''} (${exactTitle})`
    body = (
      <div>
        <WithTooltip tip={exactTitle}>
          <span
            tabIndex={0}
            role="note"
            aria-label={exactAriaLabel}
            className="inline-block cursor-help rounded text-sm font-semibold text-theme-text-primary tabular-nums focus-visible:outline focus-visible:outline-2 focus-visible:outline-skyhook-500"
          >
            {podsNum}
            <span className="text-xs font-normal text-theme-text-tertiary"> / {podsAllocFmt} alloc</span>
          </span>
        </WithTooltip>
        <div className="text-[11px] text-theme-text-tertiary tabular-nums">
          {podsPct !== null ? `scheduled · ${podsPct}` : 'scheduled'}
        </div>
      </div>
    )
  }

  return (
    <div className="card-inner flex flex-col justify-between gap-2 min-w-0">
      <div className="flex items-center justify-between gap-1">
        <span className="text-[11px] font-semibold uppercase tracking-wide text-theme-text-tertiary">Pods</span>
        <span className="text-[11px] text-theme-text-tertiary tabular-nums">cap {podsCapFmt}</span>
      </div>
      {body}
    </div>
  )
}

function NodeCapacityRequestedRow({
  allocated,
  allocatedLoading,
  allocatedUnavailable,
  allocatedError,
  allocatedUnsupported,
  resourceKey,
  allocValue,
  parseValue,
  formatValue,
  formatLowerBound,
}: {
  allocated?: NodeAllocatedResources
  allocatedLoading?: boolean
  allocatedUnavailable?: boolean
  allocatedError?: string
  allocatedUnsupported?: boolean
  resourceKey: 'cpu' | 'memory' | 'ephemeral-storage'
  allocValue: number
  parseValue: (value: string) => number
  formatValue: (value: string) => string
  formatLowerBound: (value: string) => string
}) {
  // Omit cleanly on older Radar servers (allocatedUnsupported), or when the
  // caller did not supply allocated state at all.
  if (allocatedUnsupported || (!allocated && !allocatedUnavailable && !allocatedLoading)) return null

  const resourceLabel =
    resourceKey === 'cpu'
      ? 'CPU'
      : resourceKey === 'memory'
        ? 'Memory'
        : 'Ephemeral storage'
  const errorTitle = allocatedError
    ? `Pod requests unavailable: ${allocatedError}`
    : 'Pod requests unavailable — failed to load scheduled requests.'
  const coverageDetail = allocated && allocated.certainty !== 'exact'
    ? describeNodePodCoverage(allocated.certainty, allocated.podCoverage)
    : undefined

  let valueNode: React.ReactNode
  if (allocatedLoading && !allocated && !allocatedUnavailable) {
    valueNode = (
      <span className="font-mono font-medium text-theme-text-tertiary tabular-nums">
        <span aria-hidden="true">–</span>
        <span className="sr-only">{resourceLabel} requested: loading</span>
      </span>
    )
  } else if (allocatedUnavailable || !allocated || allocated.certainty === 'unknown') {
    const unavailableTitle = allocatedUnavailable ? errorTitle : coverageDetail
    valueNode = (
      <span className="inline-flex items-center gap-1 text-theme-text-secondary">
        <CertaintyGlyph certainty="unknown" title={unavailableTitle} />
        <span>Unavailable</span>
      </span>
    )
  } else if (allocated.certainty === 'lower_bound') {
    const rawRequested = allocated.requests[resourceKey] ?? '0'
    const reqVal = parseValue(rawRequested)
    if (!Number.isFinite(reqVal) || reqVal <= 0) {
      valueNode = <NoneVisible of={`${resourceLabel} requested`} note={coverageDetail} />
    } else {
      const lowerFmt = formatLowerBound(rawRequested)
      const lowerBoundTitle = coverageDetail
        ? `${resourceLabel} requested: at least ${lowerFmt}. ${coverageDetail}`
        : `${resourceLabel} requested: at least ${lowerFmt}.`
      valueNode = (
        <span className="inline-flex items-center gap-1 font-mono font-medium text-theme-text-primary tabular-nums">
          <CertaintyGlyph certainty="lower_bound" title={lowerBoundTitle} />
          <span>{lowerFmt}</span>
        </span>
      )
    }
  } else {
    const rawRequested = allocated.requests[resourceKey] ?? '0'
    const reqFmt = formatValue(rawRequested)
    const reqVal = parseValue(rawRequested)
    const reqPct = formatExactRequestPercent(reqVal, allocValue)
    const podCount = allocated.requestingPods?.[resourceKey] ?? (reqVal === 0 ? 0 : undefined)
    const pctPart = reqPct !== null ? ` · ${reqPct} of allocatable` : ''
    const podPart = podCount !== undefined ? ` (${pluralize(podCount, 'Pod')})` : ''
    const exactTitle = `Scheduled non-terminal Pod requests${pctPart}${podPart}`
    const exactAriaLabel = `${resourceLabel} requested: ${reqFmt} (${exactTitle})`
    valueNode = (
      <WithTooltip tip={exactTitle}>
        <span
          tabIndex={0}
          role="note"
          aria-label={exactAriaLabel}
          className="cursor-help rounded font-mono font-medium text-theme-text-primary tabular-nums focus-visible:outline focus-visible:outline-2 focus-visible:outline-skyhook-500"
        >
          {reqFmt}
          {reqPct !== null && (
            <span className="font-normal text-theme-text-tertiary"> ({reqPct})</span>
          )}
        </span>
      </WithTooltip>
    )
  }

  return (
    <div className="pt-1.5 border-t border-theme-border-subtle flex flex-wrap items-center justify-between gap-x-2 gap-y-0.5 text-[11px]">
      <span className="text-theme-text-tertiary">Requested</span>
      {valueNode}
    </div>
  )
}

const LIMITS_TIP = 'Summed Pod limits. Limits can exceed allocatable; they are not enforced per node.'

function NodeCapacityLimitsRow({
  allocated,
  allocatedLoading,
  allocatedUnavailable,
  allocatedError,
  resourceKey,
  allocValue,
  parseValue,
  formatValue,
  formatLowerBound,
}: {
  allocated?: NodeAllocatedResources
  allocatedLoading?: boolean
  allocatedUnavailable?: boolean
  allocatedError?: string
  resourceKey: 'cpu' | 'memory'
  allocValue: number
  parseValue: (value: string) => number
  formatValue: (value: string) => string
  formatLowerBound: (value: string) => string
}) {
  if (!allocated && !allocatedUnavailable && !allocatedLoading) return null
  // A payload with requests but no limits comes from a Radar that doesn't sum them.
  if (allocated && allocated.certainty !== 'unknown' && !allocated.limits) return null

  const resourceLabel = resourceKey === 'cpu' ? 'CPU' : 'Memory'
  const coverageDetail = allocated && allocated.certainty !== 'exact'
    ? describeNodePodCoverage(allocated.certainty, allocated.podCoverage)
    : undefined
  const unlimited = allocated?.certainty === 'exact' || allocated?.certainty === 'lower_bound'
    ? allocated.unlimitedPods?.[resourceKey] ?? 0
    : 0
  const caption = unlimited > 0
    ? `${allocated?.certainty === 'lower_bound' ? 'At least ' : ''}${pluralize(unlimited, 'Pod')} ${unlimited === 1 ? 'has' : 'have'} no limit`
    : undefined

  let valueNode: React.ReactNode
  if (allocatedLoading && !allocated && !allocatedUnavailable) {
    valueNode = (
      <span className="font-mono font-medium text-theme-text-tertiary tabular-nums">
        <span aria-hidden="true">–</span>
        <span className="sr-only">{resourceLabel} limits: loading</span>
      </span>
    )
  } else if (allocatedUnavailable || !allocated || allocated.certainty === 'unknown') {
    const unavailableTitle = allocatedUnavailable
      ? (allocatedError ? `Pod limits unavailable: ${allocatedError}` : 'Pod limits unavailable — failed to load scheduled Pods.')
      : coverageDetail
    valueNode = (
      <span className="inline-flex items-center gap-1 text-theme-text-secondary">
        <CertaintyGlyph certainty="unknown" title={unavailableTitle} />
        <span>Unavailable</span>
      </span>
    )
  } else {
    const rawLimits = allocated.limits?.[resourceKey] ?? '0'
    const limVal = parseValue(rawLimits)
    if (allocated.certainty === 'lower_bound') {
      if (!Number.isFinite(limVal) || limVal <= 0) {
        valueNode = <NoneVisible of={`${resourceLabel} limits`} note={coverageDetail} />
      } else {
        const lowerFmt = formatLowerBound(rawLimits)
        valueNode = (
          <span className="inline-flex items-center gap-1 font-mono font-medium text-theme-text-primary tabular-nums">
            <CertaintyGlyph certainty="lower_bound" title={`${resourceLabel} limits: at least ${lowerFmt}. ${LIMITS_TIP}${coverageDetail ? ` ${coverageDetail}` : ''}`} />
            <span>{lowerFmt}</span>
          </span>
        )
      }
    } else {
      const limFmt = formatValue(rawLimits)
      const limPct = formatExactRequestPercent(limVal, allocValue)
      const tip = `${LIMITS_TIP}${limPct !== null ? ` ${limPct} of allocatable.` : ''}`
      valueNode = (
        <WithTooltip tip={tip}>
          <span
            tabIndex={0}
            role="note"
            aria-label={`${resourceLabel} limits: ${limFmt} (${tip})`}
            className="cursor-help rounded font-mono font-medium text-theme-text-primary tabular-nums focus-visible:outline focus-visible:outline-2 focus-visible:outline-skyhook-500"
          >
            {limFmt}
            {limPct !== null && (
              <span className="font-normal text-theme-text-tertiary"> ({limPct})</span>
            )}
          </span>
        </WithTooltip>
      )
    }
  }

  return (
    <div className="text-[11px]">
      <div className="flex flex-wrap items-center justify-between gap-x-2 gap-y-0.5">
        <span className="text-theme-text-tertiary">Limits</span>
        {valueNode}
      </div>
      {caption && <div className="text-right text-theme-text-tertiary">{caption}</div>}
    </div>
  )
}

function AcceleratorCapacityCard({
  row,
  nodeLabels,
  nodeAnnotations,
  allocated,
  allocatedUnavailable,
  allocatedError,
  allocatedUnsupported,
  allocatedUpgrade,
}: {
  row: ExtendedCapacityRow
  nodeLabels: Record<string, string>
  nodeAnnotations: Record<string, string>
  allocated?: NodeAllocatedResources
  allocatedUnavailable?: boolean
  allocatedError?: string
  allocatedUnsupported?: boolean
  allocatedUpgrade?: RadarUpgradeRequirement
}) {
  const kindLabel = getAcceleratorKindLabel(row.key)
  const sharingLabel = getAcceleratorSharingLabel(row.key, nodeLabels, nodeAnnotations)
  // Compute ratio denominator and headroom strictly from actual status.allocatable
  // — never substitute status.capacity, which can include unallocatable devices.
  const allocStr = row.allocatable
  const allocNum = allocStr !== undefined ? parseQuantityToNumber(allocStr) : NaN
  const capNum = row.capacity !== undefined ? parseQuantityToNumber(row.capacity) : NaN
  const notAllocatable = isAcceleratorCountKey(row.key) && Number.isInteger(capNum) && Number.isInteger(allocNum) && capNum > allocNum
    ? capNum - allocNum
    : 0

  const rawRequested = allocated?.certainty === 'exact' || allocated?.certainty === 'lower_bound'
    ? (allocated.requests?.[row.key] ?? '0')
    : undefined
  const reqNum = rawRequested !== undefined ? parseQuantityToNumber(rawRequested) : NaN
  const exactIntMath = Number.isInteger(allocNum) && allocNum > 0 && Number.isInteger(reqNum) && reqNum >= 0 && reqNum <= allocNum
  const remaining = exactIntMath ? allocNum - reqNum : undefined

  const podCount = allocated?.requestingPods?.[row.key] ?? 0
  const coverageDetail = allocated && allocated.certainty !== 'exact'
    ? describeNodePodCoverage(allocated.certainty, allocated.podCoverage, allocated.certainty === 'lower_bound' ? remaining : undefined)
    : undefined

  let sourceCaption: string | undefined
  if (allocatedUnsupported) {
    sourceCaption = upgradeNoteText(allocatedUpgrade)
  } else if (allocatedUnavailable) {
    sourceCaption = allocatedError
      ? `Pod requests unavailable: ${allocatedError}`
      : 'Pod requests unavailable — failed to load scheduled requests.'
  } else if (allocated?.certainty === 'exact') {
    sourceCaption = `from Pod requests · ${pluralize(podCount, 'Pod')}`
  } else if (allocated?.certainty === 'lower_bound') {
    sourceCaption = `from visible Pod requests · ≥${pluralize(podCount, 'Pod')}`
  }

  return (
    <div className="card-inner">
      <div className="flex flex-wrap items-center justify-between gap-1.5 mb-1">
        <span className="font-mono text-xs font-medium text-theme-text-primary break-all">{row.key}</span>
        {(kindLabel || sharingLabel) && (
          <div className="flex flex-wrap items-center gap-1">
            {kindLabel && <Badge tone="structural" size="sm">{kindLabel}</Badge>}
            {sharingLabel && <Badge tone="note" size="sm">{sharingLabel}</Badge>}
          </div>
        )}
      </div>

      <div className="flex items-baseline justify-between gap-2 text-xs">
        <span className="text-theme-text-tertiary">Requested</span>
        {allocatedUnsupported ? (
          <Badge tone="note" size="sm" title={upgradeNoteText(allocatedUpgrade)}>
            Needs newer Radar
          </Badge>
        ) : allocatedUnavailable ? (
          <span className="inline-flex items-center gap-1 text-theme-text-secondary font-medium tabular-nums">
            <CertaintyGlyph certainty="unknown" title={sourceCaption} />
            <span>Unavailable</span>
          </span>
        ) : !allocated ? (
          <span className="text-theme-text-primary font-medium tabular-nums">
            {allocStr ? `– of ${allocStr}` : '–'}
          </span>
        ) : allocated.certainty === 'unknown' ? (
          <span className="inline-flex items-center gap-1 text-theme-text-primary font-medium tabular-nums">
            <CertaintyGlyph certainty="unknown" title={coverageDetail} />
            <span>{allocStr ? `of ${allocStr}` : '–'}</span>
          </span>
        ) : allocated.certainty === 'lower_bound' ? (
          <span className="inline-flex items-center gap-1 text-theme-text-primary font-medium tabular-nums">
            <CertaintyGlyph certainty="lower_bound" title={coverageDetail} />
            <span>{allocStr ? `${rawRequested} of ${allocStr}` : rawRequested}</span>
          </span>
        ) : (
          <span className="inline-flex items-baseline gap-1.5 tabular-nums">
            <span className="text-theme-text-primary font-medium">
              {allocStr ? `${rawRequested} of ${allocStr}` : rawRequested}
            </span>
            {remaining !== undefined && remaining > 0 && (
              <span className="text-theme-text-tertiary">· {remaining} uncommitted</span>
            )}
          </span>
        )}
      </div>

      <DeviceMeter
        label={row.key}
        allocatable={allocNum}
        requested={reqNum}
        certainty={allocated?.certainty}
        isShared={Boolean(sharingLabel)}
        unsupported={Boolean(allocatedUnsupported)}
        unavailable={Boolean(allocatedUnavailable)}
      />

      <div className="space-y-0.5 text-xs">
        <div className="flex items-baseline justify-between gap-2">
          <span className="text-theme-text-tertiary">Capacity</span>
          <span className="text-theme-text-primary tabular-nums">{row.capacity ?? '-'}</span>
        </div>
        <div className="flex items-baseline justify-between gap-2">
          <span className="text-theme-text-tertiary">Allocatable</span>
          <span className="tabular-nums">
            <span className="text-theme-text-primary">{row.allocatable ?? '-'}</span>
            {notAllocatable > 0 && <span className="text-theme-text-tertiary"> · {notAllocatable} of {capNum} not allocatable</span>}
          </span>
        </div>
      </div>

      {sourceCaption && (
        <div className="mt-1.5 text-[11px] text-theme-text-tertiary">
          {sourceCaption}
        </div>
      )}
      {coverageDetail && (
        <div className="mt-0.5 text-[11px] text-theme-text-tertiary">
          {coverageDetail}
        </div>
      )}
    </div>
  )
}

// Extract genuine problems from node status. Cordoned (unschedulable) is
// deliberately NOT included here — it's an intentional operator action
// (cordon/drain), surfaced separately as a calm advisory, not a red error.
function getNodeProblems(data: any, lifecycle: ReturnType<typeof getNodeLifecycle>): string[] {
  const problems: string[] = []
  const conditions = data.status?.conditions || []

  for (const cond of conditions) {
    // NotReady is a problem when status is not True
    if (cond.type === 'Ready' && lifecycle.readinessFailed) {
      problems.push(`Node is NotReady${cond.message ? ': ' + cond.message : ''}`)
    }

    // These conditions are problems when True
    if (cond.status === 'True' && lifecycle.problems.includes(cond.type)) {
      if (cond.type === 'DiskPressure') {
        problems.push(`Disk pressure${cond.message ? ': ' + cond.message : ''}`)
      }
      if (cond.type === 'MemoryPressure') {
        problems.push(`Memory pressure${cond.message ? ': ' + cond.message : ''}`)
      }
      if (cond.type === 'PIDPressure') {
        problems.push(`PID pressure${cond.message ? ': ' + cond.message : ''}`)
      }
      if (cond.type === 'NetworkUnavailable') {
        problems.push(`Network unavailable${cond.message ? ': ' + cond.message : ''}`)
      }
    }
  }

  return problems
}

export function NodeRenderer({
  data,
  relationships,
  expanded,
  onViewPods,
  metrics,
  metricsHistory,
  metricsUnavailable,
  hideMetricsServer,
  allocated,
  allocatedLoading,
  allocatedUnavailable,
  allocatedError,
  allocatedUnsupported,
  allocatedUpgrade,
  showLimits,
  removalPlan,
  removalPlanLoading,
  removalPlanError,
  gpuTelemetry,
  gpuAdvisory,
}: NodeRendererProps) {
  const status = data.status || {}
  const spec = data.spec || {}
  const metadata = data.metadata || {}
  const labels = metadata.labels || {}
  const annotations = metadata.annotations || {}
  const nodeInfo = status.nodeInfo || {}
  const capacity = status.capacity || {}
  const allocatable = status.allocatable || {}
  const addresses = status.addresses || []
  const taints = spec.taints || []

  // Check for problems
  const lifecycle = getNodeLifecycle(data)
  const problems = getNodeProblems(data, lifecycle)
  const hasProblems = problems.length > 0
  const isCordoned = !!spec.unschedulable
  const activeRemoval = lifecycle.removing && !lifecycle.pending
  const nodeConditions: any[] = status.conditions || []
  const drainInProgressCond = nodeConditions.find((c: any) => c.type === 'DrainInProgress' && c.status === 'True')
  const drainedCond = nodeConditions.find((c: any) => c.type === 'Drained' && c.status === 'True')
  const drainFailedCond = nodeConditions.find((c: any) => c.type === 'DrainInProgress' && c.status === 'False' && c.reason === 'KubectlDrainFailed')
  const quarantinedByNVSentinel = cordonedByNVSentinel(annotations)
  const currentPlan = !removalPlanError && removalPlan?.node === metadata.name ? removalPlan : undefined
  const possibleBlockers = currentPlan?.pods.filter(pod => pod.outcome === 'may-block') ?? []
  const terminatingPods = currentPlan?.pods.filter(pod => pod.terminating).length
  const terminationKnown = currentPlan?.pods.every(pod => pod.terminating !== undefined)
  const showMetricsUnavailable = !!metricsUnavailable && !metricsHistory?.collectionError
  const hasMetricsHistory = !!metricsHistory?.dataPoints?.length
  const currentMetrics = metricsUnavailable ? undefined : metrics

  // Bind scheduled-requests data to both node name and UID so recreated nodes
  // or quick drawer switches never display stale counts.
  const nodeUidMatches = !metadata.uid || allocated?.nodeUid === metadata.uid
  const currentAllocated = !allocatedUnavailable && !allocatedUnsupported && allocated?.node === metadata.name && nodeUidMatches
    ? allocated
    : undefined
  const allocatedRefreshing = Boolean(allocatedLoading) || (Boolean(allocated) && !currentAllocated && !allocatedUnavailable && !allocatedUnsupported)

  // Extract platform info from labels
  const instanceType = labels['node.kubernetes.io/instance-type']
  const zone = labels['topology.kubernetes.io/zone']
  const region = labels['topology.kubernetes.io/region']
  const nodePool = labels['cloud.google.com/gke-nodepool'] || labels['eks.amazonaws.com/nodegroup']
  const machineFamily = labels['cloud.google.com/machine-family']

  const cpuUsedRaw = currentMetrics?.usage?.cpu
  const cpuUsedFmt = cpuUsedRaw ? formatCPUString(cpuUsedRaw) : undefined
  const cpuAllocFmt = allocatable.cpu ? formatCPUString(allocatable.cpu) : '-'
  const cpuCapFmt = capacity.cpu ? formatCPUString(capacity.cpu) : '-'
  const cpuAllocNano = allocatable.cpu ? parseCPUToNanocores(allocatable.cpu) : 0
  const cpuPct = cpuUsedRaw && cpuAllocNano > 0 ? (parseCPUToNanocores(cpuUsedRaw) / cpuAllocNano) * 100 : null

  const memUsedRaw = currentMetrics?.usage?.memory
  const memUsedFmt = memUsedRaw ? formatMemory(memUsedRaw) : undefined
  const memAllocFmt = formatMemory(allocatable.memory)
  const memCapFmt = formatMemory(capacity.memory)
  const memAllocBytes = allocatable.memory ? parseMemoryToBytes(allocatable.memory) : 0
  const memPct = memUsedRaw && memAllocBytes > 0 ? (parseMemoryToBytes(memUsedRaw) / memAllocBytes) * 100 : null

  const storageAllocBytes = allocatable['ephemeral-storage'] ? parseMemoryToBytes(allocatable['ephemeral-storage']) : 0
  const cpuReqMarker = exactRequestMarker(currentAllocated, 'cpu', cpuAllocNano, parseCPUToNanocores, formatCPUString)
  const memReqMarker = exactRequestMarker(currentAllocated, 'memory', memAllocBytes, parseMemoryToBytes, formatMemoryString)

  const observedPods = relationships?.pods?.length
  const extendedRows = getExtendedCapacityRows(capacity, allocatable)
  const acceleratorRows = extendedRows.filter((r) => r.isAccelerator)
  const otherExtendedRows = extendedRows.filter((r) => !r.isAccelerator)

  const infoItems = [
    instanceType ? { label: 'Instance', value: instanceType } : null,
    zone ? { label: 'Zone', value: zone } : null,
    region ? { label: 'Region', value: region } : null,
    nodePool ? { label: 'Node Pool', value: nodePool } : null,
    machineFamily ? { label: 'Family', value: machineFamily } : null,
    nodeInfo.osImage ? { label: 'OS', value: nodeInfo.osImage } : null,
    nodeInfo.architecture ? { label: 'Arch', value: nodeInfo.architecture } : null,
    nodeInfo.kubeletVersion ? { label: 'Kubelet', value: nodeInfo.kubeletVersion } : null,
    nodeInfo.containerRuntimeVersion ? { label: 'Runtime', value: nodeInfo.containerRuntimeVersion } : null,
    nodeInfo.kernelVersion ? { label: 'Kernel', value: nodeInfo.kernelVersion } : null,
    nodeInfo.kubeProxyVersion ? { label: 'Kube-Proxy', value: nodeInfo.kubeProxyVersion } : null,
  ].filter((item): item is { label: string; value: string } => item !== null)

  return (
    <div className="@container/node-detail min-w-0 space-y-4">
      {/* Problems alert - shown at top when there are genuine issues */}
      {hasProblems && (
        <AlertBanner variant={lifecycle.level === 'unhealthy' ? 'error' : 'warning'} title="Issues Detected" items={problems} />
      )}

      {lifecycle.pending && (
        <AlertBanner
          variant={lifecycle.level === 'unhealthy' ? 'error' : 'warning'}
          title={lifecycle.label}
          message={lifecycle.pending === 'replacement'
            ? 'Marked for SageMaker HyperPod replacement (runs only when automatic node recovery is enabled). Replacement destroys its local volumes and may not evict pods first—drain the node to stop workloads cleanly.'
            : 'Marked for a SageMaker HyperPod reboot (runs only when automatic node recovery is enabled). The node comes back afterwards, but running pods will be interrupted.'}
        />
      )}

      {activeRemoval ? (
        <AlertBanner
          variant={lifecycle.level === 'unhealthy' ? 'error' : lifecycle.level === 'degraded' ? 'warning' : 'info'}
          title={lifecycle.delayed ? `${lifecycle.label} — taking longer than expected` : lifecycle.label}
          message={lifecycle.delayed
            ? 'Check remaining pods, disruption budgets, and controller events. Do not uncordon during removal.'
            : 'This node is being removed; check remaining pods below.'}
        >
          <div className="mt-2 space-y-2 text-xs">
            <p>{lifecycle.startedAt !== undefined ? `Marked for removal ${formatRelativeAgeTime(new Date(lifecycle.startedAt).toISOString())}.` : 'Removal start time is not reported.'}</p>
            {removalPlanLoading && <p>Checking remaining pods and disruption budgets…</p>}
            {removalPlanError && <p>Drain details unavailable: {removalPlanError}</p>}
            {!removalPlanLoading && !removalPlanError && !currentPlan && <p>Pod and disruption-budget checks are not available from this host.</p>}
            {currentPlan && (
              <>
                <p>{currentPlan.pods.length} pods in the current snapshot · {terminationKnown ? `${terminatingPods} terminating` : 'termination state unavailable from this Radar'} · {currentPlan.summary.skip} skipped by drain estimate (DaemonSet, static, or completed).</p>
                {!currentPlan.pdbsEvaluated && <p>Disruption-budget checks are incomplete: {currentPlan.pdbError}</p>}
                {possibleBlockers.length > 0 && (
                  <div className="rounded border border-amber-500/30 bg-theme-surface px-2.5 py-2 space-y-1">
                    <p className="flex items-center gap-1.5 font-medium text-warning-text">
                      <AlertTriangle className="h-3.5 w-3.5 shrink-0" />
                      Disruption budgets may block removal ({possibleBlockers.length})
                    </p>
                    <ul className="max-h-32 overflow-y-auto list-disc pl-4 space-y-0.5 text-theme-text-secondary">
                      {possibleBlockers.map(pod => (
                        <li key={`${pod.namespace}/${pod.name}`}>{pod.namespace}/{pod.name}: {pod.reason}</li>
                      ))}
                    </ul>
                  </div>
                )}
                <ul className="max-h-48 overflow-y-auto space-y-1">
                  {currentPlan.pods.map(pod => (
                    <li key={`${pod.namespace}/${pod.name}`} className="flex justify-between gap-2">
                      <span className="break-all font-mono">{pod.namespace}/{pod.name}</span>
                      <span className="shrink-0 text-theme-text-secondary">{pod.terminating ? 'Terminating' : pod.outcome === 'may-block' ? 'Budget may block' : pod.outcome === 'skip' ? 'Skipped by drain estimate' : 'Remaining'}</span>
                    </li>
                  ))}
                </ul>
                <Disclosure
                  summary={`Checked ${formatRelativeAgeTime(currentPlan.generatedAt)} · About this estimate`}
                  summaryClassName="text-[11px] text-theme-text-secondary hover:text-theme-text-primary"
                >
                  <div className="mt-1 space-y-1 text-[11px] text-theme-text-secondary">
                    <p>Estimates eviction blockers from current pods and disruption budgets; does not track eviction history.</p>
                    <p>Controllers may also respect <code className="font-mono">karpenter.sh/do-not-disrupt</code> or <code className="font-mono">cluster-autoscaler.kubernetes.io/safe-to-evict=false</code>, which this estimate does not evaluate.</p>
                  </div>
                </Disclosure>
              </>
            )}
          </div>
        </AlertBanner>
      ) : isCordoned && quarantinedByNVSentinel ? (
        <AlertBanner
          variant="warning"
          title="Cordoned by NVSentinel"
          message="Normal scheduling is paused. NVSentinel cordons a node when it finds a fault and normally lifts the cordon once it clears; see conditions below."
        />
      ) : isCordoned ? (
        <AlertBanner
          variant="warning"
          title="Cordoned"
          message="Normal scheduling is paused (who cordoned it is not recorded). Confirm maintenance is finished before uncordoning."
        />
      ) : null}

      {!activeRemoval && isCordoned && (drainInProgressCond || drainedCond || drainFailedCond) && (() => {
        const formatCondTime = (cond: any) =>
          cond?.lastTransitionTime ? `reported ${formatRelativeAgeTime(cond.lastTransitionTime)}` : 'timestamp not reported'
        if (drainInProgressCond) {
          const detail = drainInProgressCond.message ? `${trimTrailingPeriods(drainInProgressCond.message)}. ` : ''
          return (
            <AlertBanner
              variant="info"
              title="Drain condition reported in progress"
              message={`${detail}DrainInProgress=True (${formatCondTime(drainInProgressCond)}). Check remaining pods—an interrupted drain can leave this condition set.`}
            />
          )
        }
        if (drainedCond) {
          return (
            <AlertBanner
              variant="info"
              title="Drain condition reported completed"
              message={`Drained=True (${formatCondTime(drainedCond)}). Check remaining pods before removing this node; uncordoning outside kubectl can leave this set.`}
            />
          )
        }
        return (
          <AlertBanner
            variant="warning"
            title="Last kubectl drain did not finish"
            message={`DrainInProgress=False (${drainFailedCond.reason}, ${formatCondTime(drainFailedCond)}). Check remaining pods, disruption budgets, and events before retrying or uncordoning.`}
          />
        )
      })()}

      <Section title="Capacity" icon={HardDrive} defaultExpanded contentClassName="">
        <div className={clsx('grid gap-2.5', expanded ? 'grid-cols-1 @[380px]/node-detail:grid-cols-2 @[720px]/node-detail:grid-cols-4' : 'grid-cols-2')}>
          {/* CPU */}
          <div className="card-inner flex flex-col justify-between gap-2 min-w-0">
            <div className="space-y-1.5">
              <div className="flex items-center justify-between gap-1">
                <span className="text-[11px] font-semibold uppercase tracking-wide text-theme-text-tertiary">CPU</span>
                <span className="text-[11px] text-theme-text-tertiary tabular-nums">cap {cpuCapFmt}</span>
              </div>
              {cpuPct !== null && cpuUsedFmt ? (
                <div className="space-y-0.5">
                  <NodeInUseLabel hasAllocatable={true} />
                  <ResourceBar
                    used={cpuUsedFmt}
                    total={cpuAllocFmt}
                    percent={cpuPct}
                    markerPercent={cpuReqMarker?.markerPercent}
                    tooltip={cpuReqMarker
                      ? `In Use: ${cpuUsedFmt} / ${cpuAllocFmt} (${Math.round(cpuPct)}%) · Requested: ${cpuReqMarker.formatted} (${cpuReqMarker.percentLabel} of allocatable)`
                      : undefined}
                  />
                </div>
              ) : cpuUsedFmt ? (
                <div className="space-y-0.5">
                  <NodeInUseLabel hasAllocatable={false} />
                  <div className="text-sm font-semibold font-mono text-theme-text-primary tabular-nums">{cpuUsedFmt}</div>
                  <div className="text-[11px] text-theme-text-tertiary">{cpuAllocFmt} alloc</div>
                </div>
              ) : (
                <div>
                  <div className="text-sm font-semibold text-theme-text-primary tabular-nums">{cpuAllocFmt} <span className="text-xs font-normal text-theme-text-tertiary">alloc</span></div>
                  <div className="text-[11px] text-theme-text-tertiary">{showMetricsUnavailable ? 'Usage unavailable' : 'No live usage'}</div>
                </div>
              )}
            </div>
            <div className="space-y-1 empty:hidden">
              <NodeCapacityRequestedRow
                allocated={currentAllocated}
                allocatedLoading={allocatedRefreshing}
                allocatedUnavailable={allocatedUnavailable && !allocatedUnsupported}
                allocatedError={allocatedError}
                allocatedUnsupported={allocatedUnsupported}
                resourceKey="cpu"
                allocValue={cpuAllocNano}
                parseValue={parseCPUToNanocores}
                formatValue={formatCPUString}
                formatLowerBound={formatLowerBoundCPU}
              />
              {showLimits && !allocatedUnsupported && (
                <NodeCapacityLimitsRow
                  allocated={currentAllocated}
                  allocatedLoading={allocatedRefreshing}
                  allocatedUnavailable={allocatedUnavailable}
                  allocatedError={allocatedError}
                  resourceKey="cpu"
                  allocValue={cpuAllocNano}
                  parseValue={parseCPUToNanocores}
                  formatValue={formatCPUString}
                  formatLowerBound={formatLowerBoundCPU}
                />
              )}
            </div>
          </div>

          {/* Memory */}
          <div className="card-inner flex flex-col justify-between gap-2 min-w-0">
            <div className="space-y-1.5">
              <div className="flex items-center justify-between gap-1">
                <span className="text-[11px] font-semibold uppercase tracking-wide text-theme-text-tertiary">Memory</span>
                <span className="text-[11px] text-theme-text-tertiary tabular-nums">cap {memCapFmt}</span>
              </div>
              {memPct !== null && memUsedFmt ? (
                <div className="space-y-0.5">
                  <NodeInUseLabel hasAllocatable={true} />
                  <ResourceBar
                    used={memUsedFmt}
                    total={memAllocFmt}
                    percent={memPct}
                    markerPercent={memReqMarker?.markerPercent}
                    tooltip={memReqMarker
                      ? `In Use: ${memUsedFmt} / ${memAllocFmt} (${Math.round(memPct)}%) · Requested: ${memReqMarker.formatted} (${memReqMarker.percentLabel} of allocatable)`
                      : undefined}
                  />
                </div>
              ) : memUsedFmt ? (
                <div className="space-y-0.5">
                  <NodeInUseLabel hasAllocatable={false} />
                  <div className="text-sm font-semibold font-mono text-theme-text-primary tabular-nums">{memUsedFmt}</div>
                  <div className="text-[11px] text-theme-text-tertiary">{memAllocFmt} alloc</div>
                </div>
              ) : (
                <div>
                  <div className="text-sm font-semibold text-theme-text-primary tabular-nums">{memAllocFmt} <span className="text-xs font-normal text-theme-text-tertiary">alloc</span></div>
                  <div className="text-[11px] text-theme-text-tertiary">{showMetricsUnavailable ? 'Usage unavailable' : 'No live usage'}</div>
                </div>
              )}
            </div>
            <div className="space-y-1 empty:hidden">
              <NodeCapacityRequestedRow
                allocated={currentAllocated}
                allocatedLoading={allocatedRefreshing}
                allocatedUnavailable={allocatedUnavailable && !allocatedUnsupported}
                allocatedError={allocatedError}
                allocatedUnsupported={allocatedUnsupported}
                resourceKey="memory"
                allocValue={memAllocBytes}
                parseValue={parseMemoryToBytes}
                formatValue={formatMemoryString}
                formatLowerBound={formatLowerBoundMemory}
              />
              {showLimits && !allocatedUnsupported && (
                <NodeCapacityLimitsRow
                  allocated={currentAllocated}
                  allocatedLoading={allocatedRefreshing}
                  allocatedUnavailable={allocatedUnavailable}
                  allocatedError={allocatedError}
                  resourceKey="memory"
                  allocValue={memAllocBytes}
                  parseValue={parseMemoryToBytes}
                  formatValue={formatMemoryString}
                  formatLowerBound={formatLowerBoundMemory}
                />
              )}
            </div>
          </div>

          {/* Pods — cluster-wide non-terminal Pod count from /allocated with honest certainty */}
          <NodePodsCapacityCard
            capacityPods={capacity.pods}
            allocatablePods={allocatable.pods}
            observedPods={observedPods}
            allocated={currentAllocated}
            allocatedLoading={allocatedRefreshing}
            allocatedUnavailable={allocatedUnavailable && !allocatedUnsupported}
            allocatedError={allocatedError}
            allocatedUnsupported={allocatedUnsupported}
          />

          {/* Ephemeral Storage — no live usage input here */}
          <div className="card-inner flex flex-col justify-between gap-2 min-w-0">
            <div className="space-y-1.5">
              <div className="flex items-center justify-between gap-1">
                <span className="text-[11px] font-semibold uppercase tracking-wide text-theme-text-tertiary">Storage</span>
                <span className="text-[11px] text-theme-text-tertiary tabular-nums">cap {formatStorage(capacity['ephemeral-storage'])}</span>
              </div>
              <div>
                <div className="text-sm font-semibold text-theme-text-primary tabular-nums">{formatStorage(allocatable['ephemeral-storage'])}</div>
                <div className="text-[11px] text-theme-text-tertiary">ephemeral allocatable</div>
              </div>
            </div>
            <NodeCapacityRequestedRow
              allocated={currentAllocated}
              allocatedLoading={allocatedRefreshing}
              allocatedUnavailable={allocatedUnavailable && !allocatedUnsupported}
              allocatedError={allocatedError}
              allocatedUnsupported={allocatedUnsupported}
              resourceKey="ephemeral-storage"
              allocValue={storageAllocBytes}
              parseValue={parseMemoryToBytes}
              formatValue={formatMemoryString}
              formatLowerBound={formatLowerBoundMemory}
            />
          </div>
        </div>

        {otherExtendedRows.length > 0 && (
          <div className="mt-2.5 flex flex-wrap gap-2">
            {otherExtendedRows.map((row) => (
              <div key={row.key} className="card-inner inline-flex items-center gap-2 py-1.5 px-2.5">
                <span className="font-mono text-xs text-theme-text-secondary">{row.key}</span>
                <span className="text-xs font-semibold text-theme-text-primary tabular-nums">
                  {row.allocatable ?? '-'}{row.capacity && row.capacity !== row.allocatable ? ` / ${row.capacity}` : ''}
                </span>
              </div>
            ))}
          </div>
        )}

        {acceleratorRows.length > 0 && (
          <div className="mt-3 pt-2.5 border-t border-theme-border-subtle space-y-2">
            <div className="text-[11px] font-semibold uppercase tracking-wider text-theme-text-tertiary">
              Accelerators
            </div>
            <div className={clsx('grid gap-2.5', expanded && acceleratorRows.length > 1 ? 'grid-cols-1 @[640px]/node-detail:grid-cols-2' : 'grid-cols-1')}>
              {acceleratorRows.map((row) => (
                <AcceleratorCapacityCard
                  key={row.key}
                  row={row}
                  nodeLabels={labels}
                  nodeAnnotations={annotations}
                  allocated={currentAllocated}
                  allocatedUnavailable={allocatedUnavailable}
                  allocatedError={allocatedError}
                  allocatedUnsupported={allocatedUnsupported}
                  allocatedUpgrade={allocatedUpgrade}
                />
              ))}
            </div>
          </div>
        )}

        {onViewPods && (
          <div className="mt-3 flex items-center">
            <button
              onClick={onViewPods}
              className="inline-flex items-center gap-1.5 px-2.5 py-1 text-xs font-medium text-accent-text bg-accent-muted hover:bg-theme-hover border border-theme-border rounded-md transition-colors"
            >
              <ExternalLink className="w-3 h-3" />
              View Pods
            </button>
          </div>
        )}
      </Section>

      {gpuTelemetry && (
        <Section title="GPU activity" icon={Gauge} defaultExpanded>
          <NodeGPUTelemetryStrip input={gpuTelemetry} advisory={gpuAdvisory} />
        </Section>
      )}

      {/* Compact combined Node & Platform Info */}
      <Section title="Node & Platform" icon={Server} defaultExpanded>
        <div className={clsx('grid gap-x-6 gap-y-2 text-sm', expanded ? 'grid-cols-1 @[580px]/node-detail:grid-cols-2' : 'grid-cols-1')}>
          {infoItems.map((item) => (
            <div key={item.label} className="flex items-baseline gap-2 min-w-0">
              <span className="w-24 shrink-0 text-xs text-theme-text-tertiary">{item.label}</span>
              <span className="min-w-0 flex-1 break-words text-xs font-medium text-theme-text-primary">{item.value}</span>
            </div>
          ))}
        </div>
      </Section>

      {/* Resource Usage (from metrics-server) — hidden when Prometheus has CPU/memory data */}
      {!hideMetricsServer && (currentMetrics?.usage || hasMetricsHistory || metricsHistory?.collectionError || showMetricsUnavailable) && (
        <Section title="Resource Usage" icon={Activity} defaultExpanded contentClassName="">
          {showMetricsUnavailable && (
            <MetricsUnavailableNotice rawError={metricsHistory?.metricsUnavailableReason} diagnosis={metricsHistory?.metricsUnavailableDiagnosis} />
          )}
          {metricsHistory?.collectionError && (
            <div className="mb-3 rounded-lg border border-yellow-500/30 bg-yellow-500/5 px-3 py-2 text-xs text-yellow-400">
              <span className="font-medium">Metrics collection error:</span>{' '}
              <span className="break-all">{metricsHistory.collectionError}</span>
            </div>
          )}
          {hasMetricsHistory && metricsHistory?.dataPoints ? (
            <div className="space-y-4">
              {/* CPU Usage with Chart */}
              <div className="card-inner-lg">
                <div className="text-xs text-theme-text-tertiary mb-1 flex items-center justify-between">
                  <span>CPU</span>
                  <span className="text-theme-text-quaternary">
                    {allocatable.cpu || capacity.cpu || '?'} allocatable
                  </span>
                </div>
                <MetricsChart
                  dataPoints={metricsHistory.dataPoints}
                  type="cpu"
                  height={60}
                  showAxis={true}
                />
              </div>

              {/* Memory Usage with Chart */}
              <div className="card-inner-lg">
                <div className="text-xs text-theme-text-tertiary mb-1 flex items-center justify-between">
                  <span>Memory</span>
                  <span className="text-theme-text-quaternary">
                    {formatMemory(allocatable.memory) || formatMemory(capacity.memory) || '?'} allocatable
                  </span>
                </div>
                <MetricsChart
                  dataPoints={metricsHistory.dataPoints}
                  type="memory"
                  height={60}
                  showAxis={true}
                />
              </div>
            </div>
          ) : showMetricsUnavailable ? null : currentMetrics?.usage ? (
            /* Fallback to simple display if no history yet */
            <div className="space-y-3">
              <div className="card-inner-lg">
                <div className="flex items-center justify-between mb-2">
                  <span className="text-sm font-medium text-theme-text-primary">CPU</span>
                </div>
                <div className="flex items-baseline gap-2">
                  <span className="text-lg font-medium text-blue-400">{formatCPUString(currentMetrics.usage.cpu)}</span>
                  <span className="text-sm text-theme-text-tertiary">
                    / {allocatable.cpu || capacity.cpu || '?'} allocatable
                  </span>
                </div>
              </div>
              <div className="card-inner-lg">
                <div className="flex items-center justify-between mb-2">
                  <span className="text-sm font-medium text-theme-text-primary">Memory</span>
                </div>
                <div className="flex items-baseline gap-2">
                  <span className="text-lg font-medium text-purple-400">{formatMemory(currentMetrics.usage.memory)}</span>
                  <span className="text-sm text-theme-text-tertiary">
                    / {formatMemory(allocatable.memory) || formatMemory(capacity.memory) || '?'} allocatable
                  </span>
                </div>
              </div>
            </div>
          ) : (
            <div className="text-xs text-theme-text-tertiary">Collecting metrics data...</div>
          )}
          {!showMetricsUnavailable && currentMetrics?.timestamp && (
            <div className="mt-2 text-xs text-theme-text-tertiary">
              Last updated: {new Date(currentMetrics.timestamp).toLocaleTimeString()}
            </div>
          )}
        </Section>
      )}

      {/* Addresses */}
      {addresses.length > 0 && (
        <Section title="Addresses" icon={Globe}>
          <PropertyList>
            {addresses.map((addr: any) => (
              <Property key={`${addr.type}-${addr.address}`} label={addr.type} value={addr.address} />
            ))}
          </PropertyList>
        </Section>
      )}

      {/* Taints */}
      {taints.length > 0 && (
        <Section title={`Taints (${taints.length})`} defaultExpanded={taints.length <= 5}>
          <div className="space-y-1">
            {taints.map((taint: any, i: number) => (
              <div key={`${taint.key}-${taint.effect}-${i}`} className="text-sm">
                <span className={clsx(
                  'badge',
                  taint.effect === 'NoSchedule' ? 'status-amber' :
                  taint.effect === 'NoExecute' ? 'status-red' :
                  'status-blue'
                )}>
                  {taint.key}{taint.value ? `=${taint.value}` : ''}:{taint.effect}
                </span>
              </div>
            ))}
          </div>
        </Section>
      )}

      {/* Conditions */}
      <ConditionsSection conditions={status.conditions} getConditionTone={condition => condition.type === 'Ready' && lifecycle.removing && !lifecycle.readinessFailed && condition.status !== 'True' ? 'unknown' : undefined} />
    </div>
  )
}
