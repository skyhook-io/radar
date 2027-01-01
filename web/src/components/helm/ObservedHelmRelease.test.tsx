// @vitest-environment jsdom
import { act, type ReactElement } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { HelmInventory, ObservedHelmRelease } from '../../types'
import { ApiError, fetchJSON, isHelmReleaseNotCollected, isHelmReleaseReadDenied } from '../../api/client'
import { SECRETS_NOT_COLLECTED_BODY, SECRETS_NOT_COLLECTED_TITLE } from '@skyhook-io/k8s-ui/utils/secret-collection'
import { KeyboardShortcutProvider, RemoteManagerViewContext, GitOpsWriteWarning, ManagedByChip, HelmManagedByChip, evaluateGitOpsWriteGuard, type ManagerAnswer } from '@skyhook-io/k8s-ui'
import { NavCustomizationProvider, type RemoteManager } from '../../context/NavCustomization'
import { RemoteManagerSlot } from '../gitops/RemoteManagers'
import { HelmView, sortRows } from './HelmView'
import { ObservedHelmNotice } from './ObservedHelmNotice'

const inventoryState = vi.hoisted(() => ({
  current: { data: undefined, isPending: false, error: null } as { data?: unknown; isPending: boolean; error: unknown },
  refetchUpgrades: vi.fn(),
  upgradesAsked: [] as string[],
  upgradeError: null as Error | null,
}))

vi.mock('../../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/client')>()),
  useHelmInventory: () => ({ ...inventoryState.current, dataUpdatedAt: 0, isFetching: false, refetch: vi.fn() }),
  useHelmBatchUpgradeInfo: (namespaces: string[]) => ((inventoryState.upgradesAsked = namespaces), { data: undefined, isLoading: false, error: inventoryState.upgradeError, refetch: inventoryState.refetchUpgrades }),
}))
vi.mock('../../context/ConnectionContext', () => ({ useConnection: () => ({ connection: { state: 'connected' } }) }))
vi.mock('./ChartBrowser', () => ({ ChartBrowser: () => null }))
vi.mock('@skyhook-io/k8s-ui', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@skyhook-io/k8s-ui')>()),
  FreshnessControl: ({ onRefresh }: { onRefresh: () => void }) => <button onClick={onRefresh}>Refresh</button>,
}))
vi.mock('./InstallWizard', () => ({ InstallWizard: () => null }))

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

let root: Root | undefined

function mount(element: ReactElement): HTMLElement {
  const container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => root!.render(element))
  return container
}

afterEach(() => {
  act(() => root?.unmount())
  root = undefined
  inventoryState.upgradeError = null
  document.body.innerHTML = ''
})

const observed: ObservedHelmRelease = { name: 'api', namespace: 'team-b', chart: 'api', chartVersion: '1.2.3', appVersion: '9.9', resourceCount: 3, resourceHealth: 'healthy', healthSummary: '1/1 ready' }

function denied(rows: ObservedHelmRelease[]): HelmInventory {
  return { releases: [], observed: rows, storageDenied: { count: 2, names: ['team-a', 'team-b'] }, objectCoverage: { status: 'complete', gaps: [] } }
}

// /api/helm/inventory when Radar runs with --secret-access=none and reads as
// itself: no rows from Helm, every namespace unread, and the reason.
function notCollected(rows: ObservedHelmRelease[]): HelmInventory {
  return { releases: [], observed: rows, storageDenied: { extent: 'all' }, storageNotCollected: true, objectCoverage: { status: 'complete', gaps: [] } }
}

