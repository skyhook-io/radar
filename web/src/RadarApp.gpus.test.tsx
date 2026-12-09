// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient } from '@tanstack/react-query'
import { expect, it, vi } from 'vitest'
import { RadarApp } from './RadarApp'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

it.each(['memory', 'browser', 'browser-back'] as const)(
  '%s router namespace drill-down from GPUs Overview uses local ?ns= without mutating global picker',
  async (mode) => {
    sessionStorage.clear()
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const host = document.createElement('div')
    document.body.appendChild(host)
    const root = createRoot(host)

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
      unscheduledGpuRequests: { value: 0, certainty: 'exact' },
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
  const scopeResponse = () => ({
    actives: [] as string[],
    accessibleNamespaces: ['default', 'ml'],
    deniedNamespaces: [],
    authoritative: true,
    mode: 'cluster-wide',
    cacheScoped: false,
    namespaceRescope: false,
    canClearNamespace: true,
    context: `demo-cluster-${mode}`,
    accessChecked: true,
    kubeconfigNamespace: '',
  })
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url
    if (url.includes('/api/capabilities')) {
      return Response.json({
        exec: false,
        logs: false,
        portForward: false,
        features: { gpuWorkspace: true },
      })
    }
    if (url.includes('/api/health')) {
      return Response.json({ status: 'ok', connected: true, context: `demo-cluster-${mode}` })
    }
    if (url.includes('/api/connection')) {
      return Response.json({ state: 'connected', context: `demo-cluster-${mode}` })
    }
    if (url.includes('/api/contexts')) {
      return Response.json([{ name: `demo-cluster-${mode}`, isCurrent: true }])
    }
    if (url.includes('/api/api-resources')) {
      return Response.json([])
    }
    if (url.includes('/api/cluster/namespace')) {
      if (init?.method === 'POST') {
        const body = JSON.parse(String(init.body ?? '{}')) as { namespaces?: string[] }
        namespacePosts.push(body.namespaces ?? [])
        return Response.json(scopeResponse())
      }
      return Response.json(scopeResponse())
    }
    if (url.includes('/api/namespaces')) {
      return Response.json([{ name: 'default' }, { name: 'ml' }])
    }
    if (url.includes('/api/gpus/workspace')) {
      return Response.json(workspacePayload)
    }
    if (url.includes('/api/gpus/workloads')) {
      return Response.json(workloadsPayload)
    }
    if (url.includes('/api/dashboard')) {
      return Response.json({ cluster: { name: 'demo-cluster' } })
    }
    return Response.json({})
  })

  vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }))
  vi.stubGlobal('EventSource', class extends EventTarget { close() {} })
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
  vi.stubGlobal('fetch', fetchMock)

  if (mode !== 'memory') {
    window.history.replaceState({}, '', '/gpus?ai-run=abc')
  }
  try {
    await act(async () => {
      root.render(
        <RadarApp
          router={mode === 'memory' ? 'memory' : 'browser'}
          initialPath="/gpus?ai-run=abc"
          navSlots={{ embedded: mode === 'memory' }}
          queryClient={client}
        />,
      )
    })
    // Flush initial queries.
    for (let i = 0; i < 6; i++) {
      await act(async () => {
        await new Promise((r) => setTimeout(r, 10))
      })
    }

    // Switch Who holds GPUs toggle to "Namespace" and click the "ml" row.
    const byNamespaceBtn = [...host.querySelectorAll('button')].find(
      (b) => b.textContent?.trim() === 'Namespace',
    )
    expect(
      byNamespaceBtn,
      `Namespace toggle not found; urls=${JSON.stringify(fetchMock.mock.calls.map(([u]) => String(u)))} text=${host.textContent?.slice(0, 400)}`,
    ).toBeTruthy()
    await act(async () => {
      byNamespaceBtn!.click()
    })

    const mlRowBtn = [...host.querySelectorAll('button')].find(
      (b) => b.textContent?.includes('ml') && b.textContent?.includes('H100'),
    )
    expect(mlRowBtn).toBeTruthy()
    await act(async () => {
      mlRowBtn!.click()
    })
    for (let i = 0; i < 6; i++) {
      await act(async () => {
        await new Promise((r) => setTimeout(r, 10))
      })
    }

    // Workloads tab must be active with local ?ns=ml, fetching ml workloads
    // without mutating the global Namespace Picker (zero POST /api/cluster/namespace).
    const activeTab = host.querySelector('nav[aria-label="GPUs sections"] [aria-current="page"]')
    expect(activeTab?.textContent?.trim()).toBe('Workloads')
    expect(namespacePosts).toEqual([])
    const workloadsReq = fetchMock.mock.calls.find(([url]) =>
      String(url).includes('/api/gpus/workloads') && String(url).includes('namespaces=ml'),
    )
    expect(workloadsReq).toBeTruthy()
    expect(host.textContent).toContain('Namespace: ml')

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
    act(() => root.unmount())
    host.remove()
    client.clear()
    sessionStorage.clear()
    vi.unstubAllGlobals()
  }
})

