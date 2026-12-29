// @vitest-environment jsdom
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { GPUDeviceRow, GPUFleetTelemetryResponse, GPUWorkloadRow } from '../../api/gpus'
import {
  ComputeCell,
  MemoryCell,
  deviceTelemetryCell,
  telemetryValue,
  workloadTelemetryCell,
  type TelemetryCell,
} from './telemetryCells'

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

let container: HTMLDivElement
let root: Root
beforeEach(() => {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
})
afterEach(() => {
  act(() => root.unmount())
  container.remove()
})
const text = (cell: TelemetryCell) => {
  act(() => root.render(<><ComputeCell cell={cell} />|<MemoryCell cell={cell} /></>))
  return container.textContent
}

const GiB = 1024 ** 3

const device = (over: Partial<GPUDeviceRow> = {}): GPUDeviceRow => ({
  id: 'gpu-1/nvidia.com/gpu',
  nodeName: 'gpu-1',
  nodeAccessible: true,
  classId: 'c1',
  family: 'gpu',
  vendor: 'NVIDIA',
  product: 'H100',
  sharing: 'exclusive',
  resourceKey: 'nvidia.com/gpu',
  unit: 'gpu',
  unitLabel: 'GPUs',
  allocatable: { value: 4, certainty: 'exact' },
  requested: { value: 3, certainty: 'exact' },
  pods: { value: 3, certainty: 'exact' },
  issues: [],
  ...over,
})

const workload = (over: Partial<GPUWorkloadRow> = {}): GPUWorkloadRow => ({
  id: 'apps/Deployment/ml/trainer',
  ref: { kind: 'Deployment', group: 'apps', namespace: 'ml', name: 'trainer' },
  podCount: 1,
  runningPods: 1,
  pendingPods: 0,
  unknownPods: 0,
  status: 'running',
  requests: [],
  nodes: ['gpu-1'],
  nodeCount: 1,
  issues: [],
  ...over,
})

const fleet = (over: Partial<GPUFleetTelemetryResponse> = {}): GPUFleetTelemetryResponse => ({
  status: 'available',
  evaluatedAt: 0,
  nodes: [
    {
      node: 'gpu-1', unit: 'physical_gpu', sharing: 'exclusive', expectedDevices: 4,
      devices: 3, computeDevices: 3, computeMeanPercent: 41.67, memoryDevices: 3, fbUsedBytes: 20 * GiB, fbTotalBytes: 240 * GiB,
    },
    { node: 'gpu-mig', unit: 'mig_compute_instance', migProfile: '1g.5gb', sharing: 'mig', devices: 1, computeDevices: 1, computeMeanPercent: 35, memoryDevices: 0 },
    { node: 'gpu-mig', unit: 'mig_compute_instance', migProfile: '3g.20gb', sharing: 'mig', devices: 1, computeDevices: 1, computeMeanPercent: 90, memoryDevices: 0 },
  ],
  workloads: [
    { id: 'apps/Deployment/ml/trainer', reading: { unit: 'physical_gpu', provenance: 'uid_verified', devices: 1, computeDevices: 1, computeMeanPercent: 0, memoryDevices: 1, fbUsedBytes: GiB / 2, fbTotalBytes: 80 * GiB }, scheduledPods: 1, readingPods: 1 },
    { id: '/Pod/ml/notebook', reading: { unit: 'physical_gpu', provenance: 'pod_label_only', devices: 2, computeDevices: 2, computeMeanPercent: 42, memoryDevices: 2, fbUsedBytes: GiB, fbTotalBytes: 2 * GiB }, scheduledPods: 3, readingPods: 2 },
    { id: '/Pod/ml/ts-a', sharedPods: 1, sharedDevices: { devices: 1, computeDevices: 1, computeMeanPercent: 57, memoryDevices: 1, fbUsedBytes: 9 * GiB, fbTotalBytes: 22 * GiB }, scheduledPods: 1, readingPods: 0 },
    { id: '/Pod/ml/ts-b', sharedPods: 1, scheduledPods: 1, readingPods: 0 },
    { id: '/Pod/ml/silent', scheduledPods: 1, readingPods: 0 },
    { id: '/Pod/ml/partial', reading: { unit: 'physical_gpu', provenance: 'uid_verified', devices: 2, computeDevices: 1, computeMeanPercent: 0, memoryDevices: 2, fbUsedBytes: GiB, fbTotalBytes: 2 * GiB }, scheduledPods: 1, readingPods: 1 },
  ],
  selectedNamespaces: [],
  ...over,
})

