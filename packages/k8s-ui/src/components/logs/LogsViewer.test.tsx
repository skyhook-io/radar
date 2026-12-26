// @vitest-environment jsdom
import { act, StrictMode } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { ToastProvider } from '../ui/Toast'
import { LIVE_EMPTY_FALLBACK_DELAY_MS, LogsViewer, type LogsFetchParams } from './LogsViewer'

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

// The shape the app's API client throws for a JSON error body.
class ApiError extends Error {
  constructor(message: string, readonly data: Record<string, unknown>) {
    super(message)
  }
}

const NO_EARLIER_RUN = 'This container has not restarted, so there is no earlier run to show.'

it('keeps received logs visible and reports a node failure until streaming is restarted', async () => {
  const fetchLogs = vi.fn(async () => ({ app: '' }))
  await renderViewer(fetchLogs, true)
  await act(async () => FakeEventSource.last?.emit('connected', {}))
  await act(async () => FakeEventSource.last?.emit('log', { timestamp: '2026-10-20T10:00:00Z', content: 'before failure', container: 'app' }))
  // The buffer batches streamed records before rendering them.
  await act(async () => { await new Promise(resolve => setTimeout(resolve, 100)) })
  await act(async () => FakeEventSource.last?.emit('error', { error: 'Kubernetes did not return this container\'s logs', error_code: 'logs_unavailable' }))
  expect(element.querySelector('[role="alert"]')?.textContent).toContain('Kubernetes did not return')
  expect(element.textContent).toContain('Previously loaded logs remain below.')
  expect(element.textContent).toContain('OTHER 1')
  expect(FakeEventSource.last?.closed).toBe(true)
  await act(async () => button('Stream').click())
  await act(async () => FakeEventSource.last?.emit('connected', {}))
  expect(element.querySelector('[role="alert"]')).toBeNull()
})

let root: Root
let element: HTMLDivElement
beforeEach(() => {
  vi.stubGlobal('EventSource', FakeEventSource)
  element = document.createElement('div')
  document.body.appendChild(element)
  root = createRoot(element)
})
afterEach(async () => {
  await act(async () => root.unmount())
  element.remove()
  vi.unstubAllGlobals()
})

async function renderViewer(fetchLogs: (params: LogsFetchParams) => Promise<{ [container: string]: string }>, autoStream = false, containers = ['app'], podName = 'web-0') {
  await act(async () =>
    root.render(
      <ToastProvider>
        <LogsViewer
          namespace="default"
          podName={podName}
          containers={containers}
          fetchLogs={fetchLogs}
          createStream={() => new EventSource(`/pods/default/${podName}/logs/stream`)}
          autoStream={autoStream}
        />
      </ToastProvider>,
    ),
  )
}

function previousCheckbox(): HTMLInputElement {
  const box = element.querySelector<HTMLInputElement>('input[type="checkbox"]')
  if (!box) throw new Error('Previous checkbox not rendered')
  return box
}

function refreshButton(): HTMLButtonElement {
  const found = element.querySelector<HTMLButtonElement>('button[aria-label="Refresh logs"]')
  if (!found) throw new Error('Refresh button not rendered')
  return found
}

it('keeps records after a failed Refresh of the same selection and replaces them on success', async () => {
  const fetchLogs = vi.fn(async () => ({ app: '2026-10-20T10:00:00Z retained record' }))
  await renderViewer(fetchLogs)
  for (let attempt = 0; attempt < 2; attempt++) {
    fetchLogs.mockRejectedValueOnce(new Error('snapshot failed'))
    await act(async () => refreshButton().click())
    expect(element.querySelector('[role="alert"]')?.textContent).toContain('snapshot failed')
    expect(element.textContent).toContain('OTHER 1')
  }

  fetchLogs.mockResolvedValueOnce({ app: '' })
  await act(async () => refreshButton().click())
  expect(element.querySelector('[role="alert"]')).toBeNull()
  expect(element.textContent).not.toContain('OTHER 1')
  expect(element.textContent).not.toContain('snapshot failed')
})

it('keeps streamed records when Refresh fails after the stream stops', async () => {
  const fetchLogs = vi.fn(async () => ({ app: '' }))
  await renderViewer(fetchLogs, true)
  await act(async () => FakeEventSource.last?.emit('connected', {}))
  await act(async () => FakeEventSource.last?.emit('log', { timestamp: '2026-10-20T10:00:00Z', content: 'retained record', container: 'app' }))
  await act(async () => { await new Promise(resolve => setTimeout(resolve, 100)) })
  await act(async () => button('Stop').click())
  fetchLogs.mockRejectedValueOnce(new Error('snapshot failed'))

  await act(async () => refreshButton().click())

  expect(element.querySelector('[role="alert"]')?.textContent).toContain('snapshot failed')
  expect(element.textContent).toContain('OTHER 1')
})

it.each(['container', 'previous', 'range'])('clears prior records when a new %s snapshot fails', async selection => {
  const fetchLogs = vi.fn(async () => ({ app: '2026-10-20T10:00:00Z old selection' }))
  await renderViewer(fetchLogs, false, ['app', 'sidecar'])
  expect(element.textContent).toContain('OTHER 1')
  fetchLogs.mockRejectedValueOnce(new Error('snapshot failed'))

  await act(async () => {
    if (selection === 'previous') {
      previousCheckbox().click()
      return
    }
    const select = element.querySelectorAll('select')[selection === 'container' ? 0 : 1]
    if (!select) throw new Error('selection control not rendered')
    select.value = selection === 'container' ? 'sidecar' : '1000'
    select.dispatchEvent(new Event('change', { bubbles: true }))
  })

  expect(element.textContent).toContain('snapshot failed')
  expect(element.textContent).not.toContain('OTHER 1')
  expect(element.textContent).not.toContain('Previously loaded logs remain below.')
  expect(messageClass('snapshot failed')).toMatch(/text-red/)
})

function button(label: string): HTMLButtonElement {
  const found = Array.from(element.querySelectorAll('button')).find(b => b.textContent?.trim() === label)
  if (!found) throw new Error(`${label} button not rendered`)
  return found
}

// The class of the box the message sits in: the innermost element holding the
// text is the message itself, and its parent carries the colour.
function messageClass(text: string): string {
  const message = Array.from(element.querySelectorAll('span, div')).filter(el => el.textContent === text).pop()
  if (!message?.parentElement) throw new Error(`"${text}" not rendered`)
  return message.parentElement.className
}

it('starting a stream leaves the Previous view and its answer behind', async () => {
  const fetchLogs = vi.fn(async (params: LogsFetchParams) => {
    if (params.previous) throw new ApiError(NO_EARLIER_RUN, { error: NO_EARLIER_RUN, error_code: 'no_previous_run' })
    return { app: '' }
  })
  await renderViewer(fetchLogs)
  await act(async () => previousCheckbox().click())
  expect(element.textContent).toContain(NO_EARLIER_RUN)
  const callsBeforeStream = fetchLogs.mock.calls.length

  await act(async () => button('Stream').click())
  await act(async () => FakeEventSource.last?.emit('connected', {}))

  expect(element.textContent).not.toContain(NO_EARLIER_RUN)
  expect(previousCheckbox().checked).toBe(false)
  // Unticking Previous must not also load a snapshot over the stream.
  expect(fetchLogs.mock.calls.length).toBe(callsBeforeStream)
})

it('with auto-stream on, Stop, Previous, then Stream returns to the live stream', async () => {
  const fetchLogs = vi.fn(async (params: LogsFetchParams) => {
    if (params.previous) throw new ApiError(NO_EARLIER_RUN, { error: NO_EARLIER_RUN, error_code: 'no_previous_run' })
    return { app: '' }
  })
  await renderViewer(fetchLogs, true)
  await act(async () => FakeEventSource.last?.emit('connected', {}))
  await act(async () => button('Stop').click())
  await act(async () => previousCheckbox().click())
  expect(element.textContent).toContain(NO_EARLIER_RUN)
  const callsBeforeStream = fetchLogs.mock.calls.length

  await act(async () => button('Stream').click())
  await act(async () => FakeEventSource.last?.emit('connected', {}))

  expect(element.textContent).not.toContain(NO_EARLIER_RUN)
  expect(previousCheckbox().checked).toBe(false)
  expect(button('Stop')).toBeTruthy()
  expect(fetchLogs.mock.calls.length).toBe(callsBeforeStream)
})

