// @vitest-environment jsdom
import { MutationCache, QueryClient, QueryClientProvider, type InfiniteData } from '@tanstack/react-query'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import { afterEach, expect, it, vi } from 'vitest'
import { SVELTOS_CAPI_GROUP, SVELTOS_CLUSTER_GROUP, SVELTOS_CONFIG_GROUP, SVELTOS_PAUSE_ANNOTATION } from '@skyhook-io/k8s-ui'
import type { SveltosProfileDetail } from '@skyhook-io/k8s-ui/types/sveltos'
import { getApiBase, setApiBase } from '../../api/config'
import { CONNECTION_HEADER, observeConnectionStatus, resetConnectionBindingForTest } from '../../api/connectionBinding'
import { GitOpsView } from './GitOpsView'
import { SveltosProfilePause } from './SveltosProfilePause'

afterEach(() => {
  resetConnectionBindingForTest()
  setApiBase('/api')
})

const group = SVELTOS_CONFIG_GROUP
const clusterGroup = SVELTOS_CLUSTER_GROUP
const capiGroup = SVELTOS_CAPI_GROUP
const targetRef = { group: clusterGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }

vi.mock('../ui/CodeViewer', () => ({
  CodeViewer: ({ code }: { code: string }) => <pre>{code}</pre>,
}))

function createTestClient(sveltos = true) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['capabilities'], { features: sveltos ? { sveltos: true } : {} })
  client.setQueryData(['version-check', '/api'], { currentVersion: 'dev' })
  return client
}

function seedProfileDetail(client: QueryClient, key: readonly unknown[], detail: SveltosProfileDetail) {
  client.setQueryData<InfiniteData<SveltosProfileDetail, string | undefined>>(key, {
    pages: [detail],
    pageParams: [undefined],
  })
}

function readProfileDetail(client: QueryClient, key: readonly unknown[]): SveltosProfileDetail | undefined {
  return client.getQueryData<InfiniteData<SveltosProfileDetail, string | undefined>>(key)?.pages[0]
}

const makeTarget = (name: string, state: 'failed' | 'delivered', reason?: string): SveltosProfileDetail['targets']['items'][number] => ({
  ref: { group: clusterGroup, kind: 'SveltosCluster', namespace: 'fleet', name },
  state,
  reason,
  features: [],
})

function makeDetail(overrides: Partial<SveltosProfileDetail> = {}): SveltosProfileDetail {
  const defaultItems: NonNullable<SveltosProfileDetail['targets']>['items'] = [
    {
      ref: targetRef,
      state: 'delivered',
      summaryRef: { group, kind: 'ClusterSummary', namespace: 'fleet', name: 'platform-spoke-a' },
      features: [{ featureID: 'Resources', status: 'Provisioned' }],
    },
  ]
  return {
    context: 'eks-mgmt',
    kind: 'ClusterProfile',
    namespace: '',
    name: 'platform',
    uid: 'profile-uid',
    syncMode: 'OneTime',
    modeNote: { code: 'one_time', text: 'OneTime: later spec changes are not applied' },
    paused: false,
    pauseAnnotationPresent: false,
    pauseState: 'active',
    tier: 100,
    source: {  label: '1 referenced ConfigMap/Secret' },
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
    stateCounts: {  delivered: 1 },
    specSummary: {
      policyRefs: { items: [{ kind: 'ConfigMap', name: 'platform-cm' }], total: 1 },
    },
    generation: 1,
    targets: {
      items: defaultItems,
      total: 1,
    },
    cleanup: { items: [], total: 0 },
    removalPreviews: { items: [], total: 0 },
    coverage: {
      clustersummaries: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
    },
    ...overrides,
  }
}

it.each([
  { kind: 'ClusterProfile' as const, plural: 'clusterprofiles', namespace: '', capi: false },
  { kind: 'Profile' as const, plural: 'profiles', namespace: 'fleet', capi: true },
])('opens $kind from one /api/sveltos/profiles request, links target to cluster detail, and fetches raw YAML lazily only on Spec/YAML tabs', async ({ kind, plural, namespace, capi }) => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const target = capi
    ? { group: capiGroup, kind: 'Cluster', namespace: 'fleet', name: 'spoke-a' }
    : targetRef
  const rawResource = {
    apiVersion: group + '/v1beta1',
    kind,
    metadata: { name: 'platform', namespace, uid: 'profile-uid' },
    spec: { syncMode: 'OneTime', tier: 100, policyRefs: [{ kind: 'ConfigMap', name: 'platform-cm' }] },
  }
  const manager = { group: 'kustomize.toolkit.fluxcd.io', kind: 'Kustomization', namespace: 'flux-system', name: 'platform-addons' }
  const detail = makeDetail({
    kind,
    namespace,
    targets: {
      items: [
        {
          ref: target,
          state: 'delivered',
          summaryRef: { group, kind: 'ClusterSummary', namespace: 'fleet', name: 'platform-spoke-a' },
          features: [{ featureID: 'Resources', status: 'Provisioned' }],
        },
      ],
      total: 1,
    },
    relationships: {
      ownership: {
        children: { complete: true },
        manager: {
          state: 'agree',
          lead: manager,
          direct: {
            object: { group, kind, namespace, name: 'platform' },
            recorders: [manager],
            claims: [{ manager, source: 'flux-kustomize-labels', check: 'recorded' }],
          },
        },
      },
    },
  })

  const path = `/${plural}/${namespace || '_'}/platform`
  const requests: string[] = []
  const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://radar.example')
    requests.push(url.pathname + url.search)
    if (url.pathname === `/api/sveltos/profiles${path}`) {
      return Response.json(detail)
    }
    if (url.pathname === `/api/resources${path}` && url.searchParams.get('group') === group) {
      return Response.json({ resource: rawResource })
    }
    return Response.json({ error: 'Unexpected request' }, { status: 404 })
  })
  vi.stubGlobal('fetch', fetchMock)

  const client = createTestClient(true)
  const onOpenResource = vi.fn()
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)

  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={[`/gitops/detail${path}?apiGroup=${group}`]}>
        <QueryClientProvider client={client}>
          <Routes>
            <Route path="/gitops/detail/kustomizations/flux-system/platform-addons" element={<p>Flux manager destination</p>} />
            <Route path="*" element={<GitOpsView namespaces={[]} onOpenResource={onOpenResource} />} />
          </Routes>
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('Delivered')
    })
    expect(host.textContent).toContain('1 of 1 delivered')
    // Only 1 request on Clusters tab — zero raw /api/resources fetches yet.
    expect(requests).toEqual([`/api/sveltos/profiles${path}`])

    const button = (label: string) => Array.from(host.querySelectorAll('button')).find(el => el.textContent === label)!
    expect(button('Pause')?.disabled).toBe(false)
    expect(button('Resume')).toBeUndefined()
    const targetLink = Array.from(host.querySelectorAll('a')).find(link => link.textContent === 'fleet/spoke-a')
    expect(targetLink?.getAttribute('href')).toBe(
      `/gitops/detail/${capi ? 'clusters' : 'sveltosclusters'}/fleet/spoke-a?apiGroup=${capi ? capiGroup : clusterGroup}`,
    )

    // Opening Config shows structured specSummary with zero raw /api/resources fetches until Raw spec YAML is opened.
    await act(async () => button('Config').click())
    expect(host.textContent).toContain('platform-cm')
    expect(requests).toHaveLength(1)

    await act(async () => button('Raw spec YAML').click())
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.querySelector('pre')?.textContent).toContain('syncMode: OneTime')
    })
    expect(host.querySelector('pre')?.textContent).not.toContain('apiVersion')
    expect(requests).toHaveLength(2)

    // Switching to YAML reuses the already-cached raw resource without another fetch.
    await act(async () => button('YAML').click())
    expect(host.querySelector('pre')?.textContent).toContain(`kind: ${kind}`)
    expect(requests).toHaveLength(2)

    const managerButton = Array.from(host.querySelectorAll('button')).find(
      el => el.textContent?.includes('Managed by') && el.textContent.includes('flux-system/platform-addons'),
    )
    expect(managerButton).toBeDefined()
    await act(async () => managerButton!.click())
    expect(host.textContent).toContain('Flux manager destination')
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
    vi.unstubAllGlobals()
  }
})

it.each(['detail', 'yaml'])('names the management profile when its %s read fails with a spoke selected', async read => {
  vi.useFakeTimers()
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const detailURL = '/api/sveltos/profiles/clusterprofiles/_/platform'
  const yamlURL = '/api/resources/clusterprofiles/_/platform'
  const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
    const { pathname } = new URL(String(input), 'http://radar.example')
    if (pathname === detailURL && read === 'yaml') return Response.json(makeDetail())
    if (pathname === (read === 'yaml' ? yamlURL : detailURL)) {
      return Response.json({ error: 'Too Many Requests' }, { status: 429 })
    }
    return Response.json({ error: 'Unexpected request' }, { status: 404 })
  })
  vi.stubGlobal('fetch', fetchMock)
  const client = createTestClient()
  const container = document.createElement('div')
  document.body.append(container)
  const root = createRoot(container)
  const findButton = (label: string) => [...container.querySelectorAll('button')].find(el => el.textContent === label)
  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={[`/gitops/detail/clusterprofiles/_/platform?apiGroup=${group}&target=sveltos/fleet/spoke-a`]}>
        <QueryClientProvider client={client}>
          <GitOpsView namespaces={[]} onOpenResource={vi.fn()} />
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    if (read === 'yaml') {
      await act(async () => { await vi.advanceTimersByTimeAsync(10) })
      await act(async () => findButton('YAML')!.click())
    }
    const resource = read === 'yaml' ? 'YAML for Sveltos profile platform' : 'Sveltos profile platform'
    await act(async () => { await vi.advanceTimersByTimeAsync(2_000) })
    expect(container.textContent).toContain(`${resource} is temporarily unavailable.`)
    expect(container.textContent).not.toContain('Too Many Requests')
    const requestsForResource = () => fetchMock.mock.calls.filter(([input]) =>
      new URL(String(input), 'http://radar.example').pathname === (read === 'yaml' ? yamlURL : detailURL))
    const attempts = requestsForResource().length
    await act(async () => findButton('Retry')!.click())
    expect(requestsForResource()).toHaveLength(attempts + 1)
  } finally {
    await act(async () => root.unmount())
    container.remove()
    client.clear()
    vi.unstubAllGlobals()
    vi.useRealTimers()
  }
})

it.each([
  { reason: 'ClusterProfile is paused', pauseState: 'paused' as const, reconciliationLabel: 'Paused', pauseAnnotationPresent: true },
  { reason: 'Waiting for operator review', pauseState: 'suspended' as const, reconciliationLabel: 'Suspended', pauseAnnotationPresent: false },
  { reason: undefined, pauseState: 'resume_requested' as const, reconciliationLabel: undefined, pauseAnnotationPresent: false },
])('shows the $pauseState state when targets were not evaluated', ({ reason, pauseState, reconciliationLabel, pauseAnnotationPresent }) => {
  const name = 'experimental-flags'
  const client = createTestClient(true)
  seedProfileDetail(
    client,
    ['sveltos', 'profile', '/api', 'clusterprofiles', '', name, '', '', 50, '', ''],
    makeDetail({
      name,
      paused: true,
      pauseAnnotationPresent,
      pauseState,
      reconciliationLabel,
      targetsNotEvaluated: true,
      delivery: {
        scope: 'all',
        bucket: 'paused',
        badgeLabel: 'Paused',
        badgeSeverity: 'info',
        breakdown: 'Targets not evaluated',
        certainty: 'exact',
        counts: { total: 0 },
      },
      stateCounts: { },
      targets: { items: [], total: 0,   },
      suspensionReason: reason,
    }),
  )
  const markup = renderToStaticMarkup(
    <MemoryRouter initialEntries={[`/gitops/detail/clusterprofiles/_/${name}?apiGroup=${group}`]}>
      <QueryClientProvider client={client}>
        <GitOpsView namespaces={[]} onOpenResource={vi.fn()} />
      </QueryClientProvider>
    </MemoryRouter>,
  )
  const page = new DOMParser().parseFromString(markup, 'text/html')
  if (reason && reconciliationLabel) {
    expect(page.querySelector('h1')?.closest('.border-b')?.textContent).toContain(reconciliationLabel)
    expect(page.body.textContent).toContain(reason)
  } else {
    expect(page.body.textContent).toContain('Sveltos has not evaluated which clusters match since the resume was requested.')
    expect(page.body.textContent).not.toContain('when the profile resumes')
    expect(page.body.textContent).not.toContain('while this profile is paused')
  }
  expect(page.body.textContent).toContain('targets not evaluated')
  expect(page.body.textContent).not.toContain('Showing 0 of 0')
  expect(page.body.textContent).not.toContain('No cluster matches this profile')
  expect(page.body.textContent).not.toContain('No matching clusters')
  client.clear()
})

