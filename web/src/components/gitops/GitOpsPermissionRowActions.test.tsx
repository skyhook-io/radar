// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { RefreshCw } from 'lucide-react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import type { GitOpsRow } from '@skyhook-io/k8s-ui'
import { GitOpsPermissionRowActions } from './GitOpsPermissionRowActions'
import { SveltosProfilePauseDialog, type ReviewedSveltosProfile } from './SveltosProfilePause'

vi.mock('../../context/RadarUpgradeHost', () => ({ useRadarUpgradeHost: () => ({}) }))
vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
const row = { kindName: 'applications', group: 'argoproj.io', namespace: 'argocd', name: 'demo' } as GitOpsRow
const note = "Couldn't check your permissions. You can still try."
const sync = vi.fn()
let client: QueryClient
let host: HTMLDivElement
let root: ReturnType<typeof createRoot>
let answer: () => Promise<Response>
const requests = vi.fn((input: RequestInfo | URL) => String(input).includes('/gitops/capabilities/') ? answer() : new Promise<Response>(() => {}))

beforeEach(async () => {
  vi.useFakeTimers()
  sync.mockClear()
  requests.mockClear()
  answer = () => new Promise<Response>(() => {})
  vi.stubGlobal('fetch', requests)
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['capabilities'], { features: { gitopsActionCapabilities: true } })
  host = document.createElement('div')
  document.body.append(host)
  root = createRoot(host)
  await act(async () => root.render(
    <QueryClientProvider client={client}>
      <GitOpsPermissionRowActions row={row} items={[{ key: 'sync', label: 'Sync', icon: RefreshCw, onClick: sync }]} />
    </QueryClientProvider>,
  ))
})
afterEach(async () => {
  await act(async () => root.unmount())
  client.clear()
  host.remove()
  vi.useRealTimers()
  vi.unstubAllGlobals()
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
})
async function openMenu() {
  await act(async () => host.querySelector<HTMLButtonElement>('[aria-label="Row actions"]')!.click())
  await act(async () => { await vi.advanceTimersByTimeAsync(1) })
}
// The menu is portaled to the body, outside the row it opens from.
const action = () => document.body.querySelector<HTMLButtonElement>('[role="menuitem"]')!

it('shows the unavailable note only in the open menu after a failed check and permits the action', async () => {
  let reject: (error: Error) => void
  answer = () => new Promise((_, fail) => { reject = fail })
  expect(requests.mock.calls.some(([url]) => String(url).includes('/gitops/capabilities/'))).toBe(false)
  expect(document.body.textContent).not.toContain(note)
  await openMenu()
  expect(document.body.textContent).not.toContain(note)
  await act(async () => {
    reject!(new Error('Permission check failed'))
    await vi.advanceTimersByTimeAsync(1)
  })
  const menu = document.body.querySelector('[role="menu"]')!
  expect(menu.querySelector('p')!.textContent).toBe(note)
  expect(menu.querySelector('p')!.className).toContain('text-theme-text-secondary')
  expect(menu.querySelectorAll('button')).toHaveLength(1)
  expect(action().disabled).toBe(false)
  expect(action().getAttribute('aria-disabled')).not.toBe('true')
  await act(async () => action().click())
  expect(sync).toHaveBeenCalledOnce()
  await act(async () => { await vi.advanceTimersByTimeAsync(1000) })
  expect(document.body.querySelector('[role="menu"]')).toBeNull()
  expect(document.body.textContent).not.toContain(note)
})

it('shows the unavailable note and enables an expired denial while checks remain pending', async () => {
  answer = async () => Response.json({ actions: { sync: { allowed: false, denied: [{ verb: 'patch', resource: 'applications', group: 'argoproj.io', namespace: 'argocd', name: 'demo' }] } } })
  await openMenu()
  expect(action().getAttribute('aria-disabled')).toBe('true')
  expect(document.body.textContent).not.toContain(note)
  answer = () => new Promise<Response>(() => {})
  await act(async () => { await vi.advanceTimersByTimeAsync(119_998) })
  expect(action().getAttribute('aria-disabled')).toBe('true')
  await act(async () => { await vi.advanceTimersByTimeAsync(2) })
  expect(document.body.querySelector('[role="menu"]')!.textContent).toContain(note)
  expect(action().disabled).toBe(false)
  expect(action().getAttribute('aria-disabled')).not.toBe('true')
  await act(async () => action().click())
  expect(sync).toHaveBeenCalledOnce()
})

it('keeps a denied action disabled while the row menu closes', async () => {
  answer = async () => Response.json({ actions: { sync: { allowed: false, denied: [{ verb: 'patch', resource: 'applications', group: 'argoproj.io', namespace: 'argocd', name: 'demo' }] } } })
  await openMenu()
  expect(action().getAttribute('aria-disabled')).toBe('true')

  await act(async () => host.querySelector<HTMLButtonElement>('[aria-label="Row actions"]')!.click())
  expect(document.body.querySelector('[role="menu"]')?.hasAttribute('inert')).toBe(true)
  expect(action().getAttribute('aria-disabled')).toBe('true')
})

