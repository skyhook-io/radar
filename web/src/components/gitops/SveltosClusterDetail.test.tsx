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
  type SveltosClusterDetail,
} from '@skyhook-io/k8s-ui'
import { GitOpsView } from './GitOpsView'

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
        ref: { group: capiGroup, kind: 'Cluster', namespace: 'fleet', name },
        registered: false,
        profileCount: 1,
        counts: { total: 1, delivered: 1 },
        deliveryLabel: '1 delivered',
      },
      profiles: [
        {
          kind: 'ClusterProfile',
          namespace: '',
          name: 'canary-config',
          state: 'delivered',
        },
      ],
      profilesTotal: 1,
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
        ref: { group: registrationGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' },
        apiVersion: `${registrationGroup}/v1beta1`,
        labels: { env: 'demo', region: 'us-west-2' },
        registered: true,
        ready: true,
        disconnected: false,
        connectionStatus: 'Healthy',
        kubernetesVersion: 'v1.37.1-eks-91f89a9',
        profileCount: 2,
        profilesPartial: denyProfiles,
        counts: { total: 2, failed: 1, blocked: 1, attention: 1 },
        deliveryLabel: denyProfiles ? '≥1 failed · ≥1 blocked' : '1 failed · 1 blocked',
        hasDeliveryProblem: true,
        partial: denyProfiles,
      },
      profiles: [
        {
          kind: 'ClusterProfile',
          namespace: '',
          name: 'podinfo',
          state: 'failed',
          reason: 'podinfo/podinfo: no chart version found for podinfo-99.0.0',
        },
        {
          kind: 'ClusterProfile',
          namespace: '',
          name: 'podinfo-monitoring',
          state: 'blocked',
          reason: 'ClusterProfile podinfo is a dependency',
        },
      ],
      profilesTotal: 2,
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
      ref: { group: registrationGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
      apiVersion: `${registrationGroup}/v1beta1`,
      labels: { env: 'demo', region: 'us-east-1', tier: '1' },
      registered: true,
      ready: true,
      disconnected: false,
      connectionStatus: 'Healthy',
      kubernetesVersion: 'v1.37.1-eks-91f89a9',
      profileCount: 3,
      counts: { total: 3, failed: 2, conflict: 1, attention: 3 },
      deliveryLabel: '2 failed · 1 in conflict',
      hasDeliveryProblem: true,
    },
    profiles: [
      {
        kind: 'ClusterProfile',
        namespace: '',
        name: 'canary-config',
        state: 'failed',
        reason: "Resources: health check 'canary-ready' for feature Resources failed",
      },
      {
        kind: 'ClusterProfile',
        namespace: '',
        name: 'tier1-observability',
        state: 'failed',
        reason: 'Resources: apply failed',
      },
      {
        kind: 'ClusterProfile',
        namespace: '',
        name: 'podinfo-rival',
        state: 'conflict',
        reason: 'podinfo/podinfo: ClusterSummary podinfo-sveltos-spoke-a managing it',
      },
    ],
    profilesTotal: 3,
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
  sveltosDelivery = true,
  sveltosClusters = true,
  sveltosEvidence = true,
  capabilitiesPending = false,
  tooLarge = false,
  detailOverride,
  appliedOverride,
}: {
  name?: string
  capi?: boolean
  denyProfiles?: boolean
  pendingReads?: number
  sveltosDelivery?: boolean
  sveltosClusters?: boolean
  sveltosEvidence?: boolean
  capabilitiesPending?: boolean
  tooLarge?: boolean
  detailOverride?: Partial<SveltosClusterDetail>
  appliedOverride?: Partial<SveltosClusterDetail>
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
    client.setQueryData(['capabilities'], { features: { sveltosDelivery, sveltosClusters, sveltosEvidence } })
    client.setQueryData(['version-check', '/api'], { currentVersion: sveltosClusters ? 'dev' : 'v1.22.0' })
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
    expect(profileLinks[0].getAttribute('href')).toBe(`/gitops/detail/clusterprofiles/_/canary-config?apiGroup=${configGroup}&target=fleet%2Fspoke-a`)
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

it('keeps readable delivery visible when a profile read is denied', async () => {
  const page = await renderCluster({ name: 'spoke-b', denyProfiles: true })
  try {
    await page.contains("Radar couldn't read all Profiles in fleet")
    expect(page.host.textContent).toContain('podinfoClusterProfileFailed')
    expect(page.host.textContent).toContain('podinfo-monitoringClusterProfileBlocked')
    expect(page.host.textContent).toContain('podinfo is a dependency')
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
    expect(page.host.querySelector('[aria-label="Cluster view"] [aria-pressed="true"]')?.textContent).toBe('YAML')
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
    await page.contains('ConnectionUnknown')
    await page.contains('canary-config')
    const profile = [...page.host.querySelectorAll('li a')].find(link => link.textContent === 'canary-config')
    expect(profile?.getAttribute('href')).toContain('target=capi%3Afleet%2Fspoke-a')
    expect(page.fetch.mock.calls.map(([url]) => new URL(String(url), 'http://radar.example').pathname)).toEqual([
      '/api/sveltos/clusters/capi/fleet/spoke-a',
    ])
  } finally {
    await page.cleanup()
  }
})

it('shows the upgrade note on a sveltosDelivery-only Radar without sveltosClusters and handles list_too_large cleanly', async () => {
  const older = await renderCluster({ sveltosDelivery: true, sveltosClusters: false })
  try {
    await older.contains('Sveltos managed clusters need a newer Radar')
    expect(older.fetch).not.toHaveBeenCalled()
  } finally {
    await older.cleanup()
  }

  const oversized = await renderCluster({ tooLarge: true })
  try {
    await oversized.contains('Cluster detail too large to show')
  } finally {
    await oversized.cleanup()
  }
})

it('shows unreadable, not-registered, and unknown registration states while keeping targeting profiles visible', async () => {
  const unreadable = await renderCluster({
    detailOverride: {
      registration: {
        ref: { group: registrationGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
        registered: false,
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
        registered: false,
        registrationState: 'not-registered',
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
        registered: false,
        registrationState: 'unknown',
        ready: undefined,
        connectionStatus: undefined,
      },
    },
  })
  try {
    await unknown.contains('API discovery was incomplete')
    expect(unknown.host.textContent).toContain('RegistrationUnknown')
    expect(unknown.host.textContent).toContain('canary-config')
  } finally {
    await unknown.cleanup()
  }
})

it('renders paused unevaluated profiles count instead of claiming no profiles target the cluster', async () => {
  const page = await renderCluster({
    detailOverride: {
      profiles: [],
      profilesTotal: 0,
      registration: {
        ref: { group: registrationGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
        registered: true,
        ready: true,
        connectionStatus: 'Healthy',
        profileCount: 0,
        profilesPartial: false,
        unevaluatedProfiles: 2,
        deliveryLabel: "2 paused profiles' targets not evaluated",
      },
    },
  })
  try {
    await page.contains("2 paused profiles' targets not evaluated.")
    expect(page.host.textContent).not.toContain('No profiles target this cluster.')
  } finally {
    await page.cleanup()
  }
})

it('says nothing was applied for a recorded empty group, names an unreadable group and counts omitted groups', async () => {
  const page = await renderCluster({
    appliedOverride: {
      applied: [
        { kind: 'ClusterProfile', name: 'preview', state: 'recorded' },
        { kind: 'ClusterProfile', name: 'other-owner', state: 'ownerMismatch', unavailable: 'The record belongs to a different profile with this name.' },
      ],
      appliedOmittedGroups: 2,
      coverage: {
        clusterconfigurations: complete(fleetScope),
      },
    },
  })
  try {
    await page.contains('In conflict')
    await page.click('Applied')
    await page.contains('Nothing applied.')
    expect(page.host.textContent).toContain('The record belongs to a different profile with this name.')
    expect(page.host.textContent).toContain("2 more profiles applied objects here but didn't fit the response size limit.")
  } finally {
    await page.cleanup()
  }
})

it('fetches applied objects lazily on the Applied tab, links only Local objects, and shows upgrade note when sveltosEvidence is unsupported', async () => {
  const page = await renderCluster({
    appliedOverride: {
      applied: [
        {
          kind: 'ClusterProfile',
          name: 'apps',
          charts: [{ releaseName: 'web', releaseNamespace: 'apps', chartVersion: '1.2.3' }],
          resources: [
            { group: '', kind: 'ConfigMap', namespace: 'fleet', name: 'local-cm', deploymentType: 'Local' },
            { group: 'apps', kind: 'Deployment', namespace: 'apps', name: 'remote-dep', deploymentType: 'Remote' },
          ],
        },
      ],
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

  const older = await renderCluster({ sveltosEvidence: false })
  try {
    await older.contains('In conflict')
    await older.click('Applied')
    await older.contains('Sveltos dry-run plans and applied objects need a newer Radar')
    expect(older.fetch.mock.calls.some(([url]) => String(url).includes('include=applied'))).toBe(false)
  } finally {
    await older.cleanup()
  }

  const pending = await renderCluster({ capabilitiesPending: true })
  try {
    await pending.contains('In conflict')
    await pending.click('Applied')
    await act(async () => {})
    expect(pending.fetch.mock.calls.some(([url]) => String(url).includes('include=applied'))).toBe(false)
    expect(pending.host.textContent).not.toContain('Sveltos dry-run plans and applied objects need a newer Radar')
    expect(pending.host.textContent).not.toContain('No ClusterConfiguration found')
  } finally {
    await pending.cleanup()
  }
})
