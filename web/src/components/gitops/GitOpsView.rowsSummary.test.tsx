// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { SVELTOS_CONFIG_GROUP, type SveltosOverview } from '@skyhook-io/k8s-ui'
import { GitOpsView } from './GitOpsView'

// The table polls every Argo/Flux row kind in the summary shape (status.resources
// and status.inventory are dropped), while Sveltos profiles come from a single
// /api/sveltos/overview request gated by sveltosDelivery.

const lists = vi.hoisted(() => vi.fn())
const apiResourcesState = vi.hoisted(() => ({
  data: [
    { name: 'applications', group: 'argoproj.io' },
    { name: 'kustomizations', group: 'kustomize.toolkit.fluxcd.io' },
    { name: 'helmreleases', group: 'helm.toolkit.fluxcd.io' },
    { name: 'gitrepositories', group: 'source.toolkit.fluxcd.io' },
  ],
}))

vi.mock('../../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/client')>()),
  fetchResourceList: (kind: string, options: unknown) => lists(kind, options),
}))
vi.mock('../../api/apiResources', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/apiResources')>()),
  useAPIResources: () => ({
    data: apiResourcesState.data,
    isLoading: false,
  }),
}))
vi.mock('../ui/Toast', () => ({ useToast: () => ({ showError: vi.fn(), showSuccess: vi.fn(), showToast: vi.fn() }) }))
vi.mock('../../context/ConnectionContext', () => ({ useConnection: () => ({ connection: { state: 'connected' } }) }))
vi.mock('../../context/RadarUpgradeHost', () => ({ useRadarUpgradeHost: () => ({}) }))
vi.mock('../useContextSwitchFlow', () => ({ useContextSwitchFlow: () => ({ confirmDialog: null, requestSwitch: vi.fn() }) }))
vi.mock('../../hooks/useKeyboardShortcuts', () => ({ useRegisterShortcut: () => {} }))
vi.mock('../../hooks/usePreviousIntegrationSettings', () => ({ usePreviousIntegrationSettings: () => ({}), previousSettingsNote: () => undefined }))
vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

beforeEach(() => {
  lists.mockReset()
  lists.mockResolvedValue({ items: [], coverage: { status: 'complete' } })
  apiResourcesState.data = [
    { name: 'applications', group: 'argoproj.io' },
    { name: 'kustomizations', group: 'kustomize.toolkit.fluxcd.io' },
    { name: 'helmreleases', group: 'helm.toolkit.fluxcd.io' },
    { name: 'gitrepositories', group: 'source.toolkit.fluxcd.io' },
  ]
})

afterEach(() => {
  document.body.innerHTML = ''
  vi.unstubAllGlobals()
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
})

it('lists every Argo/Flux GitOps row kind in the summary shape', async () => {
  vi.stubGlobal('fetch', vi.fn(() => new Promise<Response>(() => {})))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  await act(async () => root.render(
    <MemoryRouter initialEntries={['/gitops']}>
      <QueryClientProvider client={client}><GitOpsView namespaces={[]} onOpenResource={() => {}} /></QueryClientProvider>
    </MemoryRouter>,
  ))
  await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)) })
  expect(lists.mock.calls.map(([kind]) => kind).sort()).toEqual(['applications', 'gitrepositories', 'helmreleases', 'kustomizations'])
  for (const [, options] of lists.mock.calls) expect(options).toMatchObject({ summary: true })
  await act(async () => root.unmount())
  client.clear()
})

