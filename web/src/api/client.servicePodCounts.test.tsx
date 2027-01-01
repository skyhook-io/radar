// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, expect, it, vi } from 'vitest'
import { useServicePodCounts } from './client'
import { setApiBase } from './config'

afterEach(() => {
  setApiBase('/api')
  vi.unstubAllGlobals()
})

const json = (body: unknown) => new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } })

it('reports a failed refresh, never shows one cluster\'s counts for another, and never asks a Radar without them', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  setApiBase('/c/east/api')
  const asked: string[] = []
  let restarting = false
  vi.stubGlobal('fetch', vi.fn(async (input: string) => {
    const url = new URL(input, 'http://localhost')
    if (url.pathname.endsWith('/pod-counts')) asked.push(url.pathname + url.search)
    const east = url.pathname.startsWith('/c/east/')
    if (url.pathname.endsWith('/capabilities')) return json({ features: east ? { servicePodCounts: true } : {} })
    if (url.pathname.endsWith('/version')) return json({ currentVersion: 'v1.25.0' })
    if (!east) return new Response('404 page not found\n', { status: 404, headers: { 'Content-Type': 'text/plain' } })
    if (restarting) return new Response(JSON.stringify({ error: 'still connecting', error_code: 'cluster_connecting' }), { status: 503, headers: { 'Content-Type': 'application/json' } })
    return json({ counts: { 'shop/web': { ready: 1, total: 3 } } })
  }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const seen: unknown[] = []
  let result!: ReturnType<typeof useServicePodCounts>
  function Probe() {
    result = useServicePodCounts(['shop'])
    seen.push(result.data)
    return null
  }
  const root = createRoot(document.createElement('div'))
  const render = () => act(async () => { root.render(<QueryClientProvider client={client}><Probe /></QueryClientProvider>) })
  try {
    await render()
    await vi.waitFor(() => expect(result.data?.counts['shop/web']).toEqual({ ready: 1, total: 3 }))
    restarting = true
    act(() => { void result.refetch() })
    await vi.waitFor(() => expect(result.isError).toBe(true), { timeout: 4000 }) // the list then drops the old numbers
    asked.length = 0
    setApiBase('/c/west/api')
    client.removeQueries({ queryKey: ['capabilities'] })
    seen.length = 0
    await render()
    await vi.waitFor(() => expect(result.error?.message).toMatch(/Radar/))
    expect(seen.every(data => data === undefined)).toBe(true)
    expect(asked.filter(path => path.startsWith('/c/west/'))).toEqual([])
  } finally {
    act(() => root.unmount())
    client.clear()
  }
})
