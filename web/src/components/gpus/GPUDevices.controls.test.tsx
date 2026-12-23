// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { Link, MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { KeyboardShortcutProvider } from '@skyhook-io/k8s-ui'
import type { GPUDevicesResponse, GPUFleetTelemetryResponse } from '../../api/gpus'
import { GPUDevices } from './GPUDevices'

const calls: { classId?: string; q?: string; offset: number }[] = []
let response: Partial<GPUDevicesResponse> | undefined = {}
let telemetry: { supported: boolean; data?: Partial<GPUFleetTelemetryResponse> } = { supported: false }
let queryState: { isPending?: boolean; isError?: boolean; error?: unknown } = {}

vi.mock('../../api/gpus', () => ({
  useGPUFleetTelemetry: () => ({ data: undefined, isPending: false, error: null, ...telemetry }),
  useGPUDevices: (args: { classId?: string; q?: string; offset: number }) => {
    calls.push({ classId: args.classId, q: args.q, offset: args.offset })
    return {
      data: response
        ? { context: 'c', generatedAt: '', items: [], total: 0, limit: 50, offset: args.offset, hasMore: false, classes: [], coverage: {}, ...response }
        : undefined,
      isPending: queryState.isPending ?? false,
      isFetching: false,
      isError: queryState.isError ?? false,
      isRefetchError: false,
      error: queryState.error ?? null,
      dataUpdatedAt: 0,
      refetch: vi.fn(),
    }
  },
}))

// Row actions read through React Query; their behaviour is covered in GPUDeviceRowActions.test.tsx.
vi.mock('./GPUDeviceRowActions', () => ({
  useGPUDeviceActionDialog: () => ({ start: vi.fn(), dialog: null }),
  GPUDeviceRowActions: () => null,
}))

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

const row = {
  id: 'n1', nodeName: 'demo-a100-1', classId: 'a100', product: 'NVIDIA A100', resourceKey: 'nvidia.com/gpu',
  sharing: 'exclusive', unitLabel: 'GPUs', nodeAccessible: true, nodeReady: true, issues: [],
  allocatable: { value: 8, certainty: 'exact' }, requested: { value: 8, certainty: 'exact' }, pods: { value: 1, certainty: 'exact' },
} as unknown as GPUDevicesResponse['items'][number]

let container: HTMLDivElement
let root: Root
beforeEach(() => {
  calls.length = 0
  response = {}
  queryState = {}
  telemetry = { supported: false }
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
})
afterEach(() => {
  act(() => root.unmount())
  container.remove()
})

function render(entry = '/gpus/devices', extra?: React.ReactNode) {
  act(() => {
    root.render(
      <MemoryRouter initialEntries={[entry]}>
        <KeyboardShortcutProvider>
          {extra}
          <GPUDevices onInspect={vi.fn()} inspected={null} />
        </KeyboardShortcutProvider>
      </MemoryRouter>,
    )
  })
}
const input = () => container.querySelector<HTMLInputElement>('input[aria-label="Filter GPU devices"]')!
const button = (name: string) => [...container.querySelectorAll('button')].find((b) => b.textContent === name)!
function type(el: HTMLInputElement, value: string) {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(el, value)
  el.dispatchEvent(new Event('input', { bubbles: true }))
}

