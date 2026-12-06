// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { expect, it, vi } from 'vitest'
import { SVELTOS_CLUSTER_GROUP, SVELTOS_CONFIG_GROUP, type SveltosProfileDetail } from '@skyhook-io/k8s-ui'
import { GitOpsView } from './GitOpsView'

const group = SVELTOS_CONFIG_GROUP
const clusterGroup = SVELTOS_CLUSTER_GROUP
const targetRef = { group: clusterGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }

vi.mock('../ui/CodeViewer', () => ({
  CodeViewer: ({ code }: { code: string }) => <pre>{code}</pre>,
}))

function createTestClient(sveltosDelivery = true) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['capabilities'], { features: { sveltosDelivery } })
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
      [`${group}/clustersummaries`]: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
    },
    ...overrides,
  }
}

it.each([
  { kind: 'ClusterProfile' as const, plural: 'clusterprofiles', namespace: '' },
  { kind: 'Profile' as const, plural: 'profiles', namespace: 'fleet' },
])('opens $kind from one /api/sveltos/profiles request and fetches raw YAML lazily only on Spec/YAML tabs', async ({ kind, plural, namespace }) => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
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
    await act(async () => button('fleet/spoke-a').click())
    expect(onOpenResource).toHaveBeenCalledWith({ kind: 'sveltosclusters', group: clusterGroup, namespace: 'fleet', name: 'spoke-a' })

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

it('shows the controller suspension reason in the detail header when targets were not evaluated', () => {
  const name = 'experimental-flags'
  const client = createTestClient(true)
  client.setQueryData(
    ['sveltos', 'profile', '/api', 'clusterprofiles', '', name, '', '', 0, 50, '', ''],
    makeDetail({
      name,
      paused: true,
      pauseAnnotationPresent: false,
      pauseState: 'suspended',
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
