// @vitest-environment jsdom
import { MutationCache, QueryClient, QueryClientProvider, type InfiniteData } from '@tanstack/react-query'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import { afterEach, expect, it, vi } from 'vitest'
import { SVELTOS_CAPI_GROUP, SVELTOS_CLUSTER_GROUP, SVELTOS_CONFIG_GROUP, SVELTOS_PAUSE_ANNOTATION, type SveltosProfileDetail } from '@skyhook-io/k8s-ui'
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

function createTestClient(sveltosDelivery = true, sveltosEvidence = false, sveltosTargeting = false) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['capabilities'], { features: { sveltosDelivery, sveltosEvidence, sveltosTargeting } })
  client.setQueryData(['version-check', '/api'], { currentVersion: 'dev' })
  return client
}

function makeDetail(overrides: Partial<SveltosProfileDetail> = {}): SveltosProfileDetail {
  return {
    context: 'eks-mgmt',
    kind: 'ClusterProfile',
    namespace: '',
    name: 'platform',
    uid: 'profile-uid',
    syncMode: 'OneTime',
    modeNote: 'OneTime: later spec changes are not applied',
    paused: false,
    pauseAnnotationPresent: false,
    pauseState: 'active',
    tier: 100,
    source: { referencedCount: 1, label: '1 referenced ConfigMap/Secret' },
    worst: 'delivered',
    boardState: 'delivered',
    deliveryLabel: '1/1 delivered',
    counts: { total: 1, delivered: 1 },
    targetCount: 1,
    specSummary: {
      policyRefs: [{ kind: 'ConfigMap', name: 'platform-cm' }],
    },
    targets: [
      {
        ref: targetRef,
        state: 'delivered',
        summaryRef: { group, kind: 'ClusterSummary', namespace: 'fleet', name: 'platform-spoke-a' },
        features: [{ featureID: 'Resources', status: 'Provisioned' }],
      },
    ],
    targetsTotal: 1,
    offset: 0,
    limit: 50,
    hasMore: false,
    cleanup: [],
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
    targets: [
      {
        ref: target,
        state: 'delivered',
        summaryRef: { group, kind: 'ClusterSummary', namespace: 'fleet', name: 'platform-spoke-a' },
        features: [{ featureID: 'Resources', status: 'Provisioned' }],
      },
    ],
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
    expect(host.textContent).toContain('1/1 delivered')
    // Only 1 request on Clusters tab — zero raw /api/resources fetches yet.
    expect(requests).toEqual([`/api/sveltos/profiles${path}`])

    const button = (label: string) => Array.from(host.querySelectorAll('button')).find(el => el.textContent === label)!
    expect(button('Pause')).toBeUndefined()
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

it.each([
  { reason: 'ClusterProfile is paused', pauseState: 'paused' as const, reconciliationLabel: 'Paused', pauseAnnotationPresent: true },
  { reason: 'Waiting for operator review', pauseState: 'suspended' as const, reconciliationLabel: 'Suspended', pauseAnnotationPresent: false },
])('shows the controller suspension reason $reason and $reconciliationLabel label when targets were not evaluated', ({ reason, pauseState, reconciliationLabel, pauseAnnotationPresent }) => {
  const name = 'experimental-flags'
  const client = createTestClient(true)
  client.setQueryData(
    ['sveltos', 'profile', '/api', 'clusterprofiles', '', name, '', '', 50, '', ''],
    {
      pages: [
        makeDetail({
          name,
          paused: true,
          pauseAnnotationPresent,
          pauseState,
          reconciliationLabel,
          targetsNotEvaluated: true,
          deliveryLabel: 'Paused · targets not evaluated',
          worst: undefined,
          boardState: undefined,
          counts: { total: 0 },
          targetCount: 0,
          targets: [],
          targetsTotal: 0,
          specSummary: { suspensionReason: reason },
        }),
      ],
      pageParams: [0],
    },
  )
  const markup = renderToStaticMarkup(
    <MemoryRouter initialEntries={[`/gitops/detail/clusterprofiles/_/${name}?apiGroup=${group}`]}>
      <QueryClientProvider client={client}>
        <GitOpsView namespaces={[]} onOpenResource={vi.fn()} />
      </QueryClientProvider>
    </MemoryRouter>,
  )
  const page = new DOMParser().parseFromString(markup, 'text/html')
  expect(page.querySelector('header')?.textContent).toContain(reconciliationLabel)
  expect(page.body.textContent).toContain(reason)
  expect(page.body.textContent).toContain('Paused · targets not evaluated')
  expect(page.body.textContent).not.toContain('No cluster matches this profile')
  expect(page.body.textContent).not.toContain('No matching clusters')
  client.clear()
})

it('renders EKS-shaped canary-config detail, supports nextOffset paging, pinnedTarget, and envelopeTruncated note', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const spokeA: SveltosProfileDetail['targets'][number] = {
    ref: { group: clusterGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
    state: 'failed',
    reason: 'Resources: namespace "canary-missing-ns" not found',
    summaryRef: { group, kind: 'ClusterSummary', namespace: 'fleet', name: 'canary-config-sveltos-spoke-a' },
    features: [{ featureID: 'Resources', status: 'Failed · retrying', failing: true, retrying: true, failureMessage: 'namespace "canary-missing-ns" not found' }],
  }
  const spokeB: SveltosProfileDetail['targets'][number] = {
    ref: { group: clusterGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' },
    state: 'not-started',
    reason: 'No ClusterSummary yet',
    features: [],
  }
  const requestedUrls: string[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://radar.example')
    requestedUrls.push(url.pathname + url.search)
    if (url.searchParams.get('offset') === '1') {
      return Response.json(makeDetail({
        name: 'canary-config',
        deliveryLabel: '0/2 delivered · 1 failed · 1 not started',
        worst: 'failed',
        boardState: 'failed',
        counts: { total: 2, failed: 1, notStarted: 1, attention: 1 },
        targetCount: 2,
        targets: [spokeB],
        targetsTotal: 2,
        offset: 1,
        limit: 50,
        hasMore: false,
      }))
    }
    return Response.json(makeDetail({
      name: 'canary-config',
      deliveryLabel: '0/2 delivered · 1 failed · 1 not started',
        worst: 'failed',
        boardState: 'failed',
      counts: { total: 2, failed: 1, notStarted: 1, attention: 1 },
      targetCount: 2,
      targets: [spokeA],
      targetsTotal: 2,
      offset: 0,
      limit: 50,
      nextOffset: 1,
      hasMore: true,
      pinnedTarget: spokeB,
      envelopeTruncated: ['specSummary.clusterSelector.matchLabels', 'annotations'],
    }))
  }))

  const client = createTestClient(true)
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)

  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={[`/gitops/detail/clusterprofiles/_/canary-config?apiGroup=${group}&target=fleet%2Fspoke-b`]}>
        <QueryClientProvider client={client}>
          <GitOpsView namespaces={[]} onOpenResource={vi.fn()} />
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('0/2 delivered')
    })
    // Converted browser URL param fleet/spoke-b -> server API param target=sveltos/fleet/spoke-b.
    expect(requestedUrls[0]).toBe('/api/sveltos/profiles/clusterprofiles/_/canary-config?target=sveltos%2Ffleet%2Fspoke-b')
    expect(host.textContent).toContain('List shortened')
    expect(host.textContent).not.toContain('No label selector specified')
    expect(host.textContent).toContain('Some profile metadata lists were shortened to fit the response size limit.')
    // Pinned out-of-page target (spoke-b) appears before regular page target (spoke-a).
    expect(host.textContent!.indexOf('fleet/spoke-b')).toBeLessThan(host.textContent!.indexOf('fleet/spoke-a'))
    // Expanding spoke-a reveals the server-derived "Failed · retrying" feature status.
    const expandSpokeA = host.querySelector('button[aria-label="Show details for fleet/spoke-a"]') as HTMLButtonElement
    await act(async () => expandSpokeA.click())
    expect(host.textContent).toContain('Failed · retrying')

    const loadMoreBtn = Array.from(host.querySelectorAll('button')).find(el => el.textContent?.includes('Show 1 more'))!
    await act(async () => loadMoreBtn.click())
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(requestedUrls).toHaveLength(2)
    })
    expect(requestedUrls[1]).toContain('offset=1')
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
    vi.unstubAllGlobals()
  }
})

