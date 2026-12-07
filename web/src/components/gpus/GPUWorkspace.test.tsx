import { describe, expect, it, vi } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { GPUWorkspaceResponse, GPUWorkloadsResponse } from '../../api/gpus'
import { GPUOverview } from './GPUOverview'
import { GPUWorkloads } from './GPUWorkloads'
import { gpusWorkspaceRoute } from './workspaceRoute'
import { parseGPUsRoute } from './routes'

vi.mock('../../contexts/CapabilitiesContext', () => ({
  useCapabilitiesContext: () => ({ features: { gpuWorkspace: true } }),
}))

const sampleWorkspace: GPUWorkspaceResponse = {
  context: 'radar-test-nonprod',
  generatedAt: '2026-12-07T00:00:00Z',
  discovered: true,
  discoverySources: ['nodes', 'pods'],
  onlyOtherAccelerators: false,
  capacityAccessible: true,
  coverage: {
    nodes: { state: 'full' },
    pods: { state: 'full' },
  },
  physicalInventory: {
    total: { value: 12, certainty: 'exact' },
    provableNodes: 3,
    totalGpuNodes: 3,
    unprovableNodes: 0,
  },
  classes: [
    {
      id: 'gpu/nvidia/nvidia-a100-80gb/exclusive/nvidia.com-gpu',
      family: 'gpu',
      vendor: 'NVIDIA',
      product: 'NVIDIA A100 80GB',
      sharing: 'exclusive',
      resourceKey: 'nvidia.com/gpu',
      unit: 'gpu',
      unitLabel: 'GPUs',
      nodes: { value: 2, certainty: 'exact' },
      allocatable: { value: 8, certainty: 'exact' },
      requested: { value: 6, certainty: 'exact' },
      attentionCount: 1,
    },
    {
      id: 'gpu/nvidia/nvidia-l4/time_sliced/nvidia.com-gpu.shared/4x',
      family: 'gpu',
      vendor: 'NVIDIA',
      product: 'NVIDIA L4',
      sharing: 'time_sliced',
      sharingFactor: 4,
      resourceKey: 'nvidia.com/gpu.shared',
      unit: 'share',
      unitLabel: 'shares',
      nodes: { value: 1, certainty: 'exact' },
      singleNodeName: 'demo-l4-1',
      allocatable: { value: 16, certainty: 'exact' },
      requested: { value: 8, certainty: 'exact' },
      attentionCount: 0,
    },
    {
      id: 'accelerator/aws/aws-neuron/unknown/aws.amazon.com-neuron',
      family: 'accelerator',
      vendor: 'AWS',
      product: 'AWS Neuron',
      sharing: 'unknown',
      resourceKey: 'aws.amazon.com/neuron',
      unit: 'neuron_device',
      unitLabel: 'Neuron devices',
      nodes: { value: 1, certainty: 'exact' },
      singleNodeName: 'inf2-1',
      allocatable: { value: 4, certainty: 'exact' },
      requested: { value: 2, certainty: 'exact' },
      attentionCount: 0,
    },
  ],
  attention: [
    {
      id: 'iss-1',
      severity: 'critical',
      reason: 'NodeNotReady',
      title: 'Node demo-a100-1 is NotReady',
      kind: 'Node',
      name: 'demo-a100-1',
      category: 'device',
    },
  ],
  attentionTotal: 6,
  attentionLowerBound: false,
  deviceAttentionCount: 1,
  workloadAttentionCount: 0,
  waiting: {
    pendingGpuPods: { value: 2, certainty: 'exact' },
    linkTarget: 'capacity',
  },
  telemetry: {
    state: 'prometheus_unavailable',
    detail: 'Prometheus is not connected.',
  },
  workloadsInScope: {
    total: 3,
    clusterTotal: 3,
    lowerBound: false,
    selectedNamespaces: [],
  },
}

