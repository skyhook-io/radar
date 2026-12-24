// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import {
  SVELTOS_CLUSTER_GROUP,
  SVELTOS_CONFIG_GROUP,
} from '@skyhook-io/k8s-ui'
import type { SveltosClusterDetail, SveltosOverview } from '@skyhook-io/k8s-ui/types/sveltos'
import { GitOpsView } from './GitOpsView'

// The table polls every Argo/Flux row kind in the summary shape (status.resources
// and status.inventory are dropped), while Sveltos profiles come from a single
// /api/sveltos/overview request gated by features.sveltos.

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

it.each([
  ['/gitops', 'profiles'],
  ['/gitops?view=clusters', 'registrations'],
])('reports the oldest visible snapshot at %s', async (entry, section) => {
  apiResourcesState.data.push(
    { name: 'clusterprofiles', group: SVELTOS_CONFIG_GROUP },
    { name: 'sveltosclusters', group: SVELTOS_CLUSTER_GROUP },
  )
  const overview: SveltosOverview = {
    context: 'management',
    profiles: { items: [], total: 0 },
    registrations: { items: [], total: 0 },
    coverage: {},
  }
  vi.stubGlobal('fetch', vi.fn(async input => {
    const url = new URL(String(input), 'http://radar.example')
    return Response.json(url.pathname === '/api/sveltos/overview' ? overview : {})
  }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['capabilities'], { features: { sveltos: true } })
  const host = document.createElement('div')
  const root = createRoot(host)
  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={[entry]}>
        <QueryClientProvider client={client}><GitOpsView namespaces={[]} onOpenResource={() => {}} /></QueryClientProvider>
      </MemoryRouter>,
    ))
    const rowsKey = ['gitops-rows-main', [], apiResourcesState.data.length]
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(client.getQueryData(rowsKey)).toBeDefined()
      expect(client.getQueryCache().getAll().some(query => query.queryKey[0] === 'sveltos' &&
        query.queryKey[1] === 'overview' && query.queryKey[4] === section && query.state.data)).toBe(true)
    })
    const overviewKey = client.getQueryCache().getAll().find(query => query.queryKey[0] === 'sveltos' &&
      query.queryKey[1] === 'overview' && query.queryKey[4] === section)!.queryKey
    const now = Date.now()
    await act(async () => {
      client.setQueryData(rowsKey, data => data, { updatedAt: now - 60_000 })
      client.setQueryData(overviewKey, data => data, { updatedAt: now - 600_000 })
    })
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('updated 10m ago')
    })
  } finally {
    await act(async () => root.unmount())
    client.clear()
  }
})

it('loads Sveltos profiles without raw Sveltos lists', async () => {
  apiResourcesState.data = [
    { name: 'clusterprofiles', group: SVELTOS_CONFIG_GROUP },
    { name: 'profiles', group: SVELTOS_CONFIG_GROUP },
    { name: 'clustersummaries', group: SVELTOS_CONFIG_GROUP },
  ]
  const overview: SveltosOverview = {
    context: 'eks-mgmt',
    counts: { clusterProfiles: 2, profiles: 0 },
    profiles: { items: [
      {
        kind: 'ClusterProfile', namespace: '', name: 'canary-config', uid: 'uid-canary',
        generation: 1,
        syncMode: 'Continuous',
        paused: false,
        pauseAnnotationPresent: false,
        pauseState: 'active',
        source: {  label: '1 referenced ConfigMap/Secret' },
        delivery: {
          scope: 'all',
          bucket: 'failed',
          state: 'failed',
          badgeLabel: 'Failed',
          badgeSeverity: 'error',
          breakdown: '0/2 delivered · 1 failed · 1 not started',
          certainty: 'exact',
          counts: { total: 2, failed: 1 },
        },
      },
      {
        kind: 'ClusterProfile', namespace: '', name: 'guardrails-next', uid: 'uid-guardrails',
        generation: 1,
        syncMode: 'DryRun',
        modeNote: { code: 'dry_run', text: 'Dry run · nothing applied' },
        paused: false,
        pauseAnnotationPresent: false,
        pauseState: 'active',
        source: {  label: '1 referenced ConfigMap/Secret' },
        delivery: {
          scope: 'all',
          bucket: 'dry_run',
          state: 'dry_run',
          badgeLabel: 'Dry run',
          badgeSeverity: 'neutral',
          breakdown: 'Nothing applied',
          certainty: 'exact',
          counts: { total: 2, dryRun: 2 },
        },
      },
    ], total: 2 },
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
  client.setQueryData(['capabilities'], { features: { sveltos: true } })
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
    const tileButtons = [...host.querySelectorAll('button')].filter(b => b.children.length === 2)
    const tilePairs = tileButtons.map(b => [b.children[1]?.textContent?.trim(), b.children[0]?.textContent?.trim()])
    expect(tilePairs).toContainEqual(['Delivery failed', '1'])
    // Zero raw /api/resources list calls for Sveltos kinds.
    expect(lists).not.toHaveBeenCalled()
    // Exactly one /api/sveltos/overview call for the active profiles section.
    const overviewCalls = fetchedUrls.filter(u => u.startsWith('/api/sveltos/overview'))
    expect(overviewCalls).toEqual(['/api/sveltos/overview?include=profiles'])
  } finally {
    await act(async () => root.unmount())
    client.clear()
  }
})

