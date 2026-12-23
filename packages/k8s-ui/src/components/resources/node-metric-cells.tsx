import type { NodePodSumCoverage, TopNodeMetrics } from '../../types'
import { describeNodePodCoverage, formatExactRequestPercent } from '../../utils/node-requests'
import { CertaintyGlyph, type Certainty } from '../facts/certainty'
import { ResourceBar } from '../ui/ResourceBar'
import { openTooltipOnKeyboardFocusOnly, WithTooltip } from '../ui/Tooltip'
import type { UsageLabel } from './column-content-width'

/** What is known about the Nodes list's metrics as a whole. */
export interface NodeMetricsState {
  /** Why the metrics did not load or, beside metrics, why they are old. */
  failure?: string
  /** Absent for a Radar that reports neither requests nor how complete its Pod counts are. */
  sums?: NodePodSumCoverage
}

type Requested =
  | { certainty: 'exact'; value: number; note?: string }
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

const OLDER_RADAR_NOTE = "This cluster's Radar is too old to report requests in this list. Update Radar to see them."

function sumsNote(sums: NodePodSumCoverage): string | undefined {
  return sums.certainty === 'exact' ? undefined : describeNodePodCoverage(sums.certainty, sums.podCoverage)
}

const joinNotes = (...notes: (string | undefined)[]) => notes.filter(Boolean).join(' ')

const NONE_IN_SCOPE = 'None in scope'
const NO_REQUESTS: TopNodeMetrics = { name: '', cpu: 0, memory: 0, cpuAllocatable: 0, memoryAllocatable: 0, cpuRequest: 0, memoryRequest: 0 }

const KIB = 1024
const MIB = 1024 ** 2
const GIB = 1024 ** 3

// Memory shows to a tenth of a GiB, a whole MiB or, below that, a whole KiB. A
// lower bound must not round up past the sum it stands for.
function floorToShownMemory(bytes: number): number {
  const step = bytes >= GIB ? GIB / 10 : bytes >= MIB ? MIB : KIB
  return Math.floor(bytes / step) * step
}

