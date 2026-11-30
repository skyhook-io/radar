// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { expect, it, vi } from 'vitest'
import { useMetricsRelayCheck, type PrometheusStatus } from './client'

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

function Settings({ open }: { open: boolean }) {
  useMetricsRelayCheck(open)
  return null
}

const relay: PrometheusStatus = { available: true, connected: true, source: { kind: 'openobserve', via: 'local', matchedBy: 'id' } }
const down: PrometheusStatus = { available: false, connected: false, source: { kind: 'openobserve', via: 'local', matchedBy: 'id', unavailable: true, error: 'OpenObserve unavailable: connection refused' } }

async function settle() {
  await act(async () => { await new Promise((r) => setTimeout(r, 20)) })
}

it('checks the relay once each time Settings opens and keeps the answer', async () => {
  const checks: string[] = []
  vi.stubGlobal('fetch', vi.fn<typeof fetch>(async (input) => {
    const url = String(input)
    if (url.includes('check=true')) {
      checks.push(url)
      return new Response(JSON.stringify(down))
    }
    return new Response(JSON.stringify(client.getQueryData(['prometheus-status'])))
  }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity, refetchInterval: false } } })
  client.setQueryData(['prometheus-status'], relay)
  const root = createRoot(document.createElement('div'))
  const render = (open: boolean) => act(async () => root.render(<QueryClientProvider client={client}><Settings open={open} /></QueryClientProvider>))

  await render(false)
  await settle()
  expect(checks).toHaveLength(0)

  await render(true)
  await settle()
  await render(true)
  await settle()
  expect(checks).toHaveLength(1)
  expect(client.getQueryData<PrometheusStatus>(['prometheus-status'])?.source?.unavailable).toBe(true)

  await render(false)
  await render(true)
  await settle()
  expect(checks).toHaveLength(2)
  act(() => root.unmount())
  vi.unstubAllGlobals()
})

it('never checks when metrics do not come through a relay', async () => {
  const fetchMock = vi.fn<typeof fetch>(async () => new Response(JSON.stringify({ available: false, connected: false })))
  vi.stubGlobal('fetch', fetchMock)
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity, refetchInterval: false } } })
  client.setQueryData(['prometheus-status'], { available: false, connected: false })
  const root = createRoot(document.createElement('div'))
  await act(async () => root.render(<QueryClientProvider client={client}><Settings open /></QueryClientProvider>))
  await settle()
  expect(fetchMock.mock.calls.some(([u]) => String(u).includes('check=true'))).toBe(false)
  act(() => root.unmount())
  vi.unstubAllGlobals()
})