it('loads Sveltos rows from one GET /api/sveltos/overview call without requesting registrations or raw Sveltos lists', async () => {
  apiResourcesState.data = [
    { name: 'clusterprofiles', group: SVELTOS_CONFIG_GROUP },
    { name: 'profiles', group: SVELTOS_CONFIG_GROUP },
    { name: 'clustersummaries', group: SVELTOS_CONFIG_GROUP },
  ]
  const overview: SveltosOverview = {
    context: 'eks-mgmt',
    installed: true,
    truncated: false,
    totalProfiles: 2,
    counts: { clusterProfiles: 2, profiles: 0, registrations: 0, attentionProfiles: 1 },
    profiles: [
      {
        kind: 'ClusterProfile',
        namespace: '',
        name: 'canary-config',
        uid: 'uid-canary',
        syncMode: 'Continuous',
        paused: false,
        pauseAnnotationPresent: false,
        pauseState: 'active',
        source: { referencedCount: 1, label: '1 referenced ConfigMap/Secret' },
        worst: 'failed',
        boardState: 'failed',
        deliveryLabel: '0/2 delivered · 1 failed · 1 not started',
        counts: { total: 2, failed: 1, notStarted: 1, attention: 1 },
        targetCount: 2,
      },
      {
        kind: 'ClusterProfile',
        namespace: '',
        name: 'guardrails-next',
        uid: 'uid-guardrails',
        syncMode: 'DryRun',
        modeNote: 'Dry run · nothing applied',
        paused: false,
        pauseAnnotationPresent: false,
        pauseState: 'active',
        source: { referencedCount: 1, label: '1 referenced ConfigMap/Secret' },
        worst: 'dry-run',
        boardState: 'dry-run',
        deliveryLabel: 'Dry run · nothing applied',
        counts: { total: 2, dryRun: 2 },
        targetCount: 2,
      },
    ],
    coverage: {
      clusterprofiles: { status: 'complete', scope: { type: 'cluster' }, read: { type: 'cluster' }, gaps: [] },
      profiles: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
      clustersummaries: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
    },
  }

  const fetchedUrls: string[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://radar.example')
    fetchedUrls.push(url.pathname + url.search)
    if (url.pathname === '/api/sveltos/overview') return Response.json(overview)
    if (url.pathname === '/api/resource-counts') return Response.json({ counts: { [`${SVELTOS_CONFIG_GROUP}/ClusterProfile`]: 2 } })
    return Response.json({})
  }))

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['capabilities'], { features: { sveltosDelivery: true } })
  client.setQueryData(['version-check', '/api'], { currentVersion: 'dev' })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)

  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={['/gitops']}>
        <QueryClientProvider client={client}><GitOpsView namespaces={[]} onOpenResource={() => {}} /></QueryClientProvider>
      </MemoryRouter>,
    ))
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('canary-config')
      expect(host.textContent).toContain('guardrails-next')
    })
    expect(host.textContent).toContain('0/2 delivered · 1 failed · 1 not started')
    expect(host.textContent).toContain('Dry run · nothing applied')
    // Zero raw /api/resources list calls for Sveltos kinds.
    expect(lists).not.toHaveBeenCalled()
    // Exactly one /api/sveltos/overview call, and never requesting include=registrations.
    const overviewCalls = fetchedUrls.filter(u => u.startsWith('/api/sveltos/overview'))
    expect(overviewCalls).toEqual(['/api/sveltos/overview'])
  } finally {
    await act(async () => root.unmount())
    client.clear()
  }
})

it('shows the upgrade note and partial coverage when Sveltos is installed on an older Radar without sveltosDelivery', async () => {
  apiResourcesState.data = [
    { name: 'clusterprofiles', group: SVELTOS_CONFIG_GROUP },
  ]
  const fetchedUrls: string[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://radar.example')
    fetchedUrls.push(url.pathname + url.search)
    if (url.pathname === '/api/resource-counts') return Response.json({ counts: {} })
    return Response.json({})
  }))

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['capabilities'], { features: {} })
  client.setQueryData(['version-check', '/api'], { currentVersion: 'v1.20.0' })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)

  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={['/gitops']}>
        <QueryClientProvider client={client}><GitOpsView namespaces={[]} onOpenResource={() => {}} /></QueryClientProvider>
      </MemoryRouter>,
    ))
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('Sveltos delivery views need a newer Radar on this cluster')
    })
    expect(fetchedUrls.some(u => u.startsWith('/api/sveltos/'))).toBe(false)
    expect(lists).not.toHaveBeenCalled()
    expect(host.textContent).toContain('Observed Applications')
    expect(host.textContent).toContain('Sveltos profiles are unavailable on this Radar version')
    expect(host.textContent).not.toContain('No GitOps resources detected')
  } finally {
    await act(async () => root.unmount())
    client.clear()
  }
})

it('shows returned vs totalProfiles (not unread namespaces) when the Sveltos overview budget drops rows', async () => {
  apiResourcesState.data = [
    { name: 'clusterprofiles', group: SVELTOS_CONFIG_GROUP },
  ]
  const overview: SveltosOverview = {
    context: 'eks-mgmt',
    installed: true,
    truncated: true,
    totalProfiles: 42,
    counts: { clusterProfiles: 42, profiles: 0, registrations: 0, attentionProfiles: 1 },
    profiles: [
      {
        kind: 'ClusterProfile',
        namespace: '',
        name: 'canary-config',
        uid: 'uid-canary',
        syncMode: 'Continuous',
        paused: false,
        pauseAnnotationPresent: false,
        pauseState: 'active',
        source: { referencedCount: 1, label: '1 referenced ConfigMap/Secret' },
        worst: 'failed',
        boardState: 'failed',
        deliveryLabel: '0/2 delivered · 1 failed',
        counts: { total: 2, failed: 1, attention: 1 },
        targetCount: 2,
      },
    ],
    coverage: {
      clusterprofiles: { status: 'complete', scope: { type: 'cluster' }, read: { type: 'cluster' }, gaps: [] },
      clustersummaries: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
    },
  }
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://radar.example')
    if (url.pathname === '/api/sveltos/overview') return Response.json(overview)
    if (url.pathname === '/api/resource-counts') return Response.json({ counts: { [`${SVELTOS_CONFIG_GROUP}/ClusterProfile`]: 42 } })
    return Response.json({})
  }))

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['capabilities'], { features: { sveltosDelivery: true } })
  client.setQueryData(['version-check', '/api'], { currentVersion: 'dev' })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)

  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={['/gitops']}>
        <QueryClientProvider client={client}><GitOpsView namespaces={[]} onOpenResource={() => {}} /></QueryClientProvider>
      </MemoryRouter>,
    ))
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('Showing 1 of 42 Sveltos profiles')
    })
    expect(host.textContent).not.toContain("couldn't read every namespace")
  } finally {
    await act(async () => root.unmount())
    client.clear()
  }
})