it.each([
  ['/gitops', 'v1.20.0', {}],
  ['/gitops?view=clusters', 'v1.22.0', { [`${SVELTOS_CONFIG_GROUP}/ClusterProfile`]: 1 }],
])('shows the upgrade note and partial coverage on an older Radar at %s', async (entry, version, counts) => {
  apiResourcesState.data = [
    { name: 'clusterprofiles', group: SVELTOS_CONFIG_GROUP },
    { name: 'clustersummaries', group: SVELTOS_CONFIG_GROUP },
    { name: 'sveltosclusters', group: SVELTOS_CLUSTER_GROUP },
  ]
  const fetchedUrls: string[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://radar.example')
    fetchedUrls.push(url.pathname + url.search)
    if (url.pathname === '/api/resource-counts') return Response.json({ counts })
    return Response.json({})
  }))

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['capabilities'], { features: {} })
  client.setQueryData(['version-check', '/api'], { currentVersion: version })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)

  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={[entry]}>
        <QueryClientProvider client={client}><GitOpsView namespaces={[]} onOpenResource={() => {}} /></QueryClientProvider>
      </MemoryRouter>,
    ))
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('Sveltos views need a newer Radar on this cluster')
    })
    expect(host.textContent).toContain('Sveltos profiles need a newer Radar')
    expect(host.querySelector('input[aria-label="Filter managed clusters"]')).toBeNull()
    expect([...host.querySelectorAll('button')].find(el => el.textContent?.startsWith('Clusters'))).toBeUndefined()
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
    counts: { clusterProfiles: 42, profiles: 0 },
    profiles: { items: [
      {
        kind: 'ClusterProfile', namespace: '', name: 'canary-config', uid: 'uid-canary',
        generation: 1,
        syncMode: 'Continuous',
        paused: false,
        pauseAnnotationPresent: false,
        pauseState: 'active',
        source: {  label: '1 referenced ConfigMap/Secret' },
        delivery: {
          scope: 'all',
          bucket: 'failed',
          state: 'failed',
          badgeLabel: 'Failed',
          badgeSeverity: 'error',
          breakdown: '0/2 delivered · 1 failed',
          certainty: 'exact',
          counts: { total: 2, failed: 1 },
        },
      },
    ], total: 42 },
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
  client.setQueryData(['capabilities'], { features: { sveltos: true } })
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
    counts: { clusterProfiles: 1, profiles: 0 },
    profiles: { items: [{
      kind: 'ClusterProfile', namespace: '', name: 'platform', uid: 'uid-platform',
      generation: 1,
      syncMode: 'Continuous',
      paused: false,
      pauseAnnotationPresent: false,
      pauseState: 'active',
      source: {  label: '1 Helm chart' },
      delivery: {
        scope: 'all',
        bucket: 'delivered',
        state: 'delivered',
        badgeLabel: 'Delivered',
        badgeSeverity: 'success',
        breakdown: '1/1 delivered',
        certainty: 'exact',
        counts: { total: 1, delivered: 1 },
      },
    }], total: 1 },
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
  client.setQueryData(['capabilities'], { features: { sveltos: true } })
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

