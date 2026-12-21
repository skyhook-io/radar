// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { renderToString } from 'react-dom/server'
import { createMemoryRouter, MemoryRouter, RouterProvider } from 'react-router-dom'
import type { IssueAppInventoryRow } from '@skyhook-io/k8s-ui/components/issues'
import type { IssuesResponse, SubjectIssuesResponse } from '../../api/client'
import { NavCustomizationProvider } from '../../context/NavCustomization'
import { IssuesPane } from './IssuesPane'

const state = vi.hoisted(() => ({
  applications: vi.fn<() => { data?: { applications: IssueAppInventoryRow[] } }>(() => ({})),
  fleet: { data: undefined as IssuesResponse | undefined, isLoading: false, error: null as Error | null, dataUpdatedAt: 0, refetch: vi.fn() },
  subject: { data: undefined as SubjectIssuesResponse | undefined, isLoading: false, error: null as Error | null, dataUpdatedAt: 0, refetch: vi.fn() },
}))
vi.mock('../../api/client', () => ({ useCapabilities: () => ({ data: undefined }), useApplications: state.applications, useIssues: () => state.fleet, useSchedulingBlockerMembers: () => ({ isPending: true }), useSubjectIssues: () => state.subject, useIssueCorrelation: () => ({ data: undefined, error: null, isFetching: false, dataUpdatedAt: 0, refetch: vi.fn() }), useIssueRowChanges: () => undefined, useClusterInfo: () => ({ data: undefined }), useAuthMe: () => ({ isPending: false, data: undefined }), useRadarVersion: () => undefined }))
// The Radar Cloud hints are off here; their gating has its own tests.
vi.mock('../cloudHints/cloudHints', () => ({ useCloudHintsEnabled: () => false }))
vi.mock('../diagnose/DiagnoseContext', () => ({ useDiagnose: () => ({ setupState: 'ready', unavailableReason: '' }) }))
vi.mock('../../api/apiResources', () => ({ useAPIResources: () => ({ data: undefined }), karpenterCapacityAvailable: () => false }))
vi.mock('../../contexts/CapabilitiesContext', () => ({ useCapabilitiesContext: () => ({}) }))
vi.mock('../../context/ConnectionContext', () => ({ useConnection: () => ({ connection: { state: 'connected' } }) }))
vi.mock('../diagnose/LocalDiagnoseAction', () => ({ IssueDiagnoseButton: () => null }))

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const subjectUrl = '/issues?kind=Pod&resource=db%2Fpg-1'
const issue = {
  id: 'pod-failed', severity: 'critical' as const, source: 'problem', category: 'workload', category_group: 'workload', grouping_scope: 'resource',
  kind: 'Pod', group: '', namespace: 'db', name: 'pg-1', reason: 'CrashLoopBackOff', message: 'The selected Pod keeps crashing',
}

function render(url = subjectUrl, namespaces: string[] = []) {
  return renderToString(<MemoryRouter initialEntries={[url]}><IssuesPane namespaces={namespaces} onNavigateToResource={() => {}} /></MemoryRouter>).replaceAll('<!-- -->', '')
}

beforeEach(() => {
  state.applications.mockClear()
  state.fleet = { data: undefined, isLoading: false, error: null, dataUpdatedAt: 0, refetch: vi.fn() }
  state.subject = { data: { issues: [issue], coverage: 'ok' }, isLoading: false, error: null, dataUpdatedAt: 0, refetch: vi.fn() }
})

