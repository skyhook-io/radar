// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { describe, expect, it, vi } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  normalizeGPUWorkspaceResponse,
  type GPUDevicesResponse,
  type GPUWorkspaceResponse,
  type GPUWorkloadsResponse,
} from '../../api/gpus'
import { GPUDevices } from './GPUDevices'
import { GPUOverview } from './GPUOverview'
import { GPUView } from './GPUView'
import { GPUWorkloads } from './GPUWorkloads'
import { DeviceHealthDot } from './shared'

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

vi.mock('../../contexts/CapabilitiesContext', () => ({
  useCapabilitiesContext: () => ({ features: { gpuWorkspace: true } }),
}))

const sampleWorkspace: GPUWorkspaceResponse = {
  context: 'radar-test-nonprod',
  generatedAt: '2026-12-07T00:00:00Z',
  discovered: true,
  discoverySources: ['nodes', 'pods'],
  coverage: {
    nodes: { state: 'full' },
    pods: { state: 'full' },
  },
  physicalInventory: {
    total: { value: 12, certainty: 'exact' },
    provableNodes: 3,
    observedGpuNodes: 3,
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
      unallocated: { value: 2, certainty: 'exact' },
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
      unallocated: { value: 8, certainty: 'exact' },
      attentionCount: 0,
    },
    {
      id: 'other_accelerator/aws/aws-neuron/unknown/aws.amazon.com-neuron',
      family: 'other_accelerator',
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
      unallocated: { value: 2, certainty: 'exact' },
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
    unscheduledGpuPods: { value: 2, certainty: 'exact' },
    unscheduledGpuRequests: { value: 4, certainty: 'exact' },
    kueueAwaitingWorkloads: { value: 3, certainty: 'exact' },
  },
  prometheus: {
    state: 'absent',
    detail: 'Prometheus is not connected.',
  },
  workloadsInScope: {
    total: 3,
    lowerBound: false,
    selectedNamespaces: [],
  },
  holders: {
    byWorkload: [
      {
        ref: { kind: 'Deployment', group: 'apps', namespace: 'ml', name: 'llama3-finetune' },
        pods: 2,
        gpus: 4,
        product: 'NVIDIA A100 SXM4 80GB',
      },
      {
        ref: { kind: 'StatefulSet', group: 'apps', namespace: 'inference', name: 'vllm-chat' },
        pods: 1,
        gpus: 2,
        product: 'NVIDIA A100 80GB',
      },
    ],
    totalWorkloads: 2,
    byNamespace: [
      {
        namespace: 'ml',
        workloads: 1,
        pods: 2,
        gpus: 4,
        product: 'NVIDIA A100 80GB',
      },
      {
        namespace: 'inference',
        workloads: 1,
        pods: 1,
        gpus: 2,
        product: 'NVIDIA A100 80GB',
      },
    ],
    totalNamespaces: 2,
    lowerBound: false,
  },
  capacityDemandAccessible: true,
}

describe('GPUOverview', () => {
  it('renders headline summary, fixed-scale class bars, own-units separation, inline attention, and bound holders', () => {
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
    expect(html).toContain('8 whole GPUs')
    expect(html).toContain('6 requested')
    expect(html).toContain('2 unallocated')
    expect(html).toContain('2 GPU pods pending')
    expect(html).toContain('4 GPU requests')
    expect(html).toContain('NVIDIA A100 80GB')
    expect(html).toContain('width:75%')
    expect(html).toContain('1 issue')
    expect(html).toContain('Separate units · excluded from headline')
    expect(html).toContain('NVIDIA L4')
    expect(html).toContain('Time-sliced 4×')
    expect(html).toContain('AWS Neuron')
    expect(html).toContain('Neuron devices')
    expect(html).not.toContain('partitioned/shared')
    expect(html).toContain('Needs attention')
    expect(html).toContain('Showing 1 of 6 GPU issues')
    expect(html).toContain('Open all Issues')
    expect(html).toContain('3 GPU workloads awaiting Kueue')
    expect(html).toContain('Who holds GPUs')
    expect(html).toContain('Ranked by confirmed whole GPUs · bars scaled to largest')
    expect(html).toContain('llama3-finetune')
    expect(html).toContain('Deployment · ml · 2 pods')
    expect(html).toContain('4 × A100 80GB')
    expect(html).toContain('Prometheus:')
    expect(html).toContain('not connected')
    expect(html).not.toContain('>Set up<')
    expect(html).not.toContain('Coming Soon')
    expect(html).toContain('shadow-theme-sm')
    expect(html).toContain('aria-pressed="true"')
    expect(html).not.toContain('role="tab"')
  })

  it('keeps identical percentage bars equal across classes, leads with issue title over message, and renders folded pod metadata', () => {
    const multiClass: GPUWorkspaceResponse = {
      ...sampleWorkspace,
      classes: [
        {
          id: 'h100',
          family: 'gpu',
          vendor: 'NVIDIA',
          product: 'NVIDIA H100',
          sharing: 'exclusive',
          resourceKey: 'nvidia.com/gpu',
          unit: 'gpu',
          unitLabel: 'GPUs',
          nodes: { value: 4, certainty: 'exact' },
          allocatable: { value: 32, certainty: 'exact' },
          requested: { value: 28, certainty: 'exact' },
          unallocated: { value: 4, certainty: 'exact' },
          notAllocatable: 2,
          attentionCount: 2,
        },
        {
          id: 'a100',
          family: 'gpu',
          vendor: 'NVIDIA',
          product: 'NVIDIA A100',
          sharing: 'exclusive',
          resourceKey: 'nvidia.com/gpu',
          unit: 'gpu',
          unitLabel: 'GPUs',
          nodes: { value: 2, certainty: 'exact' },
          allocatable: { value: 16, certainty: 'exact' },
          requested: { value: 14, certainty: 'exact' },
          unallocated: { value: 2, certainty: 'exact' },
          attentionCount: 0,
        },
      ],
      attention: [
        {
          id: 'iss-fold',
          severity: 'critical',
          reason: 'Unschedulable',
          title: 'Insufficient nvidia.com/gpu (ReplicaSet 16Gi diagnosis)',
          message: '0/4 nodes are available: 4 Insufficient nvidia.com/gpu.',
          kind: 'Deployment',
          group: 'apps',
          namespace: 'ml',
          name: 'llm-inference',
          category: 'workload',
          affectedCount: 2,
          requestedGpus: 4,
          waitingSince: new Date(Date.now() - 10 * 60_000).toISOString(),
        },
      ],
      attentionTotal: 1,
    }
    const html = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={multiClass}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={[]}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    const widthMatches = html.match(/width:87\.5%/g) ?? []
    expect(widthMatches.length).toBe(2)
    expect(html).toContain('2 GPUs not allocatable')
    expect(html).toContain('2 issues')
    expect(html).toContain('2 pods')
    expect(html).toContain('4 GPU requests')
    expect(html).toContain('waiting ')
    expect(html).toContain('ReplicaSet 16Gi diagnosis')
    expect(html).toContain('0/4 nodes are available: 4 Insufficient nvidia.com/gpu.')
    // Needs attention rows use StatusDot + accessible sr-only severity, monochrome kind tag,
    // cause before inline dot-separated metadata, and zero colored badge pills inside the row.
    const attentionListStart = html.indexOf('id="gpu-needs-attention-list"')
    const attentionSectionEnd = html.indexOf('</section>', attentionListStart)
    const attentionListHtml = html.slice(attentionListStart, attentionSectionEnd)
    expect(attentionListHtml).toContain('<span class="sr-only">Critical</span>')
    expect(attentionListHtml).toContain('bg-theme-elevated px-1.5 py-0.5 text-[10px] font-medium text-theme-text-tertiary">Deployment</span>')
    expect(attentionListHtml.indexOf('ReplicaSet 16Gi diagnosis')).toBeLessThan(
      attentionListHtml.indexOf('2 pods'),
    )
    expect(attentionListHtml).toContain('<span aria-hidden="true">·</span>')
    expect(attentionListHtml).not.toContain('bg-purple')
    expect(attentionListHtml).not.toContain('status-degraded')
    expect(attentionListHtml).not.toContain('status-unhealthy')
  })

  it('shows pending demand on a zero-supply cluster and qualifies empty states under partial coverage', () => {
    const zeroSupply: GPUWorkspaceResponse = {
      ...sampleWorkspace,
      classes: [],
      attention: [],
      attentionTotal: 0,
      attentionLowerBound: true,
      holders: {
        byWorkload: [],
        totalWorkloads: 0,
        byNamespace: [],
        totalNamespaces: 0,
        lowerBound: true,
      },
    }
    const html = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={zeroSupply}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={[]}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    expect(html).toContain('2 GPU pods pending')
    expect(html).toContain('4 GPU requests')
    expect(html).toContain('No active GPU Pod or Node issues observed in readable scope.')
    expect(html).toContain('No bound GPU workloads observed in readable scope')
  })

  it('degrades gracefully when list nodes is denied and omits fabricated unallocated count', () => {
    const deniedData: GPUWorkspaceResponse = {
      ...sampleWorkspace,
      coverage: {
        nodes: { state: 'denied' },
        pods: { state: 'partial' },
      },
      physicalInventory: {
        total: { value: null, certainty: 'unknown' },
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
          unallocated: { value: null, certainty: 'unknown' },
          attentionCount: 0,
        },
      ],
      waiting: {
        unscheduledGpuPods: { value: 1, certainty: 'lower_bound' },
        unscheduledGpuRequests: { value: 1, certainty: 'lower_bound' },
      },
      holders: {
        byWorkload: [],
        totalWorkloads: 0,
        byNamespace: [],
        totalNamespaces: 0,
        lowerBound: true,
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
    expect(html).toContain('No bound GPU workloads observed in readable scope (ml).')
    expect(html).toContain('None seen in readable scope')
    expect(html).not.toContain('Queues in Capacity')
    expect(html).not.toContain('unallocated')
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
      visibleTotal: 4,
      limit: 50,
      offset: 0,
      hasMore: false,
      classes: sampleWorkspace.classes,
      selectedNamespaces: ['payments'],
      coverage: { nodes: { state: 'full' }, pods: { state: 'full' } },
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
    expect(html).toContain('4 active GPU workloads observed in other readable namespaces')
    expect(html).toContain('Show all namespaces')
  })

  it('does not claim definitive empty namespace when Pod coverage is denied', () => {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, retryOnMount: false } },
    })
    const deniedPayload: GPUWorkloadsResponse = {
      context: 'radar-test-nonprod',
      generatedAt: '2026-12-07T00:00:00Z',
      items: [],
      total: 0,
      visibleTotal: 0,
      limit: 50,
      offset: 0,
      hasMore: false,
      classes: sampleWorkspace.classes,
      selectedNamespaces: ['payments'],
      coverage: { nodes: { state: 'full' }, pods: { state: 'denied' } },
    }
    client.setQueryData(
      ['gpus', 'workloads', '/api', 'payments', '', '', 50, 0],
      deniedPayload,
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
    expect(html).not.toContain('No GPU workloads in namespace payments')
    expect(html).toContain('Pod visibility is limited')
  })

  it('does not claim definitive empty namespace when partial Pod coverage omits that namespace from allowedNamespaces', () => {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, retryOnMount: false } },
    })
    const partialPayload: GPUWorkloadsResponse = {
      context: 'radar-test-nonprod',
      generatedAt: '2026-12-07T00:00:00Z',
      items: [],
      total: 0,
      visibleTotal: 1,
      limit: 50,
      offset: 0,
      hasMore: false,
      classes: sampleWorkspace.classes,
      selectedNamespaces: ['payments'],
      coverage: {
        nodes: { state: 'full' },
        pods: { state: 'partial', allowedNamespaces: ['ml'] },
      },
    }
    client.setQueryData(
      ['gpus', 'workloads', '/api', 'payments', '', '', 50, 0],
      partialPayload,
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
    expect(html).not.toContain('No GPU workloads in namespace payments')
    expect(html).toContain('Pod visibility is limited')
  })

  it('renders offset pagination controls for large fleets (>200 rows)', () => {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, retryOnMount: false } },
    })
    const pagedDevices: GPUDevicesResponse = {
      context: 'radar-test-nonprod',
      generatedAt: '2026-12-07T00:00:00Z',
      items: [
        {
          id: 'gpu-a100-1/nvidia.com/gpu',
          nodeName: 'gpu-a100-1',
          nodeAccessible: true,
          classId: sampleWorkspace.classes[0].id,
          family: 'gpu',
          vendor: 'NVIDIA',
          product: 'NVIDIA A100 80GB',
          sharing: 'exclusive',
          resourceKey: 'nvidia.com/gpu',
          unit: 'gpu',
          unitLabel: 'GPUs',
          allocatable: { value: 8, certainty: 'exact' },
          requested: { value: 4, certainty: 'exact' },
          pods: { value: 2, certainty: 'exact' },
          nodeReady: true,
          issues: [],
        },
      ],
      total: 240,
      limit: 50,
      offset: 0,
      hasMore: true,
      classes: sampleWorkspace.classes,
      coverage: { nodes: { state: 'full' }, pods: { state: 'full' } },
    }
    client.setQueryData(['gpus', 'devices', '/api', '', '', 50, 0], pagedDevices)
    const html = renderToStaticMarkup(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/gpus/devices']}>
          <GPUDevices onInspect={() => {}} inspected={null} />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(html).toContain('Showing 1–1 of 240')
    expect(html).toContain('Previous')
    expect(html).toContain('Next')
  })
})

