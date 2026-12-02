// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { ConnectionProvider, useConnection } from './ConnectionContext'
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