const ready = (data: GPUFleetTelemetryResponse) => ({ data, isPending: false, error: null })

describe('the number a cell shows', () => {
  // Radar sorts whole lists by these numbers; TestGPUCellValuesMatchSharedVectors runs the same file.
  type Vector = { name: string; row: object; telemetry?: Partial<GPUFleetTelemetryResponse>; compute: number | null; memory: number | null }
  const path = resolve(__dirname, '../../../../internal/server/testdata/gpu_cell_values.json')
  const fixture: { telemetry: GPUFleetTelemetryResponse; devices: Vector[]; workloads: Vector[] } = JSON.parse(readFileSync(path, 'utf8'))
  const readings = (v: Vector) => ready({ ...fixture.telemetry, ...v.telemetry })
  it.each([
    ...fixture.devices.map((v) => ({ ...v, list: 'devices', cell: deviceTelemetryCell(v.row as GPUDeviceRow, readings(v)) })),
    ...fixture.workloads.map((v) => ({ ...v, list: 'workloads', cell: workloadTelemetryCell(v.row as GPUWorkloadRow, readings(v)) })),
  ])('$list: $name', ({ cell, compute, memory }) => {
    expect(telemetryValue(cell, 'compute') ?? null).toBe(compute)
    expect(telemetryValue(cell, 'memory') ?? null).toBe(memory)
    if (compute === null) expect(text(cell)!.split('|')[0]).not.toMatch(/\d%/)
  })
})

