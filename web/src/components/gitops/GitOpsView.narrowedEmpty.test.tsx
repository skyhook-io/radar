// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter, useLocation, useNavigate } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import type { ResourceReadCoverage } from '@skyhook-io/k8s-ui/types/resource-coverage'
import { FilterLocationBridge } from '../../filter/FilterLocationBridge'
import { GitOpsView } from './GitOpsView'

// A person who can read only team-a: Radar read all of it and found nothing.
const coverage = vi.hoisted(() => ({ current: undefined as ResourceReadCoverage | undefined }))
const discovery = vi.hoisted(() => [] as { name: string; group: string }[])
const discoveryLoading = vi.hoisted(() => ({ current: false }))
const fluxRows = [
  { name: 'kustomizations', group: 'kustomize.toolkit.fluxcd.io' },
  { name: 'gitrepositories', group: 'source.toolkit.fluxcd.io' },
]
const lists = vi.hoisted(() => vi.fn())
vi.mock('../../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/client')>()),
  fetchResourceList: (kind: string) => {
    return Promise.resolve({ items: [], coverage: coverage.current, ...lists(kind) })
  },
}))
vi.mock('../../api/apiResources', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/apiResources')>()),
  useAPIResources: () => ({
    data: discoveryLoading.current ? undefined : discovery,
    isLoading: discoveryLoading.current,
  }),
}))
vi.mock('../ui/Toast', () => ({ useToast: () => ({ showError: vi.fn(), showSuccess: vi.fn(), showToast: vi.fn() }) }))
vi.mock('../../context/ConnectionContext', () => ({ useConnection: () => ({ connection: { state: 'connected' } }) }))
vi.mock('../../context/RadarUpgradeHost', () => ({ useRadarUpgradeHost: () => ({}) }))
vi.mock('../useContextSwitchFlow', () => ({ useContextSwitchFlow: () => ({ confirmDialog: null, requestSwitch: vi.fn() }) }))
vi.mock('../../hooks/useKeyboardShortcuts', () => ({ useRegisterShortcut: () => {} }))
vi.mock('../../hooks/usePreviousIntegrationSettings', () => ({ usePreviousIntegrationSettings: () => ({}), previousSettingsNote: () => undefined }))
vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

beforeEach(() => { discovery.push(...fluxRows) })

afterEach(() => {
  discoveryLoading.current = false
  document.body.innerHTML = ''
  discovery.length = 0
  lists.mockReset()
})

function HistoryProbe() {
  const { pathname, search } = useLocation()
  const navigate = useNavigate()
  return <button data-testid="location" onClick={() => navigate(-1)}>{pathname}{search}</button>
}

async function renderGitOps(path='/gitops') {
  vi.stubGlobal('fetch', vi.fn((input: RequestInfo | URL) => String(input).includes('/resource-counts')
    ? Promise.resolve(Response.json({ counts: {} }))
    : new Promise<Response>(() => {})))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  await act(async () => root.render(
    <MemoryRouter initialEntries={[path]}>
      <HistoryProbe />
      <QueryClientProvider client={client}><FilterLocationBridge><GitOpsView namespaces={[]} onOpenResource={() => {}} /></FilterLocationBridge></QueryClientProvider>
    </MemoryRouter>,
  ))
  return { host, cleanup: async () => { await act(async () => root.unmount()); client.clear() } }
}

const settle = (ms: number) => act(async () => { await new Promise((resolve) => setTimeout(resolve, ms)) })

it('says nothing was found in the namespaces the person can read, without retrying', async () => {
  coverage.current = {
    status: 'complete',
    scope: { type: 'all_namespaces', namespaces: { names: ['team-a'], count: 1 } },
    narrowedBy: ['user_access'],
    read: { type: 'all_namespaces', namespaces: { names: ['team-a'], count: 1 } },
    gaps: [],
  }
  const { host, cleanup } = await renderGitOps()
  // Longer than one cold-cache retry delay.
  await settle(2300)
  expect(host.textContent).toContain('No GitOps resources in your namespaces')
  expect(host.textContent).toContain('No Argo CD or Flux resources in the namespaces you can read.')
  expect(lists.mock.calls.filter(([kind]) => kind === 'kustomizations')).toHaveLength(1)
  await cleanup()
})

