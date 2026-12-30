// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider, useQuery } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { KeyboardShortcutProvider } from '@skyhook-io/k8s-ui'
import type { GPUFleetTelemetryResponse, GPUWorkloadsResponse } from '../../api/gpus'
import { GPUWorkloads } from './GPUWorkloads'

let telemetry: { supported: boolean; data?: Partial<GPUFleetTelemetryResponse> } = { supported: false }
const calls: { namespaces: string[]; classId?: string; q?: string; offset: number }[] = []
const fetcher = vi.fn<(args: { namespaces: string[]; classId?: string; q?: string; offset: number }) => Promise<GPUWorkloadsResponse>>()

vi.mock('../../api/gpus', () => ({
  useGPUFleetTelemetry: () => ({ data: undefined, isPending: false, error: null, ...telemetry }),
  useGPUWorkloads: (args: { namespaces: string[]; classId?: string; q?: string; limit?: number; offset?: number }) => {
    const offset = args.offset ?? 0
    calls.push({ namespaces: args.namespaces, classId: args.classId, q: args.q, offset })
    const nsKey = [...args.namespaces].sort().join(',')
    return useQuery<GPUWorkloadsResponse>({
      queryKey: ['gpus', 'workloads', nsKey, args.classId ?? '', args.q ?? '', offset],
      queryFn: () => fetcher({ namespaces: args.namespaces, classId: args.classId, q: args.q, offset }),
      retry: false,
    })
  },
}))

vi.mock('./GPUWorkloadRowActions', async () => {
  const { useState } = await import('react')
  function Dialog() {
    const [clicks, setClicks] = useState(0)
    return <button type="button" onClick={() => setClicks(clicks + 1)}>{`dialog ${clicks}`}</button>
  }
  return {
    useGPUWorkloadActionDialog: () => {
      const [open, setOpen] = useState(false)
      return { start: () => setOpen(true), dialog: open && <Dialog /> }
    },
    GPUWorkloadRowActions: ({ row, onStart }: { row: unknown; onStart: (action: string, row: unknown) => void }) => (
      <button type="button" onClick={() => onStart('scale', row)}>Act</button>
    ),
  }
})

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

const row = {
  id: 'w1',
  ref: { kind: 'Deployment', namespace: 'payments', name: 'trainer' },
  podCount: 2,
  runningPods: 2,
  pendingPods: 0,
  unknownPods: 0,
  status: 'running',
  requests: [{ resourceKey: 'nvidia.com/gpu', sharing: 'exclusive', unit: 'gpu', unitLabel: 'GPUs', quantity: 2 }],
  nodes: ['gpu-1'],
  nodeCount: 1,
  issues: [],
} as unknown as GPUWorkloadsResponse['items'][number]

function page(overrides: Partial<GPUWorkloadsResponse> = {}): GPUWorkloadsResponse {
  return {
    context: 'c',
    generatedAt: '',
    items: [row],
    total: 120,
    visibleTotal: 120,
    limit: 50,
    offset: 0,
    hasMore: true,
    classes: [],
    selectedNamespaces: ['payments'],
    coverage: { pods: { state: 'full' } },
    ...overrides,
  }
}

let container: HTMLDivElement
let root: Root
let client: QueryClient

