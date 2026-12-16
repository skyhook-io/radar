// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient } from '@tanstack/react-query'
import { expect, it, vi } from 'vitest'
import { RadarApp } from './RadarApp'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

async function flushQueries(ticks = 6, delayMs = 10) {
  for (let i = 0; i < ticks; i++) {
    await act(async () => {
      await new Promise((r) => setTimeout(r, delayMs))
    })
  }
}

interface MountGPUsAppOptions {
  router: 'memory' | 'browser'
  initialPath?: string
  browserPath?: string
  embedded?: boolean
  context: string
  namespaces?: string[]
  matchMedia?: (query: string) => MediaQueryList
  onFetch?: (
    url: string,
    init?: RequestInit,
  ) => Response | Promise<Response | undefined> | undefined
}

async function mountGPUsApp(opts: MountGPUsAppOptions) {
  sessionStorage.clear()
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const host = document.createElement('div')
  document.body.appendChild(host)
  const root = createRoot(host)
  const namespaces = opts.namespaces ?? ['default', 'ml']

  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url
    const custom = await opts.onFetch?.(url, init)
    if (custom) return custom
    if (url.includes('/api/capabilities')) {
      return Response.json({
        exec: false,
        logs: false,
        portForward: false,
        features: { gpuWorkspace: true },
      })
    }
    if (url.includes('/api/health')) {
      return Response.json({ status: 'ok', connected: true, context: opts.context })
    }
    if (url.includes('/api/connection')) {
      return Response.json({ state: 'connected', context: opts.context })
    }
    if (url.includes('/api/contexts')) {
      return Response.json([{ name: opts.context, isCurrent: true }])
    }
    if (url.includes('/api/api-resources')) return Response.json([])
    if (url.includes('/api/namespaces')) {
      return Response.json(namespaces.map((name) => ({ name })))
    }
    if (url.includes('/api/dashboard')) {
      return Response.json({ cluster: { name: opts.context } })
    }
    return Response.json({})
  })

  vi.stubGlobal(
    'matchMedia',
    opts.matchMedia ?? (() => ({ matches: false, addEventListener() {}, removeEventListener() {} })),
  )
  vi.stubGlobal('EventSource', class extends EventTarget { close() {} })
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
  vi.stubGlobal('fetch', fetchMock)

  if (opts.browserPath !== undefined) {
    window.history.replaceState({}, '', opts.browserPath)
  }

  await act(async () => {
    root.render(
      <RadarApp
        router={opts.router}
        initialPath={opts.initialPath}
        navSlots={opts.embedded !== undefined ? { embedded: opts.embedded } : undefined}
        queryClient={client}
      />,
    )
  })

  return {
    host,
    fetchMock,
    cleanup() {
      act(() => root.unmount())
      host.remove()
      client.clear()
      sessionStorage.clear()
      vi.unstubAllGlobals()
    },
  }
}

function makeNamespaceScope(context: string, actives: string[], accessibleNamespaces: string[]) {
  return {
    actives,
    accessibleNamespaces,
    deniedNamespaces: [],
    authoritative: true,
    mode: actives.length > 0 ? 'namespace' : 'cluster-wide',
    cacheScoped: false,
    namespaceRescope: false,
    canClearNamespace: true,
    context,
    accessChecked: true,
    kubeconfigNamespace: '',
  }
}