function BoardLocation() {
  const { pathname, search } = useLocation()
  return <output aria-label="Location">{pathname + search}</output>
}

const fleetComplete = {
  status: 'complete' as const,
  scope: { type: 'namespaces' as const, namespaces: { count: 1, names: ['fleet'] } },
  read: { type: 'namespaces' as const, namespaces: { count: 1, names: ['fleet'] } },
  gaps: [],
}

function makeClustersOverview(overrides: Partial<SveltosOverview> = {}): SveltosOverview {
  return {
    context: 'eks-mgmt',
    counts: { clusterProfiles: 1, profiles: 0 },
    profiles: { items: [
      {
        kind: 'ClusterProfile', namespace: '', name: 'canary-config', uid: 'uid-canary',
        generation: 1,
        syncMode: 'Continuous',
        paused: false,
        pauseAnnotationPresent: false,
        pauseState: 'active',
        source: {  label: '1 referenced ConfigMap/Secret' },
        delivery: {
          scope: 'all',
          bucket: 'failed',
          state: 'failed',
          badgeLabel: 'Failed',
          badgeSeverity: 'error',
          breakdown: '0/2 delivered · 1 failed · 1 not started',
          certainty: 'exact',
          counts: { total: 2, failed: 1 },
        },
      },
    ], total: 1 },
    registrations: { items: [
      {
        ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a', uid: 'uid-spoke-a' },
        apiVersion: `${SVELTOS_CLUSTER_GROUP}/v1beta1`,
        labels: { tier: '1' },
        ready: true,
        connectionStatus: 'Healthy',
        kubernetesVersion: 'v1.37.1',
        profileCount: 3,
        delivery: {
          bucket: 'failed',
          state: 'failed',
          badgeLabel: 'Failed',
          badgeSeverity: 'error',
          breakdown: '0/3 delivered · 3 failed',
          certainty: 'exact',
          counts: { total: 3, failed: 3 },
        },
      },
      {
        ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b', uid: 'uid-spoke-b' },
        apiVersion: `${SVELTOS_CLUSTER_GROUP}/v1beta1`,
        labels: { tier: '2' },
        ready: true,
        connectionStatus: 'Healthy',
        kubernetesVersion: 'v1.37.1',
        profileCount: 2,
        delivery: {
          bucket: 'failed',
          state: 'failed',
          badgeLabel: 'Failed',
          badgeSeverity: 'error',
          breakdown: '0/2 delivered · 1 failed · 1 in progress',
          certainty: 'exact',
          counts: { total: 2, failed: 1, provisioning: 1 },
        },
      },
    ], total: 2 },
    coverage: {
      clusterprofiles: { status: 'complete', scope: { type: 'cluster' }, read: { type: 'cluster' }, gaps: [] },
      profiles: fleetComplete,
      clustersummaries: fleetComplete,
      sveltosclusters: fleetComplete,
    },
    ...overrides,
  }
}