it('uses phone-ready responsive container on mobile GPUs without forcing min-w-[800px]', async () => {
  sessionStorage.clear()
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const host = document.createElement('div')
  document.body.appendChild(host)
  const root = createRoot(host)

  vi.stubGlobal('matchMedia', (query: string) => ({
    matches: query.includes('max-width: 639px') || query.includes('pointer: coarse'),
    media: query,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
  }))
  vi.stubGlobal('EventSource', class extends EventTarget { close() {} })
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url
    const json = (body: unknown) =>
      new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } })
    if (url.includes('/api/capabilities')) {
      return json({
        exec: false,
        logs: false,
        portForward: false,
        deployment: { mode: 'local', clusterScoped: true },
        features: { gpuWorkspace: true },
        karpenter: { state: 'not_detected' },
      })
    }
    if (url.includes('/api/auth/me')) return json({ authEnabled: false })
    if (url.includes('/api/health')) return json({ status: 'ok', connected: true, context: 'mobile-gpus' })
    if (url.includes('/api/connection')) return json({ state: 'connected', context: 'mobile-gpus' })
    if (url.includes('/api/contexts')) return json([{ name: 'mobile-gpus', isCurrent: true }])
    if (url.includes('/api/api-resources')) return json([])
    if (url.includes('/api/portforwards')) return json([])
    if (url.includes('/api/cluster/info')) return json({ context: 'mobile-gpus', platform: 'gke' })
    if (url.includes('/api/cluster/namespace-scope')) {
      return json({
        actives: [],
        accessibleNamespaces: ['ml'],
        deniedNamespaces: [],
        authoritative: true,
        mode: 'cluster-wide',
        cacheScoped: false,
        namespaceRescope: false,
        canClearNamespace: true,
        context: 'mobile-gpus',
        accessChecked: true,
        kubeconfigNamespace: '',
      })
    }
    if (url.includes('/api/namespaces')) return json([{ name: 'ml' }])
    if (url.includes('/api/gpus/workspace')) {
      return json({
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
          unscheduledGpuRequests: { value: 0, certainty: 'exact' },
        },
        capacityDemandAccessible: true,
      })
    }
    return json({})
  }))

  window.history.replaceState({}, '', '/gpus')
  try {
    await act(async () => {
      root.render(<RadarApp router="browser" queryClient={client} />)
    })
    for (let i = 0; i < 6; i++) {
      await act(async () => {
        await new Promise((r) => setTimeout(r, 10))
      })
    }
    expect(host.innerHTML).not.toContain('min-w-[800px]')
    const rootShell = host.firstElementChild as HTMLElement | null
    expect(rootShell?.style.minWidth).toBe('0px')
  } finally {
    act(() => root.unmount())
    host.remove()
    client.clear()
    sessionStorage.clear()
    vi.unstubAllGlobals()
  }
})

it.each(['browser', 'memory'] as const)(
  '%s router preserves bookmarked /gpus/workloads?ns=ml across delayed Namespace Picker hydration',
  async (mode) => {
  sessionStorage.clear()
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const host = document.createElement('div')
  document.body.appendChild(host)
  const root = createRoot(host)

  let resolveScope!: () => void
  const delayedScope = new Promise<void>((resolve) => {
    resolveScope = resolve
  })
  const workloadsUrls: string[] = []
  const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url
    if (url.includes('/api/capabilities')) {
      return Response.json({ exec: false, logs: false, portForward: false, features: { gpuWorkspace: true } })
    }
    if (url.includes('/api/health')) {
      return Response.json({ status: 'ok', connected: true, context: 'hydrate-cluster' })
    }
    if (url.includes('/api/connection')) {
      return Response.json({ state: 'connected', context: 'hydrate-cluster' })
    }
    if (url.includes('/api/contexts')) {
      return Response.json([{ name: 'hydrate-cluster', isCurrent: true }])
    }
    if (url.includes('/api/api-resources')) return Response.json([])
    if (url.includes('/api/namespaces')) return Response.json([{ name: 'default' }, { name: 'ml' }])
    if (url.includes('/api/cluster/namespace')) {
      await delayedScope
      return Response.json({
        actives: ['default'],
        accessibleNamespaces: ['default', 'ml'],
        deniedNamespaces: [],
        authoritative: true,
        mode: 'namespace',
        cacheScoped: false,
        namespaceRescope: false,
        canClearNamespace: true,
        context: 'hydrate-cluster',
        accessChecked: true,
        kubeconfigNamespace: '',
      })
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
    return Response.json({})
  })

  vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }))
  vi.stubGlobal('EventSource', class extends EventTarget { close() {} })
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
  vi.stubGlobal('fetch', fetchMock)

  if (mode === 'memory') {
    // Simulate a Hub host page whose window.location differs from the MemoryRouter path.
    window.history.replaceState({}, '', '/hub/clusters/hydrate-cluster')
  } else {
    window.history.replaceState({}, '', '/gpus/workloads?ns=ml')
  }
  try {
    await act(async () => {
      root.render(
        <RadarApp
          router={mode}
          initialPath="/gpus/workloads?ns=ml"
          navSlots={{ embedded: mode === 'memory' }}
          queryClient={client}
        />,
      )
    })
    for (let i = 0; i < 4; i++) {
      await act(async () => {
        await new Promise((r) => setTimeout(r, 15))
      })
    }
    expect(workloadsUrls.some((u) => u.includes('namespaces=ml'))).toBe(true)

    // Now the saved ['default'] picker scope resolves late — it must NOT erase ?ns=ml.
    await act(async () => {
      resolveScope()
      await new Promise((r) => setTimeout(r, 40))
    })
    for (let i = 0; i < 4; i++) {
      await act(async () => {
        await new Promise((r) => setTimeout(r, 15))
      })
    }
    if (mode === 'browser') {
      expect(new URLSearchParams(window.location.search).get('ns')).toBe('ml')
    }
    expect(workloadsUrls.some((u) => u.includes('namespaces=default'))).toBe(false)
    expect(host.textContent).toContain('No GPU workloads in namespace ml')
  } finally {
    act(() => root.unmount())
    host.remove()
    client.clear()
    sessionStorage.clear()
    vi.unstubAllGlobals()
  }
})