it('with auto-stream on, Previous loads the earlier run once the stream ended by itself', async () => {
  const fetchLogs = vi.fn(async (params: LogsFetchParams) =>
    ({ app: params.previous ? '2026-10-13T10:00:00Z earlier run crashed' : '' }))
  await renderViewer(fetchLogs, true)
  await act(async () => FakeEventSource.last?.emit('connected', {}))
  // The container exited: the stream ends without the user pressing Stop.
  await act(async () => FakeEventSource.last?.emit('end', {}))
  expect(button('Stream')).toBeTruthy()

  await act(async () => previousCheckbox().click())

  expect(fetchLogs).toHaveBeenCalledWith(expect.objectContaining({ previous: true }))
  // The earlier run's line is in the buffer: the level chips count it.
  expect(element.textContent).toContain('OTHER 1')
})

it('with auto-stream on, a time range picked after the stream ended loads it instead of reopening the stream', async () => {
  const fetchLogs = vi.fn(async () => ({ app: '' }))
  await renderViewer(fetchLogs, true)
  await act(async () => FakeEventSource.last?.emit('connected', {}))
  await act(async () => FakeEventSource.last?.emit('end', {}))
  const ended = FakeEventSource.last
  await act(async () => previousCheckbox().click())

  const range = element.querySelector<HTMLSelectElement>('select')
  if (!range) throw new Error('range select not rendered')
  await act(async () => {
    range.value = range.options[range.options.length - 1].value
    range.dispatchEvent(new Event('change', { bubbles: true }))
  })

  expect(FakeEventSource.last).toBe(ended)
  expect(previousCheckbox().checked).toBe(true)
  expect(fetchLogs).toHaveBeenLastCalledWith(expect.objectContaining({ previous: true, sinceSeconds: expect.any(Number) }))
})

it('with auto-stream on, the open stream is not replaced by a snapshot', async () => {
  const fetchLogs = vi.fn(async () => ({ app: '' }))
  await renderViewer(fetchLogs, true)
  await act(async () => FakeEventSource.last?.emit('connected', {}))
  expect(fetchLogs).not.toHaveBeenCalled()
  expect(button('Stop')).toBeTruthy()
})

it('a Previous answer that arrives after the stream started does not cover it', async () => {
  let reject: (err: Error) => void = () => {}
  const fetchLogs = vi.fn((params: LogsFetchParams) =>
    params.previous
      ? new Promise<{ [container: string]: string }>((_, r) => { reject = r })
      : Promise.resolve({ app: '' }))
  await renderViewer(fetchLogs)
  await act(async () => previousCheckbox().click())
  await act(async () => button('Stream').click())
  await act(async () => FakeEventSource.last?.emit('connected', {}))
  await act(async () => FakeEventSource.last?.emit('log', { timestamp: '2026-10-13T10:00:00Z', content: 'live line', container: 'app' }))
  // Appends are batched to the next animation frame.
  await act(async () => { await new Promise(resolve => requestAnimationFrame(() => resolve(null))) })
  await act(async () => reject(new ApiError(NO_EARLIER_RUN, { error: NO_EARLIER_RUN, error_code: 'no_previous_run' })))

  expect(element.textContent).not.toContain(NO_EARLIER_RUN)
  // The live line is still in the buffer: the level chips count it.
  expect(element.textContent).toContain('OTHER 1')
})

it('a Previous answer replaces an earlier stream failure', async () => {
  const fetchLogs = vi.fn(async (params: LogsFetchParams) => {
    if (params.previous) throw new ApiError(NO_EARLIER_RUN, { error: NO_EARLIER_RUN, error_code: 'no_previous_run' })
    return { app: '' }
  })
  await renderViewer(fetchLogs)
  await act(async () => button('Stream').click())
  await act(async () => FakeEventSource.last?.emit('error', { error: 'stream dropped' }))
  expect(element.textContent).toContain('stream dropped')

  await act(async () => previousCheckbox().click())
  expect(element.textContent).toContain(NO_EARLIER_RUN)
  expect(element.textContent).not.toContain('stream dropped')
})

it('shows a Kubernetes answer in the empty-pane style, not as an error', async () => {
  await renderViewer(async () => { throw new ApiError(NO_EARLIER_RUN, { error: NO_EARLIER_RUN, error_code: 'no_previous_run' }) })
  expect(element.textContent).toContain(NO_EARLIER_RUN)
  expect(messageClass(NO_EARLIER_RUN)).not.toMatch(/text-red/)
})

it('shows the live stream\'s Kubernetes answer in the empty-pane style, and a stream failure as an error', async () => {
  const unavailable = 'Kubernetes did not return this container\'s logs'
  await renderViewer(async () => ({ app: '' }))
  await act(async () => button('Stream').click())
  await act(async () => FakeEventSource.last?.emit('error', { error: unavailable, error_code: 'logs_unavailable' }))
  expect(messageClass(unavailable)).not.toMatch(/text-red/)

  await act(async () => button('Stream').click())
  await act(async () => FakeEventSource.last?.emit('error', { error: 'stream dropped' }))
  expect(messageClass('stream dropped')).toMatch(/text-red/)
})

it('a snapshot load replaces an ended stream\'s answer even when it succeeds empty', async () => {
  const unavailable = 'Kubernetes did not return this container\'s logs'
  await renderViewer(async () => ({ app: '' }))
  await act(async () => button('Stream').click())
  await act(async () => FakeEventSource.last?.emit('error', { error: unavailable, error_code: 'logs_unavailable' }))
  expect(element.textContent).toContain(unavailable)

  await act(async () => previousCheckbox().click())
  expect(element.textContent).not.toContain(unavailable)
})

it('still shows a Radar failure as an error', async () => {
  const failure = 'Failed to fetch logs: connection refused'
  await renderViewer(async () => { throw new ApiError(failure, { error: failure }) })
  expect(messageClass(failure)).toMatch(/text-red/)
})

function rangeSelect(): HTMLSelectElement {
  const range = element.querySelector<HTMLSelectElement>('select')
  if (!range) throw new Error('range select not rendered')
  return range
}

const nextFrame = () => act(async () => { await new Promise(resolve => requestAnimationFrame(() => resolve(null))) })

it('opening another pod with the same container name streams it, even after the first pod\'s stream ended', async () => {
  const fetchLogs = vi.fn(async () => ({ app: '' }))
  await renderViewer(fetchLogs, true, ['app'], 'web-0')
  await act(async () => FakeEventSource.last?.emit('connected', {}))
  await act(async () => FakeEventSource.last?.emit('end', {}))
  const ended = FakeEventSource.last

  await renderViewer(fetchLogs, true, ['app'], 'web-1')

  expect(FakeEventSource.last).not.toBe(ended)
  expect(FakeEventSource.last?.url).toBe('/pods/default/web-1/logs/stream')
  expect(fetchLogs).not.toHaveBeenCalled()
})

it('a manual Stop on one pod does not stop the next pod from streaming', async () => {
  const fetchLogs = vi.fn(async () => ({ app: '' }))
  await renderViewer(fetchLogs, true, ['app'], 'web-0')
  await act(async () => FakeEventSource.last?.emit('connected', {}))
  await act(async () => button('Stop').click())

  await renderViewer(fetchLogs, true, ['app'], 'web-1')

  expect(FakeEventSource.last?.url).toBe('/pods/default/web-1/logs/stream')
})

it('Previous stays locked while an auto-stream opens, while the range picker reopens the stream once', async () => {
  const fetchLogs = vi.fn(async () => ({ app: '' }))
  const createStream = vi.fn(() => new EventSource('/pods/default/web-0/logs/stream'))
  await act(async () =>
    root.render(
      <ToastProvider>
        <LogsViewer namespace="default" podName="web-0" containers={['app']} fetchLogs={fetchLogs} createStream={createStream} autoStream />
      </ToastProvider>,
    ),
  )
  expect(previousCheckbox().disabled).toBe(true)
  expect(rangeSelect().disabled).toBe(false)
  expect(createStream).toHaveBeenCalledTimes(1)
  expect(createStream).toHaveBeenLastCalledWith({ container: 'app', tailLines: 500, sinceSeconds: undefined })

  const opening = FakeEventSource.last
  await act(async () => {
    rangeSelect().value = '1000'
    rangeSelect().dispatchEvent(new Event('change', { bubbles: true }))
  })
  expect(opening?.closed).toBe(true)
  expect(createStream).toHaveBeenCalledTimes(2)
  expect(createStream).toHaveBeenLastCalledWith({ container: 'app', tailLines: 1000, sinceSeconds: undefined })
  expect(fetchLogs).not.toHaveBeenCalled()

  await act(async () => FakeEventSource.last?.emit('connected', {}))
  await act(async () => FakeEventSource.last?.emit('end', {}))
  expect(previousCheckbox().disabled).toBe(false)
  expect(rangeSelect().disabled).toBe(false)
})