it('keeps Clusters and its filters through a scope refetch and a detail round trip', async () => {
  apiResourcesState.data = [
    { name: 'clusterprofiles', group: SVELTOS_CONFIG_GROUP },
    { name: 'profiles', group: SVELTOS_CONFIG_GROUP },
    { name: 'clustersummaries', group: SVELTOS_CONFIG_GROUP },
    { name: 'sveltosclusters', group: SVELTOS_CLUSTER_GROUP },
  ]
  const overview = makeClustersOverview()
  const clusterDetail: SveltosClusterDetail = {
    context: 'eks-mgmt',
    registration: overview.registrations!.items[1],
    profiles: { items: [
      { profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'podinfo' }, targetDelivery: { ref: overview.registrations!.items[1].ref, state: 'failed', reason: 'chart failed' },     },
    ], total: 1 },
    coverage: overview.coverage,
  }
  let releaseOtherScope: (() => void) | undefined
  const fetchedUrls: string[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://radar.example')
    fetchedUrls.push(url.pathname + url.search)
    if (url.pathname === '/api/resource-counts') return Response.json({ counts: {} })
    if (url.pathname === '/api/sveltos/overview') {
      if (url.searchParams.get('namespaces')?.includes('other')) {
        await new Promise<void>(resolve => { releaseOtherScope = resolve })
      }
      return Response.json(overview)
    }
    if (url.pathname === '/api/sveltos/clusters/sveltos/fleet/spoke-b') {
      return Response.json(clusterDetail)
    }
    return Response.json({ error: 'Unexpected' }, { status: 404 })
  }))

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['capabilities'], { features: { sveltos: true } })
  client.setQueryData(['version-check', '/api'], { currentVersion: 'dev' })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  const render = (namespaces = ['fleet']) => act(async () => root.render(
    <MemoryRouter initialEntries={['/gitops?namespaces=fleet']}>
      <QueryClientProvider client={client}>
        <BoardLocation />
        <GitOpsView namespaces={namespaces} onOpenResource={() => {}} />
      </QueryClientProvider>
    </MemoryRouter>,
  ))
  const button = (label: string) => [...host.querySelectorAll('button')].find(el => el.textContent === label || el.getAttribute('aria-label') === label)
  const search = () => host.querySelector<HTMLInputElement>('input[aria-label="Filter managed clusters"]')!
  const location = () => host.querySelector('output')?.textContent
  const contains = async (text: string) => vi.waitFor(async () => {
    await act(async () => {})
    expect(host.textContent).toContain(text)
  })

  try {
    await render()
    await contains('canary-config')
    expect(lists).not.toHaveBeenCalled()
    const clustersScopeBtn = [...host.querySelectorAll('button')].find(el => el.textContent?.startsWith('Clusters'))
    expect(clustersScopeBtn).toBeDefined()
    await act(async () => clustersScopeBtn!.click())
    expect(location()).toBe('/gitops?namespaces=fleet&view=clusters')
    await contains('fleet/spoke-b')
    expect(button('0Not connected')).toBeDefined()
    // Clicking a cluster KPI tile toggles the corresponding URL state filter and syncs with the sidebar facet.
    await act(async () => button('2With delivery problems')!.click())
    expect(location()).toBe('/gitops?namespaces=fleet&view=clusters&state=delivery')
    const aside = host.querySelector('aside')!
    const sidebarFacet = (label: string) => [...aside.querySelectorAll('button')].find(el => el.textContent === label)
    expect(sidebarFacet('Not connected')).toBeDefined()
    expect(sidebarFacet('With delivery problems2')?.getAttribute('aria-pressed')).toBe('true')
    await act(async () => sidebarFacet('With delivery problems2')!.click())
    expect(location()).toBe('/gitops?namespaces=fleet&view=clusters')
    await act(async () => sidebarFacet('Connected2')!.click())
    expect(location()).toBe('/gitops?namespaces=fleet&view=clusters&state=ready')
    expect(button('2Connected')?.getAttribute('aria-pressed')).toBe('true')
    await act(async () => sidebarFacet('Clear')!.click())
    expect(location()).toBe('/gitops?namespaces=fleet&view=clusters')
    const spokeB = [...host.querySelectorAll('tbody tr')].find(row => row.textContent?.includes('fleet/spoke-b'))
    expect(spokeB?.querySelector('a')?.getAttribute('href')).toBe(`/gitops/detail/sveltosclusters/fleet/spoke-b?apiGroup=${SVELTOS_CLUSTER_GROUP}&namespaces=fleet`)
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(search(), 'spoke-b')
      search().dispatchEvent(new Event('input', { bubbles: true }))
    })
    await act(async () => button('2With delivery problems')!.click())
    expect(location()).toBe('/gitops?namespaces=fleet&view=clusters&q=spoke-b&state=delivery')

    // Scope refetch keeps filters and shows loading skeleton rather than false empty state.
    await render(['fleet', 'other'])
    expect(search().value).toBe('spoke-b')
    expect(host.querySelector('[aria-label="Loading…"]')).not.toBeNull()
    expect(host.textContent).not.toContain('No managed clusters found')
    await act(async () => releaseOtherScope!())
    await contains('fleet/spoke-b')
    expect(button('2With delivery problems')?.getAttribute('aria-pressed')).toBe('true')

    // Detail round trip preserves filters and returns to Clusters view.
    await act(async () => host.querySelector<HTMLAnchorElement>('tbody a')!.click())
    expect(location()).toBe(`/gitops/detail/sveltosclusters/fleet/spoke-b?apiGroup=${SVELTOS_CLUSTER_GROUP}&q=spoke-b&state=delivery&namespaces=fleet`)
    await contains('podinfo')
    await act(async () => button('Clusters')!.click())
    expect(location()).toBe('/gitops?view=clusters&q=spoke-b&state=delivery&namespaces=fleet')
    await contains('fleet/spoke-b')
    expect(search().value).toBe('spoke-b')
    expect(button('2With delivery problems')?.getAttribute('aria-pressed')).toBe('true')
  } finally {
    releaseOtherScope?.()
    await act(async () => root.unmount())
    client.clear()
  }
})

