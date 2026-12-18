// @vitest-environment jsdom
import { StrictMode, act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import type { TimelineEvent } from '../../types'
import { WorkloadView } from './WorkloadView'

vi.mock('../timeline/TimelineSwimlanes', () => ({ TimelineSwimlanes: () => null }))

const resource = { apiVersion: 'batch/v1', kind: 'CronJob', metadata: { name: 'nightly', namespace: 'demo', uid: 'cronjob-1' }, spec: { schedule: '0 * * * *' } }
const row = (id: string, minutesAgo: number): TimelineEvent => ({
  id, uid: 'cronjob-1', kind: 'CronJob', apiVersion: 'batch/v1', namespace: 'demo', name: 'nightly',
  source: 'k8s_event', eventType: 'Warning', reason: 'InvalidSchedule', message: `report ${id}`,
  timestamp: new Date(Date.now() - minutesAgo * 60_000).toISOString(),
})
const focus = { id: 'target' }
let root: Root
let container: HTMLDivElement
const scroll = vi.fn()
beforeEach(() => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
  vi.stubGlobal('CSS', { escape: (id: string) => id })
  HTMLElement.prototype.scrollIntoView = scroll
  scroll.mockClear()
  container = document.createElement('div')
  document.body.append(container)
  root = createRoot(container)
})
afterEach(async () => {
  await act(async () => root.unmount())
  container.remove()
  vi.unstubAllGlobals()
})

async function render(events: TimelineEvent[], options: { truncated?: boolean; loadOlder?: () => void; loadingOlder?: boolean; error?: Error; target?: { id: string }; flush?: boolean } = {}) {
  const view = (<WorkloadView
    kind="cronjobs" namespace="demo" name="nightly" resource={resource} onBack={() => {}}
    expanded activeTab="timeline" allEvents={events} historyScoped timelineFocusEvent={options.target ?? focus}
    historyTruncated={options.truncated} onLoadOlderHistory={options.loadOlder}
    loadingOlderHistory={options.loadingOlder} olderHistoryError={options.error}
  />)
  await act(async () => { root.render(<StrictMode>{view}</StrictMode>) })
  if (options.flush) {
    const flushFrame = () => new Promise<void>(resolve => { requestAnimationFrame(() => resolve()) })
    await act(flushFrame)
    await act(flushFrame)
  }
}

it('scrolls to the exact report even among warnings with the same reason', async () => {
  // jsdom has no layout: give the list a 250px viewport of 100px rows and fire
  // ResizeObserver so Virtuoso runs its real DOM scrollTo path (4.18.20+
  // VirtuosoMockContext bypasses element.scrollTo).
  vi.stubGlobal('ResizeObserver', class {
    private readonly cb: ResizeObserverCallback
    private readonly mutations = new Map<Element, MutationObserver>()
    constructor(cb: ResizeObserverCallback) { this.cb = cb }
    observe(target: Element) {
      this.unobserve(target)
      const fire = () => this.cb([{ target } as ResizeObserverEntry], this as unknown as ResizeObserver)
      fire()
      const mo = new MutationObserver(fire)
      mo.observe(target, { childList: true })
      this.mutations.set(target, mo)
    }
    unobserve(target: Element) {
      this.mutations.get(target)?.disconnect()
      this.mutations.delete(target)
    }
    disconnect() {
      this.mutations.forEach((mo) => mo.disconnect())
      this.mutations.clear()
    }
  })
  const sizes = [
    vi.spyOn(HTMLElement.prototype, 'offsetParent', 'get').mockImplementation(function (this: HTMLElement) {
      return this.isConnected ? document.body : null
    }),
    vi.spyOn(HTMLElement.prototype, 'clientHeight', 'get').mockReturnValue(250),
    vi.spyOn(HTMLElement.prototype, 'offsetHeight', 'get').mockImplementation(function (this: HTMLElement) {
      return this.hasAttribute('data-index') ? 100 : 250
    }),
    vi.spyOn(HTMLElement.prototype, 'scrollHeight', 'get').mockReturnValue(1000),
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (this: HTMLElement) {
      const height = this.hasAttribute('data-index') ? 100 : 250
      return { top: 0, bottom: height, height } as DOMRect
    }),
  ]
  const scrollTo = vi.fn(function (this: HTMLElement, options: ScrollToOptions) { this.scrollTop = options.top ?? this.scrollTop })
  Object.defineProperty(HTMLElement.prototype, 'scrollTo', { configurable: true, value: scrollTo })
  try {
    await render([row('newest', 1), row('target', 5), row('oldest', 10)], { flush: true })
    const target = container.querySelector('[data-event-id="target"]')
    expect(target).not.toBeNull()
    expect(target?.textContent).toContain('report target')
    expect(target?.querySelector('.ring-2')).not.toBeNull()
    // Rows: the date header, the two other warnings folded into one aggregate,
    // then the report at index 2, centered: 2 * 100 + 50 - 250 / 2.
    expect(scrollTo).toHaveBeenCalledWith(expect.objectContaining({ top: 125 }))
    expect(container.textContent).not.toContain('not available')
  } finally {
    sizes.forEach((spy) => spy.mockRestore())
    Reflect.deleteProperty(HTMLElement.prototype, 'scrollTo')
  }
})

it('loads older pages until the report appears, without duplicate requests in Strict Mode', async () => {
  const loadOlder = vi.fn()
  await render([row('newest', 1)], { truncated: true, loadOlder })
  expect(loadOlder).toHaveBeenCalledTimes(1)
  expect(container.textContent).toContain('Finding the reported error')
  await render([row('newest', 1), row('middle', 2)], { truncated: true, loadOlder })
  expect(loadOlder).toHaveBeenCalledTimes(2)
  await render([row('newest', 1), row('target', 5)], { truncated: true, loadOlder })
  expect(loadOlder).toHaveBeenCalledTimes(2)
  expect(container.querySelector('[data-event-id="target"] .ring-2')).not.toBeNull()
})

it('explains an absent report and stops when history is exhausted', async () => {
  const loadOlder = vi.fn()
  await render([row('newest', 1)], { loadOlder })
  expect(loadOlder).not.toHaveBeenCalled()
  expect(container.textContent).toContain('not available in the retained timeline history')
})

it('does not retry failed paging automatically', async () => {
  const loadOlder = vi.fn()
  await render([row('newest', 1)], { truncated: true, loadOlder, error: new Error('unavailable') })
  expect(loadOlder).not.toHaveBeenCalled()
  expect(container.textContent).toContain("some history couldn't be loaded")
})

it('lets the user select another event without a refresh forcing the original selection back', async () => {
  const events = [row('newest', 1), row('target', 5)]
  await render(events)
  await act(async () => container.querySelector<HTMLElement>('[data-event-id="newest"] .cursor-pointer')!.click())
  await render([...events, row('older', 10)])
  expect(container.querySelector('[data-event-id="newest"] .ring-2')).not.toBeNull()
  expect(container.querySelector('[data-event-id="target"] .ring-2')).toBeNull()
})

it('honors a new click on the same report', async () => {
  const events = [row('newest', 1), row('target', 5)]
  await render(events)
  await act(async () => container.querySelector<HTMLElement>('[data-event-id="newest"] .cursor-pointer')!.click())
  await render(events, { target: { id: 'target' } })
  expect(container.querySelector('[data-event-id="target"] .ring-2')).not.toBeNull()
})