it('Previous stays locked while a manually started stream opens, while the range picker reopens it once', async () => {
  const fetchLogs = vi.fn(async () => ({ app: '' }))
  const createStream = vi.fn(() => new EventSource('/pods/default/web-0/logs/stream'))
  await act(async () =>
    root.render(
      <ToastProvider>
        <LogsViewer namespace="default" podName="web-0" containers={['app']} fetchLogs={fetchLogs} createStream={createStream} />
      </ToastProvider>,
    ),
  )
  expect(previousCheckbox().disabled).toBe(false)
  const snapshotsBeforeStream = fetchLogs.mock.calls.length

  await act(async () => button('Stream').click())

  expect(previousCheckbox().disabled).toBe(true)
  expect(rangeSelect().disabled).toBe(false)
  expect(createStream).toHaveBeenCalledTimes(1)
  expect(createStream).toHaveBeenLastCalledWith({ container: 'app', tailLines: 500, sinceSeconds: undefined })

  const opening = FakeEventSource.last
  await act(async () => {
    rangeSelect().value = '5000'
    rangeSelect().dispatchEvent(new Event('change', { bubbles: true }))
  })
  expect(opening?.closed).toBe(true)
  expect(createStream).toHaveBeenCalledTimes(2)
  expect(createStream).toHaveBeenLastCalledWith({ container: 'app', tailLines: 5000, sinceSeconds: undefined })
  expect(fetchLogs).toHaveBeenCalledTimes(snapshotsBeforeStream)
})

it('a stream that is still opening can be stopped, which unlocks Previous', async () => {
  await renderViewer(async () => ({ app: '' }))
  await act(async () => button('Stream').click())
  const opening = FakeEventSource.last

  await act(async () => button('Stop').click())

  expect(opening?.closed).toBe(true)
  expect(previousCheckbox().disabled).toBe(false)
  expect(button('Stream')).toBeTruthy()
})

it('a stream failure after lines arrived is shown above them', async () => {
  await renderViewer(async () => ({ app: '' }))
  await act(async () => button('Stream').click())
  await act(async () => FakeEventSource.last?.emit('connected', {}))
  await act(async () => FakeEventSource.last?.emit('log', { timestamp: '2026-10-14T10:00:00Z', content: 'live line', container: 'app' }))
  await nextFrame()
  await act(async () => FakeEventSource.last?.emit('error', { error: 'Read error: unexpected EOF' }))

  expect(element.querySelector('[role="alert"]')?.textContent).toBe('Read error: unexpected EOF · Previously loaded logs remain below.')
  expect(element.textContent).toContain('OTHER 1')
})

it('says why a stream ended above the lines it already showed', async () => {
  const ended = 'This log stream ended because the cluster connection it ran on closed (a cluster switch, a retry or a sign-in refresh).'
  await renderViewer(async () => ({ app: '' }))
  await act(async () => button('Stream').click())
  await act(async () => FakeEventSource.last?.emit('connected', {}))
  await act(async () => FakeEventSource.last?.emit('log', { timestamp: '2026-10-14T10:00:00Z', content: 'before the switch', container: 'app' }))
  await nextFrame()
  await act(async () => FakeEventSource.last?.emit('notice', { notice: ended, notice_code: 'connection_closed' }))
  await act(async () => FakeEventSource.last?.emit('end', { reason: 'connection_closed' }))

  expect(element.querySelector('[role="status"]')?.textContent).toBe(ended)
  expect(element.querySelector('[role="alert"]')).toBeNull()
  expect(element.textContent).toContain('OTHER 1')
  expect(button('Stream')).toBeTruthy()
})

const NOT_STARTED = 'This container has not started yet, so it has no logs. Kubernetes reports ContainerCreating.'

it('shows a container that has not started in the empty-pane style', async () => {
  await renderViewer(async () => { throw new ApiError(NOT_STARTED, { error: NOT_STARTED, error_code: 'container_not_started' }) })
  expect(messageClass(NOT_STARTED)).not.toMatch(/text-red/)
})

it('shows what the live stream is waiting for, and drops it once lines arrive', async () => {
  const waiting = `${NOT_STARTED} Logs will show here once it starts.`
  await renderViewer(async () => ({ app: '' }), true)
  await act(async () => FakeEventSource.last?.emit('connected', {}))
  await act(async () => FakeEventSource.last?.emit('notice', { notice: waiting, notice_code: 'container_not_started' }))
  expect(messageClass(waiting)).not.toMatch(/text-red/)
  expect(button('Stop')).toBeTruthy()

  await act(async () => FakeEventSource.last?.emit('notice', { notice: '' }))
  await act(async () => FakeEventSource.last?.emit('log', { timestamp: '2026-10-14T10:00:00Z', content: 'started', container: 'app' }))
  await nextFrame()

  expect(element.textContent).not.toContain(waiting)
  expect(element.textContent).toContain('OTHER 1')
})

async function renderPod(containers: string[], initialContainer?: string, initContainers?: string[], fetchLogs = vi.fn(async () => ({}))) {
  await act(async () =>
    root.render(
      <ToastProvider>
        <LogsViewer namespace="default" podName="job-0" containers={containers} initialContainer={initialContainer} initContainers={initContainers} fetchLogs={fetchLogs} />
      </ToastProvider>,
    ),
  )
  return fetchLogs
}

it('opens the preferred container, else the first, when the containers arrive after mount', async () => {
  const fetchLogs = await renderPod([])
  await renderPod(['migrate', 'app'], 'migrate', ['migrate'], fetchLogs)
  expect(fetchLogs).toHaveBeenLastCalledWith(expect.objectContaining({ container: 'migrate' }))

  await renderPod(['sidecar', 'app'], undefined, undefined, fetchLogs)
  expect(fetchLogs).toHaveBeenLastCalledWith(expect.objectContaining({ container: 'sidecar' }))
})

it('labels init containers in the container selector', async () => {
  await renderPod(['migrate', 'app'], 'migrate', ['migrate'])
  const select = [...element.querySelectorAll('select')].find((s) => s.value === 'migrate')!
  expect([...select.options].map((o) => o.textContent)).toEqual(['migrate (init)', 'app'])
})

it('keeps a selection that is still listed when the preferred container changes', async () => {
  const fetchLogs = await renderPod(['migrate', 'app'], 'migrate', ['migrate'])
  await renderPod(['migrate', 'app'], 'app', ['migrate'], fetchLogs)
  expect(fetchLogs).toHaveBeenLastCalledWith(expect.objectContaining({ container: 'migrate' }))
  expect(fetchLogs).not.toHaveBeenCalledWith(expect.objectContaining({ container: 'app' }))
})

const createCrashStream = () => new EventSource('/pods/default/crash-0/logs/stream')

async function renderRestartedViewer(
  fetchLogs: (params: LogsFetchParams) => Promise<{ [container: string]: string }>,
  { autoStream = false, containers = ['app'], restartedContainers = ['app'] }: { autoStream?: boolean; containers?: string[]; restartedContainers?: string[] } = {},
) {
  await act(async () =>
    root.render(
      <ToastProvider>
        <LogsViewer
          namespace="default"
          podName="crash-0"
          containers={containers}
          restartedContainers={restartedContainers}
          fetchLogs={fetchLogs}
          createStream={createCrashStream}
          autoStream={autoStream}
        />
      </ToastProvider>,
    ),
  )
}