it('keeps profile targets visible and names the registration gap when registrations are denied', async () => {
  apiResourcesState.data = [
    { name: 'clusterprofiles', group: SVELTOS_CONFIG_GROUP },
    { name: 'sveltosclusters', group: SVELTOS_CLUSTER_GROUP },
  ]
  const overview = makeClustersOverview({
    partial: true,
    registrations: { items: [
      {
        ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
        profileCount: 1,
        delivery: {
          bucket: 'failed',
          state: 'failed',
          badgeLabel: 'Failed',
          badgeSeverity: 'error',
          breakdown: '0/1 delivered · 1 failed',
          certainty: 'exact',
          counts: { total: 1, failed: 1 },
        },
      },
    ], total: 1 },
    coverage: {
      clusterprofiles: { status: 'complete', scope: { type: 'cluster' }, read: { type: 'cluster' }, gaps: [] },
      clustersummaries: fleetComplete,
      sveltosclusters: { status: 'partial', scope: fleetComplete.scope, gaps: [{ code: 'user_forbidden', namespaces: { count: 1, names: ['fleet'] } }] },
    },
  })
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://radar.example')
    if (url.pathname === '/api/sveltos/overview') return Response.json(overview)
    return Response.json({ counts: {} })
  }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['capabilities'], { features: { sveltos: true } })
  client.setQueryData(['version-check', '/api'], { currentVersion: 'dev' })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={['/gitops?view=clusters']}>
        <QueryClientProvider client={client}><GitOpsView namespaces={[]} onOpenResource={() => {}} /></QueryClientProvider>
      </MemoryRouter>,
    ))
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('fleet/spoke-a')
    })
    expect(host.querySelector('tbody tr td:nth-child(2)')?.textContent).toBe('Unknown')
    expect(host.querySelector('[role="status"]')?.textContent).toContain("couldn't read all Sveltos cluster registrations")
  } finally {
    await act(async () => root.unmount())
    client.clear()
  }
})