describe('deviceTelemetryCell', () => {
  it('shows the mean over reporting GPUs against the Node count', () => {
    expect(text(deviceTelemetryCell(device(), ready(fleet())))).toBe('42%3 of 4 reporting|20.0 / 240 GiB3 of 4 reporting')
  })

  it('matches a MIG row to the Node\'s MIG readings and names a missing metric', () => {
    const cell = deviceTelemetryCell(device({ nodeName: 'gpu-mig', unit: 'mig_slice', sharing: 'mig', migProfile: '1g.5gb' }), ready(fleet()))
    expect(text(cell)).toBe('35%1 MIG slice reporting|No reading')
    expect(deviceTelemetryCell(device({ nodeName: 'gpu-mig', unit: 'mig_slice', migProfile: '2g.10gb' }), ready(fleet()))).toMatchObject({ label: 'No readings' })
    expect(text(deviceTelemetryCell(device({ nodeName: 'gpu-mig', unit: 'share', sharing: 'time_sliced', migProfile: '3g.20gb' }), ready(fleet())))).toBe('90%1 MIG slice reporting|No reading')
    // DCGM's name for the profile differs from Kubernetes' by a GB.
    expect(deviceTelemetryCell(device({ nodeName: 'gpu-mig', unit: 'mig_slice', migProfile: '3g.21gb' }), ready(fleet()))).toMatchObject({ state: 'reading', summary: { computeMeanPercent: 90 } })
    // Two profiles and no profile on the row: never a mixed reading.
    expect(deviceTelemetryCell(device({ nodeName: 'gpu-mig', unit: 'mig_slice' }), ready(fleet()))).toMatchObject({ label: 'No readings' })
  })

  it('reads MIG memory per slice and compute per compute instance of one profile', () => {
    const data = fleet({
      nodes: [
        { node: 'gpu-mig', unit: 'mig_slice', migProfile: '1g.10gb', sharing: 'mig', devices: 1, computeDevices: 0, memoryDevices: 1, fbUsedBytes: 3 * GiB, fbTotalBytes: 10 * GiB },
        { node: 'gpu-mig', unit: 'mig_compute_instance', migProfile: '1g.10gb', sharing: 'mig', devices: 1, computeDevices: 1, computeMeanPercent: 60, memoryDevices: 0 },
      ],
    })
    expect(text(deviceTelemetryCell(device({ nodeName: 'gpu-mig', unit: 'mig_slice', migProfile: '1g.10gb' }), ready(data)))).toBe('60%1 MIG slice reporting|3.00 / 10 GiB')
  })

  it('never shows 0% for a Node without readings', () => {
    expect(text(deviceTelemetryCell(device({ nodeName: 'gpu-5' }), ready(fleet())))).toBe('No readings|No readings')
  })

  it('says why a caller without Node access sees no reading', () => {
    const cell = deviceTelemetryCell(device(), ready(fleet({ nodesWithheld: true, nodes: [] })))
    expect(cell).toMatchObject({ state: 'missing', reason: expect.stringContaining('list Nodes') })
  })

  it('names the fleet state instead of a number', () => {
    const cell = deviceTelemetryCell(device(), ready(fleet({ status: 'no_dcgm_series', nodes: [], workloads: [] })))
    expect(text(cell)).toBe('No DCGM|No DCGM')
    expect(deviceTelemetryCell(device(), ready(fleet({ status: 'prometheus_unavailable' })))).toMatchObject({ label: 'No Prometheus' })
    expect(workloadTelemetryCell(workload(), ready(fleet({ status: 'access_denied', nodes: [], workloads: [] })))).toMatchObject({ label: 'Withheld' })
    expect(deviceTelemetryCell(device(), { data: undefined, isPending: true, error: null })).toEqual({ state: 'loading' })
    expect(deviceTelemetryCell(device(), { data: undefined, isPending: false, error: new Error('boom') })).toMatchObject({ state: 'missing', reason: 'boom' })
  })

  it('leaves pool rows and non-GPU units unmeasured', () => {
    expect(deviceTelemetryCell(device({ nodeName: '', poolName: 'p' }), ready(fleet()))).toMatchObject({ state: 'missing', label: 'Not measured' })
    expect(deviceTelemetryCell(device({ family: 'other_accelerator', unit: 'neuron_core' }), ready(fleet()))).toMatchObject({ state: 'missing', label: 'Not measured' })
    // DCGM readings on a mixed-vendor Node are NVIDIA's, never an AMD row's.
    expect(deviceTelemetryCell(device({ vendor: 'AMD', resourceKey: 'amd.com/gpu' }), ready(fleet()))).toMatchObject({ state: 'missing', label: 'Not measured' })
  })
})

