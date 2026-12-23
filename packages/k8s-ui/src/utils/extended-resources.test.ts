import { describe, it, expect } from 'vitest'
import {
  isVgpuResourceKey,
  isGpuResourceKey,
  isAcceleratorResourceKey,
  getAcceleratorKindLabel,
  getAcceleratorSharingLabel,
  isWholeOrMigGpuKey,
  isGpuCountKey,
  isGpuPresenceKey,
  isOtherAcceleratorKey,
  isAcceleratorCountKey,
  getAcceleratorResourceSummary,
  getEffectiveResourceValue,
  getEffectiveResources,
  getPodGpuCount,
  getNodeGpuCount,
  getPodSharedGpuLabel,
  getNodeSharedGpuLabel,
  hasPodGpuPresence,
  hasNodeGpuPresence,
  getExtendedCapacityRows,
  hasAcceleratorCapacity,
  workloadRequestsAccelerator,
  workloadRequestsDcgmGpu,
  nodeHasDcgmGpuSignals,
} from './extended-resources'

describe('isGpuResourceKey', () => {
  it('matches vendor whole-GPU keys', () => {
    expect(isGpuResourceKey('nvidia.com/gpu')).toBe(true)
    expect(isGpuResourceKey('amd.com/gpu')).toBe(true)
  })
  it('matches NVIDIA MIG slices', () => {
    expect(isGpuResourceKey('nvidia.com/mig-1g.5gb')).toBe(true)
  })
  it('matches the Intel gpu.intel.com family', () => {
    expect(isGpuResourceKey('gpu.intel.com/i915')).toBe(true)
    expect(isGpuResourceKey('gpu.intel.com/millicores')).toBe(true)
  })
  it('rejects non-GPU keys', () => {
    expect(isGpuResourceKey('cpu')).toBe(false)
    expect(isGpuResourceKey('hugepages-2Mi')).toBe(false)
    expect(isGpuResourceKey('example.com/fpga')).toBe(false)
  })
})

describe('isWholeOrMigGpuKey', () => {
  it('excludes fractional Intel dimensions', () => {
    expect(isWholeOrMigGpuKey('gpu.intel.com/millicores')).toBe(false)
    expect(isWholeOrMigGpuKey('gpu.intel.com/memory.max')).toBe(false)
    expect(isWholeOrMigGpuKey('gpu.intel.com/tiles')).toBe(false)
  })
  it('keeps scalar device-count keys separate from shared/vGPU virtual keys', () => {
    expect(isWholeOrMigGpuKey('nvidia.com/gpu')).toBe(true)
    expect(isWholeOrMigGpuKey('nvidia.com/mig-3g.20gb')).toBe(true)
    expect(isWholeOrMigGpuKey('gpu.intel.com/i915')).toBe(true)
    expect(isWholeOrMigGpuKey('nvidia.com/gpu.shared')).toBe(false)
    expect(isWholeOrMigGpuKey('nvidia.com/mig-1g.5gb.shared')).toBe(false)
    expect(isWholeOrMigGpuKey('nvidia.com/vgpu')).toBe(false)
    // Deprecated published k8s-ui-v1.23.1 alias preserves its prior predicate.
    expect(isGpuCountKey('nvidia.com/mig-1g.5gb.shared')).toBe(true)
    expect(isGpuCountKey('nvidia.com/gpu.shared')).toBe(false)
    expect(isGpuPresenceKey('nvidia.com/gpu.shared')).toBe(true)
    expect(isGpuPresenceKey('nvidia.com/mig-1g.5gb.shared')).toBe(true)
    expect(isGpuPresenceKey('nvidia.com/vgpu')).toBe(true)
  })
})