it('falls back to the previous run in snapshot mode when a restarted container has empty current output', async () => {
  const fetchLogs = vi.fn(async (params: LogsFetchParams) =>
    ({ app: params.previous ? '2026-10-13T10:00:00Z fatal: missing config' : '' }))
  await renderRestartedViewer(fetchLogs, { autoStream: false })

  expect(fetchLogs).toHaveBeenCalledTimes(2)
  expect(fetchLogs).toHaveBeenNthCalledWith(1, expect.objectContaining({ container: 'app', previous: false }))
  expect(fetchLogs).toHaveBeenNthCalledWith(2, expect.objectContaining({ container: 'app', previous: true }))
  expect(previousCheckbox().checked).toBe(true)
  expect(element.textContent).toContain('Showing the previous run because the current run has no output.')
  expect(element.textContent).toContain('ERR 1')

  // Clicking "Show current run" switches back and does not auto-flip again.
  await act(async () => button('Show current run').click())
  expect(previousCheckbox().checked).toBe(false)
  expect(element.textContent).not.toContain('Showing the previous run')
  expect(fetchLogs).toHaveBeenCalledTimes(3)
  expect(fetchLogs).toHaveBeenLastCalledWith(expect.objectContaining({ container: 'app', previous: false }))
})

it('falls back to the previous run when a live stream ends empty with hasPreviousRun', async () => {
  const fetchLogs = vi.fn(async (params: LogsFetchParams) =>
    ({ app: params.previous ? '2026-10-13T10:00:00Z exited with code 3' : '' }))
  // Omit restartedContainers prop to prove SSE end.hasPreviousRun alone works (e.g. Dock).
  await renderRestartedViewer(fetchLogs, { autoStream: true, restartedContainers: [] })
  await act(async () => FakeEventSource.last?.emit('connected', {}))
  await act(async () => FakeEventSource.last?.emit('end', { reason: 'stream ended', hasPreviousRun: true }))

  expect(fetchLogs).toHaveBeenCalledTimes(1)
  expect(fetchLogs).toHaveBeenCalledWith(expect.objectContaining({ container: 'app', previous: true }))
  expect(previousCheckbox().checked).toBe(true)
  expect(element.textContent).toContain('Showing the previous run because the current run has no output.')
  expect(element.textContent).toContain('OTHER 1')

  // Clicking "Show current run" restarts the live stream on the current run without redundant snapshot fetch.
  const callsBeforeSwitch = fetchLogs.mock.calls.length
  await act(async () => button('Show current run').click())
  await act(async () => FakeEventSource.last?.emit('connected', {}))
  expect(previousCheckbox().checked).toBe(false)
  expect(element.textContent).not.toContain('Showing the previous run')
  expect(button('Stop')).toBeTruthy()
  expect(fetchLogs.mock.calls.length).toBe(callsBeforeSwitch)
})

it('does not fall back when a live stream emitted lines right before ending', async () => {
  const fetchLogs = vi.fn(async () => ({ app: '2026-10-13T10:00:00Z older crash' }))
  await renderRestartedViewer(fetchLogs, { autoStream: true })
  await act(async () => FakeEventSource.last?.emit('connected', {}))
  // Emit a log and end immediately before useLogBuffer flushes its batch.
  await act(async () => {
    FakeEventSource.last?.emit('log', { timestamp: '2026-10-14T10:00:00Z', content: 'current crash line', container: 'app' })
    FakeEventSource.last?.emit('end', { reason: 'stream ended', hasPreviousRun: true })
  })
  await act(async () => { await new Promise(resolve => setTimeout(resolve, 100)) })

  expect(fetchLogs).not.toHaveBeenCalled()
  expect(previousCheckbox().checked).toBe(false)
  expect(element.textContent).not.toContain('Showing the previous run')
  expect(element.textContent).toContain('OTHER 1')
})

it('stays quietly on current run if previous run is also empty or unavailable', async () => {
  const fetchLogs = vi.fn(async (params: LogsFetchParams) => {
    if (params.previous) throw new ApiError(NO_EARLIER_RUN, { error: NO_EARLIER_RUN, error_code: 'no_previous_run' })
    return { app: '' }
  })
  await renderRestartedViewer(fetchLogs, { autoStream: false })

  expect(fetchLogs).toHaveBeenCalledTimes(2)
  expect(previousCheckbox().checked).toBe(false)
  expect(element.querySelector('[role="alert"]')).toBeNull()
  expect(element.textContent).not.toContain('Showing the previous run')
  expect(element.textContent).not.toContain(NO_EARLIER_RUN)
})

it('never probes previous logs for a container with no restarts', async () => {
  const fetchLogs = vi.fn(async () => ({ app: '' }))
  await renderRestartedViewer(fetchLogs, { autoStream: false, restartedContainers: [] })

  expect(fetchLogs).toHaveBeenCalledTimes(1)
  expect(fetchLogs).toHaveBeenCalledWith(expect.objectContaining({ previous: false }))
  expect(previousCheckbox().checked).toBe(false)
})

it('resets auto-previous when switching to another container', async () => {
  const fetchLogs = vi.fn(async (params: LogsFetchParams): Promise<Record<string, string>> => {
    if (params.container === 'app' && params.previous) return { app: '2026-10-13T10:00:00Z crashed' }
    if (params.container === 'sidecar' && !params.previous) return { sidecar: '2026-10-13T10:01:00Z healthy' }
    return { [params.container]: '' }
  })
  await renderRestartedViewer(fetchLogs, { autoStream: false, containers: ['app', 'sidecar'], restartedContainers: ['app'] })
  expect(previousCheckbox().checked).toBe(true)
  expect(element.textContent).toContain('Showing the previous run')

  const select = [...element.querySelectorAll('select')].find((s) => s.value === 'app')!
  await act(async () => {
    select.value = 'sidecar'
    select.dispatchEvent(new Event('change', { bubbles: true }))
  })

  expect(previousCheckbox().checked).toBe(false)
  expect(element.textContent).not.toContain('Showing the previous run')
  expect(fetchLogs).toHaveBeenLastCalledWith(expect.objectContaining({ container: 'sidecar', previous: false }))
})

it('falls back to the previous run when a live stream stays connected with zero lines on a restarted container', async () => {
  vi.useFakeTimers()
  try {
    const fetchLogs = vi.fn(async (params: LogsFetchParams) =>
      ({ app: params.previous ? '2026-10-13T10:00:00Z panic: nil pointer' : '' }))
    await renderRestartedViewer(fetchLogs, { autoStream: true, restartedContainers: ['app'] })
    await act(async () => FakeEventSource.last?.emit('connected', {}))
    const stream = FakeEventSource.last
    expect(fetchLogs).not.toHaveBeenCalled()

    await act(async () => { await vi.advanceTimersByTimeAsync(LIVE_EMPTY_FALLBACK_DELAY_MS) })

    expect(fetchLogs).toHaveBeenCalledTimes(1)
    expect(fetchLogs).toHaveBeenCalledWith(expect.objectContaining({ container: 'app', previous: true }))
    expect(stream?.closed).toBe(true)
    expect(previousCheckbox().checked).toBe(true)
    expect(element.textContent).toContain('Showing the previous run — the current run had no output yet (live stream paused).')
    expect(element.textContent).toContain('ERR 1')
  } finally {
    vi.useRealTimers()
  }
})

it('cancels the live-empty fallback timer if a live line arrives in time', async () => {
  vi.useFakeTimers()
  try {
    const fetchLogs = vi.fn(async () => ({ app: '2026-10-13T10:00:00Z older crash' }))
    await renderRestartedViewer(fetchLogs, { autoStream: true, restartedContainers: ['app'] })
    await act(async () => FakeEventSource.last?.emit('connected', {}))
    await act(async () => { await vi.advanceTimersByTimeAsync(LIVE_EMPTY_FALLBACK_DELAY_MS - 200) })
    await act(async () => FakeEventSource.last?.emit('log', { timestamp: '2026-10-14T10:00:00Z', content: 'slow startup line', container: 'app' }))
    await act(async () => { await vi.advanceTimersByTimeAsync(LIVE_EMPTY_FALLBACK_DELAY_MS) })

    expect(fetchLogs).not.toHaveBeenCalled()
    expect(previousCheckbox().checked).toBe(false)
    expect(button('Stop')).toBeTruthy()
  } finally {
    vi.useRealTimers()
  }
})

it('never falls back to previous logs when a stream ends with connection_closed', async () => {
  const fetchLogs = vi.fn(async () => ({ app: '2026-10-13T10:00:00Z wrong cluster crash' }))
  await renderRestartedViewer(fetchLogs, { autoStream: true, restartedContainers: ['app'] })
  await act(async () => FakeEventSource.last?.emit('connected', {}))
  await act(async () => FakeEventSource.last?.emit('end', { reason: 'connection_closed' }))

  expect(fetchLogs).not.toHaveBeenCalled()
  expect(previousCheckbox().checked).toBe(false)
  expect(element.textContent).not.toContain('Showing the previous run')
})

