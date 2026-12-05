// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, expect, it, vi } from 'vitest'
import { GitOpsView } from './GitOpsView'
import { ApiError } from '../../api/client'
import fixture from '../../../../packages/k8s-ui/src/components/gitops/fixtures/sveltos-v1.18-eks.json'

// The table polls every row kind, so each list must ask the server for the
// summary shape: full Applications and Kustomizations carry status.resources
// and status.inventory, which the rows never read.

const { lists, discovery } = vi.hoisted(() => ({ lists: vi.fn(), discovery: vi.fn() }))
vi.mock('../../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/client')>()),
  fetchResourceList: (kind: string, options: unknown) => lists(kind, options),
}))
vi.mock('../../api/apiResources', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/apiResources')>()),
  useAPIResources: () => ({
    data: discovery(),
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

afterEach(() => { document.body.innerHTML = '' })

const configGroup = 'config.projectsveltos.io'
const clusterGroup = 'lib.projectsveltos.io'
const inventory = {
  clusterprofiles: fixture.profiles,
  profiles: fixture.namespacedProfiles,
  clustersummaries: fixture.summaries,
  sveltosclusters: fixture.clusters,
}

function sveltosList(kind: keyof typeof inventory) {
  const read = kind === 'clusterprofiles' ? { type: 'cluster' } : { type: 'namespaces', namespaces: { count: 1, names: ['fleet'] } }
  return { items: inventory[kind], coverage: { status: 'complete', scope: read, read, gaps: [] } }
}

function discoverSveltos(...kinds: (keyof typeof inventory)[]) {
  discovery.mockReturnValue(kinds.map(name => ({
    name, group: name === 'sveltosclusters' ? clusterGroup : configGroup,
  })))
}

function BoardLocation() {
  const { pathname, search } = useLocation()
  return <output aria-label="Location">{pathname + search}</output>
}

async function mountBoard(path = '/gitops') {
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const path = new URL(String(input), 'http://radar.example').pathname
    if (path === '/api/resource-counts') return Response.json({ counts: {} })
    const registration = fixture.clusters.find(cluster => path === `/api/resources/sveltosclusters/fleet/${cluster.metadata.name}`)
    if (registration) return Response.json({ resource: registration })
    return Response.json({ error: 'Unavailable' }, { status: 404 })
  }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  const render = (namespaces = ['fleet']) => act(async () => root.render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={client}>
        <BoardLocation />
        <GitOpsView namespaces={namespaces} onOpenResource={() => {}} />
      </QueryClientProvider>
    </MemoryRouter>,
  ))
  await render()
  return {
    host, render,
    button: (label: string) => [...host.querySelectorAll('button')].find(el => el.textContent === label || el.getAttribute('aria-label') === label),
    search: () => host.querySelector<HTMLInputElement>('input[aria-label="Filter managed clusters"]')!,
    location: () => host.querySelector('output')?.textContent,
    async cleanup() {
      await act(async () => root.unmount())
      client.clear()
    },
  }
}

async function contains(host: HTMLElement, text: string) {
  await vi.waitFor(async () => {
    await act(async () => {})
    expect(host.textContent).toContain(text)
  })
}

it('lists every GitOps row kind in the summary shape', async () => {
  discovery.mockReturnValue([
    { name: 'applications', group: 'argoproj.io' },
    { name: 'kustomizations', group: 'kustomize.toolkit.fluxcd.io' },
    { name: 'helmreleases', group: 'helm.toolkit.fluxcd.io' },
    { name: 'gitrepositories', group: 'source.toolkit.fluxcd.io' },
  ])
  lists.mockReset().mockResolvedValue({ items: [], coverage: { status: 'complete' } })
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

it('keeps Clusters and its filters through a scope refetch and a detail round trip', async () => {
  discoverSveltos('clusterprofiles', 'profiles', 'clustersummaries', 'sveltosclusters')
  let releaseRegistrations: (() => void) | undefined
  lists.mockReset().mockImplementation(async (kind: keyof typeof inventory, { namespaces }: { namespaces: string[] }) => {
    if (kind === 'sveltosclusters' && namespaces.includes('other')) {
      await new Promise<void>(resolve => { releaseRegistrations = resolve })
    }
    return sveltosList(kind)
  })
  const board = await mountBoard('/gitops?namespaces=fleet')
  try {
    await contains(board.host, 'Clusters2')
    expect(lists.mock.calls.map(([kind]) => kind).sort()).toEqual(Object.keys(inventory).sort())
    expect(lists).toHaveBeenCalledWith('sveltosclusters', { group: clusterGroup, namespaces: ['fleet'], summary: true })
    await act(async () => board.button('Clusters2')!.click())
    expect(board.location()).toBe('/gitops?namespaces=fleet&view=clusters')
    const spokeB = [...board.host.querySelectorAll('tbody tr')].find(row => row.textContent?.includes('fleet/spoke-b'))
    expect(spokeB?.querySelector('a')?.getAttribute('href')).toBe(`/gitops/detail/sveltosclusters/fleet/spoke-b?apiGroup=${clusterGroup}&namespaces=fleet`)
    expect(spokeB?.textContent).toContain('1 failed · 1 blocked')
    await act(async () => {
      const search = board.search()
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(search, 'spoke-b')
      search.dispatchEvent(new Event('input', { bubbles: true }))
    })
    await act(async () => board.button('1 with delivery problems')!.click())
    expect(board.location()).toBe('/gitops?namespaces=fleet&view=clusters&q=spoke-b&state=delivery')

    await board.render(['fleet', 'other'])
    expect(board.search().value).toBe('spoke-b')
    expect(board.host.querySelector('[aria-label="Loading…"]')).not.toBeNull()
    expect(board.host.textContent).not.toContain('No managed clusters found')
    await act(async () => releaseRegistrations!())
    await contains(board.host, 'fleet/spoke-b')
    expect(board.button('1 with delivery problems')?.getAttribute('aria-pressed')).toBe('true')

    await act(async () => board.host.querySelector<HTMLAnchorElement>('tbody a')!.click())
    expect(board.location()).toBe(`/gitops/detail/sveltosclusters/fleet/spoke-b?apiGroup=${clusterGroup}&q=spoke-b&state=delivery&namespaces=fleet`)
    await act(async () => board.button('Back')!.click())
    expect(board.location()).toBe('/gitops?view=clusters&q=spoke-b&state=delivery&namespaces=fleet')
    await contains(board.host, 'fleet/spoke-b')
    expect(board.search().value).toBe('spoke-b')
    expect(board.button('1 with delivery problems')?.getAttribute('aria-pressed')).toBe('true')
  } finally {
    releaseRegistrations?.()
    await board.cleanup()
  }
})

it('keeps profile targets visible and names the registration gap when registrations are denied', async () => {
  discoverSveltos('clusterprofiles', 'sveltosclusters')
  lists.mockReset().mockImplementation(async (kind: keyof typeof inventory) => {
    if (kind === 'sveltosclusters') throw new ApiError('Forbidden', 403)
    return sveltosList(kind)
  })
  const board = await mountBoard('/gitops?view=clusters')
  try {
    await contains(board.host, 'fleet/spoke-a')
    expect(board.host.querySelector('tbody tr td:nth-child(2)')?.textContent).toBe('Unknown')
    expect(board.host.querySelector('[role="status"]')?.textContent).toContain("couldn't read all Sveltos cluster registrations")
  } finally {
    await board.cleanup()
  }
})

it.each(['failed', 'partial'] as const)('reports incomplete delivery when the ClusterSummaries read is %s', async status => {
  discoverSveltos('clusterprofiles', 'clustersummaries', 'sveltosclusters')
  lists.mockReset().mockImplementation(async (kind: keyof typeof inventory) => {
    if (kind !== 'clustersummaries') return sveltosList(kind)
    if (status === 'failed') throw new ApiError('Forbidden', 403)
    return { items: [], coverage: { ...sveltosList(kind).coverage, status: 'partial' } }
  })
  const board = await mountBoard('/gitops?view=clusters')
  try {
    await contains(board.host, 'Delivery may be incomplete.')
    expect(board.host.querySelector('[role="status"]')?.textContent).toContain("couldn't read all ClusterSummaries")
    expect(board.host.textContent).not.toContain('Cluster inventory may be incomplete')
    expect(board.button('Clusters2')).toBeDefined()
  } finally {
    await board.cleanup()
  }
})

it('retries a transient profile failure even if the other profile kind returned rows', async () => {
  discoverSveltos('clusterprofiles', 'profiles', 'sveltosclusters')
  vi.useFakeTimers()
  let profileReads = 0
  lists.mockReset().mockImplementation(async (kind: keyof typeof inventory) => {
    if (kind === 'profiles' && ++profileReads === 1) throw new ApiError('Unavailable', 500)
    return sveltosList(kind)
  })
  const board = await mountBoard()
  try {
    await act(async () => { await vi.advanceTimersByTimeAsync(50) })
    expect(board.button('Clusters≥2')).toBeDefined()
    expect(profileReads).toBe(1)
    await act(async () => { await vi.advanceTimersByTimeAsync(2_050) })
    expect(profileReads).toBe(2)
    expect(board.button('Clusters2')).toBeDefined()
  } finally {
    await board.cleanup()
    vi.useRealTimers()
  }
})

it('shows applications for a clusters link on a cluster without Sveltos', async () => {
  discovery.mockReturnValue([{ name: 'kustomizations', group: 'kustomize.toolkit.fluxcd.io' }])
  lists.mockReset().mockResolvedValue({
    items: [{ apiVersion: 'kustomize.toolkit.fluxcd.io/v1', kind: 'Kustomization', metadata: { name: 'apps', namespace: 'flux-system' }, spec: {}, status: {} }],
    coverage: { status: 'complete' },
  })
  const board = await mountBoard('/gitops?view=clusters')
  try {
    await contains(board.host, 'apps')
    expect(board.search()).toBeNull()
  } finally {
    await board.cleanup()
  }
})
