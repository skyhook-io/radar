import { useEffect, useRef } from 'react'
import type { UseQueryResult } from '@tanstack/react-query'
import { Tooltip, naturalSort, type SortDir } from '@skyhook-io/k8s-ui'
import { formatMemoryBytes } from '@skyhook-io/k8s-ui/utils/format'
import type {
  GPUDeviceRow,
  GPUDevicesResponse,
  GPUFleetTelemetryResponse,
  GPUMeasurementUnit,
  GPUReadingSummary,
  GPUWorkloadRow,
  GPUWorkloadsResponse,
  useGPUFleetTelemetry,
} from '../../api/gpus'
import { Sub } from '../workspace/layout'

// What a Compute / GPU memory cell shows. Missing data always carries a
// reason and never reads as 0%.
export type TelemetryCell =
  | { state: 'loading' }
  | { state: 'missing'; label: string; reason: string }
  | {
      state: 'reading'
      scope: 'node' | 'workload'
      summary: GPUReadingSummary
      unit: GPUMeasurementUnit
      expected?: number
      nameMatched?: boolean
      sharedPods?: number
      silentPods?: number
      otherUnitDevices?: number
    }
  | { state: 'shared'; device?: GPUReadingSummary; silentPods?: number }

export interface FleetTelemetryInput {
  data?: GPUFleetTelemetryResponse
  isPending: boolean
  error: unknown
}

const missing = (label: string, reason: string): TelemetryCell => ({ state: 'missing', label, reason })

function fleetState(input: FleetTelemetryInput): TelemetryCell | null {
  const { data } = input
  if (!data) {
    if (input.error) {
      return missing('Unavailable', input.error instanceof Error ? input.error.message : 'Could not read live GPU telemetry.')
    }
    return { state: 'loading' }
  }
  switch (data.status) {
    case 'available':
      return null
    case 'prometheus_unavailable':
      return missing('No Prometheus', data.reason || 'Prometheus is not connected, so Radar has no live GPU readings.')
    case 'no_dcgm_series':
      return missing('No DCGM', 'Prometheus has no NVIDIA DCGM Exporter metrics, so Radar has no live GPU readings.')
    case 'access_denied':
      return missing('Withheld', data.reason || 'Live GPU readings need permission to list Nodes or Pods.')
    case 'scope_unprovable':
      return missing('Withheld', data.reason || 'Radar could not prove these GPU metrics belong to this cluster.')
    case 'no_series_for_target':
      return missing('No readings', data.reason || 'DCGM metrics exist, but none of the GPU utilization or memory metrics Radar reads.')
    case 'query_failed':
      return missing('Read failed', data.reason || 'The GPU telemetry query failed.')
  }
  return missing('Unavailable', data.reason || 'Live GPU telemetry is unavailable.')
}

const PHYSICAL_UNITS = new Set<GPUDeviceRow['unit']>(['gpu', 'share', 'vgpu', 'dra_device'])

export function deviceTelemetryCell(row: GPUDeviceRow, input: FleetTelemetryInput): TelemetryCell {
  // Single-mode MIG can be scheduled as shares, so the profile marks MIG rows.
  const isMIG = row.unit === 'mig_slice' || Boolean(row.migProfile)
  if (row.family !== 'gpu' || row.vendor !== 'NVIDIA' || !(isMIG || PHYSICAL_UNITS.has(row.unit))) {
    return missing('Not measured', 'Radar reads NVIDIA DCGM Exporter telemetry, which covers NVIDIA GPUs only.')
  }
  if (!row.nodeName) {
    return missing('Not measured', 'GPU readings are per Node, and this pool row names no Node.')
  }
  const state = fleetState(input)
  if (state) return state
  const data = input.data!
  if (data.nodesWithheld) {
    return missing('Hidden', 'Node GPU readings need permission to list Nodes.')
  }
  const forNode = data.nodes.filter((n) => n.node === row.nodeName)
  let entry
  if (isMIG) {
    // A row is one MIG profile; without one, only a Node with a single MIG
    // profile can be matched.
    const mig = forNode.filter((n) => n.unit !== 'physical_gpu')
    let candidates = row.migProfile ? mig.filter((n) => n.migProfile === row.migProfile) : mig
    if (row.migProfile && candidates.length === 0) {
      candidates = mig.filter((n) => sameMIGProfile(n.migProfile, row.migProfile!))
    }
    const profiles = new Set(candidates.map((n) => n.migProfile ?? ''))
    const slice = candidates.find((n) => n.unit === 'mig_slice')
    const ci = candidates.find((n) => n.unit === 'mig_compute_instance')
    entry = profiles.size === 1 ? slice ?? ci : undefined
    // DCGM can report a profile's memory per slice and its compute per compute instance.
    if (entry && slice && ci) {
      if (!slice.computeDevices) entry = { ...entry, computeDevices: ci.computeDevices, computeMeanPercent: ci.computeMeanPercent }
      if (!slice.memoryDevices) entry = { ...entry, memoryDevices: ci.memoryDevices, fbUsedBytes: ci.fbUsedBytes, fbTotalBytes: ci.fbTotalBytes }
    }
  } else {
    entry = forNode.find((n) => n.unit === 'physical_gpu')
  }
  if (!entry) {
    return missing('No readings', `DCGM Exporter reports no ${isMIG ? 'MIG slice' : 'GPU'} reading for this Node.`)
  }
  return { state: 'reading', scope: 'node', summary: entry, unit: entry.unit, expected: entry.expectedDevices }
}