describe('non-GPU accelerators and resource summaries', () => {
  it('recognizes Neuron, TPU, and Gaudi without feeding GPU count keys', () => {
    for (const k of ['aws.amazon.com/neuron', 'aws.amazon.com/neurondevice', 'aws.amazon.com/neuroncore', 'google.com/tpu', 'habana.ai/gaudi']) {
      expect(isOtherAcceleratorKey(k)).toBe(true)
      expect(isWholeOrMigGpuKey(k)).toBe(false)
      expect(isAcceleratorCountKey(k)).toBe(true)
    }
  })
  it('detects positive accelerator resources and ignores zero/CPU-only maps', () => {
    expect(getAcceleratorResourceSummary({ cpu: '32', memory: '128Gi' }).length > 0).toBe(false)
    expect(getAcceleratorResourceSummary({ cpu: '32', 'nvidia.com/gpu': '0' }).length > 0).toBe(false)
    expect(getAcceleratorResourceSummary({ cpu: '32', 'nvidia.com/gpu': '4' }).length > 0).toBe(true)
    expect(getAcceleratorResourceSummary({ 'nvidia.com/gpu.shared': '8' }).length > 0).toBe(true)
    expect(getAcceleratorResourceSummary({ 'google.com/tpu': '4' }).length > 0).toBe(true)
    expect(getAcceleratorResourceSummary({ 'google.com/tpu': '4', 'nvidia.com/gpu': '2' }).map(e => e.key)).toEqual(['nvidia.com/gpu', 'google.com/tpu'])
  })
})

describe('getEffectiveResourceValue', () => {
  it('falls back to limits when requests omit the key (canonical GPU form)', () => {
    const resources = { limits: { 'nvidia.com/gpu': '2' } }
    expect(getEffectiveResourceValue(resources, 'nvidia.com/gpu')).toBe('2')
  })
  it('prefers an explicit request', () => {
    const resources = { requests: { 'nvidia.com/gpu': '1' }, limits: { 'nvidia.com/gpu': '1' } }
    expect(getEffectiveResourceValue(resources, 'nvidia.com/gpu')).toBe('1')
  })
  it('returns undefined when absent', () => {
    expect(getEffectiveResourceValue({}, 'nvidia.com/gpu')).toBeUndefined()
    expect(getEffectiveResourceValue(undefined, 'nvidia.com/gpu')).toBeUndefined()
  })
})

describe('getPodGpuCount', () => {
  it('sums limits-only GPU containers', () => {
    const pod = {
      spec: {
        containers: [
          { resources: { limits: { 'nvidia.com/gpu': '2' } } },
          { resources: { limits: { 'nvidia.com/gpu': '1' } } },
        ],
      },
    }
    expect(getPodGpuCount(pod)).toBe(3)
  })
  it('applies max(sum(containers), max(initContainers))', () => {
    const pod = {
      spec: {
        containers: [{ resources: { limits: { 'nvidia.com/gpu': '1' } } }],
        initContainers: [{ resources: { limits: { 'nvidia.com/gpu': '4' } } }],
      },
    }
    expect(getPodGpuCount(pod)).toBe(4)
  })
  it('counts MIG slices but not fractional Intel dimensions', () => {
    const pod = {
      spec: {
        containers: [
          { resources: { limits: { 'nvidia.com/mig-1g.5gb': '2', 'gpu.intel.com/millicores': '500' } } },
        ],
      },
    }
    expect(getPodGpuCount(pod)).toBe(2)
  })
  it('returns 0 for GPU-free pods and malformed values', () => {
    expect(getPodGpuCount({ spec: { containers: [{ resources: { limits: { cpu: '1' } } }] } })).toBe(0)
    expect(getPodGpuCount({ spec: { containers: [{ resources: { limits: { 'nvidia.com/gpu': 'x' } } }] } })).toBe(0)
    expect(getPodGpuCount({})).toBe(0)
  })
  it('parses K8s quantity suffixes (3000m = 3, 3k = 3000)', () => {
    expect(getPodGpuCount({ spec: { containers: [{ resources: { limits: { 'nvidia.com/gpu': '3000m' } } }] } })).toBe(3)
    expect(getPodGpuCount({ spec: { containers: [{ resources: { limits: { 'nvidia.com/gpu': '3k' } } }] } })).toBe(3000)
  })
})

describe('getEffectiveResources', () => {
  it('merges limits-only keys with explicit requests', () => {
    const resources = {
      requests: { cpu: '100m' },
      limits: { cpu: '200m', 'nvidia.com/gpu': '1' },
    }
    expect(getEffectiveResources(resources)).toEqual({ cpu: '100m', 'nvidia.com/gpu': '1' })
  })
  it('returns empty for missing blocks', () => {
    expect(getEffectiveResources(undefined)).toEqual({})
    expect(getEffectiveResources({})).toEqual({})
  })
})