it('renders EKS-shaped canary-config detail, supports cursor paging, selectedTarget, and envelopeTruncated note', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const spokeA: NonNullable<SveltosProfileDetail['targets']>['items'][number] = {
    ref: { group: clusterGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
    state: 'failed',
    reason: 'Resources: namespace "canary-missing-ns" not found',
    summaryRef: { group, kind: 'ClusterSummary', namespace: 'fleet', name: 'canary-config-sveltos-spoke-a' },
    features: [{ featureID: 'Resources', status: 'Failed · retrying', failing: true, failureMessage: 'namespace "canary-missing-ns" not found' }],
  }
  const spokeB: NonNullable<SveltosProfileDetail['targets']>['items'][number] = {
    ref: { group: clusterGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' },
    state: 'not_started',
    reason: 'No ClusterSummary yet',
    features: [],
  }
  const canaryDelivery: SveltosProfileDetail['delivery'] = {
    scope: 'all',
    bucket: 'failed',
    state: 'failed',
    badgeLabel: 'Failed',
    badgeSeverity: 'error',
    breakdown: '0/2 delivered · 1 failed · 1 not started',
    certainty: 'exact',
    counts: { total: 2, failed: 1, provisioning: 1 },
  }
  const requestedUrls: string[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://radar.example')
    requestedUrls.push(url.pathname + url.search)
    if (url.searchParams.get('cursor') === 'cur-page-2') {
      return Response.json(makeDetail({
        name: 'canary-config',
        delivery: canaryDelivery,
        stateCounts: {  failed: 1, not_started: 1, },
        targets: {
          items: [spokeB],
          total: 2,
        },
        selectedTarget: { ref: spokeB.ref, membership: 'active', target: spokeB },
      }))
    }
    return Response.json(makeDetail({
      name: 'canary-config',
      delivery: canaryDelivery,
      stateCounts: {  failed: 1, not_started: 1, },
      targets: {
        items: [spokeA],
        total: 2,
        nextCursor: 'cur-page-2',
      },
      selectedTarget: { ref: spokeB.ref, membership: 'active', target: spokeB },
      envelopeTruncated: ['specSummary.clusterSelector.matchLabels', 'annotations'],
    }))
  }))

  const client = createTestClient(true)
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)

  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={[`/gitops/detail/clusterprofiles/_/canary-config?apiGroup=${group}&target=sveltos%2Ffleet%2Fspoke-b`]}>
        <QueryClientProvider client={client}>
          <GitOpsView namespaces={[]} onOpenResource={vi.fn()} />
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('0 of 2 delivered')
    })
    expect(requestedUrls[0]).toBe('/api/sveltos/profiles/clusterprofiles/_/canary-config?target=sveltos%2Ffleet%2Fspoke-b')
    expect(host.textContent).not.toContain('No label selector specified')
    expect(host.textContent).toContain('Some profile metadata lists were shortened to fit the response size limit.')
    // Selected out-of-page target (spoke-b) appears before regular page target (spoke-a).
    expect(host.textContent!.indexOf('fleet/spoke-b')).toBeLessThan(host.textContent!.indexOf('fleet/spoke-a'))
    // Expanding spoke-a reveals the server-derived "Failed · retrying" feature status.
    const expandSpokeA = host.querySelector('button[aria-label="Show details for fleet/spoke-a"]') as HTMLButtonElement
    await act(async () => expandSpokeA.click())
    expect(host.textContent).toContain('Failed · retrying')

    const loadMoreBtn = Array.from(host.querySelectorAll('button')).find(el => el.textContent?.includes('Show 1 more'))!
    await act(async () => loadMoreBtn.click())
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(requestedUrls.filter(u => !u.includes('include=evidence'))).toHaveLength(2)
    })
    expect(requestedUrls.filter(u => !u.includes('include=evidence'))[1]).toContain('cursor=cur-page-2')
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
    vi.unstubAllGlobals()
  }
})

it('tries 10 targets after list_too_large and explains when that also fails', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const limits: string[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: string) => {
    const url = new URL(input, 'http://localhost')
    if (url.pathname.includes('/sveltos/profiles/')) limits.push(url.searchParams.get('limit') ?? '50')
    return new Response(
      JSON.stringify({
        error: 'Sveltos profile detail exceeds the response size budget; reduce limit or narrow filters',
        error_code: 'list_too_large',
      }),
      { status: 400, headers: { 'Content-Type': 'application/json' } },
    )
  }))
  const client = createTestClient(true)
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)

  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={[`/gitops/detail/clusterprofiles/_/huge-profile?apiGroup=${group}`]}>
        <QueryClientProvider client={client}>
          <GitOpsView namespaces={[]} onOpenResource={vi.fn()} />
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('Profile detail too large to show')
    })
    expect(host.textContent).toContain('exceeds Radar’s response size limit')
    expect(limits).toEqual(['50', '10'])
    expect(host.textContent).not.toContain('Load fewer targets')
    expect(host.textContent).not.toContain('narrow your filters')
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
    vi.unstubAllGlobals()
  }
})

it('distinguishes ClusterSummary gaps from other partial Sveltos reads', () => {
  for (const tc of [
    {
      name: 'user_forbidden gap',
      overrides: {
        coverage: {
          clustersummaries: {
            status: 'partial' as const,
            scope: { type: 'all_namespaces' as const },
            gaps: [{ code: 'user_forbidden' as const }],
          },
        },
      },
      wantText: 'Partial ClusterSummary coverage',
    },
    {
      name: 'narrowedBy user_access',
      overrides: {
        coverage: {
          clustersummaries: {
            status: 'complete' as const,
            scope: { type: 'namespaces' as const, namespaces: { count: 1, names: ['fleet'] } },
            narrowedBy: ['user_access' as const],
            read: { type: 'namespaces' as const, namespaces: { count: 1, names: ['fleet'] } },
            gaps: [],
          },
        },
      },
      wantText: 'narrowed to namespaces your permissions allow',
    },
    {
      name: 'detail.partial without clustersummaries gap',
      overrides: { partial: true },
      wantText: 'Delivery details may be incomplete.',
      absentText: 'Partial ClusterSummary coverage',
    },
  ]) {
    const client = createTestClient(true)
    seedProfileDetail(
      client,
      ['sveltos', 'profile', '/api', 'clusterprofiles', '', 'cov-test', '', '', 50, '', ''],
      makeDetail({ name: 'cov-test', ...tc.overrides }),
    )
    const markup = renderToStaticMarkup(
      <MemoryRouter initialEntries={[`/gitops/detail/clusterprofiles/_/cov-test?apiGroup=${group}`]}>
        <QueryClientProvider client={client}>
          <GitOpsView namespaces={[]} onOpenResource={vi.fn()} />
        </QueryClientProvider>
      </MemoryRouter>,
    )
    expect(markup, tc.name).toContain(tc.wantText)
    if (tc.absentText) expect(markup, tc.name).not.toContain(tc.absentText)
    client.clear()
  }
})

it('disables paging while a target filter shows placeholder data', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

  let resolveFiltered: ((res: Response) => void) | undefined
  vi.stubGlobal('fetch', vi.fn((input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://radar.example')
    if (url.searchParams.get('state') === 'failed') {
      return new Promise<Response>(resolve => { resolveFiltered = resolve })
    }
    const pageIdx = url.searchParams.get('cursor') ? 1 : 0
    const ordered = [makeTarget('spoke-a', 'failed', 'test failure'), makeTarget('spoke-b', 'delivered')]
    const pageTargets = [ordered[pageIdx]]
    return Promise.resolve(Response.json(makeDetail({
      name: 'paging-test',
      delivery: {
        scope: 'all',
        bucket: 'failed',
        state: 'failed',
        badgeLabel: 'Failed',
        badgeSeverity: 'error',
        breakdown: '11/12 delivered · 1 failed',
        certainty: 'exact',
        counts: { total: 12, failed: 1, delivered: 11 },
      },
      stateCounts: {  failed: 1, delivered: 11, },
      targets: {
        items: pageTargets,
        total: 2,
        nextCursor: pageIdx === 0 ? 'cur-1' : undefined,
      },
    })))
  }))

  const client = createTestClient(true)
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)

  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={[`/gitops/detail/clusterprofiles/_/paging-test?apiGroup=${group}`]}>
        <QueryClientProvider client={client}>
          <GitOpsView namespaces={[]} onOpenResource={vi.fn()} />
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('test failure')
      expect(host.textContent).toContain('Show 1 more')
    })

    // While a state filter is pending (showing placeholder data from the unfiltered query),
    // paging must not be offered or trigger requests.
    const failedChip = Array.from(host.querySelectorAll('button')).find(el => el.textContent?.includes('1 failed'))!
    await act(async () => failedChip.click())
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(resolveFiltered).toBeDefined()
    })
    expect(Array.from(host.querySelectorAll('button')).find(el => el.textContent?.includes('Show'))).toBeUndefined()
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
    vi.unstubAllGlobals()
  }
})

