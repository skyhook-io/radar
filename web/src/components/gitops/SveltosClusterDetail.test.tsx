// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { Link, MemoryRouter } from 'react-router-dom'
import { expect, it, vi } from 'vitest'
import {
  SVELTOS_CAPI_GROUP,
  SVELTOS_CLUSTER_GROUP,
  SVELTOS_CONFIG_GROUP,
} from '@skyhook-io/k8s-ui'
import type { SveltosClusterDetail } from '@skyhook-io/k8s-ui/types/sveltos'
import { ApiError } from '../../api/client'
import { GitOpsView } from './GitOpsView'
import { sveltosReadError, sveltosReadRetry } from './sveltos-detail-host'

const configGroup = SVELTOS_CONFIG_GROUP
const registrationGroup = SVELTOS_CLUSTER_GROUP
const capiGroup = SVELTOS_CAPI_GROUP
type CoverageScope = { type: 'all_namespaces' | 'cluster' } | { type: 'namespaces'; namespaces: { count: number; names: string[] } }
const fleetScope: CoverageScope = { type: 'namespaces', namespaces: { count: 1, names: ['fleet'] } }
const complete = (scope: CoverageScope) => ({
  status: 'complete' as const,
  scope,
  read: scope,
  gaps: [],
})

vi.mock('../ui/CodeViewer', () => ({
  CodeViewer: ({ code }: { code: string }) => <pre>{code}</pre>,
}))

function makeClusterDetail({
  name = 'spoke-a',
  capi = false,
  denyProfiles = false,
}: { name?: string; capi?: boolean; denyProfiles?: boolean } = {}): SveltosClusterDetail {
  if (capi) {
    return {
      context: 'eks-mgmt',
      registration: {
        ref: { group: capiGroup, kind: 'Cluster', namespace: 'fleet', name, uid: `uid-${name}` },
        profileCount: 1,
        delivery: {
          bucket: 'delivered',
          state: 'delivered',
          badgeLabel: 'Delivered',
          badgeSeverity: 'success',
          breakdown: '1/1 delivered',
          certainty: 'exact',
          counts: { total: 1, delivered: 1 },
        },
      },
      profiles: { items: [
        {
          profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'canary-config' },
          targetDelivery: { ref: { group: 'lib.projectsveltos.io', kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }, state: 'delivered' },
        },
      ], total: 1 },
      coverage: {
        clusterprofiles: complete({ type: 'cluster' }),
        profiles: complete(fleetScope),
        clustersummaries: complete(fleetScope),
      },
    }
  }

  if (name === 'spoke-b') {
    return {
      context: 'eks-mgmt',
      registration: {
        ref: { group: registrationGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b', uid: 'uid-spoke-b' },
        apiVersion: `${registrationGroup}/v1beta1`,
        labels: { env: 'demo', region: 'us-west-2' },
        ready: true,
        connectionStatus: 'Healthy',
        kubernetesVersion: 'v1.37.1-eks-91f89a9',
        profileCount: 2,
        profilesPartial: denyProfiles,
        delivery: {
          bucket: 'failed',
          state: 'failed',
          badgeLabel: 'Failed',
          badgeSeverity: 'error',
          breakdown: denyProfiles ? 'Delivery unknown · ≥1 failed · ≥1 in progress' : '0/2 delivered · 1 failed · 1 in progress',
          certainty: denyProfiles ? 'lower_bound' : 'exact',
          counts: { total: 2, failed: 1, provisioning: 1 },
        },
        partial: denyProfiles,
      },
      profiles: { items: [
        {
          profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'podinfo' },
          targetDelivery: { ref: { group: 'lib.projectsveltos.io', kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }, state: 'failed', reason: 'podinfo/podinfo: no chart version found for podinfo-99.0.0' },
        },
        {
          profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'podinfo-monitoring' },
          targetDelivery: { ref: { group: 'lib.projectsveltos.io', kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }, state: 'blocked', reason: 'ClusterProfile podinfo is a dependency' },
        },
      ], total: 2 },
      partial: denyProfiles,
      coverage: {
        clusterprofiles: complete({ type: 'cluster' }),
        profiles: denyProfiles
          ? { status: 'partial', scope: fleetScope, gaps: [{ code: 'user_forbidden', namespaces: { count: 1, names: ['fleet'] } }] }
          : complete(fleetScope),
        clustersummaries: complete(fleetScope),
      },
    }
  }

  return {
    context: 'eks-mgmt',
    registration: {
      ref: { group: registrationGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a', uid: 'uid-spoke-a' },
      apiVersion: `${registrationGroup}/v1beta1`,
      labels: { env: 'demo', region: 'us-east-1', tier: '1' },
      ready: true,
      connectionStatus: 'Healthy',
      kubernetesVersion: 'v1.37.1-eks-91f89a9',
      profileCount: 3,
      delivery: {
        bucket: 'failed',
        state: 'failed',
        badgeLabel: 'Failed',
        badgeSeverity: 'error',
        breakdown: '0/3 delivered · 2 failed · 1 conflict',
        certainty: 'exact',
        counts: { total: 3, failed: 2, conflict: 1 },
      },
    },
    profiles: { items: [
      {
        profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'canary-config' },
        targetDelivery: { ref: { group: 'lib.projectsveltos.io', kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }, state: 'failed', reason: "Resources: health check 'canary-ready' for feature Resources failed" },
      },
      {
        profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'tier1-observability' },
        targetDelivery: { ref: { group: 'lib.projectsveltos.io', kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }, state: 'failed', reason: 'Resources: apply failed' },
      },
      {
        profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'podinfo-rival' },
        targetDelivery: { ref: { group: 'lib.projectsveltos.io', kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }, state: 'conflict', reason: 'podinfo/podinfo: ClusterSummary podinfo-sveltos-spoke-a managing it' },
      },
    ], total: 3 },
    coverage: {
      clusterprofiles: complete({ type: 'cluster' }),
      profiles: complete(fleetScope),
      clustersummaries: complete(fleetScope),
    },
  }
}

