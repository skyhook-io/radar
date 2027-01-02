// @vitest-environment jsdom
import { act, createRef, useEffect, useImperativeHandle } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { useEventSource } from './useEventSource'
import type { ViewMode } from '../types'

class TestStream extends EventTarget {
  static opened: TestStream[] = []
  onopen?: () => void
  onerror?: () => void
  close = vi.fn()
  params: URLSearchParams
  constructor(url: string) {
    super()
    this.params = new URL(url, 'http://radar.test').searchParams
    TestStream.opened.push(this)
  }
  send(type: string, data: unknown) {
    this.dispatchEvent(new MessageEvent(type, { data: JSON.stringify(data) }))
  }
}

let root: Root
const hook = createRef<ReturnType<typeof useEventSource>>()
const changed = vi.fn()
const complete = vi.fn()
const eventReceived = vi.fn()
const connectionState = vi.fn()
const deferredReady = vi.fn()
const onRender = vi.fn()
function Probe({ wantsTopology = true, viewMode = 'resources' as ViewMode, filter = undefined as string[] | undefined }) {
  useEffect(() => {
    onRender()
  })
  const result = useEventSource(viewMode, { onContextChanged: changed, onContextSwitchComplete: complete, onK8sEvent: eventReceived, onConnectionStateChange: connectionState, onDeferredReady: deferredReady }, filter, false, wantsTopology)
  useImperativeHandle(hook, () => result, [result])
  return null
}
const render = (props: Parameters<typeof Probe>[0]) => act(() => root.render(<Probe {...props} />))

beforeEach(() => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  vi.stubGlobal('EventSource', TestStream)
  TestStream.opened = []
  vi.clearAllMocks()
  root = createRoot(document.createElement('div'))
  render({})
})
afterEach(() => {
  act(() => root.unmount())
  vi.unstubAllGlobals()
})

test('polling a completed switch discards old queued frames until the new stream delivers topology', () => {
  const old = TestStream.opened[0]
  act(() => old.send('topology', { nodes: [{ id: 'source' }] }))
  expect(hook.current!.topology?.nodes[0].id).toBe('source')
  act(() => old.send('topology', { nodes: [{ id: 'pending-source' }] }))
  act(() => hook.current!.applyContextChange('target', 'op'))
  expect(old.close).toHaveBeenCalledOnce()
  const fresh = TestStream.opened[1]
  act(() => {
    old.onopen?.()
    old.onerror?.()
    old.send('k8s_event', { name: 'source-event' })
    old.send('topology', { nodes: [{ id: 'queued-source' }] })
    old.send('context_changed', { context: 'target', switchId: 'op' })
  })
  expect(hook.current!.connecting).toBe(true)
  expect(hook.current!.topology).toBeNull()
  expect(eventReceived).not.toHaveBeenCalled()
  expect(complete).not.toHaveBeenCalled()
  act(() => {
    fresh.send('context_changed', { context: 'target', switchId: 'op' })
    fresh.send('topology', { nodes: [{ id: 'target' }] })
  })
  expect(changed).toHaveBeenCalledOnce()
  expect(complete).toHaveBeenCalledOnce()
  expect(hook.current!.topology?.nodes[0].id).toBe('target')
})

test('an ordered stream completion keeps its target topology when the matching poll arrives', () => {
  const stream = TestStream.opened[0]
  act(() => {
    stream.send('context_changed', { context: 'target', switchId: 'op' })
    stream.send('topology', { nodes: [{ id: 'target' }] })
    hook.current!.applyContextChange('target', 'op')
  })
  expect(TestStream.opened).toHaveLength(1)
  expect(changed).toHaveBeenCalledOnce()
  expect(complete).toHaveBeenCalledOnce()
  expect(hook.current!.topology?.nodes[0].id).toBe('target')
})

test('a tab asks for topology frames, and the view that shapes them, only while it draws the graph', () => {
  expect(TestStream.opened[0].params.get('topology')).toBe('1')
  render({ wantsTopology: false, viewMode: 'fleet' })
  const off = TestStream.opened[1]
  expect(off.params.has('topology')).toBe(false)
  expect(off.params.has('view')).toBe(false)
  render({ wantsTopology: true, viewMode: 'fleet' })
  const on = TestStream.opened[2]
  expect(on.params.get('topology')).toBe('1')
  expect(on.params.get('view')).toBe('fleet')
})

