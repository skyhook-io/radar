// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { Link, MemoryRouter } from 'react-router-dom'
import { expect, it, vi } from 'vitest'
import fixture from '../../../../packages/k8s-ui/src/components/gitops/fixtures/sveltos-v1.18-eks.json'
import { GitOpsView } from './GitOpsView'

const configGroup = 'config.projectsveltos.io'
const registrationGroup = 'lib.projectsveltos.io'
const capiGroup = 'cluster.x-k8s.io'
const fleet = { type: 'namespaces', namespaces: { count: 1, names: ['fleet'] } }
const complete = (type: object) => ({ status: 'complete', scope: type, read: type, gaps: [] })

vi.mock('../ui/CodeViewer', () => ({
  CodeViewer: ({ code }: { code: string }) => <pre>{code}</pre>,
}))

async function renderCluster({
  name = 'spoke-a', capi = false, configurationStatus = 200, denyProfiles = false, pendingProfileReads = 0, denySets = false,
}: { name?: string; capi?: boolean; configurationStatus?: number; denyProfiles?: boolean; pendingProfileReads?: number; denySets?: boolean } = {}) {
  const registration = fixture.clusters.find(cluster => cluster.metadata.name === name)!
  const configuration = fixture.configurations.find(config => config.metadata.name === `sveltos--${name}`)!
  const local = {
    kind: 'ConfigMap', name: 'local-settings', namespace: 'fleet', group: '', version: 'v1',
    deploymentType: 'Local', lastAppliedTime: '2026-12-05T15:28:17Z',
  }
  const applied = {
    ...configuration,
    status: {
      ...configuration.status,
      clusterProfileResources: [...configuration.status.clusterProfileResources, {
        clusterProfileName: 'unread-profile', Features: [{ featureID: 'Resources', resources: [local] }],
      }],
    },
  }
  const capiRef = { apiVersion: capiGroup + '/v1beta1', kind: 'Cluster', namespace: 'fleet', name }
  const clusterProfiles = capi ? [{ ...fixture.profiles[0], status: { matchingClusters: [capiRef] } }] : fixture.profiles
  const fetch = vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://radar.example')
    const group = url.searchParams.get('group')
    if (group === registrationGroup && url.pathname === `/api/resources/sveltosclusters/fleet/${name}`) return Response.json({ resource: registration })
    if (group === registrationGroup && url.pathname === '/api/resources/clustersets') return denySets
      ? Response.json({ error: 'Permission denied', error_code: 'user_forbidden' }, { status: 403 })
      : Response.json({ items: fixture.clusterSets, coverage: complete({ type: 'cluster' }) })
    if (group === capiGroup && url.pathname === `/api/resources/clusters/fleet/${name}`) return Response.json({ error: 'Forbidden' }, { status: 403 })
    if (group === configGroup) {
      if (url.pathname === '/api/resources/clusterprofiles') {
        if (pendingProfileReads > 0) {
          pendingProfileReads--
          return Response.json({ error: 'Syncing', error_code: 'kind_sync_pending' }, { status: 503 })
        }
        return Response.json({ items: clusterProfiles, coverage: complete({ type: 'cluster' }) })
      }
      if (url.pathname === '/api/resources/profiles') return denyProfiles
        ? Response.json({ error: 'Permission denied', error_code: 'user_forbidden', coverage: {
          status: 'partial', scope: fleet, gaps: [{ code: 'user_forbidden', namespaces: fleet.namespaces }],
        } }, { status: 403 })
        : Response.json({ items: fixture.namespacedProfiles, coverage: complete(fleet) })
      if (url.pathname === '/api/resources/clustersummaries') return Response.json({ items: fixture.summaries, coverage: complete(fleet) })
      if (url.pathname === `/api/resources/clusterconfigurations/fleet/${capi ? 'capi' : 'sveltos'}--${name}`) {
        return configurationStatus === 200 ? Response.json({ resource: applied }) : Response.json({ error: 'Unavailable' }, { status: configurationStatus })
      }
    }
    return Response.json({ error: 'Unexpected request' }, { status: 404 })
  })
  vi.stubGlobal('fetch', fetch)
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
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
    host, onOpenResource, fetch,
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

it('shows cluster facts and worst-first profiles, and reads applied inventory only when opened', async () => {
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
    expect(page.fetch.mock.calls.some(([url]) => String(url).includes('clusterconfigurations'))).toBe(false)
    expect(page.fetch.mock.calls.filter(([url]) => /\/resources\/(profiles|clustersummaries)\?/.test(String(url)))
      .every(([url]) => new URL(String(url), 'http://radar.example').searchParams.get('namespaces') === 'fleet')).toBe(true)

    await page.click('Applied')
    await page.contains('podinfoClusterProfile1 Helm release')
    await page.contains('Nothing recorded as applied by guardrails-next, podinfo-rival')
    expect(page.host.querySelector('button[aria-label="Show applied items for podinfo"]')?.getAttribute('aria-expanded')).toBe('false')
    expect(page.host.textContent).not.toContain('https://stefanprodan.github.io/podinfo')
    expect([...page.host.querySelectorAll('a')].some(link => link.textContent === 'unread-profile')).toBe(false)
    await page.click('Show applied items for podinfo')
    expect(page.host.textContent).toContain('podinfo/podinfo')
    expect(page.host.textContent).toContain('Chart 6.17.0')
    expect(page.host.textContent).toContain('https://stefanprodan.github.io/podinfo')
    await page.click('Show applied items for team-a')
    expect(page.host.textContent).toContain('ConfigMapdefault/team-a-settings')
    expect([...page.host.querySelectorAll('a, button')].find(el => el.textContent === 'default/team-a-settings')).toBeUndefined()
    await page.click('Show applied items for unread-profile')
    expect(page.host.textContent).toContain('On the management cluster')
    await page.click('fleet/local-settings')
    expect(page.onOpenResource).toHaveBeenCalledWith({ kind: 'configmaps', group: '', namespace: 'fleet', name: 'local-settings' })
    const requests = page.fetch.mock.calls.map(([url]) => String(url)).filter(url => url.includes('clusterconfigurations'))
    expect(requests).toEqual([`/api/resources/clusterconfigurations/fleet/sveltos--spoke-a?group=${configGroup}`])

    await page.click('YAML')
    expect(page.host.querySelector('pre')?.textContent).toContain('kind: SveltosCluster')
  } finally {
    await page.cleanup()
  }
})