describe('Issues page query ownership', () => {
  it('only requests scoped application inventory for lists that can group', () => {
    state.fleet.data = { issues: [issue] }
    render('/issues', ['db'])
    expect(state.applications).toHaveBeenLastCalledWith(['db'], { enabled: false })
    state.fleet.data.issues.push({ ...issue, id: 'other' })
    render('/issues', ['db'])
    expect(state.applications).toHaveBeenLastCalledWith(['db'], { enabled: true })
    render(subjectUrl, ['db'])
    expect(state.applications).toHaveBeenLastCalledWith(['db'], { enabled: false })
  })

  it('links the panel to its exact application within the selected namespaces', () => {
    const key = 'helm/db/checkout+api'
    const workload = { kind: 'Deployment', name: 'checkout-api', namespace: 'db', group: 'apps' }
    state.applications.mockReturnValueOnce({ data: { applications: [{ key, name: 'checkout', workloads: [workload] }] } })
    const first = { ...issue, ...workload, grouping_scope: 'workload' }
    state.fleet.data = { issues: [first, { ...first, id: 'other' }] }

    const container = document.createElement('div')
    container.innerHTML = render('/issues?issue=other', ['db', 'test'])
    const link = container.querySelector<HTMLAnchorElement>('h2 a')!
    expect(link.textContent).toBe('Open checkout application')
    const url = new URL(link.href)
    expect(url.pathname).toBe('/applications')
    expect(Object.fromEntries(url.searchParams)).toEqual({ app: key, namespaces: 'db,test' })
  })

  it('replaces a link when triaging and reveals the next linked issue through an active filter', async () => {
    state.fleet.data = { issues: [issue, { ...issue, id: 'replicas', severity: 'warning', reason: 'Unavailable' }] }
    const router = createMemoryRouter([
      { path: '/', element: <div>Home</div> },
      { path: '/issues', element: <IssuesPane namespaces={['db']} onNavigateToResource={() => {}} /> },
    ], { initialEntries: ['/', '/issues?namespaces=db&issue=pod-failed'], initialIndex: 1 })
    const container = document.createElement('div')
    const root = createRoot(container)
    const row = (id: string) => container.querySelector(`[data-app-issue-row=":${id}"]`)
    const toggle = (id: string) => row(id)!.querySelector<HTMLElement>('[role=button][aria-expanded]')!
    try {
      await act(async () => { root.render(<RouterProvider router={router} />) })
      expect(toggle('pod-failed').getAttribute('aria-expanded')).toBe('true')
      await act(async () => { toggle('replicas').click() })
      expect(router.state.location.search).toBe('?namespaces=db')
      expect(toggle('replicas').getAttribute('aria-expanded')).toBe('true')
      await act(async () => { await router.navigate(-1) })
      expect(router.state.location.pathname).toBe('/')

      await act(async () => { await router.navigate('/issues?namespaces=db&issue=replicas') })
      const critical = [...container.querySelectorAll('button')].find(button => button.textContent === '1Critical')!
      await act(async () => { critical.click() })
      expect(row('replicas')).toBeNull()
      expect(router.state.location.search).toBe('?namespaces=db')
      await act(async () => { await router.navigate('/issues?namespaces=db&issue=replicas') })
      expect(toggle('replicas').getAttribute('aria-expanded')).toBe('true')
      expect(row('pod-failed')).toBeTruthy()
    } finally {
      await act(async () => { root.unmount() })
      router.dispose()
    }
  })

  it('explains a missing issue link while keeping the current issues visible', () => {
    state.fleet.data = { issues: [issue] }
    const html = render('/issues?issue=absent')
    expect(html).toContain('The linked issue is outside the current results.')
    expect(html).toContain(issue.message)
    expect(render('/issues?issue=pod-failed')).not.toContain('outside the current results')
  })

  it.each(['loading', 'failed'] as const)('renders subject results while the fleet query is %s', (fleetState) => {
    state.fleet.isLoading = fleetState === 'loading'
    state.fleet.error = fleetState === 'failed' ? new Error('Fleet unavailable') : null
    const html = render()
    expect(html).toContain('The selected Pod keeps crashing')
    expect(html).toContain('Showing issues about Pod')
    expect(html).not.toContain('Failed to load issues')
    expect(html).not.toContain('Loading issues…')
  })

  it('uses the subject visibility rather than stale fleet visibility', () => {
    state.fleet.data = { issues: [], visibility: { impact: 'Fleet-only limitation' } }
    state.subject.data!.visibility = { state: 'limited', impact: 'Subject evidence is incomplete.' }
    const html = render()
    expect(html).toContain('Subject evidence is incomplete.')
    expect(html).not.toContain('Fleet-only limitation')
  })

  it.each(['loading', 'failed'] as const)('reports a %s subject lookup independently of fleet failure', (subjectState) => {
    state.fleet.error = new Error('Fleet unavailable')
    state.subject.data = undefined
    state.subject.isLoading = subjectState === 'loading'
    state.subject.error = subjectState === 'failed' ? new Error('Subject unavailable') : null
    const html = render()
    expect(html).toContain(subjectState === 'loading' ? 'Checking issues about Pod' : 'Subject unavailable')
    expect(html).not.toContain('Failed to load issues')
    expect(html).not.toContain('none now')
  })

  it('explains a hidden subject even when the fleet query fails', () => {
    state.fleet.error = new Error('Fleet unavailable')
    const html = render(subjectUrl, ['other'])
    expect(html).toContain('namespace filter hides')
    expect(html).not.toContain('The selected Pod keeps crashing')
    expect(html).not.toContain('Failed to load issues')
    expect(html).not.toContain('Auto-updating')
  })

  it.each(['loading', 'failed'] as const)('retains the fleet %s state on the unfiltered page', (fleetState) => {
    state.fleet.isLoading = fleetState === 'loading'
    state.fleet.error = fleetState === 'failed' ? new Error('Fleet unavailable') : null
    expect(render('/issues')).toContain(fleetState === 'loading' ? 'Loading issues…' : 'Failed to load issues')
  })
})