describe('GPUView coverage-aware empty states', () => {
  it('shows incomplete-coverage message instead of No GPUs detected when nodes/pods are denied', () => {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, retryOnMount: false } },
    })
    const incompleteWorkspace: GPUWorkspaceResponse = {
      ...sampleWorkspace,
      discovered: false,
      discoverySources: [],
      classes: [],
      coverage: {
        nodes: { state: 'denied' },
        pods: { state: 'denied' },
      },
    }
    client.setQueryData(['gpus', 'workspace', '/api', ''], incompleteWorkspace)
    const html = renderToStaticMarkup(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/gpus']}>
          <GPUView
            namespaces={[]}
            selectedResource={null}
            onOpenResource={() => {}}
            onCloseResource={() => {}}
            onClearNamespaces={() => {}}
          />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(html).toContain('Could not verify GPU inventory')
    expect(html).not.toContain('No GPUs detected')
  })

  it('renders full-width standalone view with in-page Overview/Devices/Workloads tabs (no ResourcesSidebar)', () => {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, retryOnMount: false } },
    })
    client.setQueryData(['gpus', 'workspace', '/api', ''], sampleWorkspace)
    const html = renderToStaticMarkup(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/gpus']}>
          <GPUView
            namespaces={[]}
            selectedResource={null}
            onOpenResource={() => {}}
            onCloseResource={() => {}}
            onClearNamespaces={() => {}}
          />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(html).toContain('aria-label="GPUs sections"')
    expect(html).toContain('>Overview<')
    expect(html).toContain('>Devices<')
    expect(html).toContain('>Workloads<')
    expect(html).not.toContain('Filter resources')
    expect(html).not.toContain('Integrations')
  })

  it('shows honest connected Prometheus copy when Prometheus is connected', () => {
    const connected: GPUWorkspaceResponse = {
      ...sampleWorkspace,
      prometheus: {
        state: 'connected',
        detail: 'Prometheus is connected; live DCGM Exporter GPU utilization is not queried in this view yet.',
      },
    }
    const html = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={connected}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={[]}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    expect(html).toContain('Prometheus:')
    expect(html).toContain('connected')
    expect(html).not.toContain('>Set up<')
    expect(html).not.toContain('>Settings<')
  })

  it('does not claim No GPUs detected when DRA ResourceSlices are denied or syncing', () => {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, retryOnMount: false } },
    })
    const draDeniedWorkspace: GPUWorkspaceResponse = {
      ...sampleWorkspace,
      discovered: false,
      discoverySources: [],
      classes: [],
      coverage: {
        nodes: { state: 'full' },
        pods: { state: 'full' },
        resourceSlices: { state: 'denied' },
      },
    }
    client.setQueryData(['gpus', 'workspace', '/api', ''], draDeniedWorkspace)
    const html = renderToStaticMarkup(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/gpus']}>
          <GPUView
            namespaces={[]}
            selectedResource={null}
            onOpenResource={() => {}}
            onCloseResource={() => {}}
            onClearNamespaces={() => {}}
          />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(html).toContain('Could not verify GPU inventory')
    expect(html).not.toContain('No GPUs detected')
  })

  it('shows explicit error state with Retry on GPUDevices and GPUWorkloads initial query failure', () => {
    const devClient = new QueryClient({
      defaultOptions: { queries: { retry: false, retryOnMount: false } },
    })
    devClient.getQueryCache().build(devClient, {
      queryKey: ['gpus', 'devices', '/api', '', '', 50, 0],
    }).setState({
      status: 'error',
      error: new Error('Service unavailable (503)'),
      fetchStatus: 'idle',
    })
    const devHtml = renderToStaticMarkup(
      <QueryClientProvider client={devClient}>
        <MemoryRouter initialEntries={['/gpus/devices']}>
          <GPUDevices onInspect={() => {}} inspected={null} />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(devHtml).toContain('Could not load GPU devices')
    expect(devHtml).toContain('Service unavailable (503)')
    expect(devHtml).toContain('Retry')
    expect(devHtml).not.toContain('No GPU devices match this filter')

    const wlClient = new QueryClient({
      defaultOptions: { queries: { retry: false, retryOnMount: false } },
    })
    wlClient.getQueryCache().build(wlClient, {
      queryKey: ['gpus', 'workloads', '/api', 'payments', '', '', 50, 0],
    }).setState({
      status: 'error',
      error: new Error('Forbidden (403)'),
      fetchStatus: 'idle',
    })
    const wlHtml = renderToStaticMarkup(
      <QueryClientProvider client={wlClient}>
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
    expect(wlHtml).toContain('Could not load GPU workloads')
    expect(wlHtml).toContain('Forbidden (403)')
    expect(wlHtml).toContain('Retry')
  })

  it('renders non-node-local DRA pool rows as DRA pools rather than unreadable nodes', () => {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, retryOnMount: false } },
    })
    const poolDevices: GPUDevicesResponse = {
      context: 'radar-test-nonprod',
      generatedAt: '2026-12-07T00:00:00Z',
      items: [
        {
          id: 'dra/fabric-pool-a/gpu.nvidia.com',
          nodeName: '',
          poolName: 'fabric-pool-a',
          nodeAccessible: false,
          classId: 'gpu/nvidia/nvidia-b200/dra/dra-gpu.nvidia.com/deadbeef',
          family: 'gpu',
          vendor: 'NVIDIA',
          product: 'NVIDIA B200',
          sharing: 'dra',
          resourceKey: 'dra:gpu.nvidia.com',
          unit: 'dra_device',
          unitLabel: 'DRA devices',
          allocatable: { value: 8, certainty: 'exact' },
          requested: { value: null, certainty: 'unknown' },
          pods: { value: null, certainty: 'unknown' },
          issues: [],
        },
      ],
      total: 1,
      limit: 50,
      offset: 0,
      hasMore: false,
      classes: [],
      coverage: { nodes: { state: 'full' }, pods: { state: 'full' }, resourceSlices: { state: 'full' } },
    }
    client.setQueryData(['gpus', 'devices', '/api', '', '', 50, 0], poolDevices)
    const html = renderToStaticMarkup(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/gpus/devices']}>
          <GPUDevices onInspect={() => {}} inspected={null} />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(html).toContain('Pool: fabric-')
    expect(html).toContain('>pool-<')
    expect(html).toContain('DRA pool')
    expect(html).toContain('1 pool')
    expect(html).not.toContain('Node unreadable')
    expect(html).not.toContain('1 node')
  })

  it('omits role="meter" and shows dashed unavailable track whenever unallocated is unknown (even without notAllocatable)', () => {
    const unknownOcc: GPUWorkspaceResponse = {
      ...sampleWorkspace,
      coverage: {
        nodes: { state: 'full' },
        pods: { state: 'partial' },
      },
      classes: [
        {
          ...sampleWorkspace.classes[0],
          requested: { value: 8, certainty: 'lower_bound' },
          unallocated: { value: null, certainty: 'unknown' },
        },
      ],
    }
    const html = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={unknownOcc}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={[]}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    expect(html).not.toContain('role="meter"')
    expect(html).toContain('border-dashed')
    expect(html).toContain('allocation unavailable')
  })

  it('keeps unconfirmed-sharing holders neutral and hides empty bar tracks on shared-only fleets', () => {
    const unconfirmedAndMig: GPUWorkspaceResponse = {
      ...sampleWorkspace,
      holders: {
        byWorkload: [
          {
            ref: { kind: 'Job', group: 'batch', namespace: 'ml', name: 'unlabeled-job' },
            pods: 1,
            gpus: 0,
            otherUnits: [{ unit: 'unknown', unitLabel: 'GPU units', quantity: 4 }],
          },
        ],
        totalWorkloads: 1,
        byNamespace: [],
        totalNamespaces: 0,
        lowerBound: false,
      },
    }
    const unconfirmedHtml = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={unconfirmedAndMig}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={[]}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    expect(unconfirmedHtml).toContain('4 GPU units')
    expect(unconfirmedHtml).not.toContain('4 × A100 80GB')

    const migOnly: GPUWorkspaceResponse = {
      ...sampleWorkspace,
      holders: {
        byWorkload: [
          {
            ref: { kind: 'Deployment', group: 'apps', namespace: 'ml', name: 'mig-svc' },
            pods: 1,
            gpus: 0,
            otherUnits: [{ unit: 'mig_slice', unitLabel: '1g.10gb slices', quantity: 3 }],
          },
        ],
        totalWorkloads: 1,
        byNamespace: [],
        totalNamespaces: 0,
        lowerBound: false,
      },
    }
    const migHtml = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={migOnly}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={[]}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    expect(migHtml).toContain('3 1g.10gb slices')
    expect(migHtml).not.toContain('bg-accent/85')
  })

  it('navigates namespace drill-down via URL and routes Issues via issueTarget while preserving namespace filter', () => {
    let latestLocation = ''
    function LocationProbe() {
      const loc = useLocation()
      latestLocation = `${loc.pathname}${loc.search}`
      return null
    }
    function AppShellHarness({ initialNs }: { initialNs: string[] }) {
      return (
        <>
          <GPUOverview
            data={attentionWithTarget}
            dataUpdatedAt={Date.now()}
            isRefetchError={false}
            refetchError={null}
            namespaces={initialNs}
            onInspect={() => {}}
            inspected={null}
          />
          <LocationProbe />
        </>
      )
    }
    const attentionWithTarget: GPUWorkspaceResponse = {
      ...sampleWorkspace,
      attention: [
        {
          id: 'redacted:a1b2c3d4e5f60708',
          severity: 'warning',
          reason: 'Unschedulable',
          title: 'Insufficient nvidia.com/gpu',
          kind: 'ReplicaSet',
          group: 'apps',
          namespace: 'ml',
          name: 'llm-rs-1',
          category: 'workload',
          issueTarget: { kind: 'Pod', namespace: 'ml', name: 'llm-rs-1-a' },
        },
        {
          id: 'iss-node-1',
          severity: 'critical',
          reason: 'NodeNotReady',
          title: 'Node gpu-1 is NotReady',
          kind: 'Node',
          name: 'gpu-1',
          category: 'device',
        },
      ],
      attentionTotal: 6,
    }

    const container = document.createElement('div')
    document.body.appendChild(container)
    const root = createRoot(container)
    try {
      act(() => {
        root.render(
          <MemoryRouter initialEntries={['/gpus?namespaces=payments']}>
            <AppShellHarness initialNs={['payments']} />
          </MemoryRouter>,
        )
      })

      // Cluster-wide overflow (>50 issues across namespaces) opens all readable namespaces (clearing narrower filter).
      expect(container.textContent).toContain('Showing 2 of 6 GPU issues')
      expect(container.textContent).toContain('Open all Issues (clears filter)')
      const overflowBtn = Array.from(container.querySelectorAll('button')).find((b) =>
        b.textContent?.includes('Open all Issues'),
      )
      expect(overflowBtn).toBeTruthy()
      act(() => {
        overflowBtn!.click()
      })
      expect(latestLocation).toBe('/issues')

      // Re-mount starting in payments for row + namespace holder tests.
      act(() => {
        root.render(
          <MemoryRouter key="row-tests" initialEntries={['/gpus?namespaces=payments']}>
            <AppShellHarness initialNs={['payments']} />
          </MemoryRouter>,
        )
      })

      // 1. Clicking Issues on cluster-scoped Node preserves the active namespace filter.
      const nodeIssueBtn = Array.from(container.querySelectorAll('button')).find(
        (b) => b.textContent?.trim() === 'Issues',
      )
      const podIssueBtn = Array.from(container.querySelectorAll('button')).find(
        (b) => b.textContent?.trim() === 'Pod issues',
      )
      expect(nodeIssueBtn).toBeTruthy()
      expect(podIssueBtn).toBeTruthy()
      act(() => {
        nodeIssueBtn!.click()
      })
      expect(latestLocation).toContain('/issues?')
      expect(latestLocation).toContain('namespaces=payments')
      expect(latestLocation).toContain('kind=Node')
      expect(latestLocation).toContain('resource=gpu-1')
      expect(latestLocation).toContain('issue=iss-node-1')

      // 2. Clicking Pod issues on promoted ReplicaSet uses Pod issueTarget, includes ml in namespaces, and omits synthetic redacted ID.
      act(() => {
        podIssueBtn!.click()
      })
      expect(latestLocation).toContain('kind=Pod')
      expect(latestLocation).toContain('resource=ml%2Fllm-rs-1-a')
      expect(latestLocation).toContain('namespaces=payments%2Cml')
      expect(latestLocation).not.toContain('issue=')

      // 3. Switching to Namespace holders and clicking ml navigates cleanly to /gpus/workloads?ns=ml
      //    while preserving the global ?namespaces=payments picker.
      const nsTab = Array.from(container.querySelectorAll('button')).find(
        (b) => b.textContent?.trim() === 'Namespace',
      )
      expect(nsTab).toBeTruthy()
      act(() => {
        nsTab!.click()
      })
      const mlRow = Array.from(container.querySelectorAll('button')).find((b) =>
        b.textContent?.includes('ml') && b.textContent?.includes('1 workload'),
      )
      expect(mlRow).toBeTruthy()
      act(() => {
        mlRow!.click()
      })
      expect(latestLocation).toBe('/gpus/workloads?ns=ml&namespaces=payments%2Cml')
    } finally {
      act(() => root.unmount())
      container.remove()
    }
  })

  it('reconciles over-requested faulted or partial classes, qualifies partial supply and holders, and uses GPU units when sharing is unconfirmed', () => {
    const faultedAndPartial: GPUWorkspaceResponse = {
      ...sampleWorkspace,
      attentionLowerBound: true,
      classes: [
        {
          ...sampleWorkspace.classes[0],
          sharing: 'unknown',
          allocatable: { value: 4, certainty: 'exact' },
          requested: { value: 6, certainty: 'exact' },
          unallocated: { value: 0, certainty: 'exact' },
          excessRequested: { value: 2, certainty: 'exact' },
          notAllocatable: 2,
        },
        {
          ...sampleWorkspace.classes[0],
          id: 'partial-mixed-class',
          product: 'NVIDIA H100 80GB',
          allocatable: { value: 4, certainty: 'exact' },
          requested: { value: 2, certainty: 'lower_bound' },
          unallocated: { value: null, certainty: 'unknown' },
          excessRequested: { value: 2, certainty: 'lower_bound' },
          notAllocatable: 4,
        },
      ],
      attention: [
        {
          id: 'sched-1',
          severity: 'warning',
          reason: 'Unschedulable',
          title: 'Insufficient nvidia.com/gpu',
          kind: 'Deployment',
          group: 'apps',
          namespace: 'ml',
          name: 'train',
          category: 'workload',
          affectedCount: 1,
        },
        {
          id: 'sched-1',
          severity: 'warning',
          reason: 'Unschedulable',
          title: 'Node selector mismatch',
          kind: 'Deployment',
          group: 'apps',
          namespace: 'ml',
          name: 'train',
          category: 'workload',
          affectedCount: 1,
        },
      ],
      waiting: {
        unscheduledGpuPods: { value: 0, certainty: 'lower_bound' },
        unscheduledGpuRequests: { value: 0, certainty: 'lower_bound' },
      },
      holders: {
        byWorkload: sampleWorkspace.holders!.byWorkload,
        byNamespace: sampleWorkspace.holders!.byNamespace,
        totalWorkloads: 12,
        totalNamespaces: 1,
        lowerBound: true,
        workloadMixedUnitFallback: true,
      },
    }
    const faultedHtml = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={faultedAndPartial}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={[]}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    expect(faultedHtml).toContain('GPU units')
    expect(faultedHtml).toContain('Separate units · excluded from headline')
    expect(faultedHtml).toContain('Kubernetes allocation')
    expect(faultedHtml).toContain('≥1 issue')
    expect(faultedHtml).toContain('req ·')
    expect(faultedHtml).toContain('alloc GPUs')
    expect(faultedHtml).not.toContain('>≥2</span><span class="text-theme-text-tertiary">/</span><span>4</span>')
    expect(faultedHtml).toContain('>2 above node allocatable<')
    expect(faultedHtml).toContain('>≥2 above node allocatable<')
    expect(faultedHtml).not.toContain('+2 above node allocatable')
    expect(faultedHtml).not.toContain('+≥2 above node allocatable')
    expect(faultedHtml).toContain('(≥2 above node allocatable)')
    expect(faultedHtml).toContain('Insufficient nvidia.com/gpu')
    expect(faultedHtml).toContain('Node selector mismatch')
    expect(faultedHtml).toContain('unallocated unavailable')
    expect(faultedHtml).toContain('No pending GPU pods seen')
    expect(faultedHtml).toContain('Top 2 of ≥12 bound workloads · non-exclusive rows ranked by pod count')

    const podsDeniedAndKueuePartialZero: GPUWorkspaceResponse = {
      ...sampleWorkspace,
      classes: [
        {
          ...sampleWorkspace.classes[0],
          allocatable: { value: 0, certainty: 'exact' },
          requested: { value: null, certainty: 'unknown' },
          unallocated: { value: null, certainty: 'unknown' },
        },
      ],
      coverage: {
        nodes: { state: 'full' },
        pods: { state: 'denied' },
        kueueWorkloads: { state: 'partial' },
        resourceSlices: { state: 'denied' },
      },
      waiting: {
        unscheduledGpuPods: { value: null, certainty: 'unknown' },
        unscheduledGpuRequests: { value: null, certainty: 'unknown' },
        kueueAwaitingWorkloads: { value: 0, certainty: 'lower_bound' },
      },
    }
    const deniedHtml = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={podsDeniedAndKueuePartialZero}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={[]}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    expect(deniedHtml).toContain('readable cluster scope')
    expect(deniedHtml).toContain('DRA ResourceSlices visibility is limited')
    expect(deniedHtml).toContain('requests unavailable')
    expect(deniedHtml).toContain('Pending demand unavailable')
    expect(deniedHtml).toContain('No Kueue GPU workloads seen')
    expect(deniedHtml).toContain('alloc GPUs')
    expect(deniedHtml).not.toContain('>0</span><span class="text-theme-text-tertiary">/</span><span>0</span>')

    const noKueueNoPending: GPUWorkspaceResponse = {
      ...sampleWorkspace,
      attention: [],
      attentionTotal: 0,
      coverage: {
        nodes: { state: 'full' },
        pods: { state: 'full' },
        kueueWorkloads: { state: 'notInstalled' },
      },
      waiting: {
        unscheduledGpuPods: { value: 0, certainty: 'exact' },
        unscheduledGpuRequests: { value: 0, certainty: 'exact' },
      },
    }
    const noKueueHtml = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={noKueueNoPending}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={[]}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    expect(noKueueHtml).not.toContain('Queues in Capacity')
    expect(noKueueHtml).toContain('No active GPU Pod or Node issues.')
    expect(noKueueHtml).not.toContain('Pre-Pod Kueue queue')

    const kueueSyncingNoPending: GPUWorkspaceResponse = {
      ...noKueueNoPending,
      coverage: {
        nodes: { state: 'full' },
        pods: { state: 'full' },
        kueueWorkloads: { state: 'syncing' },
      },
    }
    const kueueSyncingHtml = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={kueueSyncingNoPending}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={[]}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    expect(kueueSyncingHtml).not.toContain('Queues in Capacity')

    const kueueOnlyEmptyAttention: GPUWorkspaceResponse = {
      ...noKueueNoPending,
      discoverySources: ['kueueWorkloads'],
      coverage: {
        nodes: { state: 'full' },
        pods: { state: 'full' },
        kueueWorkloads: { state: 'full' },
      },
    }
    const kueueEmptyHtml = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={kueueOnlyEmptyAttention}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={[]}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    expect(kueueEmptyHtml).toContain('Pre-Pod Kueue queue or AdmissionCheck issues appear in')

    const draZeroSupply: GPUWorkspaceResponse = {
      ...sampleWorkspace,
      classes: [],
      discoverySources: ['pods'],
      coverage: {
        nodes: { state: 'full' },
        pods: { state: 'full' },
        resourceSlices: { state: 'denied' },
      },
    }
    const draZeroHtml = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={draZeroSupply}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={[]}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    expect(draZeroHtml).toContain('DRA ResourceSlices visibility is')
    expect(draZeroHtml).toContain('so DRA supply cannot be verified')

    // Zero GPU supply with a Neuron class present + incomplete DRA pool generation
    // must still render the zero-GPU-supply Notice alongside Accelerator inventory.
    const neuronOnlyWithIncompleteDRA: GPUWorkspaceResponse = {
      ...sampleWorkspace,
      classes: [
        {
          id: 'aws-neuron',
          family: 'other_accelerator',
          vendor: 'aws',
          product: 'AWS Neuron',
          sharing: 'exclusive',
          resourceKey: 'aws.amazon.com/neuron',
          unit: 'neuron_device',
          unitLabel: 'Neuron devices',
          nodes: { value: 1, certainty: 'exact' },
          allocatable: { value: 4, certainty: 'exact' },
          requested: { value: 2, certainty: 'exact' },
          unallocated: { value: 2, certainty: 'exact' },
          attentionCount: 0,
        },
      ],
      discoverySources: ['pods'],
      physicalInventory: { total: { value: 0, certainty: 'lower_bound' }, provableNodes: 0, observedGpuNodes: 0 },
      coverage: {
        nodes: { state: 'full' },
        pods: { state: 'full' },
        resourceSlices: { state: 'full' },
      },
    }
    const neuronHtml = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={neuronOnlyWithIncompleteDRA}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={[]}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    expect(neuronHtml).toContain('allocatable GPU supply cannot be verified with current cluster coverage')
    expect(neuronHtml).toContain('Accelerator inventory')

    // Mixed DRA-backed extended request + ordinary unbound extended request in GPUWorkloads
    // must render distinct labels so the operator can tell them apart.
    const mixedClient = new QueryClient({
      defaultOptions: { queries: { retry: false, retryOnMount: false } },
    })
    const mixedWorkloads: GPUWorkloadsResponse = {
      context: 'radar-test-nonprod',
      generatedAt: '2026-12-07T00:00:00Z',
      items: [
        {
          id: 'apps/Deployment/ml/rollout',
          ref: { kind: 'Deployment', group: 'apps', namespace: 'ml', name: 'rollout' },
          requests: [
            {
              id: 'dra-ext-1',
              sharing: 'dra',
              resourceKey: 'nvidia.com/gpu',
              quantity: 1,
              unit: 'unknown',
              unitLabel: 'nvidia.com/gpu (DRA)',
            },
            {
              id: 'ext-1',
              sharing: 'unknown',
              resourceKey: 'nvidia.com/gpu',
              quantity: 1,
              unit: 'unknown',
              unitLabel: 'nvidia.com/gpu',
            },
          ],
          podCount: 2,
          runningPods: 1,
          pendingPods: 1,
          unknownPods: 0,
          status: 'pending',
          nodes: ['gpu-1'],
          nodeCount: 1,
          issues: [],
        },
      ],
      total: 1,
      visibleTotal: 1,
      limit: 50,
      offset: 0,
      hasMore: false,
      classes: [],
      selectedNamespaces: [],
      coverage: {
        nodes: { state: 'full' },
        pods: { state: 'full' },
      },
    }
    mixedClient.setQueryData(['gpus', 'workloads', '/api', '', '', '', 50, 0], mixedWorkloads)
    const mixedHtml = renderToStaticMarkup(
      <QueryClientProvider client={mixedClient}>
        <MemoryRouter initialEntries={['/gpus/workloads']}>
          <GPUWorkloads
            namespaces={[]}
            onClearNamespaces={() => {}}
            onInspect={() => {}}
            inspected={null}
          />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(mixedHtml).toContain('nvidia.com/gpu (DRA)')
    expect(mixedHtml).toContain('>nvidia.com/gpu<')

    // List-only Node caller (nodeReadOnly: true) must route Node attention actions
    // to the specific Node issue in Issues (preserving active namespace filter) rather
    // than opening the get-Node drawer or losing the clicked Node/namespace context.
    const nodeReadOnlyHtml = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={{
            ...sampleWorkspace,
            nodeReadOnly: true,
            attention: [
              {
                id: 'node-notready-1',
                severity: 'critical',
                category: 'device',
                reason: 'NodeNotReady',
                title: 'Node NotReady',
                kind: 'Node',
                name: 'gpu-1',
              },
            ],
            attentionTotal: 1,
          }}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={[]}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    expect(nodeReadOnlyHtml).toContain('See in Issues')
    expect(nodeReadOnlyHtml).not.toContain('>Issues<')

    // Unconfirmed-sharing-only fleet (e.g. stock GKE/EKS/AMD device plugin without
    // GPU Operator sharing labels) must headline honestly as "GPU units" rather
    // than losing its fleet summary into "Accelerator inventory".
    const unconfirmedOnlyHtml = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={{
            ...sampleWorkspace,
            holders: undefined,
            classes: [
              {
                ...sampleWorkspace.classes[0],
                id: 'gpu:nvidia:nvidia-l4:unknown:nvidia.com/gpu',
                product: 'NVIDIA L4',
                sharing: 'unknown',
                unit: 'gpu',
                unitLabel: 'GPUs',
                allocatable: { value: 16, certainty: 'exact' },
                requested: { value: 12, certainty: 'exact' },
                unallocated: { value: 4, certainty: 'exact' },
              },
            ],
          }}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={[]}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    expect(unconfirmedOnlyHtml).toContain('16 GPU units')
    expect(unconfirmedOnlyHtml).toContain('12 requested')
    expect(unconfirmedOnlyHtml).toContain('4 unallocated')
    expect(unconfirmedOnlyHtml).not.toContain('whole GPUs')
    expect(unconfirmedOnlyHtml).not.toContain('Separate units · excluded from headline')

    // Nodes-denied Overview must hide the Devices link in the Holders footer.
    const nodesDeniedHoldersHtml = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={{
            ...sampleWorkspace,
            coverage: { nodes: { state: 'denied' }, pods: { state: 'full' } },
          }}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={[]}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    expect(nodesDeniedHoldersHtml).not.toContain('<span>Devices</span>')

    // Off Overview (/gpus/devices), GPUView must not render stale workspace-cached
    // tab badges while useGPUWorkspace polling is paused.
    const staleTabClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    staleTabClient.setQueryData(['gpus', 'workspace', '/api', ''], {
      ...sampleWorkspace,
      deviceAttentionCount: 3,
      workloadAttentionCount: 2,
    })
    staleTabClient.setQueryData(['gpus', 'devices', '/api', '', '', 50, 0], {
      context: 'radar-test-nonprod',
      generatedAt: '2026-12-07T00:00:00Z',
      items: [],
      total: 0,
      limit: 50,
      offset: 0,
      hasMore: false,
      classes: [],
      coverage: { nodes: { state: 'full' }, pods: { state: 'full' } },
    } satisfies GPUDevicesResponse)
    const devicesTabHtml = renderToStaticMarkup(
      <QueryClientProvider client={staleTabClient}>
        <MemoryRouter initialEntries={['/gpus/devices']}>
          <GPUView
            namespaces={[]}
            selectedResource={null}
            onOpenResource={() => {}}
            onCloseResource={() => {}}
            onClearNamespaces={() => {}}
          />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(devicesTabHtml).not.toContain('>3<')
    expect(devicesTabHtml).not.toContain('>2<')

    // Cordoned/NotReady unrequested GPUs surface transparently in headline and class
    // row without inflating schedulable unallocated headroom; overflow GPU issues (>5
    // in the single snapshot) offer local inline disclosure ("Show all 7 GPU issues")
    // with aria-expanded / aria-controls and zero extra polls.
    const sevenIssues = Array.from({ length: 7 }, (_, i) => ({
      id: `gpu-iss-${i + 1}`,
      severity: 'warning' as const,
      reason: 'Unschedulable',
      title: `GPU issue ${i + 1}`,
      kind: 'Pod',
      namespace: 'ml',
      name: `pod-${i + 1}`,
      category: 'workload' as const,
    }))
    const cordonedAndOverflowHtml = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={{
            ...sampleWorkspace,
            classes: [
              {
                ...sampleWorkspace.classes[0],
                allocatable: { value: 16, certainty: 'exact' },
                requested: { value: 8, certainty: 'exact' },
                unallocated: { value: 0, certainty: 'exact' },
                unavailableUnallocated: 8,
              },
            ],
            attention: sevenIssues,
            attentionTotal: 7,
          }}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={[]}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    expect(cordonedAndOverflowHtml).toContain('0 unallocated')
    expect(cordonedAndOverflowHtml).toContain('8 on cordoned/NotReady nodes')
    expect(cordonedAndOverflowHtml).toContain('8 cordoned/NotReady')
    expect(cordonedAndOverflowHtml).toContain('Show all 7 GPU issues')
    expect(cordonedAndOverflowHtml).toContain('aria-expanded="false"')
    expect(cordonedAndOverflowHtml).toContain('aria-controls="gpu-needs-attention-more"')
    expect(cordonedAndOverflowHtml).toContain('aria-valuenow="8"')
    expect(cordonedAndOverflowHtml).toContain('width:50%')

    // Idle cordoned 8-GPU node (alloc=8, req=0, unallocated=0, unavailableUnallocated=8)
    // must render 0 / 8 with aria-valuenow="0" (never a full meter).
    const idleCordonedHtml = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={{
            ...sampleWorkspace,
            classes: [
              {
                ...sampleWorkspace.classes[0],
                allocatable: { value: 8, certainty: 'exact' },
                requested: { value: 0, certainty: 'exact' },
                unallocated: { value: 0, certainty: 'exact' },
                unavailableUnallocated: 8,
              },
            ],
          }}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={[]}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    expect(idleCordonedHtml).toContain('aria-valuenow="0"')
    expect(idleCordonedHtml).not.toContain('aria-valuenow="8"')

    // Tainted DRA DeviceRow must surface warning status ("1 tainted") rather than healthy.
    const taintedDevicesClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    taintedDevicesClient.setQueryData(['gpus', 'devices', '/api', '', '', 50, 0], {
      context: 'radar-test-nonprod',
      generatedAt: '2026-12-07T00:00:00Z',
      items: [
        {
          id: 'dra/slice-xid',
          nodeName: 'gpu-xid-1',
          nodeAccessible: true,
          classId: 'gpu/nvidia/nvidia-h100/dra/dra-gpu.nvidia.com/12345678',
          family: 'gpu',
          vendor: 'NVIDIA',
          product: 'NVIDIA H100',
          sharing: 'dra',
          resourceKey: 'dra:gpu.nvidia.com',
          unit: 'dra_device',
          unitLabel: 'DRA devices',
          allocatable: { value: 1, certainty: 'exact' },
          taintedCount: 1,
          sliceName: 'slice-h100-0',
          requested: { value: null, certainty: 'unknown' },
          pods: { value: null, certainty: 'unknown' },
          nodeReady: true,
          unschedulable: false,
          issues: [],
        },
      ],
      total: 1,
      limit: 50,
      offset: 0,
      hasMore: false,
      classes: [],
      coverage: { nodes: { state: 'full' }, pods: { state: 'full' } },
    } satisfies GPUDevicesResponse)
    const taintedDevicesHtml = renderToStaticMarkup(
      <QueryClientProvider client={taintedDevicesClient}>
        <MemoryRouter initialEntries={['/gpus/devices']}>
          <GPUDevices onInspect={() => {}} inspected={null} />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(taintedDevicesHtml).toContain('1 tainted')
    expect(taintedDevicesHtml).toContain('Attention')

    // Workloads with unresolved DRA demand must NOT render definitive "No GPU workloads in namespace".
    const unresolvedWlClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    unresolvedWlClient.setQueryData(['gpus', 'workloads', '/api', 'ml', '', '', 50, 0], {
      context: 'radar-test-nonprod',
      generatedAt: '2026-12-07T00:00:00Z',
      items: [],
      total: 0,
      visibleTotal: 0,
      limit: 50,
      offset: 0,
      hasMore: false,
      classes: [],
      selectedNamespaces: ['ml'],
      unresolvedDemand: true,
      coverage: { nodes: { state: 'full' }, pods: { state: 'full' }, resourceClaims: { state: 'full' } },
    } satisfies GPUWorkloadsResponse)
    const unresolvedWlHtml = renderToStaticMarkup(
      <QueryClientProvider client={unresolvedWlClient}>
        <MemoryRouter initialEntries={['/gpus/workloads?namespaces=ml']}>
          <GPUWorkloads
            namespaces={['ml']}
            onClearNamespaces={() => {}}
            onInspect={() => {}}
            inspected={null}
          />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(unresolvedWlHtml).toContain('unresolved DRA claims')
    expect(unresolvedWlHtml).not.toContain('No GPU workloads in namespace ml')

    // Tainted DRA class on Overview must use DRA-specific slice-taint copy, never extended capacity copy.
    const taintedDRAOverviewHtml = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={{
            ...sampleWorkspace,
            classes: [
              {
                ...sampleWorkspace.classes[0],
                id: 'gpu/nvidia/nvidia-h100/dra/dra-gpu.nvidia.com/12345678',
                sharing: 'dra',
                resourceKey: 'dra:gpu.nvidia.com',
                unit: 'dra_device',
                unitLabel: 'DRA devices',
                allocatable: { value: 1, certainty: 'exact' },
                requested: { value: null, certainty: 'unknown' },
                unallocated: { value: null, certainty: 'unknown' },
                taintedCount: 1,
              },
            ],
          }}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={[]}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    expect(taintedDRAOverviewHtml).toContain('1 with blocking slice taint')
    expect(taintedDRAOverviewHtml).toContain('adv DRA devices')
    expect(taintedDRAOverviewHtml).not.toContain('not allocatable')

    // Direct /gpus with discovered: false and unresolved DRA pending demand
    // (lower_bound) must report "Could not verify GPU inventory" instead of "No GPUs detected".
    const unresolvedEmptyClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    unresolvedEmptyClient.setQueryData(['gpus', 'workspace', '/api', ''], {
      ...sampleWorkspace,
      discovered: false,
      discoverySources: [],
      classes: [],
      attention: [],
      attentionTotal: 0,
      waiting: {
        unscheduledGpuPods: { value: 0, certainty: 'lower_bound' },
        unscheduledGpuRequests: { value: 0, certainty: 'lower_bound' },
      },
    })
    const unresolvedEmptyHtml = renderToStaticMarkup(
      <QueryClientProvider client={unresolvedEmptyClient}>
        <MemoryRouter initialEntries={['/gpus']}>
          <GPUView
            namespaces={[]}
            selectedResource={null}
            onOpenResource={() => {}}
            onCloseResource={() => {}}
            onClearNamespaces={() => {}}
          />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(unresolvedEmptyHtml).toContain('Could not verify GPU inventory')
    expect(unresolvedEmptyHtml).not.toContain('No GPUs detected')

    // Dynamic (unquantified) DRA MIG class with blocking taints keeps allocatable
    // unknown and labels the taint badge honestly as tainted advertised placements.
    const taintedDynMIGOverviewHtml = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={{
            ...sampleWorkspace,
            classes: [
              {
                ...sampleWorkspace.classes[0],
                id: 'gpu/nvidia/nvidia-h100-dra-mig/dra/dra-gpu.nvidia.com/99999999',
                product: 'NVIDIA H100 (DRA MIG)',
                sharing: 'dra',
                resourceKey: 'dra:gpu.nvidia.com',
                unit: 'mig_slice',
                unitLabel: 'DRA MIG slices',
                allocatable: { value: null, certainty: 'unknown' },
                requested: { value: null, certainty: 'unknown' },
                unallocated: { value: null, certainty: 'unknown' },
                taintedCount: 2,
                unquantified: true,
              },
            ],
          }}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={[]}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    expect(taintedDynMIGOverviewHtml).toContain('2 tainted advertised placements')

    // Direct GPUDevices visit during DRA pool sync must NOT render "No GPU devices match this filter."
    const syncingDevicesClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    syncingDevicesClient.setQueryData(['gpus', 'devices', '/api', '', '', 50, 0], {
      context: 'radar-test-nonprod',
      generatedAt: '2026-12-07T00:00:00Z',
      items: [],
      total: 0,
      limit: 50,
      offset: 0,
      hasMore: false,
      classes: [],
      coverage: {
        nodes: { state: 'full' },
        pods: { state: 'full' },
        resourceSlices: { state: 'syncing' },
      },
    } satisfies GPUDevicesResponse)
    const syncingDevicesHtml = renderToStaticMarkup(
      <QueryClientProvider client={syncingDevicesClient}>
        <MemoryRouter initialEntries={['/gpus/devices']}>
          <GPUDevices onInspect={() => {}} inspected={null} />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(syncingDevicesHtml).toContain('inventory is still syncing')
    expect(syncingDevicesHtml).not.toContain('No GPU devices match this filter')
  })

  it('routes readable pool-scoped DRA class to Devices even when list nodes is denied', async () => {
    const host = document.createElement('div')
    document.body.appendChild(host)
    const root = createRoot(host)
    const visited: string[] = []
    function RouteProbe() {
      const loc = useLocation()
      visited.push(loc.pathname + loc.search)
      return null
    }
    const draClassId = 'gpu/nvidia/nvidia-h100/dra/dra-gpu.nvidia.com/pool-1'
    try {
      await act(async () => {
        root.render(
          <MemoryRouter initialEntries={['/gpus']}>
            <RouteProbe />
            <GPUOverview
              data={{
                ...sampleWorkspace,
                coverage: {
                  nodes: { state: 'denied' },
                  pods: { state: 'full' },
                  resourceSlices: { state: 'full' },
                },
                classes: [
                  {
                    ...sampleWorkspace.classes[0],
                    id: draClassId,
                    product: 'NVIDIA H100',
                    sharing: 'dra',
                    resourceKey: 'dra:gpu.nvidia.com',
                    unit: 'dra_device',
                    unitLabel: 'DRA devices',
                    nodes: { value: null, certainty: 'unknown' },
                    singleNodeName: undefined,
                    allocatable: { value: 4, certainty: 'exact' },
                    requested: { value: null, certainty: 'unknown' },
                    unallocated: { value: null, certainty: 'unknown' },
                  },
                ],
              }}
              dataUpdatedAt={Date.now()}
              isRefetchError={false}
              refetchError={null}
              namespaces={[]}
              onInspect={() => {}}
              inspected={null}
            />
          </MemoryRouter>,
        )
      })
      const classBtn = [...host.querySelectorAll('button')].find((b) =>
        b.textContent?.includes('NVIDIA H100'),
      )
      expect(classBtn).toBeTruthy()
      await act(async () => {
        classBtn!.click()
      })
      expect(visited[visited.length - 1]).toBe(
        `/gpus/devices?class=${encodeURIComponent(draClassId)}`,
      )
    } finally {
      act(() => root.unmount())
      host.remove()
    }
  })

  it('handles uncached/syncing coverage on Devices and Workloads, keeps tabs on Overview error, and bounds >6 classes', () => {
    // 1. GPUDevices with nodes: uncached must NOT say "No GPU devices detected".
    const uncachedDevClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    uncachedDevClient.setQueryData(['gpus', 'devices', '/api', '', '', 50, 0], {
      context: 'radar-test-nonprod',
      generatedAt: '2026-12-07T00:00:00Z',
      discovered: true,
      items: [],
      total: 0,
      limit: 50,
      offset: 0,
      hasMore: false,
      classes: [],
      coverage: { nodes: { state: 'uncached' }, pods: { state: 'full' } },
    } satisfies GPUDevicesResponse)
    const uncachedDevHtml = renderToStaticMarkup(
      <QueryClientProvider client={uncachedDevClient}>
        <MemoryRouter initialEntries={['/gpus/devices']}>
          <GPUDevices onInspect={() => {}} inspected={null} />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(uncachedDevHtml).toContain('not cached by Radar')
    expect(uncachedDevHtml).not.toContain('No GPU devices detected')

    // 2. GPUWorkloads with pods: syncing must show Pod coverage notice and syncing empty text.
    const syncingWlClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    syncingWlClient.setQueryData(['gpus', 'workloads', '/api', '', '', '', 50, 0], {
      context: 'radar-test-nonprod',
      generatedAt: '2026-12-07T00:00:00Z',
      discovered: true,
      items: [],
      total: 0,
      visibleTotal: 0,
      limit: 50,
      offset: 0,
      hasMore: false,
      classes: [],
      selectedNamespaces: [],
      coverage: { nodes: { state: 'full' }, pods: { state: 'syncing' } },
    } satisfies GPUWorkloadsResponse)
    const syncingWlHtml = renderToStaticMarkup(
      <QueryClientProvider client={syncingWlClient}>
        <MemoryRouter initialEntries={['/gpus/workloads']}>
          <GPUWorkloads
            namespaces={[]}
            onClearNamespaces={() => {}}
            onInspect={() => {}}
            inspected={null}
          />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(syncingWlHtml).toContain('still loading')
    expect(syncingWlHtml).not.toContain('No active GPU workloads match this filter')

    // 3. GPUView keeps the section tab bar available while Overview is loading.
    const pendingViewClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const pendingViewHtml = renderToStaticMarkup(
      <QueryClientProvider client={pendingViewClient}>
        <MemoryRouter initialEntries={['/gpus']}>
          <GPUView
            namespaces={[]}
            selectedResource={null}
            onOpenResource={() => {}}
            onCloseResource={() => {}}
            onClearNamespaces={() => {}}
          />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(pendingViewHtml).toContain('aria-label="GPUs sections"')

    // 4. GPUOverview bounds >6 classes behind Collapse disclosure and flags incomplete DRA pool.
    const manyClasses = Array.from({ length: 8 }, (_, idx) => ({
      ...sampleWorkspace.classes[0],
      id: `gpu:nvidia:class-${idx}`,
      product: `NVIDIA Class ${idx + 1}`,
      poolIncomplete: idx === 0,
    }))
    const boundedOverviewHtml = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={{ ...sampleWorkspace, classes: manyClasses }}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={[]}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    expect(boundedOverviewHtml).toContain('Pool publishing')
    expect(boundedOverviewHtml).toContain('Show all 8 accelerator classes (2 more)')
    expect(boundedOverviewHtml).toContain('aria-controls="gpu-classes-more"')
    // Lazy Collapse keeps overflow class rows unmounted while closed.
    expect(boundedOverviewHtml).toContain('NVIDIA Class 6')
    expect(boundedOverviewHtml).not.toContain('NVIDIA Class 7')

    // 5. Ready extended-resource node with reduced allocatable surfaces "8 not allocatable"
    // alongside Ready status (without mislabeling Node readiness as unhealthy).
    const reducedCapClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    reducedCapClient.setQueryData(['gpus', 'devices', '/api', '', '', 50, 0], {
      context: 'radar-test-nonprod',
      generatedAt: '2026-12-07T00:00:00Z',
      discovered: true,
      items: [
        {
          id: 'gpu-lost/nvidia.com/gpu',
          nodeName: 'gpu-lost',
          nodeAccessible: true,
          classId: 'gpu:nvidia:h100:exclusive:nvidia.com/gpu',
          family: 'gpu',
          vendor: 'NVIDIA',
          product: 'NVIDIA H100',
          sharing: 'exclusive',
          resourceKey: 'nvidia.com/gpu',
          unit: 'gpu',
          unitLabel: 'GPUs',
          allocatable: { value: 0, certainty: 'exact' },
          notAllocatable: 8,
          requested: { value: 0, certainty: 'exact' },
          pods: { value: 0, certainty: 'exact' },
          nodeReady: true,
          unschedulable: false,
          issues: [],
        },
      ],
      total: 1,
      limit: 50,
      offset: 0,
      hasMore: false,
      classes: [],
      coverage: { nodes: { state: 'full' }, pods: { state: 'full' } },
    } satisfies GPUDevicesResponse)
    const reducedCapHtml = renderToStaticMarkup(
      <QueryClientProvider client={reducedCapClient}>
        <MemoryRouter initialEntries={['/gpus/devices']}>
          <GPUDevices onInspect={() => {}} inspected={null} />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(reducedCapHtml).toContain('Ready')
    expect(reducedCapHtml).toContain('8 not allocatable')

    // 5b. Publishing non-node-local DRA pool must render "Publishing" (not green "DRA pool")
    // and must NOT use RBAC "Unavailable with current access" wording on Allocatable.
    const publishingPoolClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    publishingPoolClient.setQueryData(['gpus', 'devices', '/api', '', '', 50, 0], {
      context: 'radar-test-nonprod',
      generatedAt: '2026-12-07T00:00:00Z',
      discovered: true,
      items: [
        {
          id: 'dra/pool-publishing-slice',
          nodeName: '',
          poolName: 'fabric-pool-a',
          nodeAccessible: false,
          classId: 'gpu/nvidia/nvidia-b200/dra/dra-gpu.nvidia.com/pub1',
          family: 'gpu',
          vendor: 'NVIDIA',
          product: 'NVIDIA B200',
          sharing: 'dra',
          resourceKey: 'dra:gpu.nvidia.com',
          unit: 'dra_device',
          unitLabel: 'DRA devices',
          allocatable: { value: null, certainty: 'unknown' },
          poolIncomplete: true,
          requested: { value: null, certainty: 'unknown' },
          pods: { value: null, certainty: 'unknown' },
          issues: [],
        },
      ],
      total: 1,
      limit: 50,
      offset: 0,
      hasMore: false,
      classes: [],
      coverage: { nodes: { state: 'full' }, pods: { state: 'full' }, resourceSlices: { state: 'syncing' } },
    } satisfies GPUDevicesResponse)
    const publishingPoolHtml = renderToStaticMarkup(
      <QueryClientProvider client={publishingPoolClient}>
        <MemoryRouter initialEntries={['/gpus/devices']}>
          <GPUDevices onInspect={() => {}} inspected={null} />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(publishingPoolHtml).toContain('<span>Publishing</span>')
    expect(publishingPoolHtml).not.toContain('<span>DRA pool</span>')
    expect(publishingPoolHtml).toContain('DRA pool publication is incomplete')

    // 6. Incomplete static MIG pool must NOT be mislabeled as overlapping dynamic placements,
    // and unknown Prometheus discovery must render "unverified" rather than "not connected".
    const staticIncompleteAndUnknownPromHtml = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={{
            ...sampleWorkspace,
            prometheus: {
              state: 'unknown',
              detail: 'Prometheus discovery is still in progress.',
            },
            classes: [
              {
                ...sampleWorkspace.classes[0],
                id: 'gpu/nvidia/mig-static/dra/dra-gpu.nvidia.com/static1',
                product: 'NVIDIA H100 MIG 1g.10gb',
                sharing: 'dra',
                migProfile: '1g.10gb',
                resourceKey: 'dra:gpu.nvidia.com',
                unit: 'mig_slice',
                unitLabel: 'DRA MIG slices',
                allocatable: { value: null, certainty: 'unknown' },
                requested: { value: null, certainty: 'unknown' },
                unallocated: { value: null, certainty: 'unknown' },
                taintedCount: 1,
                poolIncomplete: true,
                unquantified: false,
              },
            ],
          }}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={[]}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    expect(staticIncompleteAndUnknownPromHtml).toContain('1 with blocking slice taint')
    expect(staticIncompleteAndUnknownPromHtml).not.toContain('tainted advertised')
    expect(staticIncompleteAndUnknownPromHtml).toContain('unverified')
    expect(staticIncompleteAndUnknownPromHtml).not.toContain('not connected')
  })

  it('routes pending-only fallback class under unreadable Nodes to cluster-wide Workloads clearing narrower namespace filter', async () => {
    const host = document.createElement('div')
    document.body.appendChild(host)
    const root = createRoot(host)
    const visited: string[] = []
    function RouteProbe() {
      const loc = useLocation()
      visited.push(loc.pathname + loc.search)
      return null
    }
    const pendingClassId = 'gpu:nvidia:unknown:nvidia.com/gpu'
    try {
      await act(async () => {
        root.render(
          <MemoryRouter initialEntries={['/gpus?namespaces=payments&ai-run=abc']}>
            <RouteProbe />
            <GPUOverview
              data={{
                ...sampleWorkspace,
                coverage: {
                  nodes: { state: 'uncached' },
                  pods: { state: 'full' },
                },
                classes: [
                  {
                    ...sampleWorkspace.classes[0],
                    id: pendingClassId,
                    product: 'Unknown (no Node access)',
                    sharing: 'unknown',
                    unit: 'unknown',
                    unitLabel: 'nvidia.com/gpu',
                    nodes: { value: null, certainty: 'unknown' },
                    singleNodeName: undefined,
                    allocatable: { value: null, certainty: 'unknown' },
                    requested: { value: null, certainty: 'unknown' },
                    unallocated: { value: null, certainty: 'unknown' },
                  },
                ],
              }}
              dataUpdatedAt={Date.now()}
              isRefetchError={false}
              refetchError={null}
              namespaces={['payments']}
              onInspect={() => {}}
              inspected={null}
            />
          </MemoryRouter>,
        )
      })
      const classBtn = [...host.querySelectorAll('button')].find((b) =>
        b.textContent?.includes('Unknown (no Node access)'),
      )
      expect(classBtn).toBeTruthy()
      await act(async () => {
        classBtn!.click()
      })
      const last = visited[visited.length - 1]
      expect(last).toContain('/gpus/workloads?')
      expect(last).toContain(`class=${encodeURIComponent(pendingClassId)}`)
      expect(last).toContain('scope=all')
      expect(last).toContain('ai-run=abc')
      expect(last).toContain('namespaces=payments')
    } finally {
      act(() => root.unmount())
      host.remove()
    }
  })

  it('falls back from /capacity/demand to /capacity Overview when Karpenter NodePools are denied', async () => {
    const host = document.createElement('div')
    document.body.appendChild(host)
    const root = createRoot(host)
    const visited: string[] = []
    function RouteProbe() {
      const loc = useLocation()
      visited.push(loc.pathname + loc.search)
      return null
    }
    try {
      await act(async () => {
        root.render(
          <MemoryRouter initialEntries={['/gpus']}>
            <RouteProbe />
            <GPUOverview
              data={{
                ...sampleWorkspace,
                capacityDemandAccessible: false,
              }}
              dataUpdatedAt={Date.now()}
              isRefetchError={false}
              refetchError={null}
              namespaces={[]}
              onInspect={() => {}}
              inspected={null}
            />
          </MemoryRouter>,
        )
      })
      const kueueBtn = [...host.querySelectorAll('button')].find((b) =>
        b.textContent?.includes('3 GPU workloads awaiting Kueue'),
      )
      expect(kueueBtn).toBeTruthy()
      await act(async () => {
        kueueBtn!.click()
      })
      expect(visited[visited.length - 1]).toBe('/capacity')

      // Even when capacityDemandAccessible is true (Karpenter installed), Kueue CTA
      // routes directly to /capacity (where KueueAdmissionCard lives), while a
      // non-Kueue pending Pod CTA routes to /capacity/demand.
      await act(async () => {
        root.render(
          <MemoryRouter key="kueue-karp" initialEntries={['/gpus']}>
            <RouteProbe />
            <GPUOverview
              data={{
                ...sampleWorkspace,
                capacityDemandAccessible: true,
              }}
              dataUpdatedAt={Date.now()}
              isRefetchError={false}
              refetchError={null}
              namespaces={[]}
              onInspect={() => {}}
              inspected={null}
            />
          </MemoryRouter>,
        )
      })
      const kueueWithKarpBtn = [...host.querySelectorAll('button')].find((b) =>
        b.textContent?.includes('3 GPU workloads awaiting Kueue'),
      )
      await act(async () => {
        kueueWithKarpBtn!.click()
      })
      expect(visited[visited.length - 1]).toBe('/capacity')

      await act(async () => {
        root.render(
          <MemoryRouter key="pending-karp" initialEntries={['/gpus']}>
            <RouteProbe />
            <GPUOverview
              data={{
                ...sampleWorkspace,
                capacityDemandAccessible: true,
                coverage: { nodes: { state: 'full' }, pods: { state: 'full' } },
                waiting: {
                  unscheduledGpuPods: { value: 2, certainty: 'exact' },
                  unscheduledGpuRequests: { value: 4, certainty: 'exact' },
                },
              }}
              dataUpdatedAt={Date.now()}
              isRefetchError={false}
              refetchError={null}
              namespaces={[]}
              onInspect={() => {}}
              inspected={null}
            />
          </MemoryRouter>,
        )
      })
      const capBtn = [...host.querySelectorAll('button')].find(
        (b) => b.textContent?.trim() === 'Capacity',
      )
      expect(capBtn).toBeTruthy()
      await act(async () => {
        capBtn!.click()
      })
      expect(visited[visited.length - 1]).toBe('/capacity/demand')
    } finally {
      act(() => root.unmount())
      host.remove()
    }
  })

  it('renders a neutral dot (not green healthy) for a complete pool-scoped DRA row without health evidence', () => {
    const html = renderToStaticMarkup(
      <DeviceHealthDot
        isPool
        poolIncomplete={false}
        hasIssues={false}
        nodeAccessible={false}
      />,
    )
    expect(html).toContain('DRA pool')
    expect(html).toContain('bg-sky-500')
    expect(html).not.toContain('bg-emerald-500')
  })

  it('keeps RefreshFailedNotice and Overview tabs visible when refresh fails after discovered=false', async () => {
    let failRefresh = false
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url
        if (url.includes('/api/capabilities')) {
          return new Response(
            JSON.stringify({ deployment: { mode: 'local' }, features: { gpuWorkspace: true } }),
            { status: 200, headers: { 'Content-Type': 'application/json' } },
          )
        }
        if (url.includes('/api/gpus/workspace')) {
          if (!failRefresh) {
            return new Response(
              JSON.stringify({
                ...sampleWorkspace,
                discovered: false,
                discoverySources: [],
                classes: [],
                attention: [],
                attentionTotal: 0,
              }),
              { status: 200, headers: { 'Content-Type': 'application/json' } },
            )
          }
          return new Response(JSON.stringify({ error: 'cluster cache unavailable' }), {
            status: 400,
            headers: { 'Content-Type': 'application/json' },
          })
        }
        return new Response(JSON.stringify({}), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }),
    )

    const client = new QueryClient({ defaultOptions: { queries: { retry: false, retryDelay: 0 } } })
    const host = document.createElement('div')
    document.body.appendChild(host)
    const root = createRoot(host)
    try {
      await act(async () => {
        root.render(
          <QueryClientProvider client={client}>
            <MemoryRouter initialEntries={['/gpus']}>
              <GPUView
                namespaces={[]}
                selectedResource={null}
                onOpenResource={() => {}}
                onCloseResource={() => {}}
                onClearNamespaces={() => {}}
              />
            </MemoryRouter>
          </QueryClientProvider>,
        )
      })
      for (let i = 0; i < 4; i++) {
        await act(async () => {
          await new Promise((r) => setTimeout(r, 10))
        })
      }
      expect(host.textContent).toContain('No GPUs detected')
      expect(host.querySelector('nav[aria-label="GPUs sections"]')).toBeTruthy()

      failRefresh = true
      await act(async () => {
        await client.refetchQueries({ queryKey: ['gpus', 'workspace'] })
        await new Promise((r) => setTimeout(r, 20))
      })
      expect(host.textContent).toContain('No GPUs detected')
      expect(host.textContent).toContain('Last refresh failed')
      expect(host.textContent).toContain('cluster cache unavailable')
    } finally {
      act(() => root.unmount())
      host.remove()
      client.clear()
      vi.unstubAllGlobals()
    }
  })

  it('shows DRA ResourceSlice names in Devices and opens the ResourceSlice drawer on pool rows and slice links', async () => {
    const inspected: unknown[] = []
    const devicesClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    devicesClient.setQueryData(['gpus', 'devices', '/api', '', '', 50, 0], {
      context: 'dra-slice-test',
      generatedAt: '2026-12-09T00:00:00Z',
      discovered: true,
      items: [
        {
          id: 'dra/slice-pool-1',
          nodeName: '',
          poolName: 'pool-h100',
          sliceName: 'slice-pool-1',
          nodeAccessible: false,
          classId: 'gpu/nvidia/nvidia-h100/dra/dra-gpu.nvidia.com/11111111',
          family: 'gpu',
          vendor: 'NVIDIA',
          product: 'NVIDIA H100',
          sharing: 'dra',
          resourceKey: 'dra:gpu.nvidia.com',
          unit: 'dra_device',
          unitLabel: 'DRA devices',
          allocatable: { value: 4, certainty: 'exact' },
          taintedCount: 1,
          requested: { value: null, certainty: 'unknown' },
          pods: { value: null, certainty: 'unknown' },
          issues: [],
        },
        {
          id: 'dra/slice-node-2',
          nodeName: 'gpu-dra-1',
          sliceName: 'slice-node-2',
          nodeAccessible: true,
          classId: 'gpu/nvidia/nvidia-h100/dra/dra-gpu.nvidia.com/11111111',
          family: 'gpu',
          vendor: 'NVIDIA',
          product: 'NVIDIA H100',
          sharing: 'dra',
          resourceKey: 'dra:gpu.nvidia.com',
          unit: 'dra_device',
          unitLabel: 'DRA devices',
          allocatable: { value: 4, certainty: 'exact' },
          taintedCount: 0,
          requested: { value: null, certainty: 'unknown' },
          pods: { value: null, certainty: 'unknown' },
          nodeReady: true,
          unschedulable: false,
          issues: [],
        },
      ],
      total: 2,
      limit: 50,
      offset: 0,
      hasMore: false,
      classes: [],
      coverage: { nodes: { state: 'full' }, resourceSlices: { state: 'full' } },
      nodeReadOnly: false,
      sliceReadOnly: false,
    } satisfies GPUDevicesResponse)

    const host = document.createElement('div')
    document.body.appendChild(host)
    const root = createRoot(host)
    try {
      await act(async () => {
        root.render(
          <QueryClientProvider client={devicesClient}>
            <MemoryRouter initialEntries={['/gpus/devices']}>
              <GPUDevices onInspect={(res) => inspected.push(res)} inspected={null} />
            </MemoryRouter>
          </QueryClientProvider>,
        )
      })
      expect(host.textContent).toContain('slice-pool-1')
      expect(host.textContent).toContain('slice-node-2')
      expect(host.textContent).toContain('1 tainted')

      // Clicking the pool row opens ResourceSlice slice-pool-1 directly.
      const poolRow = [...host.querySelectorAll('tbody tr')].find((tr) =>
        tr.textContent?.includes('slice-pool-1'),
      )
      expect(poolRow).toBeTruthy()
      await act(async () => {
        ;(poolRow as HTMLElement).click()
      })
      expect(inspected.at(-1)).toEqual({
        kind: 'ResourceSlice',
        group: 'resource.k8s.io',
        namespace: '',
        name: 'slice-pool-1',
      })

      // Clicking the inline slice button on a node-local DRA row opens ResourceSlice slice-node-2.
      const sliceBtn = [...host.querySelectorAll('button')].find(
        (b) => b.textContent?.trim() === 'slice-node-2',
      )
      expect(sliceBtn).toBeTruthy()
      await act(async () => {
        sliceBtn!.click()
      })
      expect(inspected.at(-1)).toEqual({
        kind: 'ResourceSlice',
        group: 'resource.k8s.io',
        namespace: '',
        name: 'slice-node-2',
      })
    } finally {
      act(() => root.unmount())
      host.remove()
      devicesClient.clear()
    }
  })

  it('preserves Node issue target on nodeReadOnly click, surfaces omitted non-exclusive holders, and flags unresolved bound DRA on undiscovered overview', async () => {
    // 1. nodeReadOnly click opens the clicked Node issue and preserves active namespaces.
    let latestLocation = ''
    function LocationCapture() {
      const loc = useLocation()
      latestLocation = `${loc.pathname}${loc.search}`
      return null
    }
    const host = document.createElement('div')
    document.body.appendChild(host)
    const root = createRoot(host)
    try {
      act(() => {
        root.render(
          <MemoryRouter initialEntries={['/gpus?namespaces=payments']}>
            <LocationCapture />
            <GPUOverview
              data={{
                ...sampleWorkspace,
                nodeReadOnly: true,
                attention: [
                  {
                    id: 'node-notready-1',
                    severity: 'critical',
                    category: 'device',
                    reason: 'NodeNotReady',
                    title: 'Node NotReady',
                    kind: 'Node',
                    name: 'gpu-1',
                  },
                ],
                attentionTotal: 1,
                holders: {
                  ...sampleWorkspace.holders!,
                  totalWorkloads: 11,
                  omittedNonExclusiveWorkloads: 2,
                  totalNamespaces: 10,
                  omittedNonExclusiveNamespaces: 1,
                },
              }}
              dataUpdatedAt={Date.now()}
              isRefetchError={false}
              refetchError={null}
              namespaces={['payments']}
              onInspect={() => {}}
              inspected={null}
            />
          </MemoryRouter>,
        )
      })
      expect(host.textContent).toContain('incl. 2 with other units')
      const seeBtn = [...host.querySelectorAll('button')].find((b) =>
        b.textContent?.includes('See in Issues'),
      )
      expect(seeBtn).toBeTruthy()
      act(() => {
        seeBtn!.click()
      })
      expect(latestLocation).toContain('/issues?')
      expect(latestLocation).toContain('kind=Node')
      expect(latestLocation).toContain('resource=gpu-1')
      expect(latestLocation).toContain('issue=node-notready-1')
      expect(latestLocation).toContain('namespaces=payments')
    } finally {
      act(() => root.unmount())
      host.remove()
    }

    // 2. Bound-only unresolved DRA cluster (discovered: false, unresolvedBoundDemand: true)
    //    must render "Could not verify GPU inventory", never "No GPUs detected".
    const undiscoveredClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    undiscoveredClient.setQueryData(['gpus', 'workspace', '/api', ''], {
      ...sampleWorkspace,
      discovered: false,
      unresolvedBoundDemand: true,
      classes: [],
      attention: [],
      attentionTotal: 0,
    } satisfies GPUWorkspaceResponse)
    const host2 = document.createElement('div')
    document.body.appendChild(host2)
    const root2 = createRoot(host2)
    try {
      await act(async () => {
        root2.render(
          <QueryClientProvider client={undiscoveredClient}>
            <MemoryRouter initialEntries={['/gpus']}>
              <GPUView
                namespaces={[]}
                selectedResource={null}
                onOpenResource={() => {}}
                onCloseResource={() => {}}
                onClearNamespaces={() => {}}
              />
            </MemoryRouter>
          </QueryClientProvider>,
        )
      })
      expect(host2.textContent).toContain('Could not verify GPU inventory')
      expect(host2.textContent).toContain('pending classification')
      expect(host2.textContent).not.toContain('No GPUs detected')
    } finally {
      act(() => root2.unmount())
      host2.remove()
      undiscoveredClient.clear()
    }

    // 3. Local ?ns=ml and ?scope=all on GPUWorkloads override the query locally without
    //    mutating the global namespaces prop, and clearing restores the global scope.
    const wlClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    wlClient.setQueryData(['gpus', 'workloads', '/api', 'ml', '', '', 50, 0], {
      context: 'demo-cluster',
      generatedAt: '2026-12-09T00:00:00Z',
      discovered: true,
      items: [],
      total: 0,
      visibleTotal: 3,
      limit: 50,
      offset: 0,
      hasMore: false,
      classes: [],
      selectedNamespaces: ['ml'],
      coverage: { pods: { state: 'full' } },
    })
    wlClient.setQueryData(['gpus', 'workloads', '/api', '', '', '', 50, 0], {
      context: 'demo-cluster',
      generatedAt: '2026-12-09T00:00:00Z',
      discovered: true,
      items: [],
      total: 0,
      visibleTotal: 0,
      limit: 50,
      offset: 0,
      hasMore: false,
      classes: [],
      selectedNamespaces: [],
      coverage: { pods: { state: 'full' } },
    })
    const clearGlobal = vi.fn()
    const host3 = document.createElement('div')
    document.body.appendChild(host3)
    const root3 = createRoot(host3)
    try {
      await act(async () => {
        root3.render(
          <QueryClientProvider client={wlClient}>
            <MemoryRouter initialEntries={['/gpus/workloads?ns=ml&namespaces=payments']}>
              <LocationCapture />
              <GPUWorkloads
                namespaces={['payments']}
                onClearNamespaces={clearGlobal}
                onInspect={() => {}}
                inspected={null}
              />
            </MemoryRouter>
          </QueryClientProvider>,
        )
      })
      expect(host3.textContent).toContain('No GPU workloads in namespace ml')
      const showAllBtn = [...host3.querySelectorAll('button')].find((b) =>
        b.textContent?.includes('Show all namespaces'),
      )
      expect(showAllBtn).toBeTruthy()
      await act(async () => {
        showAllBtn!.click()
      })
      expect(clearGlobal).not.toHaveBeenCalled()
      expect(latestLocation).toContain('scope=all')
      expect(latestLocation).not.toContain('ns=ml')
      expect(host3.textContent).toContain('Scope: All namespaces')
    } finally {
      act(() => root3.unmount())
      host3.remove()
      wlClient.clear()
    }
  })

  it('normalizes earlier Hub GPU workspace responses without crashing Overview', () => {
    // Earlier gpuWorkspace payloads omit class.unallocated, waiting.unscheduledGpuRequests,
    // workloadsInScope.attentionCount, holders, and prometheus while advertising gpuWorkspace: true.
    const baselineRaw = {
      context: 'hub-rolling-cluster',
      generatedAt: '2026-12-09T00:00:00Z',
      discovered: true,
      discoverySources: ['nodes', 'pods'],
      capacityAccessible: true,
      coverage: { nodes: { state: 'full' }, pods: { state: 'full' } },
      physicalInventory: { total: { value: 8, certainty: 'exact' }, provableNodes: 1, observedGpuNodes: 1 },
      classes: [
        {
          id: 'gpu:nvidia:h100:exclusive:nvidia.com/gpu',
          family: 'gpu',
          vendor: 'nvidia',
          product: 'NVIDIA H100',
          sharing: 'exclusive',
          resourceKey: 'nvidia.com/gpu',
          unit: 'gpu',
          unitLabel: 'GPUs',
          nodes: { value: 1, certainty: 'exact' },
          allocatable: { value: 8, certainty: 'exact' },
          requested: { value: 4, certainty: 'exact' },
          attentionCount: 0,
        },
      ],
      attention: [],
      attentionTotal: 0,
      attentionLowerBound: false,
      deviceAttentionCount: 0,
      workloadAttentionCount: 0,
      waiting: {
        unscheduledGpuPods: { value: 2, certainty: 'exact' },
      },
      telemetry: { state: 'not_queried', detail: 'Prometheus connected' },
      workloadsInScope: { total: 3, lowerBound: false, selectedNamespaces: [] },
    } as unknown as GPUWorkspaceResponse

    const normalized = normalizeGPUWorkspaceResponse(baselineRaw)
    expect(normalized.classes[0].unallocated).toEqual({ value: null, certainty: 'unknown' })
    expect(normalized.waiting.unscheduledGpuRequests).toEqual({ value: null, certainty: 'unknown' })
    expect(normalized.workloadsInScope?.attentionCount).toBe(0)

    const html = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={normalized}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={[]}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    expect(html).toContain('8 whole GPUs')
    expect(html).toContain('4 requested')
    expect(html).toContain('2 GPU pods pending')
    expect(html).toContain('Bound Pod holder summary unavailable.')

    // Pending demand with distinct resource keys renders per-key quantities without summing them.
    const mixedPendingHtml = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={{
            ...sampleWorkspace,
            waiting: {
              unscheduledGpuPods: { value: 2, certainty: 'exact' },
              unscheduledGpuRequests: { value: null, certainty: 'unknown' },
              unscheduledRequestsByKey: [
                { resourceKey: 'gpu.intel.com/xe', quantity: 4 },
                { resourceKey: 'nvidia.com/gpu', quantity: 2 },
              ],
            },
            attention: [
              {
                id: 'pend-mixed',
                severity: 'warning',
                category: 'workload',
                reason: 'Unschedulable',
                title: 'Pods pending',
                kind: 'Deployment',
                namespace: 'ml',
                name: 'mixed-app',
                affectedCount: 2,
                requestedByKey: [
                  { resourceKey: 'gpu.intel.com/xe', quantity: 4 },
                  { resourceKey: 'nvidia.com/gpu', quantity: 2 },
                ],
              },
            ],
            attentionTotal: 1,
          }}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={[]}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    expect(mixedPendingHtml).toContain('4 gpu.intel.com/xe, 2 nvidia.com/gpu')
    expect(mixedPendingHtml).toContain('4 gpu.intel.com/xe')
    expect(mixedPendingHtml).toContain('2 nvidia.com/gpu')
  })

  it('renders 3-segment cordoned/NotReady bar, fragmented maxNodeUnallocated hint, multi-key headline suppression, duplicate DRA pool copy, and /capacity Kueue link', async () => {
    // 1. 3-segment bar (occupied + cordoned/NotReady + free) and fragmented maxNodeUnallocated badge.
    const segmentedHtml = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={{
            ...sampleWorkspace,
            classes: [
              {
                ...sampleWorkspace.classes[0],
                nodes: { value: 3, certainty: 'exact' },
                allocatable: { value: 24, certainty: 'exact' },
                requested: { value: 10, certainty: 'exact' },
                unallocated: { value: 6, certainty: 'exact' },
                maxNodeUnallocated: 4,
                unavailableUnallocated: 8,
              },
            ],
          }}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={[]}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    expect(segmentedHtml).toContain('data-segment="occupied"')
    expect(segmentedHtml).toContain('data-segment="unavailable"')
    expect(segmentedHtml).toContain('up to 4 free/node')
    expect(segmentedHtml).toContain('8 on cordoned/NotReady nodes')
    expect(segmentedHtml).toContain('aria-valuetext="10 occupied, 8 on cordoned/NotReady nodes, 6 free of 24 allocatable GPUs (up to 4 per node)"')

    // 2. Suppress combined "N GPU units" headline when unconfirmed-sharing classes span >1 distinct resourceKey.
    const multiKeyUnconfirmedHtml = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={{
            ...sampleWorkspace,
            classes: [
              {
                ...sampleWorkspace.classes[0],
                id: 'gpu:nvidia:unknown:nvidia.com/gpu',
                sharing: 'unknown',
                resourceKey: 'nvidia.com/gpu',
                allocatable: { value: 4, certainty: 'exact' },
                requested: { value: 2, certainty: 'exact' },
                unallocated: { value: 2, certainty: 'exact' },
              },
              {
                ...sampleWorkspace.classes[0],
                id: 'gpu:amd:unknown:amd.com/gpu',
                vendor: 'AMD',
                product: 'AMD Instinct MI300X',
                sharing: 'unknown',
                resourceKey: 'amd.com/gpu',
                allocatable: { value: 4, certainty: 'exact' },
                requested: { value: 1, certainty: 'exact' },
                unallocated: { value: 3, certainty: 'exact' },
              },
            ],
          }}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={[]}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    expect(multiKeyUnconfirmedHtml).toContain('Accelerator inventory')
    expect(multiKeyUnconfirmedHtml).not.toContain('8 GPU units')

    // 3. Duplicate-device DRA pools show "Duplicate device names" instead of "Pool publishing" / "Publishing".
    const dupPoolOverviewHtml = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={{
            ...sampleWorkspace,
            classes: [
              {
                ...sampleWorkspace.classes[0],
                id: 'gpu:dra:dup',
                sharing: 'dra',
                resourceKey: 'dra:gpu.nvidia.com',
                unit: 'dra_device',
                unitLabel: 'DRA devices',
                allocatable: { value: null, certainty: 'unknown' },
                requested: { value: null, certainty: 'unknown' },
                unallocated: { value: null, certainty: 'unknown' },
                poolDuplicate: true,
                poolIncomplete: true,
              },
            ],
          }}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={[]}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    expect(dupPoolOverviewHtml).toContain('Duplicate device names')
    expect(dupPoolOverviewHtml).not.toContain('Pool publishing')

    const dupDevicesClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    dupDevicesClient.setQueryData(['gpus', 'devices', '/api', '', '', 50, 0], {
      context: 'dra-dup-test',
      generatedAt: '2026-12-09T00:00:00Z',
      discovered: true,
      items: [
        {
          id: 'dra/slice-dup-pool',
          nodeName: '',
          poolName: 'pool-dup',
          sliceName: 'slice-dup-pool',
          nodeAccessible: false,
          classId: 'gpu:dra:dup',
          family: 'gpu',
          vendor: 'NVIDIA',
          product: 'NVIDIA H100',
          sharing: 'dra',
          resourceKey: 'dra:gpu.nvidia.com',
          unit: 'dra_device',
          unitLabel: 'DRA devices',
          allocatable: { value: null, certainty: 'unknown' },
          poolDuplicate: true,
          poolIncomplete: true,
          requested: { value: null, certainty: 'unknown' },
          pods: { value: null, certainty: 'unknown' },
          issues: [],
        },
      ],
      total: 1,
      limit: 50,
      offset: 0,
      hasMore: false,
      classes: [],
      coverage: { nodes: { state: 'full' }, resourceSlices: { state: 'full' } },
    } satisfies GPUDevicesResponse)
    const dupPoolDevicesHtml = renderToStaticMarkup(
      <QueryClientProvider client={dupDevicesClient}>
        <MemoryRouter initialEntries={['/gpus/devices']}>
          <GPUDevices onInspect={() => {}} inspected={null} />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(dupPoolDevicesHtml.match(/Duplicate device names/g)?.length).toBe(1)
    expect(dupPoolDevicesHtml).not.toContain('Pool publishing')

    const dupDotHtml = renderToStaticMarkup(
      <DeviceHealthDot
        isPool
        poolDuplicate
        poolIncomplete={false}
        hasIssues={false}
        nodeAccessible={false}
      />,
    )
    expect(dupDotHtml).toContain('Duplicate device names')
    expect(dupDotHtml).not.toContain('Publishing')

    // 4. Empty-attention Kueue text link navigates to /capacity (not /capacity/demand) even when Karpenter is accessible.
    const visited: string[] = []
    function RouteCapture() {
      const loc = useLocation()
      visited.push(loc.pathname)
      return null
    }
    const host = document.createElement('div')
    document.body.appendChild(host)
    const root = createRoot(host)
    try {
      act(() => {
        root.render(
          <MemoryRouter initialEntries={['/gpus']}>
            <RouteCapture />
            <GPUOverview
              data={{
                ...sampleWorkspace,
                capacityDemandAccessible: true,
                attention: [],
                attentionTotal: 0,
                coverage: {
                  nodes: { state: 'full' },
                  pods: { state: 'full' },
                  kueueWorkloads: { state: 'full' },
                },
                waiting: {
                  unscheduledGpuPods: { value: 0, certainty: 'exact' },
                  unscheduledGpuRequests: { value: 0, certainty: 'exact' },
                  kueueAwaitingWorkloads: { value: 0, certainty: 'exact' },
                },
              }}
              dataUpdatedAt={Date.now()}
              isRefetchError={false}
              refetchError={null}
              namespaces={[]}
              onInspect={() => {}}
              inspected={null}
            />
          </MemoryRouter>,
        )
      })
      const inlineCapacityBtn = [
        ...host.querySelectorAll<HTMLButtonElement>('#gpu-needs-attention-list button'),
      ].find((b) => b.textContent?.trim() === 'Capacity')
      expect(inlineCapacityBtn).toBeTruthy()
      await act(async () => {
        inlineCapacityBtn!.click()
      })
      expect(visited[visited.length - 1]).toBe('/capacity')
    } finally {
      act(() => root.unmount())
      host.remove()
    }
  })

  it('renders GPU software rollout strip, holder hold durations, and proven waiting fragmentation notes', async () => {
    const sixDaysAgo = new Date(Date.now() - 6 * 24 * 60 * 60 * 1000).toISOString()
    const twoHoursAgo = new Date(Date.now() - 2 * 60 * 60 * 1000).toISOString()
    const inspected: Array<{ kind: string; group?: string; namespace?: string; name: string }> = []

    const fragWorkspace: GPUWorkspaceResponse = {
      ...sampleWorkspace,
      coverage: {
        nodes: { state: 'full' },
        pods: { state: 'full' },
        daemonSets: { state: 'full' },
      },
      classes: [
        {
          ...sampleWorkspace.classes[0],
          nodes: { value: 3, certainty: 'exact' },
          allocatable: { value: 24, certainty: 'exact' },
          requested: { value: 18, certainty: 'exact' },
          unallocated: { value: 6, certainty: 'exact' },
          maxNodeUnallocated: 2,
          attentionCount: 1,
        },
      ],
      stack: [
        {
          key: 'driver',
          label: 'Driver',
          desired: 3,
          ready: 3,
          daemonSets: [{ namespace: 'gpu-operator', name: 'nvidia-driver-daemonset' }],
        },
        {
          key: 'devicePlugin',
          label: 'Device plugin',
          desired: 3,
          ready: 2,
          daemonSets: [{ namespace: 'gpu-operator', name: 'nvidia-device-plugin-daemonset' }],
        },
        {
          key: 'dcgmExporter',
          label: 'DCGM exporter',
          desired: 3,
          ready: 3,
          daemonSets: [{ namespace: 'gpu-operator', name: 'nvidia-dcgm-exporter', readOnly: true }],
        },
      ],
      attention: [
        {
          id: 'iss-frag-single',
          severity: 'warning',
          reason: 'PodUnschedulable',
          title: '0/3 nodes are available: 3 Insufficient nvidia.com/gpu.',
          kind: 'Pod',
          namespace: 'ml',
          name: 'train-4gpu-0',
          category: 'workload',
          affectedCount: 1,
          requestedGpus: 4,
          requestedByKey: [{ resourceKey: 'nvidia.com/gpu', quantity: 4 }],
          waitingSince: twoHoursAgo,
        },
        {
          id: 'iss-frag-multi',
          severity: 'warning',
          reason: 'PodUnschedulable',
          title: '0/3 nodes are available: 3 Insufficient nvidia.com/gpu.',
          kind: 'Job',
          group: 'batch',
          namespace: 'ml',
          name: 'train-multi',
          category: 'workload',
          affectedCount: 2,
          requestedGpus: 8,
          perPodRequestedGpus: 4,
          requestedByKey: [{ resourceKey: 'nvidia.com/gpu', quantity: 8 }],
          waitingSince: twoHoursAgo,
        },
        {
          id: 'iss-fits-2gpu',
          severity: 'warning',
          reason: 'PodUnschedulable',
          title: '0/3 nodes are available: 3 node(s) had untolerated taint.',
          kind: 'Pod',
          namespace: 'ml',
          name: 'infer-2gpu-0',
          category: 'workload',
          affectedCount: 1,
          requestedGpus: 2,
          requestedByKey: [{ resourceKey: 'nvidia.com/gpu', quantity: 2 }],
          waitingSince: twoHoursAgo,
        },
      ],
      attentionTotal: 3,
      holders: {
        byWorkload: [
          {
            ref: { kind: 'StatefulSet', group: 'apps', namespace: 'ml', name: 'llm-train' },
            pods: 2,
            gpus: 16,
            product: 'NVIDIA A100 80GB',
            runningSince: sixDaysAgo,
          },
        ],
        totalWorkloads: 1,
        byNamespace: [
          {
            namespace: 'ml',
            workloads: 1,
            pods: 2,
            gpus: 16,
            product: 'NVIDIA A100 80GB',
            runningSince: sixDaysAgo,
          },
        ],
        totalNamespaces: 1,
        lowerBound: false,
      },
    }

    const host = document.createElement('div')
    document.body.appendChild(host)
    const root = createRoot(host)
    try {
      act(() => {
        root.render(
          <MemoryRouter initialEntries={['/gpus']}>
            <GPUOverview
              data={fragWorkspace}
              dataUpdatedAt={Date.now()}
              isRefetchError={false}
              refetchError={null}
              namespaces={[]}
              onInspect={(r) => inspected.push(r)}
              inspected={null}
            />
          </MemoryRouter>,
        )
      })

      const text = host.textContent ?? ''
      // 1. GPU software strip renders healthy + degraded 2/3, does NOT synthesize fake attention items.
      expect(text).toContain('GPU software')
      expect(text).toContain('Driver')
      expect(text).toContain('Device plugin')
      expect(text).toContain('2/3')
      expect(text).toContain('DCGM exporter')
      expect(host.querySelectorAll('#gpu-needs-attention-list > div')).toHaveLength(3)

      // Clickable DaemonSet button inspects DaemonSet; readOnly component is not a button.
      const buttons = [...host.querySelectorAll<HTMLButtonElement>('button')]
      const pluginBtn = buttons.find((b) => b.textContent?.includes('Device plugin'))
      expect(pluginBtn).toBeTruthy()
      await act(async () => {
        pluginBtn!.click()
      })
      expect(inspected).toContainEqual({
        kind: 'DaemonSet',
        group: 'apps',
        namespace: 'gpu-operator',
        name: 'nvidia-device-plugin-daemonset',
      })
      const dcgmBtn = buttons.find((b) => b.textContent?.includes('DCGM exporter'))
      expect(dcgmBtn).toBeUndefined()

      // 2. Proven fragmentation notes shown for 4-GPU single Pod and 4-GPU/pod Job, NOT for 2-GPU Pod (fits in max 2).
      expect(text).toContain('6 free across nodes, max 2 on one schedulable node (Pod requests 4)')
      expect(text).toContain('6 free across nodes, max 2 on one schedulable node (each Pod requests 4)')
      expect(text).not.toContain('Pod requests 2')

      // 3. Holder hold duration renders in Workload view and Namespace view.
      expect(text).toContain('6d')
      const nsBtn = buttons.find((b) => b.textContent?.trim() === 'Namespace')
      expect(nsBtn).toBeTruthy()
      await act(async () => {
        nsBtn!.click()
      })
      expect(host.textContent).toContain('6d')
    } finally {
      act(() => root.unmount())
      host.remove()
    }

    // 4. Denied DaemonSets and empty stack render cleanly; fragmentation note is suppressed when a non-exclusive class shares nvidia.com/gpu.
    const deniedAndSharedHtml = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={{
            ...fragWorkspace,
            coverage: { nodes: { state: 'full' }, pods: { state: 'full' }, daemonSets: { state: 'denied' } },
            stack: undefined,
            classes: [
              ...fragWorkspace.classes,
              {
                ...fragWorkspace.classes[0],
                id: 'gpu/nvidia/l4/time_sliced/nvidia.com-gpu',
                product: 'NVIDIA L4',
                sharing: 'time_sliced',
                sharingFactor: 4,
                resourceKey: 'nvidia.com/gpu',
                unit: 'share',
                unitLabel: 'shares',
              },
            ],
          }}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={[]}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    expect(deniedAndSharedHtml).toContain('unavailable (list DaemonSets denied)')
    expect(deniedAndSharedHtml).not.toContain('free across nodes, max')

    const emptyStackHtml = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={{
            ...fragWorkspace,
            stack: [],
          }}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={[]}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    expect(emptyStackHtml).toContain('none recognized')

    // 5. Standalone GPU software strip still renders when classes is empty (e.g. broken device plugin),
    // and SchedulingGated never gets a fragmentation note.
    const emptyClassesHtml = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/gpus']}>
        <GPUOverview
          data={{
            ...fragWorkspace,
            classes: [],
            attention: [
              {
                ...fragWorkspace.attention[0],
                id: 'iss-gated',
                reason: 'SchedulingGated',
              },
            ],
            attentionTotal: 1,
          }}
          dataUpdatedAt={Date.now()}
          isRefetchError={false}
          refetchError={null}
          namespaces={[]}
          onInspect={() => {}}
          inspected={null}
        />
      </MemoryRouter>,
    )
    expect(emptyClassesHtml).toContain('GPU software')
    expect(emptyClassesHtml).toContain('Device plugin')
    expect(emptyClassesHtml).not.toContain('free across nodes, max')
  })
})