function renderView(state: Partial<typeof inventoryState.current>, onReleaseClick?: Parameters<typeof HelmView>[0]['onReleaseClick'], namespaces: string[] = []) {
  inventoryState.current = { data: undefined, isPending: false, error: null, ...state }
  return mount(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>
        <KeyboardShortcutProvider><HelmView namespaces={namespaces} onReleaseClick={onReleaseClick} /></KeyboardShortcutProvider>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

function row(container: HTMLElement, name: string): string {
  const match = [...container.querySelectorAll('tbody tr')].find((tr) => tr.textContent?.startsWith(name))
  expect(match).toBeDefined()
  return match!.textContent ?? ''
}

describe('management cluster links', () => {
  const lead = { group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'baseline' }
  const object = { group: '', kind: 'ConfigMap', name: 'settings', namespace: 'shop' }
  const manager: ManagerAnswer = { state: 'claimed', lead, direct: { object, claims: [{ manager: lead, source: 'sveltos-profile', check: 'missing' }] } }
  const east: RemoteManager = { ref: lead, clusterName: 'east', href: '/east/base', state: 'Delivered', releases: [observed] }

  function renderManagers(remoteManagers: () => Promise<RemoteManager[]>, children: ReactElement, onHostNavigate = vi.fn(), client = new QueryClient()) {
    return mount(
      <QueryClientProvider client={client}>
        <NavCustomizationProvider value={{ remoteManagers, onHostNavigate }}>
          <RemoteManagerViewContext.Provider value={RemoteManagerSlot}>
            <MemoryRouter><KeyboardShortcutProvider>{children}</KeyboardShortcutProvider></MemoryRouter>
          </RemoteManagerViewContext.Provider>
        </NavCustomizationProvider>
      </QueryClientProvider>,
    )
  }

  it('replaces the claim once and links both possible managers in the warning and chip', async () => {
    const onHostNavigate = vi.fn()
    const guard = evaluateGitOpsWriteGuard({ target: object, owner: null, manager, writes: [{ scope: 'spec' }] })
    const view = renderManagers(async () => [east, { ...east, clusterName: 'west', href: '/west/base' }], <>
      <ManagedByChip manager={manager} />
      <GitOpsWriteWarning guard={guard} acknowledged={false} onAcknowledgedChange={() => {}} />
    </>, onHostNavigate)
    expect(view.textContent).toContain('Tracked by')
    await vi.waitFor(() => expect(view.querySelector('a')?.textContent).toContain('ClusterProfile baseline on east'))
    expect(view.textContent).not.toMatch(/Tracked by|Sveltos management cluster/)
    expect(view.querySelectorAll('a[href="/west/base"]')).toHaveLength(2)
    const link = view.querySelector('a')!
    link.click()
    expect(onHostNavigate).toHaveBeenCalledWith('/east/base')
    const modified = new MouseEvent('click', { bubbles: true, cancelable: true, ctrlKey: true })
    const browserClick = vi.fn((event: Event) => {
      expect(event.defaultPrevented).toBe(false)
      event.preventDefault()
    })
    view.addEventListener('click', browserClick, { once: true })
    link.dispatchEvent(modified)
    expect(browserClick).toHaveBeenCalledOnce()
    expect(onHostNavigate).toHaveBeenCalledTimes(1)
  })

  it('links the delivering profile through the controller and keeps it after a failed refresh', async () => {
    const client = new QueryClient()
    const lookup = vi.fn().mockResolvedValueOnce([east]).mockRejectedValue(new Error('offline'))
    const inherited = { ...manager, direct: { object }, via: { ...manager.direct, object: { ...object, kind: 'Deployment', group: 'apps' } } }
    const guard = evaluateGitOpsWriteGuard({ target: object, owner: null, manager, writes: [{ scope: 'spec' }] })
    const view = renderManagers(lookup, <>
      <ManagedByChip manager={inherited} />
      <GitOpsWriteWarning guard={guard} acknowledged={false} onAcknowledgedChange={() => {}} />
    </>, vi.fn(), client)
    await vi.waitFor(() => expect(view.querySelector('a')?.textContent).toContain('via Deployment'))
    await act(async () => { await client.invalidateQueries() })
    await vi.waitFor(() => expect(view.textContent).toContain('Refresh failed. Last successful check:'))
    expect(lookup).toHaveBeenCalledTimes(2)
    expect(view.querySelector('a')?.getAttribute('href')).toBe('/east/base')
  })

  it('skips the host for a local profile and an unrelated resource', () => {
    const lookup = vi.fn()
    const local: ManagerAnswer = { ...manager, direct: { object, claims: [{ manager: lead, source: 'sveltos-profile', check: 'not-recording' }] } }
    const view = renderManagers(lookup, <>
      <ManagedByChip manager={local} onNavigate={vi.fn()} />
      <ManagedByChip manager={{ state: 'none', direct: { object } }} />
    </>)
    expect(view.querySelector('button')?.textContent).toContain('ClusterProfile baseline')
    expect(lookup).not.toHaveBeenCalled()
  })

  it('leaves the tracking chip in place on failure', async () => {
    const lookup = vi.fn().mockRejectedValue(new Error('offline'))
    const view = renderManagers(lookup, <ManagedByChip manager={manager} />)
    await vi.waitFor(() => expect(lookup).toHaveBeenCalledOnce())
    await act(async () => { await lookup.mock.results[0].value.catch(() => {}) })
    expect(view.textContent).toContain('Tracked by')
    expect(view.querySelector('a')).toBeNull()
  })

  it('matches a Profile only in the namespace named by the object', async () => {
    const profile = { ...lead, kind: 'Profile', namespace: 'team' }
    const answer: ManagerAnswer = {
      ...manager, lead: profile,
      direct: { object, claims: [{ manager: profile, source: 'sveltos-profile', check: 'missing' }] },
    }
    const view = renderManagers(async () => [
      east,
      { ...east, ref: { ...profile, namespace: 'tenant' }, href: '/east/tenant' },
      { ...east, ref: profile, href: '/east/team' },
    ], <ManagedByChip manager={answer} />)
    await vi.waitFor(() => expect(view.querySelector('a')?.href).toContain('/east/team'))
    expect(view.querySelectorAll('a')).toHaveLength(1)
  })

  it('keeps uncertain object links qualified and excludes previews and former matches', async () => {
    const rows = [
      { ...east, outsideMatch: true },
      { ...east, state: 'Dry run' },
      { ...east, state: 'Dry run failed' },
      { ...east, state: 'Would conflict' },
      { ...east, state: 'Pending' },
      { ...east, state: 'No access' },
      { ...east, state: 'Unavailable' },
      { ...east, state: 'Not reported' },
      { ...east, state: 'Cleaning up' },
    ]
    const guard = evaluateGitOpsWriteGuard({ target: object, owner: null, manager, writes: [{ scope: 'spec' }] })
    const view = renderManagers(async () => [
      ...rows.map((m, i) => ({ ...m, href: '/ignored/' + i })),
      { ...east, state: undefined },
      { ...east, clusterName: 'west', href: '/west/base', state: 'In conflict' },
      { ...east, clusterName: 'north', href: '/north/base', syncMode: 'OneTime' },
    ], <>
      <ManagedByChip manager={manager} />
      <GitOpsWriteWarning guard={guard} acknowledged={false} onAcknowledgedChange={() => {}} />
    </>)
    await vi.waitFor(() => expect(view.querySelectorAll('a')).toHaveLength(6))
    expect(view.textContent).toContain('on east. Delivery status unknown.')
    expect(view.textContent).toContain('on west. Delivery to this cluster: In conflict.')
    expect(view.textContent).toContain('Check delivery before editing')
    expect(view.textContent).not.toContain('Managed by')
    expect(view.textContent).toContain('Tracked by')
  })

  it('refreshes the open list and leaves Enter to the focused profile', async () => {
    const open = vi.fn()
    const lookup = vi.fn().mockResolvedValueOnce([east])
      .mockResolvedValueOnce([{ ...east, clusterName: 'west', href: '/west/base' }])
      .mockResolvedValue([])
    inventoryState.current = { data: denied([{ ...observed, name: 'aaa' }, observed]), isPending: false, error: null }
    const view = renderManagers(lookup, <HelmView namespaces={[]} onReleaseClick={open} />)
    await vi.waitFor(() => expect(view.querySelector('a[href="/east/base"]')).toBeTruthy())
    const refresh = [...view.querySelectorAll('button')].find(b => b.textContent === 'Refresh')!
    act(() => refresh.click())
    await vi.waitFor(() => expect(view.querySelector('a[href="/west/base"]')).toBeTruthy())
    const link = view.querySelector<HTMLAnchorElement>('tbody a')!
    const first = view.querySelector<HTMLTableRowElement>('tbody tr')!
    first.scrollIntoView = vi.fn()
    act(() => document.body.dispatchEvent(new KeyboardEvent('keydown', { key: 'j', bubbles: true })))
    expect(first.scrollIntoView).toHaveBeenCalled()
    link.focus()
    const enter = new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true })
    act(() => link.dispatchEvent(enter))
    expect(enter.defaultPrevented).toBe(false)
    expect(open).not.toHaveBeenCalled()
    act(() => refresh.click())
    await vi.waitFor(() => expect(row(view, observed.name)).not.toContain('Sveltos'))
    expect(lookup).toHaveBeenCalledTimes(3)
  })

  it('renders standalone inventory without a missing query function', () => {
    const errors = vi.spyOn(console, 'error')
    try {
      expect(row(renderView({ data: denied([observed]) }), 'api')).not.toContain('Sveltos')
      expect(errors.mock.calls.flat().join(' ')).not.toContain('No queryFn')
    } finally {
      errors.mockRestore()
    }
  })

  it('opens the release once from one badge when two clusters report the same release', async () => {
    const open = vi.fn()
    inventoryState.current = { data: denied([observed]), isPending: false, error: null }
    const view = renderManagers(async () => [east, { ...east, clusterName: 'west', href: '/west/base' }],
      <HelmView namespaces={[]} onReleaseClick={open} />)
    await vi.waitFor(() => expect(row(view, 'api').match(/Sveltos/g)).toHaveLength(1))
    const badge = view.querySelector<HTMLButtonElement>('tbody button[aria-label*="Sveltos"]')!
    act(() => badge.click())
    expect(open).toHaveBeenCalledOnce()
    expect(open).toHaveBeenCalledWith(observed.namespace, observed.name, undefined, true, false)
  })

  it('shares one lookup across inventory and chart objects and respects local controllers', async () => {
    const releases = [observed, { ...observed, name: 'store' }, { ...observed, name: 'gateway' }, { ...observed, name: 'batch' }]
    const lookup = vi.fn().mockResolvedValue([{ ...east, releases }])
    inventoryState.current = { data: denied([
      observed, releases[1],
      { ...releases[2], managedByFluxHelmRelease: 'ops/router' },
      { ...releases[3], controller: { tool: 'k3s', kind: 'HelmChart', group: 'helm.cattle.io', namespace: 'ops', name: 'jobs' } },
      { ...observed, name: 'other', namespace: 'shop' },
    ]), isPending: false, error: null }
    const view = renderManagers(lookup, <>
      <HelmView namespaces={[]} />
      <HelmManagedByChip owner={observed} />
      <HelmManagedByChip owner={{ ...observed, namespace: 'shop' }} />
    </>)
    await vi.waitFor(() => expect(row(view, 'api')).toContain('Sveltos'))
    expect(row(view, 'store')).toContain('Sveltos')
    expect(row(view, 'api')).not.toContain('baseline')
    expect(row(view, 'gateway')).toContain('Flux')
    expect(row(view, 'batch')).toContain('k3s')
    expect(view.querySelectorAll('a[href="/east/base"]')).toHaveLength(3)
    expect(view.textContent).toContain('Managed by Helm')
    expect(view.textContent).toContain('Release managed by')
    expect(lookup).toHaveBeenCalledOnce()
  })
})

