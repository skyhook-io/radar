import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import {
  buildHierarchicalElkGraph,
  applyHierarchicalLayout,
  setLayoutEngine,
  acquireLayoutWorker,
  releaseLayoutWorker,
  WORKER_IDLE_TIMEOUT_MS,
  WORKER_REQUEST_TIMEOUT_MS,
  WORKER_RETRY_COOLDOWN_MS,
} from './layout'
import type { TopologyNode, TopologyEdge } from '../../types'

function deployment(ns: string, name: string): TopologyNode {
  return {
    id: `deployment/${ns}/${name}`,
    kind: 'Deployment',
    name,
    status: 'healthy',
    data: { namespace: ns },
  }
}

const sampleNodes: TopologyNode[] = [
  deployment('app1', 'web'),
  deployment('app1', 'api'),
  deployment('app2', 'db'),
]

const sampleEdges: TopologyEdge[] = [
  { id: 'e1', source: 'deployment/app1/web', target: 'deployment/app1/api', type: 'routes-to' },
  { id: 'e2', source: 'deployment/app1/api', target: 'deployment/app2/db', type: 'uses' },
]

const noopCallbacks = { onSetLevel: () => {}, onCardClick: () => {} }

function runSampleLayout() {
  const { elkGraph, groupMap } = buildHierarchicalElkGraph(sampleNodes, sampleEdges, 'namespace', new Set())
  return applyHierarchicalLayout(
    elkGraph,
    sampleNodes,
    sampleEdges,
    groupMap,
    'namespace',
    new Set(),
    noopCallbacks,
  )
}

interface WorkerRequestPayload {
  type: string
  requestId: number
  elkGraph: {
    id: string
    layoutOptions: Record<string, string>
    children: Array<{ id: string; width?: number; height?: number; children?: Array<{ id: string; width?: number; height?: number }> }>
    edges: Array<{ id: string; sources: string[]; targets: string[] }>
  }
  groupingMode: string
  hideGroupHeader: boolean
  padding: { top: number; left: number; bottom: number; right: number }
}

function emptyWorkerSuccess(requestId: number) {
  return {
    type: 'layout-result',
    requestId,
    groupLayouts: [
      {
        groupId: 'group-namespace-app1',
        groupKey: 'app1',
        width: 500,
        height: 200,
        children: [
          { id: 'deployment/app1/web', x: 30, y: 100 },
          { id: 'deployment/app1/api', x: 260, y: 100 },
        ],
        isCollapsed: false,
      },
      {
        groupId: 'group-namespace-app2',
        groupKey: 'app2',
        width: 500,
        height: 200,
        children: [{ id: 'deployment/app2/db', x: 30, y: 100 }],
        isCollapsed: false,
      },
    ],
    ungroupedNodes: [],
    groupPositions: [
      ['group-namespace-app1', { x: 0, y: 0 }],
      ['group-namespace-app2', { x: 600, y: 0 }],
    ],
    edgeRoutes: [],
  }
}

class MockWorker {
  static instances: MockWorker[] = []
  static throwOnConstruct = false
  static throwOnPostMessage = false
  onmessage: ((e: MessageEvent) => void) | null = null
  onerror: ((e: Event) => void) | null = null
  onmessageerror: ((e: MessageEvent) => void) | null = null
  posted: WorkerRequestPayload[] = []
  terminated = false
  terminateCount = 0

  constructor(_url: URL | string, _options?: WorkerOptions) {
    if (MockWorker.throwOnConstruct) {
      throw new DOMException('Blocked by CSP', 'SecurityError')
    }
    MockWorker.instances.push(this)
  }

  postMessage(data: WorkerRequestPayload) {
    if (MockWorker.throwOnPostMessage) {
      throw new DOMException('Data could not be cloned', 'DataCloneError')
    }
    if (this.terminated) {
      throw new Error('Cannot postMessage to terminated worker')
    }
    this.posted.push(data)
  }

  terminate() {
    this.terminated = true
    this.terminateCount++
  }

  emitResult(data: Record<string, unknown>) {
    this.onmessage?.({ data } as MessageEvent)
  }

