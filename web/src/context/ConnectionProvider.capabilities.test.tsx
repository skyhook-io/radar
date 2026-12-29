// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient, QueryClientProvider, useQuery } from '@tanstack/react-query'
import { afterEach, expect, it, vi } from 'vitest'
import { ConnectionProvider, refreshQueriesAfterReconnect } from './ConnectionContext'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

afterEach(() => {
  vi.unstubAllGlobals()
  vi.useRealTimers()
})

function CapabilitiesUser({ fetchCaps }: { fetchCaps: () => Promise<{ exec: boolean }> }) {
  useQuery({ queryKey: ['capabilities'], queryFn: fetchCaps, staleTime: 60_000 })
  return null
}

// The server answers capabilities with a restricted placeholder until the
// cluster connects, so the first connect must fetch them again.
it('refetches capabilities on the first connect', async () => {
  vi.useFakeTimers()
  let state = 'connecting'
  vi.stubGlobal('fetch', vi.fn(async () => new Response(
    JSON.stringify({ state, context: 'prod' }),
    { status: 200, headers: { 'Content-Type': 'application/json' } },
  )))
  const fetchCaps = vi.fn(async () => ({ exec: state === 'connected' }))
  const container = document.createElement('div')
  const root = createRoot(container)
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <ConnectionProvider>
          <CapabilitiesUser fetchCaps={fetchCaps} />
        </ConnectionProvider>
      </QueryClientProvider>,
    )
    await vi.advanceTimersByTimeAsync(100)
  })
  expect(fetchCaps).toHaveBeenCalledTimes(1)

  state = 'connected'
  await act(async () => {
    await vi.advanceTimersByTimeAsync(1_000)
  })
  expect(client.getQueryData(['capabilities'])).toEqual({ exec: true })
  act(() => root.unmount())
})

it('does not keep a capabilities answer that was still loading when the cluster connected', async () => {
  vi.useFakeTimers()
  let state = 'connecting'
  vi.stubGlobal('fetch', vi.fn(async () => new Response(
    JSON.stringify({ state, context: 'prod' }),
    { status: 200, headers: { 'Content-Type': 'application/json' } },
  )))
  let answerFirst: (caps: { exec: boolean }) => void = () => {}
  const fetchCaps = vi.fn()
    .mockImplementationOnce(() => new Promise<{ exec: boolean }>((resolve) => { answerFirst = resolve }))
    .mockImplementation(async () => ({ exec: true }))
  const container = document.createElement('div')
  const root = createRoot(container)
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <ConnectionProvider>
          <CapabilitiesUser fetchCaps={fetchCaps} />
        </ConnectionProvider>
      </QueryClientProvider>,
    )
    await vi.advanceTimersByTimeAsync(100)
  })

  state = 'connected'
  await act(async () => {
    await vi.advanceTimersByTimeAsync(1_000)
  })
  await act(async () => {
    answerFirst({ exec: false })
    await vi.advanceTimersByTimeAsync(100)
  })
  expect(fetchCaps).toHaveBeenCalledTimes(2)
  expect(client.getQueryData(['capabilities'])).toEqual({ exec: true })
  act(() => root.unmount())
})

function NamespaceCapabilitiesUser({ fetchCaps }: { fetchCaps: () => Promise<{ exec: boolean }> }) {
  useQuery({ queryKey: ['capabilities', 'default'], queryFn: fetchCaps, staleTime: 60_000 })
  return null
}

// A query client that already holds data at mount (Radar Hub shares one across
// clusters) takes the full-refresh path on connect, which must still drop the
// placeholder of a namespace capabilities request in flight at that moment.
it('does not keep an in-flight namespace capabilities answer on a warm-cache connect', async () => {
  vi.useFakeTimers()
  let state = 'connecting'
  vi.stubGlobal('fetch', vi.fn(async () => new Response(
    JSON.stringify({ state, context: 'prod' }),
    { status: 200, headers: { 'Content-Type': 'application/json' } },
  )))
  let answerFirst: (caps: { exec: boolean }) => void = () => {}
  const fetchCaps = vi.fn()
    .mockImplementationOnce(() => new Promise<{ exec: boolean }>((resolve) => { answerFirst = resolve }))
    .mockImplementation(async () => ({ exec: true }))
  const container = document.createElement('div')
  const root = createRoot(container)
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['contexts'], [])
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <ConnectionProvider>
          <NamespaceCapabilitiesUser fetchCaps={fetchCaps} />
        </ConnectionProvider>
      </QueryClientProvider>,
    )
    await vi.advanceTimersByTimeAsync(100)
  })

  state = 'connected'
  await act(async () => {
    await vi.advanceTimersByTimeAsync(1_000)
  })
  await act(async () => {
    answerFirst({ exec: false })
    await vi.advanceTimersByTimeAsync(100)
  })
  expect(fetchCaps).toHaveBeenCalledTimes(2)
  expect(client.getQueryData(['capabilities', 'default'])).toEqual({ exec: true })
  act(() => root.unmount())
})

// A reconnect the UI starts refreshes twice: when the request returns and when
// the event stream announces it, with the first refresh's fetch still in flight.
it.each([
  ['global', ['capabilities']],
  ['namespace', ['capabilities', 'default']],
])('shows the server %s capabilities after two refreshes in a row', async (_scope, queryKey) => {
  vi.useFakeTimers()
  const fetchCaps = vi.fn(() => new Promise<{ exec: boolean }>(resolve => setTimeout(() => resolve({ exec: false }), 50)))
  function Holder() {
    const { data } = useQuery({ queryKey, queryFn: fetchCaps, staleTime: 60_000 })
    return <>{data ? `exec:${data.exec}` : 'loading'}</>
  }
  const container = document.createElement('div')
  const root = createRoot(container)
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const render = () => root.render(<QueryClientProvider client={client}><Holder /></QueryClientProvider>)
  const wait = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms) })
  act(render)
  await wait(100)
  expect(container.textContent).toBe('exec:false')

  act(() => {
    refreshQueriesAfterReconnect(client, 'prod', 'prod')
    render()
  })
  await wait(30)
  expect(container.textContent).toBe('loading')
  act(() => refreshQueriesAfterReconnect(client, 'prod', 'prod'))
  await wait(100)
  expect(container.textContent).toBe('exec:false')
  act(() => root.unmount())
})