describe('Helm list without Secret access', () => {
  it('never shows a status, revision or update time for an observed row', () => {
    const text = row(renderView({ data: denied([observed]) }), 'api')
    expect(text).toContain('Unknown')
    expect(text).toContain('api-1.2.3')
    expect(text).not.toMatch(/deployed/i)
  })

  it('names several charts instead of picking one, and an unlabelled chart as unknown', () => {
    const container = renderView({ data: denied([
      { name: 'umbrella', namespace: 'team-b', otherCharts: ['parent-2.0.0', 'sub-0.5.0'], resourceCount: 4 },
      { name: 'plain', namespace: 'team-b', resourceCount: 1 },
    ]) })
    expect(row(container, 'umbrella')).toContain('Several charts')
    expect(row(container, 'plain').match(/Unknown/g)).toHaveLength(2)
  })

  it('says versions are mixed rather than picking one', () => {
    const text = row(renderView({ data: denied([
      { name: 'api', namespace: 'team-b', chart: 'api', chartVersions: ['1.0.0', '2.0.0'], appVersions: ['1', '2'], resourceCount: 4 },
    ]) }), 'api')
    expect(text).toContain('api, mixed versions')
    expect(text).toContain('Mixed')
    expect(text).toContain('versions differ')
    expect(text).not.toContain('api-2.0.0')
    expect(row(renderView({ data: denied([observed]) }), 'api')).not.toContain('versions differ')
  })

  it('finds a release with several charts by any of their names', () => {
    const container = renderView({ data: denied([
      { name: 'umbrella', namespace: 'team-b', otherCharts: ['parent-2.0.0', 'sub-0.5.0'], resourceCount: 4 },
      observed,
    ]) })
    const search = container.querySelector<HTMLInputElement>('input[placeholder="Search releases..."]')!
    const setValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!
    act(() => {
      setValue.call(search, 'parent')
      search.dispatchEvent(new Event('input', { bubbles: true }))
    })
    const names = [...container.querySelectorAll('tbody tr')].map((tr) => tr.textContent ?? '')
    expect(names.some((text) => text.startsWith('umbrella'))).toBe(true)
    expect(names.some((text) => text.startsWith('api'))).toBe(false)
  })

  it('does not let an empty list read as no releases', () => {
    const text = renderView({ data: denied([]) }).textContent
    expect(text).toContain('No releases found on the objects you can read')
    expect(text).toContain('doesn’t mean there are no releases')
    expect(text).not.toContain('No Helm releases found')
    expect(text).not.toContain('Browse charts to install')
  })

  it('shows no callout when everything came from Helm', () => {
    const text = renderView({ data: { releases: [], observed: [] } }).textContent
    expect(text).toContain('No Helm releases found')
    expect(text).not.toContain('Built from labels and annotations')
  })

  it('does not refresh upgrade checks when no row came from Helm', () => {
    inventoryState.refetchUpgrades.mockClear()
    const container = renderView({ data: denied([observed]) })
    const refresh = [...container.querySelectorAll('button')].find((b) => b.textContent === 'Refresh')!
    act(() => refresh.click())
    expect(inventoryState.refetchUpgrades).not.toHaveBeenCalled()
  })

  it('still refreshes upgrade checks for rows from Helm', () => {
    inventoryState.refetchUpgrades.mockClear()
    const release = { name: 'x', namespace: 'ns', chart: 'c', chartVersion: '1', appVersion: '1', status: 'deployed', revision: 1, updated: '2026-01-01T00:00:00Z' }
    const container = renderView({ data: { releases: [release], observed: [] } })
    const refresh = [...container.querySelectorAll('button')].find((b) => b.textContent === 'Refresh')!
    act(() => refresh.click())
    expect(inventoryState.refetchUpgrades).toHaveBeenCalledOnce()
  })

  it('lists numbered namespaces and releases in number order until a column is clicked', () => {
    const container = renderView({ data: denied([
      { ...observed, name: 'app-1', namespace: 'team-10' },
      { ...observed, name: 'app-1', namespace: 'team-2' },
      { ...observed, name: 'app-10', namespace: 'team-2' },
      { ...observed, name: 'app-2', namespace: 'team-2' },
    ]) })
    const rows = [...container.querySelectorAll<HTMLTableRowElement>('tbody tr')].map((tr) => [...tr.cells].slice(0, 2).map((cell) => cell.querySelector('span')?.textContent).join(' '))
    expect(rows).toEqual(['app-1 team-2', 'app-2 team-2', 'app-10 team-2', 'app-1 team-10'])
  })

  it('waits rather than saying there are no releases while the read has not started', () => {
    expect(renderView({ isPending: true }).textContent).not.toContain('No Helm releases found')
  })

  it('keeps the restricted state for a Radar without the inventory', () => {
    expect(renderView({ error: new ApiError('forbidden', 403) }).textContent).toContain('Access Restricted')
  })
})