it('shows the too-large read state on 400 list_too_large', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  vi.stubGlobal('fetch', vi.fn(async () =>
    new Response(
      JSON.stringify({
        error: 'Sveltos profile detail exceeds the response size budget; reduce limit or narrow filters',
        error_code: 'list_too_large',
      }),
      { status: 400, headers: { 'Content-Type': 'application/json' } },
    ),
  ))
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
    expect(host.textContent).toContain('exceeds the response size budget')
    expect(host.textContent).toContain('Load fewer targets (10 per page)')
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
    vi.unstubAllGlobals()
  }
})

it('shows ClusterSummary coverage banner from Go clustersummaries key, narrowedBy, and partial flag', () => {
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
      wantText: 'Partial ClusterSummary coverage',
    },
  ]) {
    const client = createTestClient(true)
    client.setQueryData(
      ['sveltos', 'profile', '/api', 'clusterprofiles', '', 'cov-test', '', '', 50, '', ''],
      { pages: [makeDetail({ name: 'cov-test', ...tc.overrides })], pageParams: [0] },
    )
    const markup = renderToStaticMarkup(
      <MemoryRouter initialEntries={[`/gitops/detail/clusterprofiles/_/cov-test?apiGroup=${group}`]}>
        <QueryClientProvider client={client}>
          <GitOpsView namespaces={[]} onOpenResource={vi.fn()} />
        </QueryClientProvider>
      </MemoryRouter>,
    )
    expect(markup, tc.name).toContain(tc.wantText)
    client.clear()
  }
})

it('rebuilds all loaded pages on refresh without retaining stale page-one rows and disables paging on filter placeholders', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const makeTarget = (name: string, state: 'failed' | 'delivered', reason?: string): SveltosProfileDetail['targets'][number] => ({
    ref: { group: clusterGroup, kind: 'SveltosCluster', namespace: 'fleet', name },
    state,
    reason,
    features: [],
  })

  // Generation 1: spoke-a is failed (page 0), spoke-b is delivered (page 1).
  // Generation 2 (after SSE invalidation): spoke-b is failed (page 0), spoke-a recovered to delivered (page 1).
  let generation = 1
  let resolveFiltered: ((res: Response) => void) | undefined
  const requestedUrls: string[] = []
  vi.stubGlobal('fetch', vi.fn((input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://radar.example')
    requestedUrls.push(url.pathname + url.search)
    if (url.searchParams.get('state') === 'failed') {
      return new Promise<Response>(resolve => { resolveFiltered = resolve })
    }
    const offset = Number(url.searchParams.get('offset') ?? '0')
    const ordered = generation === 1
      ? [makeTarget('spoke-a', 'failed', 'gen1 failure'), makeTarget('spoke-b', 'delivered')]
      : [makeTarget('spoke-b', 'failed', 'gen2 failure'), makeTarget('spoke-a', 'delivered')]
    const pageTargets = [ordered[offset]]
    return Promise.resolve(Response.json(makeDetail({
      name: 'paging-test',
      counts: { total: 12, failed: 1, delivered: 11, attention: 1 },
      targetCount: 12,
      targets: pageTargets,
      targetsTotal: 2,
      offset,
      limit: 50,
      hasMore: offset === 0,
      nextOffset: offset === 0 ? 1 : undefined,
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
      expect(host.textContent).toContain('gen1 failure')
    })

    // Load page 2.
    const loadMoreBtn = Array.from(host.querySelectorAll('button')).find(el => el.textContent?.includes('Show 1 more'))!
    await act(async () => loadMoreBtn.click())
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('fleet/spoke-b')
    })

    // Simulate SSE invalidation after targets crossed page boundaries.
    generation = 2
    await act(async () => {
      await client.invalidateQueries({ queryKey: ['sveltos', 'profile'] })
    })
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('gen2 failure')
    })
    expect(host.textContent).not.toContain('gen1 failure')
    expect(host.textContent).toContain('fleet/spoke-a')
    expect(host.textContent!.indexOf('fleet/spoke-b')).toBeLessThan(host.textContent!.indexOf('fleet/spoke-a'))

    // While a state filter is pending (showing placeholder data from the unfiltered query),
    // paging must not be offered or trigger requests.
    const failedChip = Array.from(host.querySelectorAll('button')).find(el => el.textContent?.includes('1 failed'))!
    await act(async () => failedChip.click())
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(resolveFiltered).toBeDefined()
    })
    expect(Array.from(host.querySelectorAll('button')).find(el => el.textContent?.includes('Show'))).toBeUndefined()
    resolveFiltered!(Response.json(makeDetail({
      name: 'paging-test',
      counts: { total: 12, failed: 1, delivered: 11, attention: 1 },
      targets: [makeTarget('spoke-b', 'failed', 'gen2 failure')],
      targetsTotal: 1,
      offset: 0,
      limit: 50,
      hasMore: false,
    })))
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
    vi.unstubAllGlobals()
  }
})