it('Refresh in auto-previous checks current run first and returns to current output once available, keeping the banner even if previous is empty', async () => {
  let currentOutput = ''
  let prevOutput = '2026-10-13T10:00:00Z previous crash'
  const fetchLogs = vi.fn(async (params: LogsFetchParams) =>
    ({ app: params.previous ? prevOutput : currentOutput }))
  await renderRestartedViewer(fetchLogs, { autoStream: false, restartedContainers: ['app'] })
  expect(previousCheckbox().checked).toBe(true)
  expect(element.textContent).toContain('Showing the previous run')

  // First refresh: current is still empty and previous is now empty — banner stays visible so "Show current run" never vanishes.
  prevOutput = ''
  await act(async () => refreshButton().click())
  expect(previousCheckbox().checked).toBe(true)
  expect(element.textContent).toContain('Showing the previous run because the current run has no output.')
  expect(button('Show current run')).toBeTruthy()

  // Second refresh: current run now produces output — viewer returns to current run automatically.
  currentOutput = '2026-10-14T10:05:00Z booted cleanly'
  await act(async () => refreshButton().click())
  expect(previousCheckbox().checked).toBe(false)
  expect(element.textContent).not.toContain('Showing the previous run')
  expect(element.textContent).toContain('OTHER 1')
})

it('surfaces non-cluster-answer errors from previous probe and lets Refresh retry', async () => {
  let failPrev = true
  const fetchLogs = vi.fn(async (params: LogsFetchParams) => {
    if (params.previous) {
      if (failPrev) throw new Error('503 Service Unavailable')
      return { app: '2026-10-13T10:00:00Z recovered crash log' }
    }
    return { app: '' }
  })
  await renderRestartedViewer(fetchLogs, { autoStream: false, restartedContainers: ['app'] })
  expect(element.textContent).toContain('503 Service Unavailable')
  expect(previousCheckbox().checked).toBe(false)

  // Refresh retries the previous probe because the 503 did not poison probeAttemptedKeyRef.
  failPrev = false
  await act(async () => refreshButton().click())
  expect(previousCheckbox().checked).toBe(true)
  expect(element.textContent).toContain('Showing the previous run')
  expect(element.textContent).not.toContain('503 Service Unavailable')
})

it('falls back to previous run in snapshot mode when current run returns logs_unavailable on a restarted container', async () => {
  const unavailable = 'Kubernetes did not return this container\'s logs'
  const fetchLogs = vi.fn(async (params: LogsFetchParams) => {
    if (!params.previous) throw new ApiError(unavailable, { error: unavailable, error_code: 'logs_unavailable' })
    return { app: '2026-10-13T10:00:00Z fatal crash before restart' }
  })
  await renderRestartedViewer(fetchLogs, { autoStream: false, restartedContainers: ['app'] })

  expect(fetchLogs).toHaveBeenCalledTimes(2)
  expect(previousCheckbox().checked).toBe(true)
  expect(element.textContent).toContain('Showing the previous run')
  expect(element.textContent).toContain('ERR 1')
})

it('falls back when restartedContainers arrives after a live stream already ended empty', async () => {
  const fetchLogs = vi.fn(async (params: LogsFetchParams) =>
    ({ app: params.previous ? '2026-10-13T10:00:00Z late metadata crash' : '' }))
  // Stream ends empty before restartedContainers prop has populated and without hasPreviousRun on end.
  await renderRestartedViewer(fetchLogs, { autoStream: true, restartedContainers: [] })
  await act(async () => FakeEventSource.last?.emit('connected', {}))
  await act(async () => FakeEventSource.last?.emit('end', { reason: 'stream ended' }))
  expect(fetchLogs).not.toHaveBeenCalled()

  // Pod status arrives with restartedContainers=['app'].
  await renderRestartedViewer(fetchLogs, { autoStream: true, restartedContainers: ['app'] })
  expect(fetchLogs).toHaveBeenCalledTimes(1)
  expect(fetchLogs).toHaveBeenCalledWith(expect.objectContaining({ container: 'app', previous: true }))
  expect(previousCheckbox().checked).toBe(true)
  expect(element.textContent).toContain('Showing the previous run')
})

it('clears the previous container logs when switching to a restarted container whose previous probe fails', async () => {
  const fetchLogs = vi.fn(async (params: LogsFetchParams): Promise<Record<string, string>> => {
    if (params.container === 'app') return { app: '2026-10-13T10:00:00Z app healthy line' }
    if (params.container === 'sidecar' && !params.previous) return { sidecar: '' }
    throw new Error('503 Service Unavailable')
  })
  await renderRestartedViewer(fetchLogs, { autoStream: false, containers: ['app', 'sidecar'], restartedContainers: ['sidecar'] })
  expect(element.textContent).toContain('OTHER 1')

  const select = [...element.querySelectorAll('select')].find((s) => s.value === 'app')!
  await act(async () => {
    select.value = 'sidecar'
    select.dispatchEvent(new Event('change', { bubbles: true }))
  })

  expect(element.textContent).toContain('503 Service Unavailable')
  expect(element.textContent).not.toContain('OTHER 1')
  expect(element.textContent).not.toContain('Previously loaded logs remain below.')
})

it('clicking Stream from auto-previous dismisses auto-fallback so the new live stream is not undone', async () => {
  vi.useFakeTimers()
  try {
    const fetchLogs = vi.fn(async (params: LogsFetchParams) =>
      ({ app: params.previous ? '2026-10-13T10:00:00Z prior crash' : '' }))
    await renderRestartedViewer(fetchLogs, { autoStream: true, restartedContainers: ['app'] })
    await act(async () => FakeEventSource.last?.emit('connected', {}))
    await act(async () => { await vi.advanceTimersByTimeAsync(LIVE_EMPTY_FALLBACK_DELAY_MS) })
    expect(previousCheckbox().checked).toBe(true)
    expect(fetchLogs).toHaveBeenCalledTimes(1)

    await act(async () => button('Stream').click())
    await act(async () => FakeEventSource.last?.emit('connected', {}))
    await act(async () => { await vi.advanceTimersByTimeAsync(LIVE_EMPTY_FALLBACK_DELAY_MS * 2) })

    expect(fetchLogs).toHaveBeenCalledTimes(1)
    expect(previousCheckbox().checked).toBe(false)
    expect(button('Stop')).toBeTruthy()
  } finally {
    vi.useRealTimers()
  }
})

it('falls back to previous run when a live stream emits logs_unavailable on a restarted container', async () => {
  const unavailable = 'Kubernetes did not return this container\'s logs'
  const fetchLogs = vi.fn(async (params: LogsFetchParams) =>
    ({ app: params.previous ? '2026-10-13T10:00:00Z fatal crash before restart' : '' }))
  await renderRestartedViewer(fetchLogs, { autoStream: true, restartedContainers: ['app'] })
  await act(async () => FakeEventSource.last?.emit('connected', {}))
  await act(async () => FakeEventSource.last?.emit('error', { error: unavailable, error_code: 'logs_unavailable' }))

  expect(fetchLogs).toHaveBeenCalledTimes(1)
  expect(fetchLogs).toHaveBeenCalledWith(expect.objectContaining({ container: 'app', previous: true }))
  expect(previousCheckbox().checked).toBe(true)
  expect(element.textContent).toContain('Showing the previous run')
  expect(element.textContent).not.toContain(unavailable)
  expect(element.textContent).toContain('ERR 1')
})

it('arms the silent live-stream fallback from connected.hasPreviousRun even when restartedContainers is omitted (Dock)', async () => {
  vi.useFakeTimers()
  try {
    const fetchLogs = vi.fn(async (params: LogsFetchParams) =>
      ({ app: params.previous ? '2026-10-13T10:00:00Z dock previous crash' : '' }))
    await renderRestartedViewer(fetchLogs, { autoStream: true, restartedContainers: [] })
    await act(async () => FakeEventSource.last?.emit('connected', { hasPreviousRun: true }))
    await act(async () => { await vi.advanceTimersByTimeAsync(LIVE_EMPTY_FALLBACK_DELAY_MS) })

    expect(fetchLogs).toHaveBeenCalledTimes(1)
    expect(previousCheckbox().checked).toBe(true)
    expect(element.textContent).toContain('Showing the previous run')
  } finally {
    vi.useRealTimers()
  }
})