describe('columns only Helm can fill', () => {
  const headers = (container: HTMLElement) => [...container.querySelectorAll('th')].map((th) => th.textContent)

  it('drops revision and update time when no row has them', () => {
    const labels = headers(renderView({ data: denied([observed]) }))
    expect(labels.join()).toContain('Status')
    expect(labels.join()).not.toMatch(/Rev|Updated/)
  })

  it('keeps them when any row came from Helm', () => {
    const data = { ...denied([observed]), releases: [{ name: 'web', namespace: 'team-a', chart: 'web', chartVersion: '1', appVersion: '1', status: 'deployed', revision: 2, updated: '2026-01-01T00:00:00Z' }] }
    expect(headers(renderView({ data })).join()).toMatch(/Rev.*Updated/)
  })
})

describe('health on an observed row', () => {
  it('states healthy objects as a count, with no green mark beside an unknown status', () => {
    const container = renderView({ data: denied([observed]) })
    expect(row(container, 'api')).toContain('1/1 ready')
    expect(container.querySelector('tbody .badge-sm .rounded-full')).toBeNull()
  })

  it('keeps the mark on a real problem', () => {
    const container = renderView({ data: denied([{ ...observed, resourceHealth: 'unhealthy', healthSummary: '0/1 ready' }]) })
    expect(row(container, 'api')).toContain('0/1 ready')
    expect(container.querySelector('tbody .badge-sm .rounded-full')).not.toBeNull()
  })
})

