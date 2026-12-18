// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { Link, MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { KeyboardShortcutProvider } from '@skyhook-io/k8s-ui'
import type { GPUDevicesResponse } from '../../api/gpus'
import { GPUDevices } from './GPUDevices'

const calls: { classId?: string; q?: string; offset: number }[] = []
let response: Partial<GPUDevicesResponse> | undefined = {}
let queryState: { isPending?: boolean; isError?: boolean; error?: unknown } = {}

vi.mock('../../api/gpus', () => ({
  useGPUFleetTelemetry: () => ({ supported: false, data: undefined, isPending: false, error: null }),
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