it('keeps the cluster-wide empty state when access did not narrow the read', async () => {
  coverage.current = {
    status: 'complete',
    scope: { type: 'all_namespaces' },
    read: { type: 'all_namespaces' },
    gaps: [],
  }
  const { host, cleanup } = await renderGitOps()
  await settle(50)
  expect(lists.mock.calls.map(([kind]) => kind).sort()).toEqual(['gitrepositories', 'kustomizations'])
  expect(host.textContent).not.toContain('namespaces you can read')
  await cleanup()
})

it('filters both failing profiles from the tile, even with a missing rollup from an older server', async () => {
  const group = 'config.projectsveltos.io'
  discovery.push({ name: 'clusterprofiles', group }, { name: 'profiles', group })
  const profile = (name: string, kind = 'ClusterProfile') => ({
    kind, apiVersion: group + '/v1beta1', metadata: { name, uid: name, namespace: kind === 'Profile' ? 'team' : '' },
    status: { matchingClusters: [{ name: 'east' }, { name: 'west' }] },
  })
  lists.mockImplementation(kind => {
    if (kind === 'profiles') return { items: [profile('preview', 'Profile')], sveltos: {
      preview: { state: 'Active', worst: 'In conflict', counts: { 'In conflict': 2 } },
    } }
    if (kind === 'clusterprofiles') return { items: [profile('base'), profile('old'), profile('ok')], sveltos: {
      base: { state: 'Active', worst: 'Failed', counts: { Failed: 1, Delivered: 1 } },
      ok: { state: 'Active', worst: 'Delivered', counts: { Delivered: 2 } },
    } }
  })
  const { host, cleanup } = await renderGitOps()
  await settle(100)
  const rows = () => Array.from(host.querySelectorAll('tbody tr'), tr => tr.textContent)
  expect(rows()).toHaveLength(4)
  expect(host.querySelector('tbody [aria-haspopup="menu"]')).toBeNull()
  expect(host.querySelector('[aria-label="Health distribution"]')).toBeNull()
  expect(rows()[0]).toContain('Failed1 of 2')
  expect(rows()[1]).toContain('In conflict2 of 2')
  expect(rows().some(row => row?.includes('Unknown'))).toBe(true)
  expect(rows().some(row => row?.includes('Delivered2 of 2'))).toBe(true)
  const tile = Array.from(host.querySelectorAll('button')).find(button => button.textContent === '≥2Failed')
  expect(tile).toBeDefined()
  await act(async () => tile!.click())
  expect(rows()).toHaveLength(2)
  const location = host.querySelector<HTMLButtonElement>('[data-testid="location"]')!
  const selected = () => Array.from(host.querySelectorAll('button[aria-pressed="true"]'), button => button.textContent)
  expect(selected()).toEqual(expect.arrayContaining(['Failed1', 'In conflict1']))
  expect(location.textContent).toContain('Failed')
  expect(decodeURIComponent(location.textContent!.replaceAll('+', ' '))).toContain('In conflict')
  await act(async () => { host.querySelectorAll('tbody tr')[1].dispatchEvent(new MouseEvent('click', { bubbles: true })) })
  expect(location.textContent).toBe(`/workload/profiles/team/preview?apiGroup=${group}`)
  await act(async () => location.click())
  expect(location.textContent).toContain('/gitops')
  expect(selected()).toEqual(expect.arrayContaining(['Failed1', 'In conflict1']))
  expect(rows()).toHaveLength(2)
  expect(rows()[0]).toContain('Failed1 of 2')
  expect(rows()[1]).toContain('In conflict2 of 2')
  await cleanup()
})

