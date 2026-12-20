// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider, useQuery } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { KeyboardShortcutProvider } from '@skyhook-io/k8s-ui'
import type { GPUWorkloadsResponse } from '../../api/gpus'
import { GPUWorkloads } from './GPUWorkloads'

const calls: { namespaces: string[]; classId?: string; vcluster?: string; q?: string; offset: number }[] = []
const fetcher = vi.fn<(args: { namespaces: string[]; classId?: string; vcluster?: string; q?: string; offset: number }) => Promise<GPUWorkloadsResponse>>()

vi.mock('../../api/gpus', () => ({
  useGPUFleetTelemetry: () => ({ supported: false, data: undefined, isPending: false, error: null }),
  useGPUWorkloads: (args: { namespaces: string[]; classId?: string; vcluster?: string; q?: string; limit?: number; offset?: number }) => {
    const offset = args.offset ?? 0
    calls.push({ namespaces: args.namespaces, classId: args.classId, vcluster: args.vcluster, q: args.q, offset })
    const nsKey = [...args.namespaces].sort().join(',')
    return useQuery<GPUWorkloadsResponse>({
      queryKey: ['gpus', 'workloads', nsKey, args.classId ?? '', args.vcluster ?? '', args.q ?? '', offset],
      queryFn: () => fetcher({ namespaces: args.namespaces, classId: args.classId, vcluster: args.vcluster, q: args.q, offset }),
      retry: false,
    })
  },
}))

vi.mock('./GPUWorkloadRowActions', () => ({
  useGPUWorkloadActionDialog: () => ({ start: vi.fn(), dialog: null }),
  GPUWorkloadRowActions: () => null,
}))

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

let container: HTMLDivElement
let root: Root
let client: QueryClient

beforeEach(() => {
  calls.length = 0
  fetcher.mockReset()
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
})

afterEach(() => {
  act(() => root.unmount())
  client.clear()
  container.remove()
})

function renderWorkloads() {
  act(() => {
    root.render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/gpus/workloads']}>
          <KeyboardShortcutProvider>
            <GPUWorkloads
              namespaces={[]}
              onClearNamespaces={vi.fn()}
              onInspect={vi.fn()}
              inspected={null}
            />
          </KeyboardShortcutProvider>
        </MemoryRouter>
      </QueryClientProvider>,
    )
  })
}

async function flush() {
  await act(async () => {
    await new Promise((r) => setTimeout(r, 0))
  })
}

describe('GPUWorkloads vCluster attribution and filtering', () => {
  it('hides vCluster dropdown when no vClusters exist in scope', async () => {
    fetcher.mockResolvedValue({
      context: 'c',
      generatedAt: '',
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
    renderWorkloads()
    await flush()
    expect(container.querySelector('select[aria-label="Filter by vCluster"]')).toBeNull()
  })

  it('renders vCluster badges, tenant subline, disambiguates duplicate names, and filters on click', async () => {
    const resp: GPUWorkloadsResponse = {
      context: 'c',
      generatedAt: '',
      items: [
        {
          id: '/Pod/team-a/trainer-0-x-default-x-dev',
          ref: { kind: 'Pod', namespace: 'team-a', name: 'trainer-0-x-default-x-dev' },
          podCount: 1,
          runningPods: 1,
          pendingPods: 0,
          unknownPods: 0,
          status: 'running',
          requests: [{ id: 'r1', resourceKey: 'nvidia.com/gpu', sharing: 'exclusive', unit: 'gpu', unitLabel: 'GPUs', quantity: 1 }],
          nodes: ['gpu-1'],
          nodeCount: 1,
          issues: [],
          vcluster: { id: 'team-a/dev', name: 'dev', hostNamespace: 'team-a', tenantNamespace: 'default', tenantName: 'trainer-0' },
        },
        {
          id: '/Pod/team-b/trainer-0-x-default-x-dev',
          ref: { kind: 'Pod', namespace: 'team-b', name: 'trainer-0-x-default-x-dev' },
          podCount: 1,
          runningPods: 1,
          pendingPods: 0,
          unknownPods: 0,
          status: 'running',
          requests: [{ id: 'r2', resourceKey: 'nvidia.com/gpu', sharing: 'exclusive', unit: 'gpu', unitLabel: 'GPUs', quantity: 1 }],
          nodes: ['gpu-1'],
          nodeCount: 1,
          issues: [],
          vcluster: { id: 'team-b/dev', name: 'dev', hostNamespace: 'team-b', tenantNamespace: 'default', tenantName: 'trainer-0' },
        },
      ],
      total: 2,
      visibleTotal: 2,
      limit: 50,
      offset: 0,
      hasMore: false,
      classes: [],
      vclusters: [
        { id: 'team-a/dev', name: 'dev', hostNamespace: 'team-a' },
        { id: 'team-b/dev', name: 'dev', hostNamespace: 'team-b' },
      ],
      selectedNamespaces: [],
      coverage: { pods: { state: 'full' } },
    }
    fetcher.mockResolvedValue(resp)
    renderWorkloads()
    await flush()

    const select = container.querySelector('select[aria-label="Filter by vCluster"]') as HTMLSelectElement | null
    expect(select).not.toBeNull()
    const optionTexts = [...select!.options].map((o) => o.textContent)
    expect(optionTexts).toEqual(['All vClusters', 'dev (team-a)', 'dev (team-b)'])
    expect(container.textContent).toContain('default/trainer-0')

    // Click the vCluster badge on the secondary line and confirm useGPUWorkloads gets composite vcluster ID
    // without rendering a redundant vCluster filter chip beside the dropdown.
    const vcBtn = [...container.querySelectorAll('button')].find((b) => b.textContent === 'vCluster: dev (team-a)')
    expect(vcBtn).toBeDefined()
    await act(async () => {
      vcBtn!.click()
    })
    await flush()
    expect(calls.some((c) => c.vcluster === 'team-a/dev')).toBe(true)
    expect(container.querySelector('[aria-label^="Remove vCluster:"]')).toBeNull()
  })
})