it('fetches target evidence on expand, links only Local applied resources, and loads DryRun plan-overview when sveltosEvidence is supported', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const requests: string[] = []
  const dryDetail = makeDetail({
    name: 'team-quotas',
    syncMode: 'DryRun',
    deliveryLabel: '2 dry run',
    counts: { total: 2, dryRun: 2 },
    targetCount: 2,
    targetsTotal: 2,
    targets: [
      {
        ref: targetRef,
        state: 'dry-run',
        summaryRef: { group, kind: 'ClusterSummary', namespace: 'fleet', name: 'team-quotas-sveltos-spoke-a' },
        features: [{ featureID: 'Resources', status: 'Dry run' }],
      },
      {
        ref: { ...targetRef, name: 'spoke-b' },
        state: 'dry-run',
        summaryRef: { group, kind: 'ClusterSummary', namespace: 'fleet', name: 'team-quotas-sveltos-spoke-b' },
        features: [{ featureID: 'Resources', status: 'Dry run' }],
      },
    ],
  })
  const dryOverview: SveltosProfileDetail = {
    ...dryDetail,
    planOverview: [
      {
        hash: 'sha256:h-1',
        summary: '1 update',
        entries: [{ source: 'resources', action: 'Update', ref: { kind: 'ConfigMap', namespace: 'apps', name: 'quotas' } }],
        targets: [targetRef, { ...targetRef, name: 'spoke-b' }],
      },
    ],
    planUnavailableCount: 0,
  }
  // Real server response when spoke-a is already on the returned page:
  // pinnedTarget is OMITTED and evidence lives on targets[0].plan.
  const dryTargetEvidence: SveltosProfileDetail = {
    ...dryDetail,
    targets: [
      {
        ...dryDetail.targets[0],
        plan: {
          detail: 'full',
          hash: 'sha256:h-1',
          summary: '1 update',
          entries: [{ source: 'resources', action: 'Update', ref: { kind: 'ConfigMap', namespace: 'apps', name: 'quotas' }, diff: '--- a\n+++ b\n' }],
          entriesTotal: 1,
        },
      },
      dryDetail.targets[1],
    ],
  }

  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://radar.example')
    requests.push(url.pathname + url.search)
    const inc = url.searchParams.get('include')
    if (inc === 'plan-overview') return Response.json(dryOverview)
    if (inc === 'evidence') return Response.json(dryTargetEvidence)
    return Response.json(dryDetail)
  }))

  const client = createTestClient(true, true)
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
      expect(host.textContent).toContain('Same reported plan on 2 clusters')
    })
    // DryRun defaults to the Plan tab and shows entries inline.
    expect(host.querySelector('[role="tablist"][aria-label="Profile view"] [role="tab"][aria-selected="true"]')?.textContent).toBe('Plan')
    expect(host.textContent).toContain('apps/quotas')
    // Before expanding a target row, no per-target include=evidence fetch happens.
    expect(requests.some(u => u.includes('include=evidence'))).toBe(false)

    const expandSpokeA = host.querySelector('button[aria-label="Show details for fleet/spoke-a"]') as HTMLButtonElement
    await act(async () => expandSpokeA.click())
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('Dry-run plan: 1 update')
    })
    expect(requests.some(u => u.includes('target=sveltos%2Ffleet%2Fspoke-a&include=evidence'))).toBe(true)
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
    vi.unstubAllGlobals()
  }
})

it.each([
  { scenario: 'two matching clusters and a Flux manager', targetCount: 2, countLabel: 'Last recorded targets · 2 clusters', managed: true },
  { scenario: 'zero matching clusters', targetCount: 0, countLabel: 'Last recorded targets · 0 clusters' },
  { scenario: 'targets not evaluated', targetCount: 0, targetsNotEvaluated: true },
  { scenario: 'the pause suspension', targetCount: 1, suspension: 'ClusterProfile is paused' },
  { scenario: 'OneTime with a paused cluster', targetCount: 1, suspension: 'ClusterProfile is paused', syncMode: 'OneTime', hasClusterPausedTarget: true },
  { scenario: 'DryRun with a feature at its retry limit', targetCount: 1, suspension: 'ClusterProfile is paused', syncMode: 'DryRun', hasNonRetriableFailure: true },
  { scenario: 'a paused profile being deleted', targetCount: 1, suspension: 'ClusterProfile is paused', terminating: true },
  { scenario: 'an unpaused profile being deleted', targetCount: 1, terminating: true },
  { scenario: 'a rejected pause', targetCount: 1, countLabel: 'Last recorded targets · 1 cluster', writeMismatch: true },
  { scenario: 'a rejected resume', targetCount: 1, suspension: 'ClusterProfile is paused', writeMismatch: true },
])('reviews $scenario before changing the pause annotation using ProfileDetail facts only', async ({
  targetCount,
  targetsNotEvaluated,
  countLabel,
  suspension,
  managed,
  terminating,
  syncMode = 'Continuous',
  hasClusterPausedTarget,
  hasNonRetriableFailure,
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
    paused: isPausedAnn || Boolean(targetsNotEvaluated),
    pauseAnnotationPresent: isPausedAnn,
    pauseState: isPausedAnn ? 'paused' : targetsNotEvaluated ? 'suspended' : 'active',
    reconciliationLabel: isPausedAnn ? 'Paused' : targetsNotEvaluated ? 'Suspended' : undefined,
    targetsNotEvaluated: Boolean(targetsNotEvaluated),
    targetCount,
    counts: { total: targetCount, delivered: targetCount },
    hasClusterPausedTarget,
    hasNonRetriableFailure,
    specSummary: suspension ? { suspensionReason: suspension } : {},
    relationships: {},
  })

  const expectedPath = `/api/sveltos/clusterprofiles/_/platform/${isPausedAnn ? 'resume' : 'pause'}`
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
      const expectedRV = searchParams.get('expectedResourceVersion')
      const expectedUid = searchParams.get('expectedUid')
      if (expectedRV === '8' && expectedUid === 'profile-uid' && !writeMismatch) {
        return Response.json({
          ...detail,
          resourceVersion: '8',
          annotations: {
            'example.org/keep': 'yes',
            ...(!isPausedAnn ? { [SVELTOS_PAUSE_ANNOTATION]: 'true' } : {}),
          },
          paused: !isPausedAnn || Boolean(targetsNotEvaluated) || Boolean(suspension && isPausedAnn),
          pauseAnnotationPresent: !isPausedAnn,
          pauseState: !isPausedAnn
            ? (targetsNotEvaluated ? 'suspended' : 'pause-requested')
            : (suspension ? 'resume-requested' : 'active'),
          reconciliationLabel: !isPausedAnn
            ? (targetsNotEvaluated ? 'Suspended' : 'Pause requested')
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
        resourceVersion: '8',
        paused: nextAnn || Boolean(targetsNotEvaluated) || Boolean(suspension && !nextAnn),
        pauseAnnotationPresent: nextAnn,
        pauseState: nextAnn
          ? (targetsNotEvaluated ? 'suspended' : 'pause-requested')
          : (suspension ? 'resume-requested' : 'active'),
        reconciliationLabel: nextAnn
          ? (targetsNotEvaluated ? 'Suspended' : 'Pause requested')
          : (suspension ? 'Resume requested' : undefined),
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
    features: { sveltosDelivery: true, sveltosProfilePause: true, gitopsWriteEvidence: true },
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
    if (isPausedAnn) {
      expect(dialog.textContent).toContain(terminating
        ? 'Resuming lets Sveltos finish deleting this profile and clean up.'
        : 'Sveltos resumes matching clusters and reconciling in the profile’s sync mode.')
      if (syncMode === 'DryRun') expect(dialog.textContent).toContain('DryRun only reports a plan, including any cleanup.')
      else if (syncMode === 'OneTime') expect(dialog.textContent).toContain('OneTime skips updates to existing matching targets and can clean up former targets.')
      else if (!terminating) expect(dialog.textContent).toContain('Sveltos can clean up former targets.')
      const pausedNote = 'Clusters whose summaries report a pause stay paused.'
      const failedNote = 'Features with a non-retryable failure stay failed until their configuration changes.'
      expect(dialog.textContent?.includes(pausedNote)).toBe(Boolean(hasClusterPausedTarget))
      expect(dialog.textContent?.includes(failedNote)).toBe(Boolean(hasNonRetriableFailure))
    } else {
      expect(dialog.textContent).toContain('Pausing stops profile reconciliation.')
      expect(dialog.textContent).toContain('Profile edits and changes to which clusters match wait until you resume.')
      expect(dialog.textContent).toContain('last profile spec they received')
      expect(dialog.textContent).toContain('Changes to ConfigMaps or Secrets that spec already references can still deploy.')
      expect(dialog.textContent).toContain('Retries and enabled drift correction continue.')
      if (countLabel) expect(dialog.textContent).toContain(countLabel)
      else expect(dialog.textContent).not.toContain('Last recorded targets')
    }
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
      expect.objectContaining({ method: 'POST', body: JSON.stringify({ resourceVersion: '7', uid: 'profile-uid' }) }),
    ])
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(detailReads).toBeGreaterThan(1)
      expect(client.getQueryState(detailQueryKey)?.fetchStatus).toBe('idle')
      const cached = client.getQueryData<InfiniteData<SveltosProfileDetail, number>>(detailQueryKey)?.pages[0]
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
            return sp.get('expectedResourceVersion') === '8' && sp.get('expectedUid') === 'profile-uid'
          }),
        ).toBe(true)
        expect(button(host, isPausedAnn ? 'Pause' : 'Resume')).toBeDefined()
        if (!targetsNotEvaluated) {
          expect(host.querySelector('header')?.textContent).toContain(isPausedAnn ? 'Resume requested' : 'Pause requested')
        }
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
        expect(host.querySelector('header')?.textContent).not.toContain('Resume requested')
        expect(client.getQueryData<InfiniteData<SveltosProfileDetail, number>>(detailQueryKey)?.pages[0]?.resourceVersion).toBe('9')
      })
    }
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
    vi.unstubAllGlobals()
  }
})

