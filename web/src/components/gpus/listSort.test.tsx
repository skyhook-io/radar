// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { KeyboardShortcutProvider } from '@skyhook-io/k8s-ui'
import { GPUDevices } from './GPUDevices'
import { GPUWorkloads } from './GPUWorkloads'

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
vi.mock('./GPUDeviceRowActions', () => ({
  useGPUDeviceActionDialog: () => ({ start: vi.fn(), dialog: null }),
  GPUDeviceRowActions: () => null,
}))
vi.mock('./GPUWorkloadRowActions', () => ({
  useGPUWorkloadActionDialog: () => ({ start: vi.fn(), dialog: null }),
  GPUWorkloadRowActions: () => null,
}))

const json = (body: unknown) => new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } })
const summary = (computeMeanPercent: number) => ({ devices: 1, computeDevices: 1, computeMeanPercent, memoryDevices: 0 })

// Radar's side: 120 rows named r000…, r119 the busiest, sorted when the flag is on.
let radar: { sorts: boolean; total: number; readings: boolean; listEvaluatedAt: number; cellsEvaluatedAt: number }
let lists: string[]
let telemetryReads: number
const value = (name: string) => Number(name.slice(1)) % 100

function respond(input: string): Response {
  const url = new URL(input, 'http://localhost')
  const path = url.pathname.replace(/^.*\/api/, '')
  if (path === '/capabilities') return json({ features: { gpuWorkspace: true, gpuFleetTelemetry: true, ...(radar.sorts ? { gpuTelemetrySort: true } : {}) } })
  if (path === '/gpus/telemetry') {
    telemetryReads++
    const names = Array.from({ length: radar.total }, (_, i) => `r${String(i).padStart(3, '0')}`)
    return json({
      status: radar.readings ? 'available' : 'query_failed',
      evaluatedAt: radar.cellsEvaluatedAt,
      nodes: radar.readings ? names.map((node) => ({ node, unit: 'physical_gpu', sharing: 'exclusive', ...summary(value(node)) })) : [],
      workloads: radar.readings ? names.map((id) => ({ id, scheduledPods: 1, readingPods: 1, reading: { unit: 'physical_gpu', provenance: 'uid_verified', ...summary(value(id)) } })) : [],
      selectedNamespaces: [],
    })
  }
  if (path === '/gpus/devices' || path === '/gpus/workloads') {
    lists.push(url.search)
    const names = Array.from({ length: radar.total }, (_, i) => `r${String(i).padStart(3, '0')}`)
    const key = radar.sorts && radar.readings ? url.searchParams.get('sort') : null
    const dir = url.searchParams.get('dir') ?? 'desc'
    if (key) names.sort((a, b) => (dir === 'asc' ? value(a) - value(b) : value(b) - value(a)))
    const offset = Number(url.searchParams.get('offset'))
    const items = names.slice(offset, offset + 50).map((name) => path === '/gpus/devices'
      ? { id: name, nodeName: name, nodeAccessible: true, nodeReady: true, classId: 'a100', family: 'gpu', vendor: 'NVIDIA', product: 'A100', resourceKey: 'nvidia.com/gpu', sharing: 'exclusive', unit: 'gpu', unitLabel: 'GPUs', issues: [], allocatable: { value: 1, certainty: 'exact' }, requested: { value: 1, certainty: 'exact' }, pods: { value: 1, certainty: 'exact' } }
      : { id: name, ref: { kind: 'Pod', namespace: 'ml', name }, podCount: 1, runningPods: 1, pendingPods: 0, unknownPods: 0, status: 'running', requests: [], nodes: ['n'], nodeCount: 1, issues: [] })
    return json({
      context: 'c', generatedAt: '', items, total: radar.total, visibleTotal: radar.total, limit: 50, offset, hasMore: offset + 50 < radar.total, classes: [], coverage: {}, selectedNamespaces: [],
      ...(key ? { sort: { key, dir, evaluatedAt: radar.listEvaluatedAt } } : {}),
    })
  }
  return json({})
}