it('reuses an in-flight live probe on concurrent EOF and suppresses fallback on podReplaced', async () => {
  vi.useFakeTimers()
  try {
    let resolveProbe: (val: Record<string, string>) => void = () => {}
    const fetchLogs = vi.fn(() => new Promise<Record<string, string>>((r) => { resolveProbe = r }))
    await renderRestartedViewer(fetchLogs, { autoStream: true, restartedContainers: ['app'] })
    await act(async () => FakeEventSource.last?.emit('connected', { hasPreviousRun: true }))
    await act(async () => { await vi.advanceTimersByTimeAsync(LIVE_EMPTY_FALLBACK_DELAY_MS) })
    expect(fetchLogs).toHaveBeenCalledTimes(1)

    // EOF arrives while the live probe is still in flight — must NOT fire a 2nd request.
    await act(async () => FakeEventSource.last?.emit('end', { reason: 'stream ended', hasPreviousRun: true }))
    expect(fetchLogs).toHaveBeenCalledTimes(1)

    await act(async () => resolveProbe({ app: '2026-10-13T10:00:00Z reused probe crash' }))
    expect(previousCheckbox().checked).toBe(true)
    expect(element.textContent).toContain('Showing the previous run')
  } finally {
    vi.useRealTimers()
  }

  // Separate check: podReplaced suppresses fallback even when restartedContainers is populated.
  const fetchLogs2 = vi.fn(async () => ({ app: '2026-10-13T10:00:00Z wrong pod crash' }))
  await act(async () =>
    root.render(
      <ToastProvider>
        <LogsViewer
          namespace="default"
          podName="replaced-0"
          containers={['app']}
          restartedContainers={['app']}
          fetchLogs={fetchLogs2}
          createStream={() => new EventSource('/pods/default/replaced-0/logs/stream')}
          autoStream
        />
      </ToastProvider>,
    ),
  )
  await act(async () => FakeEventSource.last?.emit('connected', {}))
  await act(async () => FakeEventSource.last?.emit('end', { reason: 'stream ended', podReplaced: true }))
  expect(fetchLogs2).not.toHaveBeenCalled()
  expect(previousCheckbox().checked).toBe(false)
})

it('does not attach a restarted stream EOF to a stale in-flight live probe from an earlier stream', async () => {
  vi.useFakeTimers()
  try {
    const resolvers: Array<(val: Record<string, string>) => void> = []
    const fetchLogs = vi.fn(() => new Promise<Record<string, string>>((r) => { resolvers.push(r) }))
    await renderRestartedViewer(fetchLogs, { autoStream: true, restartedContainers: ['app'] })
    await act(async () => FakeEventSource.last?.emit('connected', { hasPreviousRun: true }))
    await act(async () => { await vi.advanceTimersByTimeAsync(LIVE_EMPTY_FALLBACK_DELAY_MS) })
    expect(fetchLogs).toHaveBeenCalledTimes(1)

    // Stop and restart stream while probe #1 is still pending.
    await act(async () => button('Stop').click())
    await act(async () => button('Stream').click())
    await act(async () => FakeEventSource.last?.emit('connected', { hasPreviousRun: true }))
    await act(async () => FakeEventSource.last?.emit('end', { reason: 'stream ended', hasPreviousRun: true }))

    // New stream EOF must start probe #2 rather than promoting stale probe #1.
    expect(fetchLogs).toHaveBeenCalledTimes(2)
    await act(async () => resolvers[0]({ app: '2026-10-13T10:00:00Z stale probe' }))
    expect(previousCheckbox().checked).toBe(false)
    await act(async () => resolvers[1]({ app: '2026-10-13T10:01:00Z fresh probe crash' }))
    expect(previousCheckbox().checked).toBe(true)
    expect(element.textContent).toContain('Showing the previous run because the current run has no output.')
  } finally {
    vi.useRealTimers()
  }
})

it('Dock Refresh retries previous-run fallback after a 503 using server-sent hasPreviousRun', async () => {
  let failPrev = true
  const fetchLogs = vi.fn(async (params: LogsFetchParams) => {
    if (params.previous) {
      if (failPrev) throw new Error('503 Service Unavailable')
      return { app: '2026-10-13T10:00:00Z dock recovered crash' }
    }
    return { app: '' }
  })
  // Omit restartedContainers (Dock mode); server sends hasPreviousRun on end.
  await renderRestartedViewer(fetchLogs, { autoStream: true, restartedContainers: [] })
  await act(async () => FakeEventSource.last?.emit('connected', {}))
  await act(async () => FakeEventSource.last?.emit('end', { reason: 'stream ended', hasPreviousRun: true }))
  expect(element.textContent).toContain('503 Service Unavailable')
  expect(previousCheckbox().checked).toBe(false)

  failPrev = false
  await act(async () => refreshButton().click())
  expect(previousCheckbox().checked).toBe(true)
  expect(element.textContent).toContain('Showing the previous run because the current run has no output.')
})

it('handles podReplaced and late restartedContainers on live logs_unavailable errors', async () => {
  const unavailable = 'Kubernetes did not return this container\'s logs'
  // podReplaced on logs_unavailable suppresses fallback even with restartedContainers set.
  const fetchLogs1 = vi.fn(async () => ({ app: '2026-10-13T10:00:00Z wrong pod crash' }))
  await renderRestartedViewer(fetchLogs1, { autoStream: true, restartedContainers: ['app'] })
  await act(async () => FakeEventSource.last?.emit('connected', {}))
  await act(async () => FakeEventSource.last?.emit('error', { error: unavailable, error_code: 'logs_unavailable', podReplaced: true }))
  expect(fetchLogs1).not.toHaveBeenCalled()
  expect(previousCheckbox().checked).toBe(false)

  // Late restartedContainers arriving after logs_unavailable triggers fallback.
  const fetchLogs2 = vi.fn(async (params: LogsFetchParams) =>
    ({ app: params.previous ? '2026-10-13T10:00:00Z late metadata after unavailable' : '' }))
  const createLateStream = () => new EventSource('/pods/default/late-unavail-0/logs/stream')
  await act(async () =>
    root.render(
      <ToastProvider>
        <LogsViewer
          namespace="default"
          podName="late-unavail-0"
          containers={['app']}
          restartedContainers={[]}
          fetchLogs={fetchLogs2}
          createStream={createLateStream}
          autoStream
        />
      </ToastProvider>,
    ),
  )
  await act(async () => FakeEventSource.last?.emit('connected', {}))
  await act(async () => FakeEventSource.last?.emit('error', { error: unavailable, error_code: 'logs_unavailable' }))
  expect(fetchLogs2).not.toHaveBeenCalled()

  await act(async () =>
    root.render(
      <ToastProvider>
        <LogsViewer
          namespace="default"
          podName="late-unavail-0"
          containers={['app']}
          restartedContainers={['app']}
          fetchLogs={fetchLogs2}
          createStream={createLateStream}
          autoStream
        />
      </ToastProvider>,
    ),
  )
  expect(fetchLogs2).toHaveBeenCalledTimes(1)
  expect(previousCheckbox().checked).toBe(true)
  expect(element.textContent).toContain('Showing the previous run because the current run has no output.')
})

it('processes podReplaced and hasPreviousRun on EOF even after the stream emitted lines (Dock)', async () => {
  // Case 1: stream emits a line, then podReplaced on EOF clears the earlier connected hint so Refresh does NOT probe previous.
  const fetchLogs1 = vi.fn(async () => ({ app: '' }))
  await renderRestartedViewer(fetchLogs1, { autoStream: true, restartedContainers: [] })
  await act(async () => FakeEventSource.last?.emit('connected', { hasPreviousRun: true }))
  await act(async () => FakeEventSource.last?.emit('log', { timestamp: '2026-10-14T10:00:00Z', content: 'old pod line', container: 'app' }))
  await act(async () => FakeEventSource.last?.emit('end', { reason: 'stream ended', podReplaced: true }))

  await act(async () => refreshButton().click())
  expect(fetchLogs1).toHaveBeenCalledTimes(1)
  expect(fetchLogs1).toHaveBeenCalledWith(expect.objectContaining({ previous: false }))
  expect(previousCheckbox().checked).toBe(false)

  // Case 2: stream emits a line, then EOF first reports hasPreviousRun: true so a subsequent empty Refresh probes previous.
  const fetchLogs2 = vi.fn(async (params: LogsFetchParams) =>
    ({ app: params.previous ? '2026-10-13T10:00:00Z crashed after output' : '' }))
  await act(async () =>
    root.render(
      <ToastProvider>
        <LogsViewer
          namespace="default"
          podName="eof-hint-0"
          containers={['app']}
          restartedContainers={[]}
          fetchLogs={fetchLogs2}
          createStream={() => new EventSource('/pods/default/eof-hint-0/logs/stream')}
          autoStream
        />
      </ToastProvider>,
    ),
  )
  await act(async () => FakeEventSource.last?.emit('connected', {}))
  await act(async () => FakeEventSource.last?.emit('log', { timestamp: '2026-10-14T10:00:00Z', content: 'short line', container: 'app' }))
  await act(async () => FakeEventSource.last?.emit('end', { reason: 'stream ended', hasPreviousRun: true }))

  await act(async () => refreshButton().click())
  expect(fetchLogs2).toHaveBeenCalledTimes(2)
  expect(fetchLogs2).toHaveBeenLastCalledWith(expect.objectContaining({ previous: true }))
  expect(previousCheckbox().checked).toBe(true)
  expect(element.textContent).toContain('Showing the previous run because the current run has no output.')
})

