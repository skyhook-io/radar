import { deviceName, gpuComputeMetricLabel, gpuSharingLabel } from '@skyhook-io/k8s-ui/components/resources/GPUTelemetryStrip'
import type { TimeSeries } from '@skyhook-io/k8s-ui/components/charts'
import type { GPUDeviceTelemetry, GPUTelemetryResponse } from '@skyhook-io/k8s-ui/types/gpu-telemetry'
import { latestWorkloadValue } from './workloadMetricValues'

export type GPUHistoryMetric = 'compute' | 'memory'

export interface GPUHistoryChart {
  unit: string
  series: TimeSeries[]
  /** Parallel to series. */
  labels: string[]
  /** Newest value per series; undefined when it stopped reporting before the window's end. */
  latest: (number | undefined)[]
  /** Which DCGM measurement the lines are, when it is the same for all of them. */
  measure?: string
  notes: string[]
}

const KNOWN_SHARED = new Set(['time_sliced', 'mps', 'hami'])

function nameDevices(devices: GPUDeviceTelemetry[], drawn: GPUDeviceTelemetry[], labels: Map<GPUDeviceTelemetry, string>): string {
  if (devices.length === drawn.length) return devices.length === 1 ? 'this GPU' : 'these GPUs'
  const names = devices.slice(0, 3).map((device) => labels.get(device))
  return names.join(', ') + (devices.length > 3 ? ` and ${devices.length - 3} more` : '')
}

function sharingNotes(drawn: GPUDeviceTelemetry[], labels: Map<GPUDeviceTelemetry, string>, forWorkload: boolean): string[] {
  const notes: string[] = []
  const shared = drawn.filter((device) => KNOWN_SHARED.has(device.sharing))
  if (shared.length > 0) {
    const modes = [...new Set(shared.map(gpuSharingLabel))].join(', ')
    const subject = nameDevices(shared, drawn, labels)
    notes.push(`${subject.charAt(0).toUpperCase()}${subject.slice(1)} ${shared.length === 1 ? 'is' : 'are'} shared (${modes}), so each line covers the whole device. Radar does not split it between the Pods that use it.`)
  }
  // A Node's lines are whole-device readings whatever the sharing is.
  const unconfirmed = forWorkload ? drawn.filter((device) => !device.sharingUnknownFromPreviousPods && !KNOWN_SHARED.has(device.sharing) && device.sharing !== 'exclusive' && device.sharing !== 'mig') : []
  if (unconfirmed.length > 0) {
    notes.push(`Radar could not confirm that ${nameDevices(unconfirmed, drawn, labels)} ${unconfirmed.length === 1 ? 'was' : 'were'} unshared for the whole window, so the readings may include other Pods' work.`)
  }
  return notes
}

/** For the section, not each chart: it applies after any Pod replacement, whatever the current readings are. */
export function previousPodsSharingNote(data: GPUTelemetryResponse | undefined): string | undefined {
  if (!data?.devices.some((device) => device.sharingUnknownFromPreviousPods)) return undefined
  return "Radar could not confirm that the GPUs were unshared while replaced Pods used them, so readings from that time may include other Pods' work."
}

/** One line per GPU or MIG slice, split where its compute metric changed. Undefined without a sample to draw. */
export function gpuHistoryChart(data: GPUTelemetryResponse | undefined, metric: GPUHistoryMetric): GPUHistoryChart | undefined {
  if (data?.status !== 'available') return undefined
  const forWorkload = data.target.scope === 'workload'
  const lines: { device: GPUDeviceTelemetry; measure?: string; dataPoints: { timestamp: number; value: number }[] }[] = []
  for (const device of data.devices) {
    const byMeasure = new Map<string | undefined, { timestamp: number; value: number }[]>()
    for (const sample of device.samples ?? []) {
      const value = metric === 'compute' ? sample.computePercent : sample.fbUsedBytes
      if (value == null) continue
      const measure = metric === 'compute' ? gpuComputeMetricLabel(sample.computeMetricFamily ?? device.computeMetricFamily) : undefined
      const points = byMeasure.get(measure) ?? []
      points.push({ timestamp: sample.timestamp, value })
      byMeasure.set(measure, points)
    }
    for (const [measure, dataPoints] of byMeasure) lines.push({ device, measure, dataPoints })
  }
  if (lines.length === 0) return undefined

  const drawn = [...new Set(lines.map((line) => line.device))]
  const manyNodes = new Set(drawn.map((device) => device.node)).size > 1
  const base = drawn.map((device) => (manyNodes ? `${device.node} · ` : '') + deviceName(device))
  // A replaced card keeps its index, so only the UUID tells the two apart.
  const names = new Map(drawn.map((device, i) => [device, base.filter((name) => name === base[i]).length > 1 && device.uuid ? `${base[i]} · ${device.uuid.slice(-8)}` : base[i]]))
  const measures = [...new Set(lines.map((line) => line.measure))]
  const mixed = measures.length > 1

  const series = lines.map(({ device, dataPoints }) => ({ labels: { gpu: names.get(device)! }, dataPoints }))
  const notes = sharingNotes(drawn, names, forWorkload)
  if (mixed) notes.push(`DCGM Exporter reported different compute metrics (${measures.join(', ')}). They do not measure the same thing, so each has its own line.`)
  if (data.reason) notes.push(data.reason)
  return {
    unit: metric === 'compute' ? 'percent' : 'bytes',
    series,
    labels: lines.map(({ device, measure }) => names.get(device)! + (mixed ? ` · ${measure}` : '')),
    latest: series.map((s) => latestWorkloadValue(s, data.end ?? data.evaluatedAt, data.stepSeconds ?? 60)),
    measure: mixed ? undefined : measures[0],
    notes,
  }
}