it.each(['memory', 'browser', 'browser-back'] as const)(
  '%s router namespace drill-down from GPUs Overview uses local ?ns= without mutating global picker',
  async (mode) => {
    const context = `demo-cluster-${mode}`
    const workspacePayload = {
      context: 'demo-cluster',
      generatedAt: '2026-12-09T00:00:00Z',
      discovered: true,
      discoverySources: ['nodes', 'pods'],
      coverage: { nodes: { state: 'full' }, pods: { state: 'full' } },
      physicalInventory: { total: { value: 8, certainty: 'exact' }, provableNodes: 1, observedGpuNodes: 1 },
      classes: [
        {
          id: 'gpu:nvidia:h100:exclusive:nvidia.com/gpu',
          family: 'gpu',
          vendor: 'nvidia',
          product: 'NVIDIA H100',
          sharing: 'exclusive',
          resourceKey: 'nvidia.com/gpu',
          unit: 'gpu',
          unitLabel: 'GPUs',
          nodes: { value: 1, certainty: 'exact' },
          singleNodeName: 'gpu-1',
          allocatable: { value: 8, certainty: 'exact' },
          requested: { value: 4, certainty: 'exact' },
          unallocated: { value: 4, certainty: 'exact' },
          attentionCount: 0,
        },
      ],
      attention: [],
      attentionTotal: 0,
      attentionLowerBound: false,
      deviceAttentionCount: 0,
      workloadAttentionCount: 0,
      waiting: {
        unscheduledGpuPods: { value: 0, certainty: 'exact' },
      },
      workloadsInScope: { total: 1, attentionCount: 0, lowerBound: false, selectedNamespaces: [] },
      holders: {
        byWorkload: [
          {
            ref: { kind: 'Deployment', group: 'apps', namespace: 'ml', name: 'trainer' },
            gpus: 4,
            product: 'NVIDIA H100',
            pods: 1,
          },
        ],
        byNamespace: [{ namespace: 'ml', gpus: 4, product: 'NVIDIA H100', pods: 1, workloads: 1 }],
        totalWorkloads: 1,
        totalNamespaces: 1,
        lowerBound: false,
      },
      capacityDemandAccessible: true,
    }
    const workloadsPayload = {
      context: 'demo-cluster',
      generatedAt: '2026-12-09T00:00:00Z',
      items: [
        {
          id: 'apps/Deployment/ml/trainer',
          ref: { kind: 'Deployment', group: 'apps', namespace: 'ml', name: 'trainer' },
          requests: [
            {
              id: 'req-h100',
              classId: 'gpu:nvidia:h100:exclusive:nvidia.com/gpu',
              product: 'NVIDIA H100',
              sharing: 'exclusive',
              resourceKey: 'nvidia.com/gpu',
              quantity: 4,
              unit: 'gpu',
              unitLabel: 'GPUs',
            },
          ],
          podCount: 1,
          runningPods: 1,
          pendingPods: 0,
          unknownPods: 0,
          status: 'running',
          nodes: ['gpu-1'],
          nodeCount: 1,
          issues: [],
        },
      ],
      total: 1,
      visibleTotal: 1,
      limit: 50,
      offset: 0,
      hasMore: false,
      classes: workspacePayload.classes,
      selectedNamespaces: ['ml'],
      coverage: { nodes: { state: 'full' }, pods: { state: 'full' } },
    }

    const namespacePosts: string[][] = []
    const app = await mountGPUsApp({
      router: mode === 'memory' ? 'memory' : 'browser',
      initialPath: '/gpus?ai-run=abc',
      browserPath: mode !== 'memory' ? '/gpus?ai-run=abc' : undefined,
      embedded: mode === 'memory',
      context,
      onFetch(url, init) {
        if (url.includes('/api/cluster/namespace')) {
          if (init?.method === 'POST') {
            const body = JSON.parse(String(init.body ?? '{}')) as { namespaces?: string[] }
            namespacePosts.push(body.namespaces ?? [])
          }
          return Response.json(makeNamespaceScope(context, [], ['default', 'ml']))
        }
        if (url.includes('/api/gpus/workspace')) return Response.json(workspacePayload)
        if (url.includes('/api/gpus/workloads')) return Response.json(workloadsPayload)
        return undefined
      },
    })

    try {
      await flushQueries()

      // Switch Who holds GPUs toggle to "Namespace" and click the "ml" row.
      const byNamespaceBtn = await vi.waitFor(() => {
        const btn = [...app.host.querySelectorAll('button')].find(
          (b) => b.textContent?.trim() === 'Namespace',
        )
        expect(
          btn,
          `Namespace toggle not found; urls=${JSON.stringify(app.fetchMock.mock.calls.map(([u]) => String(u)))} text=${app.host.textContent?.slice(0, 400)}`,
        ).toBeTruthy()
        return btn!
      })
      await act(async () => {
        byNamespaceBtn!.click()
      })

      const mlRowBtn = [...app.host.querySelectorAll('button')].find(
        (b) => b.textContent?.includes('ml') && b.textContent?.includes('H100'),
      )
      expect(mlRowBtn).toBeTruthy()
      await act(async () => {
        mlRowBtn!.click()
      })
      await flushQueries()

      // Workloads tab must be active with local ?ns=ml, fetching ml workloads
      // without mutating the global Namespace Picker (zero POST /api/cluster/namespace).
      const activeTab = app.host.querySelector('nav[aria-label="GPUs sections"] [aria-current="page"]')
      expect(activeTab?.textContent?.trim()).toBe('Workloads')
      expect(namespacePosts).toEqual([])
      const workloadsReq = app.fetchMock.mock.calls.find(([url]) =>
        String(url).includes('/api/gpus/workloads') && String(url).includes('namespaces=ml'),
      )
      expect(workloadsReq).toBeTruthy()
      expect(app.host.textContent).toContain('Namespace: ml')

      if (mode !== 'memory') {
        expect(window.location.pathname).toBe('/gpus/workloads')
        expect(new URLSearchParams(window.location.search).get('ns')).toBe('ml')
        expect(new URLSearchParams(window.location.search).get('namespaces')).toBeNull()
        expect(new URLSearchParams(window.location.search).get('ai-run')).toBe('abc')
      }
      if (mode === 'browser-back') {
        await act(async () => {
          window.history.back()
          await new Promise((r) => setTimeout(r, 40))
        })
        expect(window.location.pathname).toBe('/gpus')
        expect(new URLSearchParams(window.location.search).get('ns')).toBeNull()
        expect(new URLSearchParams(window.location.search).get('namespaces')).toBeNull()
        expect(new URLSearchParams(window.location.search).get('ai-run')).toBe('abc')
        expect(namespacePosts).toEqual([])
      }
    } finally {
      app.cleanup()
    }
  },
)