function pickRange(value: string) {
  const selects = element.querySelectorAll<HTMLSelectElement>('select')
  const range = selects[selects.length - 1]
  if (!range) throw new Error('range select not rendered')
  range.value = value
  range.dispatchEvent(new Event('change', { bubbles: true }))
}

it('changing the range while live reopens the stream once with that range, keeps the container, and loads a snapshot after Stop', async () => {
  const fetchLogs = vi.fn(async () => ({ sidecar: '' }))
  const createStream = vi.fn(() => new EventSource('/pods/default/web-0/logs/stream'))
  await act(async () =>
    root.render(
      <ToastProvider>
        <LogsViewer namespace="default" podName="web-0" containers={['app', 'sidecar']} initialContainer="sidecar" fetchLogs={fetchLogs} createStream={createStream} autoStream />
      </ToastProvider>,
    ),
  )
  await act(async () => FakeEventSource.last?.emit('connected', {}))
  expect(createStream).toHaveBeenCalledTimes(1)
  expect(createStream).toHaveBeenLastCalledWith({ container: 'sidecar', tailLines: 500, sinceSeconds: undefined })

  const first = FakeEventSource.last
  await act(async () => pickRange('5000'))
  expect(first?.closed).toBe(true)
  expect(createStream).toHaveBeenCalledTimes(2)
  expect(createStream).toHaveBeenLastCalledWith({ container: 'sidecar', tailLines: 5000, sinceSeconds: undefined })
  expect(fetchLogs).not.toHaveBeenCalled()
  expect(button('Stop')).toBeTruthy()

  await act(async () => FakeEventSource.last?.emit('connected', {}))
  await act(async () => FakeEventSource.last?.emit('log', { timestamp: '2026-10-20T10:00:00Z', content: 'pause target', container: 'sidecar' }))
  await nextFrame()
  // Pause following by scrolling up, then prove changing the range resumes following.
  const scrollerHost = element.querySelector<HTMLElement>('[tabindex="0"]')
  if (!scrollerHost) throw new Error('log viewport not rendered')
  await act(async () => scrollerHost.dispatchEvent(new WheelEvent('wheel', { deltaY: -100, bubbles: true })))
  expect(element.querySelector('button[aria-label="Scroll to bottom"]')).not.toBeNull()

  await act(async () => pickRange('since:300'))
  expect(createStream).toHaveBeenCalledTimes(3)
  expect(createStream).toHaveBeenLastCalledWith({ container: 'sidecar', tailLines: 5000, sinceSeconds: 300 })
  expect(fetchLogs).not.toHaveBeenCalled()
  await act(async () => FakeEventSource.last?.emit('connected', {}))
  await act(async () => FakeEventSource.last?.emit('log', { timestamp: '2026-10-20T10:00:01Z', content: 'resumed line', container: 'sidecar' }))
  await nextFrame()
  expect(element.querySelector('button[aria-label="Scroll to bottom"]')).toBeNull()
  expect(element.textContent).toContain('OTHER 1')

  await act(async () => button('Stop').click())
  await act(async () => pickRange('1000'))
  expect(createStream).toHaveBeenCalledTimes(3)
  expect(fetchLogs).toHaveBeenCalledTimes(1)
  expect(fetchLogs).toHaveBeenLastCalledWith({ container: 'sidecar', tailLines: 1000, sinceSeconds: undefined, previous: false })

  await act(async () => button('Stream').click())
  expect(createStream).toHaveBeenCalledTimes(4)
  expect(createStream).toHaveBeenLastCalledWith({ container: 'sidecar', tailLines: 1000, sinceSeconds: undefined })
})

it('changing the range while a manually started stream is live reopens it once without a snapshot', async () => {
  const fetchLogs = vi.fn(async () => ({ app: '' }))
  const createStream = vi.fn(() => new EventSource('/pods/default/web-0/logs/stream'))
  await act(async () =>
    root.render(
      <ToastProvider>
        <LogsViewer namespace="default" podName="web-0" containers={['app']} fetchLogs={fetchLogs} createStream={createStream} />
      </ToastProvider>,
    ),
  )
  expect(fetchLogs).toHaveBeenCalledTimes(1)
  await act(async () => button('Stream').click())
  await act(async () => FakeEventSource.last?.emit('connected', {}))

  await act(async () => pickRange('since:60'))
  expect(createStream).toHaveBeenCalledTimes(2)
  expect(createStream).toHaveBeenLastCalledWith({ container: 'app', tailLines: 5000, sinceSeconds: 60 })
  expect(fetchLogs).toHaveBeenCalledTimes(1)
  expect(button('Stop')).toBeTruthy()
})

it('notes when a time range hits the 5,000-line cap in snapshots and clears it on a new load, never for line counts', async () => {
  const makeLines = (n: number) => Array.from({ length: n }, (_, i) => `2026-10-20T10:00:00Z line ${i}`).join('\n')
  let count = 5000
  const fetchLogs = vi.fn(async () => ({ app: makeLines(count) }))
  await renderViewer(fetchLogs)
  expect(element.textContent).not.toContain('Older lines may be missing')

  await act(async () => pickRange('5000'))
  expect(fetchLogs).toHaveBeenLastCalledWith({ container: 'app', tailLines: 5000, sinceSeconds: undefined, previous: false })
  expect(element.textContent).not.toContain('Older lines may be missing')

  await act(async () => pickRange('since:3600'))
  expect(fetchLogs).toHaveBeenLastCalledWith({ container: 'app', tailLines: 5000, sinceSeconds: 3600, previous: false })
  expect(element.textContent).toContain('Loaded up to 5,000 lines. Older lines may be missing.')

  count = 4999
  await act(async () => pickRange('since:300'))
  expect(element.textContent).not.toContain('Older lines may be missing')
})

it('notes a live time-range cap from replayed timestamps even on a slow connection, ignoring unreadable and post-open lines', async () => {
  vi.useFakeTimers()
  try {
    vi.setSystemTime(new Date('2026-10-20T10:00:00Z'))
    await renderViewer(async () => ({ app: '' }), true)
    await act(async () => FakeEventSource.last?.emit('connected', {}))
    await act(async () => pickRange('since:3600'))
    await act(async () => FakeEventSource.last?.emit('connected', {}))
    // Slow connection: replay takes a full minute to arrive, but line timestamps are <= openedAt + 5s.
    await act(async () => { await vi.advanceTimersByTimeAsync(60_000) })
    await act(async () => {
      for (let i = 0; i < 5000; i++) {
        FakeEventSource.last?.emit('log', { timestamp: '2026-10-20T10:00:04Z', content: `replayed ${i}`, container: 'app' })
      }
    })
    expect(element.textContent).toContain('Loaded up to 5,000 lines. Older lines may be missing.')

    // Switching range clears the notice; lines without readable timestamps or stamped after openedAt + 5s do not count.
    vi.setSystemTime(new Date('2026-10-20T10:05:00Z'))
    await act(async () => pickRange('since:1800'))
    expect(element.textContent).not.toContain('Older lines may be missing')
    await act(async () => FakeEventSource.last?.emit('connected', {}))
    await act(async () => {
      for (let i = 0; i < 5000; i++) {
        FakeEventSource.last?.emit('log', { timestamp: i % 2 === 0 ? '' : 'not-a-timestamp', content: `bad ts ${i}`, container: 'app' })
        FakeEventSource.last?.emit('log', { timestamp: '2026-10-20T10:05:06Z', content: `live ${i}`, container: 'app' })
      }
    })
    expect(element.textContent).not.toContain('Older lines may be missing')
  } finally {
    vi.useRealTimers()
  }
})