it('keeps readable delivery visible when a profile read is denied', async () => {
  const page = await renderCluster({ name: 'spoke-b', denyProfiles: true })
  try {
    await page.contains("Radar couldn't read all Profiles in fleet")
    expect(page.host.textContent).toContain('Radar couldn’t read Profiles in 1 namespace.')
    expect(page.host.textContent).toContain('podinfoClusterProfileFailed')
    expect(page.host.textContent).toContain('podinfo-monitoringClusterProfileBlocked')
    expect(page.host.textContent).toContain('podinfo is a dependency')
  } finally {
    await page.cleanup()
  }
})

it('explains profiles absent from the recorded targets and reuses the delivery evidence for recorded targets', async () => {
  const page = await renderCluster({ name: 'spoke-b' })
  try {
    await page.contains('Not targeting this cluster · 4 readable')
    expect(page.host.textContent).not.toContain('Selector env In [prod]')
    expect(page.fetch.mock.calls.some(([url]) => String(url).includes('clustersets'))).toBe(false)
    await page.click('Not targeting this cluster · 4 readable')
    await page.contains('Selector env In [prod] · cluster has env=demo')
    await page.contains('ClusterSet tier-1 did not select this cluster')
    await page.click('Show targeting details for prod-only')
    await page.contains('Selector region Exists · cluster has no region label')
    await page.contains('Sveltos’ status No target recorded')
    await page.click('Show targeting details for podinfo-monitoring')
    await page.contains('DeliveryBlocked')
    await page.click('Show targeting details for experimental-flags')
    await page.contains('Targets not evaluated')
    await page.contains('Profile reconciliation is paused.')
  } finally {
    await page.cleanup()
  }
})

it('says it cannot tell when a ClusterSet is unreadable', async () => {
  const page = await renderCluster({ name: 'spoke-b', denySets: true })
  try {
    await page.contains('Not targeting this cluster · 4 readable')
    await page.click('Not targeting this cluster · 4 readable')
    await page.contains("Can’t tell · Radar couldn't read ClusterSet tier-1")
  } finally {
    await page.cleanup()
  }
})

it('keeps the selected tab when an unrelated search parameter changes', async () => {
  const page = await renderCluster()
  try {
    await page.contains('In conflict')
    await page.click('Applied')
    await page.contains('podinfoClusterProfile1 Helm release')
    await act(async () => page.host.querySelector<HTMLAnchorElement>('a[href*="unrelated="]')!.click())
    expect(page.host.querySelector('[aria-label="Cluster view"] [aria-pressed="true"]')?.textContent).toBe('Applied')
  } finally {
    await page.cleanup()
  }
})

it('keeps polling after three pending informer responses on a deep link', async () => {
  vi.useFakeTimers()
  const page = await renderCluster({ pendingProfileReads: 3 })
  try {
    await act(async () => { await vi.advanceTimersByTimeAsync(6_050) })
    expect(page.fetch.mock.calls.filter(([url]) => String(url).includes('/resources/clusterprofiles?'))).toHaveLength(4)
    expect(page.host.textContent).toContain('podinfoClusterProfile')
  } finally {
    await page.cleanup()
    vi.useRealTimers()
  }
})

it.each([
  [404, "Sveltos hasn't recorded anything applied to this cluster yet."],
  [403, "You can't read ClusterConfigurations in fleet"],
] as const)('shows the correct %s state after a single CAPI configuration GET', async (configurationStatus, message) => {
  const page = await renderCluster({ capi: true, configurationStatus })
  try {
    await page.contains('ConnectionUnknown')
    await page.contains(fixture.profiles[0].metadata.name)
    const profile = [...page.host.querySelectorAll('li a')].find(link => link.textContent === fixture.profiles[0].metadata.name)
    expect(profile?.getAttribute('href')).toContain('target=capi%3Afleet%2Fspoke-a')
    await page.click('Applied')
    await page.contains(message)
    const requests = page.fetch.mock.calls.map(([url]) => String(url)).filter(url => url.includes('clusterconfigurations'))
    expect(requests).toEqual([`/api/resources/clusterconfigurations/fleet/capi--spoke-a?group=${configGroup}`])
    expect(page.fetch.mock.calls.some(([url]) => String(url).includes('/resources/clusters/fleet/'))).toBe(false)
  } finally {
    await page.cleanup()
  }
})