it('fetches target evidence on expand, links only Local applied resources, and loads DryRun plan-overview when features.sveltos is supported', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const requests: string[] = []
  const dryDetail = makeDetail({
    name: 'team-quotas',
    syncMode: 'DryRun',
    delivery: {
      scope: 'all',
      bucket: 'dry_run',
      state: 'dry_run',
      badgeLabel: 'Dry run',
      badgeSeverity: 'neutral',
      breakdown: '2 dry run',
      certainty: 'exact',
      counts: { total: 2, dryRun: 2 },
    },
    stateCounts: {  dry_run: 2 },
    targets: {
      items: [
        {
          ref: targetRef,
          state: 'dry_run',
          summaryRef: { group, kind: 'ClusterSummary', namespace: 'fleet', name: 'team-quotas-sveltos-spoke-a' },
          features: [{ featureID: 'Resources', status: 'Dry run' }],
        },
        {
          ref: { ...targetRef, name: 'spoke-b' },
          state: 'dry_run',
          summaryRef: { group, kind: 'ClusterSummary', namespace: 'fleet', name: 'team-quotas-sveltos-spoke-b' },
          features: [{ featureID: 'Resources', status: 'Dry run' }],
        },
      ],
      total: 2,
    },
  })
  const dryOverview = {
    coverage: dryDetail.coverage,
    planOverview: { items: [
      {
        summary: '1 update',
        entries: { items: [{ source: 'resources', action: 'Update', ref: { group: '', kind: 'ConfigMap', namespace: 'apps', name: 'quotas' } }], total: 1 },
        targets: { items: [targetRef, { ...targetRef, name: 'spoke-b' }], total: 2 },
      },
    ], total: 1 },
    planUnavailableCount: 0,
  }
  const spokeAWithPlan = {
    ...dryDetail.targets!.items[0],
    plan: {
      detail: 'full' as const,
      previewState: 'changes' as const,
      summary: '1 update',
      entries: { items: [{ source: 'resources', action: 'Update', ref: { group: '', kind: 'ConfigMap', namespace: 'apps', name: 'quotas' }, diff: '--- a\n+++ b\n' }], total: 1 },
    },
  }
  const dryTargetEvidence: SveltosProfileDetail = {
    ...dryDetail,
    selectedTarget: { ref: targetRef, membership: 'active', target: spokeAWithPlan },
    targets: {
      ...dryDetail.targets!,
      items: [spokeAWithPlan, dryDetail.targets!.items[1]],
    },
  }

  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://radar.example')
    requests.push(url.pathname + url.search)
    const inc = url.searchParams.get('include')
    if (url.pathname.endsWith('/plan')) return Response.json(dryOverview)
    if (inc === 'evidence') return Response.json(dryTargetEvidence)
    return Response.json(dryDetail)
  }))

  const client = createTestClient(true)
  const onOpenResource = vi.fn()
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)

  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={[`/gitops/detail/clusterprofiles/_/team-quotas?apiGroup=${group}`]}>
        <QueryClientProvider client={client}>
          <GitOpsView namespaces={[]} onOpenResource={onOpenResource} />
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('1 update reported on 2 clusters')
      expect(host.textContent).toContain('Clusters with the same planned actions are grouped together.')
      expect(host.textContent).toContain('apps/quotas')
      expect(host.textContent).toContain('fleet/spoke-a')
      expect(host.textContent).toContain('fleet/spoke-b')
    })
    // DryRun defaults to the Plan tab showing action outline and member clusters; full diffs load per cluster on expand.
    expect(host.querySelector('[role="tablist"][aria-label="Profile view"] [role="tab"][aria-selected="true"]')?.textContent).toBe('Plan2')
    expect(host.textContent).not.toContain('--- a')
    // Before expanding a target row, no per-target include=evidence fetch happens.
    expect(host.querySelectorAll('button[aria-expanded="false"][aria-label^="Show details for"]')).toHaveLength(2)
    expect(requests.some(u => u.includes('include=evidence'))).toBe(false)

    const expandSpokeA = host.querySelector('button[aria-label="Show details for fleet/spoke-a"]') as HTMLButtonElement
    await act(async () => expandSpokeA.click())
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('Dry-run plan: 1 update')
      expect(host.textContent).toContain('apps/quotas')
    })
    expect(requests.some(u => u.includes('include=evidence&target=sveltos%2Ffleet%2Fspoke-a&limit=1'))).toBe(true)
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
    vi.unstubAllGlobals()
  }
})

it.each([
  { scenario: 'two matching clusters and a Flux manager', targetCount: 2, managed: true },
  { scenario: 'OneTime resume while the controller catches up', targetCount: 1, suspension: 'ClusterProfile is paused', syncMode: 'OneTime' },
  { scenario: 'a paused profile being deleted', targetCount: 1, suspension: 'ClusterProfile is paused', terminating: true },
  { scenario: 'an unpaused profile being deleted', targetCount: 1, terminating: true },
  { scenario: 'a rejected pause', targetCount: 1, writeMismatch: true },
  { scenario: 'a rejected resume', targetCount: 1, suspension: 'ClusterProfile is paused', writeMismatch: true },
])('wires profile actions and readback for $scenario', async ({
  targetCount,
  suspension,
  managed,
  terminating,
  syncMode = 'Continuous',
  writeMismatch,
}) => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const isPausedAnn = Boolean(suspension)
  let detail: SveltosProfileDetail = makeDetail({
    name: 'platform',
    uid: 'profile-uid',
    resourceVersion: '7',
    syncMode,
    deletionTimestamp: terminating ? '2026-12-06T00:00:00Z' : undefined,
    annotations: { 'example.org/keep': 'yes', ...(isPausedAnn ? { [SVELTOS_PAUSE_ANNOTATION]: '' } : {}) },
    paused: isPausedAnn,
    pauseAnnotationPresent: isPausedAnn,
    pauseState: isPausedAnn ? 'paused' : 'active',
    reconciliationLabel: isPausedAnn ? 'Paused' : undefined,
    delivery: {
      scope: 'all',
      bucket: isPausedAnn ? 'paused' : targetCount > 0 ? 'delivered' : 'no_targets',
      state: isPausedAnn ? 'paused' : targetCount > 0 ? 'delivered' : undefined,
      badgeLabel: isPausedAnn ? 'Paused' : targetCount > 0 ? 'Delivered' : 'No targets',
      badgeSeverity: isPausedAnn ? 'info' : targetCount > 0 ? 'success' : 'neutral',
      breakdown: `${targetCount}/${targetCount} delivered`,
      certainty: 'exact',
      counts: { total: targetCount, delivered: targetCount },
    },
    stateCounts: {  delivered: targetCount },
    suspensionReason: suspension,
    specSummary: { clusterSelector: { matchLabels: { items: [{ key: 'env', value: 'demo' }], total: 1 } } },
    relationships: {},
  })

  const expectedPath = `/api/sveltos/profiles/clusterprofiles/_/platform/${isPausedAnn ? 'resume' : 'pause'}`
  const pausePath = `metadata.annotations["${SVELTOS_PAUSE_ANNOTATION}"]`
  const manager = { group: 'kustomize.toolkit.fluxcd.io', kind: 'Kustomization', namespace: 'flux-system', name: 'platform-addons' }
  let fluxSuspended = true
  let detailReads = 0
  const requestedPaths: string[] = []
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const { pathname } = new URL(String(input), 'http://radar.example')
    requestedPaths.push(`${init?.method ?? 'GET'} ${pathname}`)
    if (pathname === '/api/sveltos/profiles/clusterprofiles/_/platform') {
      detailReads++
      const searchParams = new URL(String(input), 'http://radar.example').searchParams
      if (searchParams.get('refresh') === '1' && !writeMismatch) {
        return Response.json({
          ...detail,
          resourceVersion: '8',
          annotations: {
            'example.org/keep': 'yes',
            ...(!isPausedAnn ? { [SVELTOS_PAUSE_ANNOTATION]: 'true' } : {}),
          },
          paused: !isPausedAnn || Boolean(suspension && isPausedAnn),
          pauseAnnotationPresent: !isPausedAnn,
          pauseState: !isPausedAnn
            ? 'pause_requested'
            : (suspension ? 'resume_requested' : 'active'),
          reconciliationLabel: !isPausedAnn
            ? 'Pause requested'
            : (suspension ? 'Resume requested' : undefined),
        })
      }
      return Response.json(detail)
    }
    if (pathname === '/api/gitops/capabilities/clusterprofiles/_/platform') {
      return Response.json({ actions: { pause: { allowed: true }, resume: { allowed: true } } })
    }
    if (pathname === '/api/gitops/write-evidence') {
      const object = { group, kind: detail.kind, namespace: '', name: detail.name }
      return Response.json({
        uid: 'u',
        resourceVersion: '7',
        paths: managed ? [{ path: pausePath, lastApplied: 'present', ownedBy: [], ownedByGitOps: false }] : [],
        policy: managed ? { tool: 'fluxcd', auto: !fluxSuspended, selfHeal: !fluxSuspended, suspended: fluxSuspended, prune: false } : undefined,
        manager: managed
          ? { state: 'agree', lead: manager, direct: { object, recorders: [manager], claims: [{ manager, source: 'flux-origin-label', check: 'recorded' }] } }
          : { state: 'none', direct: { object } },
      })
    }
    if (pathname === expectedPath && init?.method === 'POST') {
      const nextAnn = writeMismatch ? isPausedAnn : !isPausedAnn
      return Response.json({
        outcome: 'applied',
        pauseAnnotationPresent: nextAnn,
        pauseState: nextAnn
          ? 'pause_requested'
          : (suspension ? 'resume_requested' : 'active'),
      })
    }
    return Response.json({ error: 'Unexpected request' }, { status: 404 })
  })
  vi.stubGlobal('fetch', fetchMock)

  const onMutationSuccess = vi.fn()
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
    mutationCache: new MutationCache({ onSuccess: onMutationSuccess }),
  })
  client.setQueryData(['capabilities'], {
    features: { sveltos: true, gitopsWriteEvidence: true },
  })
  client.setQueryData(['version-check', '/api'], { currentVersion: 'dev' })
  const detailQueryKey = ['sveltos', 'profile', '/api', 'clusterprofiles', '', 'platform', '', '', 50, '', ''] as const
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  const button = (container: ParentNode, text: string) =>
    [...container.querySelectorAll('button')].find(el => el.textContent === text)

  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={[`/gitops/detail/clusterprofiles/_/platform?apiGroup=${group}`]}>
        <QueryClientProvider client={client}>
          <GitOpsView namespaces={[]} onOpenResource={vi.fn()} />
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    const action = isPausedAnn ? 'Resume' : 'Pause'
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(button(host, action)).toBeDefined()
    })
    if (terminating && !isPausedAnn) {
      expect(button(host, action)?.disabled).toBe(true)
      return
    }
    expect(button(host, action)?.disabled).toBe(false)
    await act(async () => button(host, action)!.click())
    const dialog = document.querySelector('[role="dialog"]')!
    expect(dialog).toBeTruthy()
    const confirm = () => button(dialog, `${action} profile`)!
    if (managed) {
      await vi.waitFor(async () => {
        await act(async () => {})
        expect(dialog.textContent).toContain('may revert this change')
        expect(confirm().disabled).toBe(true)
      })
      await act(async () => dialog.querySelector<HTMLInputElement>('input[type="checkbox"]')!.click())
    }
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(confirm().disabled).toBe(false)
    })
    // No raw /api/resources GET was issued for pause decisions or write-guard checks.
    expect(requestedPaths.filter(p => p.includes('/api/resources/'))).toEqual([])
    expect(fetchMock.mock.calls).toContainEqual([
      '/api/gitops/write-evidence',
      expect.objectContaining({
        method: 'POST',
        body: JSON.stringify({
          kind: 'ClusterProfile', group, namespace: '', name: 'platform', paths: [pausePath],
        }),
      }),
    ])
    if (managed) {
      fluxSuspended = false
      await act(async () => { await client.invalidateQueries({ queryKey: ['gitops-write-evidence'] }) })
      await vi.waitFor(async () => {
        await act(async () => {})
        expect(dialog.textContent).toContain('will revert this change')
        expect(dialog.querySelector<HTMLInputElement>('input[type="checkbox"]')?.checked).toBe(false)
        expect(confirm().disabled).toBe(true)
      })
      await act(async () => dialog.querySelector<HTMLInputElement>('input[type="checkbox"]')!.click())
      expect(confirm().disabled).toBe(false)
    }
    await act(async () => confirm().click())
    expect(fetchMock.mock.calls).toContainEqual([
      expectedPath,
      expect.objectContaining({ method: 'POST', body: JSON.stringify(isPausedAnn ? { uid: 'profile-uid', generation: 1 } : { uid: 'profile-uid' }) }),
    ])
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(detailReads).toBeGreaterThan(1)
      expect(client.getQueryState(detailQueryKey)?.fetchStatus).toBe('idle')
      const cached = readProfileDetail(client, detailQueryKey)
      if (writeMismatch) {
        expect(cached?.resourceVersion).toBe('7')
        expect(dialog.textContent).toContain(isPausedAnn ? 'with the pause annotation still set' : 'without the pause annotation')
        expect(button(host, action)).toBeDefined()
        expect(onMutationSuccess).not.toHaveBeenCalled()
      } else {
        expect(onMutationSuccess).toHaveBeenCalledOnce()
        expect(cached?.resourceVersion).toBe('8')
        expect(
          fetchMock.mock.calls.some(([url]) => {
            const sp = new URL(String(url), 'http://radar.example').searchParams
            return sp.get('refresh') === '1' && !sp.get('expectedResourceVersion') && !sp.get('expectedUid') && !sp.get('include')
          }),
        ).toBe(true)
        expect(button(host, isPausedAnn ? 'Pause' : 'Resume')).toBeDefined()
        expect(host.querySelector('h1')?.closest('.border-b')?.textContent).toContain(isPausedAnn ? 'Resume requested' : 'Pause requested')
      }
    })
    if (!writeMismatch) {
      if (terminating) expect(button(host, 'Pause')?.disabled).toBe(true)
    }
    if (syncMode === 'OneTime') {
      detail = {
        ...detail,
        resourceVersion: '9',
        annotations: {},
        paused: false,
        pauseAnnotationPresent: false,
        pauseState: 'active',
        reconciliationLabel: undefined,
        specSummary: {},
      }
      await act(async () => { await client.invalidateQueries({ queryKey: detailQueryKey }) })
      await vi.waitFor(async () => {
        await act(async () => {})
        expect(host.querySelector('h1')?.closest('.border-b')?.textContent).not.toContain('Resume requested')
        expect(readProfileDetail(client, detailQueryKey)?.resourceVersion).toBe('9')
      })
    }
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
    vi.unstubAllGlobals()
  }
})

