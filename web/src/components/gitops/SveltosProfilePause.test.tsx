// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { SVELTOS_CONFIG_GROUP, type SveltosOverview } from '@skyhook-io/k8s-ui'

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
import { setApiBase } from '../../api/config'
import { resetConnectionBindingForTest } from '../../api/connectionBinding'
import { GitOpsView } from './GitOpsView'
import { SveltosProfilePause, type SveltosProfilePauseData } from './SveltosProfilePause'

function makeProfile(overrides: Partial<SveltosProfilePauseData> = {}): SveltosProfilePauseData {
  return {
    kind: 'ClusterProfile',
    namespace: '',
    name: 'platform',
    uid: 'uid-reviewed-1',
    resourceVersion: '17',
    syncMode: 'Continuous',
    paused: false,
    pauseAnnotationPresent: false,
    pauseState: 'active',
    delivery: {
      scope: 'all',
      bucket: 'delivered',
      state: 'delivered',
      urgency: 'ok',
      badgeLabel: 'Delivered',
      badgeSeverity: 'success',
      breakdown: '1/1 delivered',
      certainty: 'exact',
      coverageStatus: 'complete',
      counts: { total: 1, delivered: 1 },
    },
    relationships: {},
    ...overrides,
  }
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

  it('sends reviewed {uid, resourceVersion} and reflects applied vs already_in_desired_state outcomes in toasts', async () => {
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
      if (url.pathname === '/api/sveltos/clusterprofiles/_/platform/pause' && init?.method === 'POST') {
        postedBodies.push({ path: url.pathname, body: JSON.parse(String(init.body)) })
        return Response.json({
          outcome: nextOutcome,
          uid: 'uid-reviewed-1',
          resourceVersion: '17',
          paused: true,
          pauseAnnotationPresent: true,
          pauseState: 'paused',
          reconciliationLabel: 'Paused',
          noChange: nextOutcome === 'already_in_desired_state',
        })
      }
      if (url.pathname === '/api/sveltos/clusterprofiles/_/platform/resume' && init?.method === 'POST') {
        postedBodies.push({ path: url.pathname, body: JSON.parse(String(init.body)) })
        return Response.json({
          outcome: nextOutcome,
          uid: 'uid-reviewed-1',
          resourceVersion: '18',
          paused: false,
          pauseAnnotationPresent: false,
          pauseState: 'active',
          noChange: nextOutcome === 'already_in_desired_state',
        })
      }
      return Response.json({ error: `Unexpected ${url.pathname}` }, { status: 404 })
    }))

    const client = makeClient()
    const host = document.createElement('div')
    document.body.append(host)
    const root = createRoot(host)
    const button = (container: ParentNode, text: string) =>
      [...container.querySelectorAll('button')].find(el => el.textContent === text)

    try {
      // 1. Pause returning already_in_desired_state: info notice, never "Paused" / success toast.
      await act(async () => root.render(
        <MemoryRouter>
          <QueryClientProvider client={client}>
            <SveltosProfilePause profile={makeProfile()} />
          </QueryClientProvider>
        </MemoryRouter>,
      ))
      await act(async () => button(host, 'Pause')!.click())
      let dialog = document.querySelector('[role="dialog"]')!
      await vi.waitFor(async () => {
        await act(async () => {})
        expect(button(dialog, 'Pause profile')?.disabled).toBe(false)
      })
      await act(async () => button(dialog, 'Pause profile')!.click())
      await vi.waitFor(async () => {
        await act(async () => {})
        expect(document.querySelector('[role="dialog"]')).toBeNull()
      })
      expect(postedBodies[0]).toEqual({
        path: '/api/sveltos/clusterprofiles/_/platform/pause',
        body: { uid: 'uid-reviewed-1', resourceVersion: '17' },
      })
      expect(showApiNotice).toHaveBeenCalledWith('Profile was already paused', undefined, 'info')
      expect(showApiSuccess).not.toHaveBeenCalled()

      // 2. Resume returning already_in_desired_state: info notice, never success toast.
      vi.mocked(showApiNotice).mockClear()
      await act(async () => root.render(
        <MemoryRouter>
          <QueryClientProvider client={client}>
            <SveltosProfilePause profile={makeProfile({ resourceVersion: '18', paused: true, pauseAnnotationPresent: true, pauseState: 'paused' })} />
          </QueryClientProvider>
        </MemoryRouter>,
      ))
      await act(async () => button(host, 'Resume')!.click())
      dialog = document.querySelector('[role="dialog"]')!
      await vi.waitFor(async () => {
        await act(async () => {})
        expect(button(dialog, 'Resume profile')?.disabled).toBe(false)
      })
      await act(async () => button(dialog, 'Resume profile')!.click())
      await vi.waitFor(async () => {
        await act(async () => {})
        expect(document.querySelector('[role="dialog"]')).toBeNull()
      })
      expect(postedBodies[1]).toEqual({
        path: '/api/sveltos/clusterprofiles/_/platform/resume',
        body: { uid: 'uid-reviewed-1', resourceVersion: '18' },
      })
      expect(showApiNotice).toHaveBeenCalledWith('Profile was already resumed', undefined, 'info')
      expect(showApiSuccess).not.toHaveBeenCalled()

      // 3. Pause returning applied: success toast.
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
      expect(showApiSuccess).toHaveBeenCalledWith('Profile pause request accepted')
      expect(showApiNotice).not.toHaveBeenCalled()
    } finally {
      await act(async () => root.unmount())
      host.remove()
      client.clear()
    }
  })

  it('surfaces a 409 server error message unchanged and disables pause when uid is missing', async () => {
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
      if (url.pathname === '/api/sveltos/clusterprofiles/_/platform/pause' && init?.method === 'POST') {
        return Response.json({ error: conflictMsg }, { status: 409 })
      }
      return Response.json({ error: `Unexpected ${url.pathname}` }, { status: 404 })
    }))

    const client = makeClient()
    const host = document.createElement('div')
    document.body.append(host)
    const root = createRoot(host)
    const button = (container: ParentNode, text: string) =>
      [...container.querySelectorAll('button')].find(el => el.textContent === text)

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
            <SveltosProfilePause profile={makeProfile()} />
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
      expect(showApiSuccess).not.toHaveBeenCalled()
      expect(showApiNotice).not.toHaveBeenCalled()
    } finally {
      await act(async () => root.unmount())
      host.remove()
      client.clear()
    }
  })

  it('board row Pause action sends reviewed {uid, resourceVersion} and handles already_in_desired_state', async () => {
    const posted: unknown[] = []
    const overview: SveltosOverview = {
      context: 'mgmt',
      installed: true,
      counts: { clusterProfiles: 1, profiles: 0, registrations: 0, attentionProfiles: 0 },
      profiles: [
        {
          kind: 'ClusterProfile',
          namespace: '',
          name: 'platform',
          uid: 'board-uid-9',
          resourceVersion: '42',
          syncMode: 'Continuous',
          paused: false,
          pauseAnnotationPresent: false,
          pauseState: 'active',
          source: { referencedCount: 1, label: '1 Helm chart' },
          delivery: {
            scope: 'all',
            bucket: 'delivered',
            state: 'delivered',
            urgency: 'ok',
            badgeLabel: 'Delivered',
            badgeSeverity: 'success',
            breakdown: '1/1 delivered',
            certainty: 'exact',
            coverageStatus: 'complete',
            counts: { total: 1, delivered: 1 },
          },
        },
      ],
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
      if (url.pathname === '/api/sveltos/clusterprofiles/_/platform/pause' && init?.method === 'POST') {
        posted.push(JSON.parse(String(init.body)))
        return Response.json({
          outcome: 'already_in_desired_state',
          uid: 'board-uid-9',
          resourceVersion: '42',
          paused: true,
          pauseAnnotationPresent: true,
          pauseState: 'paused',
          reconciliationLabel: 'Paused',
          noChange: true,
        })
      }
      return Response.json({ error: `Unexpected ${url.pathname}` }, { status: 404 })
    }))

    const client = makeClient()
    const host = document.createElement('div')
    document.body.append(host)
    const root = createRoot(host)
    const button = (container: ParentNode, text: string) =>
      [...container.querySelectorAll('button')].find(el => el.textContent === text)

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
      expect(posted).toEqual([{ uid: 'board-uid-9', resourceVersion: '42' }])
      expect(showApiNotice).toHaveBeenCalledWith('Profile was already paused', undefined, 'info')
      expect(showApiSuccess).not.toHaveBeenCalled()
    } finally {
      await act(async () => root.unmount())
      host.remove()
      client.clear()
    }
  })
})