it('does not send include=plan-overview or include=evidence while capabilities are unknown', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const requests: string[] = []
  const dryDetail = makeDetail({
    name: 'team-quotas',
    syncMode: 'DryRun',
    deliveryLabel: 'Dry run · nothing applied',
    counts: { total: 2, dryRun: 2 },
    targetCount: 2,
    targetsTotal: 2,
    targets: [
      {
        ref: targetRef,
        state: 'dry-run',
        summaryRef: { group, kind: 'ClusterSummary', namespace: 'fleet', name: 'team-quotas-sveltos-spoke-a' },
        features: [{ featureID: 'Resources', status: 'Dry run' }],
      },
      {
        ref: { ...targetRef, name: 'spoke-b' },
        state: 'dry-run',
        summaryRef: { group, kind: 'ClusterSummary', namespace: 'fleet', name: 'team-quotas-sveltos-spoke-b' },
        features: [{ featureID: 'Resources', status: 'Dry run' }],
      },
    ],
  })

  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://radar.example')
    requests.push(url.pathname + url.search)
    if (url.pathname === '/api/capabilities') {
      // Keep capabilities pending so support stays 'unknown'.
      return new Promise<Response>(() => {})
    }
    return Response.json(dryDetail)
  }))

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)

  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={[`/gitops/detail/clusterprofiles/_/team-quotas?apiGroup=${group}`]}>
        <QueryClientProvider client={client}>
          <GitOpsView namespaces={[]} onOpenResource={vi.fn()} />
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('Plan')
      expect(host.textContent).toContain('fleet/spoke-a')
    })
    const expandSpokeA = host.querySelector('button[aria-label="Show details for fleet/spoke-a"]') as HTMLButtonElement
    await act(async () => expandSpokeA.click())
    await act(async () => {})

    expect(requests.some(u => u.includes('include=plan-overview'))).toBe(false)
    expect(requests.some(u => u.includes('include=evidence'))).toBe(false)
    expect(host.textContent).not.toContain('Reading dry-run plans')
    expect(host.textContent).not.toContain('Reading the dry-run plan')
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
    vi.unstubAllGlobals()
  }
})

it('fetches candidate registrations and ?explain= lazily on Why-not disclosure and shows older-Radar note when unsupported', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const requests: string[] = []
  const detail = makeDetail({
    name: 'tier1-observability',
    targets: [
      {
        ref: targetRef,
        state: 'delivered',
        features: [{ featureID: 'Resources', status: 'Provisioned' }],
      },
    ],
  })
  const candidatesDetail: SveltosProfileDetail = {
    ...detail,
    explainCandidates: [{ ...targetRef, name: 'spoke-b' }],
    explainCandidatesTotal: 1,
    coverage: {
      ...detail.coverage,
      sveltosclusters: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
    },
  }
  const explainedDetail: SveltosProfileDetail = {
    ...detail,
    targeting: [
      {
        ref: { ...targetRef, name: 'spoke-b' },
        verdict: 'no-match',
        reason: 'ClusterSet tier-1 did not select this cluster',
        recorded: 'no-match',
        checks: [
          { result: 'no-match', kind: 'setRef', set: 'ClusterSet tier-1', text: 'ClusterSet tier-1 did not select this cluster' },
        ],
      },
    ],
  }

  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://radar.example')
    requests.push(url.pathname + url.search)
    if (url.searchParams.get('include') === 'explain-candidates') return Response.json(candidatesDetail)
    if (url.searchParams.has('explain')) return Response.json(explainedDetail)
    return Response.json(detail)
  }))

  // 1. Supported Radar: lazy fetch only after opening disclosure and choosing a cluster.
  const client = createTestClient(true, true, true)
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
    expect(requests.some(u => u.includes('include=explain-candidates') || u.includes('include=destinations') || u.includes('explain='))).toBe(false)

    await act(async () => toggle.click())
    const picker = await vi.waitFor(async () => {
      await act(async () => {})
      const select = host.querySelector<HTMLSelectElement>('select[aria-label="Cluster to explain"]')
      expect([...select?.options ?? []].map(option => option.text)).toEqual(['Choose a cluster', 'fleet/spoke-b'])
      return select!
    })
    expect(requests.some(u => u.includes('include=explain-candidates'))).toBe(true)
    expect(requests.some(u => u.includes('include=destinations'))).toBe(false)
    expect(requests.some(u => u.includes('explain='))).toBe(false)

    await act(async () => {
      picker.value = 'sveltos/fleet/spoke-b'
      picker.dispatchEvent(new Event('change', { bubbles: true }))
    })
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('ClusterSet tier-1 did not select this cluster')
    })
    expect(requests.some(u => u.includes('explain=sveltos%2Ffleet%2Fspoke-b'))).toBe(true)
    expect(host.textContent).toContain('Sveltos’ status No target recorded')
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
  }

  // 2. Older Radar without sveltosTargeting: shows upgrade note and sends zero targeting requests.
  requests.length = 0
  const olderClient = createTestClient(true, true, false)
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
    const toggle = await vi.waitFor(async () => {
      await act(async () => {})
      const btn = [...olderHost.querySelectorAll('button')].find(el => el.textContent === 'Explain targeting')
      expect(btn).toBeDefined()
      return btn!
    })
    await act(async () => toggle.click())
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(olderHost.textContent).toContain('Sveltos targeting explanations need a newer Radar')
    })
    expect(requests.some(u => u.includes('/sveltos/overview') || u.includes('explain='))).toBe(false)
  } finally {
    await act(async () => olderRoot.unmount())
    olderHost.remove()
    olderClient.clear()
    vi.unstubAllGlobals()
  }
})