beforeEach(() => {
  calls.length = 0
  telemetry = { supported: false }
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

function renderWorkloads(namespaces: string[], onClearNamespaces = vi.fn()) {
  act(() => {
    root.render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/gpus/workloads']}>
          <KeyboardShortcutProvider>
            <GPUWorkloads
              namespaces={namespaces}
              onClearNamespaces={onClearNamespaces}
              onInspect={vi.fn()}
              inspected={null}
            />
          </KeyboardShortcutProvider>
        </MemoryRouter>
      </QueryClientProvider>,
    )
  })
}

const button = (name: string) => [...container.querySelectorAll('button')].find((b) => b.textContent === name)

describe('GPUWorkloads list controls', () => {
  it('keeps namespace chip, search, and Retry focus mounted across a scoped error and retry', async () => {
    let resolveRetry!: (value: GPUWorkloadsResponse) => void
    fetcher.mockRejectedValueOnce(new Error('namespace outside scope'))
    fetcher.mockImplementationOnce(() => new Promise<GPUWorkloadsResponse>((resolve) => { resolveRetry = resolve }))
    const onClearNamespaces = vi.fn()

    renderWorkloads(['payments'], onClearNamespaces)
    await act(async () => { await vi.waitFor(() => expect(button('Retry')).toBeDefined()) })

    expect(container.querySelector('input[aria-label="Filter GPU workloads"]')).not.toBeNull()
    expect(container.querySelector('[aria-label="Remove Namespace: payments"]')).not.toBeNull()

    const retryBtn = button('Retry')!
    retryBtn.focus()
    expect(document.activeElement).toBe(retryBtn)

    await act(async () => {
      retryBtn.click()
      await vi.waitFor(() => expect(button('Retrying…')).toBeDefined())
    })

    expect(document.activeElement).toBe(button('Retrying…'))
    expect(container.querySelector('[role="status"]')?.textContent).toContain('Retrying')

    await act(async () => {
      resolveRetry(page())
      await vi.waitFor(() => expect(container.textContent).toContain('trainer'))
    })
  })

  it('keeps Retry mounted and focused during background refetches too', async () => {
    let resolveBg!: (value: GPUWorkloadsResponse) => void
    fetcher.mockRejectedValueOnce(new Error('temporary 503'))
    fetcher.mockImplementationOnce(() => new Promise<GPUWorkloadsResponse>((resolve) => { resolveBg = resolve }))

    renderWorkloads(['payments'])
    await act(async () => { await vi.waitFor(() => expect(button('Retry')).toBeDefined()) })

    const retryBtn = button('Retry')!
    retryBtn.focus()
    expect(document.activeElement).toBe(retryBtn)

    await act(async () => {
      void client.refetchQueries()
      await vi.waitFor(() => expect(button('Retrying…')).toBeDefined())
    })
    expect(document.activeElement).toBe(button('Retrying…'))

    await act(async () => {
      resolveBg(page())
      await vi.waitFor(() => expect(container.textContent).toContain('trainer'))
    })
  })

  it('resets offset before querying when the namespace scope changes', async () => {
    fetcher.mockImplementation(async (args) => page({ offset: args.offset, hasMore: args.offset === 0 }))
    renderWorkloads(['payments'])
    await act(async () => { await vi.waitFor(() => expect(button('Next')?.disabled).toBe(false)) })

    await act(async () => {
      button('Next')!.click()
      await vi.waitFor(() => expect(calls.at(-1)?.offset).toBe(50))
    })

    calls.length = 0
    await act(async () => {
      renderWorkloads(['ml'])
      await vi.waitFor(() => expect(container.textContent).toContain('trainer'))
    })
    expect(calls[0]).toEqual({ namespaces: ['ml'], classId: undefined, q: undefined, offset: 0 })
  })

  it('keeps an open row action dialog, and its state, when the last row leaves and the page shows its empty state', async () => {
    fetcher.mockResolvedValueOnce(page({ total: 1, visibleTotal: 1, hasMore: false }))
    fetcher.mockResolvedValueOnce(page({ items: [], total: 0, visibleTotal: 0, hasMore: false }))
    renderWorkloads(['payments'])
    await act(async () => { await vi.waitFor(() => expect(button('Act')).toBeDefined()) })

    act(() => button('Act')!.click())
    act(() => button('dialog 0')!.click())
    await act(async () => {
      void client.refetchQueries()
      await vi.waitFor(() => expect(container.textContent).toContain('No GPU workloads in namespace payments'))
    })
    expect(button('dialog 1')).toBeDefined()
  })
})

describe('GPUWorkloads telemetry sort', () => {
  it('cycles compute and memory with shared and unmeasured workloads last, across a telemetry refresh', async () => {
    const GiB = 1024 ** 3
    const reading = (id: string, computeMeanPercent: number, usedGiB: number) => ({
      id, scheduledPods: 1, readingPods: 1,
      reading: { unit: 'physical_gpu', provenance: 'uid_verified', devices: 1, computeDevices: 1, computeMeanPercent, memoryDevices: 1, fbUsedBytes: usedGiB * GiB, fbTotalBytes: 80 * GiB },
    })
    const shared = { id: 'shared', scheduledPods: 1, readingPods: 0, sharedPods: 1, sharedDevices: { devices: 1, computeDevices: 1, computeMeanPercent: 99, memoryDevices: 1, fbUsedBytes: 79 * GiB, fbTotalBytes: 80 * GiB } }
    telemetry = { supported: true, data: { status: 'available', nodes: [], workloads: [shared, reading('warm', 40, 20), reading('zero', 0, 70), reading('busy', 90, 5)] as never } }
    const order = ['shared', 'silent', 'warm', 'zero', 'busy']
    fetcher.mockResolvedValue(page({ items: order.map((id) => ({ ...row, id, ref: { ...row.ref, name: id } })), total: 5, visibleTotal: 5, hasMore: false }))
    renderWorkloads([])
    await act(async () => { await vi.waitFor(() => expect(container.querySelectorAll('tbody tr')).toHaveLength(5)) })

    const names = () => [...container.querySelectorAll('tbody tr')].map((tr) => order.find((n) => tr.textContent?.startsWith(`Deployment${n}`)))
    const header = (label: string) => [...container.querySelectorAll('th')].find((th) => th.textContent === label)!
    const clickHeader = (label: string) => act(() => header(label).querySelector('button')!.click())

    expect(names()).toEqual(order)
    clickHeader('Compute')
    expect(names()).toEqual(['busy', 'warm', 'zero', 'shared', 'silent'])
    clickHeader('Compute')
    expect(names()).toEqual(['zero', 'warm', 'busy', 'shared', 'silent'])
    clickHeader('Compute')
    expect(names()).toEqual(order)
    clickHeader('GPU memory')
    expect(names()).toEqual(['zero', 'warm', 'busy', 'shared', 'silent'])
    expect(header('GPU memory').getAttribute('aria-sort')).toBe('descending')

    telemetry = { supported: true, data: { status: 'available', nodes: [], workloads: [shared, reading('warm', 40, 75), reading('zero', 0, 70)] as never } }
    renderWorkloads([])
    expect(names()).toEqual(['warm', 'zero', 'shared', 'silent', 'busy'])
  })
})