describe('getNodeGpuCount', () => {
  it('sums allocatable count-like GPU keys without adding shared/vGPU virtual shares', () => {
    const node = {
      status: {
        allocatable: {
          'nvidia.com/gpu': '8',
          'nvidia.com/gpu.shared': '32',
          'nvidia.com/mig-1g.5gb.shared': '16',
          'nvidia.com/vgpu': '16',
          cpu: '64',
        },
      },
    }
    expect(getNodeGpuCount(node)).toBe(8)
  })
  it('returns 0 without GPU keys', () => {
    expect(getNodeGpuCount({ status: { allocatable: { cpu: '64' } } })).toBe(0)
    expect(getNodeGpuCount({})).toBe(0)
  })
})

describe('shared GPU presence and labels for table columns', () => {
  it('identifies shared MIG, shared whole GPU, and vGPU without inflating scalar counts', () => {
    const sharedMigPod = {
      spec: { containers: [{ resources: { limits: { 'nvidia.com/mig-1g.5gb.shared': '2' } } }] },
    }
    expect(getPodGpuCount(sharedMigPod)).toBe(0)
    expect(hasPodGpuPresence(sharedMigPod)).toBe(true)
    expect(getPodSharedGpuLabel(sharedMigPod)).toBe('Shared MIG')

    const vgpuPod = {
      spec: { containers: [{ resources: { limits: { 'nvidia.com/vgpu': '1' } } }] },
    }
    expect(getPodGpuCount(vgpuPod)).toBe(0)
    expect(hasPodGpuPresence(vgpuPod)).toBe(true)
    expect(getPodSharedGpuLabel(vgpuPod)).toBe('vGPU')

    const sharedNode = {
      status: { allocatable: { 'nvidia.com/mig-1g.5gb.shared': '8', cpu: '32' } },
    }
    expect(getNodeGpuCount(sharedNode)).toBe(0)
    expect(hasNodeGpuPresence(sharedNode)).toBe(true)
    expect(getNodeSharedGpuLabel(sharedNode)).toBe('Shared MIG')

    const cpuOnly = { status: { allocatable: { cpu: '32' } } }
    expect(hasNodeGpuPresence(cpuOnly)).toBe(false)
    expect(getNodeSharedGpuLabel(cpuOnly)).toBeUndefined()
  })
})

describe('getExtendedCapacityRows', () => {
  it('excludes the curated standard keys and sorts GPU rows first', () => {
    const capacity = {
      cpu: '64',
      memory: '256Gi',
      pods: '110',
      'ephemeral-storage': '1Ti',
      'hugepages-1Gi': '2Gi',
      'nvidia.com/gpu': '8',
    }
    const allocatable = { ...capacity, 'nvidia.com/gpu': '7' }
    const rows = getExtendedCapacityRows(capacity, allocatable)
    expect(rows.map(r => r.key)).toEqual(['nvidia.com/gpu', 'hugepages-1Gi'])
    expect(rows[0]).toMatchObject({ capacity: '8', allocatable: '7', isGpu: true })
  })
  it('drops all-zero rows (every node advertises hugepages-* as 0)', () => {
    const capacity = { cpu: '4', 'hugepages-2Mi': '0', 'hugepages-1Gi': '0' }
    expect(getExtendedCapacityRows(capacity, capacity)).toEqual([])
  })
  it('handles keys present on only one side', () => {
    const rows = getExtendedCapacityRows({ 'amd.com/gpu': '4' }, {})
    expect(rows).toEqual([{ key: 'amd.com/gpu', capacity: '4', allocatable: undefined, isGpu: true, isAccelerator: true }])
  })
  it('sorts GPUs, then non-GPU accelerators, then other extended resources', () => {
    const rows = getExtendedCapacityRows(
      { 'hugepages-1Gi': '2Gi', 'aws.amazon.com/neuron': '4', 'nvidia.com/gpu': '8' },
      { 'hugepages-1Gi': '2Gi', 'aws.amazon.com/neuron': '4', 'nvidia.com/gpu': '8' },
    )
    expect(rows.map(r => r.key)).toEqual(['nvidia.com/gpu', 'aws.amazon.com/neuron', 'hugepages-1Gi'])
    expect(rows[1]).toMatchObject({ isGpu: false, isAccelerator: true })
    expect(rows[2]).toMatchObject({ isGpu: false, isAccelerator: false })
  })
  it('returns empty for nodes with only standard resources', () => {
    expect(getExtendedCapacityRows({ cpu: '4', memory: '8Gi' }, { cpu: '4' })).toEqual([])
  })
})