describe('gpusWorkspaceRoute', () => {
  it('registers under Resources with view namespace scope and titles for sub-screens', () => {
    expect(gpusWorkspaceRoute.id).toBe('gpus')
    expect(gpusWorkspaceRoute.path).toBe('/gpus')
    expect(gpusWorkspaceRoute.navView).toBe('resources')
    expect(gpusWorkspaceRoute.namespaceScope).toBe('view')
    expect(gpusWorkspaceRoute.pageTitle('/gpus')).toBe('GPUs overview')
    expect(gpusWorkspaceRoute.pageTitle('/gpus/devices')).toBe('GPU devices')
    expect(gpusWorkspaceRoute.pageTitle('/gpus/workloads')).toBe('GPU workloads')
    expect(parseGPUsRoute('/gpus/devices').screen).toBe('devices')
    expect(parseGPUsRoute('/gpus/workloads').screen).toBe('workloads')
  })
})

describe('GPUOverview', () => {
  it('renders unit-honest accelerator classes, separates other accelerators, and links to Capacity', () => {
    const html = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={sampleWorkspace}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={[]}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    expect(html).toContain('Accelerator classes')
    expect(html).toContain('NVIDIA A100 80GB')
    expect(html).toContain('NVIDIA L4')
    expect(html).toContain('Time-sliced 4×')
    expect(html).toContain('Other accelerators (not counted as GPUs)')
    expect(html).toContain('AWS Neuron')
    expect(html).toContain('Neuron devices')
    expect(html).toContain('Needs attention')
    expect(html).toContain('+5 more in Issues')
    expect(html).toContain('Open in Capacity')
    expect(html).toContain('GPU activity:')
    expect(html).not.toContain('Coming Soon')
  })

  it('degrades gracefully when list nodes is denied and links to Workloads instead of Capacity', () => {
    const deniedData: GPUWorkspaceResponse = {
      ...sampleWorkspace,
      capacityAccessible: false,
      coverage: {
        nodes: { state: 'denied' },
        pods: { state: 'partial' },
      },
      physicalInventory: {
        total: { value: null, certainty: 'unknown' },
        provableNodes: 0,
        totalGpuNodes: 0,
        unprovableNodes: 0,
      },
      classes: [
        {
          id: 'gpu/nvidia/unknown-no-node-access/unknown/nvidia.com-gpu',
          family: 'gpu',
          vendor: 'NVIDIA',
          product: 'Unknown (no Node access)',
          sharing: 'unknown',
          resourceKey: 'nvidia.com/gpu',
          unit: 'gpu',
          unitLabel: 'GPUs',
          nodes: { value: 1, certainty: 'lower_bound' },
          allocatable: { value: null, certainty: 'unknown' },
          requested: { value: 2, certainty: 'lower_bound' },
          attentionCount: 0,
        },
      ],
      waiting: {
        pendingGpuPods: { value: 1, certainty: 'lower_bound' },
        linkTarget: 'workloads',
      },
    }
    const html = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={deniedData}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={['ml']}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    expect(html).toContain('list Nodes')
    expect(html).toContain('Unknown (no Node access)')
    expect(html).toContain('Sharing unknown')
    expect(html).toContain('View your GPU workloads')
    expect(html).not.toContain('Open in Capacity')
  })
})

describe('GPUWorkloads empty namespace state', () => {
  it('shows ScreenEmptyState with cluster context and Show all namespaces button', () => {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, retryOnMount: false } },
    })
    const emptyPayload: GPUWorkloadsResponse = {
      context: 'radar-test-nonprod',
      generatedAt: '2026-12-07T00:00:00Z',
      items: [],
      total: 0,
      clusterTotal: 4,
      limit: 50,
      offset: 0,
      hasMore: false,
      classes: sampleWorkspace.classes,
      namespaces: ['payments'],
      coverage: { nodes: { state: 'full' }, pods: { state: 'full' } },
      capacityAccessible: true,
    }
    client.setQueryData(
      ['gpus', 'workloads', '/api', 'payments', '', '', 50, 0],
      emptyPayload,
    )
    const html = renderToStaticMarkup(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/gpus/workloads']}>
          <GPUWorkloads
            namespaces={['payments']}
            onClearNamespaces={() => {}}
            onInspect={() => {}}
            inspected={null}
          />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(html).toContain('No GPU workloads in namespace payments')
    expect(html).toContain('4 active GPU workloads in other namespaces')
    expect(html).toContain('Show all namespaces')
  })
})
