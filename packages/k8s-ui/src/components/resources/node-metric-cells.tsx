import type { ReactNode } from 'react'
import type { NodePodSumCoverage, TopNodeMetrics } from '../../types'
import { describeNodePodCoverage, formatExactRequestPercent } from '../../utils/node-requests'
import { pluralize } from '../../utils/pluralize'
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
  /** The connected Radar reports Pod limits beside requests. */
  limits?: boolean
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
  /** Summed Pod limits, read like requested; undefined while loading or when the Radar doesn't report them. */
  limits?: Requested
  /** Pods with no limit for the resource; at least this many when limits is a lower bound. */
  unlimitedPods?: number
}

const OLDER_RADAR_NOTE = "This cluster's Radar is too old to report requests in this list. Update Radar to see them."

function sumsNote(sums: NodePodSumCoverage): string | undefined {
  return sums.certainty === 'exact' ? undefined : describeNodePodCoverage(sums.certainty, sums.podCoverage)
}

const joinNotes = (...notes: (string | undefined)[]) => notes.filter(Boolean).join(' ')

const NONE_VISIBLE = 'None visible'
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

function readSum(value: number | undefined, kind: 'cpu' | 'memory', sums: NodePodSumCoverage, failure: string | undefined): Requested {
  if (sums.certainty === 'unknown' || value === undefined) {
    return { certainty: 'unknown', note: joinNotes(sumsNote(sums) ?? 'Pods could not be read on this cluster.', failure) }
  }
  const note = joinNotes(sumsNote(sums), failure)
  if (sums.certainty === 'exact') return { certainty: 'exact', value, note }
  const shown = kind === 'memory' ? floorToShownMemory(value) : value
  return { certainty: 'lower_bound', value, shown, note }
}