  emitError() {
    this.onerror?.(new Event('error'))
  }

  emitMessageError() {
    this.onmessageerror?.({} as MessageEvent)
  }
}

describe('layout.worker — single-worker ELK execution', () => {
  it('runs ELK directly inside the worker without spawning a nested Worker and recovers from ELK errors', async () => {
    const nestedWorkerCtor = vi.fn(() => {
      throw new Error('Nested Worker must not be constructed')
    })
    const posted: Array<Record<string, unknown>> = []
    const fakeSelf: {
      onmessage: ((e: MessageEvent) => void | Promise<void>) | null
      postMessage: (msg: Record<string, unknown>) => void
    } = {
      onmessage: null,
      postMessage: (msg) => {
        posted.push(msg)
      },
    }

    const hadSelf = 'self' in globalThis
    const origSelf = (globalThis as Record<string, unknown>).self
    const hadWorker = 'Worker' in globalThis
    const origWorker = (globalThis as Record<string, unknown>).Worker
    const hadDocument = 'document' in globalThis
    const origDocument = (globalThis as Record<string, unknown>).document

    try {
      vi.resetModules()
      Object.defineProperty(globalThis, 'self', { value: fakeSelf, configurable: true, writable: true })
      Object.defineProperty(globalThis, 'Worker', { value: nestedWorkerCtor, configurable: true, writable: true })
      if (hadDocument) {
        Object.defineProperty(globalThis, 'document', { value: undefined, configurable: true, writable: true })
      }

      await import('./layout.worker')
      expect(nestedWorkerCtor).not.toHaveBeenCalled()
      expect(typeof fakeSelf.onmessage).toBe('function')

      const { elkGraph } = buildHierarchicalElkGraph(sampleNodes, sampleEdges, 'namespace', new Set())
      const padding = { top: 100, left: 30, bottom: 36, right: 30 }

      // Fire two concurrent layout requests to verify self.onmessage is owned by
      // layout.worker.ts, handles concurrent requests, and preserves group order.
      const p1 = fakeSelf.onmessage!({
        data: { type: 'layout', requestId: 1, elkGraph, groupingMode: 'namespace', hideGroupHeader: false, padding },
      } as MessageEvent)
      const p2 = fakeSelf.onmessage!({
        data: { type: 'layout', requestId: 2, elkGraph, groupingMode: 'namespace', hideGroupHeader: false, padding },
      } as MessageEvent)

      await Promise.all([p1, p2])

      expect(nestedWorkerCtor).not.toHaveBeenCalled()
      expect(posted).toHaveLength(2)
      const byId = new Map(posted.map(m => [m.requestId as number, m]))
      for (const id of [1, 2]) {
        const res = byId.get(id)!
        expect(res.type).toBe('layout-result')
        expect(res.error).toBeUndefined()
        const groupLayouts = res.groupLayouts as Array<{ groupId: string }>
        expect(groupLayouts.map(g => g.groupId)).toEqual(['group-namespace-app1', 'group-namespace-app2'])
        expect(res.groupPositions).toHaveLength(2)
        expect((res.edgeRoutes as unknown[]).length).toBeGreaterThan(0)
      }

      // Trigger a genuine ELK error: an intra-group hyperedge whose second source
      // references a nonexistent shape causes ELK's JSON importer to reject.
      await fakeSelf.onmessage!({
        data: {
          type: 'layout',
          requestId: 3,
          elkGraph: {
            id: 'root',
            layoutOptions: {},
            children: [{ id: 'group-namespace-bad', children: [{ id: 'n1', width: 100, height: 50 }, { id: 'n2', width: 100, height: 50 }] }],
            edges: [{ id: 'bad-hyperedge', sources: ['n1', 'missing-shape'], targets: ['n2'] }],
          },
          groupingMode: 'namespace',
          hideGroupHeader: false,
          padding,
        },
      } as MessageEvent)

      const res3 = posted.find(m => m.requestId === 3)!
      expect(res3.type).toBe('layout-result')
      expect(res3.error).toMatch(/^Layout failed:/)

      // Next valid request still succeeds cleanly on the same worker instance
      // and preserves child ordering across many expanded groups.
      const manyGroups = Array.from({ length: 19 }, (_, idx) => ({
        id: `group-namespace-g${idx}`,
        children: [{ id: `deployment/g${idx}/app`, width: 200, height: 56 }],
      }))
      await fakeSelf.onmessage!({
        data: {
          type: 'layout',
          requestId: 4,
          elkGraph: { id: 'root', layoutOptions: {}, children: manyGroups, edges: [] },
          groupingMode: 'namespace',
          hideGroupHeader: false,
          padding,
        },
      } as MessageEvent)

      const res4 = posted.find(m => m.requestId === 4)!
      expect(res4.error).toBeUndefined()
      expect((res4.groupLayouts as Array<{ groupId: string }>).map(g => g.groupId)).toEqual(
        manyGroups.map(g => g.id),
      )
    } finally {
      if (hadSelf) Object.defineProperty(globalThis, 'self', { value: origSelf, configurable: true, writable: true })
      else delete (globalThis as Record<string, unknown>).self
      if (hadWorker) Object.defineProperty(globalThis, 'Worker', { value: origWorker, configurable: true, writable: true })
      else delete (globalThis as Record<string, unknown>).Worker
      if (hadDocument) Object.defineProperty(globalThis, 'document', { value: origDocument, configurable: true, writable: true })
    }
  })
})