it('reports incomplete delivery without marking inventory incomplete when only ClusterSummaries is partial', async () => {
  apiResourcesState.data = [
    { name: 'clusterprofiles', group: SVELTOS_CONFIG_GROUP },
    { name: 'clustersummaries', group: SVELTOS_CONFIG_GROUP },
    { name: 'sveltosclusters', group: SVELTOS_CLUSTER_GROUP },
  ]
  const overview = makeClustersOverview({
    partial: true,
    coverage: {
      clusterprofiles: { status: 'complete', scope: { type: 'cluster' }, read: { type: 'cluster' }, gaps: [] },
      profiles: fleetComplete,
      sveltosclusters: fleetComplete,
      clustersummaries: { status: 'partial', scope: fleetComplete.scope, gaps: [{ code: 'user_forbidden', namespaces: { count: 1, names: ['fleet'] } }] },
    },
  })
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://radar.example')
    if (url.pathname === '/api/sveltos/overview') return Response.json(overview)
    return Response.json({ counts: {} })
  }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['capabilities'], { features: { sveltos: true } })
  client.setQueryData(['version-check', '/api'], { currentVersion: 'dev' })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={['/gitops?view=clusters']}>
        <QueryClientProvider client={client}><GitOpsView namespaces={[]} onOpenResource={() => {}} /></QueryClientProvider>
      </MemoryRouter>,
    ))
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('Delivery may be incomplete.')
    })
    const statuses = [...host.querySelectorAll('[role="status"]')].map(status => status.textContent)
    expect(statuses).toContain("Showing 2 of 2")
    expect(statuses.some(status => status?.includes("couldn't read all ClusterSummaries"))).toBe(true)
    expect(host.textContent).not.toContain('Cluster inventory may be incomplete')
    expect([...host.querySelectorAll('button')].find(el => el.textContent === 'Clusters2')).toBeDefined()
  } finally {
    await act(async () => root.unmount())
    client.clear()
  }
})

it.each([
  ['/gitops', 'profiles', 'Could not load Sveltos profiles'],
  ['/gitops?view=clusters', 'registrations', 'Could not load Sveltos cluster registrations'],
])('shows a retry when the initial Sveltos request fails at %s', async (entry, section, title) => {
  apiResourcesState.data.push(
    { name: 'clusterprofiles', group: SVELTOS_CONFIG_GROUP },
    { name: 'sveltosclusters', group: SVELTOS_CLUSTER_GROUP },
  )
  lists.mockImplementation(async kind => ({
    items: kind === 'applications' ? [{
      apiVersion: 'argoproj.io/v1alpha1', kind: 'Application', metadata: { name: 'argo-app', namespace: 'argocd' },
    }] : [],
    coverage: { status: 'complete' },
  }))
  let requests = 0
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://radar.example')
    if (url.pathname !== '/api/sveltos/overview') return Response.json({ counts: {} })
    expect(url.searchParams.get('include')).toBe(section)
    if (++requests === 1) {
      return Response.json({ error: 'Sveltos read denied', error_code: 'user_forbidden' }, { status: 403 })
    }
    return Response.json({ context: 'management', [section]: { items: [], total: 0 }, coverage: {} })
  }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['capabilities'], { features: { sveltos: true } })
  client.setQueryData(['version-check', '/api'], { currentVersion: 'dev' })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={[entry]}>
        <QueryClientProvider client={client}><GitOpsView namespaces={[]} onOpenResource={() => {}} /></QueryClientProvider>
      </MemoryRouter>,
    ))
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain(title)
      expect(host.textContent).toContain('Sveltos read denied')
      if (section === 'profiles') expect(host.textContent).toContain('argo-app')
    })
    expect(host.textContent).not.toContain("Radar couldn't read every namespace")
    expect(host.textContent).not.toContain('No managed clusters')
    const retry = [...host.querySelectorAll('button')].find(button => button.textContent === 'Retry')!
    await act(async () => retry.click())
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(requests).toBe(2)
      expect(host.textContent).not.toContain(title)
    })
  } finally {
    await act(async () => root.unmount())
    client.clear()
  }
})

it('shows applications for a clusters link on a cluster without Sveltos', async () => {
  apiResourcesState.data = [{ name: 'kustomizations', group: 'kustomize.toolkit.fluxcd.io' }]
  lists.mockResolvedValue({
    items: [{ apiVersion: 'kustomize.toolkit.fluxcd.io/v1', kind: 'Kustomization', metadata: { name: 'apps', namespace: 'flux-system' }, spec: {}, status: {} }],
    coverage: { status: 'complete' },
  })
  vi.stubGlobal('fetch', vi.fn(async () => Response.json({ counts: {} })))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={['/gitops?view=clusters']}>
        <QueryClientProvider client={client}><GitOpsView namespaces={[]} onOpenResource={() => {}} /></QueryClientProvider>
      </MemoryRouter>,
    ))
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('apps')
    })
    expect(host.querySelector('input[aria-label="Filter managed clusters"]')).toBeNull()
  } finally {
    await act(async () => root.unmount())
    client.clear()
  }
})