describe('GPUDevices list controls', () => {
  it('focuses the filter with / and lets clicks through the search icon, without stealing focus from a modal', () => {
    render(
      '/gpus/devices',
      <div role="dialog" aria-modal="true">
        <button type="button">Close modal</button>
      </div>,
    )
    const modalBtn = button('Close modal')
    modalBtn.focus()
    expect(document.activeElement).toBe(modalBtn)
    act(() => { modalBtn.dispatchEvent(new KeyboardEvent('keydown', { key: '/', bubbles: true })) })
    expect(document.activeElement).toBe(modalBtn)

    modalBtn.blur()
    act(() => { document.body.dispatchEvent(new KeyboardEvent('keydown', { key: '/', bubbles: true })) })
    expect(document.activeElement).toBe(input())
    expect(container.querySelector('svg')?.getAttribute('class')).toContain('pointer-events-none')
  })

  it('pages forward, and a new search starts again from the first page', () => {
    response = { items: [row], total: 240, hasMore: true }
    render()
    act(() => button('Next').click())
    expect(calls.at(-1)).toEqual({ classId: undefined, q: undefined, offset: 50 })
    act(() => type(input(), 'a100'))
    expect(calls.at(-1)).toEqual({ classId: undefined, q: 'a100', offset: 0 })
  })

  it('says the page is empty, not the filter, when the list shrank under an open page and jumps back to valid rows', () => {
    response = { items: [row], total: 240, hasMore: true }
    render()
    act(() => button('Next').click())
    act(() => button('Next').click())
    act(() => button('Next').click())
    expect(calls.at(-1)?.offset).toBe(150)

    response = { items: [], offset: 150, total: 43, hasMore: false }
    render()
    expect(container.textContent).toContain('No GPU devices on this page.')
    expect(container.textContent).not.toContain('match this filter')
    expect(container.textContent).toContain('No rows on this page · 43 in total')
    expect(button('Previous').disabled).toBe(false)
    act(() => button('Previous').click())
    expect(calls.at(-1)?.offset).toBe(0)
  })

  it('resets offset to 0 when the URL class filter changes', () => {
    response = { items: [row], total: 240, hasMore: true }
    render('/gpus/devices?class=a100', <Link to="/gpus/devices">All devices</Link>)
    act(() => button('Next').click())
    expect(calls.at(-1)).toEqual({ classId: 'a100', q: undefined, offset: 50 })
    const allLink = container.querySelector('a')!
    act(() => allLink.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, button: 0 })))
    expect(calls.at(-1)).toEqual({ classId: undefined, q: undefined, offset: 0 })
  })

  it('keeps search and pager controls available when a paged or filtered request fails', () => {
    response = { items: [row], total: 240, hasMore: true }
    render()
    act(() => button('Next').click())
    expect(calls.at(-1)?.offset).toBe(50)

    response = undefined
    queryState = { isError: true, error: new Error('page 503') }
    render()
    expect(container.textContent).toContain('Could not load GPU devices')
    expect(container.textContent).toContain('page 503')
    expect(input()).not.toBeNull()
    expect(button('Retry')).toBeDefined()
    expect(button('Previous').disabled).toBe(false)
    act(() => button('Previous').click())
    expect(calls.at(-1)?.offset).toBe(0)
  })
})

