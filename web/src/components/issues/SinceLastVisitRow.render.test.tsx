// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { MemoryRouter } from 'react-router-dom'
import type { IssuesResponse } from '../../api/client'
import { getApiBase } from '../../api/config'
import { IssuesPane } from './IssuesPane'
import { ONSET_MARGIN_MS, hashId, readVisit, resetVisitMemory, sinceRowTurnedOff, updateVisit } from './sinceLastVisit'

const state = vi.hoisted(() => ({
  issues: { data: undefined as IssuesResponse | undefined, isLoading: false, isFetching: false, error: null, dataUpdatedAt: 0, refetch: () => {} },
  useIssues: vi.fn(),
  cloudConnect: true as boolean,
  embedded: false,
  openCloudFunnel: vi.fn(),
  version: '1.22.1' as string | undefined,
  aiSetup: 'ready' as 'ready' | 'off',
  authFailed: false,
}))
vi.mock('../../api/client', () => ({
  useApplications: () => ({}),
  useIssues: (...args: unknown[]) => { state.useIssues(...args); return state.issues },
  useSubjectIssues: () => ({ data: undefined, isLoading: false, error: null, dataUpdatedAt: 0, refetch: () => {} }),
  useIssueCorrelation: () => ({ data: undefined, error: null, isFetching: false, dataUpdatedAt: 0, refetch: () => {} }),
  useIssueRowChanges: () => undefined,
  usePodCrashEvidence: () => ({ data: undefined, error: null, isFetching: false, refetch: () => {} }),
  useRadarFeature: () => ({ support: 'unsupported', guard: (fn: any) => fn(), gatedKey: [] }),
  useCapabilities: () => ({ data: state.cloudConnect ? { cloudConnect: { lane: 'wizard' } } : {} }),
  useAuthMe: () => (state.authFailed
    ? { isPending: false, isError: true, data: undefined }
    : { isPending: false, data: { authEnabled: true, username: 'ana' } }),
  useClusterInfo: () => ({ data: { context: 'kind-a' } }),
  useRadarVersion: () => state.version,
}))
vi.mock('../../context/NavCustomization', () => ({
  useNavCustomization: () => ({ embedded: state.embedded }),
  useIsFeatureDisabled: () => false,
}))
vi.mock('../cloudHints/cloudHints', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../cloudHints/cloudHints')>()),
  openCloudFunnel: state.openCloudFunnel,
}))
vi.mock('../diagnose/DiagnoseContext', () => ({ useDiagnose: () => ({ setupState: state.aiSetup, unavailableReason: 'shared' }) }))
vi.mock('../../api/apiResources', () => ({ useAPIResources: () => ({ data: undefined }), karpenterCapacityAvailable: () => false }))
vi.mock('../../contexts/CapabilitiesContext', () => ({ useCapabilitiesContext: () => ({}), useNamespacedCapabilities: () => ({ canViewLogs: false, logsUnknown: false }) }))
vi.mock('../../context/ConnectionContext', () => ({ useConnection: () => ({ connection: { state: 'connected' } }) }))
vi.mock('../diagnose/LocalDiagnoseAction', () => ({ IssueDiagnoseButton: () => null }))

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const key = () => JSON.stringify([getApiBase(), 'kind-a', 'ana', state.version])
const anchor = Date.now() - 3 * 3600_000
const after = new Date(anchor + ONSET_MARGIN_MS + 3600_000).toISOString()
const before = new Date(anchor - 3600_000).toISOString()

function issue(id: string, extra: Record<string, unknown>) {
  return {
    id, severity: 'critical' as const, source: 'problem', category: 'workload', category_group: 'workload', grouping_scope: 'resource',
    kind: 'Pod', group: '', namespace: 'db', name: id, reason: 'CrashLoopBackOff', message: `${id} keeps crashing`, ...extra,
  }
}

const fresh = [issue('new-a', { first_seen: after }), issue('new-b', { first_seen: after, severity: 'warning' })]
const notNew = [
  issue('unknown', { onset_unknown: true }),
  issue('partial', { first_seen: after, onset_coverage: { known: 1, unknown: 1 } }),
  issue('older', { first_seen: before }),
  issue('listed-before', { first_seen: after }),
]

let root: Root
let container: HTMLDivElement

async function render(url = '/issues', namespaces: string[] = []) {
  container = document.createElement('div')
  document.body.append(container)
  root = createRoot(container)
  await act(async () => {
    root.render(<MemoryRouter initialEntries={[url]}><IssuesPane namespaces={namespaces} onNavigateToResource={() => {}} /></MemoryRouter>)
  })
}