it('refetches with expectedUid and expectedResourceVersion after a no-op at a newer version so Resume opens with fresh facts', async () => {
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
    specSummary: { suspensionReason: 'ClusterProfile is paused' },
    relationships: {},
  })

  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), 'http://radar.example')
    if (url.pathname === '/api/sveltos/profiles/clusterprofiles/_/platform') {
      const matched =
        url.searchParams.get('expectedResourceVersion') === '8' &&
        url.searchParams.get('expectedUid') === 'noop-uid'
      return Response.json(matched ? freshDetail : initialDetail)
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
    if (url.pathname === '/api/sveltos/clusterprofiles/_/platform/pause' && init?.method === 'POST') {
      // Another actor already paused the profile and changed syncMode to OneTime at version 8.
      return Response.json({
        resourceVersion: '8',
        paused: true,
        pauseAnnotationPresent: true,
        pauseState: 'paused',
        reconciliationLabel: 'Paused',
      })
    }
    return Response.json({ error: 'Unexpected request' }, { status: 404 })
  }))

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['capabilities'], {
    features: { sveltosDelivery: true, sveltosProfilePause: true, gitopsWriteEvidence: true },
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

    // Server-side expectedUid + expectedResourceVersion refetch delivers RV 8 with syncMode OneTime immediately.
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(document.querySelector('[role="dialog"]')).toBeNull()
      expect(client.getQueryData<InfiniteData<SveltosProfileDetail, number>>(detailQueryKey)?.pages[0]?.syncMode).toBe('OneTime')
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
  const initialCandidates: SveltosProfileDetail = {
    ...detail,
    explainCandidates: Array.from({ length: 50 }, (_, i) => ({
      ...targetRef,
      name: `spoke-${String(i).padStart(2, '0')}`,
    })),
    explainCandidatesTotal: 60,
    explainCandidatesTruncated: true,
    coverage: {
      ...detail.coverage,
      sveltosclusters: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
    },
  }

  const pendingResolvers = new Map<string, (resp: Response) => void>()
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://radar.example')
    if (url.searchParams.get('include') === 'explain-candidates') {
      const q = url.searchParams.get('q') ?? ''
      if (!q) return Response.json(initialCandidates)
      return new Promise<Response>(resolve => {
        pendingResolvers.set(q, resolve)
      })
    }
    return Response.json(detail)
  }))

  const client = createTestClient(true, true, true)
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
        explainCandidates: [{ ...targetRef, name: 'west-99' }],
        explainCandidatesTotal: 1,
        explainCandidatesTruncated: false,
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

