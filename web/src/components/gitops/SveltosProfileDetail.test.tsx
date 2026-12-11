// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { expect, it, vi } from 'vitest'
import { SVELTOS_CAPI_GROUP, SVELTOS_CLUSTER_GROUP, SVELTOS_CONFIG_GROUP, type SveltosProfileDetail } from '@skyhook-io/k8s-ui'
import { GitOpsView } from './GitOpsView'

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
    const targetLink = Array.from(host.querySelectorAll('a')).find(link => link.textContent === 'fleet/spoke-a')
    expect(targetLink?.getAttribute('href')).toBe(
      `/gitops/detail/${capi ? 'clusters' : 'sveltosclusters'}/fleet/spoke-a?apiGroup=${capi ? capiGroup : clusterGroup}`,
    )

    // Opening Spec lazily fetches /api/resources/... once.
    await act(async () => button('Spec').click())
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

it('shows the controller suspension reason and Suspended reconciliation label when targets were not evaluated', () => {
  const name = 'experimental-flags'
  const client = createTestClient(true)
  client.setQueryData(
    ['sveltos', 'profile', '/api', 'clusterprofiles', '', name, '', '', 50, '', ''],
    {
      pages: [
        makeDetail({
          name,
          paused: true,
          pauseAnnotationPresent: false,
          pauseState: 'suspended',
          reconciliationLabel: 'Suspended',
          targetsNotEvaluated: true,
          deliveryLabel: 'Paused · targets not evaluated',
          worst: undefined,
          boardState: undefined,
          counts: { total: 0 },
          targetCount: 0,
          targets: [],
          targetsTotal: 0,
          specSummary: { suspensionReason: 'ClusterProfile is paused' },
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
  expect(page.querySelector('header')?.textContent).toContain('ClusterProfile is paused')
  expect(page.querySelector('header')?.textContent).toContain('Suspended')
  expect(page.querySelector('header')?.textContent).not.toContain('ReconciliationPaused')
  expect(page.body.textContent).toContain('Paused · targets not evaluated')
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
      expect(host.textContent).toContain('0/2 delivered · 1 failed · 1 not started')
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
        hash: 'h-1',
        summary: '1 update',
        entries: [{ source: 'Resources', action: 'Update', kind: 'ConfigMap', namespace: 'apps', name: 'quotas' }],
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
          hash: 'h-1',
          summary: '1 update',
          entries: [{ source: 'Resources', action: 'Update', kind: 'ConfigMap', namespace: 'apps', name: 'quotas', diff: '--- a\n+++ b\n' }],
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
      expect(host.textContent).toContain('Same reported plan on all 2 clusters')
    })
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
      expect(host.textContent).toContain('Dry run · nothing applied')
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
      const btn = [...host.querySelectorAll('button')].find(el => el.textContent === 'Why isn’t a cluster targeted?')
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
      const btn = [...olderHost.querySelectorAll('button')].find(el => el.textContent === 'Why isn’t a cluster targeted?')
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
      const btn = [...host.querySelectorAll('button')].find(el => el.textContent === 'Why isn’t a cluster targeted?')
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
