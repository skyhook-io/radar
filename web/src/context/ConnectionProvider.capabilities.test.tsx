// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient, QueryClientProvider, useQuery } from '@tanstack/react-query'
import { afterEach, describe, expect, it, vi } from 'vitest'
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

// Both a retry and a cluster switch can refresh twice: when the request returns
// and when the event stream announces the connection.
describe.each([
  ['cluster-wide', ['capabilities']],
  ['namespace', ['capabilities', 'default']],
])('%s capabilities when the cache is refreshed twice', (_scope, queryKey) => {
  async function connectedTo(context: string) {
    vi.useFakeTimers()
    vi.stubGlobal('fetch', vi.fn(async () => new Response(
      JSON.stringify({ state: 'connected', context }),
      { status: 200, headers: { 'Content-Type': 'application/json' } },
    )))
    let answer = 'first'
    const shown: string[] = []
    function Holder() {
      const { data } = useQuery({
        queryKey,
        queryFn: () => new Promise<string>(resolve => { const value = answer; setTimeout(() => resolve(value), 50) }),
        staleTime: 60_000,
      })
      const value = data ?? 'loading'
      if (shown.at(-1) !== value) shown.push(value)
      return null
    }
    const root = createRoot(document.createElement('div'))
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const render = () => root.render(
      <QueryClientProvider client={client}><ConnectionProvider><Holder /></ConnectionProvider></QueryClientProvider>,
    )
    const wait = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms) })
    act(render)
    await wait(3_000)
    shown.splice(0, shown.length - 1)
    // The caller's previous context is the new one: SSE got there first.
    // Only the first refresh re-renders: nothing else re-attaches the holder
    // if the second one drops the request it is waiting on.
    const refreshTwice = async (next: string, gap: number) => {
      act(() => { refreshQueriesAfterReconnect(client, next, next); render() })
      await wait(gap)
      act(() => refreshQueriesAfterReconnect(client, next, next))
      await wait(200)
    }
    return { shown, refreshTwice, answerWith: (value: string) => { answer = value }, unmount: () => act(() => root.unmount()) }
  }

  it.each([30, 80])('keeps the answer on a reconnect until the new one arrives (%i ms apart)', async (gap) => {
    const tab = await connectedTo('prod')
    tab.answerWith('second')
    await tab.refreshTwice('prod', gap)
    expect(tab.shown).toEqual(['first', 'second'])
    tab.unmount()
  })

  it.each([30, 80])("drops the previous cluster's answer on a switch (%i ms apart)", async (gap) => {
    const tab = await connectedTo('prod')
    tab.answerWith('second')
    await tab.refreshTwice('staging', gap)
    expect(tab.shown).toEqual(['first', 'loading', 'second'])
    tab.unmount()
  })
})