describe('layout worker idle teardown and lifecycle', () => {
  const origWorker = globalThis.Worker

  beforeEach(() => {
    vi.useFakeTimers()
    MockWorker.instances = []
    MockWorker.throwOnConstruct = false
    MockWorker.throwOnPostMessage = false
    globalThis.Worker = MockWorker as unknown as typeof Worker
    setLayoutEngine('worker')
  })

  afterEach(() => {
    // Ensure any lingering mock worker is destroyed cleanly between tests.
    setLayoutEngine('main-thread')
    setLayoutEngine('worker')
    if (vi.isFakeTimers()) {
      vi.runOnlyPendingTimers()
      vi.useRealTimers()
    }
    globalThis.Worker = origWorker
    vi.restoreAllMocks()
  })

  it('reuses one worker within the grace window and terminates it after idle timeout', async () => {
    const p1 = runSampleLayout()
    expect(MockWorker.instances).toHaveLength(1)
    const w1 = MockWorker.instances[0]
    w1.emitResult(emptyWorkerSuccess(w1.posted[0].requestId))
    const res1 = await p1
    expect(res1.error).toBeUndefined()
    expect(w1.terminated).toBe(false)

    // Still alive just before the idle timeout expires.
    vi.advanceTimersByTime(WORKER_IDLE_TIMEOUT_MS - 1)
    expect(w1.terminated).toBe(false)

    // Reaching the idle timeout terminates the worker and detaches handlers.
    vi.advanceTimersByTime(1)
    expect(w1.terminated).toBe(true)
    expect(w1.terminateCount).toBe(1)
    expect(w1.onmessage).toBeNull()
    expect(w1.onerror).toBeNull()
    expect(w1.onmessageerror).toBeNull()
  })

  it('keeps the worker warm while consumers are mounted and tears down after the last consumer unmounts', async () => {
    acquireLayoutWorker()
    acquireLayoutWorker()

    const p1 = runSampleLayout()
    const w1 = MockWorker.instances[0]
    w1.emitResult(emptyWorkerSuccess(w1.posted[0].requestId))
    await p1

    // Stays warm indefinitely while at least one consumer is mounted.
    vi.advanceTimersByTime(WORKER_IDLE_TIMEOUT_MS * 5)
    expect(w1.terminated).toBe(false)

    // Releasing one of two consumers still keeps it warm.
    releaseLayoutWorker()
    vi.advanceTimersByTime(WORKER_IDLE_TIMEOUT_MS * 2)
    expect(w1.terminated).toBe(false)

    // Releasing the last consumer starts the 30s grace window.
    releaseLayoutWorker()
    vi.advanceTimersByTime(WORKER_IDLE_TIMEOUT_MS - 5_000)
    expect(w1.terminated).toBe(false)

    // Remounting within the grace window cancels termination and reuses the warm worker.
    acquireLayoutWorker()
    vi.advanceTimersByTime(10_000)
    expect(w1.terminated).toBe(false)

    // Final unmount triggers termination after a full grace window.
    releaseLayoutWorker()
    vi.advanceTimersByTime(WORKER_IDLE_TIMEOUT_MS - 1)
    expect(w1.terminated).toBe(false)
    vi.advanceTimersByTime(1)
    expect(w1.terminated).toBe(true)
  })

  it('waits for an in-flight request to settle before starting idle teardown after unmount', async () => {
    acquireLayoutWorker()
    const p1 = runSampleLayout()
    const w1 = MockWorker.instances[0]

    // Unmount while layout is still running.
    releaseLayoutWorker()
    vi.advanceTimersByTime(WORKER_IDLE_TIMEOUT_MS)
    expect(w1.terminated).toBe(false)

    w1.emitResult(emptyWorkerSuccess(w1.posted[0].requestId))
    await p1
    vi.advanceTimersByTime(WORKER_IDLE_TIMEOUT_MS - 1)
    expect(w1.terminated).toBe(false)
    vi.advanceTimersByTime(1)
    expect(w1.terminated).toBe(true)
  })

  it('cancels the idle timer when a new layout request arrives before timeout', async () => {
    const p1 = runSampleLayout()
    const w1 = MockWorker.instances[0]
    w1.emitResult(emptyWorkerSuccess(w1.posted[0].requestId))
    await p1

    // Advance most of the way through the grace window, then issue a second request.
    vi.advanceTimersByTime(WORKER_IDLE_TIMEOUT_MS - 5_000)
    const p2 = runSampleLayout()
    expect(MockWorker.instances).toHaveLength(1)

    // Passing the original deadline while request 2 is in flight must NOT terminate.
    vi.advanceTimersByTime(10_000)
    expect(w1.terminated).toBe(false)

    w1.emitResult(emptyWorkerSuccess(w1.posted[1].requestId))
    await p2
    expect(w1.terminated).toBe(false)

    // Full grace window from request 2's settlement is required before termination.
    vi.advanceTimersByTime(WORKER_IDLE_TIMEOUT_MS - 1)
    expect(w1.terminated).toBe(false)
    vi.advanceTimersByTime(1)
    expect(w1.terminated).toBe(true)
  })

  it('never terminates while concurrent requests are in flight and reschedules after the last settles', async () => {
    const p1 = runSampleLayout()
    const p2 = runSampleLayout()
    expect(MockWorker.instances).toHaveLength(1)
    const w1 = MockWorker.instances[0]
    expect(w1.posted).toHaveLength(2)

    // First request settles before watchdog timeout — worker stays alive while second is pending.
    vi.advanceTimersByTime(WORKER_IDLE_TIMEOUT_MS)
    expect(w1.terminated).toBe(false)
    w1.emitResult(emptyWorkerSuccess(w1.posted[0].requestId))
    await p1

    // Progress reset the watchdog; waiting longer than idle timeout still must not terminate.
    vi.advanceTimersByTime(WORKER_IDLE_TIMEOUT_MS + 10_000)
    expect(w1.terminated).toBe(false)

    // Second (last) request settles — idle countdown begins now.
    w1.emitResult(emptyWorkerSuccess(w1.posted[1].requestId))
    await p2
    vi.advanceTimersByTime(WORKER_IDLE_TIMEOUT_MS - 1)
    expect(w1.terminated).toBe(false)
    vi.advanceTimersByTime(1)
    expect(w1.terminated).toBe(true)
  })

  it('terminates a silently hung worker on watchdog timeout without replaying on the main thread', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})

    const p1 = runSampleLayout()
    const w1 = MockWorker.instances[0]

    // Queueing a second request while request 1 is wedged must NOT postpone the watchdog.
    vi.advanceTimersByTime(WORKER_REQUEST_TIMEOUT_MS - 10_000)
    const p2 = runSampleLayout()
    expect(w1.terminated).toBe(false)

    vi.advanceTimersByTime(10_000)
    expect(w1.terminated).toBe(true)

    const [res1, res2] = await Promise.all([p1, p2])
    expect(res1.error).toContain('Layout worker timed out')
    expect(res2.error).toContain('Layout worker timed out')

    // Subsequent layout respawns a fresh worker (did NOT switch permanently to main-thread).
    const p3 = runSampleLayout()
    expect(MockWorker.instances).toHaveLength(2)
    const w2 = MockWorker.instances[1]
    w2.emitResult(emptyWorkerSuccess(w2.posted[0].requestId))
    const res3 = await p3
    expect(res3.error).toBeUndefined()
  })

  it('schedules idle termination when the last pending request rejects with a layout error', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})

    const p1 = runSampleLayout()
    const w1 = MockWorker.instances[0]
    w1.emitResult({ type: 'layout-result', requestId: w1.posted[0].requestId, error: 'Layout failed: bad graph' })
    const res1 = await p1
    expect(res1.error).toContain('Layout failed: bad graph')
    expect(w1.terminated).toBe(false)

    vi.advanceTimersByTime(WORKER_IDLE_TIMEOUT_MS)
    expect(w1.terminated).toBe(true)

    // Next request still uses the worker engine (did NOT fall back to main-thread).
    const p2 = runSampleLayout()
    expect(MockWorker.instances).toHaveLength(2)
    const w2 = MockWorker.instances[1]
    w2.emitResult(emptyWorkerSuccess(w2.posted[0].requestId))
    const res2 = await p2
    expect(res2.error).toBeUndefined()
  })

  it('respawns cleanly on the next layout request after idle termination', async () => {
    const p1 = runSampleLayout()
    const w1 = MockWorker.instances[0]
    w1.emitResult(emptyWorkerSuccess(w1.posted[0].requestId))
    await p1

    vi.advanceTimersByTime(WORKER_IDLE_TIMEOUT_MS)
    expect(w1.terminated).toBe(true)

    const p2 = runSampleLayout()
    expect(MockWorker.instances).toHaveLength(2)
    const w2 = MockWorker.instances[1]
    expect(w2.terminated).toBe(false)
    w2.emitResult(emptyWorkerSuccess(w2.posted[0].requestId))
    const res2 = await p2
    expect(res2.error).toBeUndefined()
    expect(res2.nodes.length).toBeGreaterThan(0)
  })

  it('falls back temporarily on a transient respawn failure and retries the worker after cooldown', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    vi.spyOn(console, 'warn').mockImplementation(() => {})

    // First layout succeeds in the worker, establishing that workers work in this environment.
    const p1 = runSampleLayout()
    const w1 = MockWorker.instances[0]
    w1.emitResult(emptyWorkerSuccess(w1.posted[0].requestId))
    await p1

    vi.advanceTimersByTime(WORKER_IDLE_TIMEOUT_MS)
    expect(w1.terminated).toBe(true)

    // Respawn fails transiently; use real timers briefly so main-thread fallback resolves.
    vi.useRealTimers()
    const p2 = runSampleLayout()
    expect(MockWorker.instances).toHaveLength(2)
    const w2 = MockWorker.instances[1]
    w2.emitError()
    const res2 = await p2
    expect(w2.terminated).toBe(true)
    expect(res2.error).toBeUndefined()

    // During cooldown, layout uses main-thread without spawning a third worker.
    const res3 = await runSampleLayout()
    expect(res3.error).toBeUndefined()
    expect(MockWorker.instances).toHaveLength(2)

    // Once cooldown elapses, the next layout retries the worker.
    const nowSpy = vi.spyOn(Date, 'now').mockReturnValue(Date.now() + WORKER_RETRY_COOLDOWN_MS + 1)
    const p4 = runSampleLayout()
    expect(MockWorker.instances).toHaveLength(3)
    const w3 = MockWorker.instances[2]
    w3.emitResult(emptyWorkerSuccess(w3.posted[0].requestId))
    const res4 = await p4
    expect(res4.error).toBeUndefined()
    nowSpy.mockRestore()
  })

  it('destroys an idle worker immediately when switching to main-thread engine', async () => {
    const p1 = runSampleLayout()
    const w1 = MockWorker.instances[0]
    w1.emitResult(emptyWorkerSuccess(w1.posted[0].requestId))
    await p1
    expect(w1.terminated).toBe(false)

    setLayoutEngine('main-thread')
    expect(w1.terminated).toBe(true)
    expect(w1.terminateCount).toBe(1)
  })

  it('destroys a worker upon settlement when engine switches away mid-request', async () => {
    const p1 = runSampleLayout()
    const w1 = MockWorker.instances[0]

    setLayoutEngine('main-thread')
    expect(w1.terminated).toBe(false)

    w1.emitResult(emptyWorkerSuccess(w1.posted[0].requestId))
    await p1
    expect(w1.terminated).toBe(true)
  })

  it('cleans up worker and falls back permanently when initial worker fails via onerror, onmessageerror, constructor throw, or postMessage throw', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    vi.spyOn(console, 'warn').mockImplementation(() => {})
    vi.useRealTimers()

    // 1. onerror before any success -> permanent main-thread fallback.
    const p1 = runSampleLayout()
    const w1 = MockWorker.instances[0]
    w1.emitError()
    const res1 = await p1
    expect(w1.terminated).toBe(true)
    expect(res1.error).toBeUndefined()
    expect(res1.nodes.length).toBeGreaterThan(0)
    // Subsequent call stays on main-thread (no new Worker spawned).
    const res1b = await runSampleLayout()
    expect(res1b.error).toBeUndefined()
    expect(MockWorker.instances).toHaveLength(1)

    // 2. onmessageerror -> cleans up and falls back.
    setLayoutEngine('worker')
    const p2 = runSampleLayout()
    const w2 = MockWorker.instances[1]
    w2.emitMessageError()
    const res2 = await p2
    expect(w2.terminated).toBe(true)
    expect(res2.error).toBeUndefined()

    // 3. Synchronous new Worker() throw (e.g. CSP SecurityError).
    setLayoutEngine('worker')
    MockWorker.throwOnConstruct = true
    const res3 = await runSampleLayout()
    MockWorker.throwOnConstruct = false
    expect(res3.error).toBeUndefined()
    expect(res3.nodes.length).toBeGreaterThan(0)

    // 4. postMessage throw (e.g. DataCloneError) while another request is already in flight:
    // both the in-flight request and the throwing request fall back cleanly.
    setLayoutEngine('worker')
    const p4a = runSampleLayout()
    const w4 = MockWorker.instances[2]
    MockWorker.throwOnPostMessage = true
    const p4b = runSampleLayout()
    MockWorker.throwOnPostMessage = false
    const [res4a, res4b] = await Promise.all([p4a, p4b])
    expect(w4.terminated).toBe(true)
    expect(res4a.error).toBeUndefined()
    expect(res4b.error).toBeUndefined()
  })

  it('ignores stale events from an already-terminated worker', async () => {
    const p1 = runSampleLayout()
    const w1 = MockWorker.instances[0]
    const staleOnError = w1.onerror
    const staleOnMessage = w1.onmessage
    w1.emitResult(emptyWorkerSuccess(w1.posted[0].requestId))
    await p1

    vi.advanceTimersByTime(WORKER_IDLE_TIMEOUT_MS)
    expect(w1.terminated).toBe(true)

    // Respawn a fresh worker with a request in flight.
    const p2 = runSampleLayout()
    const w2 = MockWorker.instances[1]
    expect(w2.terminated).toBe(false)

    // Firing captured handlers from w1 must not affect w2 or its pending request.
    staleOnError?.(new Event('error'))
    staleOnMessage?.({ data: emptyWorkerSuccess(w2.posted[0].requestId) } as MessageEvent)
    expect(w2.terminated).toBe(false)

    w2.emitResult(emptyWorkerSuccess(w2.posted[0].requestId))
    const res2 = await p2
    expect(res2.error).toBeUndefined()
  })
})