describe('ObservedHelmNotice', () => {
  it('names what it reads and that it can miss things, before any expanding', () => {
    const text = mount(<ObservedHelmNotice inventory={denied([observed])} />).textContent
    expect(text).toContain('Built from labels and annotations, not Helm’s own records')
    for (const name of ['meta.helm.sh/release-name', 'meta.helm.sh/release-namespace', 'helm.sh/chart', 'app.kubernetes.io/version']) {
      expect(text).toContain(name)
    }
    expect(text).toContain('source of truth Helm itself uses, so this view can miss things, and a failed release can look fine')
    expect(text).toContain('in team-a, team-b')
  })

  it('keeps the detail behind the disclosure', () => {
    const container = mount(<ObservedHelmNotice inventory={denied([observed])} />)
    const toggle = container.querySelector('button')!
    expect(toggle.textContent).toContain('What’s affected')
    expect(toggle.getAttribute('aria-expanded')).toBe('false')
    expect(container.textContent).toContain('If Kubernetes denied the read')
    expect(container.textContent).toContain('That opens every Secret there')
    act(() => toggle.click())
    expect(toggle.getAttribute('aria-expanded')).toBe('true')
    expect(container.textContent).toContain('Releases that failed before creating any object.')
    for (const heading of ['Not shown', 'Not listed', 'Can differ from Helm']) {
      expect(container.querySelector(`section[aria-label="${heading}"]`)).not.toBeNull()
    }
  })

  it('leaves the protected namespace out of a notice about another namespace', () => {
    const inventory = { ...denied([]), storageProtectedNamespace: 'team-a' }
    const text = mount(<ObservedHelmNotice inventory={inventory} />).textContent
    expect(text).toContain('Secrets in team-b, so')
    expect(text).not.toContain('team-a')
    expect(text).not.toContain('protects')
    expect(text).toContain('If Kubernetes denied the read, Helm needs get and list access')
  })

  it('does not count the protected namespace', () => {
    const names = ['a', 'b', 'c', 'd', 'radar']
    const text = mount(<ObservedHelmNotice inventory={{ ...denied([]), storageDenied: { count: 5, names }, storageProtectedNamespace: 'radar' }} />).textContent
    expect(text).toContain('in 4 namespaces')
  })

  it('counts namespaces it cannot name', () => {
    const text = mount(<ObservedHelmNotice inventory={{ ...denied([]), storageDenied: { count: 80 } }} />).textContent
    expect(text).toContain('in 80 namespaces')
  })

  it('speaks of the whole view when everything was denied', () => {
    const text = mount(<ObservedHelmNotice inventory={{ ...denied([]), storageDenied: { extent: 'all' } }} />).textContent
    expect(text).toContain('Radar can’t read Helm’s release Secrets here')
  })

  it('says where the rows come from when only some are observed', () => {
    const inventory = { ...denied([observed]), releases: [{ name: 'x' } as HelmInventory['releases'][number]], storageDenied: { count: 1, names: ['team-b'] } }
    expect(mount(<ObservedHelmNotice inventory={inventory} />).textContent).toContain('releases there come from')
  })

  it('adds what the object read itself did not reach', () => {
    const inventory: HelmInventory = { ...denied([]), objectCoverage: { status: 'partial', gaps: [{ code: 'kind_sync_pending', action: 'retry' }] } }
    expect(mount(<ObservedHelmNotice inventory={inventory} />).textContent).toContain('Some objects weren’t read (still loading)')
  })
})