describe('accelerator classification and sharing evidence', () => {
  it('recognizes Neuron, TPU, and Gaudi as non-GPU accelerators', () => {
    for (const key of ['aws.amazon.com/neuron', 'aws.amazon.com/neuroncore', 'google.com/tpu', 'habana.ai/gaudi']) {
      expect(isGpuResourceKey(key)).toBe(false)
      expect(isAcceleratorResourceKey(key)).toBe(true)
      expect(getAcceleratorKindLabel(key)).toContain('not a GPU')
    }
    expect(getAcceleratorKindLabel('nvidia.com/gpu')).toBeUndefined()
  })

  it('detects sharing labels using per-resource sharing-strategy, renamed .shared keys, and HAMi/vGPU keys', () => {
    expect(isGpuResourceKey('nvidia.com/gpu.shared')).toBe(true)
    expect(isAcceleratorResourceKey('nvidia.com/gpu.shared')).toBe(true)
    expect(isWholeOrMigGpuKey('nvidia.com/gpu.shared')).toBe(false)
    expect(isWholeOrMigGpuKey('nvidia.com/mig-1g.5gb.shared')).toBe(false)
    expect(isGpuPresenceKey('nvidia.com/mig-1g.5gb.shared')).toBe(true)
    expect(getAcceleratorSharingLabel('nvidia.com/gpu', { 'nvidia.com/gpu.sharing-strategy': 'time-slicing', 'nvidia.com/gpu.replicas': '4' })).toBe('Time-sliced (4×)')
    expect(getAcceleratorSharingLabel('nvidia.com/gpu', { 'nvidia.com/gpu.sharing-strategy': 'mps', 'nvidia.com/gpu.replicas': '4' })).toBe('MPS shared (4×)')
    expect(getAcceleratorSharingLabel('nvidia.com/gpu', { 'nvidia.com/gpu.sharing-strategy': 'mps' })).toBe('MPS shared')
    expect(getAcceleratorSharingLabel('nvidia.com/gpu', { 'nvidia.com/gpu.replicas': '4' })).toBe('Shared (4×)')
    expect(getAcceleratorSharingLabel('nvidia.com/gpu.shared', {})).toBe('Shared')
    // Hardware-capability label alone must NOT imply active MPS sharing on unshared GPUs.
    expect(getAcceleratorSharingLabel('nvidia.com/gpu', { 'nvidia.com/mps.capable': 'true' })).toBeUndefined()
    expect(getAcceleratorSharingLabel('nvidia.com/gpu', {}, { 'hami.io/node-nvidia-register': 'GPU-uuid-1:80000' })).toBe('Shared vGPU (HAMi)')
    expect(getAcceleratorSharingLabel('nvidia.com/mig-1g.5gb', {}, { 'hami.io/node-nvidia-register': 'GPU-uuid-1:80000' })).toBeUndefined()
    expect(getAcceleratorSharingLabel('nvidia.com/gpu', { 'nvidia.com/gpu.replicas': '1' })).toBeUndefined()
    expect(getAcceleratorSharingLabel('nvidia.com/gpu', {})).toBeUndefined()

    // Per-profile MIG sharing labels must not bleed across MIG profiles or from whole-GPU labels.
    const mixedMigLabels = {
      'nvidia.com/gpu.sharing-strategy': 'time-slicing',
      'nvidia.com/gpu.replicas': '4',
      'nvidia.com/mps.capable': 'true',
      'nvidia.com/mig-1g.5gb.sharing-strategy': 'time-slicing',
      'nvidia.com/mig-1g.5gb.replicas': '2',
    }
    expect(getAcceleratorSharingLabel('nvidia.com/mig-1g.5gb', mixedMigLabels)).toBe('Time-sliced (2×)')
    expect(getAcceleratorSharingLabel('nvidia.com/mig-1g.5gb.shared', mixedMigLabels)).toBe('Time-sliced (2×)')
    expect(getAcceleratorSharingLabel('nvidia.com/mig-3g.20gb', mixedMigLabels)).toBeUndefined()
    expect(getAcceleratorSharingLabel('nvidia.com/mig-3g.20gb.shared', mixedMigLabels)).toBe('Shared')

    // vGPU / HAMi fractional keys classify as GPU accelerators with sharing labels,
    // while staying excluded from isWholeOrMigGpuKey so physical GPU counts are never distorted.
    for (const vgpuKey of ['nvidia.com/gpumem', 'nvidia.com/gpucores', 'volcano.sh/vgpu-memory', 'hami.io/gpu-mem']) {
      expect(isVgpuResourceKey(vgpuKey)).toBe(true)
      expect(isGpuResourceKey(vgpuKey)).toBe(true)
      expect(isAcceleratorResourceKey(vgpuKey)).toBe(true)
      expect(isWholeOrMigGpuKey(vgpuKey)).toBe(false)
      expect(getAcceleratorSharingLabel(vgpuKey, {})).toBe('Shared vGPU')
    }
  })

  it('gates scheduled-request polling strictly to accelerator nodes, excluding attachable-volumes-* and hugepages-*', () => {
    expect(hasAcceleratorCapacity(
      { cpu: '4', memory: '8Gi', 'attachable-volumes-aws-ebs': '25' },
      { cpu: '4', memory: '7Gi', 'attachable-volumes-aws-ebs': '25' },
    )).toBe(false)
    expect(hasAcceleratorCapacity(
      { cpu: '4', 'hugepages-1Gi': '2Gi' },
      { cpu: '4', 'hugepages-1Gi': '2Gi' },
    )).toBe(false)
    expect(hasAcceleratorCapacity(
      { cpu: '96', 'nvidia.com/gpu': '8' },
      { cpu: '96', 'nvidia.com/gpu': '8' },
    )).toBe(true)
    expect(hasAcceleratorCapacity(
      { cpu: '96', 'nvidia.com/gpumem': '80000' },
      { cpu: '96', 'nvidia.com/gpumem': '80000' },
    )).toBe(true)
  })
})