describe('GPUDevices telemetry sort', () => {
  const GiB = 1024 ** 3
  const device = (name: string, over: object = {}) => ({ ...row, id: name, nodeName: name, family: 'gpu', vendor: 'NVIDIA', unit: 'gpu', ...over })
  const reading = (node: string, computeMeanPercent: number | undefined, usedGiB: number) => ({
    node, unit: 'physical_gpu', sharing: 'exclusive', devices: 1, computeDevices: 1, computeMeanPercent, memoryDevices: 1, fbUsedBytes: usedGiB * GiB, fbTotalBytes: 80 * GiB,
  })
  const names = () => [...container.querySelectorAll('tbody tr')].map((tr) => /^(silent|busy|zero|warm|amd|other)-\d/.exec(tr.textContent ?? '')?.[0])
  const header = (label: string) => [...container.querySelectorAll('th')].find((th) => th.textContent === label)
  const clickHeader = (label: string) => act(() => header(label)!.querySelector('button')!.click())

  beforeEach(() => {
    response = {
      items: ['silent-1', 'warm-1', 'zero-1', 'busy-1'].map((n) => device(n)).concat(device('amd-1', { vendor: 'AMD' })) as never,
      total: 5,
    }
    telemetry = {
      supported: true,
      data: { status: 'available', workloads: [], nodes: [reading('busy-1', 90, 5), reading('zero-1', 0, 70), reading('warm-1', 40, 20)] as never },
    }
  })

  it('cycles compute through descending, ascending and the default order, unmeasured rows last', () => {
    render()
    const original = ['silent-1', 'warm-1', 'zero-1', 'busy-1', 'amd-1']
    expect(names()).toEqual(original)
    expect(header('Compute')!.getAttribute('aria-sort')).toBe('none')
    clickHeader('Compute')
    expect(names()).toEqual(['busy-1', 'warm-1', 'zero-1', 'silent-1', 'amd-1'])
    expect(header('Compute')!.getAttribute('aria-sort')).toBe('descending')
    clickHeader('Compute')
    expect(names()).toEqual(['zero-1', 'warm-1', 'busy-1', 'silent-1', 'amd-1'])
    expect(header('Compute')!.getAttribute('aria-sort')).toBe('ascending')
    clickHeader('Compute')
    expect(names()).toEqual(original)
  })

  it('starts a newly picked column descending, by memory used', () => {
    render()
    clickHeader('Compute')
    clickHeader('GPU memory')
    expect(names()).toEqual(['zero-1', 'warm-1', 'busy-1', 'silent-1', 'amd-1'])
    expect(header('Compute')!.getAttribute('aria-sort')).toBe('none')
  })

  it('sorts inside each class and keeps the classes in place', () => {
    response = { items: [device('warm-1'), device('busy-1'), device('other-1', { classId: 'h100' }), device('zero-1', { classId: 'h100' })] as never, total: 4 }
    render()
    clickHeader('Compute')
    expect(names()).toEqual(['busy-1', 'warm-1', 'zero-1', 'other-1'])
  })

  it('says a sort covers only this page when there are more pages', () => {
    render()
    clickHeader('Compute')
    expect(container.textContent).not.toContain('sorted within this page')
    response = { ...response, total: 240, hasMore: true }
    render()
    expect(container.textContent).toContain('Showing 1–5 of 240 · sorted within this page')
    clickHeader('Compute')
    clickHeader('Compute')
    expect(container.textContent).not.toContain('sorted within this page')
  })

  it('drops the sort with the columns on a Radar without telemetry', () => {
    render()
    clickHeader('Compute')
    telemetry = { supported: false }
    response = { ...response, total: 240, hasMore: true }
    render()
    expect(header('Compute')).toBeUndefined()
    expect(names()[0]).toBe('silent-1')
    expect(container.textContent).not.toContain('sorted within this page')
  })
})

describe('GPUDevices node status', () => {
  const pending = (label: string, level = 'degraded') => ({ nodePending: { label, level } })
  const status = (over: object) => {
    response = { items: [{ ...row, ...over }] as never, total: 1 }
    render()
    const text = [...container.querySelectorAll('span')].find((s) => /^(Pending|Ready|NotReady|Cordoned|Attention|Node unreadable|DRA pool)/.test(s.textContent ?? ''))!
    return { text: text.textContent, dot: text.querySelector('[class*="bg-"]')?.className, cell: text.parentElement!.textContent }
  }

  it.each([
    ['Pending replacement (HyperPod)', 'degraded', true, 'bg-amber-500'],
    ['Pending reboot (HyperPod)', 'degraded', true, 'bg-amber-500'],
    ['Pending replacement (HyperPod) · NotReady', 'unhealthy', false, 'bg-rose-500'],
  ])('shows "%s" as the Nodes list does', (label, level, nodeReady, dot) => {
    const shown = status({ nodeReady, ...pending(label, level) })
    expect(shown.text).toBe(label)
    expect(shown.dot).toContain(dot)
  })

  it('keeps the issue count and the cordon next to it', () => {
    const shown = status({ unschedulable: true, issues: [{ id: 'i1', title: 'GPU fault' }], ...pending('Pending reboot (HyperPod)') })
    expect(shown.cell).toContain('Pending reboot (HyperPod)')
    expect(shown.cell).toContain('Cordoned')
    expect(shown.cell).toContain('1 issue')
  })

  it.each([
    [{}, 'Ready'],
    [{ nodeReady: false }, 'NotReady'],
    [{ unschedulable: true }, 'Cordoned'],
    [{ nodeAccessible: false, nodeReady: undefined }, 'Node unreadable'],
    [{ nodeName: '', poolName: 'fabric', nodeAccessible: false, nodeReady: undefined }, 'DRA pool'],
  ])('leaves %j as "%s" without it', (over, text) => {
    expect(status(over).text).toBe(text)
  })
})
