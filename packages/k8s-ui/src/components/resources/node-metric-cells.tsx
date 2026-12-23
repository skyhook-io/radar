import type { ReactNode } from 'react'
import type { NodePodSums, TopNodeMetrics } from '../../types'
import { describeNodePodCoverage, formatExactRequestPercent } from '../../utils/node-requests'
import { CertaintyGlyph } from '../facts/certainty'
import { ResourceBar } from '../ui/ResourceBar'
import { WithTooltip } from '../ui/Tooltip'
import type { UsageLabel } from './column-content-width'

/** What is known about the Nodes list's metrics as a whole. */
export interface NodeMetricsState {
  /** Why the metrics were not loaded, when they won't be. */
  unavailable?: string
  /** Absent for a Radar that reports neither requests nor how complete its Pod counts are. */
  sums?: NodePodSums
}

type Requested =
  | { certainty: 'exact'; value: number; note?: undefined }
  /** shown is value rounded down to what the cell displays. */
  | { certainty: 'lower_bound'; value: number; shown: number; note?: string }
  | { certainty: 'unknown'; note: string }

export interface NodeReading {
  /** Undefined when metrics-server has no sample for the node. */
  used?: number
  allocatable: number
  /** Undefined while loading. */
  requested?: Requested
  /** The connected Radar doesn't report requests in this list. */
  olderRadar?: boolean
}

const OLDER_RADAR_NOTE = "This cluster's Radar is too old to report requests in this list. Open a node to see them, or update Radar."

function sumsNote(sums: NodePodSums): string | undefined {
  return sums.certainty === 'exact' ? undefined : describeNodePodCoverage(sums.certainty, sums.podCoverage)
}

const MIB = 1024 ** 2
const GIB = 1024 ** 3

// Memory shows to a tenth of a GiB, or a whole MiB. A lower bound must not round
// up past the sum it stands for.
function floorToShownMemory(bytes: number): number {
  const step = bytes >= GIB ? GIB / 10 : MIB
  return Math.floor(bytes / step) * step
}

export function readNode(m: TopNodeMetrics | undefined, kind: 'cpu' | 'memory', state: NodeMetricsState): NodeReading {
  const allocatable = (kind === 'cpu' ? m?.cpuAllocatable : m?.memoryAllocatable) ?? 0
  const used = (kind === 'cpu' ? m?.cpu : m?.memory) || undefined
  const request = kind === 'cpu' ? m?.cpuRequest : m?.memoryRequest
  const reading: NodeReading = { used, allocatable }
  if (!m) {
    if (state.unavailable) reading.requested = { certainty: 'unknown', note: state.unavailable }
    return reading
  }
  if (!state.sums) {
    return { ...reading, olderRadar: true, requested: { certainty: 'unknown', note: OLDER_RADAR_NOTE } }
  }
  if (state.sums.certainty === 'unknown' || request === undefined) {
    return { ...reading, requested: { certainty: 'unknown', note: sumsNote(state.sums) ?? 'Pods could not be read on this cluster.' } }
  }
  if (state.sums.certainty === 'exact') return { ...reading, requested: { certainty: 'exact', value: request } }
  const shown = kind === 'memory' ? floorToShownMemory(request) : request
  return { ...reading, requested: { certainty: 'lower_bound', value: request, shown, note: sumsNote(state.sums) } }
}

/**
 * Orders nodes by what the requested column shows first: the share of
 * allocatable when it is exact, otherwise the amount. Unknown sorts below zero.
 */
export function nodeRequestedSortValue({ requested, allocatable }: NodeReading): number {
  if (!requested || requested.certainty === 'unknown') return -1
  if (requested.certainty === 'lower_bound') return requested.value
  return allocatable > 0 ? requested.value / allocatable : -1
}

function showsUsageBar({ used, allocatable, olderRadar }: NodeReading): boolean {
  return allocatable > 0 && (used !== undefined || !olderRadar)
}

/** The text NodeUsageCell shows, for measuring its column. */
export function nodeUsageLabel(reading: NodeReading, format: (n: number) => string): UsageLabel | null {
  if (!showsUsageBar(reading)) return null
  const { used, allocatable } = reading
  return {
    used: used === undefined ? '–' : format(used),
    total: format(allocatable),
    percent: used === undefined ? '' : `${Math.round((used / allocatable) * 100)}%`,
  }
}

/** The text NodeRequestedCell shows, for measuring its column. */
export function nodeRequestedLabel({ requested, allocatable }: NodeReading, format: (n: number) => string): UsageLabel | null {
  if (!requested || requested.certainty === 'unknown') return null
  if (requested.certainty === 'lower_bound') return { usage: `≥  ${requested.value > 0 ? format(requested.shown) : 'None in scope'}`, tag: '' }
  return { usage: formatExactRequestPercent(requested.value, allocatable) ?? '', tag: format(requested.value) }
}

function Missing() {
  return <span className="text-sm text-theme-text-tertiary">-</span>
}