it('uses phone-ready responsive container on mobile GPUs without forcing min-w-[800px]', async () => {
  const app = await mountGPUsApp({
    router: 'browser',
    browserPath: '/gpus',
    context: 'mobile-gpus',
    namespaces: ['ml'],
    matchMedia: (query) =>
      ({
        matches: query.includes('max-width: 639px') || query.includes('pointer: coarse'),
        media: query,
        addEventListener() {},
        removeEventListener() {},
        addListener() {},
        removeListener() {},
      }) as unknown as MediaQueryList,
    onFetch(url) {
      if (url.includes('/api/capabilities')) {
        return Response.json({
          exec: false,
          logs: false,
          portForward: false,
          deployment: { mode: 'local', clusterScoped: true },
          features: { gpuWorkspace: true },
          karpenter: { state: 'not_detected' },
        })
      }
      if (url.includes('/api/auth/me')) return Response.json({ authEnabled: false })
      if (url.includes('/api/portforwards')) return Response.json([])
      if (url.includes('/api/cluster/info')) return Response.json({ context: 'mobile-gpus', platform: 'gke' })
      if (url.includes('/api/cluster/namespace-scope')) {
        return Response.json(makeNamespaceScope('mobile-gpus', [], ['ml']))
      }
      if (url.includes('/api/gpus/workspace')) {
        return Response.json({
          context: 'mobile-gpus',
          generatedAt: '2026-12-09T00:00:00Z',
          discovered: true,
          discoverySources: ['nodes'],
          coverage: { nodes: { state: 'full' }, pods: { state: 'full' } },
          physicalInventory: { total: { value: 4, certainty: 'exact' }, provableNodes: 1, observedGpuNodes: 1 },
          classes: [],
          attention: [],
          attentionTotal: 0,
          attentionLowerBound: false,
          deviceAttentionCount: 0,
          workloadAttentionCount: 0,
          waiting: {
            unscheduledGpuPods: { value: 0, certainty: 'exact' },
          },
          capacityDemandAccessible: true,
        })
      }
      return undefined
    },
  })

  try {
    await flushQueries()
    expect(app.host.innerHTML).not.toContain('min-w-[800px]')
    const rootShell = app.host.firstElementChild as HTMLElement | null
    expect(rootShell?.style.minWidth).toBe('0px')
  } finally {
    app.cleanup()
  }
})

