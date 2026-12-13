// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ApiError, helmInventoryRefetchInterval, observedHelmReleaseRefetchInterval, useHelmInventory, usePrefetchHelmInventory } from './client'
import type { HelmInventory, ObservedHelmReleaseDetail } from '../types'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

vi.mock('../context/ConnectionContext', () => ({ useClusterConnected: () => true, useConnection: () => ({ connection: { state: 'connected' } }) }))

type Seen = { data?: HelmInventory; error: unknown }

const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

let root: Root | undefined

afterEach(() => {
  act(() => root?.unmount())
  root = undefined
  vi.unstubAllGlobals()
})

async function readInventory(features: Record<string, boolean>, routes: Record<string, () => Response>) {
  const paths: string[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const path = new URL(String(input), 'http://radar.test').pathname
    paths.push(path)
    if (path.endsWith('/capabilities')) return json(200, { features })
    const route = Object.keys(routes).find((key) => path.endsWith(key))
    return route ? routes[route]() : json(200, {})
  }))
  const seen: Seen = { error: null }
  function Probe() {
    const { data, error } = useHelmInventory([])
    seen.data = data
    seen.error = error
    return null
  }
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  root = createRoot(document.createElement('div'))
  await act(async () => {
    root!.render(<QueryClientProvider client={client}><Probe /></QueryClientProvider>)
  })
  await vi.waitFor(() => expect(seen.data !== undefined || seen.error !== null).toBe(true))
  return { seen, paths }
}

describe('useHelmInventory', () => {
  it('reads the inventory from a Radar that advertises it', async () => {
    const inventory: HelmInventory = { releases: [], observed: [{ name: 'api', namespace: 'apps', resourceCount: 1 }], storageDenied: { extent: 'all' } }
    const { seen, paths } = await readInventory({ helmInventory: true }, { '/helm/inventory': () => json(200, inventory) })
    expect(seen.data).toEqual(inventory)
    expect(paths.some((path) => path.endsWith('/helm/releases'))).toBe(false)
  })

  it('reads the release list from an older Radar, which is the whole answer', async () => {
    const release = { name: 'api', namespace: 'apps', chart: 'c', chartVersion: '1', appVersion: '1', status: 'deployed', revision: 1, updated: '2026-01-01T00:00:00Z' }
    const { seen, paths } = await readInventory({}, { '/helm/releases': () => json(200, [release]) })
    expect(seen.data).toEqual({ releases: [release], observed: [] })
    expect(paths.some((path) => path.includes('/helm/inventory'))).toBe(false)
  })

  it('keeps an older Radar’s denial an error', async () => {
    const { seen } = await readInventory({}, { '/helm/releases': () => json(403, { error: 'insufficient permissions to list Helm releases' }) })
    expect(seen.data).toBeUndefined()
    expect((seen.error as { status?: number }).status).toBe(403)
  })
})

describe('helmInventoryRefetchInterval', () => {
  const withGap = (action: string): HelmInventory => ({ releases: [], observed: [], objectCoverage: { gaps: [{ code: 'x', action }] } as unknown as HelmInventory['objectCoverage'] })

  it('leaves a settled list alone', () => {
    expect(helmInventoryRefetchInterval(undefined, 0)).toBe(false)
    expect(helmInventoryRefetchInterval({}, 0)).toBe(false)
    expect(helmInventoryRefetchInterval(withGap('grant_access'), 0)).toBe(false)
  })

  it('follows both gaps that can clear by themselves', () => {
    expect(helmInventoryRefetchInterval(withGap('retry'), 0)).toBe(5000)
    expect(helmInventoryRefetchInterval(withGap('wait'), 0)).toBe(5000)
  })

  it('slows down, without stopping, once a gap outlasts the quick retries', () => {
    expect(helmInventoryRefetchInterval(withGap('retry'), 24)).toBe(60000)
    expect(helmInventoryRefetchInterval(withGap('wait'), 500)).toBe(60000)
  })
})

