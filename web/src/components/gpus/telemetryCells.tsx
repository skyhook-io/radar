import { Badge, Tooltip } from '@skyhook-io/k8s-ui'
import { formatMemoryBytes } from '@skyhook-io/k8s-ui/utils/format'
import type {
  GPUDeviceRow,
  GPUFleetTelemetryResponse,
  GPUMeasurementUnit,
  GPUReadingSummary,
  GPUWorkloadRow,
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
  | { state: 'shared'; device?: GPUReadingSummary }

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
    const candidates = row.migProfile ? mig.filter((n) => n.migProfile === row.migProfile) : mig
    const profiles = new Set(candidates.map((n) => n.migProfile ?? ''))
    entry = profiles.size === 1
      ? candidates.find((n) => n.unit === 'mig_slice') ?? candidates.find((n) => n.unit === 'mig_compute_instance')
      : undefined
  } else {
    entry = forNode.find((n) => n.unit === 'physical_gpu')
  }
  if (!entry) {
    return missing('No readings', `DCGM Exporter reports no ${isMIG ? 'MIG slice' : 'GPU'} reading for this Node.`)
  }
  return { state: 'reading', scope: 'node', summary: entry, unit: entry.unit, expected: entry.expectedDevices }
}

export function workloadTelemetryCell(row: GPUWorkloadRow, input: FleetTelemetryInput): TelemetryCell {
  if (row.nodeCount === 0) {
    return missing('Not scheduled', 'No Pod of this workload is on a Node yet.')
  }
  const state = fleetState(input)
  if (state) return state
  const entry = input.data!.workloads.find((w) => w.id === row.id)
  if (!entry) {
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
      silentPods: Math.max(0, entry.scheduledPods - entry.readingPods - (entry.sharedPods ?? 0)),
    }
  }
  if (entry.sharedPods) {
    return { state: 'shared', device: entry.sharedDevices }
  }
  return missing('No reading', "DCGM Exporter attributes no GPU reading to this workload's Pods.")
}

function formatPercent(value: number): string {
  return value > 0 && value < 10 ? `${value.toFixed(1)}%` : `${Math.round(value)}%`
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

function SharedValue({ device }: { device?: GPUReadingSummary }) {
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
    <Tooltip content={detail}>
      <span>
        <Badge tone="note" size="sm">Shared GPU</Badge>
      </span>
    </Tooltip>
  )
}

function readingNote(cell: Extract<TelemetryCell, { state: 'reading' }>, reporting: number): string {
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
  if (cell.silentPods) parts.push(`${cell.silentPods} ${cell.silentPods === 1 ? 'Pod' : 'Pods'} without a reading`)
  return parts.join(' · ')
}

function ReadingNote({ cell, reporting }: { cell: Extract<TelemetryCell, { state: 'reading' }>; reporting: number }) {
  const note = readingNote(cell, reporting)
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
      return <SharedValue device={cell.device} />
  }
}

export function ComputeCell({ cell }: { cell: TelemetryCell }) {
  if (cell.state !== 'reading') return <NonReading cell={cell} />
  const { computeMeanPercent, computeDevices } = cell.summary
  if (computeMeanPercent == null) {
    return <MissingValue label="No reading" reason="DCGM Exporter returned no fresh compute reading." />
  }
  return (
    <div>
      <span className="font-mono text-xs tabular-nums text-theme-text-primary">{formatPercent(computeMeanPercent)}</span>
      <ReadingNote cell={cell} reporting={computeDevices} />
    </div>
  )
}

export function MemoryCell({ cell }: { cell: TelemetryCell }) {
  if (cell.state !== 'reading') return <NonReading cell={cell} />
  const { fbUsedBytes, fbTotalBytes, memoryDevices, devices } = cell.summary
  if (fbUsedBytes == null || fbTotalBytes == null) {
    return <MissingValue label="No reading" reason="DCGM Exporter returned no fresh framebuffer used and free readings." />
  }
  return (
    <div>
      <span className="font-mono text-xs tabular-nums text-theme-text-primary">
        {formatMemoryBytes(fbUsedBytes)}
        <span className="text-theme-text-tertiary"> / {formatMemoryBytes(fbTotalBytes)}</span>
      </span>
      {(memoryDevices < Math.max(devices, cell.expected ?? 0) || cell.nameMatched || cell.sharedPods || cell.silentPods || cell.otherUnitDevices) ? (
        <ReadingNote cell={cell} reporting={memoryDevices} />
      ) : null}
    </div>
  )
}
