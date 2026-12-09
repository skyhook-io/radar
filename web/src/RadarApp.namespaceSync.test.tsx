// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient } from '@tanstack/react-query'
import { describe, expect, it, vi } from 'vitest'
import { getApiBase, setApiBase } from './api/config'
import { enqueueNamespaceWrite } from './utils/namespaceWriteCoordinator'
import { RadarApp } from './RadarApp'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
if (typeof Element !== 'undefined' && !Element.prototype.scrollIntoView) {
  Element.prototype.scrollIntoView = () => {}
}

function makeNamespaceSyncHarness(contextName: string) {
  let actives: string[] = []
  const namespacePosts: string[][] = []
  const pendingResolvers: Array<{ namespaces: string[]; resolve: () => void }> = []
  let holdNextPost = false

  const scopeResponse = (overrideActives?: string[]) => {
    const current = overrideActives ?? actives
    return {
      actives: current,
      accessibleNamespaces: ['default', 'ml', 'payments'],
      deniedNamespaces: [],
      authoritative: true,
      mode: current.length > 0 ? 'namespace' : 'cluster-wide',
      cacheScoped: false,
      namespaceRescope: false,
      canClearNamespace: true,
      context: contextName,
      accessChecked: true,
      kubeconfigNamespace: '',
    }
  }

  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url
    if (url.includes('/api/capabilities')) {
      return Response.json({ exec: false, logs: false, portForward: false, features: {} })
    }
    if (url.includes('/api/health')) {
      return Response.json({ status: 'ok', connected: true, context: contextName })
    }
    if (url.includes('/api/connection')) {
      return Response.json({ state: 'connected', context: contextName })
    }
    if (url.includes('/api/contexts')) {
      return Response.json([{ name: contextName, isCurrent: true }])
    }
    if (url.includes('/api/api-resources')) {
      return Response.json([])
    }
    if (url.includes('/api/cluster/namespace')) {
      if (init?.method === 'POST') {
        const body = JSON.parse(String(init.body ?? '{}')) as { namespaces?: string[] }
        const requested = body.namespaces ?? []
        namespacePosts.push(requested)
        if (holdNextPost) {
          holdNextPost = false
          await new Promise<void>((resolve) => {
            pendingResolvers.push({ namespaces: requested, resolve })
          })
          return Response.json(scopeResponse(requested))
        }
        actives = requested
        return Response.json(scopeResponse())
      }
      return Response.json(scopeResponse())
    }
    if (url.includes('/api/namespaces')) {
      return Response.json([{ name: 'default' }, { name: 'ml' }, { name: 'payments' }])
    }
    if (url.includes('/api/dashboard')) {
      return Response.json({ cluster: { name: contextName }, resourceCounts: {} })
    }
    if (url.includes('/api/issues')) {
      return Response.json({ issues: [], summary: { total: 0 } })
    }
    return Response.json({})
  })

  return {
    fetchMock,
    namespacePosts,
    holdNextPost: () => {
      holdNextPost = true
    },
    resolvePending: (index = 0) => {
      pendingResolvers[index]?.resolve()
    },
  }
}

async function flush(ticks = 6) {
  for (let i = 0; i < ticks; i++) {
    await act(async () => {
      await new Promise((r) => setTimeout(r, 12))
    })
  }
}