describe('observedHelmReleaseRefetchInterval', () => {
  const detail = (action?: string) =>
    ({ name: 'web', namespace: 'apps', resourceCount: 1, objectCoverage: { gaps: action ? [{ code: 'x', action }] : [] } }) as unknown as ObservedHelmReleaseDetail

  it('rereads a settled drawer only once a minute, since each read walks every object', () => {
    expect(observedHelmReleaseRefetchInterval(detail(), 3, null)).toBe(60000)
  })

  it('follows the list while objects settle', () => {
    expect(observedHelmReleaseRefetchInterval(detail('retry'), 0, null)).toBe(5000)
  })

  it('retries a retryable error and stops on a stable one', () => {
    expect(observedHelmReleaseRefetchInterval(undefined, 0, new ApiError('busy', 503))).toBe(15000)
    expect(observedHelmReleaseRefetchInterval(undefined, 0, new ApiError('gone', 404))).toBe(false)
  })
})

describe('usePrefetchHelmInventory', () => {
  it('reads the inventory once and never polls it on its own', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    try {
      const paths: string[] = []
      vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
        const path = new URL(String(input), 'http://radar.test').pathname
        paths.push(path)
        if (path.endsWith('/capabilities')) return json(200, { features: { helmInventory: true } })
        return json(200, { releases: [], observed: [] })
      }))
      function Probe() {
        usePrefetchHelmInventory([])
        return null
      }
      const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
      root = createRoot(document.createElement('div'))
      await act(async () => {
        root!.render(<QueryClientProvider client={client}><Probe /></QueryClientProvider>)
      })
      await vi.waitFor(() => expect(paths.filter((p) => p.endsWith('/helm/inventory'))).toHaveLength(1))
      await act(async () => { await vi.advanceTimersByTimeAsync(5 * 60_000) })
      expect(paths.filter((p) => p.endsWith('/helm/inventory'))).toHaveLength(1)
    } finally {
      vi.useRealTimers()
    }
  })

  it('cancels a read whose scope the picker replaced', async () => {
    const signals: Record<string, AbortSignal | undefined> = {}
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), 'http://radar.test')
      if (url.pathname.endsWith('/capabilities')) return json(200, { features: { helmInventory: true } })
      signals[url.searchParams.get('namespaces') ?? ''] = init?.signal ?? undefined
      return new Promise<Response>(() => {})
    }))
    function Probe({ namespaces }: { namespaces: string[] }) {
      usePrefetchHelmInventory(namespaces)
      return null
    }
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    root = createRoot(document.createElement('div'))
    await act(async () => { root!.render(<QueryClientProvider client={client}><Probe namespaces={['team-a']} /></QueryClientProvider>) })
    await vi.waitFor(() => expect(signals['team-a']).toBeDefined())
    await act(async () => { root!.render(<QueryClientProvider client={client}><Probe namespaces={['team-b']} /></QueryClientProvider>) })
    await vi.waitFor(() => expect(signals['team-a']?.aborted).toBe(true))
  })

  it('leaves a failed early read for Home’s card to retry at its next poll, not on mount', async () => {
    const paths: string[] = []
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const path = new URL(String(input), 'http://radar.test').pathname
      paths.push(path)
      if (path.endsWith('/capabilities')) return json(200, { features: { helmInventory: true } })
      return json(500, { error: 'boom' })
    }))
    const seen: { failed?: boolean } = {}
    function Early() {
      usePrefetchHelmInventory([])
      return null
    }
    function Card() {
      seen.failed = useHelmInventory([], { poll: true }).isError
      return null
    }
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    root = createRoot(document.createElement('div'))
    const inventoryReads = () => paths.filter((p) => p.endsWith('/helm/inventory')).length
    await act(async () => { root!.render(<QueryClientProvider client={client}><Early /></QueryClientProvider>) })
    await vi.waitFor(() => expect(client.getQueryState(['helm-releases', [], true])?.status).toBe('error'))
    await act(async () => { root!.render(<QueryClientProvider client={client}><Early /><Card /></QueryClientProvider>) })
    await act(async () => { await new Promise((r) => setTimeout(r, 50)) })
    expect(seen.failed).toBe(true)
    expect(inventoryReads()).toBe(1)
  })
})