export function NodeRequestedCell({ label, reading, format }: { label: string; reading: NodeReading; format: (n: number) => string }) {
  const { requested, allocatable } = reading
  if (!requested) return <Missing />
  if (requested.certainty === 'unknown') return <CertaintyGlyph certainty="unknown" title={`${label} requested: unavailable. ${requested.note}`} />
  if (requested.certainty === 'lower_bound') {
    const amount = requested.value > 0 ? format(requested.shown) : undefined
    return (
      <span className="inline-flex min-w-0 items-center gap-1 text-sm text-theme-text-secondary">
        <CertaintyGlyph
          certainty="lower_bound"
          title={`${label} requested: ${amount ? `at least ${amount}` : 'none observed in scope'}. ${requested.note ?? ''}`}
        />
        <span className={amount ? 'font-mono tabular-nums' : 'truncate'}>{amount ?? 'None in scope'}</span>
      </span>
    )
  }
  const percent = formatExactRequestPercent(requested.value, allocatable)
  return (
    <WithTooltip tip={`${format(requested.value)} requested${percent ? ` of ${format(allocatable)} allocatable` : ''}`}>
      <span className="inline-flex min-w-0 items-baseline gap-1.5 font-mono tabular-nums">
        {percent && <span className="text-sm text-theme-text-secondary">{percent}</span>}
        <span className="text-[10px] text-theme-text-tertiary">{format(requested.value)}</span>
      </span>
    </WithTooltip>
  )
}

function TooltipRow({ name, children }: { name: string; children: ReactNode }) {
  return (
    <div className="flex items-baseline justify-between gap-4">
      <span className="text-theme-text-tertiary">{name}</span>
      <span className="font-mono tabular-nums text-theme-text-primary">{children}</span>
    </div>
  )
}

export function NodeUsageCell({ label, reading, format }: { label: string; reading: NodeReading; format: (n: number) => string }) {
  const { used, allocatable, requested, olderRadar } = reading
  if (!showsUsageBar(reading)) {
    return requested?.certainty === 'unknown' && !olderRadar
      ? <CertaintyGlyph certainty="unknown" title={`${label}: unavailable. ${requested.note}`} />
      : <Missing />
  }
  const percent = used === undefined ? undefined : (used / allocatable) * 100
  const exact = requested?.certainty === 'exact' ? requested.value : undefined
  const requestedText = !requested || requested.certainty === 'unknown'
    ? 'Unavailable'
    : requested.certainty === 'lower_bound'
      ? requested.value > 0 ? `at least ${format(requested.shown)}` : 'none in scope'
      : `${format(requested.value)} (${formatExactRequestPercent(requested.value, allocatable)})`
  return (
    <ResourceBar
      used={used === undefined ? '–' : format(used)}
      total={format(allocatable)}
      percent={percent}
      markerPercent={exact === undefined ? undefined : Math.min(100, (exact / allocatable) * 100)}
      tooltip={olderRadar ? undefined : (
        <div className="flex w-56 flex-col gap-1 whitespace-normal py-0.5 text-xs">
          <TooltipRow name={`${label} used`}>{used === undefined ? 'Unavailable' : `${format(used)} (${Math.round(percent!)}%)`}</TooltipRow>
          <TooltipRow name="Requested by Pods">{requestedText}</TooltipRow>
          <TooltipRow name="Allocatable">{format(allocatable)}</TooltipRow>
          {used === undefined && <div className="text-theme-text-tertiary">metrics-server has no reading for this node.</div>}
          {requested?.note && <div className="text-theme-text-tertiary">{requested.note}</div>}
        </div>
      )}
    />
  )
}

export function NodePodsCell({ count, max, state }: { count: number | undefined; max: number | undefined; state: NodeMetricsState }) {
  const note = state.unavailable ?? (state.sums && sumsNote(state.sums))
  if (count === undefined) {
    // Under any other certainty the node is only newer than the last answer.
    return state.unavailable || state.sums?.certainty === 'unknown' ? <CertaintyGlyph certainty="unknown" title={`Pods: unavailable. ${note}`} /> : <Missing />
  }
  const total = max !== undefined && Number.isFinite(max) && max > 0 ? max : undefined
  if (state.sums?.certainty === 'lower_bound') {
    return (
      <span className="inline-flex min-w-0 items-center gap-1 font-mono text-xs tabular-nums text-theme-text-secondary">
        <CertaintyGlyph certainty="lower_bound" title={`Pods: ${count > 0 ? `at least ${count}` : 'none observed in scope'}. ${note ?? ''}`} />
        {count > 0 ? <span>{count}{total !== undefined && ` / ${total}`}</span> : <span className="truncate font-sans">None in scope</span>}
      </span>
    )
  }
  if (total === undefined) return <span className="font-mono text-sm text-theme-text-tertiary">{count}</span>
  return <ResourceBar used={String(count)} total={String(total)} percent={(count / total) * 100} colorScheme="count" />
}
