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
  fetchResourceList: (kind: string, options: unknown) => {
    lists(kind, options)
    return Promise.resolve({ items: [], coverage: { status: 'complete' } })
  },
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
  lists.mockClear()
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
      [`${SVELTOS_CONFIG_GROUP}/clusterprofiles`]: { status: 'complete', scope: { type: 'cluster' }, read: { type: 'cluster' }, gaps: [] },
      [`${SVELTOS_CONFIG_GROUP}/profiles`]: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
      [`${SVELTOS_CONFIG_GROUP}/clustersummaries`]: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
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

it('skips /api/sveltos/overview when sveltosDelivery capability is unsupported', async () => {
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
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 10)) })
    expect(fetchedUrls.some(u => u.startsWith('/api/sveltos/'))).toBe(false)
    expect(lists).not.toHaveBeenCalled()
  } finally {
    await act(async () => root.unmount())
    client.clear()
  }
})
