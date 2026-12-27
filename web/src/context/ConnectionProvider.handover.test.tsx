// @vitest-environment jsdom
import { act, memo, useEffect } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { ConnectionProvider, useConnection } from './ConnectionContext'
import { ContextSwitchProvider, useContextSwitch } from './ContextSwitchContext'
import { resetConnectionBindingForTest } from '../api/connectionBinding'
import type { ConnectionState } from './ConnectionContext'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

let root: Root
let container: HTMLDivElement
let client: QueryClient
const seen = vi.fn<(value: ReturnType<typeof useConnection>) => void>()
const latest = () => seen.mock.lastCall![0]

function Probe() {
  seen(useConnection())
  return null
}

const connected = { state: 'connected', context: 'A', connectionId: 'n-1' } as ConnectionState

beforeEach(async () => {
  vi.useFakeTimers()
  seen.mockClear()
  resetConnectionBindingForTest()
  vi.stubGlobal('fetch', vi.fn(() => new Promise<Response>(() => {})))
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <ConnectionProvider>
          <Probe />
        </ConnectionProvider>
      </QueryClientProvider>,
    )
  })
})

afterEach(() => {
  act(() => root.unmount())
  container.remove()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  vi.useRealTimers()
  resetConnectionBindingForTest()
})

async function deliver(status: ConnectionState, handover: boolean) {
  await act(async () => {
    latest().updateFromSSE(status, { handover })
    // Past the cache refresh's 1.5 s throttle, so each delivery is judged alone.
    await vi.advanceTimersByTimeAsync(2_000)
  })
}

it('a stream handed over while connected is not a reconnect, so queries are not all refetched', async () => {
  await deliver(connected, false)
  const invalidate = vi.spyOn(client, 'invalidateQueries')

  await deliver(connected, true)
  expect(invalidate).not.toHaveBeenCalled()
  expect(latest().connection.state).toBe('connected')

  // Control: the same frame on a reconnected stream does refetch.
  await deliver(connected, false)
  expect(invalidate).toHaveBeenCalled()
})

it('a closed handover drain refreshes caches without replaying its old status', async () => {
  await deliver(connected, false)
  const invalidate = vi.spyOn(client, 'invalidateQueries')
  await act(async () => {
    latest().refreshCachesAfterHandover()
    await vi.advanceTimersByTimeAsync(2_000)
  })
  expect(invalidate).toHaveBeenCalled()
  expect(latest().connection.state).toBe('connected')
  expect(latest().connection.connectionId).toBe('n-1')
})

it('a handover that finds the connection recovering still refreshes', async () => {
  await deliver(connected, false)
  // A retry, not the stream, moves a connected tab back to connecting.
  await act(async () => {
    latest().retry()
    await vi.advanceTimersByTimeAsync(10)
  })
  expect(latest().connection.state).toBe('connecting')
  const invalidate = vi.spyOn(client, 'invalidateQueries')

  await deliver(connected, true)
  expect(invalidate).toHaveBeenCalled()
})

it('a handover that lands on a different connection still refreshes', async () => {
  await deliver(connected, false)
  const invalidate = vi.spyOn(client, 'invalidateQueries')
  await deliver({ ...connected, connectionId: 'n-2' } as ConnectionState, true)
  expect(invalidate).toHaveBeenCalled()
})

it('unchanged 30s connection polls do not re-render ConnectionContext or ContextSwitchContext consumers', async () => {
  let payload: Record<string, unknown> = {
    state: 'connected',
    context: 'A',
    clusterName: 'cluster-a',
    connectionId: 'n-1',
  }
  const fetchMock = vi.fn(async () => new Response(JSON.stringify(payload), { status: 200 }))
  vi.stubGlobal('fetch', fetchMock)

  const connRenders = vi.fn()
  const switchRenders = vi.fn()
  const ConnConsumer = memo(function ConnConsumer() {
    const { connection } = useConnection()
    useEffect(() => {
      connRenders({ state: connection.state, apiUnreachableSince: connection.apiUnreachableSince ?? null })
    })
    return null
  })
  const SwitchConsumer = memo(function SwitchConsumer() {
    const { isSwitching } = useContextSwitch()
    useEffect(() => {
      switchRenders(isSwitching)
    })
    return null
  })

  const localClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const localEl = document.createElement('div')
  document.body.appendChild(localEl)
  const localRoot = createRoot(localEl)
  try {
    await act(async () => {
      localRoot.render(
        <QueryClientProvider client={localClient}>
          <ConnectionProvider>
            <ContextSwitchProvider>
              <ConnConsumer />
              <SwitchConsumer />
            </ContextSwitchProvider>
          </ConnectionProvider>
        </QueryClientProvider>,
      )
    })
    await act(async () => {
      await vi.advanceTimersByTimeAsync(100)
    })
    await act(async () => {
      await Promise.resolve()
    })

    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(connRenders).toHaveBeenLastCalledWith({ state: 'connected', apiUnreachableSince: null })
    const connBefore = connRenders.mock.calls.length
    const switchBefore = switchRenders.mock.calls.length

    // Two 30s polls returning identical payloads must not re-render consumers.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(61_000)
    })
    expect(fetchMock.mock.calls.length).toBeGreaterThanOrEqual(3)
    expect(connRenders).toHaveBeenCalledTimes(connBefore)
    expect(switchRenders).toHaveBeenCalledTimes(switchBefore)

    // When a connection field actually changes, consumers update on the next poll.
    payload = { ...payload, apiUnreachableSince: '2026-12-18T00:00:00Z' }
    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_500)
    })
    await act(async () => {
      await Promise.resolve()
    })
    expect(connRenders).toHaveBeenLastCalledWith({ state: 'connected', apiUnreachableSince: '2026-12-18T00:00:00Z' })
    // ContextSwitchProvider re-rendered from the connection update, but its own value stayed memoized.
    expect(switchRenders).toHaveBeenCalledTimes(switchBefore)
  } finally {
    act(() => localRoot.unmount())
    localClient.clear()
    localEl.remove()
  }
})