it('fetches candidates and target explanations lazily on Why-not disclosure and shows older-Radar note when unsupported', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const requests: string[] = []
  const detail = makeDetail({
    name: 'tier1-observability',
    targets: {
      items: [
        {
          ref: targetRef,
          state: 'delivered',
          features: [{ featureID: 'Resources', status: 'Provisioned' }],
        },
      ],
      total: 1,
    },
  })
  const candidatesDetail = {
    ...detail,
    explainCandidates: { items: [{ ...targetRef, name: 'spoke-b' }], total: 1 },
    coverage: {
      ...detail.coverage,
      sveltosclusters: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
    },
  }
  const explainedDetail = {
    ...detail,
    targeting: { items: [
      {
        ref: { ...targetRef, name: 'spoke-b' },
        verdict: 'no_match',
        reason: 'ClusterSet tier-1 did not select this cluster',
        recorded: 'no_match',
        checks: { items: [
          { result: 'no_match', kind: 'set_ref', set: 'ClusterSet tier-1', text: 'ClusterSet tier-1 did not select this cluster' },
        ], total: 1 },
      },
    ], total: 1 },
  }

  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://radar.example')
    requests.push(url.pathname + url.search)
    if (url.pathname.endsWith('/targeting/candidates')) return Response.json({ ...candidatesDetail.explainCandidates, coverage: candidatesDetail.coverage })
    if (url.pathname.endsWith('/targeting')) return Response.json({ explanation: explainedDetail.targeting.items[0], coverage: explainedDetail.coverage })
    return Response.json(detail)
  }))

  // 1. Supported Radar: lazy fetch only after opening disclosure and choosing a cluster.
  const client = createTestClient(true)
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={[`/gitops/detail/clusterprofiles/_/tier1-observability?apiGroup=${group}`]}>
        <QueryClientProvider client={client}>
          <GitOpsView namespaces={[]} onOpenResource={vi.fn()} />
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    const toggle = await vi.waitFor(async () => {
      await act(async () => {})
      const btn = [...host.querySelectorAll('button')].find(el => el.textContent === 'Explain targeting')
      expect(btn).toBeDefined()
      return btn!
    })
    expect(toggle.getAttribute('aria-expanded')).toBe('false')
    expect(requests.some(u => u.includes('/targeting/candidates') || u.includes('include=destinations') || u.includes('/targeting?'))).toBe(false)

    await act(async () => toggle.click())
    const picker = await vi.waitFor(async () => {
      await act(async () => {})
      const select = host.querySelector<HTMLSelectElement>('select[aria-label="Cluster to explain"]')
      expect([...select?.options ?? []].map(option => option.text)).toEqual(['Choose a cluster', 'fleet/spoke-b'])
      return select!
    })
    expect(requests.some(u => u.includes('/targeting/candidates'))).toBe(true)
    expect(requests.some(u => u.includes('include=destinations'))).toBe(false)
    expect(requests.some(u => u.includes('/targeting?'))).toBe(false)

    await act(async () => {
      picker.value = 'sveltos/fleet/spoke-b'
      picker.dispatchEvent(new Event('change', { bubbles: true }))
    })
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('ClusterSet tier-1 did not select this cluster')
    })
    expect(requests.some(u => u.includes('/targeting?target=sveltos%2Ffleet%2Fspoke-b'))).toBe(true)
    expect(host.textContent).toContain('Sveltos’ status No target recorded')
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
  }

  // 2. Older Radar without features.sveltos: shows upgrade note and sends zero Sveltos requests.
  requests.length = 0
  const olderClient = createTestClient(false)
  const olderHost = document.createElement('div')
  document.body.append(olderHost)
  const olderRoot = createRoot(olderHost)
  try {
    await act(async () => olderRoot.render(
      <MemoryRouter initialEntries={[`/gitops/detail/clusterprofiles/_/tier1-observability?apiGroup=${group}`]}>
        <QueryClientProvider client={olderClient}>
          <GitOpsView namespaces={[]} onOpenResource={vi.fn()} />
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(olderHost.textContent).toContain('Sveltos views need a newer Radar')
    })
    expect(requests.some(u => u.includes('/sveltos/'))).toBe(false)
  } finally {
    await act(async () => olderRoot.unmount())
    olderHost.remove()
    olderClient.clear()
    vi.unstubAllGlobals()
  }
})

it('opens Resume with the live profile after a no-op Pause', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const initialDetail: SveltosProfileDetail = makeDetail({
    name: 'platform',
    uid: 'noop-uid',
    resourceVersion: '7',
    syncMode: 'Continuous',
    pauseAnnotationPresent: false,
    paused: false,
    pauseState: 'active',
    reconciliationLabel: undefined,
    relationships: {},
  })
  const freshDetail: SveltosProfileDetail = makeDetail({
    name: 'platform',
    uid: 'noop-uid',
    resourceVersion: '8',
    syncMode: 'OneTime',
    annotations: { [SVELTOS_PAUSE_ANNOTATION]: 'true' },
    pauseAnnotationPresent: true,
    paused: true,
    pauseState: 'paused',
    reconciliationLabel: 'Paused',
    suspensionReason: 'ClusterProfile is paused',
    relationships: {},
  })

  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), 'http://radar.example')
    if (url.pathname === '/api/sveltos/profiles/clusterprofiles/_/platform') {
      return Response.json(url.searchParams.get('refresh') === '1' ? freshDetail : initialDetail)
    }
    if (url.pathname === '/api/gitops/capabilities/clusterprofiles/_/platform') {
      return Response.json({ actions: { pause: { allowed: true }, resume: { allowed: true } } })
    }
    if (url.pathname === '/api/gitops/write-evidence') {
      return Response.json({
        uid: 'noop-uid',
        resourceVersion: '7',
        paths: [],
        manager: { state: 'none', direct: { object: { group, kind: 'ClusterProfile', namespace: '', name: 'platform' } } },
      })
    }
    if (url.pathname === '/api/sveltos/profiles/clusterprofiles/_/platform/pause' && init?.method === 'POST') {
      // Another actor already paused the profile and changed syncMode to OneTime at version 8.
      return Response.json({
        outcome: 'already_in_desired_state',
        pauseAnnotationPresent: true,
        pauseState: 'paused',
      })
    }
    return Response.json({ error: 'Unexpected request' }, { status: 404 })
  }))

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['capabilities'], {
    features: { sveltos: true, gitopsWriteEvidence: true },
  })
  client.setQueryData(['version-check', '/api'], { currentVersion: 'dev' })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  const button = (container: ParentNode, text: string) =>
    [...container.querySelectorAll('button')].find(el => el.textContent === text)

  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={[`/gitops/detail/clusterprofiles/_/platform?apiGroup=${group}`]}>
        <QueryClientProvider client={client}>
          <GitOpsView namespaces={[]} onOpenResource={vi.fn()} />
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(button(host, 'Pause')).toBeDefined()
    })
    await act(async () => button(host, 'Pause')!.click())
    const dialog = document.querySelector('[role="dialog"]')!
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(button(dialog, 'Pause profile')?.disabled).toBe(false)
    })
    await act(async () => button(dialog, 'Pause profile')!.click())

    await vi.waitFor(async () => {
      await act(async () => {})
      expect(document.querySelector('[role="dialog"]')).toBeNull()
      expect(button(host, 'Resume')?.disabled).toBe(false)
    })
    await act(async () => button(host, 'Resume')!.click())
    const resumeDialog = document.querySelector('[role="dialog"]')!
    expect(resumeDialog.textContent).toContain('OneTime skips updates to existing matching targets')
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
    vi.unstubAllGlobals()
  }
})

it('candidate filter input stays mounted and keeps focus across consecutive uncached keystrokes', async () => {
  const detail = makeDetail()
  const initialCandidates = {
    ...detail,
    explainCandidates: { items: Array.from({ length: 50 }, (_, i) => ({
      ...targetRef,
      name: `spoke-${String(i).padStart(2, '0')}`,
    })), total: 60 },
    coverage: {
      ...detail.coverage,
      sveltosclusters: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
    },
  }

  const pendingResolvers = new Map<string, (resp: Response) => void>()
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://radar.example')
    if (url.pathname.endsWith('/targeting/candidates')) {
      const q = url.searchParams.get('q') ?? ''
      if (!q) return Response.json({ ...initialCandidates.explainCandidates, coverage: initialCandidates.coverage })
      return new Promise<Response>(resolve => {
        pendingResolvers.set(q, resolve)
      })
    }
    return Response.json(detail)
  }))

  const client = createTestClient(true)
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={[`/gitops/detail/clusterprofiles/_/tier1-observability?apiGroup=${group}`]}>
        <QueryClientProvider client={client}>
          <GitOpsView namespaces={[]} onOpenResource={vi.fn()} />
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    const toggle = await vi.waitFor(async () => {
      await act(async () => {})
      const btn = [...host.querySelectorAll('button')].find(el => el.textContent === 'Explain targeting')
      expect(btn).toBeDefined()
      return btn!
    })
    await act(async () => toggle.click())

    const input = await vi.waitFor(async () => {
      await act(async () => {})
      const el = host.querySelector<HTMLInputElement>('input[aria-label="Filter cluster registrations"]')
      expect(el).not.toBeNull()
      return el!
    })

    await act(async () => {
      input.focus()
    })
    expect(document.activeElement).toBe(input)

    const setInputValue = (value: string) => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(input, value)
      input.dispatchEvent(new Event('input', { bubbles: true }))
    }

    // Type first character while request is in flight: same DOM element stays focused.
    await act(async () => setInputValue('w'))
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(pendingResolvers.has('w')).toBe(true)
    })
    expect(host.querySelector('input[aria-label="Filter cluster registrations"]')).toBe(input)
    expect(document.activeElement).toBe(input)

    // Type second character before/during fetch: still the same focused input element.
    await act(async () => setInputValue('we'))
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(pendingResolvers.has('we')).toBe(true)
    })
    expect(host.querySelector('input[aria-label="Filter cluster registrations"]')).toBe(input)
    expect(document.activeElement).toBe(input)

    // Resolve the second search and verify options update while focus stays on the same input.
    await act(async () => {
      pendingResolvers.get('we')?.(Response.json({
        ...initialCandidates,
        items: [{ ...targetRef, name: 'west-99' }], total: 1,
      }))
    })
    await vi.waitFor(async () => {
      await act(async () => {})
      const select = host.querySelector<HTMLSelectElement>('select[aria-label="Cluster to explain"]')
      expect([...select?.options ?? []].map(o => o.text)).toContain('fleet/west-99')
    })
    expect(host.querySelector('input[aria-label="Filter cluster registrations"]')).toBe(input)
    expect(document.activeElement).toBe(input)
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
    vi.unstubAllGlobals()
  }
})