it.each(['memory', 'browser'] as const)(
  '%s router Open all Issues handoff from filtered /gpus clears filter once without oscillating',
  async (mode) => {
    sessionStorage.clear()
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const host = document.createElement('div')
    document.body.appendChild(host)
    const root = createRoot(host)

    const namespacePosts: string[][] = []
    let actives: string[] = ['payments']
    const scopeResponse = () => ({
      actives,
      accessibleNamespaces: ['payments', 'ml'],
      deniedNamespaces: [],
      authoritative: true,
      mode: actives.length > 0 ? 'namespace' : 'cluster-wide',
      cacheScoped: false,
      namespaceRescope: false,
      canClearNamespace: true,
      context: `issues-handoff-${mode}`,
      accessChecked: true,
      kubeconfigNamespace: '',
    })
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url
      if (url.includes('/api/capabilities')) {
        return Response.json({ exec: false, logs: false, portForward: false, features: { gpuWorkspace: true } })
      }
      if (url.includes('/api/health')) {
        return Response.json({ status: 'ok', connected: true, context: `issues-handoff-${mode}` })
      }
      if (url.includes('/api/connection')) {
        return Response.json({ state: 'connected', context: `issues-handoff-${mode}` })
      }
      if (url.includes('/api/contexts')) {
        return Response.json([{ name: `issues-handoff-${mode}`, isCurrent: true }])
      }
      if (url.includes('/api/api-resources')) return Response.json([])
      if (url.includes('/api/namespaces')) return Response.json([{ name: 'payments' }, { name: 'ml' }])
      if (url.includes('/api/cluster/namespace')) {
        if (init?.method === 'POST') {
          const body = JSON.parse(String(init.body ?? '{}')) as { namespaces?: string[] }
          namespacePosts.push(body.namespaces ?? [])
          actives = body.namespaces ?? []
          return Response.json(scopeResponse())
        }
        return Response.json(scopeResponse())
      }
      if (url.includes('/api/gpus/workspace')) {
        return Response.json({
          context: `issues-handoff-${mode}`,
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
            unscheduledGpuRequests: { value: 0, certainty: 'exact' },
          },
          capacityDemandAccessible: true,
        })
      }
      if (url.includes('/api/issues')) {
        return Response.json({ issues: [], summary: { total: 0, critical: 0, warning: 0 } })
      }
      return Response.json({})
    })

    vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }))
    vi.stubGlobal('EventSource', class extends EventTarget { close() {} })
    vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
    vi.stubGlobal('fetch', fetchMock)

    if (mode === 'memory') {
      window.history.replaceState({}, '', '/hub/clusters/issues-handoff')
    } else {
      window.history.replaceState({}, '', '/gpus?namespaces=payments')
    }
    try {
      await act(async () => {
        root.render(
          <RadarApp
            router={mode}
            initialPath="/gpus?namespaces=payments"
            navSlots={{ embedded: mode === 'memory' }}
            queryClient={client}
          />,
        )
      })
      for (let i = 0; i < 6; i++) {
        await act(async () => {
          await new Promise((r) => setTimeout(r, 10))
        })
      }

      const openAllBtn = [...host.querySelectorAll('button')].find((b) =>
        b.textContent?.includes('Open all Issues (clears filter)'),
      )
      expect(openAllBtn).toBeTruthy()
      await act(async () => {
        openAllBtn!.click()
      })
      for (let i = 0; i < 6; i++) {
        await act(async () => {
          await new Promise((r) => setTimeout(r, 15))
        })
      }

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
        for (let i = 0; i < 4; i++) {
          await act(async () => {
            await new Promise((r) => setTimeout(r, 15))
          })
        }
        expect(window.location.pathname).toBe('/gpus')
        expect(new URLSearchParams(window.location.search).get('namespaces')).toBe('payments')
      }
    } finally {
      act(() => root.unmount())
      host.remove()
      client.clear()
      sessionStorage.clear()
      vi.unstubAllGlobals()
    }
  },
)
