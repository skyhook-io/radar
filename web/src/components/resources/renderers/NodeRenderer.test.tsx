import { describe, expect, it, vi, beforeEach } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter } from 'react-router-dom'

const useNodeAllocatedMock = vi.fn()
const useNodeGPUTelemetryMock = vi.fn()
const nodeLimitsSupport = { current: 'supported' as 'supported' | 'unsupported' | 'unknown' }

vi.mock('../../../api/gpus', () => ({
  useNodeGPUTelemetry: (...args: unknown[]) => useNodeGPUTelemetryMock(...args),
  useNodeGPUAdvisory: () => ({ on: false, validation: false, data: undefined }),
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
    useRadarFeature: (feature: string) => ({ support: feature === 'nodeLimits' ? nodeLimitsSupport.current : 'supported' }),
  }
})

import { NodeRenderer } from './NodeRenderer'

describe('web NodeRenderer /allocated polling', () => {
  beforeEach(() => {
    useNodeAllocatedMock.mockReset()
    useNodeGPUTelemetryMock.mockReset()
    nodeLimitsSupport.current = 'supported'
    useNodeGPUTelemetryMock.mockReturnValue({ supported: true, data: undefined, isLoading: true, error: null })
    useNodeAllocatedMock.mockReturnValue({
      data: undefined,
      isError: false,
      error: null,
      unsupported: false,
      upgrade: null,
      checking: false,
      unavailable: false,
      errorMessage: undefined,
    })
  })

  it('fetches /allocated on CPU-only nodes as well as nodes with non-accelerator extended resources', () => {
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

    expect(useNodeAllocatedMock).toHaveBeenCalledWith('ip-10-0-26-7.ec2.internal', 'uid-eks-cpu')
  })

  it('fetches /allocated with nodeUid on accelerator nodes', () => {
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

    expect(useNodeAllocatedMock).toHaveBeenCalledWith('demo-a100-1', 'uid-a100-1')
  })

  it('forwards loading and capability/fetch unavailable states to CPU and Memory Requested rows', () => {
    const cpuNode = {
      metadata: { name: 'cpu-node-1', uid: 'uid-cpu-1', labels: {} },
      spec: {},
      status: {
        nodeInfo: {},
        capacity: { cpu: '4', memory: '8Gi', pods: '110' },
        allocatable: { cpu: '4', memory: '7Gi', pods: '110' },
        conditions: [],
      },
    }

    useNodeAllocatedMock.mockReturnValue({
      data: undefined,
      isError: false,
      error: null,
      unsupported: false,
      upgrade: null,
      checking: true,
      unavailable: false,
      errorMessage: undefined,
    })
    const loadingHtml = renderToStaticMarkup(
      <MemoryRouter>
        <NodeRenderer data={cpuNode} />
      </MemoryRouter>,
    )
    expect(loadingHtml).toContain('<span aria-hidden="true">–</span><span class="sr-only">CPU requested: loading</span>')
    expect(loadingHtml).toContain('<span aria-hidden="true">–</span><span class="sr-only">Memory requested: loading</span>')
    expect(loadingHtml).toContain('<span aria-hidden="true">–</span><span class="sr-only">Pods scheduled: loading</span>')
    expect(loadingHtml).toContain('<span aria-hidden="true">–</span><span class="sr-only">Ephemeral storage requested: loading</span>')

    useNodeAllocatedMock.mockReturnValue({
      data: undefined,
      isError: false,
      error: null,
      unsupported: false,
      upgrade: null,
      checking: false,
      unavailable: true,
      errorMessage: 'Failed to check server capabilities',
    })
    const capErrHtml = renderToStaticMarkup(
      <MemoryRouter>
        <NodeRenderer data={cpuNode} />
      </MemoryRouter>,
    )
    expect(capErrHtml).toContain('Unavailable')
    expect(capErrHtml).toContain('Pod requests unavailable: Failed to check server capabilities')
  })

  it('asks for GPU telemetry only on GPU nodes and hides the section on an older Radar', () => {
    const node = (capacity: Record<string, string>, labels: Record<string, string> = {}) => ({
      metadata: { name: 'n1', uid: 'u1', labels },
      spec: {},
      status: { nodeInfo: {}, capacity, allocatable: capacity, conditions: [] },
    })
    const render = (data: any) => renderToStaticMarkup(<MemoryRouter><NodeRenderer data={data} /></MemoryRouter>)

    expect(render(node({ cpu: '4', 'aws.amazon.com/neuron': '1' }))).not.toContain('GPU activity')
    expect(useNodeGPUTelemetryMock).toHaveBeenLastCalledWith('n1', false)
    expect(render(node({ cpu: '4', 'amd.com/gpu': '1' }))).not.toContain('GPU activity')
    expect(useNodeGPUTelemetryMock).toHaveBeenLastCalledWith('n1', false)

    expect(render(node({ cpu: '4', 'nvidia.com/gpu': '2' }))).toContain('GPU activity')
    expect(useNodeGPUTelemetryMock).toHaveBeenLastCalledWith('n1', true)

    expect(render(node({ cpu: '4' }, { 'hami.io/node-handshake': 'Reported' }))).toContain('GPU activity')
    expect(useNodeGPUTelemetryMock).toHaveBeenLastCalledWith('n1', true)
    expect(render(node({ cpu: '4', 'volcano.sh/vgpu-number': '10' }))).not.toContain('GPU activity')
    expect(useNodeGPUTelemetryMock).toHaveBeenLastCalledWith('n1', false)

    useNodeGPUTelemetryMock.mockReturnValue({ supported: false, data: undefined, isLoading: false, error: null })
    expect(render(node({ cpu: '4', 'nvidia.com/gpu': '2' }))).not.toContain('GPU activity')
  })

  it('shows the limits row only while the connected Radar may report limits', () => {
    const cpuNode = {
      metadata: { name: 'cpu-node-1', uid: 'uid-cpu-1', labels: {} },
      spec: {},
      status: { nodeInfo: {}, capacity: { cpu: '4', memory: '8Gi', pods: '110' }, allocatable: { cpu: '4', memory: '8Gi', pods: '110' }, conditions: [] },
    }
    useNodeAllocatedMock.mockReturnValue({
      data: {
        node: 'cpu-node-1', nodeUid: 'uid-cpu-1', certainty: 'exact', generatedAt: '2026-12-06T00:00:00Z',
        podCoverage: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
        requests: { cpu: '1', memory: '2Gi' }, limits: { cpu: '6', memory: '4Gi' }, unlimitedPods: { cpu: 0, memory: 0 },
      },
      isError: false, error: null, unsupported: false, upgrade: null, checking: false, unavailable: false, errorMessage: undefined,
    })
    const render = () => renderToStaticMarkup(<MemoryRouter><NodeRenderer data={cpuNode} /></MemoryRouter>)

    expect(render()).toContain('aria-label="CPU limits: 6 cores (Summed Pod limits. Limits can exceed allocatable; they are not enforced per node. 150% of allocatable.)"')
    nodeLimitsSupport.current = 'unknown'
    expect(render()).toContain('CPU limits: 6 cores')
    nodeLimitsSupport.current = 'unsupported'
    expect(render()).not.toContain('Limits')

    nodeLimitsSupport.current = 'unknown'
    useNodeAllocatedMock.mockReturnValue({
      data: undefined, isError: false, error: null, unsupported: false, upgrade: null, checking: true, unavailable: false, errorMessage: undefined,
    })
    expect(render()).toContain('<span class="sr-only">CPU limits: loading</span>')
  })
})