async function renderCluster({
  name = 'spoke-a',
  capi = false,
  denyProfiles = false,
  pendingReads = 0,
  sveltos = true,
  capabilitiesPending = false,
  tooLarge = false,
  detailOverride,
  appliedOverride,
  explainOverride,
}: {
  name?: string
  capi?: boolean
  denyProfiles?: boolean
  pendingReads?: number
  sveltos?: boolean
  capabilitiesPending?: boolean
  tooLarge?: boolean
  detailOverride?: Partial<SveltosClusterDetail>
  appliedOverride?: Partial<SveltosClusterDetail>
  explainOverride?: Record<string, unknown>
} = {}) {
  const baseDetail = makeClusterDetail({ name, capi, denyProfiles })
  const detail: SveltosClusterDetail = {
    ...baseDetail,
    ...detailOverride,
    registration: { ...baseDetail.registration, ...detailOverride?.registration },
  }
  const clusterType = capi ? 'capi' : 'sveltos'
  const rawYAML = {
    apiVersion: `${capi ? capiGroup : registrationGroup}/v1beta1`,
    kind: capi ? 'Cluster' : 'SveltosCluster',
    metadata: { name, namespace: 'fleet' },
  }
  const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://radar.example')
    if (url.pathname === `/api/sveltos/clusters/${clusterType}/fleet/${name}`) {
      if (url.searchParams.get('include') === 'applied') {
        return Response.json({
          ...detail,
          ...appliedOverride,
          coverage: { ...detail.coverage, ...appliedOverride?.coverage },
        })
      }
      if (pendingReads > 0) {
        pendingReads--
        return Response.json({ error: 'Syncing', error_code: 'kind_sync_pending' }, { status: 503 })
      }
      if (tooLarge) {
        return Response.json({ error: 'Cluster detail exceeds response size budget', error_code: 'list_too_large' }, { status: 400 })
      }
      return Response.json(detail)
    }
    if (url.pathname.startsWith('/api/sveltos/profiles/') && url.pathname.endsWith('/targeting') && explainOverride) {
      return Response.json(explainOverride)
    }
    if (!capi && url.pathname === `/api/resources/sveltosclusters/fleet/${name}` && url.searchParams.get('group') === registrationGroup) {
      return Response.json({ resource: rawYAML })
    }
    if (capi && url.pathname === `/api/resources/clusters/fleet/${name}` && url.searchParams.get('group') === capiGroup) {
      return Response.json({ error: 'Forbidden' }, { status: 403 })
    }
    return Response.json({ error: 'Unexpected request' }, { status: 404 })
  })
  vi.stubGlobal('fetch', fetchMock)
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  if (!capabilitiesPending) {
    client.setQueryData(['capabilities'], { features: sveltos ? { sveltos: true } : {} })
    client.setQueryData(['version-check', '/api'], { currentVersion: sveltos ? 'dev' : 'v1.22.0' })
  }
  const onOpenResource = vi.fn()
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  const group = capi ? capiGroup : registrationGroup
  const path = `/gitops/detail/${capi ? 'clusters' : 'sveltosclusters'}/fleet/${name}?apiGroup=${group}`
  await act(async () => root.render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={client}>
        <Link to={`?apiGroup=${group}&unrelated=1`}>Change query</Link>
        <GitOpsView namespaces={['other']} onOpenResource={onOpenResource} />
      </QueryClientProvider>
    </MemoryRouter>,
  ))
  return {
    host,
    client,
    onOpenResource,
    fetch: fetchMock,
    async click(label: string) {
      const button = [...host.querySelectorAll('button')].find(el => el.textContent === label || el.getAttribute('aria-label') === label)!
      await act(async () => button.click())
    },
    async contains(text: string) {
      await vi.waitFor(async () => {
        await act(async () => {})
        expect(host.textContent).toContain(text)
      })
    },
    async cleanup() {
      await act(async () => root.unmount())
      host.remove()
      client.clear()
      vi.unstubAllGlobals()
    },
  }
}

