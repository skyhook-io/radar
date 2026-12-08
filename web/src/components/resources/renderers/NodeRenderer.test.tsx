import { describe, expect, it, vi, beforeEach } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter } from 'react-router-dom'

const useNodeAllocatedMock = vi.fn()
const useNodeGPUTelemetryMock = vi.fn()

vi.mock('../../../api/gpus', () => ({
  useNodeGPUTelemetry: (...args: unknown[]) => useNodeGPUTelemetryMock(...args),
}))

vi.mock('../../../api/client', async () => {
  return {
    getVisibleLiveMetrics: () => undefined,
    isLiveMetricsUnavailable: () => false,
    shouldFetchLiveMetrics: () => false,
    useNodeAllocated: (...args: unknown[]) => useNodeAllocatedMock(...args),
    useNodeRemovalPlan: () => ({ data: undefined, isLoading: false, error: null }),
    useNodeMetrics: () => ({ data: undefined }),
    useNodeMetricsHistory: () => ({ data: undefined, isFetched: false, isError: false }),
    usePrometheusResourceMetrics: () => ({ data: undefined, isLoading: false, error: null }),
    usePrometheusStatus: () => ({ data: undefined }),
  }
})

import { NodeRenderer } from './NodeRenderer'

describe('web NodeRenderer /allocated polling gate', () => {
  beforeEach(() => {
    useNodeAllocatedMock.mockReset()
    useNodeGPUTelemetryMock.mockReset()
    useNodeGPUTelemetryMock.mockReturnValue({ supported: true, data: undefined, isLoading: true, error: null })
    useNodeAllocatedMock.mockReturnValue({
      data: undefined,
      isError: false,
      error: null,
      unsupported: false,
      upgrade: null,
    })
  })

  it('does not fetch /allocated on CPU-only nodes with attachable-volumes-aws-ebs or hugepages-*', () => {
    const eksCpuNode = {
      metadata: { name: 'ip-10-0-26-7.ec2.internal', uid: 'uid-eks-cpu', labels: {} },
      spec: {},
      status: {
        nodeInfo: {},
        capacity: { cpu: '2', memory: '8Gi', pods: '80', 'attachable-volumes-aws-ebs': '25', 'hugepages-1Gi': '2Gi' },
        allocatable: { cpu: '1930m', memory: '7Gi', pods: '80', 'attachable-volumes-aws-ebs': '25', 'hugepages-1Gi': '2Gi' },
        conditions: [],
      },
    }

    renderToStaticMarkup(
      <MemoryRouter>
        <NodeRenderer data={eksCpuNode} />
      </MemoryRouter>,
    )

    expect(useNodeAllocatedMock).toHaveBeenCalledWith('ip-10-0-26-7.ec2.internal', 'uid-eks-cpu', false)
  })

  it('enables /allocated with nodeUid on accelerator nodes', () => {
    const gpuNode = {
      metadata: { name: 'demo-a100-1', uid: 'uid-a100-1', labels: {} },
      spec: {},
      status: {
        nodeInfo: {},
        capacity: { cpu: '96', memory: '1100Gi', pods: '110', 'nvidia.com/gpu': '8' },
        allocatable: { cpu: '96', memory: '1100Gi', pods: '110', 'nvidia.com/gpu': '8' },
        conditions: [],
      },
    }

    renderToStaticMarkup(
      <MemoryRouter>
        <NodeRenderer data={gpuNode} />
      </MemoryRouter>,
    )

    expect(useNodeAllocatedMock).toHaveBeenCalledWith('demo-a100-1', 'uid-a100-1', true)
  })

  it('asks for GPU telemetry only on GPU nodes and hides the section on an older Radar', () => {
    const node = (capacity: Record<string, string>) => ({
      metadata: { name: 'n1', uid: 'u1', labels: {} },
      spec: {},
      status: { nodeInfo: {}, capacity, allocatable: capacity, conditions: [] },
    })
    const render = (data: any) => renderToStaticMarkup(<MemoryRouter><NodeRenderer data={data} /></MemoryRouter>)

    expect(render(node({ cpu: '4', 'aws.amazon.com/neuron': '1' }))).not.toContain('GPU Utilization')
    expect(useNodeGPUTelemetryMock).toHaveBeenLastCalledWith('n1', false)
    expect(render(node({ cpu: '4', 'amd.com/gpu': '1' }))).not.toContain('GPU Utilization')
    expect(useNodeGPUTelemetryMock).toHaveBeenLastCalledWith('n1', false)

    expect(render(node({ cpu: '4', 'nvidia.com/gpu': '2' }))).toContain('GPU Utilization')
    expect(useNodeGPUTelemetryMock).toHaveBeenLastCalledWith('n1', true)

    useNodeGPUTelemetryMock.mockReturnValue({ supported: false, data: undefined, isLoading: false, error: null })
    expect(render(node({ cpu: '4', 'nvidia.com/gpu': '2' }))).not.toContain('GPU Utilization')
  })
})