it('closes an open confirmation dialog when the API base or profile UID changes', async () => {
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

    // 3. Profile UID change closes open dialog.
    await act(async () => button(host, 'Pause')!.click())
    expect(document.querySelector('[role="dialog"]')).toBeTruthy()
    await act(async () => root.render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <SveltosProfilePause profile={{ ...profileA, uid: 'uid-b' }} />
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

it('keeps written paused fields authoritative until an equal RV arrives across Load more and filter changes', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const makeTarget = (name: string, state: 'failed' | 'delivered'): SveltosProfileDetail['targets'][number] => ({
    ref: { group: clusterGroup, kind: 'SveltosCluster', namespace: 'fleet', name },
    state,
    features: [],
  })
  const pageZeroTarget = makeTarget('spoke-a', 'failed')
  const pageOneTarget = makeTarget('spoke-b', 'delivered')
  const expectedRequests: Array<{ uid: string | null; rv: string | null }> = []
  let serverRV = '7'

  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), 'http://radar.example')
    if (url.pathname === '/api/sveltos/profiles/clusterprofiles/_/paging-lag') {
      const state = url.searchParams.get('state')
      const offset = Number(url.searchParams.get('offset') ?? '0')
      expectedRequests.push({
        uid: url.searchParams.get('expectedUid'),
        rv: url.searchParams.get('expectedResourceVersion'),
      })
      const targets = state === 'failed'
        ? [pageZeroTarget]
        : offset === 0
          ? [pageZeroTarget]
          : [pageOneTarget]
      const hasMore = !state && offset === 0
      return Response.json(makeDetail({
        name: 'paging-lag',
        uid: 'paging-lag-uid',
        resourceVersion: serverRV,
        pauseAnnotationPresent: serverRV === '8',
        paused: serverRV === '8',
        pauseState: serverRV === '8' ? 'pause-requested' : 'active',
        reconciliationLabel: serverRV === '8' ? 'Pause requested' : undefined,
        counts: { total: 12, failed: 1, delivered: 11, attention: 1 },
        targetCount: 12,
        targets,
        targetsTotal: state === 'failed' ? 1 : 2,
        offset,
        limit: 50,
        hasMore,
        nextOffset: hasMore ? 1 : undefined,
        relationships: {},
      }))
    }
    if (url.pathname === '/api/gitops/capabilities/clusterprofiles/_/paging-lag') {
      return Response.json({ actions: { pause: { allowed: true }, resume: { allowed: true } } })
    }
    if (url.pathname === '/api/gitops/write-evidence') {
      return Response.json({
        uid: 'paging-lag-uid',
        resourceVersion: '7',
        paths: [],
        manager: { state: 'none', direct: { object: { group, kind: 'ClusterProfile', namespace: '', name: 'paging-lag' } } },
      })
    }
    if (url.pathname === '/api/sveltos/clusterprofiles/_/paging-lag/pause' && init?.method === 'POST') {
      return Response.json({
        uid: 'paging-lag-uid',
        resourceVersion: '8',
        paused: true,
        pauseAnnotationPresent: true,
        pauseState: 'pause-requested',
        reconciliationLabel: 'Pause requested',
      })
    }
    return Response.json({ error: 'Unexpected request' }, { status: 404 })
  }))

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['capabilities'], {
    features: { sveltosDelivery: true, sveltosProfilePause: true, gitopsWriteEvidence: true },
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

    // Pause the profile while reads still return stale RV 7: the write response
    // stays authoritative for paused fields and requests send expectedUid + expectedResourceVersion.
    await act(async () => button(host, 'Pause')!.click())
    const dialog = document.querySelector('[role="dialog"]')!
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(button(dialog, 'Pause profile')?.disabled).toBe(false)
    })
    await act(async () => button(dialog, 'Pause profile')!.click())
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(button(host, 'Resume')).toBeDefined()
      expect(host.querySelector('header')?.textContent).toContain('Pause requested')
    })

    // Load more while still stale sends expectedUid + expectedResourceVersion and keeps paused state.
    const loadMoreBtn = [...host.querySelectorAll('button')].find(el => el.textContent?.includes('Show 1 more'))!
    await act(async () => loadMoreBtn.click())
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('fleet/spoke-b')
    })
    expect([...host.querySelectorAll('button')].find(el => el.textContent?.includes('Show'))).toBeUndefined()
    expect(host.querySelector('header')?.textContent).toContain('Pause requested')
    expect(button(host, 'Resume')).toBeDefined()

    // Once the server returns equal RV 8 on filter switch, the pending write clears.
    serverRV = '8'
    const failedChip = [...host.querySelectorAll('button')].find(el => el.textContent?.includes('1 failed'))!
    await act(async () => failedChip.click())
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).not.toContain('fleet/spoke-b')
      expect(host.textContent).toContain('fleet/spoke-a')
    })
    expect(expectedRequests.slice(1).every(r => r.uid === 'paging-lag-uid' && r.rv === '8')).toBe(true)
    expect(host.querySelector('header')?.textContent).toContain('Pause requested')
    expect(button(host, 'Resume')).toBeDefined()

    // Subsequent reads stop sending expectedResourceVersion and accept newer server state (RV 9).
    const beforeCount = expectedRequests.length
    serverRV = '9'
    await act(async () => { await client.invalidateQueries({ queryKey: ['sveltos', 'profile'] }) })
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(expectedRequests.length).toBeGreaterThan(beforeCount)
      expect(button(host, 'Pause')).toBeDefined()
    })
    expect(expectedRequests.at(-1)).toEqual({ uid: null, rv: null })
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
    if (pathname === '/api/sveltos/clusterprofiles/_/platform/pause' && init?.method === 'POST') {
      pausePostHeaders = new Headers(init.headers)
      pausePostBody = JSON.parse(String(init.body))
      return Response.json({ error: 'context_changed' }, { status: 409 })
    }
    return Response.json({ error: `Unexpected request: ${pathname}` }, { status: 404 })
  }))

  const client = createTestClient(true)
  client.setQueryData(['capabilities'], {
    features: { sveltosDelivery: true, sveltosProfilePause: true, gitopsWriteEvidence: true },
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
      expect(pausePostBody).toEqual({ resourceVersion: '7', uid: 'uid-cluster-1' })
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
    features: { sveltosDelivery: true, sveltosProfilePause: true, gitopsActionCapabilities: true },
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
      expect(host.textContent).toContain('Read-only')
    })
    // Clicking the denied button must not open the confirmation dialog.
    await act(async () => button(host, 'Pause')!.click())
    expect(document.querySelector('[role="dialog"]')).toBeNull()

    // Expanding "Read-only · Why?" explains the missing ClusterRoleBinding grant.
    const whyBtn = [...host.querySelectorAll('button')].find(el => el.textContent?.includes('Read-only'))!
    await act(async () => whyBtn.click())
    expect(host.textContent).toContain('Kubernetes denied permission to patch Sveltos ClusterProfile platform.')
    expect(host.textContent).toContain('ClusterRoleBinding')
    expect(host.textContent).toContain('patch')
    expect(host.textContent).toContain('clusterprofiles.config.projectsveltos.io')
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
    features: { sveltosDelivery: true, sveltosProfilePause: true, gitopsWriteEvidence: true },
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
    if (url === `${hubBase}/sveltos/profiles/fleet/team-a/pause` && method === 'POST') {
      if (holdSecondPause) {
        await new Promise<void>(resolve => { releaseSecondPause = resolve })
      }
      return Response.json({ resourceVersion: '8', paused: true, pauseAnnotationPresent: true, pauseState: 'paused', reconciliationLabel: 'Paused' })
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
      expect(onWritten).toHaveBeenCalledWith({ resourceVersion: '8', paused: true, pauseAnnotationPresent: true, pauseState: 'paused', reconciliationLabel: 'Paused' })
    })
    expect(recorded.map(r => `${r.method} ${r.url}`)).toEqual(expect.arrayContaining([
      `GET ${hubBase}/resources/deployments/fleet/parent-dep?group=apps`,
      `GET ${hubBase}/resources/kustomizations/flux-system/platform-addons?group=kustomize.toolkit.fluxcd.io`,
      `POST ${hubBase}/gitops/write-evidence`,
      `POST ${hubBase}/sveltos/profiles/fleet/team-a/pause`,
    ]))
    // Zero global capability/version probes and zero inherited global connection headers.
    expect(recorded.every(r => r.url.startsWith(hubBase))).toBe(true)
    expect(recorded.every(r => r.connection === null)).toBe(true)
    expect(recorded.find(r => r.url.endsWith('/pause'))?.body).toEqual({ resourceVersion: '7', uid: 'hub-uid' })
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
      expect(onWritten).toHaveBeenCalledWith({ resourceVersion: '8', paused: true, pauseAnnotationPresent: true, pauseState: 'paused', reconciliationLabel: 'Paused' })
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

