// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { SVELTOS_CONFIG_GROUP } from '@skyhook-io/k8s-ui'
import type { SveltosOverview } from '@skyhook-io/k8s-ui/types/sveltos'

vi.mock('../ui/Toast', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../ui/Toast')>()
  return {
    ...actual,
    showApiSuccess: vi.fn(),
    showApiNotice: vi.fn(),
    showApiError: vi.fn(),
  }
})
vi.mock('../../context/ConnectionContext', () => ({ useConnection: () => ({ connection: { state: 'connected', context: 'mgmt' } }) }))
vi.mock('../../context/RadarUpgradeHost', () => ({ useRadarUpgradeHost: () => ({}) }))
vi.mock('../useContextSwitchFlow', () => ({ useContextSwitchFlow: () => ({ confirmDialog: null, requestSwitch: vi.fn() }) }))
vi.mock('../../hooks/useKeyboardShortcuts', () => ({ useRegisterShortcut: () => {} }))
vi.mock('../../hooks/usePreviousIntegrationSettings', () => ({ usePreviousIntegrationSettings: () => ({}), previousSettingsNote: () => undefined }))

import { showApiNotice, showApiSuccess } from '../ui/Toast'
import { getApiBase, setApiBase } from '../../api/config'
import { resetConnectionBindingForTest } from '../../api/connectionBinding'
import { GitOpsView } from './GitOpsView'
import { SveltosProfilePause, type SveltosProfilePauseData } from './SveltosProfilePause'

function makeProfile(overrides: Partial<SveltosProfilePauseData> = {}, targetCount = 1): SveltosProfilePauseData {
  return {
    kind: 'ClusterProfile',
    namespace: '',
    name: 'platform',
    uid: 'uid-reviewed-1',
    resourceVersion: '17',
    generation: 2,
    syncMode: 'Continuous',
    paused: false,
    pauseAnnotationPresent: false,
    pauseState: 'active',
    delivery: {
      scope: 'all',
      bucket: 'delivered',
      state: 'delivered',
      badgeLabel: 'Delivered',
      badgeSeverity: 'success',
      breakdown: `${targetCount}/${targetCount} delivered`,
      certainty: 'exact',
      counts: { total: targetCount, delivered: targetCount },
    },
    relationships: {},
    ...overrides,
  }
}

function button(container: ParentNode, text: string) {
  return [...container.querySelectorAll('button')].find(el => el.textContent === text)
}

function makeClient() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['capabilities'], { features: { sveltos: true, gitopsWriteEvidence: true } })
  client.setQueryData(['version-check', '/api'], { currentVersion: 'dev' })
  return client
}