describe('workloadTelemetryCell', () => {
  it('shows a measured 0% as 0%', () => {
    expect(text(workloadTelemetryCell(workload(), ready(fleet())))).toBe('0%1 GPU|512 MiB / 80 GiB')
  })

  it('marks readings matched by Pod name', () => {
    expect(text(workloadTelemetryCell(workload({ id: '/Pod/ml/notebook' }), ready(fleet())))).toBe('42%2 GPUs · name-matched · 1 Pod without a reading|1.00 / 2 GiB2 GPUs · name-matched · 1 Pod without a reading')
  })

  it('says when devices of another unit are left out', () => {
    const data = fleet({ workloads: [{ id: 'apps/Deployment/ml/trainer', reading: { unit: 'physical_gpu', provenance: 'uid_verified', otherUnitDevices: 2, devices: 1, computeDevices: 1, computeMeanPercent: 5, memoryDevices: 0 }, scheduledPods: 2, readingPods: 2 }] })
    expect(text(workloadTelemetryCell(workload(), ready(data)))).toBe('5.0%1 GPU · +2 MIG devices not included|No reading')
  })

  it('averages one compute metric and says which devices it leaves out', () => {
    const data = fleet({ workloads: [{ id: 'apps/Deployment/ml/trainer', reading: { unit: 'physical_gpu', provenance: 'uid_verified', devices: 2, computeDevices: 1, computeMeanPercent: 30, computeOtherFamilyDevices: 1, memoryDevices: 2, fbUsedBytes: 489.6 * GiB, fbTotalBytes: 640 * GiB }, scheduledPods: 1, readingPods: 1 }] })
    expect(text(workloadTelemetryCell(workload(), ready(data)))).toBe('30%2 GPUs · 1 GPU on another compute metric not included|489.6 / 640 GiB')
  })

  it('leaves workloads on other vendors\' GPUs unmeasured', () => {
    const amd = workload({ requests: [{ id: 'mi300x', sharing: 'exclusive', resourceKey: 'amd.com/gpu', unit: 'gpu', unitLabel: 'GPUs', quantity: 4 }] })
    expect(workloadTelemetryCell(amd, ready(fleet()))).toMatchObject({ state: 'missing', label: 'Not measured' })
    const dra = workload({ requests: [{ id: 'dra', sharing: 'dra', resourceKey: 'dra:gpu.nvidia.com', unit: 'dra_device', unitLabel: 'devices', quantity: 1 }] })
    expect(workloadTelemetryCell(dra, ready(fleet()))).toMatchObject({ state: 'reading' })
  })

  it('counts GPUs the Pods request but that never reported', () => {
    const data = fleet({ workloads: [{ id: 'apps/Deployment/ml/trainer', reading: { unit: 'physical_gpu', provenance: 'uid_verified', devices: 1, computeDevices: 1, computeMeanPercent: 0, memoryDevices: 1, fbUsedBytes: 0, fbTotalBytes: 100 }, scheduledPods: 1, readingPods: 1, expectedDevices: 4 }] })
    expect(text(workloadTelemetryCell(workload(), ready(data)))).toBe('0%1 of 4 GPUs|0 / 100 B1 of 4 GPUs')
  })

  it('says when only some GPUs report compute', () => {
    expect(text(workloadTelemetryCell(workload({ id: '/Pod/ml/partial' }), ready(fleet())))).toBe('0%1 of 2 GPUs|1.00 / 2 GiB')
  })

  it('gives a Pod on a shared GPU no number of its own', () => {
    expect(text(workloadTelemetryCell(workload({ id: '/Pod/ml/ts-a' }), ready(fleet())))).toBe('Shared GPU|Shared GPU')
    expect(workloadTelemetryCell(workload({ id: '/Pod/ml/ts-a' }), ready(fleet()))).toMatchObject({ state: 'shared', device: { computeMeanPercent: 57 } })
    expect(workloadTelemetryCell(workload({ id: '/Pod/ml/ts-b' }), ready(fleet()))).toEqual({ state: 'shared', device: undefined, silentPods: 0 })
    const mixed = fleet({ workloads: [{ id: '/Pod/ml/ts-b', sharedPods: 1, scheduledPods: 2, readingPods: 0 }] })
    expect(text(workloadTelemetryCell(workload({ id: '/Pod/ml/ts-b' }), ready(mixed)))).toBe('Shared GPU1 Pod without a reading|Shared GPU1 Pod without a reading')
  })

  it('never joins a reading to a same-name replacement', () => {
    const data = fleet({ workloads: [{ id: 'apps/Deployment/ml/trainer', uid: 'old', reading: { unit: 'physical_gpu', provenance: 'uid_verified', devices: 1, computeDevices: 1, computeMeanPercent: 50, memoryDevices: 0 }, scheduledPods: 1, readingPods: 1 }] })
    expect(workloadTelemetryCell(workload({ uid: 'new' }), ready(data))).toMatchObject({ state: 'missing', label: 'No reading' })
    expect(workloadTelemetryCell(workload({ uid: 'old' }), ready(data))).toMatchObject({ state: 'reading' })
  })

  it('says why there is no reading', () => {
    expect(text(workloadTelemetryCell(workload({ id: '/Pod/ml/silent' }), ready(fleet())))).toBe('No reading|No reading')
    expect(workloadTelemetryCell(workload({ nodeCount: 0, runningPods: 0, pendingPods: 1 }), ready(fleet()))).toMatchObject({ state: 'missing', label: 'Not scheduled' })
    expect(workloadTelemetryCell(workload({ id: '/Pod/ml/new' }), ready(fleet()))).toMatchObject({ state: 'missing', label: 'No reading' })
  })
})