describe('Helm list when Radar protects its own namespace', () => {
  const fromHelm = { name: 'web', namespace: 'team-a', chart: 'web', chartVersion: '1.0.0', appVersion: '1', status: 'deployed', revision: 4, updated: '2026-01-01T00:00:00Z' } as HelmInventory['releases'][number]
  const radar: ObservedHelmRelease = { ...observed, name: 'radar', namespace: 'radar', chart: 'radar' }
  const ownOnly = { releases: [fromHelm], observed: [radar], storageDenied: { count: 1, names: ['radar'] }, storageProtectedNamespace: 'radar', objectCoverage: { status: 'complete' as const, gaps: [] } }
  const callouts = (container: HTMLElement) => container.querySelectorAll('section[aria-label]')
  const markReason = (container: HTMLElement) => {
    vi.useFakeTimers()
    const mark = [...container.querySelectorAll<HTMLElement>('[tabindex="0"]')].find((el) => el.textContent === 'Limited details')!
    act(() => { mark.parentElement!.dispatchEvent(new MouseEvent('mouseover', { bubbles: true })); vi.advanceTimersByTime(1000) })
    vi.useRealTimers()
    return document.querySelector('[role="tooltip"]')?.textContent
  }

  it('shows no callout when nothing else is unread, and marks the release there', async () => {
    const container = renderView({ data: ownOnly })
    expect(callouts(container)).toHaveLength(0)
    expect(row(container, 'radar')).toContain('Limited details')
    expect(row(container, 'web')).not.toContain('Limited details')
    expect(markReason(container)).toContain('Radar protects its own namespace')
  })

  it('marks a release stored there and deployed elsewhere, and not the reverse', () => {
    const container = renderView({ data: { ...ownOnly, observed: [{ ...observed, name: 'stored', storageNamespace: 'radar' }, { ...radar, name: 'placed', storageNamespace: 'flux-system' }], storageDenied: { count: 2, names: ['flux-system', 'radar'] } } })
    expect(row(container, 'stored')).toContain('Limited details')
    expect(row(container, 'placed')).not.toContain('Limited details')
  })

  it('shows a failed upgrade check only beside releases it could be about', () => {
    inventoryState.upgradeError = new Error('index unavailable')
    expect(renderView({ data: { ...ownOnly, releases: [] } }).textContent).not.toContain('Upgrade checks failed')
    act(() => root?.unmount())
    expect(renderView({ data: ownOnly }).textContent).toContain('Upgrade checks failed: index unavailable')
  })

  it('leaves the protected namespace out of the upgrade check', () => {
    renderView({ data: ownOnly }, undefined, ['radar', 'team-a'])
    expect(inventoryState.upgradesAsked).toEqual(['team-a'])
  })

  it('marks a release stored outside the picked namespaces when no callout explains it', () => {
    const container = renderView({ data: { ...ownOnly, observed: [{ ...observed, storageNamespace: 'flux-system' }] } })
    expect(callouts(container)).toHaveLength(0)
    expect(row(container, 'api')).toContain('Limited details')
    expect(markReason(container)).toBe('Helm records this in its release Secret, which wasn’t read here.')
  })

  it('keeps the callout for another unread namespace, and the mark only on the protected one', () => {
    const container = renderView({ data: { ...ownOnly, observed: [observed, radar], storageDenied: { count: 2, names: ['radar', 'team-b'] } } })
    expect(callouts(container)[0].textContent).toContain('Secrets in team-b, so')
    expect(row(container, 'api')).not.toContain('Limited details')
    expect(row(container, 'radar')).toContain('Limited details')
  })

  it('says some objects weren’t read, without questioning the releases Helm answered for', () => {
    const container = renderView({ data: { ...ownOnly, objectCoverage: { status: 'partial', gaps: [{ code: 'read_error', action: 'retry' }] } } })
    expect(callouts(container)).toHaveLength(1)
    expect(container.textContent).toContain('may be missing or incomplete (the read failed)')
    expect(container.textContent).toContain('Releases read from Helm’s own records aren’t affected')
    expect(container.textContent).not.toContain('Built from labels')
  })

  it('treats a denied namespace from a Radar that names no protected one as denied', () => {
    const container = renderView({ data: { ...ownOnly, storageProtectedNamespace: undefined } })
    expect(callouts(container)[0].textContent).toContain('Radar can’t read Helm’s release Secrets in radar')
    expect(row(container, 'radar')).not.toContain('Limited details')
  })

  it('says a release there may not be listed when the list is empty', () => {
    const container = renderView({ data: { ...ownOnly, releases: [], observed: [] } })
    expect(callouts(container)).toHaveLength(0)
    expect(container.textContent).toContain('No Helm releases found')
    expect(container.textContent).toContain('a release stored there may not be listed')
  })

  it('shows neither for a local Radar that read everything', () => {
    const container = renderView({ data: { releases: [fromHelm], observed: [] } })
    expect(callouts(container)).toHaveLength(0)
    expect(container.textContent).not.toContain('Limited details')
  })
})