describe('SveltosProfilePause outcome, preconditions, and 409 surfacing', () => {
  beforeEach(() => {
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    vi.mocked(showApiSuccess).mockClear()
    vi.mocked(showApiNotice).mockClear()
    setApiBase('/api')
    resetConnectionBindingForTest()
  })

  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it.each<{
    name: string
    count?: number
    resume?: boolean
    profile?: Partial<SveltosProfilePauseData>
    want?: string[]
    omitted?: string[]
  }>([
    { name: 'no recorded targets', count: 0, want: ['Last recorded targets · 0 clusters'] },
    { name: 'unevaluated targets', profile: { targetsNotEvaluated: true }, omitted: ['Last recorded targets'] },
    { name: 'pause with matching targets', count: 2, want: ['Sveltos stops acting on changes to this profile. What it already deployed stays in place.', 'Last recorded targets · 2 clusters', 'Before Sveltos 1.19, clusters it already targets can still be retried'] },
    { name: 'continuous resume', resume: true, want: ['Sveltos starts acting on this profile again and re-evaluates which clusters it targets.', 'Matching clusters that lack this profile get it.', 'Sveltos removes what this profile deployed from clusters that no longer match.', 'Last recorded targets · 1 cluster'] },
    { name: 'unevaluated resume', resume: true, profile: { targetsNotEvaluated: true }, omitted: ['Last recorded targets'] },
    { name: 'OneTime resume with a paused cluster', resume: true, profile: { syncMode: 'OneTime', hasClusterPausedTarget: true }, want: ['OneTime skips updates to existing matching targets and can clean up former targets.', 'Some ClusterSummaries report that their cluster is paused.'], omitted: ['Some features report a non-retrying failure.'] },
    { name: 'dry-run resume with a non-retrying failure', resume: true, profile: { syncMode: 'DryRun', hasNonRetriableFailure: true }, want: ['DryRun only reports a plan, including any cleanup.', 'Some features report a non-retrying failure.'], omitted: ['Some ClusterSummaries report that their cluster is paused.'] },
    { name: 'cleanup on a terminating profile', resume: true, profile: { deletionTimestamp: '2026-12-06T00:00:00Z' }, want: ['Remove the pause annotation so Sveltos can finish deleting this profile.'] },
  ])('describes $name before requesting a change', async ({ count = 1, resume = false, profile, want = [], omitted = [] }) => {
    const data = makeProfile({
      paused: resume,
      pauseAnnotationPresent: resume,
      pauseState: resume ? 'paused' : 'active',
      specSummary: { clusterSelector: { matchLabels: { items: [{ key: 'env', value: 'demo' }], total: 1 } } },
      ...profile,
    }, count)
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      if (String(input).includes('/api/gitops/capabilities/')) {
        return Response.json({ actions: { pause: { allowed: true }, resume: { allowed: true } } })
      }
      return Response.json({ paths: [], manager: { state: 'none', direct: { object: { group: SVELTOS_CONFIG_GROUP, kind: 'ClusterProfile', namespace: '', name: 'platform' } } } })
    })
    vi.stubGlobal('fetch', fetchMock)
    const client = makeClient()
    const host = document.createElement('div')
    document.body.append(host)
    const root = createRoot(host)

    try {
      await act(async () => root.render(
        <MemoryRouter>
          <QueryClientProvider client={client}>
            <SveltosProfilePause profile={data} />
          </QueryClientProvider>
        </MemoryRouter>,
      ))
      await act(async () => button(host, resume ? 'Resume' : 'Pause')!.click())
      const text = document.querySelector('[role="dialog"]')?.textContent
      expect(text).toBeTruthy()
      if (resume) expect(text).toContain('Target rule · env=demo')
      for (const line of want) expect(text).toContain(line)
      for (const line of omitted) expect(text).not.toContain(line)
    } finally {
      await act(async () => root.unmount())
      host.remove()
      client.clear()
    }
  })

  it('lists what Sveltos recorded as waiting on Resume, without clusters that stay paused themselves', async () => {
    const container = document.createElement('div')
    document.body.appendChild(container)
    const root = createRoot(container)
    vi.stubGlobal('fetch', vi.fn(async () => new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } })))
    const target = (name: string, item: string, clusterPausedReason?: string) => ({
      ref: { group: 'lib.projectsveltos.io', kind: 'SveltosCluster', namespace: 'fleet', name },
      state: 'paused' as const,
      features: [],
      summaryPaused: true,
      clusterPausedReason,
      pendingFeatures: [{ featureID: 'Resources', reason: 'ConfigurationChanged', items: { items: [{ kind: 'ConfigMap', namespace: 'platform', name: item, change: 'Changed' }], total: 1 } }],
    })
    const data = makeProfile({
      paused: true, pauseAnnotationPresent: true, pauseState: 'paused',
      targets: { items: [target('a', 'shared'), target('b', 'shared'), target('c', 'elsewhere', 'Cluster is paused')], total: 3 },
    }, 3)
    await act(async () => root.render(
      <MemoryRouter><QueryClientProvider client={makeClient()}><SveltosProfilePause profile={data} /></QueryClientProvider></MemoryRouter>,
    ))
    await act(async () => button(container, 'Resume')?.click())
    const text = document.body.textContent ?? ''
    expect(text).toContain('Waiting to deploy · ConfigMap platform/shared changed')
    expect(text.match(/platform\/shared/g)).toHaveLength(1)
    expect(text).not.toContain('platform/elsewhere')
    expect(text).toContain('Edits made to the profile itself while it was paused also take effect')
    await act(async () => root.unmount())
    container.remove()
  })

  it('keeps Resume available after a resource-version update and blocks it after a generation change', async () => {
    const profile = makeProfile({ paused: true, pauseAnnotationPresent: true, pauseState: 'paused' })
    const fetchMock = vi.fn<typeof fetch>(async input =>
      String(input).includes('/api/gitops/capabilities/')
        ? Response.json({ actions: { resume: { allowed: true } } })
        : Response.json({
            uid: profile.uid,
            resourceVersion: profile.resourceVersion,
            paths: [],
            manager: { state: 'none', direct: { object: { group: SVELTOS_CONFIG_GROUP, kind: profile.kind, namespace: profile.namespace, name: profile.name } } },
          }))
    vi.stubGlobal('fetch', fetchMock)
    const client = makeClient()
    const host = document.body.appendChild(document.createElement('div'))
    const root = createRoot(host)
    const render = (data: SveltosProfilePauseData) => act(async () => root.render(
      <MemoryRouter><QueryClientProvider client={client}><SveltosProfilePause profile={data} /></QueryClientProvider></MemoryRouter>,
    ))

    try {
      await render(profile)
      await act(async () => button(host, 'Resume')!.click())
      const dialog = document.querySelector('[role="dialog"]')!
      await vi.waitFor(async () => {
        await act(async () => {})
        expect(button(dialog, 'Resume profile')?.disabled).toBe(false)
      })
      await render({ ...profile, resourceVersion: '18' })
      expect(button(dialog, 'Resume profile')?.disabled).toBe(false)
      await render({ ...profile, resourceVersion: '19', generation: 3 })
      expect(dialog.textContent).toContain('This profile changed while this was open.')
      expect(button(dialog, 'Resume profile')?.disabled).toBe(true)
      await act(async () => button(dialog, 'Resume profile')!.click())
      expect(fetchMock.mock.calls.some(([url, init]) => String(url).endsWith('/resume') && init?.method === 'POST')).toBe(false)
    } finally {
      await act(async () => root.unmount())
      host.remove()
      client.clear()
    }
  })

  it('sends the reviewed identity and resume generation and reflects applied vs already_in_desired_state outcomes in toasts', async () => {
    const postedBodies: Array<{ path: string; body: unknown }> = []
    let nextOutcome: 'applied' | 'already_in_desired_state' = 'already_in_desired_state'

    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), 'http://radar.example')
      if (url.pathname.startsWith('/api/gitops/capabilities/')) {
        return Response.json({ actions: { pause: { allowed: true }, resume: { allowed: true } } })
      }
      if (url.pathname === '/api/gitops/write-evidence') {
        return Response.json({
          uid: 'uid-reviewed-1',
          resourceVersion: '17',
          paths: [],
          manager: { state: 'none', direct: { object: { group: SVELTOS_CONFIG_GROUP, kind: 'ClusterProfile', namespace: '', name: 'platform' } } },
        })
      }
      if (url.pathname === '/api/sveltos/profiles/clusterprofiles/_/platform/pause' && init?.method === 'POST') {
        postedBodies.push({ path: url.pathname, body: JSON.parse(String(init.body)) })
        return Response.json({
          outcome: nextOutcome,
          pauseAnnotationPresent: true,
          pauseState: 'paused',
        })
      }
      if (url.pathname === '/api/sveltos/profiles/clusterprofiles/_/platform/resume' && init?.method === 'POST') {
        postedBodies.push({ path: url.pathname, body: JSON.parse(String(init.body)) })
        return Response.json({
          outcome: nextOutcome,
          pauseAnnotationPresent: false,
          pauseState: 'active',
        })
      }
      return Response.json({ error: `Unexpected ${url.pathname}` }, { status: 404 })
    }))

    const client = makeClient()
    const host = document.createElement('div')
    document.body.append(host)
    const root = createRoot(host)

    try {
      // Resume returning already_in_desired_state: info notice, never success toast.
      await act(async () => root.render(
        <MemoryRouter>
          <QueryClientProvider client={client}>
            <SveltosProfilePause profile={makeProfile({ resourceVersion: '18', paused: true, pauseAnnotationPresent: true, pauseState: 'paused' })} />
          </QueryClientProvider>
        </MemoryRouter>,
      ))
      await act(async () => button(host, 'Resume')!.click())
      let dialog = document.querySelector('[role="dialog"]')!
      await vi.waitFor(async () => {
        await act(async () => {})
        expect(button(dialog, 'Resume profile')?.disabled).toBe(false)
      })
      await act(async () => root.render(
        <MemoryRouter>
          <QueryClientProvider client={client}>
            <SveltosProfilePause profile={makeProfile({ resourceVersion: '19', paused: true, pauseAnnotationPresent: true, pauseState: 'paused' })} />
          </QueryClientProvider>
        </MemoryRouter>,
      ))
      expect(button(dialog, 'Resume profile')?.disabled).toBe(false)
      await act(async () => button(dialog, 'Resume profile')!.click())
      await vi.waitFor(async () => {
        await act(async () => {})
        expect(document.querySelector('[role="dialog"]')).toBeNull()
      })
      expect(postedBodies[0]).toEqual({
        path: '/api/sveltos/profiles/clusterprofiles/_/platform/resume',
        body: { uid: 'uid-reviewed-1', generation: 2 },
      })
      expect(showApiNotice).toHaveBeenCalledWith('The pause annotation was already absent.', undefined, 'info')
      expect(showApiSuccess).not.toHaveBeenCalled()

      // Pause returning applied: success toast.
      vi.mocked(showApiNotice).mockClear()
      nextOutcome = 'applied'
      await act(async () => root.render(
        <MemoryRouter>
          <QueryClientProvider client={client}>
            <SveltosProfilePause profile={makeProfile({ resourceVersion: '19' })} />
          </QueryClientProvider>
        </MemoryRouter>,
      ))
      await act(async () => button(host, 'Pause')!.click())
      dialog = document.querySelector('[role="dialog"]')!
      await vi.waitFor(async () => {
        await act(async () => {})
        expect(button(dialog, 'Pause profile')?.disabled).toBe(false)
      })
      await act(async () => button(dialog, 'Pause profile')!.click())
      await vi.waitFor(async () => {
        await act(async () => {})
        expect(document.querySelector('[role="dialog"]')).toBeNull()
      })
      expect(showApiSuccess).toHaveBeenCalledWith('Pause annotation set.')
      expect(showApiNotice).not.toHaveBeenCalled()
    } finally {
      await act(async () => root.unmount())
      host.remove()
      client.clear()
    }
  })

  it('surfaces a 409 message unchanged, reloads the profile, and disables pause when uid is missing', async () => {
    const conflictMsg = 'the profile changed since you opened it; review it again'
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), 'http://radar.example')
      if (url.pathname.startsWith('/api/gitops/capabilities/')) {
        return Response.json({ actions: { pause: { allowed: true } } })
      }
      if (url.pathname === '/api/gitops/write-evidence') {
        return Response.json({
          uid: 'uid-reviewed-1',
          resourceVersion: '17',
          paths: [],
          manager: { state: 'none', direct: { object: { group: SVELTOS_CONFIG_GROUP, kind: 'ClusterProfile', namespace: '', name: 'platform' } } },
        })
      }
      if (url.pathname === '/api/sveltos/profiles/clusterprofiles/_/platform/pause' && init?.method === 'POST') {
        return Response.json({ error: conflictMsg }, { status: 409 })
      }
      return Response.json({ error: `Unexpected ${url.pathname}` }, { status: 404 })
    }))

    const client = makeClient()
    const onConflict = vi.fn()
    const profileKey = ['sveltos', 'profile', getApiBase(), 'clusterprofiles', '', 'platform', 'page']
    client.setQueryData(profileKey, { pages: [{}], pageParams: [undefined] })
    const host = document.createElement('div')
    document.body.append(host)
    const root = createRoot(host)

    try {
      // Missing UID disables Pause button.
      await act(async () => root.render(
        <MemoryRouter>
          <QueryClientProvider client={client}>
            <SveltosProfilePause profile={makeProfile({ uid: '' })} />
          </QueryClientProvider>
        </MemoryRouter>,
      ))
      expect(button(host, 'Pause')?.disabled).toBe(true)

      // Valid UID + RV submits and surfaces 409 conflict message verbatim.
      await act(async () => root.render(
        <MemoryRouter>
          <QueryClientProvider client={client}>
            <SveltosProfilePause profile={makeProfile()} onConflict={onConflict} />
          </QueryClientProvider>
        </MemoryRouter>,
      ))
      await act(async () => button(host, 'Pause')!.click())
      const dialog = document.querySelector('[role="dialog"]')!
      await vi.waitFor(async () => {
        await act(async () => {})
        expect(button(dialog, 'Pause profile')?.disabled).toBe(false)
      })
      await act(async () => button(dialog, 'Pause profile')!.click())
      await vi.waitFor(async () => {
        await act(async () => {})
        expect(document.querySelector('[role="dialog"]')?.textContent).toContain(conflictMsg)
      })
      expect(onConflict).toHaveBeenCalledOnce()
      expect(client.getQueryState(profileKey)?.isInvalidated).toBe(true)
      expect(showApiSuccess).not.toHaveBeenCalled()
      expect(showApiNotice).not.toHaveBeenCalled()
    } finally {
      await act(async () => root.unmount())
      host.remove()
      client.clear()
    }
  })

  it('board row Pause action sends the reviewed UID and handles already_in_desired_state', async () => {
    const posted: unknown[] = []
    const overview: SveltosOverview = {
      context: 'mgmt',
      counts: { clusterProfiles: 1, profiles: 0 },
      profiles: { items: [
        {
          kind: 'ClusterProfile',
          namespace: '',
          name: 'platform',
          uid: 'board-uid-9',
          generation: 1,
          resourceVersion: '42',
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
        },
      ], total: 1 },
      coverage: {},
    }

    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), 'http://radar.example')
      if (url.pathname === '/api/api-resources') {
        return Response.json([
          { name: 'clusterprofiles', kind: 'ClusterProfile', group: SVELTOS_CONFIG_GROUP, version: 'v1beta1', namespaced: false },
        ])
      }
      if (url.pathname === '/api/resource-counts') {
        return Response.json({ counts: { [`${SVELTOS_CONFIG_GROUP}/ClusterProfile`]: 1 }, coverage: {} })
      }
      if (url.pathname === '/api/sveltos/overview') {
        return Response.json(overview)
      }
      if (url.pathname.startsWith('/api/gitops/capabilities/')) {
        return Response.json({ actions: { pause: { allowed: true }, resume: { allowed: true } } })
      }
      if (url.pathname === '/api/gitops/write-evidence') {
        return Response.json({
          uid: 'board-uid-9',
          resourceVersion: '42',
          paths: [],
          manager: { state: 'none', direct: { object: { group: SVELTOS_CONFIG_GROUP, kind: 'ClusterProfile', namespace: '', name: 'platform' } } },
        })
      }
      if (url.pathname === '/api/sveltos/profiles/clusterprofiles/_/platform/pause' && init?.method === 'POST') {
        posted.push(JSON.parse(String(init.body)))
        return Response.json({
          outcome: 'already_in_desired_state',
          pauseAnnotationPresent: true,
          pauseState: 'paused',
        })
      }
      return Response.json({ error: `Unexpected ${url.pathname}` }, { status: 404 })
    }))

    const client = makeClient()
    const host = document.createElement('div')
    document.body.append(host)
    const root = createRoot(host)

    try {
      await act(async () => root.render(
        <MemoryRouter initialEntries={['/gitops']}>
          <QueryClientProvider client={client}>
            <GitOpsView namespaces={[]} onOpenResource={vi.fn()} />
          </QueryClientProvider>
        </MemoryRouter>,
      ))

      await vi.waitFor(async () => {
        await act(async () => {})
        expect(host.textContent).toContain('platform')
      })

      const rowMenuBtn = host.querySelector<HTMLButtonElement>('tbody tr button[aria-haspopup="menu"]')!
      await act(async () => rowMenuBtn.click())
      const pauseItem = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find(el => el.textContent?.includes('Pause'))!
      await act(async () => pauseItem.click())

      const dialog = document.querySelector('[role="dialog"]')!
      await vi.waitFor(async () => {
        await act(async () => {})
        expect(button(dialog, 'Pause profile')?.disabled).toBe(false)
      })
      await act(async () => button(dialog, 'Pause profile')!.click())

      await vi.waitFor(async () => {
        await act(async () => {})
        expect(document.querySelector('[role="dialog"]')).toBeNull()
      })
      expect(posted).toEqual([{ uid: 'board-uid-9' }])
      expect(showApiNotice).toHaveBeenCalledWith('The pause annotation was already set.', undefined, 'info')
      expect(showApiSuccess).not.toHaveBeenCalled()
    } finally {
      await act(async () => root.unmount())
      host.remove()
      client.clear()
    }
  })
})