it('filters suspended profiles separately from automation and omits unreadable failure totals', async () => {
  discovery.push({ name: 'profiles', group: 'config.projectsveltos.io' })
  const items = ['Paused', 'Suspended', 'Active'].map(state => ({ kind: 'Profile', metadata: { name: state, uid: state, namespace: 'team' } }))
  lists.mockImplementation(kind => kind === 'profiles' ? { items, sveltos: Object.fromEntries(items.map(({ metadata: { uid } }) =>
    [uid, { state: uid, worst: 'No access', counts: { 'No access': 2 } }])) } : {})
  const { host, cleanup } = await renderGitOps()
  await settle(100)
  const buttons = Array.from(host.querySelectorAll('button'))
  expect(buttons.some(b => b.textContent === '0Failed')).toBe(false)
  expect(buttons.some(b => b.textContent === 'Suspended2')).toBe(true)
  const tile = buttons.find(b => b.textContent === '2Suspended')
  await act(async () => tile!.click())
  expect(host.querySelectorAll('tbody tr')).toHaveLength(2)
  expect(host.querySelector('tbody')?.textContent).toContain('Paused')
  expect(host.querySelector('tbody')?.textContent).not.toContain('Active')
  await cleanup()
})

it('counts paused failures in both tiles and treats omitted matches as an empty result', async () => {
  discovery.push({ name: 'clusterprofiles', group: 'config.projectsveltos.io' })
  const items = ['paused', 'conflict', 'prod-only', 'healthy'].map(uid => ({
    kind: 'ClusterProfile', apiVersion: 'config.projectsveltos.io/v1beta1', metadata: { name: uid, uid },
    status: uid === 'prod-only' ? undefined : { matchingClusters: [{ name: 'east' }] },
  }))
  lists.mockImplementation(kind => kind === 'clusterprofiles' ? { items, sveltos: {
    paused: { state: 'Paused', worst: 'Failed', reason: 'Helm install failed', counts: { Failed: 1 } },
    conflict: { state: 'Active', worst: 'In conflict', counts: { 'In conflict': 1 } },
    'prod-only': { state: 'Not reported', worst: '', counts: {} },
    healthy: { state: 'Active', worst: 'Delivered', counts: { Delivered: 1 } },
  } } : {})
  const { host, cleanup } = await renderGitOps()
  await settle(100)
  const button = (text: string) => Array.from(host.querySelectorAll('button')).find(b => b.textContent === text)!
  expect(host.querySelectorAll('tbody tr')[1].textContent).toContain('PausedFailed')
  await act(async () => button('2Failed').click())
  expect(host.querySelectorAll('tbody tr')).toHaveLength(2)
  expect(host.querySelector('tbody')?.textContent).toContain('PausedFailed')
  await act(async () => button('1Suspended').click())
  expect(host.querySelectorAll('tbody tr')).toHaveLength(1)
  expect(host.querySelector('tbody')?.textContent).toContain('PausedFailed')
  await cleanup()
})

it('keeps an active zero-count facet visible until it is cleared', async () => {
  discovery.push({ name: 'profiles', group: 'config.projectsveltos.io' })
  lists.mockImplementation(kind => kind === 'profiles' ? {
    items: [{ kind: 'Profile', metadata: { uid: 'a', name: 'a', namespace: 'team' } }],
    sveltos: { a: { state: 'Active', worst: 'Failed', reason: 'Helm install failed', counts: { Failed: 1 } } },
  } : {})
  const { host, cleanup } = await renderGitOps()
  await settle(100)
  const button = (text: string) => Array.from(host.querySelectorAll('button')).find(b => b.textContent === text)!
  await act(async () => button('1Failed').click())
  expect(host.querySelectorAll('tbody tr')).toHaveLength(1)
  await act(async () => button('Failed1').click())
  expect(button('In conflict0').getAttribute('aria-pressed')).toBe('true')
  await act(async () => button('In conflict0').click())
  expect(host.querySelectorAll('tbody tr')).toHaveLength(1)
  await cleanup()
})

