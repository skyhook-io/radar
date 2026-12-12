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
        delivery: {
          scope: 'selectedTargets',
          bucket: 'delivered',
          state: 'delivered',
          urgency: 'ok',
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
          delivery: { ref: { group: 'lib.projectsveltos.io', kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }, state: 'delivered' },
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
        delivery: {
          scope: 'selectedTargets',
          bucket: 'failed',
          state: 'failed',
          urgency: 'critical',
          badgeLabel: 'Failed',
          badgeSeverity: 'error',
          breakdown: denyProfiles ? 'Delivery unknown · ≥1 failed · ≥1 in progress' : '0/2 delivered · 1 failed · 1 in progress',
          certainty: denyProfiles ? 'lowerBound' : 'exact',
          counts: { total: 2, failed: 1, progressing: 1 },
        },
        partial: denyProfiles,
      },
      profiles: { items: [
        {
          profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'podinfo' },
          delivery: { ref: { group: 'lib.projectsveltos.io', kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }, state: 'failed', reason: 'podinfo/podinfo: no chart version found for podinfo-99.0.0' },
        },
        {
          profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'podinfo-monitoring' },
          delivery: { ref: { group: 'lib.projectsveltos.io', kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }, state: 'blocked', reason: 'ClusterProfile podinfo is a dependency' },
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
      ref: { group: registrationGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
      apiVersion: `${registrationGroup}/v1beta1`,
      labels: { env: 'demo', region: 'us-east-1', tier: '1' },
      registered: true,
      ready: true,
      disconnected: false,
      connectionStatus: 'Healthy',
      kubernetesVersion: 'v1.37.1-eks-91f89a9',
      profileCount: 3,
      delivery: {
        scope: 'selectedTargets',
        bucket: 'failed',
        state: 'failed',
        urgency: 'critical',
        badgeLabel: 'Failed',
        badgeSeverity: 'error',
        breakdown: '0/3 delivered · 3 failed',
        certainty: 'exact',
        counts: { total: 3, failed: 3 },
      },
    },
    profiles: { items: [
      {
        profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'canary-config' },
        delivery: { ref: { group: 'lib.projectsveltos.io', kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }, state: 'failed', reason: "Resources: health check 'canary-ready' for feature Resources failed" },
      },
      {
        profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'tier1-observability' },
        delivery: { ref: { group: 'lib.projectsveltos.io', kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }, state: 'failed', reason: 'Resources: apply failed' },
      },
      {
        profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'podinfo-rival' },
        delivery: { ref: { group: 'lib.projectsveltos.io', kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }, state: 'conflict', reason: 'podinfo/podinfo: ClusterSummary podinfo-sveltos-spoke-a managing it' },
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
  nonTargetingHandler,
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
  nonTargetingHandler?: (url: URL, init?: RequestInit) => Partial<SveltosClusterDetail> | Response | Promise<Partial<SveltosClusterDetail> | Response>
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
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), 'http://radar.example')
    if (url.pathname === `/api/sveltos/clusters/${clusterType}/fleet/${name}`) {
      if (url.searchParams.get('include') === 'applied') {
        return Response.json({
          ...detail,
          ...appliedOverride,
          coverage: { ...detail.coverage, ...appliedOverride?.coverage },
        })
      }
      if (url.searchParams.get('include') === 'non-targeting') {
        const extra = nonTargetingHandler ? await nonTargetingHandler(url, init) : { nonTargeting: { items: [], total: 0,   } }
        if (extra instanceof Response) return extra
        return Response.json({
          ...detail,
          ...extra,
          coverage: { ...detail.coverage, ...extra.coverage },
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
    if (url.pathname.startsWith('/api/sveltos/profiles/') && url.searchParams.has('explain') && explainOverride) {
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
  } finally {
    await oversized.cleanup()
  }
})

it('shows unreadable, notRegistered, and unknown registration states while keeping targeting profiles visible', async () => {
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
        registrationState: 'notRegistered',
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
        ref: { group: registrationGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
        registered: true,
        ready: true,
        connectionStatus: 'Healthy',
        profileCount: 0,
        profilesPartial: false,
        unevaluatedProfiles: 2,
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

it('lists populated Applied profiles first with kind badges, folds empty profiles into one linked line, and renders Recorded by Sveltos as muted text', async () => {
  const page = await renderCluster({
    appliedOverride: {
      applied: { items: [
        { profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', name: 'preview' }, appliedState: 'recorded',   },
        { profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', name: 'podinfo-monitoring' }, appliedState: 'noProfileGroup',   },
        {
          profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', name: 'baseline' },
          appliedState: 'recorded',
          resources: { items: [{ ref: { group: '', kind: 'ConfigMap', namespace: 'apps', name: 'settings' } }], total: 1 },
        },
        { profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', name: 'other-owner' }, appliedState: 'ownerMismatch',    unavailable: 'The record belongs to a different profile with this name.' },
      ], total: 4 + 2 },
      coverage: {
        clusterconfigurations: complete(fleetScope),
      },
    },
  })
  try {
    await page.contains('In conflict')
    await page.click('Applied')
    await page.contains('Recorded by Sveltos')
    // "Recorded by Sveltos" is plain muted text, not a purple badge.
    const recordedEl = [...page.host.querySelectorAll('span')].find(el => el.textContent === 'Recorded by Sveltos')!
    expect(recordedEl.className).not.toContain('badge')
    expect(recordedEl.className).not.toContain('violet')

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

it('fetches applied objects lazily on the Applied tab, links only Local objects, and shows upgrade note when sveltosEvidence is unsupported', async () => {
  const page = await renderCluster({
    appliedOverride: {
      applied: { items: [
        {
          profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', name: 'apps' },
          appliedState: 'recorded',
          charts: { items: [{ storageNamespace: 'apps', releaseName: 'web',  chartVersion: '1.2.3' }], total: 1 },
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

  const pending = await renderCluster({ capabilitiesPending: true })
  try {
    await pending.contains('In conflict')
    await pending.click('Applied')
    await act(async () => {})
    expect(pending.fetch.mock.calls.some(([url]) => String(url).includes('include=applied'))).toBe(false)
    expect(pending.host.textContent).not.toContain('Sveltos views need a newer Radar')
    expect(pending.host.textContent).not.toContain('No ClusterConfiguration found')
  } finally {
    await pending.cleanup()
  }
})

it('loads non-targeting profiles lazily with search and paging, and shows older-Radar note when sveltosTargeting is unsupported', async () => {
  const clusterRef = { group: registrationGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }
  const page1Item = {
    profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile' as const, namespace: '', name: 'z-disagree' },
    explanation: {
      ref: clusterRef,
      verdict: 'match' as const,
      reason: 'Cluster matches the selector',
      recorded: 'noMatch' as const,
      disagreement: true,
      checks: { items: [{ result: 'match' as const, kind: 'selector', text: 'Selector env In [demo] · cluster has env=demo' }], total: 1 },
    },
  }
  const page2Item = {
    profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile' as const, namespace: '', name: 'prod-only' },
    explanation: {
      ref: clusterRef,
      verdict: 'noMatch' as const,
      reason: 'Selector env In [prod] · cluster has env=demo',
      recorded: 'noMatch' as const,
      checks: { items: [{ result: 'noMatch' as const, kind: 'selector', text: 'Selector env In [prod] · cluster has env=demo' }], total: 1 },
    },
  }

  const page = await renderCluster({
    nonTargetingHandler: url => {
      const q = url.searchParams.get('q') ?? ''
      const offset = Number(url.searchParams.get('offset') ?? '0')
      if (q === 'prod') {
        return { nonTargeting: { items: [page2Item], total: 1,   }, }
      }
      if (offset === 0) {
        return { nonTargeting: { nextCursor: "1", items: [page1Item], total: 2,    }, }
      }
      return { nonTargeting: { items: [page2Item], total: 2,   }, }
    },
    explainOverride: {
      targeting: { items: [
        {
          ref: clusterRef,
          verdict: 'match',
          reason: 'Cluster matches the selector',
          recorded: 'match',
          delivery: { ref: clusterRef, state: 'failed', reason: "health check 'canary-ready' failed" },
          checks: { items: [{ result: 'match', kind: 'selector', text: 'Cluster is ready' }], total: 1 },
        },
      ], total: 1 },
    },
  })
  try {
    await page.contains('In conflict')
    // Zero targeting requests before any disclosure opens.
    expect(page.fetch.mock.calls.some(([url]) => String(url).includes('include=non-targeting') || String(url).includes('explain='))).toBe(false)

    // Expand a recorded targeting profile -> shows delivery diagnostics first, then "Why targeted?" triggers lazy ?explain= fetch.
    await page.click('Show delivery details for canary-config')
    expect(page.host.textContent).toContain("health check 'canary-ready'")
    expect(page.fetch.mock.calls.some(([url]) => String(url).includes('explain='))).toBe(false)

    await page.click('Why targeted?')
    await page.contains('Target recorded')
    expect(page.fetch.mock.calls.some(([url]) => String(url).includes('/api/sveltos/profiles/clusterprofiles/_/canary-config?explain=sveltos%2Ffleet%2Fspoke-a'))).toBe(true)

    // Open "Not targeting this cluster" -> lazy include=non-targeting fetch.
    await page.click('Not targeting this cluster')
    await page.contains('z-disagree')
    expect(page.host.textContent).toContain('Radar finds a match · Cluster matches the selector')
    expect(page.fetch.mock.calls.some(([url]) => String(url).includes('include=non-targeting'))).toBe(true)

    // Expand the non-targeting row to view SveltosTargetingEvidence.
    await page.click('Show targeting details for z-disagree')
    expect(page.host.textContent).toContain('Selector env In [demo] · cluster has env=demo')

    // Load page 2 via "Show 1 more": fetches only offset=1 (not re-fetching page 0).
    const ntRequestsBeforeMore = page.fetch.mock.calls.filter(([url]) => String(url).includes('include=non-targeting')).length
    await page.click('Show 1 more')
    await page.contains('prod-only')
    const ntRequestsAfterMore = page.fetch.mock.calls.filter(([url]) => String(url).includes('include=non-targeting'))
    expect(ntRequestsAfterMore).toHaveLength(ntRequestsBeforeMore + 1)
    expect(String(ntRequestsAfterMore[ntRequestsAfterMore.length - 1][0])).toContain('offset=1')

    // Event invalidation / refresh refetches only the first page (never offset=1).
    const beforeRefreshCount = page.fetch.mock.calls.filter(([url]) => String(url).includes('include=non-targeting')).length
    await act(async () => {
      await page.client.invalidateQueries({ queryKey: ['sveltos', 'cluster-non-targeting'] })
    })
    await vi.waitFor(async () => {
      await act(async () => {})
      const after = page.fetch.mock.calls.filter(([url]) => String(url).includes('include=non-targeting'))
      expect(after.length).toBe(beforeRefreshCount + 1)
    })
    const refreshReq = String(page.fetch.mock.calls.filter(([url]) => String(url).includes('include=non-targeting')).at(-1)?.[0])
    expect(refreshReq).not.toContain('offset=1')

    // Filter with ?q=prod.
    const search = page.host.querySelector<HTMLInputElement>('input[aria-label="Filter profiles by name or namespace"]')!
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(search, 'prod')
      search.dispatchEvent(new Event('input', { bubbles: true }))
    })
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(page.fetch.mock.calls.some(([url]) => String(url).includes('q=prod'))).toBe(true)
    })

    // Closing the section stops refreshes from issuing non-targeting fetches.
    const toggleBtn = [...page.host.querySelectorAll('button')].find(el => el.textContent?.startsWith('Not targeting this cluster'))!
    await act(async () => toggleBtn.click())
    const countWhenClosed = page.fetch.mock.calls.filter(([url]) => String(url).includes('include=non-targeting')).length
    await act(async () => {
      await page.client.invalidateQueries({ queryKey: ['sveltos', 'cluster-non-targeting'] })
    })
    expect(page.fetch.mock.calls.filter(([url]) => String(url).includes('include=non-targeting'))).toHaveLength(countWhenClosed)
  } finally {
    await page.cleanup()
  }
})

it('Show more recovers when page 0 refreshes mid-fetch and displays next-page HTTP errors', async () => {
  const row0 = {
    profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile' as const, namespace: '', name: 'nt-first' },
    explanation: {
      ref: { group: registrationGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
      verdict: 'noMatch' as const,
      reason: 'Does not match env=prod',
      checks: { items: [], total: 0 },
      recorded: 'noMatch' as const,
    },
  }
  const row1 = {
    profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile' as const, namespace: '', name: 'nt-second' },
    explanation: {
      ref: { group: registrationGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
      verdict: 'noMatch' as const,
      reason: 'Does not match tier=gold',
      checks: { items: [], total: 0 },
      recorded: 'noMatch' as const,
    },
  }

  let resolvePage1: ((res: Partial<SveltosClusterDetail>) => void) | null = null
  let rejectPage1OnAbort = false
  let page1Calls = 0

  const page = await renderCluster({
    nonTargetingHandler: (url, init) => {
      const offset = Number(url.searchParams.get('offset') ?? '0')
      if (offset === 0) {
        return {
          nonTargeting: { nextCursor: "1", items: [row0], total: 2,
          },
        }
      }
      page1Calls++
      if (page1Calls === 1) {
        return new Promise<Partial<SveltosClusterDetail>>((resolve, reject) => {
          resolvePage1 = resolve
          init?.signal?.addEventListener('abort', () => {
            rejectPage1OnAbort = true
            reject(new DOMException('Aborted', 'AbortError'))
          })
        })
      }
      if (page1Calls === 2) {
        return Response.json({ error: 'Upstream cluster read failed' }, { status: 500 })
      }
      return {
        nonTargeting: { items: [row1], total: 2,
        },
      }
    },
  })
  try {
    await page.contains('In conflict')
    await page.click('Not targeting this cluster')
    await page.contains('nt-first')

    // Start next-page fetch, then let a page-0 refresh finish while page 1 is in flight.
    await page.click('Show 1 more')
    await page.contains('Loading more…')

    await act(async () => {
      await page.client.invalidateQueries({ queryKey: ['sveltos', 'cluster-non-targeting'] })
    })

    // The refresh aborts the stale page-1 fetch and restores the Show more button to usable state.
    await vi.waitFor(async () => {
      await act(async () => {})
      const btn = [...page.host.querySelectorAll('button')].find(el => el.textContent === 'Show 1 more')
      expect(btn).toBeTruthy()
      expect(btn?.disabled).toBe(false)
    })
    expect(rejectPage1OnAbort).toBe(true)
    expect(resolvePage1).not.toBeNull()

    // Next-page HTTP 500 surfaces the error and leaves the button usable to retry.
    await page.click('Show 1 more')
    await page.contains('Upstream cluster read failed')
    const retryBtn = [...page.host.querySelectorAll('button')].find(el => el.textContent === 'Show 1 more')
    expect(retryBtn?.disabled).toBe(false)

    // Retrying succeeds and clears the error.
    await page.click('Show 1 more')
    await page.contains('nt-second')
    expect(page.host.textContent).not.toContain('Upstream cluster read failed')
  } finally {
    await page.cleanup()
  }
})

it('shows budget-omitted wording with working Show more instead of zero profiles when nonTargeting is empty but total is positive', async () => {
  const row1 = {
    profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile' as const, namespace: '', name: 'nt-page-two' },
    explanation: {
      ref: { group: registrationGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
      verdict: 'noMatch' as const,
      reason: 'Cluster missing label tier=gold',
      checks: { items: [], total: 0 },
      recorded: 'noMatch' as const,
    },
  }
  const page = await renderCluster({
    nonTargetingHandler: url => {
      const offset = Number(url.searchParams.get('offset') ?? '0')
      if (offset === 0) {
        return {
          nonTargeting: { nextCursor: "1", items: [], total: 3,
          },
        }
      }
      return {
        nonTargeting: { items: [row1], total: 3,
        },
      }
    },
  })
  try {
    await page.contains('In conflict')
    await page.click('Not targeting this cluster')
    await page.contains('3 profiles don’t target this cluster')
    expect(page.host.textContent).not.toContain('No readable profiles to explain.')

    await page.click('Show 2 more')
    await page.contains('nt-page-two')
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
    const headerText = page.host.querySelector('header')?.textContent ?? ''
    expect(headerText).toContain('GitOps/Clusters/fleet/spoke-a')
    expect(headerText).toContain('Connected')
    expect(headerText).toContain('Failed')
    expect(headerText).toContain('Sveltos · SveltosCluster')
    expect(headerText).toContain('Labels (3)')

    const tabBarRow = page.host.querySelector('[aria-label="Cluster view"]')!.parentElement!
    expect(tabBarRow.textContent).not.toContain('2 failed · 1 in conflict')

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

  it('preserves lower-bound ≥ on managed-cluster header badge and Delivery tile honesty when profiles coverage is partial', async () => {
  const page = await renderCluster({ name: 'spoke-b', denyProfiles: true })
  try {
    await page.contains('Partial profile coverage')
    const headerText = page.host.querySelector('header')?.textContent ?? ''
    expect(headerText).toContain('Failed')
    expect(headerText).toContain('Labels (2)')
    expect(headerText).not.toContain('Kubernetes:')
    expect(headerText).not.toContain('Mode:')
    expect(headerText).not.toContain('Profiles:')
    expect(page.host.textContent).toContain('Delivery unknown')
    expect(page.host.textContent).toContain('Partial coverage')
  } finally {
    await page.cleanup()
  }

  // Delivery tile summarizes deliverable profiles excluding dry-runs, and unevaluated note appears in Profiles tile only
  const mixedPage = await renderCluster({
    name: 'spoke-b',
    detailOverride: {
      registration: {
        ref: { group: registrationGroup, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' },
        apiVersion: `${registrationGroup}/v1beta1`,
        labels: { env: 'demo' },
        registered: true,
        ready: true,
        disconnected: false,
        connectionStatus: 'Healthy',
        kubernetesVersion: 'v1.35.9',
        profileCount: 10,
        unevaluatedProfiles: 1,
        delivery: {
          scope: 'selectedTargets',
          bucket: 'failed',
          state: 'failed',
          urgency: 'critical',
          badgeLabel: 'Failed',
          badgeSeverity: 'error',
          breakdown: '≥4/10 delivered · ≥1 failed · ≥1 in progress · 1 waiting for rollout · 3 dry run',
          certainty: 'lowerBound',
          counts: { total: 10, delivered: 4, failed: 1, progressing: 1, waiting: 1, dryRun: 3 },
        },
      },
    },
  })
  try {
    await mixedPage.contains('≥4/10 delivered')
    expect(mixedPage.host.textContent).toContain('3 dry run')
    const unevaluatedMatches = mixedPage.host.textContent!.match(/1 paused profile's targets not evaluated/g) ?? []
    expect(unevaluatedMatches).toHaveLength(1)
    // Lower-bound profile count (≥10) drops the exact number from the filter placeholder.
    const filterInput = mixedPage.host.querySelector<HTMLInputElement>('input[aria-label="Filter targeting profiles"]')!
    expect(filterInput.placeholder).toBe('Filter targeting profiles…')
    // Profile rows use CSS subgrid sizing (no fixed w-44/w-56 name column) and 2-line clamped reasons.
    const list = mixedPage.host.querySelector('ul')!
    expect(list.className).toContain('grid-cols-[auto_minmax(0,max-content)_auto_minmax(0,1fr)]')
    expect(list.innerHTML).toContain('grid-cols-subgrid')
    expect(list.innerHTML).toContain('line-clamp-2')
    expect(list.innerHTML).not.toContain('w-44')
    expect(list.innerHTML).not.toContain('w-56')
  } finally {
    await mixedPage.cleanup()
  }

  // Exact profile count keeps the number in the filter placeholder.
  const exactPage = await renderCluster({ name: 'spoke-a' })
  try {
    await exactPage.contains('In conflict')
    const filterInput = exactPage.host.querySelector<HTMLInputElement>('input[aria-label="Filter targeting profiles"]')!
    expect(filterInput.placeholder).toBe('Filter 3 targeting profiles…')
  } finally {
    await exactPage.cleanup()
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

it('shows per-target cleanup policy only when observed on the ClusterSummary and never on DryRun rows', async () => {
  const page = await renderCluster({
    detailOverride: {
      profiles: { items: [
        {
          profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'withdraw-app' },
          delivery: { ref: { group: 'lib.projectsveltos.io', kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }, state: 'cleanup', cleaning: true },
          stopMatchingBehavior: 'WithdrawPolicies',
        },
        {
          profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'leave-app' },
          delivery: { ref: { group: 'lib.projectsveltos.io', kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }, state: 'cleanup', cleaning: true },
          stopMatchingBehavior: 'LeavePolicies',
        },
        {
          profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'unknown-policy-app' },
          delivery: { ref: { group: 'lib.projectsveltos.io', kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }, state: 'cleanup', cleaning: true },
        },
        {
          profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'dryrun-app' },
          delivery: { ref: { group: 'lib.projectsveltos.io', kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }, state: 'dryRun', cleaning: false },
          stopMatchingBehavior: 'WithdrawPolicies',
        },
      ], total: 4 },
    },
  })
  try {
    await page.contains('withdraw-app')
    const rowFor = (name: string) =>
      [...page.host.querySelectorAll('li')].find((li) => li.textContent?.includes(name))!

    expect(rowFor('withdraw-app').textContent).toContain('Removing what this profile deployed')
    expect(rowFor('leave-app').textContent).toContain('Leaving deployed objects in place (LeavePolicies)')
    expect(rowFor('unknown-policy-app').textContent).not.toContain('Removing what this profile deployed')
    expect(rowFor('unknown-policy-app').textContent).not.toContain('Leaving deployed objects in place')
    expect(rowFor('dryrun-app').textContent).not.toContain('Removing what this profile deployed')
    expect(rowFor('dryrun-app').textContent).not.toContain('Leaving deployed objects in place')
  } finally {
    await page.cleanup()
  }
})