it('does not refetch /api/sveltos/overview after an Argo/Flux row mutation', async () => {
  apiResourcesState.data = [
    { name: 'kustomizations', group: 'kustomize.toolkit.fluxcd.io' },
    { name: 'clusterprofiles', group: SVELTOS_CONFIG_GROUP },
  ]
  lists.mockImplementation((kind: string) => {
    if (kind === 'kustomizations') {
      return Promise.resolve({
        items: [{
          apiVersion: 'kustomize.toolkit.fluxcd.io/v1',
          kind: 'Kustomization',
          metadata: { namespace: 'flux-system', name: 'infra', uid: 'ks-1' },
          spec: { sourceRef: { kind: 'GitRepository', name: 'repo' } },
          status: { conditions: [{ type: 'Ready', status: 'True' }] },
        }],
        coverage: { status: 'complete' },
      })
    }
    return Promise.resolve({ items: [], coverage: { status: 'complete' } })
  })
  const overview: SveltosOverview = {
    context: 'eks-mgmt',
    installed: true,
    truncated: false,
    totalProfiles: 1,
    counts: { clusterProfiles: 1, profiles: 0, registrations: 0, attentionProfiles: 0 },
    profiles: [{
      kind: 'ClusterProfile',
      namespace: '',
      name: 'platform',
      uid: 'uid-platform',
      syncMode: 'Continuous',
      paused: false,
      pauseAnnotationPresent: false,
      pauseState: 'active',
      source: { referencedCount: 1, label: '1 Helm chart' },
      worst: 'delivered',
      boardState: 'delivered',
      deliveryLabel: '1/1 delivered',
      counts: { total: 1, delivered: 1 },
      targetCount: 1,
    }],
    coverage: {
      clusterprofiles: { status: 'complete', scope: { type: 'cluster' }, read: { type: 'cluster' }, gaps: [] },
      clustersummaries: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
    },
  }
  const fetchedUrls: string[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://radar.example')
    fetchedUrls.push(url.pathname + url.search)
    if (url.pathname === '/api/sveltos/overview') return Response.json(overview)
    if (url.pathname === '/api/resource-counts') {
      return Response.json({
        counts: {
          'kustomize.toolkit.fluxcd.io/Kustomization': 1,
          [`${SVELTOS_CONFIG_GROUP}/ClusterProfile`]: 1,
        },
      })
    }
    if (url.pathname === '/api/capabilities/actions') return Response.json({ actions: { reconcile: { allowed: true } } })
    if (url.pathname.includes('/reconcile')) return Response.json({ ok: true })
    return Response.json({})
  }))

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['capabilities'], { features: { sveltosDelivery: true } })
  client.setQueryData(['version-check', '/api'], { currentVersion: 'dev' })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)

  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={['/gitops']}>
        <QueryClientProvider client={client}><GitOpsView namespaces={[]} onOpenResource={() => {}} /></QueryClientProvider>
      </MemoryRouter>,
    ))
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('infra')
      expect(host.textContent).toContain('platform')
    })
    const overviewBefore = fetchedUrls.filter(u => u.startsWith('/api/sveltos/overview')).length
    const listCallsBefore = lists.mock.calls.length
    expect(overviewBefore).toBe(1)

    // Open row actions menu for Flux Kustomization and trigger Reconcile.
    const menuBtn = host.querySelector('button[aria-haspopup="menu"]') as HTMLButtonElement
    expect(menuBtn).toBeTruthy()
    await act(async () => menuBtn.click())
    const reconcileBtn = Array.from(document.querySelectorAll('button[role="menuitem"]')).find(el => el.textContent?.includes('Reconcile')) as HTMLElement
    expect(reconcileBtn).toBeTruthy()
    await act(async () => reconcileBtn.click())

    await vi.waitFor(async () => {
      await act(async () => {})
      expect(fetchedUrls.some(u => u.includes('/reconcile'))).toBe(true)
    })
    await act(async () => { await new Promise(resolve => setTimeout(resolve, 1350)) })
    expect(lists.mock.calls.length).toBeGreaterThan(listCallsBefore)
    const overviewAfter = fetchedUrls.filter(u => u.startsWith('/api/sveltos/overview')).length
    expect(overviewAfter).toBe(1)
  } finally {
    await act(async () => root.unmount())
    client.clear()
  }
})