export function workloadTelemetryCell(row: GPUWorkloadRow, input: FleetTelemetryInput): TelemetryCell {
  if (row.requests.length > 0 && !row.requests.some((r) => isNVIDIAKey(r.resourceKey))) {
    return missing('Not measured', 'Radar reads NVIDIA DCGM Exporter telemetry, which covers NVIDIA GPUs only.')
  }
  if (row.nodeCount === 0) {
    return missing('Not scheduled', 'No Pod of this workload is on a Node yet.')
  }
  const state = fleetState(input)
  if (state) return state
  const entry = input.data!.workloads.find((w) => w.id === row.id)
  // The two lists refresh apart; a same-name replacement is not the same workload.
  if (!entry || (entry.uid && row.uid && entry.uid !== row.uid)) {
    return missing('No reading', 'Radar has no live reading for this workload yet.')
  }
  if (entry.reading) {
    return {
      state: 'reading',
      scope: 'workload',
      summary: entry.reading,
      unit: entry.reading.unit,
      expected: entry.expectedDevices,
      nameMatched: entry.reading.provenance === 'pod_label_only',
      sharedPods: entry.sharedPods,
      otherUnitDevices: entry.reading.otherUnitDevices,
      silentPods: silentPods(entry),
    }
  }
  if (entry.sharedPods) {
    return { state: 'shared', device: entry.sharedDevices, silentPods: silentPods(entry) }
  }
  return missing('No reading', "DCGM Exporter attributes no GPU reading to this workload's Pods.")
}

export type TelemetrySortKey = 'compute' | 'memory'
export interface TelemetrySort {
  key: TelemetrySortKey
  dir: SortDir
}

/**
 * The number a cell shows, or undefined where it shows none. Radar sorts whole
 * lists by the same rule (gpus_sort.go); both run testdata/gpu_cell_values.json.
 */
export function telemetryValue(cell: TelemetryCell, key: TelemetrySortKey): number | undefined {
  if (cell.state !== 'reading') return undefined
  const { computeMeanPercent, fbUsedBytes, fbTotalBytes } = cell.summary
  if (key === 'compute') return computeMeanPercent ?? undefined
  return fbTotalBytes == null ? undefined : fbUsedBytes ?? undefined
}

/** Rows without a number go last in both directions; ties keep the order given. */
export function sortByTelemetry<T>(rows: T[], sort: TelemetrySort | null, cellOf: (row: T) => TelemetryCell): T[] {
  if (!sort) return rows
  const valued = rows.map((row) => ({ row, value: telemetryValue(cellOf(row), sort.key) }))
  const measured = valued.filter((v): v is { row: T; value: number } => v.value !== undefined)
  const rest = valued.filter((v) => v.value === undefined)
  return [...naturalSort(measured, (v) => v.value, sort.dir), ...rest].map((v) => v.row)
}

/**
 * The Compute / GPU memory sort of one list. A Radar that sorts lists orders
 * every matching row and says so in the answer; an older one leaves it to the
 * browser, which only offers it while the whole list is on the page.
 */