it('shows registrationsTruncated total in the Clusters table without claiming profiles were truncated', async () => {
  apiResourcesState.data = [
    { name: 'clusterprofiles', group: SVELTOS_CONFIG_GROUP },
    { name: 'clustersummaries', group: SVELTOS_CONFIG_GROUP },
    { name: 'sveltosclusters', group: SVELTOS_CLUSTER_GROUP },
  ]
  const overview = makeClustersOverview({
    profiles: { items: [], total: 1 },
    registrations: { items: makeClustersOverview().registrations!.items.slice(0, 1), total: 25 },
  })
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://radar.example')
    if (url.pathname === '/api/sveltos/overview') return Response.json(overview)
    return Response.json({ counts: {} })
  }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['capabilities'], { features: { sveltos: true } })
  client.setQueryData(['version-check', '/api'], { currentVersion: 'dev' })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={['/gitops?view=clusters']}>
        <QueryClientProvider client={client}><GitOpsView namespaces={[]} onOpenResource={() => {}} /></QueryClientProvider>
      </MemoryRouter>,
    ))
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('Showing 1 of 25 managed clusters because the response size limit was reached.')
    })
  } finally {
    await act(async () => root.unmount())
    client.clear()
  }
})

it.each(['CAPI read denial', 'partial registrations'])('qualifies Clusters and delivery-problem totals with %s alone', async partialSource => {
  apiResourcesState.data = [
    { name: 'clusterprofiles', group: SVELTOS_CONFIG_GROUP },
    { name: 'clustersummaries', group: SVELTOS_CONFIG_GROUP },
    { name: 'sveltosclusters', group: SVELTOS_CLUSTER_GROUP },
  ]
  const healthyReg = {
    ...makeClustersOverview().registrations!.items[0],
    ready: true,
    partial: false,
    profilesPartial: false,
    delivery: {
      bucket: 'delivered' as const,
      state: 'delivered' as const,
      badgeLabel: 'Delivered',
      badgeSeverity: 'success' as const,
      breakdown: '1/1 delivered',
      certainty: 'exact' as const,
      counts: { total: 1, delivered: 1, failed: 0 },
    },
  }
  const overview = makeClustersOverview({
    registrationsPartial: partialSource === 'partial registrations',
    registrations: { items: [healthyReg], total: 1 },
    coverage: {
      clusterprofiles: { status: 'complete', scope: { type: 'cluster' }, read: { type: 'cluster' }, gaps: [] },
      profiles: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
      sveltosclusters: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
      clustersummaries: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
      clusters: partialSource === 'CAPI read denial' ? {
        status: 'partial',
        scope: { type: 'all_namespaces' },
        read: { type: 'namespaces', namespaces: { count: 0, names: [] } },
        gaps: [{ code: 'user_forbidden', namespaces: { count: 1, names: ['capi-ns'] } }],
      } : { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
    },
  })
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://radar.example')
    if (url.pathname === '/api/sveltos/overview') return Response.json(overview)
    return Response.json({ counts: {} })
  }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['capabilities'], { features: { sveltos: true } })
  client.setQueryData(['version-check', '/api'], { currentVersion: 'dev' })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={['/gitops?view=clusters']}>
        <QueryClientProvider client={client}><GitOpsView namespaces={[]} onOpenResource={() => {}} /></QueryClientProvider>
      </MemoryRouter>,
    ))
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('Observed Clusters')
    })
    expect(host.textContent).toContain('—With delivery problems')
    expect(host.textContent).not.toContain('0With delivery problems')
  } finally {
    await act(async () => root.unmount())
    client.clear()
  }
})