test('status comes from topology_status, and its arrival ends a switch wait', () => {
  render({ wantsTopology: false })
  act(() => hook.current!.applyContextChange('target', 'op'))
  expect(hook.current!.topologyStatus).toBeNull()
  const stream = TestStream.opened.at(-1)!
  act(() => stream.send('topology_status', { requiresNamespaceFilter: true, crdDiscoveryStatus: 'discovering' }))
  expect(complete).toHaveBeenCalledOnce()
  expect(hook.current!.topologyStatus).toEqual({ requiresNamespaceFilter: true, crdDiscoveryStatus: 'discovering' })
  expect(hook.current!.topology).toBeNull()
})

test('an older Radar that sends every tab the graph feeds status and switch completion, not the graph', () => {
  render({ wantsTopology: false })
  act(() => hook.current!.applyContextChange('target', 'op'))
  const stream = TestStream.opened.at(-1)!
  act(() => stream.send('topology', { nodes: [{ id: 'unwanted' }], edges: [], requiresNamespaceFilter: true, crdDiscoveryStatus: 'ready' }))
  expect(complete).toHaveBeenCalledOnce()
  expect(hook.current!.topology).toBeNull()
  expect(hook.current!.topologyStatus).toEqual({ requiresNamespaceFilter: true, crdDiscoveryStatus: 'ready' })
})

test('new parameters hand over: the old stream delivers until the new one starts, which is not a reconnect', () => {
  const old = TestStream.opened[0]
  act(() => old.send('connection_state', { state: 'connected', context: 'c' }))
  expect(connectionState).toHaveBeenLastCalledWith({ state: 'connected', context: 'c' }, { handover: false })
  render({ wantsTopology: false })
  const next = TestStream.opened[1]
  expect(old.close).not.toHaveBeenCalled()
  act(() => old.send('k8s_event', { name: 'during-handover' }))
  expect(eventReceived).toHaveBeenCalledOnce()
  act(() => next.send('connection_state', { state: 'connected', context: 'c' }))
  expect(connectionState).toHaveBeenLastCalledWith({ state: 'connected', context: 'c' }, { handover: true })
  expect(hook.current!.connected).toBe(true)
})

// Old stream live, new parameters, new stream promoted: the old one drains.
function handOver() {
  const old = TestStream.opened.at(-1)!
  act(() => old.send('connection_state', { state: 'connected', context: 'c' }))
  render({ wantsTopology: false })
  const next = TestStream.opened.at(-1)!
  act(() => next.send('connection_state', { state: 'connected', context: 'c' }))
  return { old, next }
}

test('a change the old stream had queued before the new one subscribed still arrives; it closes once the new one reads', () => {
  vi.useFakeTimers()
  try {
    const { old, next } = handOver()
    act(() => old.send('k8s_event', { name: 'queued-behind-a-large-frame' }))
    expect(eventReceived).toHaveBeenCalledOnce()
    act(() => old.send('topology_status', { requiresNamespaceFilter: true }))
    expect(hook.current!.topologyStatus?.requiresNamespaceFilter).not.toBe(true)
    act(() => vi.advanceTimersByTime(3000))
    // Still building its first frame: not yet reading its own changes.
    expect(old.close).not.toHaveBeenCalled()
    act(() => next.send('topology_status', { requiresNamespaceFilter: false }))
    expect(old.close).toHaveBeenCalledOnce()
    act(() => old.send('k8s_event', { name: 'after-close' }))
    expect(eventReceived).toHaveBeenCalledOnce()
    // This server did not advertise a barrier, so the legacy close reconciles.
    expect(connectionState).toHaveBeenLastCalledWith({ state: 'connected', context: 'c' }, { handover: false })
  } finally {
    vi.useRealTimers()
  }
})

test('a drain whose new stream never starts reading ends as a reconnect', () => {
  vi.useFakeTimers()
  try {
    const { old } = handOver()
    act(() => vi.advanceTimersByTime(30_000))
    expect(old.close).toHaveBeenCalledOnce()
    expect(connectionState).toHaveBeenLastCalledWith({ state: 'connected', context: 'c' }, { handover: false })
  } finally {
    vi.useRealTimers()
  }
})

test('an old stream that fails while draining ends as a reconnect', () => {
  const { old } = handOver()
  act(() => old.onerror?.())
  expect(old.close).toHaveBeenCalled()
  expect(connectionState).toHaveBeenLastCalledWith({ state: 'connected', context: 'c' }, { handover: false })
})