const row = () => container.querySelector('[aria-label="Issues since your last visit"]')
const rowIds = () => [...container.querySelectorAll('[data-app-issue-row]')].map((el) => el.getAttribute('data-app-issue-row')!.replace(/^:/, ''))
const newBadges = () => [...container.querySelectorAll('[data-app-issue-row]')].filter((el) => [...el.querySelectorAll('span')].some((s) => s.textContent === 'New')).map((el) => el.getAttribute('data-app-issue-row')!.replace(/^:/, ''))
const button = (text: string) => [...container.querySelectorAll('button')].find((b) => b.textContent === text)

beforeEach(() => {
  window.localStorage.clear()
  resetVisitMemory()
  state.issues = { ...state.issues, data: { issues: [...fresh, ...notNew] }, error: null, dataUpdatedAt: 0 }
  state.useIssues.mockClear()
  state.openCloudFunnel.mockClear()
  state.cloudConnect = true
  state.embedded = false
  state.version = '1.22.1'
  state.aiSetup = 'ready'
  state.authFailed = false
  updateVisit(key(), () => ({ lastActiveAt: Date.now(), anchor, prev: [hashId('listed-before')], prevCover: { allAt: anchor } }))
})

afterEach(async () => {
  await act(async () => root.unmount())
  container.remove()
  vi.restoreAllMocks()
})

