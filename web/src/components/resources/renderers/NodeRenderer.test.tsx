import { describe, expect, it, vi, beforeEach } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter } from 'react-router-dom'

const useNodeAllocatedMock = vi.fn()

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
})