it('closes open confirmation on endpoint or profile navigation and blocks a recreated profile', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  vi.stubGlobal('fetch', vi.fn(async () => Response.json({
    uid: 'uid-a',
    resourceVersion: '7',
    paths: [],
    manager: { state: 'none', direct: { object: { group, kind: 'ClusterProfile', namespace: '', name: 'platform' } } },
  })))

  const client = createTestClient(true)
  const profileA = makeDetail({ uid: 'uid-a', resourceVersion: '7', relationships: {} })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  const button = (container: ParentNode, text: string) =>
    [...container.querySelectorAll('button')].find(el => el.textContent === text)

  try {
    // 1. Explicit apiBase prop change closes open dialog.
    await act(async () => root.render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <SveltosProfilePause profile={profileA} apiBase="/c/cluster-a/api" />
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    await act(async () => button(host, 'Pause')!.click())
    expect(document.querySelector('[role="dialog"]')).toBeTruthy()

    await act(async () => root.render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <SveltosProfilePause profile={profileA} apiBase="/c/cluster-b/api" />
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    expect(document.querySelector('[role="dialog"]')).toBeNull()

    // 2. Global setApiBase change closes open dialog.
    await act(async () => root.render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <SveltosProfilePause profile={profileA} />
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    await act(async () => button(host, 'Pause')!.click())
    expect(document.querySelector('[role="dialog"]')).toBeTruthy()
    await act(async () => { setApiBase('/c/cluster-c/api') })
    expect(document.querySelector('[role="dialog"]')).toBeNull()

    // 3. The same profile name with a replacement UID requires a fresh review.
    await act(async () => button(host, 'Pause')!.click())
    expect(document.querySelector('[role="dialog"]')).toBeTruthy()
    await act(async () => root.render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <SveltosProfilePause profile={{ ...profileA, uid: 'uid-b' }} />
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    const dialog = document.querySelector('[role="dialog"]')!
    expect(dialog.textContent).toContain('This profile was recreated. Close this dialog and review the profile again.')
    expect(button(dialog, 'Pause profile')?.disabled).toBe(true)
    await act(async () => root.render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <SveltosProfilePause profile={{ ...profileA, name: 'other-profile', uid: 'uid-b' }} />
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    expect(document.querySelector('[role="dialog"]')).toBeNull()
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
    vi.unstubAllGlobals()
  }
})

it('offers Reload when the post-pause read fails and restores target paging', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const pageZeroTarget = makeTarget('spoke-a', 'failed')
  const pageOneTarget = makeTarget('spoke-b', 'delivered')
  let serverRV = '7'
  let failPostWriteRefresh = false

  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), 'http://radar.example')
    if (url.pathname === '/api/sveltos/profiles/clusterprofiles/_/paging-lag') {
      const state = url.searchParams.get('state')
      const cursor = url.searchParams.get('cursor')
      if (failPostWriteRefresh && url.searchParams.get('refresh') === '1') {
        failPostWriteRefresh = false
        return Response.json({ error: 'fresh read timed out' }, { status: 503 })
      }
      const items = state === 'failed'
        ? [pageZeroTarget]
        : !cursor
          ? [pageZeroTarget]
          : [pageOneTarget]
      const hasMore = !state && !cursor
      return Response.json(makeDetail({
        name: 'paging-lag',
        uid: 'paging-lag-uid',
        resourceVersion: serverRV,
        pauseAnnotationPresent: serverRV === '8',
        paused: serverRV === '8',
        pauseState: serverRV === '8' ? 'pause_requested' : 'active',
        reconciliationLabel: serverRV === '8' ? 'Pause requested' : undefined,
        delivery: {
          scope: 'all',
          bucket: 'failed',
          state: 'failed',
          badgeLabel: 'Failed',
          badgeSeverity: 'error',
          breakdown: '11/12 delivered · 1 failed',
          certainty: 'exact',
          counts: { total: 12, failed: 1, delivered: 11 },
        },
        stateCounts: {  failed: 1, delivered: 11, },
        targets: {
          items,
          total: state === 'failed' ? 1 : 2,
          nextCursor: hasMore ? 'cursor-page-2' : undefined,
        },
        relationships: {},
      }))
    }
    if (url.pathname === '/api/gitops/capabilities/clusterprofiles/_/paging-lag') {
      return Response.json({ actions: { pause: { allowed: true }, resume: { allowed: true } } })
    }
    if (url.pathname === '/api/gitops/write-evidence') {
      return Response.json({
        uid: 'paging-lag-uid',
        resourceVersion: serverRV,
        paths: [],
        manager: { state: 'none', direct: { object: { group, kind: 'ClusterProfile', namespace: '', name: 'paging-lag' } } },
      })
    }
    if (url.pathname === '/api/sveltos/profiles/clusterprofiles/_/paging-lag/pause' && init?.method === 'POST') {
      serverRV = '8'
      return Response.json({
        outcome: 'applied',
        pauseAnnotationPresent: true,
        pauseState: 'pause_requested',
      })
    }
    return Response.json({ error: 'Unexpected request' }, { status: 404 })
  }))

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['capabilities'], {
    features: { sveltos: true, gitopsWriteEvidence: true },
  })
  client.setQueryData(['version-check', '/api'], { currentVersion: 'dev' })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  const button = (container: ParentNode, text: string) =>
    [...container.querySelectorAll('button')].find(el => el.textContent === text)

  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={[`/gitops/detail/clusterprofiles/_/paging-lag?apiGroup=${group}`]}>
        <QueryClientProvider client={client}>
          <GitOpsView namespaces={[]} onOpenResource={vi.fn()} />
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('fleet/spoke-a')
      expect(button(host, 'Pause')).toBeDefined()
    })

    // Pause fails its post-write refresh once -> surfaces notice + Reload button, then Reload recovers.
    failPostWriteRefresh = true
    await act(async () => button(host, 'Pause')!.click())
    const dialog = document.querySelector('[role="dialog"]')!
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(button(dialog, 'Pause profile')?.disabled).toBe(false)
    })
    await act(async () => button(dialog, 'Pause profile')!.click())
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('fresh read timed out')
      expect(button(host, 'Reload')).toBeDefined()
    })

    await act(async () => button(host, 'Reload')!.click())
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(button(host, 'Resume')).toBeDefined()
      expect(host.querySelector('h1')?.closest('.border-b')?.textContent).toContain('Pause requested')
      expect(host.textContent).not.toContain('fresh read timed out')
    })

    const loadMoreBtn = [...host.querySelectorAll('button')].find(el => el.textContent?.includes('Show 1 more'))!
    await act(async () => loadMoreBtn.click())
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('fleet/spoke-b')
    })
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
    vi.unstubAllGlobals()
  }
})

it('sends the reviewed UID and open-time connection ID when context switches behind the same URL', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  observeConnectionStatus({ connectionId: 'conn-1' }, '/api')
  let pausePostHeaders: Headers | undefined
  let pausePostBody: unknown
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const { pathname } = new URL(String(input), 'http://radar.example')
    if (pathname === '/api/gitops/write-evidence') {
      return Response.json({
        uid: 'uid-cluster-1',
        resourceVersion: '7',
        paths: [],
        manager: { state: 'none', direct: { object: { group, kind: 'ClusterProfile', namespace: '', name: 'platform' } } },
      })
    }
    if (pathname === '/api/sveltos/profiles/clusterprofiles/_/platform/pause' && init?.method === 'POST') {
      pausePostHeaders = new Headers(init.headers)
      pausePostBody = JSON.parse(String(init.body))
      return Response.json({ error: 'context_changed' }, { status: 409 })
    }
    return Response.json({ error: `Unexpected request: ${pathname}` }, { status: 404 })
  }))

  const client = createTestClient(true)
  client.setQueryData(['capabilities'], {
    features: { sveltos: true, gitopsWriteEvidence: true },
  })
  const profile = makeDetail({ uid: 'uid-cluster-1', resourceVersion: '7', relationships: {} })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  const button = (container: ParentNode, text: string) =>
    [...container.querySelectorAll('button')].find(el => el.textContent === text)

  try {
    await act(async () => root.render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <SveltosProfilePause profile={profile} />
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    await act(async () => button(host, 'Pause')!.click())
    const dialog = document.querySelector('[role="dialog"]')!
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(button(dialog, 'Pause profile')?.disabled).toBe(false)
    })

    // Context switches behind the same /api URL while the confirmation dialog stays open.
    await act(async () => { observeConnectionStatus({ connectionId: 'conn-2' }, '/api') })
    await act(async () => button(dialog, 'Pause profile')!.click())

    await vi.waitFor(async () => {
      await act(async () => {})
      expect(pausePostBody).toEqual({ uid: 'uid-cluster-1' })
    })
    expect(pausePostHeaders?.get(CONNECTION_HEADER)).toBe('conn-1')
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
    vi.unstubAllGlobals()
  }
})

it('disables Pause with the shared permission disclosure when capabilities preflight denies patch', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const detail = makeDetail({ uid: 'uid-ro', resourceVersion: '7' })
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const { pathname } = new URL(String(input), 'http://radar.example')
    if (pathname === '/api/sveltos/profiles/clusterprofiles/_/platform') {
      return Response.json(detail)
    }
    if (pathname === '/api/gitops/capabilities/clusterprofiles/_/platform') {
      return Response.json({
        actions: {
          pause: {
            allowed: false,
            denied: [{ verb: 'patch', group, resource: 'clusterprofiles', kind: 'ClusterProfile', namespace: '', name: 'platform' }],
          },
          resume: {
            allowed: false,
            denied: [{ verb: 'patch', group, resource: 'clusterprofiles', kind: 'ClusterProfile', namespace: '', name: 'platform' }],
          },
        },
      })
    }
    return Response.json({ error: `Unexpected request: ${pathname}` }, { status: 404 })
  }))

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['capabilities'], {
    features: { sveltos: true, gitopsActionCapabilities: true },
  })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  const button = (container: ParentNode, text: string) =>
    [...container.querySelectorAll('button')].find(el => el.textContent === text)

  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={[`/gitops/detail/clusterprofiles/_/platform?apiGroup=${group}`]}>
        <QueryClientProvider client={client}>
          <GitOpsView namespaces={[]} onOpenResource={vi.fn()} />
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(button(host, 'Pause')?.getAttribute('aria-disabled')).toBe('true')
      expect(button(host, 'Pause')?.getAttribute('aria-label')).toBe('Pause (read-only)')
      expect(button(host, 'Pause')?.classList.contains('text-theme-text-tertiary')).toBe(true)
      expect(button(host, 'Pause')?.querySelector('.lucide-lock')).not.toBeNull()
    })
    const pause = button(host, 'Pause')!
    vi.spyOn(pause, 'getBoundingClientRect').mockReturnValue(new DOMRect(700, 80, 60, 24))
    await act(async () => pause.click())
    expect(document.querySelector('[role="dialog"]')).toBeNull()

    const popoverId = button(host, 'Pause')?.getAttribute('popovertarget')
    const permissions = popoverId && document.getElementById(popoverId)
    expect(permissions).toBeTruthy()
    expect(permissions && permissions.getAttribute('popover')).toBe('auto')
    expect(permissions && permissions.style.top).toBe('112px')
    expect(permissions && permissions.style.left).toBe('248px')
    expect(permissions && permissions.textContent).toContain('Kubernetes denied permission to patch Sveltos ClusterProfile platform.')
    expect(permissions && permissions.textContent).toContain('ClusterRoleBinding')
    expect(permissions && permissions.textContent).toContain('clusterprofiles.config.projectsveltos.io')
    expect(permissions && permissions.querySelector('a')?.textContent).toBe('Action permissions')
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
    vi.unstubAllGlobals()
  }
})