describe('workloadRequestsDcgmGpu', () => {
  const template = (resources: any) => ({ spec: { containers: [{ name: 'c', resources }] } })
  it('reads the Pod spec, a template, and a CronJob job template', () => {
    expect(workloadRequestsDcgmGpu({ kind: 'Pod', ...template({ limits: { 'nvidia.com/gpu': '1' } }) })).toBe(true)
    expect(workloadRequestsDcgmGpu({ kind: 'Deployment', spec: { template: template({ limits: { 'nvidia.com/gpumem': '4000' } }) } })).toBe(true)
    expect(workloadRequestsDcgmGpu({ kind: 'CronJob', spec: { jobTemplate: { spec: { template: template({ requests: { 'nvidia.com/mig-1g.5gb': '1' } }) } } } })).toBe(true)
  })
  it('ignores CPU-only, zero, non-NVIDIA GPU and non-GPU accelerator requests', () => {
    expect(workloadRequestsDcgmGpu({ kind: 'Pod', ...template({ limits: { 'amd.com/gpu': '1' } }) })).toBe(false)
    expect(workloadRequestsDcgmGpu({ kind: 'Pod', ...template({ limits: { 'gpu.intel.com/i915': '1' } }) })).toBe(false)
    expect(workloadRequestsDcgmGpu({ kind: 'Deployment', spec: { template: template({ requests: { cpu: '1' } }) } })).toBe(false)
    expect(workloadRequestsDcgmGpu({ kind: 'Pod', ...template({ limits: { 'nvidia.com/gpu': '0' } }) })).toBe(false)
    expect(workloadRequestsDcgmGpu({ kind: 'Pod', ...template({ limits: { 'aws.amazon.com/neuron': '1' } }) })).toBe(false)
    expect(workloadRequestsDcgmGpu({ kind: 'Pod', ...template({ limits: { 'metax-tech.com/gpu': '1' } }) })).toBe(false)
    expect(workloadRequestsDcgmGpu({ kind: 'Pod', ...template({ limits: { 'example.com/gpu.shared': '1' } }) })).toBe(false)
    expect(workloadRequestsDcgmGpu({ kind: 'Pod', ...template({ limits: { 'volcano.sh/vgpu-number': '1' } }) })).toBe(false)
  })
  it('accepts built-in kinds only, so a CRD reusing a Kind name never qualifies', () => {
    const gpu = { template: template({ limits: { 'nvidia.com/gpu': '1' } }) }
    expect(workloadRequestsDcgmGpu({ apiVersion: 'apps/v1', kind: 'Deployment', spec: gpu })).toBe(true)
    expect(workloadRequestsDcgmGpu({ apiVersion: 'v1', kind: 'Pod', ...template({ limits: { 'nvidia.com/gpu': '1' } }) })).toBe(true)
    expect(workloadRequestsDcgmGpu({ apiVersion: 'example.com/v1', kind: 'Deployment', spec: gpu })).toBe(false)
    expect(workloadRequestsDcgmGpu({ apiVersion: 'example.com/v1', kind: 'Pod', ...template({ limits: { 'nvidia.com/gpu': '1' } }) })).toBe(false)
    expect(workloadRequestsDcgmGpu({ apiVersion: 'ray.io/v1', kind: 'RayJob', spec: gpu })).toBe(false)
  })
})

