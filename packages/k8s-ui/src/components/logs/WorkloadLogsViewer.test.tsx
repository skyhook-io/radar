// @vitest-environment jsdom
import { act, StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { afterEach, expect, it, vi } from 'vitest'
import { WorkloadLogsViewer, type WorkloadLogsFetchParams, type WorkloadLogsResult } from './WorkloadLogsViewer'
vi.mock('../ui/Toast', () => ({ useToast: () => ({ showError: vi.fn(), showSuccess: vi.fn() }) }))
Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

class FakeEventSource extends EventTarget {
  static last: FakeEventSource | undefined
  closed = false
  constructor(readonly url: string) {
    super()
    FakeEventSource.last = this
  }
  close() { this.closed = true }
  emit(type: string, data: unknown) {
    this.dispatchEvent(new MessageEvent(type, { data: JSON.stringify(data) }))
  }
}

afterEach(() => { vi.unstubAllGlobals() })

function rangeSelect(host: HTMLElement): HTMLSelectElement {
  const selects = host.querySelectorAll<HTMLSelectElement>('select')
  const select = selects[selects.length - 1]
  if (!select) throw new Error('range select not rendered')
  return select
}

function pickRange(host: HTMLElement, value: string) {
  const select = rangeSelect(host)
  select.value = value
  select.dispatchEvent(new Event('change', { bubbles: true }))
}

function findButton(host: HTMLElement, label: string): HTMLButtonElement {
  const btn = [...host.querySelectorAll<HTMLButtonElement>('button')].find(b => b.textContent?.trim() === label)
  if (!btn) throw new Error(`${label} button not rendered`)
  return btn
}

const nextFrame = () => act(async () => { await new Promise(resolve => requestAnimationFrame(() => resolve(null))) })
it('uses a host empty state and disables source controls until a source is read', async () => {
  const host = document.createElement('div'); const root = createRoot(host)
  let result: WorkloadLogsResult = { pods: [], logs: [], emptyMessage: 'No instance Pods yet' }
  const stream = vi.fn()
  const fetchAll = vi.fn(async () => result)
  await act(async () => root.render(<WorkloadLogsViewer name="analytics" fetchAll={fetchAll} createStream={stream} disableSourceControlsWithoutSource emptySourceState={<><p>The first instance cannot start.</p><a href="?tab=overview">Overview’s problem</a></>} />))
  expect(host.textContent).toContain('The first instance cannot start')
  expect(host.querySelector('a')?.getAttribute('href')).toBe('?tab=overview')
  expect(host.querySelector('fieldset')?.disabled).toBe(true)
  expect([...host.querySelectorAll('select')].every((el) => el.matches(':disabled'))).toBe(true)
  const streamButton = [...host.querySelectorAll<HTMLButtonElement>('button')].find((el) => el.textContent === 'Stream')!
  expect(streamButton.disabled).toBe(true)
  act(() => streamButton.click())
  expect(stream).not.toHaveBeenCalled()
  result = { pods: [{ name: 'analytics-1', containers: ['postgres'], ready: true }], logs: [] }
  await act(async () => [...host.querySelectorAll<HTMLButtonElement>('button')].find((el) => el.querySelector('.lucide-rotate-ccw'))!.click())
  expect(host.querySelector('fieldset')?.disabled).toBe(false)
  expect(streamButton.disabled).toBe(false)
  expect(host.textContent).not.toContain('The first instance cannot start')
  await act(async () => root.unmount())
})

it('keeps streaming available for hosts that wait for Pods to appear', async () => {
  const host = document.createElement('div'); const root = createRoot(host)
  await act(async () => root.render(<WorkloadLogsViewer name="pending-job" fetchAll={async () => ({ pods: [], logs: [] })} createStream={vi.fn()} />))
  expect([...host.querySelectorAll<HTMLButtonElement>('button')].find((el) => el.textContent === 'Stream')?.disabled).toBe(false)
  expect(host.querySelector('fieldset')?.disabled).toBe(false)
  await act(async () => root.unmount())
})


it('keeps the all-container choice available by default', async () => {
  const host = document.createElement('div'); const root = createRoot(host)
  const fetchAll = vi.fn(async () => ({ pods: [{ name: 'analytics-1', containers: ['postgres', 'plugin-barman-cloud'], ready: true }], logs: [] }))
  await act(async () => root.render(<WorkloadLogsViewer name="analytics" fetchAll={fetchAll} />))
  const select = host.querySelector<HTMLSelectElement>('select')!
  expect([...select.options].map((option) => option.value)).toEqual(['', 'postgres', 'plugin-barman-cloud'])
  expect(select.options[0].text).toBe('All containers')
  expect(fetchAll).toHaveBeenCalledWith(expect.objectContaining({ container: undefined }))
  await act(async () => root.unmount())
})

it('offers only named containers when the backend cannot read all containers', async () => {
  const host = document.createElement('div'); const root = createRoot(host)
  const fetchAll = vi.fn(async (_params: unknown) => ({ pods: [{ name: 'analytics-1', containers: ['postgres', 'plugin-barman-cloud'], ready: true }], logs: [] }))
  await act(async () => root.render(<WorkloadLogsViewer name="analytics" fetchAll={fetchAll} initialContainer="postgres" allowAllContainers={false} />))
  const select = host.querySelector<HTMLSelectElement>('select')!
  expect([...select.options].map((option) => option.value)).toEqual(['postgres', 'plugin-barman-cloud'])
  expect(host.textContent).not.toContain('All containers')
  expect(select.value).toBe('postgres')
  expect(fetchAll).toHaveBeenCalledWith(expect.objectContaining({ container: 'postgres' }))
  await act(async () => {
    select.value = 'plugin-barman-cloud'
    select.dispatchEvent(new Event('change', { bubbles: true }))
  })
  expect(fetchAll).toHaveBeenLastCalledWith(expect.objectContaining({ container: 'plugin-barman-cloud' }))
  await act(async () => root.unmount())
})

it('uses the picker range when streaming and reopens once on range changes while opening or live, keeping Pods and container', async () => {
  vi.stubGlobal('EventSource', FakeEventSource)
  const host = document.createElement('div'); const root = createRoot(host)
  const fetchAll = vi.fn(async (_params: WorkloadLogsFetchParams) => ({ pods: [], logs: [] }))
  const createStream = vi.fn((_params: WorkloadLogsFetchParams) => new EventSource('/stream'))
  await act(async () => root.render(<WorkloadLogsViewer name="web" fetchAll={fetchAll} createStream={createStream} autoStream />))

  expect(createStream).toHaveBeenCalledTimes(1)
  expect(createStream).toHaveBeenLastCalledWith({ container: undefined, tailLines: 100, sinceSeconds: undefined })
  expect(rangeSelect(host).disabled).toBe(false)

  // Change range while stream is still opening.
  const opening = FakeEventSource.last
  await act(async () => pickRange(host, '500'))
  expect(opening?.closed).toBe(true)
  expect(createStream).toHaveBeenCalledTimes(2)
  expect(createStream).toHaveBeenLastCalledWith({ container: undefined, tailLines: 500, sinceSeconds: undefined })
  expect(fetchAll).not.toHaveBeenCalled()

  const pods = [
    { name: 'web-0', containers: ['app', 'sidecar'], ready: true },
    { name: 'web-1', containers: ['app', 'sidecar'], ready: true },
  ]
  await act(async () => FakeEventSource.last?.emit('connected', { pods }))

  // Narrow to one pod and one container.
  await act(async () => findButton(host, '2/2 pods').click())
  const podCheckboxes = host.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')
  await act(async () => podCheckboxes[1].click())
  expect(host.textContent).toContain('1/2 pods')

  const containerSelect = host.querySelectorAll<HTMLSelectElement>('select')[0]
  await act(async () => {
    containerSelect.value = 'sidecar'
    containerSelect.dispatchEvent(new Event('change', { bubbles: true }))
  })
  expect(createStream).toHaveBeenCalledTimes(3)
  expect(createStream).toHaveBeenLastCalledWith({ container: 'sidecar', tailLines: 500, sinceSeconds: undefined })
  await act(async () => FakeEventSource.last?.emit('connected', { pods }))
  await act(async () => FakeEventSource.last?.emit('log', { pod: 'web-0', container: 'sidecar', timestamp: '2026-10-20T10:00:00Z', content: 'pause target' }))
  await nextFrame()
  const scrollerHost = host.querySelector<HTMLElement>('[tabindex="0"]')
  if (!scrollerHost) throw new Error('log viewport not rendered')
  await act(async () => scrollerHost.dispatchEvent(new WheelEvent('wheel', { deltaY: -100, bubbles: true })))
  expect(host.querySelector('button[aria-label="Scroll to bottom"]')).not.toBeNull()

  // Change to a time range while live: reopens once with max per-pod lines, preserves Pod and container selection, and resumes following.
  const live = FakeEventSource.last
  await act(async () => pickRange(host, 'since:300'))
  expect(live?.closed).toBe(true)
  expect(createStream).toHaveBeenCalledTimes(4)
  expect(createStream).toHaveBeenLastCalledWith({ container: 'sidecar', tailLines: 1000, sinceSeconds: 300 })
  expect(fetchAll).not.toHaveBeenCalled()
  await act(async () => FakeEventSource.last?.emit('connected', { pods }))
  await act(async () => FakeEventSource.last?.emit('log', { pod: 'web-0', container: 'sidecar', timestamp: '2026-10-20T10:00:01Z', content: 'resumed line' }))
  await nextFrame()
  expect(host.textContent).toContain('1/2 pods')
  expect(host.querySelectorAll<HTMLSelectElement>('select')[0].value).toBe('sidecar')
  expect(host.querySelector('button[aria-label="Scroll to bottom"]')).toBeNull()
  expect(host.textContent).toContain('OTHER 1')

  await act(async () => root.unmount())
})

it('reopens a manually started stream on range changes, and loads a snapshot after Stop or after an auto-stream ends', async () => {
  vi.stubGlobal('EventSource', FakeEventSource)
  const host = document.createElement('div'); const root = createRoot(host)
  const pods = [
    { name: 'web-0', containers: ['app'], ready: true },
    { name: 'web-1', containers: ['app'], ready: true },
  ]
  const fetchAll = vi.fn(async (_params: WorkloadLogsFetchParams) => ({ pods, logs: [] }))
  const createStream = vi.fn((_params: WorkloadLogsFetchParams) => new EventSource('/stream'))

  // Manual stream: range changes reopen once while opening and while live, with no extra snapshot.
  await act(async () => root.render(<WorkloadLogsViewer name="web" fetchAll={fetchAll} createStream={createStream} />))
  expect(fetchAll).toHaveBeenCalledTimes(1)
  await act(async () => findButton(host, 'Stream').click())
  expect(createStream).toHaveBeenCalledTimes(1)
  expect(createStream).toHaveBeenLastCalledWith({ container: undefined, tailLines: 100, sinceSeconds: undefined })

  await act(async () => pickRange(host, '500'))
  expect(createStream).toHaveBeenCalledTimes(2)
  expect(createStream).toHaveBeenLastCalledWith({ container: undefined, tailLines: 500, sinceSeconds: undefined })
  expect(fetchAll).toHaveBeenCalledTimes(1)

  await act(async () => FakeEventSource.last?.emit('connected', { pods }))
  await act(async () => pickRange(host, 'since:60'))
  expect(createStream).toHaveBeenCalledTimes(3)
  expect(createStream).toHaveBeenLastCalledWith({ container: undefined, tailLines: 1000, sinceSeconds: 60 })
  expect(fetchAll).toHaveBeenCalledTimes(1)

  // After Stop, choosing another range loads a snapshot and does not reopen the stream.
  await act(async () => findButton(host, 'Stop').click())
  await act(async () => pickRange(host, '50'))
  expect(createStream).toHaveBeenCalledTimes(3)
  expect(fetchAll).toHaveBeenCalledTimes(2)
  expect(fetchAll).toHaveBeenLastCalledWith(expect.objectContaining({ tailLines: 50, sinceSeconds: undefined }))
  await act(async () => root.unmount())

  // Auto-stream that ended by itself: choosing a line count or time range loads a snapshot and keeps chosen Pods.
  const host2 = document.createElement('div'); const root2 = createRoot(host2)
  const fetchAll2 = vi.fn(async (_params: WorkloadLogsFetchParams) => ({ pods, logs: [] }))
  const createStream2 = vi.fn((_params: WorkloadLogsFetchParams) => new EventSource('/stream'))
  await act(async () => root2.render(<WorkloadLogsViewer name="web" fetchAll={fetchAll2} createStream={createStream2} autoStream />))
  await act(async () => FakeEventSource.last?.emit('connected', { pods }))
  await act(async () => findButton(host2, '2/2 pods').click())
  await act(async () => host2.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')[1].click())
  expect(host2.textContent).toContain('1/2 pods')

  await act(async () => FakeEventSource.last?.emit('end', { reason: 'connection_closed' }))
  const ended = FakeEventSource.last

  await act(async () => pickRange(host2, '500'))
  expect(FakeEventSource.last).toBe(ended)
  expect(createStream2).toHaveBeenCalledTimes(1)
  expect(fetchAll2).toHaveBeenCalledTimes(1)
  expect(fetchAll2).toHaveBeenLastCalledWith(expect.objectContaining({ tailLines: 500, sinceSeconds: undefined }))
  expect(host2.textContent).toContain('1/2 pods')

  await act(async () => pickRange(host2, 'since:300'))
  expect(FakeEventSource.last).toBe(ended)
  expect(createStream2).toHaveBeenCalledTimes(1)
  expect(fetchAll2).toHaveBeenCalledTimes(2)
  expect(fetchAll2).toHaveBeenLastCalledWith(expect.objectContaining({ tailLines: 1000, sinceSeconds: 300 }))
  expect(host2.textContent).toContain('1/2 pods')
  await act(async () => root2.unmount())
})

it('counts time-range caps per Pod and container in snapshots and live replay, clears on new load, and skips disabled range views', async () => {
  vi.stubGlobal('EventSource', FakeEventSource)
  const makeLogs = (pod: string, container: string, n: number) =>
    Array.from({ length: n }, (_, i) => ({ pod, container, timestamp: '2026-10-20T10:00:00Z', content: `line ${i}` }))
  const pods = [
    { name: 'web-0', containers: ['app', 'sidecar'], ready: true },
    { name: 'web-1', containers: ['app'], ready: true },
  ]

  // Snapshot: 600 per container across Pods/containers totals 1,800 > 1,000, but no single container hit 1,000.
  let logs = [...makeLogs('web-0', 'app', 600), ...makeLogs('web-0', 'sidecar', 600), ...makeLogs('web-1', 'app', 600)]
  const fetchAll = vi.fn(async () => ({ pods, logs }))
  const host = document.createElement('div'); const root = createRoot(host)
  await act(async () => root.render(<WorkloadLogsViewer name="web" fetchAll={fetchAll} />))
  await act(async () => pickRange(host, 'since:3600'))
  expect(fetchAll).toHaveBeenLastCalledWith(expect.objectContaining({ tailLines: 1000, sinceSeconds: 3600 }))
  expect(host.textContent).not.toContain('Older lines may be missing')

  // One Pod/container hits 1,000 -> notice appears only while that Pod is selected.
  logs = [...makeLogs('web-0', 'app', 1000), ...makeLogs('web-1', 'app', 10)]
  await act(async () => pickRange(host, 'since:1800'))
  expect(host.textContent).toContain('Loaded up to 1,000 lines per container. Older lines may be missing.')
  await act(async () => findButton(host, '2/2 pods').click())
  await act(async () => host.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')[0].click())
  expect(host.textContent).toContain('1/2 pods')
  expect(host.textContent).not.toContain('Older lines may be missing')
  await act(async () => host.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')[0].click())
  expect(host.textContent).toContain('Loaded up to 1,000 lines per container. Older lines may be missing.')

  // Switching to line count 1,000 clears the notice and never shows it for line counts.
  await act(async () => pickRange(host, '1000'))
  expect(host.textContent).not.toContain('Older lines may be missing')
  await act(async () => root.unmount())

  // Live: counts initial replay by timestamp even on a slow connection, filters by selected Pods, and ignores invalid or post-open timestamps.
  vi.useFakeTimers()
  try {
    vi.setSystemTime(new Date('2026-10-20T10:00:00Z'))
    const hostLive = document.createElement('div'); const rootLive = createRoot(hostLive)
    await act(async () => rootLive.render(<WorkloadLogsViewer name="web" fetchAll={async () => ({ pods, logs: [] })} createStream={() => new EventSource('/stream')} autoStream />))
    await act(async () => FakeEventSource.last?.emit('connected', { pods }))
    await act(async () => pickRange(hostLive, 'since:3600'))
    await act(async () => FakeEventSource.last?.emit('connected', { pods }))
    // Slow connection: replay arrives 60s after opening, stamped <= openedAt + 5s.
    await act(async () => { await vi.advanceTimersByTimeAsync(60_000) })
    await act(async () => {
      for (let i = 0; i < 600; i++) {
        FakeEventSource.last?.emit('log', { pod: 'web-0', container: 'app', timestamp: '2026-10-20T10:00:04Z', content: `a ${i}` })
        FakeEventSource.last?.emit('log', { pod: 'web-0', container: 'sidecar', timestamp: '2026-10-20T10:00:04Z', content: `s ${i}` })
      }
    })
    expect(hostLive.textContent).not.toContain('Older lines may be missing')
    await act(async () => {
      for (let i = 0; i < 400; i++) {
        FakeEventSource.last?.emit('log', { pod: 'web-0', container: 'app', timestamp: '2026-10-20T10:00:05Z', content: `more ${i}` })
      }
    })
    expect(hostLive.textContent).toContain('Loaded up to 1,000 lines per container. Older lines may be missing.')
    // Deselecting the capped Pod hides the notice; re-selecting restores it.
    await act(async () => findButton(hostLive, '2/2 pods').click())
    await act(async () => hostLive.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')[0].click())
    expect(hostLive.textContent).not.toContain('Older lines may be missing')
    await act(async () => hostLive.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')[0].click())
    expect(hostLive.textContent).toContain('Loaded up to 1,000 lines per container. Older lines may be missing.')

    // New load clears the notice; unreadable timestamps and post-open lines do not trigger it.
    vi.setSystemTime(new Date('2026-10-20T10:05:00Z'))
    await act(async () => pickRange(hostLive, 'since:1800'))
    expect(hostLive.textContent).not.toContain('Older lines may be missing')
    await act(async () => FakeEventSource.last?.emit('connected', { pods }))
    await act(async () => {
      for (let i = 0; i < 1000; i++) {
        FakeEventSource.last?.emit('log', { pod: 'web-0', container: 'app', timestamp: i % 2 === 0 ? '' : 'bad-ts', content: `bad ${i}` })
        FakeEventSource.last?.emit('log', { pod: 'web-0', container: 'app', timestamp: '2026-10-20T10:05:06Z', content: `live ${i}` })
      }
    })
    expect(hostLive.textContent).not.toContain('Older lines may be missing')
    await act(async () => rootLive.unmount())
  } finally {
    vi.useRealTimers()
  }

  // Disabled range picker (CNPG interval view): picker is disabled; overflow note may show, per-container cap may not.
  const hostInterval = document.createElement('div'); const rootInterval = createRoot(hostInterval)
  await act(async () => rootInterval.render(<WorkloadLogsViewer name="pg" fetchAll={async () => ({ pods, logs: makeLogs('web-0', 'app', 1000) })} disableRangeSelect />))
  expect(rangeSelect(hostInterval).disabled).toBe(true)
  expect(hostInterval.textContent).not.toContain('Older lines may be missing')
  await act(async () => rootInterval.unmount())
  const hostIntervalOverflow = document.createElement('div'); const rootIntervalOverflow = createRoot(hostIntervalOverflow)
  await act(async () => rootIntervalOverflow.render(<WorkloadLogsViewer name="pg" fetchAll={async () => ({ pods, logs: makeLogs('web-0', 'app', 10001) })} disableRangeSelect />))
  expect(hostIntervalOverflow.textContent).toContain('Radar keeps up to 10,000 lines. Some of the requested lines may be missing.')
  expect(hostIntervalOverflow.textContent).not.toContain('Older lines may be missing')
  await act(async () => rootIntervalOverflow.unmount())
})

it('reopens for another workload, and stops a manual stream so the new workload snapshot loads', async () => {
  vi.stubGlobal('EventSource', FakeEventSource)
  const host = document.createElement('div'); const root = createRoot(host)
  const a = vi.fn(() => new EventSource('/a')), b = vi.fn(() => new EventSource('/b'))
  const fetchAll = async () => ({ pods: [], logs: [] })
  await act(async () => root.render(<WorkloadLogsViewer name="a" fetchAll={fetchAll} createStream={a} autoStream />))
  const first = FakeEventSource.last
  await act(async () => root.render(<WorkloadLogsViewer name="b" fetchAll={fetchAll} createStream={b} autoStream />))
  expect(first?.closed).toBe(true)
  expect([a.mock.calls.length, b.mock.calls.length]).toEqual([1, 1])
  await act(async () => root.unmount())

  // With autoStream off, a user-started stream stops and B's snapshot loads.
  const host2 = document.createElement('div'); const root2 = createRoot(host2)
  const streamA = vi.fn(() => new EventSource('/a')), streamB = vi.fn(() => new EventSource('/b'))
  const fetchA = vi.fn(async () => ({ pods: [{ name: 'a-0', containers: ['app'], ready: true }], logs: [] }))
  const fetchB = vi.fn(async () => ({
    pods: [{ name: 'b-0', containers: ['app'], ready: true }],
    logs: [{ pod: 'b-0', container: 'app', timestamp: '2026-10-20T10:00:00Z', content: 'from b' }],
  }))
  await act(async () => root2.render(<WorkloadLogsViewer name="a" fetchAll={fetchA} createStream={streamA} />))
  await act(async () => findButton(host2, 'Stream').click())
  const manual = FakeEventSource.last
  await act(async () => root2.render(<WorkloadLogsViewer name="b" fetchAll={fetchB} createStream={streamB} />))
  expect(manual?.closed).toBe(true)
  expect(streamB).not.toHaveBeenCalled()
  expect(fetchB).toHaveBeenCalledTimes(1)
  expect(host2.textContent).toContain('OTHER 1')
  await act(async () => root2.unmount())
})

it('re-arms auto-stream when a workload leaves auto-stream and returns after an ended stream', async () => {
  vi.stubGlobal('EventSource', FakeEventSource)
  const host = document.createElement('div'); const root = createRoot(host)
  const fetchAll = vi.fn(async () => ({ pods: [], logs: [] }))
  const createStream = vi.fn(() => new EventSource('/job'))
  const render = (autoStream: boolean) => act(async () => root.render(
    <WorkloadLogsViewer name="batch" fetchAll={fetchAll} createStream={createStream} autoStream={autoStream} />,
  ))
  await render(true)
  await act(async () => FakeEventSource.last?.emit('connected', { pods: [] }))
  await act(async () => FakeEventSource.last?.emit('end', {}))
  expect(createStream).toHaveBeenCalledTimes(1)

  await render(false)
  await render(true)
  expect(createStream).toHaveBeenCalledTimes(2)
  await act(async () => root.unmount())
})

it('reconciles Pod selection on stream reconnect: all stays all on rollout, subset stays subset, empty stays empty', async () => {
  vi.stubGlobal('EventSource', FakeEventSource)
  const host = document.createElement('div'); const root = createRoot(host)
  const initialPods = [
    { name: 'web-0', containers: ['app'], ready: true },
    { name: 'web-1', containers: ['app'], ready: true },
  ]
  const rolloutPods = [{ name: 'web-2', containers: ['app'], ready: true }]
  await act(async () => root.render(<WorkloadLogsViewer name="web" fetchAll={async () => ({ pods: [], logs: [] })} createStream={() => new EventSource('/stream')} autoStream />))
  await act(async () => FakeEventSource.last?.emit('connected', { pods: initialPods }))
  expect(host.textContent).toContain('2/2 pods')

  // All selected -> rollout replaces Pods -> new Pod is selected and its lines show.
  await act(async () => pickRange(host, '500'))
  await act(async () => FakeEventSource.last?.emit('connected', { pods: rolloutPods }))
  await act(async () => FakeEventSource.last?.emit('log', { pod: 'web-2', container: 'app', timestamp: '2026-10-20T10:00:00Z', content: 'from rollout' }))
  await nextFrame()
  expect(host.textContent).toContain('1/1 pods')
  expect(host.textContent).toContain('OTHER 1')

  // Empty selection stays empty when the stream reopens with new Pods.
  await act(async () => findButton(host, '1/1 pods').click())
  await act(async () => host.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')[0].click())
  expect(host.textContent).toContain('0/1 pods')
  await act(async () => pickRange(host, '100'))
  await act(async () => FakeEventSource.last?.emit('connected', { pods: [...rolloutPods, ...initialPods] }))
  expect(host.textContent).toContain('0/3 pods')
  await act(async () => root.unmount())
})

it('clears an old stream error when a snapshot succeeds with lines or with an empty answer', async () => {
  vi.stubGlobal('EventSource', FakeEventSource)
  const pods = [{ name: 'web-0', containers: ['app'], ready: true }]
  let result: WorkloadLogsResult = {
    pods,
    logs: [{ pod: 'web-0', container: 'app', timestamp: '2026-10-20T10:00:00Z', content: 'from snapshot' }],
  }
  const host = document.createElement('div'); const root = createRoot(host)
  await act(async () => root.render(<WorkloadLogsViewer name="web" fetchAll={async () => result} createStream={() => new EventSource('/stream')} autoStream />))
  await act(async () => FakeEventSource.last?.emit('connected', { pods }))
  await act(async () => FakeEventSource.last?.emit('log', { pod: 'web-0', container: 'app', timestamp: '2026-10-20T10:00:00Z', content: 'before drop' }))
  await nextFrame()
  await act(async () => FakeEventSource.last?.emit('error', { error: 'stream dropped' }))
  expect(host.querySelector('[role="alert"]')?.textContent).toContain('stream dropped')

  // Snapshot with lines clears the error banner.
  await act(async () => host.querySelector<HTMLButtonElement>('button[aria-label="Refresh logs"]')!.click())
  expect(host.querySelector('[role="alert"]')).toBeNull()
  expect(host.textContent).not.toContain('stream dropped')
  expect(host.textContent).toContain('OTHER 1')

  // Snapshot with an empty answer clears a stream error instead of hiding the empty state behind it.
  await act(async () => findButton(host, 'Stream').click())
  await act(async () => FakeEventSource.last?.emit('error', { error: 'stream dropped again' }))
  expect(host.textContent).toContain('stream dropped again')
  result = { pods, logs: [] }
  await act(async () => host.querySelector<HTMLButtonElement>('button[aria-label="Refresh logs"]')!.click())
  expect(host.textContent).not.toContain('stream dropped again')
  expect(host.textContent).toContain('No logs available')
  await act(async () => root.unmount())
})

it('shows the buffer-size notice instead of the per-container notice when a time range exceeds 10,000 lines, regardless of selected Pods', async () => {
  vi.stubGlobal('EventSource', FakeEventSource)
  const pods = Array.from({ length: 11 }, (_, i) => ({ name: `web-${i}`, containers: ['app'], ready: true }))
  const makePodLogs = (pod: string, n: number, ts = '2026-10-20T10:00:00Z') =>
    Array.from({ length: n }, (_, i) => ({ pod, container: 'app', timestamp: ts, content: `line ${i}` }))
  const bufferNote = 'Radar keeps up to 10,000 lines. Some of the requested lines may be missing.'

  // Snapshot: 10,000 lines fits (no buffer notice); 10,010 exceeds it (buffer notice replaces per-container notice even after narrowing Pods).
  let logs = Array.from({ length: 10 }, (_, p) => makePodLogs(`web-${p}`, 1000)).flat()
  const host = document.createElement('div'); const root = createRoot(host)
  await act(async () => root.render(<WorkloadLogsViewer name="web" fetchAll={async () => ({ pods, logs })} />))
  await act(async () => pickRange(host, 'since:3600'))
  expect(host.textContent).not.toContain(bufferNote)
  expect(host.textContent).toContain('Loaded up to 1,000 lines per container')

  logs = pods.flatMap(p => makePodLogs(p.name, 1000))
  await act(async () => pickRange(host, 'since:1800'))
  expect(host.textContent).toContain(bufferNote)
  expect(host.textContent).not.toContain('Older lines may be missing')
  // Narrowing to 0 pods still keeps the buffer-size notice.
  await act(async () => findButton(host, '11/11 pods').click())
  await act(async () => findButton(host, 'Deselect all').click())
  expect(host.textContent).toContain(bufferNote)
  await act(async () => root.unmount())

  // Live: counts replayed lines only; >10,000 replayed lines shows the buffer notice, while >10,000 post-open live lines do not.
  vi.useFakeTimers()
  try {
    vi.setSystemTime(new Date('2026-10-20T10:00:00Z'))
    const hostLive = document.createElement('div'); const rootLive = createRoot(hostLive)
    await act(async () => rootLive.render(<WorkloadLogsViewer name="web" fetchAll={async () => ({ pods, logs: [] })} createStream={() => new EventSource('/stream')} autoStream />))
    await act(async () => FakeEventSource.last?.emit('connected', { pods }))
    await act(async () => pickRange(hostLive, 'since:3600'))
    await act(async () => FakeEventSource.last?.emit('connected', { pods }))
    await act(async () => {
      for (const p of pods) {
        for (let i = 0; i < 910; i++) {
          FakeEventSource.last?.emit('log', { pod: p.name, container: 'app', timestamp: '2026-10-20T10:00:00Z', content: `r ${i}` })
        }
      }
    })
    expect(hostLive.textContent).toContain(bufferNote)
    expect(hostLive.textContent).not.toContain('Older lines may be missing')

    vi.setSystemTime(new Date('2026-10-20T10:05:00Z'))
    await act(async () => pickRange(hostLive, 'since:1800'))
    await act(async () => FakeEventSource.last?.emit('connected', { pods }))
    await act(async () => {
      for (const p of pods) {
        for (let i = 0; i < 910; i++) {
          FakeEventSource.last?.emit('log', { pod: p.name, container: 'app', timestamp: '2026-10-20T10:05:06Z', content: `live ${i}` })
        }
      }
    })
    expect(hostLive.textContent).not.toContain(bufferNote)
    await act(async () => rootLive.unmount())
  } finally {
    vi.useRealTimers()
  }
})

it('shows the overflow note for live line counts above 10,000 even when only one Pod is selected, and none below', async () => {
  vi.stubGlobal('EventSource', FakeEventSource)
  vi.useFakeTimers()
  try {
    vi.setSystemTime(new Date('2026-10-20T10:00:00Z'))
    const pods = Array.from({ length: 11 }, (_, i) => ({ name: `web-${i}`, containers: ['app'], ready: true }))
    const bufferNote = 'Radar keeps up to 10,000 lines. Some of the requested lines may be missing.'
    const host = document.createElement('div'); const root = createRoot(host)
    await act(async () => root.render(<WorkloadLogsViewer name="web" fetchAll={async () => ({ pods, logs: [] })} createStream={() => new EventSource('/stream')} autoStream />))
    await act(async () => FakeEventSource.last?.emit('connected', { pods }))

    // Line count below the 10,000-line limit (500 x 11 = 5,500) shows no note.
    await act(async () => pickRange(host, '500'))
    await act(async () => FakeEventSource.last?.emit('connected', { pods }))
    await act(async () => {
      for (const p of pods) {
        for (let i = 0; i < 500; i++) {
          FakeEventSource.last?.emit('log', { pod: p.name, container: 'app', timestamp: '2026-10-20T10:00:00Z', content: `m ${i}` })
        }
      }
    })
    expect(host.textContent).not.toContain(bufferNote)
    expect(host.textContent).not.toContain('Older lines may be missing')

    // Line count above the limit (1,000 x 11 = 11,000): every Pod loses its oldest lines.
    await act(async () => pickRange(host, '1000'))
    await act(async () => FakeEventSource.last?.emit('connected', { pods }))
    await act(async () => {
      for (const p of pods) {
        for (let i = 0; i < 1000; i++) {
          FakeEventSource.last?.emit('log', { pod: p.name, container: 'app', timestamp: '2026-10-20T10:00:00Z', content: `r ${i}` })
        }
      }
    })
    expect(host.textContent).toContain(bufferNote)
    expect(host.textContent).not.toContain('Older lines may be missing')

    // Selecting only one Pod still keeps the overflow note visible.
    await act(async () => findButton(host, '11/11 pods').click())
    await act(async () => findButton(host, 'Deselect all').click())
    await act(async () => host.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')[0].click())
    expect(host.textContent).toContain('1/11 pods')
    expect(host.textContent).toContain(bufferNote)
    await act(async () => root.unmount())
  } finally {
    vi.useRealTimers()
  }
})

it('takes live replay cutoff per container: a late-arriving full replay gets the note, a quiet container logging much later does not', async () => {
  vi.stubGlobal('EventSource', FakeEventSource)
  vi.useFakeTimers()
  try {
    vi.setSystemTime(new Date('2026-10-20T10:00:00Z'))
    const pods = [
      { name: 'web-0', containers: ['app'], ready: true },
      { name: 'web-1', containers: ['app'], ready: true },
    ]
    const host = document.createElement('div'); const root = createRoot(host)
    await act(async () => root.render(<WorkloadLogsViewer name="web" fetchAll={async () => ({ pods, logs: [] })} createStream={() => new EventSource('/stream')} autoStream />))
    await act(async () => FakeEventSource.last?.emit('connected', { pods }))
    await act(async () => pickRange(host, 'since:3600'))
    await act(async () => FakeEventSource.last?.emit('connected', { pods }))

    // Container web-0/app delivers its first line 10s after open with a full 1,000-line replay up to that moment.
    await act(async () => { await vi.advanceTimersByTimeAsync(10_000) })
    await act(async () => {
      for (let i = 0; i < 1000; i++) {
        FakeEventSource.last?.emit('log', { pod: 'web-0', container: 'app', timestamp: '2026-10-20T10:00:10Z', content: `late replay ${i}` })
      }
    })
    expect(host.textContent).toContain('Loaded up to 1,000 lines per container. Older lines may be missing.')

    // Fresh range: quiet container web-1/app starts logging much later, then emits 1,000 live lines past its own cutoff.
    await act(async () => pickRange(host, 'since:1800'))
    await act(async () => FakeEventSource.last?.emit('connected', { pods }))
    await act(async () => { await vi.advanceTimersByTimeAsync(300_000) })
    await act(async () => {
      FakeEventSource.last?.emit('log', { pod: 'web-1', container: 'app', timestamp: '2026-10-20T10:05:10Z', content: 'first quiet line' })
    })
    await act(async () => { await vi.advanceTimersByTimeAsync(10_000) })
    await act(async () => {
      for (let i = 0; i < 1000; i++) {
        FakeEventSource.last?.emit('log', { pod: 'web-1', container: 'app', timestamp: '2026-10-20T10:05:20Z', content: `later live ${i}` })
      }
    })
    expect(host.textContent).not.toContain('Older lines may be missing')

    // A replacement with the same name replays its own log from the start.
    await act(async () => {
      FakeEventSource.last?.emit('pod_removed', { pod: 'web-1', reason: 'replaced' })
      FakeEventSource.last?.emit('pod_added', { pods: [pods[1]] })
      for (let i = 0; i < 1000; i++) {
        FakeEventSource.last?.emit('log', { pod: 'web-1', container: 'app', timestamp: '2026-10-20T10:05:19Z', content: `replacement ${i}` })
      }
    })
    expect(host.textContent).toContain('Older lines may be missing')
    await act(async () => root.unmount())
  } finally {
    vi.useRealTimers()
  }
})

it('drops the note of the earlier range when the newly picked range fails to load', async () => {
  const logs = Array.from({ length: 1000 }, (_, i) => ({ pod: 'web-0', container: 'app', timestamp: '2026-10-20T10:00:00Z', content: `line ${i}` }))
  const fetchAll = vi.fn(async (params: WorkloadLogsFetchParams): Promise<WorkloadLogsResult> => {
    if (params.sinceSeconds === 60) throw new Error('logs unavailable')
    return { pods: [{ name: 'web-0', containers: ['app'], ready: true }], logs }
  })
  vi.spyOn(console, 'error').mockImplementation(() => {})
  const host = document.createElement('div'); const root = createRoot(host)
  await act(async () => root.render(<WorkloadLogsViewer name="web" fetchAll={fetchAll} />))
  await act(async () => pickRange(host, 'since:3600'))
  expect(host.textContent).toContain('Older lines may be missing')
  await act(async () => pickRange(host, 'since:60'))
  expect(host.textContent).toContain('logs unavailable · Previously loaded logs remain below.')
  expect(host.textContent).not.toContain('Older lines may be missing')
  await act(async () => root.unmount())
  vi.restoreAllMocks()
})

it('drops the note of the earlier container when the newly picked container fails to load', async () => {
  const logs = Array.from({ length: 1000 }, (_, i) => ({ pod: 'web-0', container: 'app', timestamp: '2026-10-20T10:00:00Z', content: `line ${i}` }))
  const fetchAll = async (params: WorkloadLogsFetchParams): Promise<WorkloadLogsResult> => {
    if (params.container === 'proxy') throw new Error('logs unavailable')
    return { pods: [{ name: 'web-0', containers: ['app', 'proxy'], ready: true }], logs }
  }
  vi.spyOn(console, 'error').mockImplementation(() => {})
  const host = document.createElement('div'); const root = createRoot(host)
  await act(async () => root.render(<WorkloadLogsViewer name="web" fetchAll={fetchAll} />))
  await act(async () => pickRange(host, 'since:3600'))
  expect(host.textContent).toContain('Older lines may be missing')
  await act(async () => {
    const select = host.querySelectorAll<HTMLSelectElement>('select')[0]
    select.value = 'proxy'
    select.dispatchEvent(new Event('change', { bubbles: true }))
  })
  expect(host.textContent).toContain('logs unavailable')
  expect(host.textContent).not.toContain('Older lines may be missing')
  await act(async () => root.unmount())
  vi.restoreAllMocks()
})

it('gives the room of a removed Pod to the Pods that still run, even when its replacement has the same name', async () => {
  vi.stubGlobal('EventSource', FakeEventSource)
  const pods = ['db-0', 'db-1'].map(name => ({ name, containers: ['app'], ready: true }))
  const host = document.createElement('div'); const root = createRoot(host)
  await act(async () => root.render(<WorkloadLogsViewer name="db" fetchAll={async () => ({ pods: [], logs: [] })} createStream={() => new EventSource('/stream')} autoStream />))
  const emit = (pod: string, count: number, level: string) => {
    for (let i = 0; i < count; i++) FakeEventSource.last?.emit('log', { pod, container: 'app', timestamp: '2026-10-20T10:00:00Z', content: `level=${level} n=${i}` })
  }
  const log = async (...args: Parameters<typeof emit>) => { await act(async () => emit(...args)); await nextFrame() }
  await act(async () => FakeEventSource.last?.emit('connected', { pods }))
  await log('db-0', 4990, 'warn')
  await log('db-1', 5000, 'info')
  await act(async () => {
    emit('db-0', 10, 'warn')
    FakeEventSource.last?.emit('pod_removed', { pod: 'db-0', reason: 'replaced' })
    FakeEventSource.last?.emit('pod_added', { pods: [pods[0]] })
    emit('db-0', 10, 'error')
  })
  await nextFrame()
  expect(host.textContent).toContain('ERR 10')
  expect(host.textContent).toContain('WARN 4990')
  expect(host.textContent).toContain('INFO 5000')
  await log('db-1', 15_000, 'info')
  expect(host.textContent).toContain('ERR 10')
  expect(host.textContent).not.toMatch(/WARN \d/)
  expect(host.textContent).toContain('INFO 9990')

  // The server can still deliver queued lines of a Pod after its removal.
  await act(async () => FakeEventSource.last?.emit('pod_removed', { pod: 'db-0' }))
  expect(host.textContent).toContain('ERR 10')
  await log('db-0', 500, 'error')
  await act(async () => FakeEventSource.last?.emit('pod_added', { pods: [pods[0]] }))
  await log('db-0', 10, 'debug')
  await log('db-1', 15_000, 'info')
  expect(host.textContent).not.toMatch(/ERR \d/)
  expect(host.textContent).toContain('DBG 10')
  expect(host.textContent).toContain('INFO 9990')

  await act(async () => FakeEventSource.last?.emit('pod_removed', { pod: 'db-0' }))
  await log('db-0', 500, 'debug')
  await log('db-1', 15_000, 'info')
  expect(host.textContent).not.toMatch(/DBG \d/)
  expect(host.textContent).toContain('INFO 10000')
  await act(async () => root.unmount())
})

it('keeps a share of every Pod when the lines of many Pods exceed the buffer, live and stopped', async () => {
  vi.stubGlobal('EventSource', FakeEventSource)
  const pods = Array.from({ length: 16 }, (_, i) => ({ name: `web-${i}`, containers: ['app'], ready: true }))
  const at = (seconds: number) => new Date(Date.UTC(2026, 9, 20, 10, 0, seconds)).toISOString()
  const quiet = Array.from({ length: 10 }, (_, i) => ({ pod: 'web-0', container: 'app', timestamp: at(i), content: `quiet ${i}` }))
  const busy = pods.slice(1).flatMap(p => Array.from({ length: 1000 }, (_, i) => ({ pod: p.name, container: 'app', timestamp: at(60 + i), content: `busy ${i}` })))
  const host = document.createElement('div'); const root = createRoot(host)
  await act(async () => root.render(<WorkloadLogsViewer name="web" fetchAll={async () => ({ pods, logs: [...quiet, ...busy] })} createStream={() => new EventSource('/stream')} autoStream />))

  // The first Pod answers the new range in full before any other Pod does.
  await act(async () => pickRange(host, 'since:3600'))
  await act(async () => FakeEventSource.last?.emit('connected', { pods }))
  await act(async () => {
    for (const p of pods) for (let i = 0; i < 1000; i++) FakeEventSource.last?.emit('log', { pod: p.name, container: 'app', timestamp: at(i), content: `line ${i}` })
  })
  await nextFrame()
  expect(host.textContent).toContain('Radar keeps up to 10,000 lines. Some of the requested lines may be missing.')
  expect(host.textContent).toContain('OTHER 10000')
  await act(async () => findButton(host, '16/16 pods').click())
  await act(async () => findButton(host, 'Deselect all').click())
  await act(async () => host.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')[0].click())
  expect(host.textContent).toContain('1/16 pods')
  expect(host.textContent).toContain('OTHER 625')

  await act(async () => findButton(host, 'Stop').click())
  await act(async () => pickRange(host, 'since:1800'))
  expect(host.textContent).toContain('OTHER 10')
  expect(host.textContent).not.toContain('OTHER 100')
  await act(async () => root.unmount())
})

it('opens on Stream, not Stop, when the host does not stream by default', () => {
  const html = renderToStaticMarkup(<WorkloadLogsViewer name="web" fetchAll={async () => ({ pods: [], logs: [] })} createStream={() => new EventSource('/stream')} />)
  expect(html).toContain('>Stream<')
  expect(html).not.toContain('>Stop<')
})

it('keeps preselected initialPods when later Pod lists grow, while selecting all without initialPods', async () => {
  vi.stubGlobal('EventSource', FakeEventSource)
  const pg1 = { name: 'pg-1', containers: ['postgres'], ready: true }
  const pg2 = { name: 'pg-2', containers: ['postgres'], ready: true }

  // With initialPods=['pg-1']: first answer [pg-1], then connected with [pg-1, pg-2] keeps only pg-1.
  const host1 = document.createElement('div'); const root1 = createRoot(host1)
  await act(async () => root1.render(<WorkloadLogsViewer name="pg" initialPods={['pg-1']} fetchAll={async () => ({ pods: [pg1], logs: [] })} createStream={() => new EventSource('/stream')} />))
  expect(host1.textContent).toContain('1/1 pods')
  await act(async () => findButton(host1, 'Stream').click())
  await act(async () => FakeEventSource.last?.emit('connected', { pods: [pg1, pg2] }))
  expect(host1.textContent).toContain('1/2 pods')
  await act(async () => findButton(host1, '1/2 pods').click())
  const boxes = host1.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')
  expect([boxes[0].checked, boxes[1].checked]).toEqual([true, false])
  await act(async () => root1.unmount())

  // Without initialPods: first answer [pg-1], then connected with [pg-1, pg-2] selects both.
  const host2 = document.createElement('div'); const root2 = createRoot(host2)
  await act(async () => root2.render(<WorkloadLogsViewer name="pg" fetchAll={async () => ({ pods: [pg1], logs: [] })} createStream={() => new EventSource('/stream')} />))
  expect(host2.textContent).toContain('1/1 pods')
  await act(async () => findButton(host2, 'Stream').click())
  await act(async () => FakeEventSource.last?.emit('connected', { pods: [pg1, pg2] }))
  expect(host2.textContent).toContain('2/2 pods')
  await act(async () => root2.unmount())
})

it('keeps picked Pods picked while the listed Pods change', async () => {
  vi.stubGlobal('EventSource', FakeEventSource)
  const pod = (name: string) => ({ name, containers: ['app'], ready: true })
  const connect = async (host: HTMLElement, names: string[]) => {
    await act(async () => findButton(host, 'Stream').click())
    await act(async () => FakeEventSource.last?.emit('connected', { pods: names.map(pod) }))
  }
  const stop = async (host: HTMLElement) => act(async () => findButton(host, 'Stop').click())
  const mount = async (initialPods?: string[]) => {
    const host = document.createElement('div'); const root = createRoot(host)
    const fetchAll = async () => ({ pods: [pod('a'), pod('b')], logs: [] })
    await act(async () => root.render(<WorkloadLogsViewer name="app" initialPods={initialPods} fetchAll={fetchAll} createStream={() => new EventSource('/stream')} />))
    return { host, root }
  }

  // Picked by the host: gone for one connection, then for an empty one.
  const pinned = await mount(['a'])
  expect(pinned.host.textContent).toContain('1/2 pods')
  await connect(pinned.host, ['b'])
  expect(pinned.host.textContent).toContain('0/1 pods')
  await stop(pinned.host)
  await connect(pinned.host, [])
  await stop(pinned.host)
  await connect(pinned.host, ['a', 'b'])
  expect(pinned.host.textContent).toContain('1/2 pods')
  await act(async () => pinned.root.unmount())

  // Picked by the user: the only listed Pod for a while is still a pick, not "all".
  const picked = await mount()
  expect(picked.host.textContent).toContain('2/2 pods')
  await act(async () => findButton(picked.host, '2/2 pods').click())
  await act(async () => picked.host.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')[0].click())
  await connect(picked.host, ['b'])
  expect(picked.host.textContent).toContain('1/1 pods')
  await stop(picked.host)
  await connect(picked.host, ['a', 'b'])
  expect(picked.host.textContent).toContain('1/2 pods')
  // Selecting every Pod again follows Pods that appear later.
  await act(async () => findButton(picked.host, 'Select all').click())
  await stop(picked.host)
  await connect(picked.host, ['c', 'd', 'e'])
  expect(picked.host.textContent).toContain('3/3 pods')
  // A Pod that appears at the moment of a click keeps its place in the selection.
  await act(async () => {
    FakeEventSource.last?.emit('pod_added', { pods: [pod('f')] })
    picked.host.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')[0].click()
  })
  expect(picked.host.textContent).toContain('3/4 pods')
  await act(async () => {
    FakeEventSource.last?.emit('pod_added', { pods: [pod('g')] })
    findButton(picked.host, 'Select all').click()
  })
  expect(picked.host.textContent).toContain('5/5 pods')
  await act(async () => picked.root.unmount())
})

it('ignores events from the stream a range change replaced, and keeps one stream open in Strict Mode', async () => {
  vi.stubGlobal('EventSource', FakeEventSource)
  const streams: FakeEventSource[] = []
  const createStream = (params: WorkloadLogsFetchParams) => {
    const stream = new FakeEventSource(`/stream?tailLines=${params.tailLines}`)
    streams.push(stream)
    return stream as unknown as EventSource
  }
  const open = () => streams.filter(s => !s.closed)
  const pods = [{ name: 'web-0', containers: ['app'], ready: true }]
  const line = (content: string) => ({ pod: 'web-0', container: 'app', timestamp: '2026-10-20T10:00:00Z', content })
  const host = document.createElement('div'); const root = createRoot(host)
  const fetchAll = async () => ({ pods: [], logs: [] })
  await act(async () => root.render(<StrictMode><WorkloadLogsViewer name="web" fetchAll={fetchAll} createStream={createStream} autoStream /></StrictMode>))
  expect(open()).toHaveLength(1)
  const replaced = open()[0]
  await act(async () => replaced.emit('connected', { pods }))

  await act(async () => pickRange(host, '500'))
  expect(open().map(s => s.url)).toEqual(['/stream?tailLines=500'])
  await act(async () => open()[0].emit('connected', { pods }))
  await act(async () => open()[0].emit('log', line('current')))
  await act(async () => {
    replaced.emit('log', line('late'))
    replaced.emit('pod_added', { pods: [{ name: 'late-0', containers: ['app'], ready: true }] })
    replaced.emit('end', {})
    replaced.dispatchEvent(new Event('error'))
  })
  await nextFrame()
  expect(host.textContent).toContain('1/1 pods')
  expect(host.textContent).toContain('OTHER 1')
  expect(findButton(host, 'Stop')).toBeTruthy()
  expect(open()).toHaveLength(1)
  await act(async () => root.unmount())
  expect(open()).toHaveLength(0)
})