it('keeps ownership unknown and requires acknowledgement when detail has no relationships and live write evidence fails', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const requestedUrls: string[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const { pathname } = new URL(String(input), 'http://radar.example')
    requestedUrls.push(`${init?.method ?? 'GET'} ${pathname}`)
    if (pathname === '/api/gitops/write-evidence') {
      return Response.json({ error: 'write evidence temporarily unavailable' }, { status: 503 })
    }
    return Response.json({ error: 'Unexpected request' }, { status: 404 })
  }))

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['capabilities'], {
    features: { sveltos: true, gitopsWriteEvidence: true },
  })
  client.setQueryData(['version-check', '/api'], { currentVersion: 'dev' })
  const profile = makeDetail({
    uid: 'unknown-rel-uid',
    resourceVersion: '7',
    relationships: undefined,
  })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  const button = (container: ParentNode, text: string) =>
    [...container.querySelectorAll('button')].find(el => el.textContent === text)

  try {
    await act(async () => root.render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <SveltosProfilePause profile={profile} />
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    await act(async () => button(host, 'Pause')!.click())
    const dialog = document.querySelector('[role="dialog"]')!
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(dialog.textContent).toContain("couldn't check")
      expect(button(dialog, 'Pause profile')?.disabled).toBe(true)
    })
    // Must not fall back to a browser-side raw Profile GET.
    expect(requestedUrls.filter(u => u.includes('/api/resources/'))).toEqual([])
    const checkbox = dialog.querySelector<HTMLInputElement>('input[type="checkbox"]')!
    expect(checkbox).toBeTruthy()
    await act(async () => checkbox.click())
    expect(button(dialog, 'Pause profile')?.disabled).toBe(false)
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
    vi.unstubAllGlobals()
  }
})

it('routes all SveltosProfilePause reads and writes to an explicit apiBase with isolated headers, no global probes, and unmount-safe onWritten', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const hubBase = 'https://hub.example/c/mgmt-1/api'
  // Global base has a connection ID that explicit-base requests must never inherit.
  observeConnectionStatus({ connectionId: 'global-conn' }, '/api')

  const recorded: Array<{ method: string; url: string; connection: string | null; body?: unknown }> = []
  let releaseSecondPause!: () => void
  let holdSecondPause = false
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    const method = init?.method ?? 'GET'
    const headers = new Headers(init?.headers)
    recorded.push({
      method,
      url,
      connection: headers.get(CONNECTION_HEADER),
      body: init?.body ? JSON.parse(String(init.body)) : undefined,
    })
    if (url === `${hubBase}/resources/deployments/fleet/parent-dep?group=apps`) {
      return Response.json({
        resource: { metadata: { namespace: 'fleet', name: 'parent-dep' } },
        relationships: {
          managedBy: [{ kind: 'Kustomization', group: 'kustomize.toolkit.fluxcd.io', namespace: 'flux-system', name: 'platform-addons' }],
        },
      })
    }
    if (url === `${hubBase}/resources/kustomizations/flux-system/platform-addons?group=kustomize.toolkit.fluxcd.io`) {
      return Response.json({
        resource: {
          metadata: { namespace: 'flux-system', name: 'platform-addons' },
          spec: { suspend: true },
        },
        relationships: {},
      })
    }
    if (url === `${hubBase}/gitops/write-evidence`) {
      return Response.json({
        uid: 'hub-uid',
        resourceVersion: '7',
        paths: [],
        manager: { state: 'none', direct: { object: { group, kind: 'Profile', namespace: 'fleet', name: 'team-a' } } },
      })
    }
    if (url === `${hubBase}/sveltos/profiles/profiles/fleet/team-a/pause` && method === 'POST') {
      if (holdSecondPause) {
        await new Promise<void>(resolve => { releaseSecondPause = resolve })
      }
      return Response.json({ outcome: 'applied', pauseAnnotationPresent: true, pauseState: 'paused' })
    }
    return Response.json({ error: `Unexpected request: ${url}` }, { status: 404 })
  }))

  // Fresh QueryClient with NO pre-seeded capabilities/version-check caches: explicit apiBase must not probe global endpoints.
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const invalidateSpy = vi.spyOn(client, 'invalidateQueries')
  const onWritten = vi.fn()
  const profile = makeDetail({
    kind: 'Profile',
    namespace: 'fleet',
    name: 'team-a',
    uid: 'hub-uid',
    resourceVersion: '7',
    relationships: {
      owner: { kind: 'Deployment', group: 'apps', namespace: 'fleet', name: 'parent-dep' },
    },
  })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  const button = (container: ParentNode, text: string) =>
    [...container.querySelectorAll('button')].find(el => el.textContent === text)

  try {
    expect(getApiBase()).toBe('/api')
    await act(async () => root.render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <SveltosProfilePause profile={profile} apiBase={hubBase} onWritten={onWritten} />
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
      expect(onWritten).toHaveBeenCalledWith({ outcome: 'applied', pauseAnnotationPresent: true, pauseState: 'paused' })
    })
    expect(recorded.map(r => `${r.method} ${r.url}`)).toEqual(expect.arrayContaining([
      `GET ${hubBase}/resources/deployments/fleet/parent-dep?group=apps`,
      `GET ${hubBase}/resources/kustomizations/flux-system/platform-addons?group=kustomize.toolkit.fluxcd.io`,
      `POST ${hubBase}/gitops/write-evidence`,
      `POST ${hubBase}/sveltos/profiles/profiles/fleet/team-a/pause`,
    ]))
    // Zero global capability/version probes and zero inherited global connection headers.
    expect(recorded.every(r => r.url.startsWith(hubBase))).toBe(true)
    expect(recorded.every(r => r.connection === null)).toBe(true)
    expect(recorded.find(r => r.url.endsWith('/pause'))?.body).toEqual({ uid: 'hub-uid' })
    expect(getApiBase()).toBe('/api')
    expect(invalidateSpy.mock.calls.every(call => call[0]?.queryKey?.[0] !== 'fleet')).toBe(true)

    // Now observe a connection ID specifically for hubBase, start a write, and unmount before completion.
    recorded.length = 0
    onWritten.mockClear()
    client.clear()
    observeConnectionStatus({ connectionId: 'hub-conn' }, hubBase)
    holdSecondPause = true
    await act(async () => root.render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <SveltosProfilePause profile={profile} apiBase={hubBase} onWritten={onWritten} />
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    await act(async () => button(host, 'Pause')!.click())
    const secondDialog = document.querySelector('[role="dialog"]')!
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(button(secondDialog, 'Pause profile')?.disabled).toBe(false)
    })
    await act(async () => button(secondDialog, 'Pause profile')!.click())
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(recorded.some(r => r.url.endsWith('/pause'))).toBe(true)
    })
    // Unmount before the pause POST completes: onWritten must still fire when the write succeeds.
    await act(async () => root.unmount())
    releaseSecondPause()
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(onWritten).toHaveBeenCalledWith({ outcome: 'applied', pauseAnnotationPresent: true, pauseState: 'paused' })
    })
    expect(recorded.every(r => r.url.startsWith(hubBase) && r.connection === 'hub-conn')).toBe(true)
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
    vi.unstubAllGlobals()
  }
})

it('lets a host open the GitOps owner named in the pause confirmation through its own routes', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const hubBase = 'https://hub.example/c/mgmt-1/api'
  const manager = { group: 'kustomize.toolkit.fluxcd.io', kind: 'Kustomization', namespace: 'flux-system', name: 'platform-addons' }
  const pausePath = `metadata.annotations["${SVELTOS_PAUSE_ANNOTATION}"]`
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = String(input)
    if (url === `${hubBase}/gitops/write-evidence`) {
      const object = { group: SVELTOS_CONFIG_GROUP, kind: 'Profile', namespace: 'fleet', name: 'team-a' }
      return Response.json({
        uid: 'hub-uid',
        resourceVersion: '7',
        paths: [{ path: pausePath, lastApplied: 'present', ownedBy: [], ownedByGitOps: false }],
        policy: { tool: 'fluxcd', auto: true, selfHeal: true, suspended: false, prune: false },
        manager: { state: 'agree', lead: manager, direct: { object, recorders: [manager], claims: [{ manager, source: 'flux-origin-label', check: 'recorded' }] } },
      })
    }
    return Response.json({ error: `Unexpected request: ${url}` }, { status: 404 })
  }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const onOpenOwner = vi.fn()
  const profile = makeDetail({ kind: 'Profile', namespace: 'fleet', name: 'team-a', uid: 'hub-uid', resourceVersion: '7' })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  const button = (container: ParentNode, text: string) =>
    [...container.querySelectorAll('button')].find(el => el.textContent?.includes(text))
  let rendered = ''
  function Navigated() {
    rendered = 'navigated'
    return null
  }
  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={['/start']}>
        <QueryClientProvider client={client}>
          <Routes>
            <Route path="/start" element={<SveltosProfilePause profile={profile} apiBase={hubBase} onOpenOwner={onOpenOwner} />} />
            <Route path="*" element={<Navigated />} />
          </Routes>
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    await act(async () => button(host, 'Pause')!.click())
    const dialog = document.querySelector('[role="dialog"]')!
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(button(dialog, 'View Flux Kustomization')).toBeDefined()
    })
    await act(async () => button(dialog, 'View Flux Kustomization')!.click())
    expect(onOpenOwner).toHaveBeenCalledWith(expect.objectContaining({ kind: 'kustomizations', namespace: 'flux-system', name: 'platform-addons' }))
    expect(rendered).toBe('')
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
    vi.unstubAllGlobals()
  }
})

