// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { expect, it, vi } from 'vitest'
import { resourceQueryOptions } from '../../api/client'
import { GitOpsView } from './GitOpsView'

const group = 'config.projectsveltos.io'
const clusterGroup = 'lib.projectsveltos.io'
const capiGroup = 'cluster.x-k8s.io'

vi.mock('../ui/CodeViewer', () => ({
  CodeViewer: ({ code }: { code: string }) => <pre>{code}</pre>,
}))

it.each([
  { kind: 'ClusterProfile', plural: 'clusterprofiles', namespace: '', capi: false, namespaces: [] },
  { kind: 'ClusterProfile', plural: 'clusterprofiles', namespace: '', capi: false, namespaces: ['elsewhere'] },
  { kind: 'Profile', plural: 'profiles', namespace: 'fleet', capi: true, namespaces: ['elsewhere'] },
])('opens $kind with its manager and applied objects in the namespace view $namespaces', async ({ kind, plural, namespace, capi, namespaces }) => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  Element.prototype.scrollIntoView ??= () => {}
  const targetGroup = capi ? capiGroup : clusterGroup
  const target = { apiVersion: targetGroup + '/v1beta1', kind: capi ? 'Cluster' : 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }
  const resource = {
    apiVersion: group + '/v1beta1', kind, metadata: { name: 'platform', namespace, uid: 'profile-uid' },
    spec: { syncMode: 'OneTime', tier: 100, policyRefs: [{ kind: 'ConfigMap' }] },
    status: { matchingClusters: [target] },
  }
  const summary = {
    apiVersion: group + '/v1beta1', kind: 'ClusterSummary',
    metadata: { name: 'platform-spoke-a', namespace: 'fleet', ownerReferences: [{ apiVersion: resource.apiVersion, kind, uid: resource.metadata.uid }] },
    spec: { clusterName: 'spoke-a', clusterNamespace: 'fleet', clusterType: capi ? 'Capi' : 'Sveltos', clusterProfileSpec: resource.spec },
    status: { featureSummaries: [{ featureID: 'Resources', status: 'Provisioned' }] },
  }
  const manager = { group: 'kustomize.toolkit.fluxcd.io', kind: 'Kustomization', namespace: 'flux-system', name: 'platform-addons' }
  const path = `/${plural}/${namespace || '_'}/platform`
  const fetch = vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://radar.example')
    if (url.searchParams.get('group') === group) {
      if (url.pathname.endsWith(path)) {
        return Response.json({ resource, relationships: { ownership: { manager: {
          state: 'agree', lead: manager, direct: {
            object: { group, kind, namespace, name: resource.metadata.name },
            recorders: [manager],
            claims: [{ manager, source: 'flux-origin-label', check: 'recorded' }],
          },
        } } } })
      }
      if (url.pathname.endsWith('/clustersummaries')) return Response.json([summary])
      if (url.pathname.endsWith('/clusterconfigurations') && url.searchParams.get('namespaces') === 'fleet') {
        const features = [{ resources: [{ kind: 'ConfigMap', group: '', namespace: 'default', name: 'settings' }] }]
        return Response.json([{
          apiVersion: resource.apiVersion, kind: 'ClusterConfiguration',
          metadata: { name: 'applied', namespace: 'fleet', labels: {
            'projectsveltos.io/cluster-name': target.name, 'projectsveltos.io/cluster-type': capi ? 'Capi' : 'Sveltos',
          } },
          status: kind === 'Profile' ? { profileResources: [{ profileName: 'platform', Features: features }] }
            : { clusterProfileResources: [{ clusterProfileName: 'platform', Features: features }] },
        }])
      }
    }
    return Response.json({ error: 'Unexpected request' }, { status: 404 })
  })
  vi.stubGlobal('fetch', fetch)
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const onOpenResource = vi.fn()
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)

  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={[`/gitops/detail${path}?apiGroup=${group}&target=${capi ? 'capi%3A' : ''}fleet%2Fspoke-a`]}>
        <QueryClientProvider client={client}>
          <Routes>
            <Route path="/gitops/detail/kustomizations/flux-system/platform-addons" element={<p>Flux manager destination</p>} />
            <Route path="*" element={<GitOpsView namespaces={namespaces} onOpenResource={onOpenResource} />} />
          </Routes>
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(host.textContent).toContain('Delivered')
      expect(host.textContent).toContain('Applied: 1 object')
    })
    expect(host.textContent).toContain('1/1 delivered')
    const button = (label: string) => Array.from(host.querySelectorAll('button')).find(el => el.textContent === label)!
    const targetLink = [...host.querySelectorAll('a')].find(link => link.textContent === 'fleet/spoke-a')
    expect(targetLink?.getAttribute('href')).toBe(`/gitops/detail/${capi ? 'clusters' : 'sveltosclusters'}/fleet/spoke-a?apiGroup=${targetGroup}`)
    await act(async () => button('Spec').click())
    expect(host.querySelector('pre')?.textContent).toContain('syncMode: OneTime')
    expect(host.querySelector('pre')?.textContent).not.toContain('apiVersion')
    await act(async () => button('YAML').click())
    expect(host.querySelector('pre')?.textContent).toContain(`kind: ${kind}`)
    const managerButton = Array.from(host.querySelectorAll('button')).find(el => el.textContent?.includes('Managed by') && el.textContent.includes('flux-system/platform-addons'))
    expect(managerButton).toBeDefined()
    await act(async () => managerButton!.click())
    expect(host.textContent).toContain('Flux manager destination')
    const reads = fetch.mock.calls.map(([input]) => new URL(String(input), 'http://radar.example').pathname)
      .filter(pathname => pathname.startsWith('/api/resources/'))
    expect(reads).toEqual([`/api/resources${path}`, '/api/resources/clustersummaries', '/api/resources/clusterconfigurations'])
    const summaryURL = fetch.mock.calls.map(([input]) => new URL(String(input), 'http://radar.example'))
      .find(url => url.pathname.endsWith('/clustersummaries'))
    expect(summaryURL?.searchParams.get('namespaces')).toBe(namespace ? 'fleet' : namespaces.length ? 'elsewhere,fleet' : null)
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
    vi.unstubAllGlobals()
  }
})