it('reopens or falls back to a snapshot when createStream changes on the same pod', async () => {
  const fetchA = vi.fn(async () => ({ app: '2026-10-20T10:00:00Z snap a' }))
  const fetchB = vi.fn(async () => ({ app: '2026-10-20T10:00:00Z snap b' }))
  const streamA = vi.fn(() => new EventSource('/a'))
  const streamB = vi.fn(() => new EventSource('/b'))
  await act(async () => root.render(<ToastProvider><LogsViewer namespace="default" podName="web-0" containers={['app']} fetchLogs={fetchA} createStream={streamA} autoStream /></ToastProvider>))
  const first = FakeEventSource.last
  await act(async () => root.render(<ToastProvider><LogsViewer namespace="default" podName="web-0" containers={['app']} fetchLogs={fetchB} createStream={streamB} autoStream /></ToastProvider>))
  expect(first?.closed).toBe(true)
  expect([streamA.mock.calls.length, streamB.mock.calls.length]).toEqual([1, 1])
  expect(fetchB).not.toHaveBeenCalled()

  // With autoStream off, a manually started stream stops on target change and B's snapshot loads.
  const streamC = vi.fn(() => new EventSource('/c'))
  const streamD = vi.fn(() => new EventSource('/d'))
  const fetchC = vi.fn(async () => ({ app: '' }))
  const fetchD = vi.fn(async () => ({ app: '2026-10-20T10:00:00Z snap d' }))
  await act(async () => root.render(<ToastProvider><LogsViewer namespace="default" podName="web-1" containers={['app']} fetchLogs={fetchC} createStream={streamC} /></ToastProvider>))
  await act(async () => button('Stream').click())
  const manual = FakeEventSource.last
  await act(async () => root.render(<ToastProvider><LogsViewer namespace="default" podName="web-1" containers={['app']} fetchLogs={fetchD} createStream={streamD} /></ToastProvider>))
  expect(manual?.closed).toBe(true)
  expect(streamD).not.toHaveBeenCalled()
  expect(fetchD).toHaveBeenCalledTimes(1)
  expect(element.textContent).toContain('OTHER 1')
})

it('re-arms auto-stream after a resource leaves auto-stream and comes back following an ended stream', async () => {
  const fetchLogs = vi.fn(async () => ({ app: '' }))
  const createStream = vi.fn(() => new EventSource('/pods/default/job-0/logs/stream'))
  const render = (autoStream: boolean) => act(async () => root.render(
    <ToastProvider>
      <LogsViewer namespace="default" podName="job-0" containers={['app']} fetchLogs={fetchLogs} createStream={createStream} autoStream={autoStream} />
    </ToastProvider>,
  ))
  await render(true)
  await act(async () => FakeEventSource.last?.emit('connected', {}))
  await act(async () => FakeEventSource.last?.emit('end', {}))
  expect(createStream).toHaveBeenCalledTimes(1)

  await render(false)
  await render(true)
  expect(createStream).toHaveBeenCalledTimes(2)
})

it('does not fall back to the previous run when a time range is empty on a restarted container, while line counts still do', async () => {
  vi.useFakeTimers()
  try {
    const fetchLogs = vi.fn(async (params: LogsFetchParams) =>
      ({ app: params.previous ? '2026-10-13T10:00:00Z prior crash' : '' }))
    await renderRestartedViewer(fetchLogs, { autoStream: true, restartedContainers: ['app'] })
    await act(async () => FakeEventSource.last?.emit('connected', {}))
    await act(async () => FakeEventSource.last?.emit('log', { timestamp: '2026-10-14T10:00:00Z', content: 'old startup line', container: 'app' }))

    // Switch to a short time range on the quiet restarted container while live.
    await act(async () => pickRange('since:60'))
    await act(async () => FakeEventSource.last?.emit('connected', {}))
    await act(async () => { await vi.advanceTimersByTimeAsync(LIVE_EMPTY_FALLBACK_DELAY_MS * 2) })
    expect(fetchLogs).not.toHaveBeenCalled()
    expect(previousCheckbox().checked).toBe(false)
    expect(button('Stop')).toBeTruthy()

    // Switching back to a line count while live on an empty restarted container still falls back.
    await act(async () => pickRange('500'))
    await act(async () => FakeEventSource.last?.emit('connected', {}))
    await act(async () => { await vi.advanceTimersByTimeAsync(LIVE_EMPTY_FALLBACK_DELAY_MS) })
    expect(fetchLogs).toHaveBeenCalledTimes(1)
    expect(fetchLogs).toHaveBeenCalledWith(expect.objectContaining({ container: 'app', previous: true }))
    expect(previousCheckbox().checked).toBe(true)

    // Even if a time-range stream ends empty with hasPreviousRun, do not jump to the previous run.
    const fetchLogs2 = vi.fn(async (params: LogsFetchParams) =>
      ({ app: params.previous ? '2026-10-13T10:00:00Z prior crash' : '' }))
    await act(async () =>
      root.render(
        <ToastProvider>
          <LogsViewer
            namespace="default"
            podName="crash-1"
            containers={['app']}
            restartedContainers={['app']}
            fetchLogs={fetchLogs2}
            createStream={() => new EventSource('/pods/default/crash-1/logs/stream')}
            autoStream
          />
        </ToastProvider>,
      ),
    )
    await act(async () => pickRange('since:60'))
    await act(async () => FakeEventSource.last?.emit('connected', {}))
    await act(async () => FakeEventSource.last?.emit('end', { reason: 'stream ended', hasPreviousRun: true }))
    expect(fetchLogs2).not.toHaveBeenCalled()
    expect(previousCheckbox().checked).toBe(false)
  } finally {
    vi.useRealTimers()
  }
})

it('opens on Stream, not Stop, when the Pod does not stream by default', () => {
  const html = renderToStaticMarkup(<ToastProvider><LogsViewer namespace="default" podName="web-0" containers={['app']} fetchLogs={async () => ({ app: '' })} createStream={() => new EventSource('/stream')} /></ToastProvider>)
  expect(html).toContain('>Stream<')
  expect(html).not.toContain('>Stop<')
})

it('ignores events from the stream a range change replaced, and keeps one stream open in Strict Mode', async () => {
  const streams: FakeEventSource[] = []
  const createStream = (params: LogsFetchParams) => {
    const stream = new FakeEventSource(`/stream?tailLines=${params.tailLines}`)
    streams.push(stream)
    return stream as unknown as EventSource
  }
  const open = () => streams.filter(stream => !stream.closed)
  const fetchLogs = async () => ({ app: '' })
  const element = document.createElement('div'); const strictRoot = createRoot(element)
  await act(async () => strictRoot.render(<StrictMode><ToastProvider><LogsViewer namespace="default" podName="web-0" containers={['app']} fetchLogs={fetchLogs} createStream={createStream} autoStream /></ToastProvider></StrictMode>))
  expect(open()).toHaveLength(1)
  const replaced = open()[0]
  await act(async () => replaced.emit('connected', { container: 'app' }))
  await act(async () => {
    const select = element.querySelector<HTMLSelectElement>('select')!
    select.value = '1000'
    select.dispatchEvent(new Event('change', { bubbles: true }))
  })
  expect(open().map(stream => stream.url)).toEqual(['/stream?tailLines=1000'])
  await act(async () => open()[0].emit('connected', { container: 'app' }))
  await act(async () => open()[0].emit('log', { container: 'app', timestamp: '2026-10-20T10:00:00Z', content: 'current' }))
  await act(async () => {
    replaced.emit('log', { container: 'app', timestamp: '2026-10-20T10:00:00Z', content: 'late' })
    replaced.emit('end', {})
    replaced.dispatchEvent(new Event('error'))
  })
  await act(async () => { await new Promise(resolve => setTimeout(resolve, 30)) })
  expect(element.textContent).toContain('OTHER 1')
  expect([...element.querySelectorAll('button')].some(button => button.textContent?.trim() === 'Stop')).toBe(true)
  expect(open()).toHaveLength(1)
  await act(async () => strictRoot.unmount())
  expect(open()).toHaveLength(0)
})