it('shows cluster facts and worst-first profiles from one cluster endpoint and fetches YAML only when opened', async () => {
  const page = await renderCluster()
  try {
    await page.contains('In conflict')
    expect(page.host.textContent).toContain('Connected')
    expect(page.host.textContent).toContain('v1.37.1-eks-91f89a9')
    expect(page.host.textContent).toContain('region=us-east-1')
    const profileLinks = [...page.host.querySelectorAll('li a')]
    expect(profileLinks.slice(0, 3).map(link => link.textContent)).toEqual(['canary-config', 'tier1-observability', 'podinfo-rival'])
    expect(profileLinks[0].getAttribute('href')).toBe(`/gitops/detail/clusterprofiles/_/canary-config?apiGroup=${configGroup}&target=sveltos%2Ffleet%2Fspoke-a`)
    expect(page.host.textContent).toContain("health check 'canary-ready'")
    // Only one /api/sveltos/clusters request; zero raw resource requests on Profiles tab.
    expect(page.fetch.mock.calls.map(([url]) => new URL(String(url), 'http://radar.example').pathname)).toEqual([
      '/api/sveltos/clusters/sveltos/fleet/spoke-a',
    ])

    await page.click('YAML')
    await page.contains('kind: SveltosCluster')
    expect(page.fetch.mock.calls.map(([url]) => new URL(String(url), 'http://radar.example').pathname)).toEqual([
      '/api/sveltos/clusters/sveltos/fleet/spoke-a',
      '/api/resources/sveltosclusters/fleet/spoke-a',
    ])
  } finally {
    await page.cleanup()
  }
})

it.each([
  [404, 'Cluster registration for fleet/spoke-a wasn’t found.'],
  [403, 'Your account can’t read cluster registration for fleet/spoke-a.'],
  [429, 'Cluster registration for fleet/spoke-a is temporarily unavailable. Try again.'],
])('explains a %s read failure using the caller’s target and a plain-language reason', (status, message) => {
  const error = new ApiError('Raw controller error', status)
  expect(sveltosReadError(error, 'Cluster registration', 'fleet/spoke-a')).toBe(message)
  expect(Boolean(sveltosReadRetry(error, vi.fn()))).toBe(status === 429)
})

it('keeps the last cluster response after a failed poll and retries from the stale notice', async () => {
  const page = await renderCluster()
  try {
    await page.contains('tier1-observability')
    page.fetch.mockImplementationOnce(async () => Response.json({
      error: 'Cluster detail exceeds response size budget', error_code: 'list_too_large',
    }, { status: 400 }))
    await act(async () => {
      await page.client.refetchQueries({ queryKey: ['sveltos', 'cluster'] })
    })
    await page.contains('Could not refresh. Cluster detail exceeds response size budget')
    expect(page.host.textContent).toContain('tier1-observability')
    expect(page.host.textContent).toContain('Last updated')

    const reads = page.fetch.mock.calls.length
    await page.click('Retry')
    await vi.waitFor(() => {
      expect(page.fetch.mock.calls.length).toBeGreaterThan(reads)
      expect(page.host.textContent).not.toContain('Could not refresh.')
    })
  } finally {
    await page.cleanup()
  }
})