let container: HTMLDivElement
let root: Root
let client: QueryClient
beforeEach(() => {
  radar = { sorts: true, total: 120, readings: true, listEvaluatedAt: 100, cellsEvaluatedAt: 100 }
  lists = []
  telemetryReads = 0
  vi.stubGlobal('fetch', vi.fn(async (input: string) => respond(input)))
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

const names = () => [...container.querySelectorAll('tbody tr')].map((tr) => /r\d{3}/.exec(tr.textContent ?? '')?.[0])
const header = () => [...container.querySelectorAll('th')].find((th) => th.textContent === 'Compute')
const settle = (check: () => void) => act(async () => { await vi.waitFor(check) })
const click = (el: HTMLElement) => act(async () => { el.click() })
const next = () => [...container.querySelectorAll('button')].find((b) => b.textContent === 'Next')!

describe.each([
  ['devices', () => <GPUDevices onInspect={vi.fn()} inspected={null} />],
  ['workloads', () => <GPUWorkloads namespaces={[]} onClearNamespaces={vi.fn()} onInspect={vi.fn()} inspected={null} />],
])('%s list sort', (_, List) => {
  const mount = async () => {
    act(() => root.render(
      <QueryClientProvider client={client}><MemoryRouter><KeyboardShortcutProvider><List /></KeyboardShortcutProvider></MemoryRouter></QueryClientProvider>,
    ))
    await settle(() => { expect(names()).toHaveLength(50); expect(header()).toBeDefined() })
  }

  it('asks Radar for the whole list in order, from page 1, and keeps the order while paging', async () => {
    await mount()
    await click(next())
    await settle(() => expect(names()[0]).toBe('r050'))
    await click(header()!.querySelector('button')!)
    await settle(() => expect(names().slice(0, 2)).toEqual(['r099', 'r098']))
    expect(lists.at(-1)).toContain('sort=compute&dir=desc&limit=50&offset=0')
    expect(header()!.getAttribute('aria-sort')).toBe('descending')
    expect(container.textContent).toContain('Showing 1–50 of 120')
    expect(container.textContent).not.toContain('sorted within this page')
    await click(next())
    await settle(() => expect(names()[0]).toBe('r049'))
    expect(lists.at(-1)).toContain('sort=compute&dir=desc&limit=50&offset=50')

    await click(header()!.querySelector('button')!)
    await settle(() => expect(names()[0]).toBe('r000'))
    expect(lists.at(-1)).toContain('dir=asc&limit=50&offset=0')
    await click(header()!.querySelector('button')!)
    await settle(() => expect(header()!.getAttribute('aria-sort')).toBe('none'))
    expect(names()[1]).toBe('r001')
  })

  it('keeps the rows up while the sorted list loads', async () => {
    await mount()
    vi.stubGlobal('fetch', vi.fn(() => new Promise<Response>(() => {})))
    await click(header()!.querySelector('button')!)
    expect(names()).toHaveLength(50)
    expect(header()!.getAttribute('aria-sort')).toBe('none')
    expect(container.textContent).not.toContain('not sorted')
  })

  it('does not claim a sort Radar could not apply', async () => {
    radar.readings = false
    await mount()
    await click(header()!.querySelector('button')!)
    await settle(() => expect(container.textContent).toContain('not sorted, live readings are unavailable'))
    expect(names()[0]).toBe('r000')
    expect(header()!.getAttribute('aria-sort')).toBe('none')
  })

  it('reads the cells again, once, when the list was sorted by a newer read', async () => {
    await mount()
    radar.listEvaluatedAt = 130
    const before = telemetryReads
    await click(header()!.querySelector('button')!)
    await settle(() => expect(telemetryReads).toBe(before + 1))
    await act(async () => { await new Promise((r) => setTimeout(r, 30)) })
    expect(telemetryReads).toBe(before + 1)
  })

  it('an older Radar sorts in the browser only while the whole list is on the page', async () => {
    radar.sorts = false
    await mount()
    expect(header()!.querySelector('button')).toBeNull()

    radar.total = 50
    await act(async () => { await client.invalidateQueries() })
    await settle(() => expect(header()!.querySelector('button')).not.toBeNull())
    await click(header()!.querySelector('button')!)
    expect(names()[0]).toBe('r049')
    expect(header()!.getAttribute('aria-sort')).toBe('descending')
    expect(lists.every((q) => !q.includes('sort='))).toBe(true)

    radar.total = 120
    await act(async () => { await client.invalidateQueries() })
    await settle(() => expect(container.textContent).toContain('of 120'))
    expect(names()[0]).toBe('r000')
    expect(header()!.querySelector('button')).toBeNull()
  })
})