export function readNode(m: TopNodeMetrics | undefined, kind: 'cpu' | 'memory', state: NodeMetricsState): NodeReading {
  const allocatable = (kind === 'cpu' ? m?.cpuAllocatable : m?.memoryAllocatable) ?? 0
  const used = (kind === 'cpu' ? m?.cpu : m?.memory) || undefined
  const request = kind === 'cpu' ? m?.cpuRequest : m?.memoryRequest
  const reading: NodeReading = { used, allocatable }
  if (!m) {
    if (state.failure) reading.requested = { certainty: 'unknown', note: state.failure }
    return reading
  }
  if (!state.sums) {
    return { ...reading, olderRadar: true, requested: { certainty: 'unknown', note: joinNotes(OLDER_RADAR_NOTE, state.failure) } }
  }
  if (state.sums.certainty === 'unknown' || request === undefined) {
    return { ...reading, requested: { certainty: 'unknown', note: joinNotes(sumsNote(state.sums) ?? 'Pods could not be read on this cluster.', state.failure) } }
  }
  const note = joinNotes(sumsNote(state.sums), state.failure)
  if (state.sums.certainty === 'exact') return { ...reading, requested: { certainty: 'exact', value: request, note } }
  const shown = kind === 'memory' ? floorToShownMemory(request) : request
  return { ...reading, requested: { certainty: 'lower_bound', value: request, shown, note } }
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

/** Orders nodes by the share of allocatable they use. Unknown sorts below zero. */
export function nodeUsageSortValue(reading: NodeReading): number {
  return usagePercent(reading) ?? -1
}

/** Orders nodes by Pod count. Unknown sorts below zero. */
export function nodePodsSortValue(metrics: TopNodeMetrics | undefined): number {
  return metrics?.podCount ?? -1
}

function showsUsageBar({ used, allocatable, olderRadar }: NodeReading): boolean {
  return used !== undefined || (allocatable > 0 && !olderRadar)
}

function usagePercent({ used, allocatable }: NodeReading): number | undefined {
  return used === undefined || allocatable <= 0 ? undefined : (used / allocatable) * 100
}

/** The text NodeUsageCell shows, for measuring its column. */
export function nodeUsageLabel(reading: NodeReading, format: (n: number) => string): UsageLabel | null {
  if (!showsUsageBar(reading)) return null
  const { used, allocatable } = reading
  const percent = usagePercent(reading)
  return {
    used: used === undefined ? '–' : format(used),
    total: format(allocatable),
    percent: percent === undefined ? '' : `${Math.round(percent)}%`,
  }
}

/** The text NodeRequestedCell shows, for measuring its column. */
export function nodeRequestedLabel({ requested, allocatable }: NodeReading, format: (n: number) => string): UsageLabel | null {
  if (!requested || requested.certainty === 'unknown') return null
  if (requested.certainty === 'lower_bound') return { usage: requested.value === 0 ? NONE_IN_SCOPE : `≥  ${format(requested.shown)}`, tag: '' }
  return { usage: formatExactRequestPercent(requested.value, allocatable) ?? '', tag: format(requested.value) }
}

/** Why requests are missing or partial, or all figures old, for a CertaintyGlyph beside a heading. */
export function nodeRequestsMark(state: NodeMetricsState, loaded: boolean): { certainty: Certainty; title: string } | undefined {
  const { requested, olderRadar } = readNode(loaded ? NO_REQUESTS : undefined, 'cpu', state)
  if (!requested?.note) return undefined
  if (state.failure) return { certainty: 'unknown', title: joinNotes(state.failure, olderRadar ? OLDER_RADAR_NOTE : state.sums && sumsNote(state.sums)) }
  return requested.certainty === 'lower_bound'
    ? { certainty: 'lower_bound', title: `These figures are incomplete. ${requested.note}` }
    : { certainty: 'unknown', title: requested.note }
}

function Missing() {
  return <span className="text-sm text-theme-text-tertiary">-</span>
}

export function NoneInScope({ of, note }: { of: string; note?: string }) {
  const title = `${of}: none observed in scope. ${note ?? ''}`
  return (
    <WithTooltip tip={title}>
      <span tabIndex={0} role="note" aria-label={title} onFocus={openTooltipOnKeyboardFocusOnly} className="cursor-help text-xs text-theme-text-tertiary focus-visible:outline focus-visible:outline-2 focus-visible:outline-skyhook-500">{NONE_IN_SCOPE}</span>
    </WithTooltip>
  )
}

export function NodeRequestedCell({ label, reading, format }: { label: string; reading: NodeReading; format: (n: number) => string }) {
  const { requested, allocatable } = reading
  if (!requested) return <Missing />
  if (requested.certainty === 'unknown') return <CertaintyGlyph certainty="unknown" title={`${label} requested: unavailable. ${requested.note}`} />
  if (requested.certainty === 'lower_bound') {
    if (requested.value === 0) return <NoneInScope of={`${label} requested`} note={requested.note} />
    return (
      <span className="inline-flex min-w-0 items-center gap-1 text-sm text-theme-text-secondary">
        <CertaintyGlyph
          certainty="lower_bound"
          title={`${label} requested: at least ${format(requested.shown)}. ${requested.note ?? ''}`}
        />
        <span className="font-mono tabular-nums">{format(requested.shown)}</span>
      </span>
    )
  }
  const percent = formatExactRequestPercent(requested.value, allocatable)
  const title = `${format(requested.value)} requested${percent ? ` of ${format(allocatable)} allocatable` : ''}${requested.note ? `. ${requested.note}` : ''}`
  return (
    <WithTooltip tip={title}>
      <span tabIndex={0} role="note" aria-label={`${label}: ${percent ? `${percent}, ` : ''}${title}`} onFocus={openTooltipOnKeyboardFocusOnly} className="inline-flex min-w-0 items-baseline gap-1.5 font-mono tabular-nums focus-visible:outline focus-visible:outline-2 focus-visible:outline-skyhook-500">
        {percent && <span className="text-sm text-theme-text-secondary">{percent}</span>}
        <span className="text-[10px] text-theme-text-tertiary">{format(requested.value)}</span>
      </span>
    </WithTooltip>
  )
}

export function NodeUsageCell({ label, reading, format }: { label: string; reading: NodeReading; format: (n: number) => string }) {
  const { used, allocatable, requested } = reading
  if (!showsUsageBar(reading)) {
    return requested?.certainty === 'unknown' && !reading.olderRadar
      ? <CertaintyGlyph certainty="unknown" title={`${label}: unavailable. ${requested.note}`} />
      : <Missing />
  }
  const percent = usagePercent(reading)
  const exact = requested?.certainty === 'exact' && allocatable > 0 ? requested.value : undefined
  const share = (text: string, percent: string | null) => (percent ? `${text} (${percent})` : text)
  const requestedText = !requested || requested.certainty === 'unknown'
    ? 'Unavailable'
    : requested.certainty === 'lower_bound'
      ? requested.value === 0 ? NONE_IN_SCOPE : `at least ${format(requested.shown)}`
      : share(format(requested.value), formatExactRequestPercent(requested.value, allocatable))
  const rows = [
    [`${label} used`, used === undefined ? 'Unavailable' : share(format(used), percent === undefined ? null : `${Math.round(percent)}%`)],
    ['Requested by Pods', requestedText],
    ['Allocatable', format(allocatable)],
  ]
  const notes = [used === undefined && 'No usage reading from metrics-server.', requested?.note].filter(Boolean)
  return (
    <ResourceBar
      used={used === undefined ? '–' : format(used)}
      total={format(allocatable)}
      percent={percent}
      markerPercent={exact === undefined ? undefined : Math.min(100, (exact / allocatable) * 100)}
      tooltipLabel={[...rows.map(([name, value]) => `${name}: ${value}.`), ...notes].join(' ')}
      tooltip={(
        <div className="flex w-56 flex-col gap-1 whitespace-normal py-0.5 text-xs">
          {rows.map(([name, value]) => (
            <div key={name} className="flex items-baseline justify-between gap-4">
              <span className="text-theme-text-tertiary">{name}</span>
              <span className="font-mono tabular-nums text-theme-text-primary">{value}</span>
            </div>
          ))}
          {notes.map((note) => <div key={note as string} className="text-theme-text-tertiary">{note}</div>)}
        </div>
      )}
    />
  )
}

export function NodePodsCell({ metrics, max, state }: { metrics: TopNodeMetrics | undefined; max: number | undefined; state: NodeMetricsState }) {
  const count = metrics?.podCount
  const missed = !metrics && state.failure
  const note = missed || joinNotes(state.sums && sumsNote(state.sums), state.failure)
  if (count === undefined) {
    const unknown = missed || state.sums?.certainty === 'unknown'
    return unknown ? <CertaintyGlyph certainty="unknown" title={`Pods: unavailable. ${note}`} /> : <Missing />
  }
  const total = max !== undefined && Number.isFinite(max) && max > 0 ? max : undefined
  if (state.sums?.certainty === 'lower_bound') {
    if (count === 0) return <NoneInScope of="Pods" note={note} />
    return (
      <span className="inline-flex min-w-0 items-center gap-1 font-mono text-xs tabular-nums text-theme-text-secondary">
        <CertaintyGlyph certainty="lower_bound" title={`Pods: at least ${count}. ${note}`} />
        <span>{count}{total !== undefined && ` / ${total}`}</span>
      </span>
    )
  }
  if (total === undefined) return <span className="font-mono text-sm text-theme-text-tertiary">{count}</span>
  return <ResourceBar used={String(count)} total={String(total)} percent={(count / total) * 100} colorScheme="count" />
}