test('a second handover while the first still drains is not a handover', () => {
  const { old, next } = handOver()
  render({ wantsTopology: true })
  const third = TestStream.opened.at(-1)!
  act(() => third.send('connection_state', { state: 'connected', context: 'c' }))
  expect(old.close).toHaveBeenCalled()
  expect(next.close).toHaveBeenCalled()
  expect(connectionState).toHaveBeenLastCalledWith({ state: 'connected', context: 'c' }, { handover: false })
})

test('deferred readiness counts from a draining stream', () => {
  const { old } = handOver()
  act(() => old.send('deferred_ready', {}))
  expect(deferredReady).toHaveBeenCalledOnce()
})

test('a namespace filter change reconnects instead of handing over', () => {
  const old = TestStream.opened[0]
  act(() => old.send('connection_state', { state: 'connected', context: 'c' }))
  render({ filter: ['shop'] })
  expect(old.close).toHaveBeenCalled()
  const next = TestStream.opened.at(-1)!
  expect(next.params.get('namespaces')).toBe('shop')
  act(() => next.send('connection_state', { state: 'connected', context: 'c' }))
  expect(connectionState).toHaveBeenLastCalledWith({ state: 'connected', context: 'c' }, { handover: false })
})

test('a cluster switch that reaches only the draining stream reconnects', () => {
  const old = TestStream.opened[0]
  act(() => old.send('connection_state', { state: 'connected', context: 'c' }))
  render({ wantsTopology: false })
  const next = TestStream.opened[1]
  act(() => next.send('connection_state', { state: 'connected', context: 'c' }))
  act(() => old.send('context_changed', { context: 'target', switchId: 'op' }))
  expect(changed).toHaveBeenCalledOnce()
  expect(next.close).toHaveBeenCalled()
  expect(old.close).toHaveBeenCalled()
  expect(TestStream.opened).toHaveLength(3)
})

test('a handover stream that fails before delivering falls back to a hard reconnect', () => {
  vi.useFakeTimers()
  try {
    const old = TestStream.opened[0]
    act(() => old.send('connection_state', { state: 'connected', context: 'c' }))
    render({ wantsTopology: false })
    const next = TestStream.opened[1]
    act(() => next.onerror?.())
    expect(next.close).toHaveBeenCalled()
    expect(old.close).toHaveBeenCalled()
    expect(hook.current!.connected).toBe(false)
    act(() => vi.advanceTimersByTime(3000))
    const retry = TestStream.opened[2]
    expect(retry.params.has('topology')).toBe(false)
  } finally {
    vi.useRealTimers()
  }
})

test('a stream that dropped is not handed over: a parameter change during backoff reconnects at once, as a reconnect', () => {
  vi.useFakeTimers()
  try {
    const old = TestStream.opened[0]
    act(() => old.send('connection_state', { state: 'connected', context: 'c' }))
    act(() => old.onerror?.())
    render({ wantsTopology: false })
    const next = TestStream.opened[1]
    act(() => next.send('connection_state', { state: 'connected', context: 'c' }))
    expect(connectionState).toHaveBeenLastCalledWith({ state: 'connected', context: 'c' }, { handover: false })
    act(() => vi.advanceTimersByTime(30_000))
    expect(TestStream.opened).toHaveLength(2)
  } finally {
    vi.useRealTimers()
  }
})

test('a handover whose old stream dropped first is not reported as one', () => {
  const old = TestStream.opened[0]
  act(() => old.send('connection_state', { state: 'connected', context: 'c' }))
  render({ wantsTopology: false })
  const next = TestStream.opened[1]
  act(() => old.onerror?.())
  act(() => next.send('connection_state', { state: 'connected', context: 'c' }))
  expect(connectionState).toHaveBeenLastCalledWith({ state: 'connected', context: 'c' }, { handover: false })
})