describe('RadarApp non-GPU namespace URL synchronization', () => {
  it('syncs Pop navigation across non-GPU views and settles URL + scope without reverting', async () => {
    sessionStorage.clear()
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const host = document.createElement('div')
    document.body.appendChild(host)
    const root = createRoot(host)
    const harness = makeNamespaceSyncHarness('ns-sync-pop')

    vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }))
    vi.stubGlobal('EventSource', class extends EventTarget { close() {} })
    vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
    vi.stubGlobal('fetch', harness.fetchMock)

    window.history.replaceState({}, '', '/resources')
    try {
      await act(async () => {
        root.render(<RadarApp router="browser" queryClient={client} />)
      })
      await flush()

      // Navigate forward via history pushState + popstate simulating a bookmark/link to ?namespaces=ml,
      // then navigate Back and verify state and server scope both return cleanly to all namespaces.
      await act(async () => {
        window.history.pushState({}, '', '/resources?namespaces=ml')
        window.dispatchEvent(new PopStateEvent('popstate'))
      })
      await flush()
      expect(window.location.search).toContain('namespaces=ml')
      expect(harness.namespacePosts).toContainEqual(['ml'])
      expect(client.getQueryData<{ actives: string[] }>(['namespace-scope'])?.actives).toEqual(['ml'])

      await act(async () => {
        window.history.back()
      })
      await flush()
      expect(new URLSearchParams(window.location.search).get('namespaces')).toBeNull()
      expect(harness.namespacePosts).toContainEqual([])
      expect(client.getQueryData<{ actives: string[] }>(['namespace-scope'])?.actives).toEqual([])
    } finally {
      act(() => root.unmount())
      host.remove()
      client.clear()
      sessionStorage.clear()
      vi.unstubAllGlobals()
    }
  })

  it('keeps the latest selection when two rapid namespace switches resolve out of order', async () => {
    sessionStorage.clear()
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const host = document.createElement('div')
    document.body.appendChild(host)
    const root = createRoot(host)
    const harness = makeNamespaceSyncHarness('ns-sync-rapid')

    vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }))
    vi.stubGlobal('EventSource', class extends EventTarget { close() {} })
    vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
    vi.stubGlobal('fetch', harness.fetchMock)

    window.history.replaceState({}, '', '/resources')
    try {
      await act(async () => {
        root.render(<RadarApp router="browser" queryClient={client} />)
      })
      await flush()

      // First switch (`ml`) stalls in-flight while a second switch (`payments`) is queued.
      harness.holdNextPost()
      await act(async () => {
        window.history.pushState({}, '', '/resources?namespaces=ml')
        window.dispatchEvent(new PopStateEvent('popstate'))
      })
      await flush(3)

      await act(async () => {
        window.history.pushState({}, '', '/resources?namespaces=payments')
        window.dispatchEvent(new PopStateEvent('popstate'))
      })
      await flush(3)
      expect(new URLSearchParams(window.location.search).get('namespaces')).toBe('payments')

      // Once the stalled first POST resolves, the coalesced `payments` POST flushes
      // in order so both the client cache and server preference settle on `payments`.
      await act(async () => {
        harness.resolvePending(0)
      })
      await flush(6)
      expect(harness.namespacePosts).toEqual([['ml'], ['payments']])
      expect(new URLSearchParams(window.location.search).get('namespaces')).toBe('payments')
      expect(client.getQueryData<{ actives: string[] }>(['namespace-scope'])?.actives).toEqual(['payments'])
    } finally {
      act(() => root.unmount())
      host.remove()
      client.clear()
      sessionStorage.clear()
      vi.unstubAllGlobals()
    }
  })

  it('preserves host query params under MemoryRouter without reading window.location.search', async () => {
    sessionStorage.clear()
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const host = document.createElement('div')
    document.body.appendChild(host)
    const root = createRoot(host)
    const harness = makeNamespaceSyncHarness('ns-sync-memory')

    vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }))
    vi.stubGlobal('EventSource', class extends EventTarget { close() {} })
    vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
    vi.stubGlobal('fetch', harness.fetchMock)

    // Set an unrelated host window URL to verify MemoryRouter never reads window.location.search.
    window.history.replaceState({}, '', '/host-embed?host-only=1&namespaces=wrong')
    try {
      await act(async () => {
        root.render(
          <RadarApp
            router="memory"
            initialPath="/issues?ai-run=xyz&namespaces=ml"
            navSlots={{ embedded: true }}
            queryClient={client}
          />,
        )
      })
      await flush()

      expect(harness.namespacePosts).toContainEqual(['ml'])
      expect(harness.namespacePosts).not.toContainEqual(['wrong'])
      expect(client.getQueryData<{ actives: string[] }>(['namespace-scope'])?.actives).toEqual(['ml'])
    } finally {
      act(() => root.unmount())
      host.remove()
      client.clear()
      sessionStorage.clear()
      vi.unstubAllGlobals()
    }
  })

  it('discards a queued history write when an independent NamespaceSwitcher update supersedes it', async () => {
    sessionStorage.clear()
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const host = document.createElement('div')
    document.body.appendChild(host)
    const root = createRoot(host)
    const harness = makeNamespaceSyncHarness('ns-sync-picker-wins')

    vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }))
    vi.stubGlobal('EventSource', class extends EventTarget { close() {} })
    vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
    vi.stubGlobal('fetch', harness.fetchMock)

    window.history.replaceState({}, '', '/resources')
    try {
      await act(async () => {
        root.render(<RadarApp router="browser" queryClient={client} />)
      })
      await flush()

      // 1. Stalled history navigation to `ml`, followed by queued history navigation to `payments`.
      harness.holdNextPost()
      await act(async () => {
        window.history.pushState({}, '', '/resources?namespaces=ml')
        window.dispatchEvent(new PopStateEvent('popstate'))
      })
      await flush(3)

      await act(async () => {
        window.history.pushState({}, '', '/resources?namespaces=payments')
        window.dispatchEvent(new PopStateEvent('popstate'))
      })
      await flush(2)

      // 2. Simulate an independent header NamespaceSwitcher mutation succeeding with `default`
      //    updating ['namespace-scope'] while `ml` is still in flight.
      await act(async () => {
        client.setQueryData(['namespace-scope'], {
          actives: ['default'],
          accessibleNamespaces: ['default', 'ml', 'payments'],
          deniedNamespaces: [],
          authoritative: true,
          mode: 'namespace',
          cacheScoped: false,
          namespaceRescope: false,
          canClearNamespace: true,
          context: 'ns-sync-picker-wins',
          accessChecked: true,
          kubeconfigNamespace: '',
        })
      })
      await flush(3)

      // 3. When the older `ml` POST settles, the stale queued `payments` write must be discarded
      //    so the newer `default` preference is never overwritten.
      await act(async () => {
        harness.resolvePending(0)
      })
      await flush(6)
      expect(harness.namespacePosts).toEqual([['ml']])
      expect(harness.namespacePosts).not.toContainEqual(['payments'])
    } finally {
      act(() => root.unmount())
      host.remove()
      client.clear()
      sessionStorage.clear()
      vi.unstubAllGlobals()
    }
  })

  it('replaces a queued history write with a real header NamespaceSwitcher pick made while the first POST is still pending', async () => {
    sessionStorage.clear()
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const host = document.createElement('div')
    document.body.appendChild(host)
    const root = createRoot(host)
    const harness = makeNamespaceSyncHarness('ns-sync-real-picker-race')

    vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }))
    vi.stubGlobal('EventSource', class extends EventTarget { close() {} })
    vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
    vi.stubGlobal('fetch', harness.fetchMock)

    window.history.replaceState({}, '', '/resources')
    try {
      await act(async () => {
        root.render(<RadarApp router="browser" queryClient={client} />)
      })
      await flush()

      // 1. URL write A (`ml`) stalls in flight.
      harness.holdNextPost()
      await act(async () => {
        window.history.pushState({}, '', '/resources?namespaces=ml')
        window.dispatchEvent(new PopStateEvent('popstate'))
      })
      await flush(3)
      expect(harness.namespacePosts).toEqual([['ml']])

      // 2. History navigation queues write B (`payments`) behind A.
      await act(async () => {
        window.history.pushState({}, '', '/resources?namespaces=payments')
        window.dispatchEvent(new PopStateEvent('popstate'))
      })
      await flush(2)
      expect(harness.namespacePosts).toEqual([['ml']])

      // 3. Before A resolves, select C (`default`) in the real header NamespaceSwitcher.
      const trigger = [...host.querySelectorAll('button')].find((b) =>
        b.textContent?.includes('All namespaces'),
      )
      expect(trigger).toBeTruthy()
      await act(async () => {
        trigger!.click()
      })
      await flush(2)

      const defaultLabel = [...document.body.querySelectorAll('label')].find(
        (l) => l.textContent?.trim() === 'default',
      )
      const defaultCheckbox = defaultLabel?.querySelector('input[type="checkbox"]') as HTMLInputElement | null
      expect(defaultCheckbox).toBeTruthy()
      await act(async () => {
        defaultCheckbox!.click()
      })
      const doneBtn = [...document.body.querySelectorAll('button')].find(
        (b) => b.textContent?.trim() === 'Done',
      )
      expect(doneBtn).toBeTruthy()
      harness.holdNextPost()
      await act(async () => {
        doneBtn!.click()
      })
      await flush(2)

      // 4. Resolve A (`ml`): the coordinator must dispatch C (`default`), never stale B (`payments`).
      await act(async () => {
        harness.resolvePending(0)
      })
      await flush(4)
      expect(harness.namespacePosts).toEqual([['ml'], ['default']])

      // 5. Resolve C (`default`): server cache, state, and URL all settle on `default`.
      await act(async () => {
        harness.resolvePending(1)
      })
      await flush(6)
      expect(harness.namespacePosts).toEqual([['ml'], ['default']])
      expect(client.getQueryData<{ actives: string[] }>(['namespace-scope'])?.actives).toEqual(['default'])
      expect(new URLSearchParams(window.location.search).get('namespaces')).toBe('default')
    } finally {
      act(() => root.unmount())
      host.remove()
      client.clear()
      sessionStorage.clear()
      vi.unstubAllGlobals()
    }
  })

  it('discards a queued cluster-A namespace write when Hub switches apiBase to cluster B mid-flight', async () => {
    const prevBase = getApiBase()
    setApiBase('/c/cluster-a/api')
    const dispatched: Array<{ base: string; namespaces: string[] }> = []
    let releaseFirst!: () => void
    try {
      const p1 = enqueueNamespaceWrite({
        namespaces: ['ml'],
        run: () =>
          new Promise<void>((resolve) => {
            dispatched.push({ base: getApiBase(), namespaces: ['ml'] })
            releaseFirst = resolve
          }),
      })
      const p2 = enqueueNamespaceWrite({
        namespaces: ['payments'],
        run: async () => {
          dispatched.push({ base: getApiBase(), namespaces: ['payments'] })
        },
      })

      // Hub switches clusters while cluster-A's first write is still in flight.
      setApiBase('/c/cluster-b/api')
      releaseFirst()
      await Promise.all([p1, p2])

      expect(dispatched).toEqual([{ base: '/c/cluster-a/api', namespaces: ['ml'] }])
    } finally {
      setApiBase(prevBase)
    }
  })

  it('lets a clear-all write supersede a queued Back write behind an in-flight switch', async () => {
    const dispatched: string[][] = []
    let releaseFirst!: () => void
    const p1 = enqueueNamespaceWrite({
      namespaces: ['ml'],
      run: () =>
        new Promise<void>((resolve) => {
          dispatched.push(['ml'])
          releaseFirst = resolve
        }),
    })
    const p2 = enqueueNamespaceWrite({
      namespaces: ['payments'],
      run: async () => {
        dispatched.push(['payments'])
      },
    })
    const pClear = enqueueNamespaceWrite({
      namespaces: [],
      run: async () => {
        dispatched.push([])
      },
    })
    releaseFirst()
    await Promise.all([p1, p2, pClear])
    expect(dispatched).toEqual([['ml'], []])
  })
})
