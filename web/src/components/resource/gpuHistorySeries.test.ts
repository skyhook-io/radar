import { describe, expect, it } from 'vitest'
import type { GPUDeviceTelemetry, GPUTelemetryResponse } from '@skyhook-io/k8s-ui/types/gpu-telemetry'
import { gpuHistoryChart, previousPodsSharingNote } from './gpuHistorySeries'

const device = (patch: Partial<GPUDeviceTelemetry>): GPUDeviceTelemetry => ({
  node: 'n1', gpu: '0', uuid: 'GPU-aaaaaaaa-00000001', sharing: 'exclusive', readingScope: 'pod', provenance: 'uid_verified',
  computeMetricFamily: 'gr_engine_util_ratio', lastSampleTimestamp: 240, sampleAgeSeconds: 0, fresh: true, sampleCount: 2,
  samples: [{ timestamp: 60, computePercent: 0, fbUsedBytes: 10 }, { timestamp: 240, computePercent: 50 }],
  ...patch,
})
const answer = (devices: GPUDeviceTelemetry[], patch: Partial<GPUTelemetryResponse> = {}): GPUTelemetryResponse => ({
  status: 'available', target: { scope: 'workload', kind: 'Deployment', namespace: 'ml', name: 'trainer' }, schema: 'openmetrics',
  evaluatedAt: 240, start: 0, end: 240, stepSeconds: 60, devices, ...patch,
})

describe('gpuHistoryChart', () => {
  it('draws one line per GPU and leaves a missing reading out instead of drawing 0', () => {
    const data = answer([device({})])
    const compute = gpuHistoryChart(data, 'compute')!
    expect(compute.series[0].dataPoints).toEqual([{ timestamp: 60, value: 0 }, { timestamp: 240, value: 50 }])
    expect(compute).toMatchObject({ labels: ['GPU 0'], latest: [50], measure: 'graphics engine active', notes: [] })
    expect(gpuHistoryChart(data, 'memory')!.series[0].dataPoints).toEqual([{ timestamp: 60, value: 10 }])
  })

  it('has nothing to draw without samples or without an available answer', () => {
    expect(gpuHistoryChart(answer([device({ samples: [] })]), 'compute')).toBeUndefined()
    expect(gpuHistoryChart(answer([device({})], { status: 'no_dcgm_series' }), 'compute')).toBeUndefined()
    expect(gpuHistoryChart(undefined, 'compute')).toBeUndefined()
  })

  it('never joins two compute metrics, or a GPU and its MIG slice, into one line', () => {
    const chart = gpuHistoryChart(answer([
      device({ samples: [{ timestamp: 60, computePercent: 90, computeMetricFamily: 'dev_gpu_util' }, { timestamp: 240, computePercent: 50 }] }),
      device({ migInstanceId: '9', sharing: 'mig' }),
    ]), 'compute')!
    expect(chart.labels).toEqual(['GPU 0 · GPU utilization', 'GPU 0 · graphics engine active', 'GPU 0 · slice 9 · graphics engine active'])
    expect(chart.series.map((s) => s.dataPoints.length)).toEqual([1, 1, 2])
    expect(chart.measure).toBeUndefined()
    expect(chart.notes[0]).toContain('GPU utilization, graphics engine active')
  })

  it('treats the old and new names of one DCGM metric as the same measurement', () => {
    const chart = gpuHistoryChart(answer([
      device({ samples: [{ timestamp: 60, computePercent: 90, computeMetricFamily: 'gr_engine_active' }, { timestamp: 240, computePercent: 50 }] }),
    ]), 'compute')!
    expect(chart.series).toHaveLength(1)
  })

  it('says a shared GPU\'s line covers the whole device', () => {
    const chart = gpuHistoryChart(answer([device({ sharing: 'time_sliced', readingScope: 'device' }), device({ gpu: '1' })]), 'compute')!
    expect(chart.notes).toEqual(['GPU 0 is shared (Time-sliced), so each line covers the whole device. Radar does not split it between the Pods that use it.'])
  })

  it('says when it could not confirm a workload\'s GPU was unshared, but not on a Node', () => {
    const devices = [device({ sharing: 'unknown' })]
    expect(gpuHistoryChart(answer(devices), 'memory')!.notes[0]).toContain('could not confirm that this GPU was unshared for the whole window')
    expect(gpuHistoryChart(answer(devices, { target: { scope: 'node', kind: 'Node', name: 'n1' } }), 'memory')!.notes).toEqual([])
  })

  it('leaves unknown sharing that only replaced Pods cause to the section, once', () => {
    const replaced = device({ sharing: 'unknown', sharingUnknownFromPreviousPods: true })
    const data = answer([replaced, device({ gpu: '1', sharing: 'unknown' })])
    expect(gpuHistoryChart(data, 'compute')!.notes).toEqual(["Radar could not confirm that GPU 1 was unshared for the whole window, so the readings may include other Pods' work."])
    expect(gpuHistoryChart(answer([replaced]), 'compute')!.notes).toEqual([])
    expect(previousPodsSharingNote(data)).toContain('replaced Pods')
    expect(previousPodsSharingNote(answer([device({ sharing: 'unknown' })]))).toBeUndefined()
    expect(previousPodsSharingNote(undefined)).toBeUndefined()
  })

  it('tells GPUs apart by node, and by UUID when a card was replaced', () => {
    const chart = gpuHistoryChart(answer([device({}), device({ uuid: 'GPU-aaaaaaaa-00000002' }), device({ node: 'n2' })]), 'compute')!
    expect(chart.labels).toEqual(['n1 · GPU 0 · 00000001', 'n1 · GPU 0 · 00000002', 'n2 · GPU 0'])
  })
})