test('a cluster switch during a handover drops the new stream, which may hold the old cluster’s frames', () => {
  const old = TestStream.opened[0]
  act(() => old.send('connection_state', { state: 'connected', context: 'c' }))
  render({ wantsTopology: false })
  const pending = TestStream.opened[1]
  act(() => old.send('context_changed', { context: 'target', switchId: 'op' }))
  expect(pending.close).toHaveBeenCalled()
  const fresh = TestStream.opened[2]
  expect(fresh).toBeDefined()
  act(() => pending.send('topology_status', { requiresNamespaceFilter: true }))
  expect(complete).not.toHaveBeenCalled()
  act(() => fresh.send('topology_status', { requiresNamespaceFilter: false }))
  expect(complete).toHaveBeenCalledOnce()
  expect(hook.current!.topologyStatus?.requiresNamespaceFilter).toBe(false)
})

test('a failed handover clears the graph it was replacing', () => {
  const old = TestStream.opened[0]
  act(() => old.send('topology', { nodes: [{ id: 'graph' }], edges: [] }))
  expect(hook.current!.topology).not.toBeNull()
  render({ wantsTopology: false })
  act(() => TestStream.opened[1].onerror?.())
  expect(hook.current!.topology).toBeNull()
})

test('a new stream’s first graph shows at once, not after the previous stream’s throttle', () => {
  const old = TestStream.opened[0]
  act(() => old.send('topology', { nodes: [{ id: 'resources-view' }], edges: [] }))
  render({ wantsTopology: true, viewMode: 'fleet' })
  const next = TestStream.opened[1]
  act(() => {
    next.send('connection_state', { state: 'connected', context: 'c' })
    next.send('topology', { nodes: [{ id: 'fleet-view' }], edges: [] })
  })
  expect(hook.current!.topology?.nodes[0].id).toBe('fleet-view')
})

test('a parameter change while a reconnect is still connecting is not a handover', () => {
  vi.useFakeTimers()
  try {
    const old = TestStream.opened[0]
    act(() => old.send('connection_state', { state: 'connected', context: 'c' }))
    act(() => old.onerror?.())
    act(() => vi.advanceTimersByTime(3000))
    const reconnecting = TestStream.opened[1]
    render({ wantsTopology: false })
    expect(reconnecting.close).toHaveBeenCalled()
    const next = TestStream.opened[2]
    act(() => next.send('connection_state', { state: 'connected', context: 'c' }))
    expect(connectionState).toHaveBeenLastCalledWith({ state: 'connected', context: 'c' }, { handover: false })
  } finally {
    vi.useRealTimers()
  }
})

test('a reconnect that opened but hasn’t reported its state is not handed over from', () => {
  vi.useFakeTimers()
  try {
    const old = TestStream.opened[0]
    act(() => old.send('connection_state', { state: 'connected', context: 'c' }))
    act(() => old.onerror?.())
    act(() => vi.advanceTimersByTime(3000))
    const reconnecting = TestStream.opened[1]
    act(() => reconnecting.onopen?.())
    render({ wantsTopology: false })
    expect(reconnecting.close).toHaveBeenCalled()
    const next = TestStream.opened[2]
    act(() => next.send('connection_state', { state: 'connected', context: 'c' }))
    expect(connectionState).toHaveBeenLastCalledWith({ state: 'connected', context: 'c' }, { handover: false })
  } finally {
    vi.useRealTimers()
  }
})

test('a cluster switch on the new stream ends the drain', () => {
  const { old, next } = handOver()
  act(() => next.send('context_changed', { context: 'target' }))
  expect(changed).toHaveBeenCalledOnce()
  expect(old.close).toHaveBeenCalled()
  act(() => old.send('context_changed', { context: 'target' }))
  expect(changed).toHaveBeenCalledOnce()
})

function handOverWithDrainSignal() {
  const old = TestStream.opened.at(-1)!
  act(() => old.send('connection_state', { state: 'connected', context: 'c' }))
  render({ wantsTopology: false })
  const next = TestStream.opened.at(-1)!
  expect(old.params.get('stream_id')).toBeTruthy()
  expect(next.params.get('stream_id')).toBeTruthy()
  expect(next.params.get('stream_id')).not.toBe(old.params.get('stream_id'))
  expect(next.params.get('handover_from')).toBe(old.params.get('stream_id'))
  act(() => next.send('connection_state', { state: 'connected', context: 'c', handoverDrain: true }))
  return { old, next }
}