it('links to managed clusters, keeps one filter in history and marks incomplete delivery', async () => {
  discovery.push({ name: 'sveltosclusters', group: 'lib.projectsveltos.io' }, { name: 'clusters', group: 'cluster.x-k8s.io' })
  coverage.current = { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] }
  const item = (uid: string, kind = 'SveltosCluster') => ({ kind, metadata: { namespace: 'blue', name: uid, uid }, spec: {}, status: {} })
  lists.mockImplementation(kind => kind === 'clusters' ? {
    items: [{ ...item('external', 'Cluster'), spec: { paused: true, topology: { version: 'v1.32.2' } } }, item('unused', 'Cluster')],
    sveltos: { external: { state: '', worst: 'Failed', reason: 'Helm install failed', counts: { Failed: 1 } }, unused: { state: '', worst: '', counts: {} } },
  } : {
    items: [{ ...item('first'), status: { failureMessage: 'dial timeout' } }, { ...item('unknown'), spec: { pullMode: true } }, item('last')],
    sveltos: { first: { state: 'Down', worst: 'Pending', counts: { Pending: 1 } },
      unknown: { state: 'Not reported', worst: 'Unavailable', partial: true, counts: {} }, last: { state: 'Connected', worst: '', counts: {} } },
  })
  const { host, cleanup } = await renderGitOps('/gitops?view=clusters')
  await settle(100)
  const names = () => Array.from(host.querySelectorAll('tbody a'), b => b.textContent)
  expect(names()).toEqual(['first', 'external', 'unknown', 'last'])
  await act(async () => { window.dispatchEvent(new KeyboardEvent('keydown', { key: '/' })) })
  expect(document.activeElement).toBe(host.querySelector('input'))
  expect(host.textContent).toContain('Helm install failed')
  expect(host.textContent).toContain('Cluster API')
  expect(host.textContent).toContain('v1.32.2')
  expect(host.textContent).toContain('Paused')
  expect(host.textContent).toContain('dial timeout')
  expect(host.textContent).toContain('agent never reported')
  expect(host.textContent).toContain('≥1With delivery problems')
  expect(host.textContent).toContain('No profiles')
  expect(host.textContent).toContain('couldn’t read all profiles or delivery results')
  const tile = Array.from(host.querySelectorAll('button')).find(b => b.textContent?.includes('Not connected'))
  await act(async () => tile!.click())
  expect(names()).toEqual(['first'])
  expect(host.textContent).toContain('Showing 1 of 4')
  const location = host.querySelector<HTMLButtonElement>('[data-testid="location"]')!
  expect(location.textContent).toContain('clusterFilter=disconnected')
  await act(async () => location.click())
  expect(names()).toHaveLength(4)
  expect(host.querySelector('tbody a')?.getAttribute('href')).toContain('sveltosclusters/blue/first')
  await act(async () => host.querySelector<HTMLButtonElement>('th button')!.click())
  expect(names()).toEqual(['external', 'first', 'last', 'unknown'])
  await act(async () => host.querySelectorAll<HTMLButtonElement>('th button')[1].click())
  expect(names()).toEqual(['first', 'unknown', 'last', 'external'])
  const applications = Array.from(host.querySelectorAll('a')).find(a => a.textContent === 'Applications')
  await act(async () => applications!.click())
  expect(location.textContent).not.toContain('view=clusters')
  await settle(50)
  const views = host.querySelector('nav[aria-label="GitOps views"]')!
  expect(views.querySelector('a[aria-current="page"]')?.textContent).toBe('Applications')
  expect(views.previousElementSibling?.textContent).toContain('GitOps')
  expect(views.nextElementSibling?.querySelector('input')).toBeTruthy()
  await act(async () => location.click())
  expect(location.textContent).toContain('view=clusters')
  await cleanup()
})