it('probes Sveltos ClusterProfile capabilities with _ namespace and disables denied Pause', async () => {
  const sveltosRow = { kindName: 'clusterprofiles', group: 'config.projectsveltos.io', namespace: '', name: 'platform' } as GitOpsRow
  const pause = vi.fn()
  answer = async () => Response.json({
    actions: {
      pause: {
        allowed: false,
        denied: [{ verb: 'patch', resource: 'clusterprofiles', group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'platform' }],
      },
    },
  })
  await act(async () => root.render(
    <QueryClientProvider client={client}>
      <GitOpsPermissionRowActions row={sveltosRow} items={[{ key: 'pause', label: 'Pause', icon: RefreshCw, onClick: pause }]} />
    </QueryClientProvider>,
  ))
  await openMenu()
  expect(requests.mock.calls.some(([url]) => String(url).includes('/gitops/capabilities/clusterprofiles/_/platform'))).toBe(true)
  expect(action().getAttribute('aria-disabled')).toBe('true')
})

it('disables Sveltos Pause with Checking permissions… while the first check is pending and blocks a deferred denial', async () => {
  const sveltosRow = { kindName: 'clusterprofiles', group: 'config.projectsveltos.io', namespace: '', name: 'platform' } as GitOpsRow
  const pause = vi.fn()
  let resolveCheck!: (res: Response) => void
  answer = () => new Promise<Response>(resolve => { resolveCheck = resolve })

  await act(async () => root.render(
    <QueryClientProvider client={client}>
      <GitOpsPermissionRowActions row={sveltosRow} items={[{ key: 'pause', label: 'Pause', icon: RefreshCw, onClick: pause }]} />
    </QueryClientProvider>,
  ))

  await openMenu()
  expect(action().getAttribute('aria-disabled')).toBe('true')
  expect(document.body.textContent).toContain('Checking permissions…')

  // Clicking Pause before the deferred denial resolves must not trigger the action.
  await act(async () => action().click())
  expect(pause).not.toHaveBeenCalled()

  // Resolving with a denial keeps Pause disabled with the denial reason.
  await act(async () => {
    resolveCheck(Response.json({
      actions: {
        pause: {
          allowed: false,
          denied: [{ verb: 'patch', resource: 'clusterprofiles', group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'platform' }],
        },
      },
    }))
    await vi.advanceTimersByTimeAsync(1)
  })
  expect(action().getAttribute('aria-disabled')).toBe('true')
  expect(document.body.textContent).not.toContain('Checking permissions…')
  await act(async () => action().click())
  expect(pause).not.toHaveBeenCalled()
})

it('re-checks capabilities inside SveltosProfilePauseDialog before posting and blocks a deferred denial', async () => {
  vi.useRealTimers()
  let resolveCaps!: (res: Response) => void
  const pausePosts: string[] = []
  vi.stubGlobal('fetch', vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    if (url.includes('/gitops/capabilities/clusterprofiles/_/platform')) {
      return new Promise<Response>(resolve => { resolveCaps = resolve })
    }
    if (url.includes('/gitops/write-evidence')) {
      return Promise.resolve(Response.json({
        uid: 'uid-1',
        resourceVersion: '7',
        paths: [],
        manager: { state: 'none', direct: { object: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'platform' } } },
      }))
    }
    if (url.includes('/sveltos/profiles/clusterprofiles/_/platform/pause') && init?.method === 'POST') {
      pausePosts.push(url)
      return Promise.resolve(Response.json({ resourceVersion: '8', paused: true }))
    }
    return Promise.resolve(Response.json({ error: `Unexpected request: ${url}` }, { status: 404 }))
  }))

  const reviewed: ReviewedSveltosProfile = {
    profile: {
      kind: 'ClusterProfile',
      namespace: '',
      name: 'platform',
      uid: 'uid-1',
      resourceVersion: '7',
      syncMode: 'Continuous',
      paused: false,
      pauseAnnotationPresent: false,
      pauseState: 'active',
      targetsNotEvaluated: false,
      delivery: {
        scope: 'all',
        bucket: 'delivered',
        state: 'delivered',
        urgency: 'ok',
        badgeLabel: 'Delivered',
        badgeSeverity: 'success',
        breakdown: '1/1 delivered',
        certainty: 'exact',
        counts: { total: 1, delivered: 1 },
      },
      relationships: {},
    },
    uid: 'uid-1',
    resourceVersion: '7',
    apiBase: '/api',
    hasExplicitApiBase: false,
    connectionId: undefined,
    pause: true,
  }

  await act(async () => root.render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <SveltosProfilePauseDialog reviewed={reviewed} changed={false} onClose={vi.fn()} />
      </QueryClientProvider>
    </MemoryRouter>,
  ))

  const dialog = () => document.querySelector('[role="dialog"]')!
  const confirmBtn = () => [...dialog().querySelectorAll('button')].find(el => el.textContent === 'Pause profile')!

  await vi.waitFor(() => {
    expect(dialog().textContent).toContain('Checking permissions…')
    expect(confirmBtn().disabled).toBe(true)
  })
  await act(async () => confirmBtn().click())
  expect(pausePosts).toEqual([])

  await act(async () => {
    resolveCaps(Response.json({
      actions: {
        pause: {
          allowed: false,
          denied: [{ verb: 'patch', resource: 'clusterprofiles', group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'platform' }],
        },
      },
    }))
  })

  await vi.waitFor(() => {
    expect(dialog().textContent).not.toContain('Checking permissions…')
    expect(confirmBtn().disabled).toBe(true)
  })
  await act(async () => confirmBtn().click())
  expect(pausePosts).toEqual([])
})