test('a server drain signal closes the old stream after the fallback window without refetching', () => {
  vi.useFakeTimers()
  try {
    const { old, next } = handOverWithDrainSignal()
    act(() => next.send('topology_status', { requiresNamespaceFilter: false }))
    act(() => vi.advanceTimersByTime(3000))
    expect(old.close).not.toHaveBeenCalled()

    act(() => old.send('handover_drained', { for: next.params.get('stream_id') }))
    expect(old.close).toHaveBeenCalledOnce()
    expect(connectionState).toHaveBeenLastCalledWith({ state: 'connected', context: 'c' }, { handover: true })

    act(() => vi.advanceTimersByTime(30000))
    expect(connectionState).toHaveBeenLastCalledWith({ state: 'connected', context: 'c' }, { handover: true })
    expect(old.close).toHaveBeenCalledOnce()
  } finally {
    vi.useRealTimers()
  }
})

test('a drain barrier received before promotion is applied to the new handover', () => {
  const old = TestStream.opened[0]
  act(() => old.send('connection_state', { state: 'connected', context: 'c' }))
  render({ wantsTopology: false })
  const next = TestStream.opened.at(-1)!

  act(() => old.send('handover_drained', { for: next.params.get('stream_id') }))
  act(() => next.send('connection_state', { state: 'connected', context: 'c', handoverDrain: true }))
  expect(old.close).not.toHaveBeenCalled()
  act(() => next.send('topology_status', { requiresNamespaceFilter: false }))
  expect(old.close).toHaveBeenCalledOnce()
  expect(connectionState).toHaveBeenLastCalledWith({ state: 'connected', context: 'c' }, { handover: true })
})

test('a server without the drain protocol reconciles at the legacy deadline', () => {
  vi.useFakeTimers()
  try {
    const { old, next } = handOver()
    act(() => next.send('topology_status', { requiresNamespaceFilter: false }))
    act(() => vi.advanceTimersByTime(3000))
    expect(old.close).toHaveBeenCalledOnce()
    expect(connectionState).toHaveBeenLastCalledWith({ state: 'connected', context: 'c' }, { handover: false })

    act(() => vi.advanceTimersByTime(30000))
    expect(old.close).toHaveBeenCalledOnce()
  } finally {
    vi.useRealTimers()
  }
})

test('a barrier for an abandoned successor does not complete a later handover', () => {
  const old = TestStream.opened[0]
  act(() => old.send('connection_state', { state: 'connected', context: 'c' }))
  render({ wantsTopology: false })
  const abandoned = TestStream.opened.at(-1)!
  render({ wantsTopology: true })
  const next = TestStream.opened.at(-1)!
  expect(next.params.get('handover_from')).toBe(old.params.get('stream_id'))

  act(() => old.send('handover_drained', { for: abandoned.params.get('stream_id') }))
  act(() => next.send('connection_state', { state: 'connected', context: 'c', handoverDrain: true }))
  act(() => next.send('topology', { nodes: [], edges: [] }))
  expect(old.close).not.toHaveBeenCalled()

  act(() => old.send('handover_drained', { for: abandoned.params.get('stream_id') }))
  expect(old.close).not.toHaveBeenCalled()
  act(() => old.send('handover_drained', { for: next.params.get('stream_id') }))
  expect(old.close).toHaveBeenCalledOnce()
  expect(connectionState).toHaveBeenLastCalledWith({ state: 'connected', context: 'c' }, { handover: true })
})

test('a signaled handover that never drains reconciles at the drain limit', () => {
  vi.useFakeTimers()
  try {
    const { old, next } = handOverWithDrainSignal()
    act(() => next.send('topology_status', { requiresNamespaceFilter: false }))
    act(() => vi.advanceTimersByTime(30000))
    expect(old.close).toHaveBeenCalledOnce()
    expect(connectionState).toHaveBeenLastCalledWith({ state: 'connected', context: 'c' }, { handover: false })
  } finally {
    vi.useRealTimers()
  }
})

test('k8s_event frames notify onK8sEvent without re-rendering the hook consumer', () => {
  const stream = TestStream.opened[0]
  const rendersBefore = onRender.mock.calls.length
  act(() => {
    stream.send('k8s_event', { name: 'evt-1' })
    stream.send('k8s_event', { name: 'evt-2' })
    stream.send('k8s_event', { name: 'evt-3' })
  })
  expect(eventReceived).toHaveBeenCalledTimes(3)
  expect(eventReceived).toHaveBeenLastCalledWith(expect.objectContaining({ name: 'evt-3', timestamp: expect.any(Number) }))
  expect(onRender).toHaveBeenCalledTimes(rendersBefore)
})