it('keeps readable delivery visible when a profile read is denied', async () => {
  const page = await renderCluster({ name: 'spoke-b', denyProfiles: true })
  try {
    await page.contains("Radar couldn't read all Profiles in fleet")
    expect(page.host.textContent).toContain('podinfoClusterProfileFailed')
    expect(page.host.textContent).toContain('podinfo-monitoringClusterProfileBlocked')
    expect(page.host.textContent).toContain('podinfo is a dependency')
    await page.contains('Partial profile coverage')
    expect(page.host.textContent).toContain('Delivery unknown')
  } finally {
    await page.cleanup()
  }
})

it('keeps the selected tab when an unrelated search parameter changes', async () => {
  const page = await renderCluster()
  try {
    await page.contains('In conflict')
    await page.click('YAML')
    await page.contains('kind: SveltosCluster')
    await act(async () => page.host.querySelector<HTMLAnchorElement>('a[href*="unrelated="]')!.click())
    expect(page.host.querySelector('[role="tablist"][aria-label="Cluster view"] [role="tab"][aria-selected="true"]')?.textContent).toBe('YAML')
  } finally {
    await page.cleanup()
  }
})

it('retries pending informer responses on a deep link', async () => {
  vi.useFakeTimers()
  const page = await renderCluster({ pendingReads: 2 })
  try {
    await act(async () => { await vi.advanceTimersByTimeAsync(15_000) })
    expect(page.fetch.mock.calls.filter(([url]) => String(url).includes('/api/sveltos/clusters/sveltos/fleet/spoke-a'))).toHaveLength(3)
    expect(page.host.textContent).toContain('canary-config')
  } finally {
    await page.cleanup()
    vi.useRealTimers()
  }
})

it('shows unknown connection and capi target links for a CAPI cluster without calling raw CAPI GET on Profiles tab', async () => {
  const page = await renderCluster({ capi: true })
  try {
    await page.contains('canary-config')
    const headerBadges = [...page.host.querySelector('h1')!.closest('.border-b')!.querySelectorAll('.badge')]
    expect(headerBadges.map(badge => badge.textContent)).toContain('Unknown')
    const profile = [...page.host.querySelectorAll('li a')].find(link => link.textContent === 'canary-config')
    expect(profile?.getAttribute('href')).toContain('target=capi%2Ffleet%2Fspoke-a')
    expect(page.fetch.mock.calls.map(([url]) => new URL(String(url), 'http://radar.example').pathname)).toEqual([
      '/api/sveltos/clusters/capi/fleet/spoke-a',
    ])
  } finally {
    await page.cleanup()
  }
})

it('shows the upgrade note when features.sveltos is absent and handles list_too_large cleanly', async () => {
  const older = await renderCluster({ sveltos: false })
  try {
    await older.contains('Sveltos views need a newer Radar')
    expect(older.fetch).not.toHaveBeenCalled()
  } finally {
    await older.cleanup()
  }

  const oversized = await renderCluster({ tooLarge: true })
  try {
    await oversized.contains('Cluster detail too large to show')
    await oversized.contains('Open resource')
  } finally {
    await oversized.cleanup()
  }
})