export function readNode(m: TopNodeMetrics | undefined, kind: 'cpu' | 'memory', state: NodeMetricsState): NodeReading {
  const allocatable = (kind === 'cpu' ? m?.cpuAllocatable : m?.memoryAllocatable) ?? 0
  const used = (kind === 'cpu' ? m?.cpu : m?.memory) || undefined
  const request = kind === 'cpu' ? m?.cpuRequest : m?.memoryRequest
  const reading: NodeReading = { used, allocatable }
  if (!m) {
    if (state.failure) {
      reading.requested = { certainty: 'unknown', note: state.failure }
      if (state.limits) reading.limits = reading.requested
    }
    return reading
  }
  if (!state.sums) {
    return { ...reading, olderRadar: true, requested: { certainty: 'unknown', note: joinNotes(OLDER_RADAR_NOTE, state.failure) } }
  }
  reading.requested = readSum(request, kind, state.sums, state.failure)
  if (state.limits) {
    reading.limits = readSum(kind === 'cpu' ? m.cpuLimit : m.memoryLimit, kind, state.sums, state.failure)
    if (reading.limits.certainty !== 'unknown') reading.unlimitedPods = kind === 'cpu' ? m.cpuUnlimitedPods : m.memoryUnlimitedPods
  }
  return reading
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

/** Orders nodes by what the limits column shows, the same way as nodeRequestedSortValue. */
export function nodeLimitsSortValue({ limits, allocatable }: NodeReading): number {
  return nodeRequestedSortValue({ requested: limits, allocatable })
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
  if (requested.certainty === 'lower_bound') return { usage: requested.value === 0 ? NONE_VISIBLE : `≥  ${format(requested.shown)}`, tag: '' }
  return { usage: formatExactRequestPercent(requested.value, allocatable) ?? '', tag: format(requested.value) }
}

/**
 * The first line NodeLimitsCell shows, for measuring its column. The "N no
 * limit" note sits on a second line under it, as the GPU lists do, so it never
 * widens the column.
 */
export function nodeLimitsLabel({ limits, allocatable }: NodeReading, format: (n: number) => string): UsageLabel | null {
  return nodeRequestedLabel({ requested: limits, allocatable }, format)
}

const unlimitedNote = (limits: Requested, count: number) => `${limits.certainty === 'lower_bound' ? '≥' : ''}${count} no limit`

function unlimitedText(limits: Requested, count: number | undefined): string | undefined {
  if (!count) return undefined
  return `${limits.certainty === 'lower_bound' ? 'At least ' : ''}${pluralize(count, 'Pod')} ${count === 1 ? 'has' : 'have'} no limit.`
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

export function NoneVisible({ of, note }: { of: string; note?: string }) {
  const title = `${of}: none visible. ${note ?? ''}`
  return (
    <WithTooltip tip={title}>
      <span tabIndex={0} role="note" aria-label={title} onFocus={openTooltipOnKeyboardFocusOnly} className="cursor-help text-xs text-theme-text-tertiary focus-visible:outline focus-visible:outline-2 focus-visible:outline-skyhook-500">{NONE_VISIBLE}</span>
    </WithTooltip>
  )
}

export function NodeRequestedCell({ label, reading, format }: { label: string; reading: NodeReading; format: (n: number) => string }) {
  const { requested, allocatable } = reading
  if (!requested) return <Missing />
  if (requested.certainty === 'unknown') return <CertaintyGlyph certainty="unknown" title={`${label} requested: unavailable. ${requested.note}`} />
  if (requested.certainty === 'lower_bound') {
    if (requested.value === 0) return <NoneVisible of={`${label} requested`} note={requested.note} />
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

const LIMITS_NOTE = 'Limits can exceed allocatable; they are not a cap on the node.'

export function NodeLimitsCell({ label, reading, format }: { label: string; reading: NodeReading; format: (n: number) => string }) {
  const { limits, allocatable, unlimitedPods } = reading
  if (!limits) return <Missing />
  if (limits.certainty === 'unknown') return <CertaintyGlyph certainty="unknown" title={`${label} limits: unavailable. ${limits.note}`} />
  const unlimited = unlimitedText(limits, unlimitedPods)
  // The note is a second line, so a narrow column truncates it instead of the figure.
  const withNote = (figure: ReactNode) => unlimitedPods
    ? (
      <span className="inline-flex min-w-0 max-w-full flex-col leading-tight">
        {figure}
        <span className="truncate text-[10px] text-theme-text-tertiary">{unlimitedNote(limits, unlimitedPods)}</span>
      </span>
    )
    : figure
  if (limits.certainty === 'lower_bound') {
    if (limits.value === 0) return withNote(<NoneVisible of={`${label} limits`} note={joinNotes(unlimited, limits.note)} />)
    return withNote(
      <span className="inline-flex min-w-0 items-center gap-1 text-sm text-theme-text-secondary">
        <CertaintyGlyph
          certainty="lower_bound"
          title={joinNotes(`${label} limits: at least ${format(limits.shown)}.`, unlimited, limits.note)}
        />
        <span className="font-mono tabular-nums">{format(limits.shown)}</span>
      </span>,
    )
  }
  const percent = formatExactRequestPercent(limits.value, allocatable)
  const title = joinNotes(`${format(limits.value)} in Pod limits${percent ? ` against ${format(allocatable)} allocatable` : ''}.`, unlimited, LIMITS_NOTE, limits.note)
  return (
    <WithTooltip tip={title}>
      <span tabIndex={0} role="note" aria-label={`${label} limits: ${percent ? `${percent}, ` : ''}${title}`} onFocus={openTooltipOnKeyboardFocusOnly} className="inline-flex min-w-0 max-w-full flex-col leading-tight focus-visible:outline focus-visible:outline-2 focus-visible:outline-skyhook-500">
        <span className="inline-flex items-baseline gap-1.5 font-mono tabular-nums">
          {percent && <span className="text-sm text-theme-text-secondary">{percent}</span>}
          <span className="text-[10px] text-theme-text-tertiary">{format(limits.value)}</span>
        </span>
        {unlimitedPods ? <span className="truncate text-[10px] text-theme-text-tertiary">{unlimitedNote(limits, unlimitedPods)}</span> : null}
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
      ? requested.value === 0 ? NONE_VISIBLE : `at least ${format(requested.shown)}`
      : share(format(requested.value), formatExactRequestPercent(requested.value, allocatable))
  const { limits } = reading
  const limitsText = !limits || limits.certainty === 'unknown'
    ? undefined
    : limits.certainty === 'lower_bound'
      ? limits.value === 0 ? NONE_VISIBLE : `at least ${format(limits.shown)}`
      : share(format(limits.value), formatExactRequestPercent(limits.value, allocatable))
  const rows = [
    [`${label} used`, used === undefined ? 'Unavailable' : share(format(used), percent === undefined ? null : `${Math.round(percent)}%`)],
    ['Requested by Pods', requestedText],
    ...(limitsText ? [['Limits', limitsText]] : []),
    ['Allocatable', format(allocatable)],
  ]
  const notes = [used === undefined && 'No usage reading from metrics-server.', limits && unlimitedText(limits, reading.unlimitedPods), requested?.note].filter(Boolean)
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
    if (count === 0) return <NoneVisible of="Pods" note={note} />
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