describe('issues started since the last visit', () => {
  it('counts only issues whose known onset is after the last visit and marks their rows', async () => {
    await render()
    expect(row()?.textContent).toContain('2 issues started since you last checked')
    expect(newBadges().sort()).toEqual(['new-a', 'new-b'])
  })

  it('shows nothing on a first visit', async () => {
    window.localStorage.clear()
    resetVisitMemory()
    await render()
    expect(row()).toBeNull()
    expect(newBadges()).toEqual([])
  })

  it('shows nothing when no issue is known to be new', async () => {
    state.issues = { ...state.issues, data: { issues: notNew } }
    await render()
    expect(row()).toBeNull()
  })

  it('counts from the list the page shows, which carries the namespace filter and RBAC', async () => {
    // The server answers only what this person may see in these namespaces;
    // an issue it withholds can't be counted.
    state.issues = { ...state.issues, data: { issues: [fresh[0], ...notNew] } }
    await render('/issues', ['db'])
    expect(state.useIssues).toHaveBeenCalledWith(['db'], true, undefined, 'blockers')
    expect(row()?.textContent).toContain('1 issue started since')
  })

  it('counts only namespaces the last list covered', async () => {
    updateVisit(key(), (r) => ({ ...r!, prevCover: { nsAt: { web: anchor } } }))
    await render()
    expect(row()).toBeNull()
    updateVisit(key(), (r) => ({ ...r!, prevCover: { nsAt: { db: anchor } } }))
    await act(async () => root.unmount())
    await render()
    expect(row()?.textContent).toContain('2 issues started since')
  })

  it('compares a return visit with the previous one, not with itself', async () => {
    // Last look three hours ago; Radar closed since. The page records this
    // visit's list before the app-wide tracker runs.
    const lookedAt = anchor
    updateVisit(key(), () => ({ lastActiveAt: lookedAt + 60_000, cur: [hashId('listed-before')], curCover: { allAt: lookedAt }, curListedAt: lookedAt }))
    await render()
    expect(row()?.textContent).toContain('2 issues started since')
    expect(readVisit(key())?.anchor).toBe(lookedAt)
  })

  it('starts over after a Radar upgrade', async () => {
    state.version = '1.23.0'
    await render()
    expect(row()).toBeNull()
  })

  it('compares nothing while the Radar version is unknown', async () => {
    state.version = undefined
    await render()
    expect(row()).toBeNull()
  })

  it('compares and records nothing when the signed-in user is unknown', async () => {
    state.authFailed = true
    await render()
    expect(row()).toBeNull()
    expect(readVisit(JSON.stringify([getApiBase(), 'kind-a', '', state.version]))).toBeFalsy()
  })

  it('does not count a list that loaded in a hidden tab as seen', async () => {
    const visibility = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden')
    await render()
    expect(readVisit(key())?.cur ?? []).toEqual([])
    visibility.mockReturnValue('visible')
    await act(async () => { document.dispatchEvent(new Event('visibilitychange')) })
    expect(readVisit(key())?.cur).toContain(hashId('new-a'))
  })

  it('does not move the last look forward while refreshes fail', async () => {
    const fetchedAt = Date.now() - 20 * 60_000
    state.issues = { ...state.issues, dataUpdatedAt: fetchedAt, error: new Error('refresh failed') as never }
    await render()
    expect(readVisit(key())?.curListedAt).toBe(fetchedAt)
    expect(readVisit(key())?.curCover?.allAt).toBe(fetchedAt)
  })

  it('keeps the visit going while the list is on screen', async () => {
    await render()
    expect(readVisit(key())?.lastActiveAt).toBeGreaterThan(Date.now() - 5000)
  })

  it('does not count issues that permissions hid during the last look', async () => {
    state.issues = { ...state.issues, data: { issues: [...fresh, ...notNew], visibility: { state: 'limited', impact: 'Some namespaces are hidden.' } } }
    await render()
    expect(row()).toBeNull()
  })

  it('says "at least" when the list is capped', async () => {
    state.issues = { ...state.issues, data: { issues: [...fresh, ...notNew], total_matched: 40 } }
    await render()
    expect(row()?.textContent).toContain('At least 2 issues started since')
  })

  it('does not show on a single resource\'s issues', async () => {
    await render('/issues?kind=Pod&resource=db%2Fnew-a')
    expect(row()).toBeNull()
  })

  it('filters the list to the new issues and back', async () => {
    await render()
    await act(async () => button('Show only these')!.click())
    expect(rowIds().sort()).toEqual(['new-a', 'new-b'])
    await act(async () => button('Show all issues')!.click())
    expect(rowIds()).toHaveLength(6)
  })

  it('remembers the issues listed this visit for the next one', async () => {
    await render()
    const cur = readVisit(key())?.cur ?? []
    expect(cur).toContain(hashId('new-a'))
    expect(cur).toContain(hashId('unknown'))
  })

  describe('Radar Cloud sentence', () => {
    it('opens the Radar Cloud dialog when Cloud is on and Radar runs standalone', async () => {
      await render()
      expect(row()?.textContent).toContain('Radar Cloud can alert you when an issue starts.')
      await act(async () => button('Radar Cloud')!.click())
      expect(state.openCloudFunnel).toHaveBeenCalledWith('since-last-visit')
    })

    it('is the only Radar Cloud line on the page while it shows', async () => {
      state.aiSetup = 'off'
      await render()
      expect(container.textContent).not.toContain('AI investigations')

      // Once the row is closed, the shared-install line comes back.
      await act(async () => container.querySelector<HTMLButtonElement>('[aria-label="Hide until your next visit"]')!.click())
      expect(container.textContent).toContain('AI investigations')
    })

    it('is left out when Cloud is off, keeping the count and the filter', async () => {
      state.cloudConnect = false
      await render()
      expect(row()?.textContent).toContain('2 issues started since')
      expect(row()?.textContent).not.toContain('Radar Cloud')
      expect(button('Show only these')).toBeTruthy()
    })

    it('is left out when embedded', async () => {
      state.embedded = true
      await render()
      expect(row()?.textContent).toContain('2 issues started since')
      expect(row()?.textContent).not.toContain('Radar Cloud')
    })
  })

  describe('dismissal', () => {
    it('X hides the row for this visit and leaves the markers', async () => {
      await render()
      await act(async () => button('Show only these')!.click())
      await act(async () => container.querySelector<HTMLButtonElement>('[aria-label="Hide until your next visit"]')!.click())
      expect(row()).toBeNull()
      expect(rowIds()).toHaveLength(6)
      expect(newBadges().sort()).toEqual(['new-a', 'new-b'])
      expect(readVisit(key())?.closedAnchor).toBe(anchor)
    })

    it('"Don\'t show again" hides the row for good and leaves the markers', async () => {
      await render()
      await act(async () => button("Don't show again")!.click())
      expect(row()).toBeNull()
      expect(sinceRowTurnedOff('ana')).toBe(true)
      expect(newBadges().sort()).toEqual(['new-a', 'new-b'])
      // Next visit: still off.
      updateVisit(key(), (r) => ({ ...r!, closedAnchor: undefined }))
      await act(async () => root.unmount())
      await render()
      expect(row()).toBeNull()
    })

    it('still hides when storage is blocked', async () => {
      const seeded = readVisit(key())!
      vi.spyOn(window, 'localStorage', 'get').mockImplementation(() => {
        throw new DOMException('denied', 'SecurityError')
      })
      resetVisitMemory()
      // Blocked storage keeps the record in memory for the page.
      updateVisit(key(), () => seeded)
      await render()
      expect(row()).not.toBeNull()
      await act(async () => container.querySelector<HTMLButtonElement>('[aria-label="Hide until your next visit"]')!.click())
      expect(row()).toBeNull()
      await act(async () => root.unmount())
      await render()
      expect(row()).toBeNull()
    })
  })
})