describe('Helm list when Radar does not collect Secrets', () => {
  it('says Secrets are not collected instead of how to get access', () => {
    const container = renderView({ data: notCollected([observed]) })
    const callout = container.querySelector(`section[aria-label="${SECRETS_NOT_COLLECTED_TITLE}"]`)
    expect(callout).not.toBeNull()
    expect(callout!.textContent).toContain(SECRETS_NOT_COLLECTED_BODY)
    expect(callout!.textContent).toContain('this list comes from labels and annotations on deployed objects')
    expect(callout!.textContent).not.toContain('If Kubernetes denied the read')
    expect(callout!.textContent).not.toContain('Radar can’t read Helm’s release Secrets')
    expect(row(container, 'api')).toContain('api-1.2.3')
  })

  it('opens a row as not collected', () => {
    const onReleaseClick = vi.fn()
    const container = renderView({ data: notCollected([observed]) }, onReleaseClick)
    act(() => (container.querySelector('tbody tr') as HTMLElement).click())
    expect(onReleaseClick).toHaveBeenCalledWith('team-b', 'api', undefined, true, true)
  })

  it('keeps the access wording for a denied caller', () => {
    const onReleaseClick = vi.fn()
    const container = renderView({ data: denied([observed]) }, onReleaseClick)
    expect(container.textContent).toContain('If Kubernetes denied the read')
    expect(container.textContent).not.toContain(SECRETS_NOT_COLLECTED_TITLE)
    act(() => (container.querySelector('tbody tr') as HTMLElement).click())
    expect(onReleaseClick).toHaveBeenCalledWith('team-b', 'api', undefined, true, false)
  })
})