export function useTelemetrySort(
  picked: TelemetrySort | null,
  telemetry: Pick<ReturnType<typeof useGPUFleetTelemetry>, 'supported' | 'sortsLists' | 'data' | 'isPending' | 'refetch'>,
  list: Pick<UseQueryResult<GPUDevicesResponse | GPUWorkloadsResponse>, 'data' | 'isPlaceholderData' | 'refetch'>,
  onPick: (sort: TelemetrySort | null) => void,
) {
  const { data } = list
  const { sortsLists } = telemetry
  const readAt = telemetry.data?.evaluatedAt
  const sortedAt = data?.sort?.evaluatedAt

  // The two answers refresh apart. When they come from different fleet reads,
  // the older one is read again, once per read, so the order matches the cells.
  const alignedTo = useRef(0)
  const refetch = useRef({ telemetry: telemetry.refetch, list: list.refetch })
  useEffect(() => {
    refetch.current = { telemetry: telemetry.refetch, list: list.refetch }
  })
  useEffect(() => {
    if (!readAt || !sortedAt || readAt === sortedAt) return
    const newest = Math.max(readAt, sortedAt)
    if (newest <= alignedTo.current) return
    alignedTo.current = newest
    void (readAt < sortedAt ? refetch.current.telemetry() : refetch.current.list())
  }, [readAt, sortedAt])

  const offered = telemetry.supported && (sortsLists || (data !== undefined && data.total <= data.items.length))
  const applied: TelemetrySort | null = !offered
    ? null
    : sortsLists
      ? data?.sort ?? null
      : telemetry.data?.status === 'available' ? picked : null
  const column = (key: TelemetrySortKey) =>
    offered
      ? {
          direction: applied?.key === key ? applied.dir : null,
          onSort: () => onPick(picked?.key !== key ? { key, dir: 'desc' } : picked.dir === 'desc' ? { key, dir: 'asc' } : null),
        }
      : undefined
  return {
    applied,
    /** A sort was picked, but there are no readings to sort by. */
    unavailable: offered && picked !== null && applied === null && !list.isPlaceholderData && !telemetry.isPending,
    column,
    order: <T,>(rows: T[], cellOf: (row: T) => TelemetryCell) => (sortsLists ? rows : sortByTelemetry(rows, applied, cellOf)),
  }
}

// Resource keys ("nvidia.com/gpu") and DRA drivers ("dra:gpu.nvidia.com") name the vendor by domain.
function isNVIDIAKey(key: string): boolean {
  const domain = key.replace(/^dra:/, '').split('/')[0].toLowerCase()
  return domain === 'nvidia.com' || domain.endsWith('.nvidia.com')
}

function silentPods(entry: { scheduledPods: number; readingPods: number; sharedPods?: number }): number {
  return Math.max(0, entry.scheduledPods - entry.readingPods - (entry.sharedPods ?? 0))
}

// DCGM and Kubernetes can name one MIG profile differently ("7g.79gb" vs
// "7g.80gb"): same compute slices, memory within 1 GB.
function sameMIGProfile(a: string | undefined, b: string): boolean {
  const parse = (p: string) => /^(\d+)g\.(\d+)gb$/.exec(p.trim().toLowerCase())
  const x = a ? parse(a) : null
  const y = parse(b)
  return Boolean(x && y && x[1] === y[1] && Math.abs(Number(x[2]) - Number(y[2])) <= 1)
}

function formatPercent(value: number): string {
  return value > 0 && value < 10 ? `${value.toFixed(1)}%` : `${Math.round(value)}%`
}

// "489.6 / 640 GiB": one unit when both sides share it, so the pair fits one line.
function memoryPair(used: number, total: number): [string, string] {
  const u = formatMemoryBytes(used)
  const t = formatMemoryBytes(total).replace(/\.0+ /, ' ')
  const unit = t.slice(t.indexOf(' '))
  return [u.endsWith(unit) ? u.slice(0, -unit.length) : u, t]
}

function unitNoun(unit: GPUMeasurementUnit, n: number): string {
  const noun = unit === 'physical_gpu' ? 'GPU' : 'MIG slice'
  return n === 1 ? noun : `${noun}s`
}

function MissingValue({ label, reason }: { label: string; reason: string }) {
  return (
    <Tooltip content={reason}>
      <span className="text-xs text-theme-text-tertiary underline decoration-dotted underline-offset-2">{label}</span>
    </Tooltip>
  )
}

function SharedValue({ device, silentPods }: { device?: GPUReadingSummary; silentPods?: number }) {
  let detail = 'Readings on a shared GPU include other workloads, so Radar shows no number for this one.'
  if (device) {
    const parts: string[] = []
    if (device.computeMeanPercent != null) parts.push(`${formatPercent(device.computeMeanPercent)} compute`)
    if (device.fbUsedBytes != null && device.fbTotalBytes != null) {
      parts.push(`${formatMemoryBytes(device.fbUsedBytes)} / ${formatMemoryBytes(device.fbTotalBytes)} memory`)
    }
    if (parts.length > 0) detail += ` The whole GPU reads ${parts.join(', ')}.`
  }
  return (
    <div>
      <Tooltip content={detail}>
        <span className="text-xs text-theme-text-secondary underline decoration-dotted underline-offset-2">Shared GPU</span>
      </Tooltip>
      {silentPods ? <Sub>{`${silentPods} ${silentPods === 1 ? 'Pod' : 'Pods'} without a reading`}</Sub> : null}
    </div>
  )
}