it.each(['browser', 'memory'] as const)(
  '%s router preserves bookmarked /gpus/workloads?ns=ml across delayed Namespace Picker hydration',
  async (mode) => {
    let resolveScope!: () => void
    const delayedScope = new Promise<void>((resolve) => {
      resolveScope = resolve
    })
    const workloadsUrls: string[] = []
    const app = await mountGPUsApp({
      router: mode,
      initialPath: '/gpus/workloads?ns=ml',
      // Simulate a Hub host page whose window.location differs from the MemoryRouter path.
      browserPath: mode === 'memory' ? '/hub/clusters/hydrate-cluster' : '/gpus/workloads?ns=ml',
      embedded: mode === 'memory',
      context: 'hydrate-cluster',
      async onFetch(url) {
        if (url.includes('/api/cluster/namespace')) {
          await delayedScope
          return Response.json(makeNamespaceScope('hydrate-cluster', ['default'], ['default', 'ml']))
        }
        if (url.includes('/api/gpus/workloads')) {
          workloadsUrls.push(url)
          return Response.json({
            context: 'hydrate-cluster',
            generatedAt: '2026-12-09T00:00:00Z',
            discovered: true,
            items: [],
            total: 0,
            visibleTotal: 1,
            limit: 50,
            offset: 0,
            hasMore: false,
            classes: [],
            selectedNamespaces: ['ml'],
            coverage: { nodes: { state: 'full' }, pods: { state: 'full' } },
          })
        }
        return undefined
      },
    })

    try {
      await flushQueries(4, 15)
      expect(workloadsUrls.some((u) => u.includes('namespaces=ml'))).toBe(true)

      // Now the saved ['default'] picker scope resolves late — it must NOT erase ?ns=ml.
      await act(async () => {
        resolveScope()
        await new Promise((r) => setTimeout(r, 40))
      })
      await flushQueries(4, 15)
      if (mode === 'browser') {
        expect(new URLSearchParams(window.location.search).get('ns')).toBe('ml')
      }
      expect(workloadsUrls.some((u) => u.includes('namespaces=default'))).toBe(false)
      expect(app.host.textContent).toContain('No GPU workloads in namespace ml')
    } finally {
      app.cleanup()
    }
  },
)

it.each(['memory', 'browser'] as const)(
  '%s router Open all Issues handoff from filtered /gpus clears filter once without oscillating',
  async (mode) => {
    const context = `issues-handoff-${mode}`
    const namespacePosts: string[][] = []
    let actives: string[] = ['payments']
    const app = await mountGPUsApp({
      router: mode,
      initialPath: '/gpus?namespaces=payments',
      browserPath: mode === 'memory' ? '/hub/clusters/issues-handoff' : '/gpus?namespaces=payments',
      embedded: mode === 'memory',
      context,
      namespaces: ['payments', 'ml'],
      onFetch(url, init) {
        if (url.includes('/api/cluster/namespace')) {
          if (init?.method === 'POST') {
            const body = JSON.parse(String(init.body ?? '{}')) as { namespaces?: string[] }
            namespacePosts.push(body.namespaces ?? [])
            actives = body.namespaces ?? []
          }
          return Response.json(makeNamespaceScope(context, actives, ['payments', 'ml']))
        }
        if (url.includes('/api/gpus/workspace')) {
          return Response.json({
            context,
            generatedAt: '2026-12-09T00:00:00Z',
            discovered: true,
            discoverySources: ['nodes', 'pods'],
            coverage: { nodes: { state: 'full' }, pods: { state: 'full' } },
            physicalInventory: { total: { value: 8, certainty: 'exact' }, provableNodes: 1, observedGpuNodes: 1 },
            classes: [],
            attention: [
              {
                id: 'iss-ml-1',
                severity: 'critical',
                category: 'workload',
                reason: 'Unschedulable',
                title: 'Pod unschedulable in ml',
                kind: 'Pod',
                namespace: 'ml',
                name: 'train-0',
              },
            ],
            attentionTotal: 55,
            attentionLowerBound: false,
            deviceAttentionCount: 0,
            workloadAttentionCount: 55,
            waiting: {
              unscheduledGpuPods: { value: 0, certainty: 'exact' },
            },
            capacityDemandAccessible: true,
          })
        }
        if (url.includes('/api/issues')) {
          return Response.json({ issues: [], summary: { total: 0, critical: 0, warning: 0 } })
        }
        return undefined
      },
    })

    try {
      await flushQueries()

      const openAllBtn = [...app.host.querySelectorAll('button')].find((b) =>
        b.textContent?.includes('Open all Issues (clears filter)'),
      )
      expect(openAllBtn).toBeTruthy()
      await act(async () => {
        openAllBtn!.click()
      })
      await flushQueries(6, 15)

      // Exactly one clear write — zero oscillation back to ['payments'].
      expect(namespacePosts).toEqual([[]])
      expect(actives).toEqual([])
      if (mode === 'browser') {
        expect(window.location.pathname).toBe('/issues')
        expect(new URLSearchParams(window.location.search).get('namespaces')).toBeNull()
        await act(async () => {
          window.history.back()
          await new Promise((r) => setTimeout(r, 40))
        })
        await flushQueries(4, 15)
        expect(window.location.pathname).toBe('/gpus')
        expect(new URLSearchParams(window.location.search).get('namespaces')).toBe('payments')
      }
    } finally {
      app.cleanup()
    }
  },
)