it('excludes missing versions from cluster search', async () => {
  discovery.push({ name: 'sveltosclusters', group: 'lib.projectsveltos.io' })
  coverage.current = { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] }
  lists.mockReturnValue({
    items: ['site', 'edge-1'].map(name => ({ kind: 'SveltosCluster', metadata: { uid: name, name, namespace: 'blue' } })),
    sveltos: {},
  })
  const { host, cleanup } = await renderGitOps('/gitops?view=clusters&clusterSearch=-')
  await settle(100)
  expect(Array.from(host.querySelectorAll('tbody a'), a => a.textContent)).toEqual(['edge-1'])
  await cleanup()
})

it('marks counts when only some of a cluster’s profiles are readable', async () => {
  discovery.push({ name: 'sveltosclusters', group: 'lib.projectsveltos.io' })
  coverage.current = { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] }
  lists.mockReturnValue({
    items: [{ kind: 'SveltosCluster', metadata: { uid: 'one', name: 'site', namespace: 'blue' } }],
    sveltos: { one: { state: 'Connected', worst: 'Failed', counts: { Failed: 1 }, partial: true } },
  })
  const { host, cleanup } = await renderGitOps('/gitops?view=clusters')
  await settle(100)
  expect(host.textContent).toContain('1 of 1 visible')
  expect(host.textContent).toContain('≥1With delivery problems')
  expect(host.textContent).toContain('1Clusters')
  expect(host.textContent).not.toContain('≥1Clusters')
  expect(host.textContent).toContain('couldn’t read all profiles or delivery results')
  await cleanup()
})

it('keeps the GitOps links above the empty state and reports a complete read in the viewer’s namespaces', async () => {
  discovery.push({ name: 'sveltosclusters', group: 'lib.projectsveltos.io' })
  coverage.current = {
    status: 'complete',
    scope: { type: 'all_namespaces' },
    narrowedBy: ['user_access'],
    read: { type: 'all_namespaces' },
    gaps: [],
  }
  const { host, cleanup } = await renderGitOps()
  await settle(100)
  const views = () => host.querySelector('nav[aria-label="GitOps views"]')!
  expect(host.textContent).toContain('No GitOps resources in your namespaces')
  expect(views().parentElement?.firstElementChild).toBe(views())
  expect(lists.mock.calls.some(([kind]) => kind === 'sveltosclusters')).toBe(false)
  await act(async () => views().querySelectorAll('a')[1].click())
  await settle(100)
  expect(host.textContent).toContain('No managed clusters in your namespaces')
  expect(host.textContent).not.toContain('Radar couldn’t read')
  expect(host.textContent).not.toContain('≥')
  expect(views().previousElementSibling?.textContent).toContain('GitOps')
  expect(views().nextElementSibling?.querySelector('input')).toBeTruthy()
  await cleanup()
})

it('loads the cluster skeleton on a direct link before discovery resolves', async () => {
  discoveryLoading.current = true
  const { host, cleanup } = await renderGitOps('/gitops?view=clusters')
  expect(host.textContent).toContain('Clusters that Sveltos manages.')
  expect(host.textContent).not.toContain('No managed clusters')
  expect(lists).not.toHaveBeenCalled()
  await cleanup()
})

it('uses Profiles for both views when unrelated APIs have the same resource names', async () => {
  discovery.length = 0
  discovery.push(
    { name: 'sveltosclusters', group: 'lib.projectsveltos.io' },
    { name: 'profiles', group: 'config.projectsveltos.io' },
    { name: 'helmreleases', group: 'example.org' },
  )
  coverage.current = { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] }
  const { host, cleanup } = await renderGitOps('/gitops?view=clusters')
  await settle(80)
  const profiles = host.querySelector<HTMLAnchorElement>('nav[aria-label="GitOps views"] a')!
  expect(profiles.textContent).toBe('Profiles')
  await act(async () => profiles.click())
  await settle(80)
  expect(host.querySelector('nav[aria-label="GitOps views"] a')?.textContent).toBe('Profiles')
  await cleanup()
})