it('renders persistent Rollout delayed banner with clickable cluster pin, Open ClusterSummary, Open resource, and zero-target empty state', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const spokeB = { group: clusterGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' }
  const detail = makeDetail({
    name: 'canary-config',
    syncMode: 'ContinuousWithDriftDetection',
    maxUpdate: '1',
    tier: 100,
    delivery: {
      scope: 'all',
      bucket: 'failed',
      state: 'failed',
      badgeLabel: 'Failed',
      badgeSeverity: 'error',
      breakdown: '0/2 delivered · 1 failed · 1 waiting for rollout',
      certainty: 'exact',
      counts: { total: 2, failed: 1, waiting: 1 },
      driftTargets: 1,
      rolloutHaltedBy: [targetRef],
    },
    stateCounts: {  failed: 1, waiting: 1, },
    targets: {
      items: [
        {
          ref: targetRef,
          state: 'failed',
          reason: "health check 'canary-ready' failed",
          summaryRef: { group, kind: 'ClusterSummary', namespace: 'fleet', name: 'canary-config-sveltos-spoke-a' },
          features: [{ featureID: 'Resources', status: 'Failed · retrying', failing: true, failureMessage: "health check 'canary-ready' failed" }],
        },
        {
          ref: spokeB,
          state: 'waiting',
          rolloutPosition: 'waiting',
          reason: 'Waiting for a rollout slot',
          features: [],
        },
      ],
      total: 2,
    },
  })

  vi.stubGlobal('fetch', vi.fn(async () => Response.json(detail)))
  const client = createTestClient(true)
  const onOpenResource = vi.fn()
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)

  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={[`/gitops/detail/clusterprofiles/_/canary-config?apiGroup=${group}`]}>
        <QueryClientProvider client={client}>
          <GitOpsView namespaces={[]} onOpenResource={onOpenResource} />
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('Rollout delayed')
    })
    expect(host.querySelector('h1')?.closest('.border-b')?.textContent).toContain('1 drifted')
    expect(host.textContent).toContain('Updates are failing on fleet/spoke-a. 1 cluster is waiting for a rollout slot.')

    // Switching to Config keeps the Rollout delayed banner visible.
    const configBtn = [...host.querySelectorAll('button')].find(el => el.textContent === 'Config')!
    await act(async () => configBtn.click())
    expect(host.textContent).toContain('Continuous, with drift detection')
    expect(host.textContent).toContain('Rollout delayed')

    // Clicking the named cluster in the banner returns to Clusters and pins that target.
    const clusterPinBtn = [...host.querySelectorAll('button')].find(el => el.textContent === 'fleet/spoke-a')!
    await act(async () => clusterPinBtn.click())
    expect(host.querySelector('[role="tablist"][aria-label="Profile view"] [role="tab"][aria-selected="true"]')?.textContent).toContain('Clusters')

    // Open ClusterSummary action opens the target's ClusterSummary resource.
    const openSummaryBtn = [...host.querySelectorAll('button')].find(el => el.textContent === 'Open ClusterSummary')!
    await act(async () => openSummaryBtn.click())
    expect(onOpenResource).toHaveBeenCalledWith(expect.objectContaining({
      kind: 'clustersummaries',
      group,
      namespace: 'fleet',
      name: 'canary-config-sveltos-spoke-a',
    }))

    // Open resource in header opens the ClusterProfile itself.
    const openResBtn = [...host.querySelectorAll('button')].find(el => el.textContent === 'Open resource')!
    await act(async () => openResBtn.click())
    expect(onOpenResource).toHaveBeenCalledWith(expect.objectContaining({
      kind: 'clusterprofiles',
      group,
      namespace: '',
      name: 'canary-config',
    }))
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
    vi.unstubAllGlobals()
  }

  // Zero-target profile leads with "No cluster matches this profile" and Explain targeting action.
  const emptyClient = createTestClient(true)
  seedProfileDetail(
    emptyClient,
    ['sveltos', 'profile', '/api', 'clusterprofiles', '', 'prod-only', '', '', 50, '', ''],
    makeDetail({
      name: 'prod-only',
      delivery: {
        scope: 'all',
        bucket: 'no_targets',
        badgeLabel: 'No targets',
        badgeSeverity: 'neutral',
        breakdown: 'No matching clusters',
        certainty: 'exact',
        counts: { total: 0 },
      },
      stateCounts: { },
      targets: {
        items: [],
        total: 0,
      },
    }),
  )
  const emptyMarkup = renderToStaticMarkup(
    <MemoryRouter initialEntries={[`/gitops/detail/clusterprofiles/_/prod-only?apiGroup=${group}`]}>
      <QueryClientProvider client={emptyClient}>
        <GitOpsView namespaces={[]} onOpenResource={vi.fn()} />
      </QueryClientProvider>
    </MemoryRouter>,
  )
  expect(emptyMarkup).toContain('No cluster matches this profile')
  expect(emptyMarkup).toContain('Explain targeting')
  emptyClient.clear()
})

it('truncates long multi-line Rollout delayed causes, omits tab-bar summary and tile Last applied, and formats templated chart versions', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const spokeB = { group: clusterGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' }
  const longFirstLine = `health check 'canary-ready' failed for Deployment apps/canary: ${'pod readiness probe timed out on endpoint /healthz; '.repeat(4)}`
  const fullReason = `${longFirstLine}\nsecond line with full diagnostics`
  const templateVersion = '{{ if eq .Cluster.metadata.labels.tier "1" }}6.17.0{{ else }}6.16.0{{ end }}'
  const detail = makeDetail({
    name: 'templated-canary',
    syncMode: 'Continuous',
    delivery: {
      scope: 'all',
      bucket: 'failed',
      state: 'failed',
      badgeLabel: 'Failed',
      badgeSeverity: 'error',
      breakdown: '0/2 delivered · 1 failed · 1 waiting for rollout',
      certainty: 'exact',
      counts: { total: 2, failed: 1, waiting: 1 },
      rolloutHaltedBy: [targetRef],
      lastAppliedTime: '2026-12-06T11:00:00Z',
    },
    stateCounts: {  failed: 1, waiting: 1, },
    source: { repositoryURL: 'https://stefanprodan.github.io/podinfo', chartName: 'podinfo/podinfo', chartVersion: 'version set per cluster' },
    specSummary: {
      helmCharts: { items: [{
        repositoryName: 'podinfo',
        chartName: 'podinfo/podinfo',
        chartVersion: templateVersion,
        releaseNamespace: 'podinfo',
        releaseName: 'podinfo',
      }], total: 1 },
    },
    targets: {
      items: [
        {
          ref: targetRef,
          state: 'failed',
          reason: fullReason,
          summaryRef: { group, kind: 'ClusterSummary', namespace: 'fleet', name: 'templated-canary-spoke-a' },
          features: [{ featureID: 'Helm', status: 'Failed', failing: true, failureMessage: fullReason }],
        },
        {
          ref: spokeB,
          state: 'waiting',
          rolloutPosition: 'waiting',
          reason: 'Waiting for a rollout slot',
          features: [],
        },
      ],
      total: 2,
    },
  })

  vi.stubGlobal('fetch', vi.fn(async () => Response.json(detail)))
  const client = createTestClient(true)
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)

  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={[`/gitops/detail/clusterprofiles/_/templated-canary?apiGroup=${group}`]}>
        <QueryClientProvider client={client}>
          <GitOpsView namespaces={[]} onOpenResource={vi.fn()} />
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('Rollout delayed')
    })

    // Rollout delayed banner uses concise summary with clickable cluster link and no raw error text
    const clusterPinBtn = [...host.querySelectorAll('button')].find(el => el.textContent === 'fleet/spoke-a')!
    expect(clusterPinBtn).toBeDefined()
    const bannerText = clusterPinBtn.closest('span')!.textContent!
    expect(bannerText).toBe('Updates are failing on fleet/spoke-a. 1 cluster is waiting for a rollout slot.')

    // Item 2: Tab bar has no duplicate delivery summary text on the right
    const tabBarRow = host.querySelector('[aria-label="Profile view"]')!.parentElement!
    expect(tabBarRow.textContent).not.toContain('0/2 delivered')

    expect(host.querySelector('h1')?.closest('.border-b')?.textContent).toContain('Last applied')
    const lastAppliedMatches = host.textContent!.match(/Last applied/g) ?? []
    expect(lastAppliedMatches).toHaveLength(1)

    // Item 10: Header Deploys fact, Deploys tile, and Config tab show "version set per cluster" instead of raw template
    expect(host.querySelector('h1')?.closest('.border-b')?.textContent).toContain('version set per cluster')
    expect(host.textContent).not.toContain('{{')
    const configBtn = [...host.querySelectorAll('button')].find(el => el.textContent === 'Config')!
    await act(async () => configBtn.click())
    const chartRow = [...host.querySelectorAll<HTMLTableRowElement>('tbody tr')].find(row => row.cells[0]?.textContent?.trim() === 'podinfo/podinfo')!
    expect(chartRow.cells[1]?.textContent?.trim()).toBe('version set per cluster')
    expect(host.textContent).not.toContain('{{')
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
    vi.unstubAllGlobals()
  }
})

