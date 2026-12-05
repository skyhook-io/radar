// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, expect, it, vi } from 'vitest'
import { GitOpsView } from './GitOpsView'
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

it('loads registrations and delivery for a discovered Sveltos fleet in the selected scope', async () => {
  const configGroup = 'config.projectsveltos.io'
  const clusterGroup = 'lib.projectsveltos.io'
  const inventory = {
    clusterprofiles: fixture.profiles,
    profiles: fixture.namespacedProfiles,
    clustersummaries: fixture.summaries,
    sveltosclusters: fixture.clusters,
  }
  discovery.mockReturnValue(Object.keys(inventory).map(name => ({
    name, group: name === 'sveltosclusters' ? clusterGroup : configGroup,
  })))
  lists.mockReset().mockImplementation(async (kind: keyof typeof inventory) => {
    const read = kind === 'clusterprofiles' ? { type: 'cluster' } : { type: 'namespaces', namespaces: { count: 1, names: ['fleet'] } }
    return { items: inventory[kind], coverage: { status: 'complete', scope: read, read, gaps: [] } }
  })
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const path = new URL(String(input), 'http://radar.example').pathname
    if (path === '/api/resource-counts') return Response.json({ counts: {} })
    return Response.json({ error: 'Unavailable' }, { status: 404 })
  }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={['/gitops']}>
        <QueryClientProvider client={client}><GitOpsView namespaces={['fleet']} onOpenResource={() => {}} /></QueryClientProvider>
      </MemoryRouter>,
    ))
    const clusterTab = () => [...host.querySelectorAll('button')].find(el => el.textContent === 'Clusters2')
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(clusterTab()).toBeDefined()
    })
    expect(lists.mock.calls.map(([kind]) => kind).sort()).toEqual(Object.keys(inventory).sort())
    expect(lists).toHaveBeenCalledWith('sveltosclusters', { group: clusterGroup, namespaces: ['fleet'], summary: true })
    await act(async () => clusterTab()!.click())
    const spokeB = [...host.querySelectorAll('tbody tr')].find(row => row.textContent?.includes('fleet/spoke-b'))
    expect(spokeB?.querySelector('a')?.getAttribute('href')).toBe(`/gitops/detail/sveltosclusters/fleet/spoke-b?apiGroup=${clusterGroup}`)
    expect(spokeB?.textContent).toContain('1 failed · 1 blocked')
  } finally {
    await act(async () => root.unmount())
    client.clear()
  }
})