describe('Issues page when Radar could not read Helm releases', () => {
  const line = "Helm releases couldn't be checked, so failed or stuck releases may be missing."
  const text = (html: string) => html.replace(/&#x27;|&#39;/g, "'")

  it('shows no all-clear when nothing else was found', () => {
    state.fleet.data = { issues: [], total: 0, total_matched: 0, unchecked_sources: [{ source: 'helm', reason: 'read_failed' }] }
    const html = text(render('/issues'))
    expect(html).toContain('No issues found')
    expect(html).toContain(line)
    expect(html).not.toContain('No issues detected')
    expect(html.split(line).length - 1).toBe(1)
  })

  it('says so above the rows when there are other issues', () => {
    state.fleet.data = { issues: [issue], total: 1, total_matched: 1, unchecked_sources: [{ source: 'helm', reason: 'read_failed' }] }
    const html = text(render('/issues'))
    expect(html).toContain(line)
    expect(html).toContain('The selected Pod keeps crashing')
  })

  it.each([true, false])('keeps the last unchecked result and retry after a failed refresh (rows: %s)', (hasRows) => {
    state.fleet.data = { issues: hasRows ? [issue] : [], unchecked_sources: [{ source: 'helm', reason: 'read_failed' }] }
    state.fleet.error = new Error('Refresh unavailable')
    const html = text(render('/issues'))
    expect(html).toContain('Issue refresh failed. Showing the last successful result.')
    expect(html).toContain(line)
    expect(html).toContain('Check again')
    expect(html).not.toContain('Failed to load issues')
    expect(html).not.toContain('No issues detected')
    if (hasRows) expect(html).toContain('The selected Pod keeps crashing')
  })

  it('does not show an all-clear from a cached empty result after refresh fails', () => {
    state.fleet.data = { issues: [], total: 0 }
    state.fleet.error = new Error('Refresh unavailable')
    const html = text(render('/issues'))
    expect(html).toContain('No issues in the last successful result')
    expect(html).not.toContain('No issues detected')
    expect(html).not.toContain('Failed to load issues')
  })

  it('shows no all-clear for a source this version does not know, with a generic line', () => {
    state.fleet.data = { issues: [], total: 0, total_matched: 0, unchecked_sources: [{ source: 'some-new-source', reason: 'read_failed' }] }
    const html = text(render('/issues'))
    expect(html).toContain('No issues found')
    expect(html).toContain("Some issue checks couldn't run, so issues may be missing.")
    expect(html).not.toContain('some-new-source')
    expect(html).not.toContain('No issues detected')
  })

  it('keeps the all-clear for a Radar that read Helm or predates the field', () => {
    state.fleet.data = { issues: [], total: 0, total_matched: 0 }
    const html = text(render('/issues'))
    expect(html).toContain('No issues detected')
    expect(html).not.toContain('couldn')
  })
})

describe('Helm notice in subject mode', () => {
  it('is left out: the per-resource lookup never reads Helm storage', () => {
    state.fleet.data = { issues: [], unchecked_sources: [{ source: 'helm', reason: 'read_failed' }] }
    const html = render()
    expect(html).toContain('The selected Pod keeps crashing')
    expect(html).not.toContain('Helm releases couldn')
  })
})

describe('shared scheduling blockers', () => {
  const blocker = {
    id: 'missing-pool',
    blocker: { kind: 'missing_node_selector' as const, key: 'workload-pool', value: 'batch' },
    severity: 'warning' as const,
    affected_workloads: 720,
  }

  it('counts a blocker once and keeps critical workload issues ahead of a warning blocker', () => {
    state.fleet.data = { issues: [issue], scheduling_blockers: [blocker], total: 2, total_matched: 2 }
    const html = render('/issues')
    expect(html).toContain('720 workloads affected')
    expect(html.indexOf(issue.message)).toBeLessThan(html.indexOf('720 workloads affected'))
    expect(html).not.toContain('(capped)')
  })

  it('keeps a blocker-only list out of the empty state and counts both kinds of rows at the cap', () => {
    state.fleet.data = { issues: [], scheduling_blockers: [blocker], total: 1, total_matched: 2 }
    const html = render('/issues')
    expect(html).toContain('Showing 1 of 2 issues')
    expect(html).not.toContain('No issues detected')
    expect(html).toContain('720 workloads affected')
  })

  it('renders the selected resource issue in a resource-scoped view', () => {
    state.fleet.data = { issues: [], scheduling_blockers: [blocker], total: 1, total_matched: 1 }
    const html = render(subjectUrl)
    expect(html).toContain(issue.message)
    expect(html).not.toContain('workloads affected')
  })

  it('routes Sveltos issue clicks through NavCustomization.resolveGitOpsDetailRoute + onHostNavigate when embedded', async () => {
    const sveltosIssue = {
      id: 'sveltos-failed',
      severity: 'critical' as const,
      source: 'problem',
      category: 'gitops',
      category_group: 'gitops',
      grouping_scope: 'resource',
      kind: 'ClusterProfile',
      group: 'config.projectsveltos.io',
      namespace: '',
      name: 'podinfo',
      reason: 'SveltosDeliveryFailed',
      message: 'Helm upgrade failed on fleet/prod-eks',
      count: 1,
      diagnostic_context: {
        facts: [{
          type: 'sveltos_affected_clusters',
          label: 'Affected clusters',
          refs: [{
            group: 'lib.projectsveltos.io',
            kind: 'SveltosCluster',
            namespace: 'fleet',
            name: 'prod-eks',
          }],
        }],
      },
    }
    state.fleet.data = { issues: [sveltosIssue] }

    const onHostNavigate = vi.fn()
    const resolveGitOpsDetailRoute = vi.fn(({ kind, name, target }) =>
      `/hub/gitops/detail/cl_mgmt/${kind}/_/${name}${target ? `?target=${encodeURIComponent(target)}` : ''}`,
    )

    const container = document.createElement('div')
    document.body.append(container)
    const root = createRoot(container)
    try {
      await act(async () => {
        root.render(
          <NavCustomizationProvider value={{ embedded: true, resolveGitOpsDetailRoute, onHostNavigate }}>
            <MemoryRouter initialEntries={['/issues?issue=sveltos-failed']}>
              <IssuesPane namespaces={[]} onNavigateToResource={() => {}} />
            </MemoryRouter>
          </NavCustomizationProvider>,
        )
      })

      const targetBtn = [...container.querySelectorAll<HTMLButtonElement>('button')].find(b => b.textContent?.includes('prod-eks'))
      expect(targetBtn).toBeDefined()
      await act(async () => {
        targetBtn!.click()
      })

      expect(resolveGitOpsDetailRoute).toHaveBeenCalledWith({
        group: 'config.projectsveltos.io',
        kind: 'ClusterProfile',
        namespace: undefined,
        name: 'podinfo',
        target: 'sveltos/fleet/prod-eks',
      })
      expect(onHostNavigate).toHaveBeenCalledWith('/hub/gitops/detail/cl_mgmt/ClusterProfile/_/podinfo?target=sveltos%2Ffleet%2Fprod-eks')
    } finally {
      await act(async () => {
        root.unmount()
      })
      container.remove()
    }
  })
})

describe('active Chaos Mesh queue strip', () => {
  it('renders the top-of-queue chaos strip only when cluster_context.active_chaos is present', () => {
    state.fleet.data = { issues: [issue] }
    expect(render('/issues')).not.toContain('data-active-chaos-notice')

    state.fleet.data = {
      issues: [issue],
      cluster_context: {
        active_chaos: {
          experiments: [
            {
              ref: { group: 'chaos-mesh.org', kind: 'PodChaos', namespace: 'chaos-ops', name: 'kill-db' },
              state: 'injecting',
              action: 'pod-kill',
              mode: 'one',
              namespaces: ['db'],
              selector: 'labels=app=pg',
              injected_pods: 1,
            },
          ],
        },
      },
    }
    const html = render('/issues')
    expect(html).toContain('data-active-chaos-notice="strip"')
    expect(html).toContain('Active Chaos Mesh fault injection')
    expect(html).toContain('chaos-ops/kill-db')
    expect(html).toContain('pod-kill')
    // Must not leak fleet chaos into a subject-scoped view, but should render subject-scoped chaos when present.
    expect(render(subjectUrl)).not.toContain('data-active-chaos-notice="strip"')
    state.subject.data = {
      issues: [],
      coverage: 'ok',
      active_chaos: {
        experiments: [
          {
            ref: { group: 'chaos-mesh.org', kind: 'NetworkChaos', namespace: 'chaos-ops', name: 'db-delay' },
            state: 'injecting',
            action: 'delay (250ms)',
            mode: 'all',
            namespaces: ['db'],
            selector: 'labels=app=pg',
            injected_pods: 1,
          },
        ],
      },
    }
    const subjectHtml = render(subjectUrl)
    expect(subjectHtml).toContain('data-active-chaos-notice="strip"')
    expect(subjectHtml).toContain('chaos-ops/db-delay')
    expect(subjectHtml).not.toContain('chaos-ops/kill-db')

    // An explicit subject refresh error (e.g. 403) must clear cached subject chaos from the strip.
    state.subject.error = new Error('Forbidden')
    expect(render(subjectUrl)).not.toContain('chaos-ops/db-delay')
  })
})