it('shows unreadable, notRegistered, and unknown registration states while keeping targeting profiles visible', async () => {
  const unreadable = await renderCluster({
    detailOverride: {
      registration: {
        ref: { group: registrationGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
        registrationState: 'unreadable',
        ready: undefined,
        connectionStatus: undefined,
      },
    },
  })
  try {
    await unreadable.contains('Not readable')
    expect(unreadable.host.textContent).toContain('Cluster registration could not be read')
    expect(unreadable.host.textContent).toContain('canary-config')
  } finally {
    await unreadable.cleanup()
  }

  const absent = await renderCluster({
    detailOverride: {
      registration: {
        ref: { group: registrationGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
        registrationState: 'not_registered',
        ready: undefined,
        connectionStatus: undefined,
      },
    },
  })
  try {
    await absent.contains('Not registered')
    expect(absent.host.textContent).toContain('No cluster registration object exists')
    expect(absent.host.textContent).toContain('canary-config')
  } finally {
    await absent.cleanup()
  }

  const unknown = await renderCluster({
    detailOverride: {
      registration: {
        ref: { group: registrationGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
        registrationState: 'unknown',
        ready: undefined,
        connectionStatus: undefined,
      },
    },
  })
  try {
    await unknown.contains('API discovery was incomplete')
    expect(unknown.host.textContent).toContain('Registration:Unknown')
    expect(unknown.host.textContent).toContain('canary-config')
  } finally {
    await unknown.cleanup()
  }
})

it('renders paused unevaluated profiles count instead of claiming no profiles target the cluster', async () => {
  const page = await renderCluster({
    detailOverride: {
      profiles: { items: [], total: 0 },
      registration: {
        ref: { group: registrationGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a', uid: 'uid-spoke-a' },
        ready: true,
        connectionStatus: 'Healthy',
        labels: { env: 'staging' },
        profileCount: 0,
        profilesPartial: false,
        unevaluatedProfiles: 2,
      },
    },
  })
  try {
    await page.contains("2 paused profiles' targets not evaluated.")
    expect(page.host.textContent).not.toContain('No profiles target this cluster.')
    expect(page.host.textContent).toContain('Registration labelsenv=staging')
  } finally {
    await page.cleanup()
  }
})

it('lists populated Applied profiles first with kind badges, folds empty profiles into one linked line, and describes recorded inventory', async () => {
  const page = await renderCluster({
    appliedOverride: {
      applied: { items: [
        { profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', name: 'preview' }, appliedState: 'recorded',   },
        { profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', name: 'podinfo-monitoring' }, appliedState: 'no_profile_group',   },
        {
          profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', name: 'baseline' },
          appliedState: 'recorded',
          resources: { items: [{ ref: { group: '', kind: 'ConfigMap', namespace: 'apps', name: 'settings' } }], total: 1 },
        },
        { profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', name: 'other-owner' }, appliedState: 'owner_mismatch',    unavailable: 'The record belongs to a different profile with this name.' },
      ], total: 4 + 2 },
      coverage: {
        clusterconfigurations: complete(fleetScope),
      },
    },
  })
  try {
    await page.contains('In conflict')
    await page.click('Applied')
    await page.contains('Previously applied objects recorded by Sveltos.')
    // Populated profile renders before empty profiles, with kind badge before profile link.
    const text = page.host.textContent ?? ''
    expect(text.indexOf('ClusterProfilebaseline')).toBeLessThan(text.indexOf('Nothing recorded for:'))
    expect(text).toContain('Nothing recorded for: preview, podinfo-monitoring')
    expect(text).not.toContain('Sveltos recorded nothing for this profile here.')
    const emptyLinks = [...page.host.querySelectorAll('a')].filter(a => a.textContent === 'preview' || a.textContent === 'podinfo-monitoring')
    expect(emptyLinks).toHaveLength(2)

    expect(text).toContain('Owner mismatch')
    expect(text).toContain('The record belongs to a different profile with this name.')
    expect(text).toContain("2 more profiles applied objects here but didn't fit the response size limit.")
  } finally {
    await page.cleanup()
  }
})

it('fetches applied objects lazily and links Local objects while capabilities are pending', async () => {
  const page = await renderCluster({
    capabilitiesPending: true,
    appliedOverride: {
      applied: { items: [
        {
          profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', name: 'apps' },
          appliedState: 'recorded',
          charts: { items: [{ releaseNamespace: 'apps', releaseName: 'web',  chartVersion: '1.2.3' }], total: 1 },
          resources: { items: [
            { ref: { group: '', kind: 'ConfigMap', namespace: 'fleet', name: 'local-cm' },     deploymentType: 'Local' },
            { ref: { group: 'apps', kind: 'Deployment', namespace: 'apps', name: 'remote-dep' },     deploymentType: 'Remote' },
          ], total: 2 },
        },
      ], total: 1 },
      coverage: {
        clusterconfigurations: complete(fleetScope),
      },
    },
  })
  try {
    await page.contains('In conflict')
    // No include=applied fetch before clicking the Applied tab.
    expect(page.fetch.mock.calls.some(([url]) => String(url).includes('include=applied'))).toBe(false)

    await page.click('Applied')
    await page.contains('Helm release apps/web')
    expect(page.fetch.mock.calls.some(([url]) => String(url).includes('include=applied'))).toBe(true)
    expect(page.host.textContent).toContain('on the management cluster')
    expect(page.host.textContent).toContain('apps/remote-dep')

    // Local resource is a clickable button wired to onOpenResource; remote resource is plain text.
    const localBtn = [...page.host.querySelectorAll('button')].find(el => el.textContent === 'fleet/local-cm')
    expect(localBtn).toBeDefined()
    expect([...page.host.querySelectorAll('button')].find(el => el.textContent === 'apps/remote-dep')).toBeUndefined()
    await act(async () => localBtn!.click())
    expect(page.onOpenResource).toHaveBeenCalledWith(expect.objectContaining({
      kind: 'configmaps',
      namespace: 'fleet',
      name: 'local-cm',
    }))
  } finally {
    await page.cleanup()
  }
})

it('loads a recorded targeting explanation only when requested', async () => {
  const clusterRef = { group: registrationGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }
  const page = await renderCluster({
    explainOverride: {
      explanation: {
        ref: clusterRef,
        verdict: 'match',
        reason: 'Cluster matches the selector',
        recorded: 'match',
        targetDelivery: { ref: clusterRef, state: 'failed', reason: "health check 'canary-ready' failed" },
        checks: { items: [{ result: 'match', kind: 'selector', text: 'Cluster is ready' }], total: 1 },
      },
      coverage: {},
    },
  })
  try {
    await page.contains('In conflict')
    // Zero targeting requests before any disclosure opens.
    expect(page.fetch.mock.calls.some(([url]) => String(url).includes('/targeting?'))).toBe(false)

    // Expand a recorded targeting profile -> shows delivery diagnostics first, then "Why targeted?" triggers lazy targeting fetch.
    await page.click('Show delivery details for canary-config')
    expect(page.host.textContent).toContain("health check 'canary-ready'")
    expect(page.fetch.mock.calls.some(([url]) => String(url).includes('/targeting?'))).toBe(false)

    await page.click('Why targeted?')
    await page.contains('Target recorded')
    expect(page.fetch.mock.calls.some(([url]) => String(url).includes('/api/sveltos/profiles/clusterprofiles/_/canary-config/targeting?target=sveltos%2Ffleet%2Fspoke-a'))).toBe(true)
  } finally {
    await page.cleanup()
  }
})

it('shows shared header breadcrumbs, worst delivery badge, Labels disclosure, Open resource, and unreadable applied group state', async () => {
  const page = await renderCluster({
    appliedOverride: {
      applied: { items: [
        { profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', name: 'restricted-app' }, appliedState: 'unavailable',    unavailable: 'RBAC denied' },
      ], total: 1 },
      coverage: {
        clusterconfigurations: complete(fleetScope),
      },
    },
  })
  try {
    await page.contains('In conflict')
    const headerText = page.host.querySelector('h1')?.closest('.border-b')?.textContent ?? ''
    expect(headerText).toContain('GitOps/Clusters/fleet/spoke-a')
    expect(headerText).toContain('Connected')
    expect(headerText).toContain('Failed')
    expect(headerText).toContain('Sveltos · SveltosCluster')
    expect(headerText).toContain('Labels (3)')

    await page.click('Open resource')
    expect(page.onOpenResource).toHaveBeenCalledWith(expect.objectContaining({
      kind: 'sveltosclusters',
      group: registrationGroup,
      namespace: 'fleet',
      name: 'spoke-a',
    }))

    await page.click('Applied')
    await page.contains("Radar couldn't read the applied record: RBAC denied")
  } finally {
    await page.cleanup()
  }
})

it('shows budget-shortened message instead of recorded nothing when an Applied group has nonzero total but zero returned rows', async () => {
  const page = await renderCluster({
    appliedOverride: {
      applied: { items: [
        {
          profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', name: 'big-app' },
          appliedState: 'recorded',
          resources: { items: [], total: 5 },
          charts: { items: [], total: 0 },
        },
      ], total: 1 },
      coverage: {
        clusterconfigurations: complete(fleetScope),
      },
    },
  })
  try {
    await page.contains('In conflict')
    await page.click('Applied')
    await page.contains('5 objects recorded; not shown here because the response was shortened.')
    expect(page.host.textContent).not.toContain('Nothing recorded for:')
  } finally {
    await page.cleanup()
  }
})

it('shows read-error state in expanded managed-cluster profile rows when evidence fetch fails', async () => {
  const failingPage = await renderCluster({ sveltos: true })
  try {
    await failingPage.contains('In conflict')
    const expandBtn = failingPage.host.querySelector<HTMLButtonElement>('button[aria-label*="canary-config"]')!
    await act(async () => expandBtn.click())
    await failingPage.contains('Applied objects unavailable:')
  } finally {
    await failingPage.cleanup()
  }
})