function readingNote(cell: Extract<TelemetryCell, { state: 'reading' }>, reporting: number, otherFamily = 0): string {
  const total = Math.max(cell.summary.devices, cell.expected ?? 0)
  const count = cell.scope === 'workload'
    ? reporting < total
      ? `${reporting} of ${total} ${unitNoun(cell.unit, total)}`
      : `${reporting} ${unitNoun(cell.unit, reporting)}`
    : cell.expected != null
      ? `${reporting} of ${cell.expected} reporting`
      : `${reporting} ${unitNoun(cell.unit, reporting)} reporting`
  const parts = [count]
  if (cell.nameMatched) parts.push('name-matched')
  if (cell.sharedPods) parts.push(`+${cell.sharedPods} on a shared GPU`)
  if (cell.otherUnitDevices) {
    parts.push(`+${cell.otherUnitDevices} ${cell.unit === 'physical_gpu' ? 'MIG' : 'other'} ${cell.otherUnitDevices === 1 ? 'device' : 'devices'} not included`)
  }
  if (otherFamily) parts.push(`${otherFamily} ${unitNoun(cell.unit, otherFamily)} on another compute metric not included`)
  if (cell.silentPods) parts.push(`${cell.silentPods} ${cell.silentPods === 1 ? 'Pod' : 'Pods'} without a reading`)
  return parts.join(' · ')
}

function ReadingNote({ cell, reporting, otherFamily }: { cell: Extract<TelemetryCell, { state: 'reading' }>; reporting: number; otherFamily?: number }) {
  const note = readingNote(cell, reporting, otherFamily)
  if (!cell.nameMatched) return <Sub>{note}</Sub>
  return (
    <Tooltip content="Matched to the Pod by name: dcgm-exporter does not report Pod UIDs here, so a recreated Pod with the same name cannot be told apart.">
      <span><Sub>{note}</Sub></span>
    </Tooltip>
  )
}

function NonReading({ cell }: { cell: Exclude<TelemetryCell, { state: 'reading' }> }) {
  switch (cell.state) {
    case 'loading':
      return <span className="text-xs text-theme-text-tertiary">…</span>
    case 'missing':
      return <MissingValue label={cell.label} reason={cell.reason} />
    case 'shared':
      return <SharedValue device={cell.device} silentPods={cell.silentPods} />
  }
}

export function ComputeCell({ cell }: { cell: TelemetryCell }) {
  if (cell.state !== 'reading') return <NonReading cell={cell} />
  const { computeMeanPercent, computeDevices, computeOtherFamilyDevices = 0 } = cell.summary
  if (computeMeanPercent == null) {
    return <MissingValue label="No reading" reason="DCGM Exporter returned no fresh compute reading." />
  }
  return (
    <div>
      <span className="font-mono text-xs tabular-nums text-theme-text-primary">{formatPercent(computeMeanPercent)}</span>
      <ReadingNote cell={cell} reporting={computeDevices + computeOtherFamilyDevices} otherFamily={computeOtherFamilyDevices} />
    </div>
  )
}

export function MemoryCell({ cell }: { cell: TelemetryCell }) {
  if (cell.state !== 'reading') return <NonReading cell={cell} />
  const { fbUsedBytes, fbTotalBytes, memoryDevices, devices } = cell.summary
  if (fbUsedBytes == null || fbTotalBytes == null) {
    return <MissingValue label="No reading" reason="DCGM Exporter returned no fresh framebuffer used and free readings." />
  }
  const [used, total] = memoryPair(fbUsedBytes, fbTotalBytes)
  return (
    <div>
      <span className="font-mono text-xs leading-5 tabular-nums text-theme-text-primary">
        <span className="whitespace-nowrap">{used}</span>{' '}
        <span className="whitespace-nowrap text-theme-text-tertiary">/ {total}</span>
      </span>
      {(memoryDevices < Math.max(devices, cell.expected ?? 0) || cell.nameMatched || cell.sharedPods || cell.silentPods || cell.otherUnitDevices) ? (
        <ReadingNote cell={cell} reporting={memoryDevices} />
      ) : null}
    </div>
  )
}