it('honors unknown and partial delivery counts in profile tiles without printing 0/N or 0 issues, and preserves namespaces on GitOps breadcrumb', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const unknownDetail = makeDetail({
    name: 'unreadable-profile',
    syncMode: 'Continuous',
    partial: true,
    delivery: {
      scope: 'all',
      bucket: 'unknown',
      state: 'unknown',
      badgeLabel: 'Unknown',
      badgeSeverity: 'neutral',
      breakdown: 'Delivery unknown · 2 unread',
      certainty: 'unknown',
      counts: { total: 2, unread: 2 },
    },
    stateCounts: {  unknown: 2 },
    targets: {
      items: [
        { ref: targetRef, state: 'unknown', features: [] },
        { ref: { group: clusterGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' }, state: 'unknown', features: [] },
      ],
      total: 2,
    },
  })
  const partialFailDetail = makeDetail({
    name: 'partial-fail-profile',
    syncMode: 'Continuous',
    partial: true,
    delivery: {
      scope: 'all',
      bucket: 'failed',
      state: 'failed',
      badgeLabel: 'Failed',
      badgeSeverity: 'error',
      breakdown: 'Delivery unknown · ≥1 failed · 1 unread',
      certainty: 'lower_bound',
      counts: { total: 2, failed: 1, unread: 1 },
    },
    stateCounts: {  failed: 1, unknown: 1, },
    targets: {
      items: [
        { ref: targetRef, state: 'failed', reason: 'chart missing', features: [] },
        { ref: { group: clusterGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' }, state: 'unknown', features: [] },
      ],
      total: 2,
    },
  })

  const client = createTestClient(true)
  seedProfileDetail(
    client,
    ['sveltos', 'profile', '/api', 'clusterprofiles', '', 'unreadable-profile', 'fleet', '', 50, '', ''],
    unknownDetail,
  )
  seedProfileDetail(
    client,
    ['sveltos', 'profile', '/api', 'clusterprofiles', '', 'partial-fail-profile', 'fleet', '', 50, '', ''],
    partialFailDetail,
  )

  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  let navigatedSearch = ''
  const CaptureGitOps = () => {
    navigatedSearch = useLocation().search
    return <p>GitOps root</p>
  }

  try {
    await act(async () => root.render(
      <MemoryRouter key="unknown" initialEntries={[`/gitops/detail/clusterprofiles/_/unreadable-profile?apiGroup=${group}&namespaces=fleet`]}>
        <QueryClientProvider client={client}>
          <Routes>
            <Route path="/gitops" element={<CaptureGitOps />} />
            <Route path="*" element={<GitOpsView namespaces={['fleet']} onOpenResource={vi.fn()} />} />
          </Routes>
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    expect(host.textContent).toContain('Delivery unknown')
    expect(host.textContent).not.toContain('0/2 delivered')
    expect(host.textContent).not.toContain('0 issues')

    // Partial failure keeps ≥ lower bound on both headline and failure chip
    await act(async () => root.render(
      <MemoryRouter key="partial-fail" initialEntries={[`/gitops/detail/clusterprofiles/_/partial-fail-profile?apiGroup=${group}&namespaces=fleet`]}>
        <QueryClientProvider client={client}>
          <Routes>
            <Route path="/gitops" element={<CaptureGitOps />} />
            <Route path="*" element={<GitOpsView namespaces={['fleet']} onOpenResource={vi.fn()} />} />
          </Routes>
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    expect(host.textContent).toContain('Delivery unknown')
    expect(host.textContent).toContain('Showing 2 of ≥2')
    expect(host.textContent).toContain('≥1 failed')
    expect(host.textContent).not.toContain('0/2 delivered')

    // Clicking the GitOps breadcrumb keeps ?namespaces=fleet
    const rootLink = [...host.querySelector('h1')!.closest('.border-b')!.querySelectorAll<HTMLButtonElement>('button')].find(el => el.textContent === 'GitOps')!
    expect(rootLink).toBeDefined()
    await act(async () => rootLink.click())
    expect(host.textContent).toContain('GitOps root')
    expect(navigatedSearch).toBe('?namespaces=fleet')
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
    vi.unstubAllGlobals()
  }
})

it('shows exact profile tile counts when every matched target was read despite envelope-wide partial coverage', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const scopedCompleteDetail = makeDetail({
    name: 'scoped-complete-profile',
    syncMode: 'Continuous',
    partial: true,
    delivery: {
      scope: 'all',
      bucket: 'failed',
      state: 'failed',
      badgeLabel: 'Failed',
      badgeSeverity: 'error',
      breakdown: '0/2 delivered · 1 failed · 1 in progress',
      certainty: 'exact',
      counts: { total: 2, failed: 1, provisioning: 1 },
    },
    stateCounts: {  failed: 1, provisioning: 1, },
    targets: {
      items: [
        { ref: targetRef, state: 'failed', reason: 'chart missing', features: [] },
        { ref: { group: clusterGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' }, state: 'provisioning', features: [] },
      ],
      total: 2,
    },
  })

  const client = createTestClient(true)
  seedProfileDetail(
    client,
    ['sveltos', 'profile', '/api', 'clusterprofiles', '', 'scoped-complete-profile', 'fleet', '', 50, '', ''],
    scopedCompleteDetail,
  )

  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)

  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={[`/gitops/detail/clusterprofiles/_/scoped-complete-profile?apiGroup=${group}&namespaces=fleet`]}>
        <QueryClientProvider client={client}>
          <Routes>
            <Route path="*" element={<GitOpsView namespaces={['fleet']} onOpenResource={vi.fn()} />} />
          </Routes>
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    expect(host.textContent).toContain('0 of 2 delivered')
    expect(host.textContent).toContain('Showing 2 of 2')
    expect(host.textContent).toContain('1 failed')
    expect(host.textContent).not.toContain('Delivery unknown')
    expect(host.textContent).not.toContain('≥')
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
    vi.unstubAllGlobals()
  }
})

it('shows the delivered total and uses the state chips as filters', () => {
  const client = createTestClient(true)
  seedProfileDetail(
    client,
    ['sveltos', 'profile', '/api', 'clusterprofiles', '', 'platform-guardrails', '', '', 50, '', ''],
    makeDetail({
      name: 'platform-guardrails',
      syncMode: 'ContinuousWithDriftDetection',
      delivery: {
        scope: 'all',
        bucket: 'delivered',
        state: 'delivered',
        badgeLabel: 'Delivered',
        badgeSeverity: 'success',
        breakdown: '2/2 delivered',
        certainty: 'exact',
        counts: { total: 2, delivered: 2 },
      },
      stateCounts: {  delivered: 2 },
    }),
  )
  const markup = renderToStaticMarkup(
    <MemoryRouter initialEntries={[`/gitops/detail/clusterprofiles/_/platform-guardrails?apiGroup=${group}`]}>
      <QueryClientProvider client={client}>
        <GitOpsView namespaces={[]} onOpenResource={vi.fn()} />
      </QueryClientProvider>
    </MemoryRouter>,
  )
  const page = new DOMParser().parseFromString(markup, 'text/html')
  expect(page.body.textContent).toContain('2 of 2 delivered')
  expect(page.querySelector('[role="group"][aria-label="Filter by delivery state"] button')?.textContent).toBe('2 delivered')
  expect(page.querySelector('[aria-label="Filter target clusters"]')).toBeNull()
  client.clear()
})

it('titles the DryRun cluster list Per-cluster plans and shows one Dry run badge', () => {
  const client = createTestClient(true)
  seedProfileDetail(
    client,
    ['sveltos', 'profile', '/api', 'clusterprofiles', '', 'guardrails-next', '', '', 50, '', ''],
    makeDetail({
      name: 'guardrails-next',
      syncMode: 'DryRun',
      delivery: {
        scope: 'all',
        bucket: 'dry_run',
        state: 'dry_run',
        badgeLabel: 'Dry run',
        badgeSeverity: 'neutral',
        breakdown: 'Dry run · 1 target',
        certainty: 'exact',
        counts: { total: 1, dryRun: 1 },
      },
      stateCounts: {  dry_run: 1 },
      targets: {
        items: [
          {
            ref: targetRef,
            state: 'dry_run',
            features: [],
          },
        ],
        total: 1,
      },
    }),
  )
  const markup = renderToStaticMarkup(
    <MemoryRouter initialEntries={[`/gitops/detail/clusterprofiles/_/guardrails-next?apiGroup=${group}`]}>
      <QueryClientProvider client={client}>
        <GitOpsView namespaces={[]} onOpenResource={vi.fn()} />
      </QueryClientProvider>
    </MemoryRouter>,
  )
  expect(markup).not.toContain('Last applied')
  expect(markup).toContain('Per-cluster plans')
  // Clean dry-run profile header shows "Dry run" once (no duplicate beside the state badge).
  const cleanHeader = new DOMParser().parseFromString(markup, 'text/html').querySelector('h1')?.parentElement?.textContent ?? ''
  expect(cleanHeader.match(/Dry run/g)).toHaveLength(1)
  client.clear()

  // Dry-run profile with Would conflict shows a neutral "Dry run" badge next to "Would conflict" in the header.
  const conflictClient = createTestClient(true)
  seedProfileDetail(
    conflictClient,
    ['sveltos', 'profile', '/api', 'clusterprofiles', '', 'guardrails-next', '', '', 50, '', ''],
    makeDetail({
      name: 'guardrails-next',
      syncMode: 'DryRun',
      delivery: {
        scope: 'all',
        bucket: 'warning',
        state: 'would_conflict',
        badgeLabel: 'Would conflict',
        badgeSeverity: 'warning',
        breakdown: 'Dry run · 1 would conflict',
        certainty: 'exact',
        counts: { total: 1, wouldConflict: 1 },
      },
      stateCounts: {  would_conflict: 1, },
      targets: {
        items: [{ ref: targetRef, state: 'would_conflict', features: [] }],
        total: 1,
      },
    }),
  )
  const conflictMarkup = renderToStaticMarkup(
    <MemoryRouter initialEntries={[`/gitops/detail/clusterprofiles/_/guardrails-next?apiGroup=${group}`]}>
      <QueryClientProvider client={conflictClient}>
        <GitOpsView namespaces={[]} onOpenResource={vi.fn()} />
      </QueryClientProvider>
    </MemoryRouter>,
  )
  const conflictHeader = new DOMParser().parseFromString(conflictMarkup, 'text/html').querySelector('h1')?.parentElement?.textContent ?? ''
  expect(conflictHeader).toContain('Would conflict')
  expect(conflictHeader.match(/Dry run/g)).toHaveLength(1)
  conflictClient.clear()
})

it('announces a cursor reset when the user loads another page', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  type TargetPage = NonNullable<SveltosProfileDetail['targets']>
  const makeTarget = (name: string): TargetPage['items'][number] => ({
    ref: { group: clusterGroup, kind: 'SveltosCluster', namespace: 'fleet', name },
    state: 'delivered',
    features: [{ featureID: 'Resources', status: 'Provisioned' }],
  })
  const path = '/clusterprofiles/_/reset-profile'
  const detail = makeDetail({
    name: 'reset-profile',
    stateCounts: { delivered: 2 },
  })
  const pages = new Map<string | null, TargetPage>([
    [null, { items: [makeTarget('spoke-old-1')], total: 2, nextCursor: 'cursor-1' }],
    ['cursor-1', { items: [makeTarget('spoke-fresh-1')], total: 2, nextCursor: 'cursor-2', reset: true }],
  ])
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://radar.example')
    const page = pages.get(url.searchParams.get('cursor'))
    if (url.pathname === `/api/sveltos/profiles${path}` && page) {
      return Response.json({ ...detail, targets: page })
    }
    return Response.json({ error: 'Unexpected request' }, { status: 404 })
  }))

  const client = createTestClient(true)
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  const showMore = () => [...host.querySelectorAll('button')].find(button => button.textContent === 'Show 1 more')

  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={[`/gitops/detail${path}?apiGroup=${group}`]}>
        <QueryClientProvider client={client}>
          <GitOpsView namespaces={[]} onOpenResource={vi.fn()} />
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('fleet/spoke-old-1')
      expect(showMore()?.disabled).toBe(false)
    })

    await act(async () => showMore()!.click())
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('fleet/spoke-fresh-1')
      expect(host.textContent).not.toContain('fleet/spoke-old-1')
      expect(host.textContent).toContain('Targets changed — showing the updated first page.')
      expect(showMore()?.disabled).toBe(false)
    })

  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
    vi.unstubAllGlobals()
  }
})

it('shows bounded dry-run removal previews and fetches row evidence lazily', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const makeDryTarget = (name: string) => ({
    ref: { group: clusterGroup, kind: 'SveltosCluster', namespace: 'fleet', name },
    state: 'dry_run' as const,
    summaryRef: { group, kind: 'ClusterSummary', namespace: 'fleet', name: `dry-removal-${name}` },
    features: [{ featureID: 'Resources', status: 'Dry run', failing: false }],
  })
  const rm1 = { ...makeDryTarget('rm-1'), unmatched: true, reason: 'Would delete ConfigMap apps/old' }
  const rm2 = { ...makeDryTarget('rm-2'), unmatched: true, reason: 'Would delete ConfigMap apps/old-2' }
  const rm2WithPlan = {
    ...rm2,
    plan: {
      detail: 'full' as const,
      previewState: 'changes' as const,
      summary: '1 delete',
      entries: { items: [{ source: 'resources', action: 'Delete', ref: { group: '', kind: 'ConfigMap', namespace: 'apps', name: 'old-2' } }], total: 1 },
    },
  }
  const baseDetail = makeDetail({
    name: 'dry-removal',
    syncMode: 'DryRun',
    delivery: {
      scope: 'all',
      bucket: 'dry_run',
      state: 'dry_run',
      badgeLabel: 'Dry run',
      badgeSeverity: 'neutral',
      breakdown: 'Dry run · 1 cluster',
      certainty: 'exact',
      counts: { total: 1, dryRun: 1 },
    },
    targets: {
      items: [makeDryTarget('active-1')],
      total: 1,
    },
    stateCounts: { dry_run: 1 },
    removalPreviews: { items: [rm1, rm2], total: 3 },
    relationships: {},
  })

  const requests: string[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://radar.example')
    requests.push(url.pathname + url.search)
    if (url.pathname.endsWith('/plan')) {
      return Response.json({ ...baseDetail, planOverview: { items: [], total: 0 }, planUnavailableCount: 0 })
    }
    if (url.searchParams.get('include') === 'evidence') {
      return Response.json({
        ...baseDetail,
        selectedTarget: { ref: rm2.ref, membership: 'removal_preview', removalPreview: rm2WithPlan },
      })
    }
    return Response.json(baseDetail)
  }))

  const client = createTestClient(true)
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={[`/gitops/detail/clusterprofiles/_/dry-removal?apiGroup=${group}`]}>
        <QueryClientProvider client={client}>
          <GitOpsView namespaces={[]} onOpenResource={vi.fn()} />
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('Removal previews · 3 clusters')
    })

    // Expanding Removal previews reveals the inline rows without eager per-row evidence fetches.
    const sectionBtn = [...host.querySelectorAll('button')].find(el => el.textContent?.includes('Removal previews · 3 clusters'))!
    await act(async () => sectionBtn.click())
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('fleet/rm-1')
    })
    expect(requests.some(u => u.includes('include=evidence'))).toBe(false)

    expect(host.textContent).toContain('List shortened (showing 2 of 3 removal previews).')
    expect(host.textContent).toContain('fleet/rm-2')

    // Expanding rm-2 fetches evidence lazily for rm-2 only.
    const rm2Toggle = host.querySelector('button[aria-label="Show details for fleet/rm-2"]') as HTMLButtonElement
    await act(async () => rm2Toggle.click())
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('Dry-run plan: 1 delete')
      expect(host.textContent).toContain('apps/old-2')
    })
    expect(requests.filter(u => u.includes('include=evidence'))).toHaveLength(1)
    expect(requests.some(u => u.includes('include=evidence&target=sveltos%2Ffleet%2Frm-2&limit=1'))).toBe(true)
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
    vi.unstubAllGlobals()
  }
})
