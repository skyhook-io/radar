// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'
import { WorkloadLogsViewer, type WorkloadLogsFetchParams, type WorkloadLogsResult } from './WorkloadLogsViewer'
import { LIVE_REPLAY_WINDOW_MS } from './useTimeRangeCap'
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

  // Change to a time range while live: reopens once with max per-pod lines and preserves Pod and container selection.
  const live = FakeEventSource.last
  await act(async () => pickRange(host, 'since:300'))
  expect(live?.closed).toBe(true)
  expect(createStream).toHaveBeenCalledTimes(4)
  expect(createStream).toHaveBeenLastCalledWith({ container: 'sidecar', tailLines: 1000, sinceSeconds: 300 })
  expect(fetchAll).not.toHaveBeenCalled()
  await act(async () => FakeEventSource.last?.emit('connected', { pods }))
  expect(host.textContent).toContain('1/2 pods')
  expect(host.querySelectorAll<HTMLSelectElement>('select')[0].value).toBe('sidecar')
  expect(host.querySelector('button[aria-label="Scroll to bottom"]')).toBeNull()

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

  // One Pod/container hits 1,000 -> notice appears.
  logs = [...makeLogs('web-0', 'app', 1000), ...makeLogs('web-1', 'app', 10)]
  await act(async () => pickRange(host, 'since:1800'))
  expect(host.textContent).toContain('Showing the newest 1,000 lines per container of this range. Older lines may be missing.')

  // Switching to line count 1,000 clears the notice and never shows it for line counts.
  await act(async () => pickRange(host, '1000'))
  expect(host.textContent).not.toContain('Older lines may be missing')
  await act(async () => root.unmount())

  // Live: counts initial replay per Pod/container, ignores new lines arriving after an hour.
  vi.useFakeTimers()
  try {
    const hostLive = document.createElement('div'); const rootLive = createRoot(hostLive)
    await act(async () => rootLive.render(<WorkloadLogsViewer name="web" fetchAll={async () => ({ pods, logs: [] })} createStream={() => new EventSource('/stream')} autoStream />))
    await act(async () => FakeEventSource.last?.emit('connected', { pods }))
    await act(async () => pickRange(hostLive, 'since:3600'))
    await act(async () => FakeEventSource.last?.emit('connected', { pods }))
    await act(async () => {
      for (let i = 0; i < 600; i++) {
        FakeEventSource.last?.emit('log', { pod: 'web-0', container: 'app', timestamp: '2026-10-20T10:00:00Z', content: `a ${i}` })
        FakeEventSource.last?.emit('log', { pod: 'web-0', container: 'sidecar', timestamp: '2026-10-20T10:00:00Z', content: `s ${i}` })
      }
    })
    expect(hostLive.textContent).not.toContain('Older lines may be missing')
    await act(async () => {
      for (let i = 0; i < 400; i++) {
        FakeEventSource.last?.emit('log', { pod: 'web-0', container: 'app', timestamp: '2026-10-20T10:00:00Z', content: `more ${i}` })
      }
    })
    expect(hostLive.textContent).toContain('Showing the newest 1,000 lines per container of this range. Older lines may be missing.')

    // New load clears the notice; lines arriving an hour later do not trigger it.
    await act(async () => pickRange(hostLive, 'since:1800'))
    expect(hostLive.textContent).not.toContain('Older lines may be missing')
    await act(async () => FakeEventSource.last?.emit('connected', { pods }))
    await act(async () => { await vi.advanceTimersByTimeAsync(Math.max(LIVE_REPLAY_WINDOW_MS + 1000, 3_600_000)) })
    await act(async () => {
      for (let i = 0; i < 1000; i++) {
        FakeEventSource.last?.emit('log', { pod: 'web-0', container: 'app', timestamp: '2026-10-20T11:00:00Z', content: `live ${i}` })
      }
    })
    expect(hostLive.textContent).not.toContain('Older lines may be missing')
    await act(async () => rootLive.unmount())
  } finally {
    vi.useRealTimers()
  }

  // Disabled range picker (CNPG interval view): picker is disabled and never shows the cap notice.
  const hostInterval = document.createElement('div'); const rootInterval = createRoot(hostInterval)
  await act(async () => rootInterval.render(<WorkloadLogsViewer name="pg" fetchAll={async () => ({ pods, logs: makeLogs('web-0', 'app', 1000) })} disableRangeSelect />))
  expect(rangeSelect(hostInterval).disabled).toBe(true)
  expect(hostInterval.textContent).not.toContain('Older lines may be missing')
  await act(async () => rootInterval.unmount())
})