describe('workloadRequestsAccelerator', () => {
  const template = (resources: any) => ({ spec: { containers: [{ name: 'c', resources }] } })
  it('matches any GPU/accelerator extended resource or DRA resourceClaims on built-in workloads', () => {
    expect(workloadRequestsAccelerator({ apiVersion: 'apps/v1', kind: 'Deployment', spec: { template: template({ limits: { 'nvidia.com/gpu': '1' } }) } })).toBe(true)
    expect(workloadRequestsAccelerator({ apiVersion: 'apps/v1', kind: 'Deployment', spec: { template: template({ limits: { 'amd.com/gpu': '1' } }) } })).toBe(true)
    expect(workloadRequestsAccelerator({ apiVersion: 'apps/v1', kind: 'Deployment', spec: { template: template({ limits: { 'aws.amazon.com/neuroncore': '2' } }) } })).toBe(true)
    expect(workloadRequestsAccelerator({ apiVersion: 'apps/v1', kind: 'Deployment', spec: { template: { spec: { resourceClaims: [{ name: 'gpu' }], containers: [{ name: 'c' }] } } } })).toBe(true)
  })
  it('ignores plain CPU deployments, zero requests, and CRDs', () => {
    expect(workloadRequestsAccelerator({ apiVersion: 'apps/v1', kind: 'Deployment', spec: { template: template({ requests: { cpu: '1', memory: '1Gi' } }) } })).toBe(false)
    expect(workloadRequestsAccelerator({ apiVersion: 'v1', kind: 'Pod', ...template({ limits: { 'nvidia.com/gpu': '0' } }) })).toBe(false)
    expect(workloadRequestsAccelerator({ apiVersion: 'example.com/v1', kind: 'Deployment', spec: { template: template({ limits: { 'nvidia.com/gpu': '1' } }) } })).toBe(false)
  })
})

describe('nodeHasDcgmGpuSignals', () => {
  const node = (capacity: Record<string, string>, labels: Record<string, string> = {}) => ({ metadata: { labels }, status: { capacity } })
  it('counts NVIDIA keys, NVIDIA labels and HAMi labels, as the telemetry engine does', () => {
    expect(nodeHasDcgmGpuSignals(node({ 'nvidia.com/gpu': '2' }))).toBe(true)
    expect(nodeHasDcgmGpuSignals(node({ 'nvidia.com/mig-1g.5gb': '7' }))).toBe(true)
    expect(nodeHasDcgmGpuSignals(node({ cpu: '4' }, { 'nvidia.com/gpu.product': 'A100' }))).toBe(true)
    expect(nodeHasDcgmGpuSignals(node({ cpu: '4' }, { 'hami.io/node-handshake': 'Reported' }))).toBe(true)
  })
  it('ignores Volcano vGPU, zero capacity and other vendors', () => {
    expect(nodeHasDcgmGpuSignals(node({ 'volcano.sh/vgpu-number': '10', 'volcano.sh/vgpu-memory': '40000' }))).toBe(false)
    expect(nodeHasDcgmGpuSignals(node({ 'nvidia.com/gpu': '0' }))).toBe(false)
    expect(nodeHasDcgmGpuSignals(node({ 'amd.com/gpu': '1' }))).toBe(false)
  })
})