describe('isHelmReleaseNotCollected', () => {
  afterEach(() => vi.unstubAllGlobals())

  const respond = (status: number, body: unknown) =>
    vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })))
  const readError = () => fetchJSON('/helm/releases/apps/api').then(() => undefined, (error: unknown) => error)

  it('matches the answer Radar sends when it does not collect Secrets', async () => {
    respond(503, {
      error: "failed to get release: Radar doesn't collect Secrets on this cluster: a cluster admin turned off its access to Secrets (rbac.secretAccess: none)",
      error_code: 'radar_kind_not_collected',
    })
    expect(isHelmReleaseNotCollected(await readError())).toBe(true)
  })

  it('leaves other failures alone', async () => {
    respond(503, { error: 'cluster unreachable' })
    expect(isHelmReleaseNotCollected(await readError())).toBe(false)
    respond(403, { error: 'no', error_code: 'release_read_denied' })
    expect(isHelmReleaseNotCollected(await readError())).toBe(false)
  })
})

describe('sortRows', () => {
  const full = (name: string, status: string, revision: number) => ({
    observed: false as const,
    release: { name, namespace: 'ns', chart: 'c', chartVersion: '1', appVersion: '1', status, revision, updated: '2026-01-01T00:00:00Z' } as HelmInventory['releases'][number],
  })
  const seen = (name: string) => ({ observed: true as const, release: { name, namespace: 'ns', resourceCount: 1 } })
  const names = (rows: ReturnType<typeof sortRows>) => rows.map((row) => row.release.name)

  it('sorts an unknown value last in both directions', () => {
    const rows = [seen('seen-10'), full('a', 'deployed', 2), seen('seen-2'), full('b', 'failed', 1)]
    expect(names(sortRows(rows, 'revision', 'asc'))).toEqual(['b', 'a', 'seen-2', 'seen-10'])
    expect(names(sortRows(rows, 'revision', 'desc'))).toEqual(['a', 'b', 'seen-2', 'seen-10'])
  })

  it('sorts what an observed row does know alongside the rest', () => {
    const rows = [seen('app-10'), full('app-1', 'deployed', 2), full('app-11', 'deployed', 2), seen('app-2')]
    expect(names(sortRows(rows, 'name', 'asc'))).toEqual(['app-1', 'app-2', 'app-10', 'app-11'])
    expect(names(sortRows(rows, 'name', 'desc'))).toEqual(['app-11', 'app-10', 'app-2', 'app-1'])
  })

  it('keeps releases with the same status in name order in both directions', () => {
    const rows = [full('app-10', 'deployed', 1), full('app-2', 'deployed', 1), full('app-1', 'failed', 1)]
    expect(names(sortRows(rows, 'status', 'asc'))).toEqual(['app-2', 'app-10', 'app-1'])
    expect(names(sortRows(rows, 'status', 'desc'))).toEqual(['app-1', 'app-2', 'app-10'])
  })
})

describe('isHelmReleaseReadDenied', () => {
  it('matches only the caller being refused Helm storage', () => {
    expect(isHelmReleaseReadDenied(new ApiError('no', 403, { error_code: 'release_read_denied' }))).toBe(true)
    expect(isHelmReleaseReadDenied(new ApiError('no', 403))).toBe(false)
    expect(isHelmReleaseReadDenied(new ApiError('no', 403, { error_code: 'other' }))).toBe(false)
    expect(isHelmReleaseReadDenied(new ApiError('no', 500, { error_code: 'release_read_denied' }))).toBe(false)
  })

  it('matches Radar refusing its own namespace, so a shared link there opens the release from its objects', () => {
    expect(isHelmReleaseReadDenied(new ApiError('Blocked in Radar: you can\'t read Secrets in namespace "radar" here. Use kubectl, or ask a cluster admin.', 403))).toBe(true)
  })
})
