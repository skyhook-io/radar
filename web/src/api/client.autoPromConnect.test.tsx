// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { expect, it, vi } from 'vitest'
import { useAutoPromConnect, type PrometheusStatus } from './client'

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

function Probe() {
  useAutoPromConnect()
  return null
}

it('sends a discovery that an OpenObserve check canceled once the check ends without charts', async () => {
  let connects = 0
  vi.stubGlobal('fetch', vi.fn<typeof fetch>(async (input) => {
    const url = String(input)
    if (url.includes('/cluster-info')) return new Response(JSON.stringify({ context: 'ctx' }))
    if (url.includes('/prometheus/connect')) {
      connects++
      return new Response(JSON.stringify({ available: false, connected: false }))
    }
    return new Response(JSON.stringify(client.getQueryData(['prometheus-status'])))
  }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity, refetchInterval: false } } })
  const notConnected: PrometheusStatus = { available: false, connected: false, openobserve: 'local' }
  client.setQueryData(['prometheus-status'], notConnected)
  const root = createRoot(document.createElement('div'))
  await act(async () => root.render(<QueryClientProvider client={client}><Probe /></QueryClientProvider>))
  await act(async () => { await new Promise((r) => setTimeout(r, 50)) })

  // The check starts before the delayed first probe is sent, then ends without charts.
  await act(async () => client.setQueryData(['prometheus-status'], { ...notConnected, source: { kind: 'openobserve', via: 'local', pending: true } }))
  await act(async () => { await new Promise((r) => setTimeout(r, 700)) })
  expect(connects).toBe(0)
  await act(async () => client.setQueryData(['prometheus-status'], { ...notConnected, source: { kind: 'openobserve', via: 'local', error: 'unreachable' } }))
  await act(async () => { await new Promise((r) => setTimeout(r, 700)) })
  expect(connects).toBe(1)

  act(() => root.unmount())
  vi.unstubAllGlobals()
})