it('scopes report reads to matching and owned summary namespaces and keeps returned plans when coverage omits names', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  Element.prototype.scrollIntoView ??= () => {}
  const path = '/clusterprofiles/_/preview'
  const target = (namespace: string, name: string) => ({ apiVersion: clusterGroup + '/v1beta1', kind: 'SveltosCluster', namespace, name })
  const additional = Array.from({ length: 64 }, (_, index) => target(`team-${index}`, `spoke-${index}`))
  const matchingClusters = [target('fleet', 'spoke-a'), target('other', 'spoke-b'), ...additional]
  const expectedNamespaces = [...matchingClusters.map(ref => ref.namespace), 'retired'].sort().join(',')
  const resource = {
    apiVersion: group + '/v1beta1', kind: 'ClusterProfile', metadata: { name: 'preview', uid: 'preview-uid' },
    spec: { syncMode: 'DryRun', helmCharts: [{}] },
    status: { matchingClusters },
  }
  const owner = { apiVersion: resource.apiVersion, kind: resource.kind, name: 'preview', uid: resource.metadata.uid }
  const fetch = vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://radar.example')
    if (url.pathname.endsWith(path)) return Response.json({ resource })
    if (url.pathname.endsWith('/clustersummaries')) return Response.json([
      { apiVersion: resource.apiVersion, kind: 'ClusterSummary', metadata: { name: 'retired', namespace: 'retired', ownerReferences: [owner] },
        spec: { clusterName: 'old-spoke', clusterNamespace: 'retired', clusterType: 'Sveltos' } },
    ])
    const namespaces = url.searchParams.get('namespaces')?.split(',')
    if (url.pathname.endsWith('/clusterreports') && namespaces?.includes('fleet')) {
      return Response.json({
        items: [{
          apiVersion: resource.apiVersion, kind: 'ClusterReport',
          metadata: { name: 'preview-spoke-a', namespace: 'fleet', ownerReferences: [owner], labels: { 'projectsveltos.io/cluster-type': 'Sveltos' } },
          spec: { clusterName: 'spoke-a', clusterNamespace: 'fleet' },
          status: { releaseReports: [{ chartName: 'preview', releaseNamespace: 'default', action: 'Install' }] },
        }],
        coverage: {
          status: 'partial',
          scope: { type: 'namespaces', namespaces: { count: namespaces.length } },
          read: { type: 'namespaces', namespaces: { count: namespaces.length - 1 } },
          gaps: [{ code: 'user_forbidden', action: 'user_access', namespaces: { count: 1, names: ['other'] } }],
        },
      })
    }
    return Response.json({ error: 'List denied' }, { status: 403 })
  })
  vi.stubGlobal('fetch', fetch)
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['capabilities'], { features: { sveltosReportRedaction: true } })
  const host = document.createElement('div')
  const root = createRoot(host)
  try {
    await act(async () => root.render(
      <MemoryRouter initialEntries={[`/gitops/detail${path}?apiGroup=${group}&target=fleet%2Fspoke-a`]}>
        <QueryClientProvider client={client}>
          <GitOpsView namespaces={[]} onOpenResource={vi.fn()} />
        </QueryClientProvider>
      </MemoryRouter>,
    ))
    await vi.waitFor(async () => {
      await act(async () => {})
      const requests = fetch.mock.calls.map(([input]) => new URL(String(input), 'http://radar.example'))
        .filter(url => url.pathname.endsWith('/clusterreports'))
      expect(requests.map(url => url.searchParams.get('namespaces'))).toContain(expectedNamespaces)
      expect(requests.every(url => url.searchParams.has('namespaces'))).toBe(true)
      expect(host.textContent).toContain('Dry-run plan: 1 install')
      expect(host.textContent).toContain('1 install on 1 cluster: spoke-a')
      expect(host.textContent).toContain('Plan unavailable for 65 clusters')
      expect(host.textContent).not.toContain('Plan pending')
    })
  } finally {
    await act(async () => root.unmount())
    client.clear()
    vi.unstubAllGlobals()
  }
})

it('shows the controller suspension reason in the detail header when targets were not evaluated', () => {
  const name = 'experimental-flags'
  const client = new QueryClient()
  client.setQueryData(resourceQueryOptions('clusterprofiles', '', name, group).queryKey, {
    resource: {
      apiVersion: group + '/v1beta1', kind: 'ClusterProfile', metadata: { name },
      status: { reconciliationSuspended: true, suspensionReason: 'ClusterProfile is paused' },
    },
  })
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