it('renders persistent Rollout halted banner with clickable cluster pin, Open ClusterSummary, Open resource, and zero-target empty state', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const spokeB = { group: clusterGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' }
  const detail = makeDetail({
    name: 'canary-config',
    syncMode: 'ContinuousWithDriftDetection',
    maxUpdate: '1',
    tier: 100,
    worst: 'failed',
    boardState: 'failed',
    driftTargets: 1,
    hasDrift: true,
    rolloutHaltedBy: [targetRef],
    counts: { total: 2, failed: 1, waiting: 1, attention: 1 },
    targetCount: 2,
    targetsTotal: 2,
    targets: [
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
  })

  vi.stubGlobal('fetch', vi.fn(async () => Response.json(detail)))
  const client = createTestClient(true, false, true)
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
      expect(host.textContent).toContain('Rollout halted')
    })
    // Header keeps Targets/Deploys without repeating Sync mode/Rollout; Rollout & mode tile humanizes sync mode.
    expect(host.querySelector('header')?.textContent).not.toContain('Sync mode:')
    expect(host.querySelector('header')?.textContent).not.toContain('Rollout:')
    expect(host.querySelector('header')?.textContent).toContain('1 drifted')
    expect(host.textContent).toContain('Continuous, with drift detection')
    expect(host.textContent).toContain('Updates are failing on fleet/spoke-a. 1 cluster is waiting for a rollout slot.')
    // Explain targeting sits in the tab bar row on the right.
    const tabBarRow = host.querySelector('[aria-label="Profile view"]')!.parentElement!
    expect(tabBarRow.textContent).toContain('Explain targeting')

    // Switching to Config keeps the Rollout halted banner visible.
    const configBtn = [...host.querySelectorAll('button')].find(el => el.textContent === 'Config')!
    await act(async () => configBtn.click())
    expect(host.textContent).toContain('Rollout halted')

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
  const emptyClient = createTestClient(true, false, true)
  emptyClient.setQueryData(
    ['sveltos', 'profile', '/api', 'clusterprofiles', '', 'prod-only', '', '', 50, '', ''],
    {
      pages: [makeDetail({
        name: 'prod-only',
        worst: undefined,
        boardState: undefined,
        counts: { total: 0 },
        targetCount: 0,
        targets: [],
        targetsTotal: 0,
      })],
      pageParams: [0],
    },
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

it('truncates long multi-line Rollout halted causes, omits tab-bar summary and tile Last applied, and formats templated chart versions', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const spokeB = { group: clusterGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' }
  const longFirstLine = `health check 'canary-ready' failed for Deployment apps/canary: ${'pod readiness probe timed out on endpoint /healthz; '.repeat(4)}`
  const fullReason = `${longFirstLine}\nsecond line with full diagnostics`
  const templateVersion = '{{ if eq .Cluster.metadata.labels.tier "1" }}6.17.0{{ else }}6.16.0{{ end }}'
  const detail = makeDetail({
    name: 'templated-canary',
    syncMode: 'Continuous',
    lastApplied: '2026-12-06T11:00:00Z',
    worst: 'failed',
    boardState: 'failed',
    deliveryLabel: '0/2 delivered · 1 failed · 1 waiting for rollout',
    rolloutHaltedBy: [targetRef],
    counts: { total: 2, failed: 1, waiting: 1, attention: 1 },
    targetCount: 2,
    targetsTotal: 2,
    source: { repositoryURL: 'https://stefanprodan.github.io/podinfo', chartName: 'podinfo/podinfo', chartVersion: 'version set per cluster' },
    specSummary: {
      helmCharts: [{
        repositoryName: 'podinfo',
        chartName: 'podinfo/podinfo',
        chartVersion: templateVersion,
        releaseNamespace: 'podinfo',
        releaseName: 'podinfo',
      }],
    },
    targets: [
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
      expect(host.textContent).toContain('Rollout halted')
    })

    // Rollout halted banner uses concise summary with clickable cluster link and no raw error text
    const clusterPinBtn = [...host.querySelectorAll('button')].find(el => el.textContent === 'fleet/spoke-a')!
    expect(clusterPinBtn).toBeDefined()
    const bannerText = clusterPinBtn.closest('span')!.textContent!
    expect(bannerText).toBe('Updates are failing on fleet/spoke-a. 1 cluster is waiting for a rollout slot.')
    expect(bannerText).not.toContain('second line with full diagnostics')

    // Item 2: Tab bar has no duplicate delivery summary text on the right
    const tabBarRow = host.querySelector('[aria-label="Profile view"]')!.parentElement!
    expect(tabBarRow.textContent).not.toContain('0/2 delivered')

    // Item 3: Header shows Last applied, Delivery tile does not repeat it
    expect(host.querySelector('header')?.textContent).toContain('Last applied')
    const lastAppliedMatches = host.textContent!.match(/Last applied/g) ?? []
    expect(lastAppliedMatches).toHaveLength(1)

    // Item 10: Header Deploys fact, Deploys tile, and Config tab show "version set per cluster" instead of raw template
    expect(host.querySelector('header')?.textContent).toContain('version set per cluster')
    expect(host.textContent).not.toContain('{{')
    const configBtn = [...host.querySelectorAll('button')].find(el => el.textContent === 'Config')!
    await act(async () => configBtn.click())
    expect(host.textContent).toContain('version set per cluster')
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
    worst: 'unknown',
    boardState: 'unknown',
    partial: true,
    deliveryLabel: 'Delivery count unknown · 2 unknown',
    counts: { total: 2, unknown: 2 },
    targetCount: 2,
    targetsTotal: 2,
    targets: [
      { ref: targetRef, state: 'unknown', features: [] },
      { ref: { group: clusterGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' }, state: 'unknown', features: [] },
    ],
  })
  const partialFailDetail = makeDetail({
    name: 'partial-fail-profile',
    syncMode: 'Continuous',
    worst: 'failed',
    boardState: 'failed',
    partial: true,
    deliveryLabel: 'Delivery count unknown · ≥1 failed · 1 unknown',
    counts: { total: 2, failed: 1, unknown: 1, attention: 1 },
    targetCount: 2,
    targetsTotal: 2,
    targets: [
      { ref: targetRef, state: 'failed', reason: 'chart missing', features: [] },
      { ref: { group: clusterGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' }, state: 'unknown', features: [] },
    ],
  })

  const client = createTestClient(true)
  client.setQueryData(
    ['sveltos', 'profile', '/api', 'clusterprofiles', '', 'unreadable-profile', 'fleet', '', 50, '', ''],
    { pages: [unknownDetail], pageParams: [0] },
  )
  client.setQueryData(
    ['sveltos', 'profile', '/api', 'clusterprofiles', '', 'partial-fail-profile', 'fleet', '', 50, '', ''],
    { pages: [partialFailDetail], pageParams: [0] },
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
    expect(host.textContent).toContain('≥1 cluster')
    expect(host.textContent).toContain('≥1 failed')
    expect(host.textContent).not.toContain('0/2 delivered')

    // Clicking the GitOps breadcrumb keeps ?namespaces=fleet
    const rootLink = [...host.querySelectorAll<HTMLButtonElement>('header button')].find(el => el.textContent === 'GitOps')!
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
    worst: 'failed',
    boardState: 'failed',
    partial: true,
    deliveryLabel: '0/2 delivered · 1 failed · 1 in progress',
    counts: { total: 2, failed: 1, provisioning: 1, attention: 1 },
    targetCount: 2,
    targetsTotal: 2,
    targets: [
      { ref: targetRef, state: 'failed', reason: 'chart missing', features: [] },
      { ref: { group: clusterGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' }, state: 'provisioning', features: [] },
    ],
  })

  const client = createTestClient(true)
  client.setQueryData(
    ['sveltos', 'profile', '/api', 'clusterprofiles', '', 'scoped-complete-profile', 'fleet', '', 50, '', ''],
    { pages: [scopedCompleteDetail], pageParams: [0] },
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
    expect(host.textContent).toContain('0/2 delivered')
    expect(host.textContent).toContain('1 cluster')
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

it('shows neutral None headline on healthy profiles in the Needs attention tile instead of 0 issues', () => {
  const client = createTestClient(true)
  client.setQueryData(
    ['sveltos', 'profile', '/api', 'clusterprofiles', '', 'platform-guardrails', '', '', 50, '', ''],
    {
      pages: [
        makeDetail({
          name: 'platform-guardrails',
          syncMode: 'ContinuousWithDriftDetection',
          counts: { total: 2, delivered: 2 },
          targetCount: 2,
          targetsTotal: 2,
          deliveryLabel: '2/2 delivered',
        }),
      ],
      pageParams: [0],
    },
  )
  const markup = renderToStaticMarkup(
    <MemoryRouter initialEntries={[`/gitops/detail/clusterprofiles/_/platform-guardrails?apiGroup=${group}`]}>
      <QueryClientProvider client={client}>
        <GitOpsView namespaces={[]} onOpenResource={vi.fn()} />
      </QueryClientProvider>
    </MemoryRouter>,
  )
  expect(markup).toContain('Needs attention')
  expect(markup).toContain('text-theme-text-secondary">None</div>')
  expect(markup).not.toContain('0 issues')
  expect(markup).not.toContain('text-emerald-700 dark:text-emerald-400">None</div>')
  client.clear()
})

it('labels dry-run profile header freshness as Last evaluated and titles the Plan tab cluster list as Per-cluster plans', () => {
  const client = createTestClient(true)
  client.setQueryData(
    ['sveltos', 'profile', '/api', 'clusterprofiles', '', 'guardrails-next', '', '', 50, '', ''],
    {
      pages: [
        makeDetail({
          name: 'guardrails-next',
          syncMode: 'DryRun',
          lastApplied: '2026-12-06T11:00:00Z',
          worst: 'dry-run',
          boardState: 'dry-run',
          deliveryLabel: 'Dry run · 1 target',
          counts: { total: 1, dryRun: 1 },
          targetCount: 1,
          targetsTotal: 1,
          targets: [
            {
              ref: targetRef,
              state: 'dry-run',
              features: [],
            },
          ],
        }),
      ],
      pageParams: [0],
    },
  )
  const markup = renderToStaticMarkup(
    <MemoryRouter initialEntries={[`/gitops/detail/clusterprofiles/_/guardrails-next?apiGroup=${group}`]}>
      <QueryClientProvider client={client}>
        <GitOpsView namespaces={[]} onOpenResource={vi.fn()} />
      </QueryClientProvider>
    </MemoryRouter>,
  )
  expect(markup).toContain('Last evaluated')
  expect(markup).not.toContain('Last applied')
  expect(markup).toContain('Per-cluster plans')
  // Clean dry-run profile header shows "Dry run" once (no duplicate beside the state badge).
  const cleanHeader = new DOMParser().parseFromString(markup, 'text/html').querySelector('h1')?.parentElement?.textContent ?? ''
  expect(cleanHeader.match(/Dry run/g)).toHaveLength(1)
  client.clear()

  // Dry-run profile with Would conflict shows a neutral "Dry run" badge next to "Would conflict" in the header.
  const conflictClient = createTestClient(true)
  conflictClient.setQueryData(
    ['sveltos', 'profile', '/api', 'clusterprofiles', '', 'guardrails-next', '', '', 50, '', ''],
    {
      pages: [
        makeDetail({
          name: 'guardrails-next',
          syncMode: 'DryRun',
          worst: 'wouldConflict',
          boardState: 'wouldConflict',
          deliveryLabel: 'Dry run · 1 would conflict',
          counts: { total: 1, wouldConflict: 1, attention: 1 },
          targetCount: 1,
          targetsTotal: 1,
          targets: [{ ref: targetRef, state: 'wouldConflict', features: [] }],
        }),
      ],
      pageParams: [0],
    },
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

it('keeps per-cluster plan rows collapsed when the summary card reports the same plan on every cluster', async () => {
  const dryConflictDetail = makeDetail({
    name: 'guardrails-next',
    syncMode: 'DryRun',
    modeNote: 'Dry run · nothing applied',
    worst: 'wouldConflict',
    boardState: 'wouldConflict',
    deliveryLabel: 'Dry run · nothing applied · 2 would conflict',
    counts: { total: 2, wouldConflict: 2, attention: 2 },
    targetCount: 2,
    targetsTotal: 2,
    targets: [
      {
        ref: { group: clusterGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
        state: 'wouldConflict',
        reason: 'ConfigMap platform-guardrails/guardrails would conflict with another profile',
        modeNote: 'Dry run · nothing applied',
        summaryRef: { namespace: 'fleet', name: 'guardrails-next-sveltos-spoke-a', uid: 'sum-a' },
        features: [{ featureID: 'Resources', status: 'Dry run', failing: false }],
      },
      {
        ref: { group: clusterGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' },
        state: 'wouldConflict',
        reason: 'ConfigMap platform-guardrails/guardrails would conflict with another profile',
        modeNote: 'Dry run · nothing applied',
        summaryRef: { namespace: 'fleet', name: 'guardrails-next-sveltos-spoke-b', uid: 'sum-b' },
        features: [{ featureID: 'Resources', status: 'Dry run', failing: false }],
      },
    ],
  })
  const samePlanOverview = {
    ...dryConflictDetail,
    planOverview: [
      {
        hash: 'same-conflict-plan',
        summary: '1 conflict · 2 creates',
        entriesTotal: 1,
        entries: [{ source: 'resources', action: 'Conflict', ref: { kind: 'ConfigMap', namespace: 'platform-guardrails', name: 'guardrails' } }],
        targetsTotal: 2,
        targets: [
          { group: clusterGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
          { group: clusterGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' },
        ],
      },
    ],
    planUnavailableCount: 0,
  }
  const requests: string[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://radar.example')
    requests.push(url.pathname + url.search)
    if (url.searchParams.get('include') === 'plan-overview') return Response.json(samePlanOverview)
    return Response.json(dryConflictDetail)
  }))

  const client = createTestClient(true, true)
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={[`/gitops/detail/clusterprofiles/_/guardrails-next?apiGroup=${group}`]}>
        <QueryClientProvider client={client}>
          <GitOpsView namespaces={[]} onOpenResource={vi.fn()} />
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('Same reported plan on 2 clusters')
    })
    // Per-cluster plan rows must stay collapsed when every cluster shares the summary plan.
    expect(host.querySelectorAll('button[aria-expanded="true"]').length).toBe(0)
    expect(host.querySelectorAll('button[aria-expanded="false"][aria-label^="Show details for"]').length).toBe(2)
    expect(requests.some(u => u.includes('include=evidence'))).toBe(false)
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
    vi.unstubAllGlobals()
  }
})
