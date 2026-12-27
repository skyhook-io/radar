// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToString } from 'react-dom/server'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { DockProvider, ToastProvider } from '@skyhook-io/k8s-ui'
import { expect, it, vi } from 'vitest'
import * as api from '../../api/client'
import { WorkloadView, WorkloadViewRoute } from './WorkloadView'

it.each([
  ['full-page route', undefined, true],
  ['active drawer layer', true, true],
  ['prewarm or outgoing drawer layer', false, false],
] as const)('sets ownership polling for the %s', (_, active, expected) => {
  const client = new QueryClient()
  const hook = vi.spyOn(api, 'useResourceWithRelationships')
  try {
    renderToString(
      <QueryClientProvider client={client}>
        <ToastProvider><DockProvider>
          <MemoryRouter initialEntries={['/workload/configmaps/shop/settings']}>
            {active === undefined
              ? <WorkloadViewRoute />
              : <WorkloadView kind="configmaps" namespace="shop" name="settings" group="" onBack={() => {}} active={active} />}
          </MemoryRouter>
        </DockProvider></ToastProvider>
      </QueryClientProvider>,
    )
    expect(hook).toHaveBeenCalledWith('configmaps', 'shop', 'settings', '', { pollPendingOwnership: expected })
  } finally {
    hook.mockRestore()
    client.clear()
  }
})

it.each([
  ['an open HPA', {}, 15_000],
  ['an HPA opened without its group', { group: '' }, 15_000],
  ['an HPA opened by its short name', { kind: 'hpas', group: '' }, 15_000],
  ['the YAML view', { initialTab: 'yaml' }, undefined],
  ['a hidden drawer layer', { active: false }, undefined],
  ['a custom resource of the same name', { group: 'example.com' }, undefined],
  ['another kind', { kind: 'configmaps', group: '' }, undefined],
  ['a Sveltos cluster profile', { kind: 'clusterprofiles', group: 'config.projectsveltos.io' }, 30_000],
  ['a Sveltos profile', { kind: 'profiles', group: 'config.projectsveltos.io' }, 30_000],
  ['a Sveltos inventory', { kind: 'clusterconfigurations', group: 'config.projectsveltos.io' }, 30_000],
  ['a Sveltos summary', { kind: 'clustersummaries', group: 'config.projectsveltos.io' }, 30_000],
  ['a Sveltos registration', { kind: 'sveltosclusters', group: 'lib.projectsveltos.io' }, 30_000],
  ['a summary without a route group', { kind: 'clustersummaries', group: '', apiVersion: 'config.projectsveltos.io/v1beta1' }, 30_000],
  ['a foreign summary without a route group', { kind: 'clustersummaries', group: '', apiVersion: 'example.org/v1' }, undefined],
  ['an unrelated summary', { kind: 'clustersummaries', group: 'example.org' }, undefined],
  ['the full page', { expanded: true }, 15_000],
  ['the Timeline tab', { expanded: true, tab: 'timeline' }, undefined],
] as const)('sets the re-read interval for %s', (_, { tab, apiVersion, ...props }: { tab?: string; apiVersion?: string; [prop: string]: unknown }, expected) => {
  const client = new QueryClient()
  const hook = vi.spyOn(api, 'useResourceWithRelationships')
  try {
    renderToString(
      <QueryClientProvider client={client}>
        <ToastProvider><DockProvider>
          <MemoryRouter initialEntries={[tab ? `/?tab=${tab}` : '/']}>
            <WorkloadView kind="horizontalpodautoscalers" group="autoscaling" namespace="shop" name="web" expanded={false} onBack={() => {}} {...props} />
          </MemoryRouter>
        </DockProvider></ToastProvider>
      </QueryClientProvider>,
    )
    const interval = hook.mock.calls[0][4]?.refetchInterval
    expect(typeof interval === 'function' ? interval({ apiVersion: apiVersion || `${props.group}/v1` }) : interval).toBe(expected)
  } finally {
    hook.mockRestore()
    client.clear()
  }
})

it.each([
  ['an open Certificate', {}, 15_000],
  ['a Certificate opened without its group', { group: '' }, 15_000],
  ['the YAML view', { initialTab: 'yaml' }, undefined],
  ['a hidden drawer layer', { active: false }, undefined],
  ['the full page', { expanded: true }, 15_000],
  ['the Timeline tab', { expanded: true, tab: 'timeline' }, 15_000],
  ['the YAML tab', { expanded: true, tab: 'yaml' }, undefined],
] as const)('re-reads %s only while cert-manager issues it', (_, { tab, ...props }: { tab?: string; [prop: string]: unknown }, whileIssuing) => {
  const client = new QueryClient()
  const hook = vi.spyOn(api, 'useResourceWithRelationships')
  const certificate = (issuing: string) => ({ apiVersion: 'cert-manager.io/v1', kind: 'Certificate', status: { conditions: [{ type: 'Ready', status: 'True' }, { type: 'Issuing', status: issuing }] } })
  try {
    renderToString(
      <QueryClientProvider client={client}>
        <ToastProvider><DockProvider>
          <MemoryRouter initialEntries={[tab ? `/?tab=${tab}` : '/']}>
            <WorkloadView kind="certificates" group="cert-manager.io" namespace="shop" name="web-tls" expanded={false} onBack={() => {}} {...props} />
          </MemoryRouter>
        </DockProvider></ToastProvider>
      </QueryClientProvider>,
    )
    const interval = hook.mock.calls[0][4]?.refetchInterval
    const at = (resource: unknown) => (typeof interval === 'function' ? interval(resource) : interval)
    expect(at(certificate('True'))).toBe(whileIssuing)
    expect(at(certificate('False'))).toBeUndefined()
    expect(at({ ...certificate('True'), apiVersion: 'example.com/v1' })).toBeUndefined()
    expect(at({ apiVersion: 'cert-manager.io/v1', kind: 'Certificate' })).toBeUndefined()
  } finally {
    hook.mockRestore()
    client.clear()
  }
})

it('re-reads an HPA opened again after its YAML view and another HPA', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  vi.stubGlobal('fetch', vi.fn(async () => Response.json({ error: 'not here' }, { status: 404 })))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const resource = (name: string) => ({ apiVersion: 'autoscaling/v2', kind: 'HorizontalPodAutoscaler', metadata: { namespace: 'shop', name }, spec: { scaleTargetRef: { kind: 'Deployment', name }, maxReplicas: 3 }, status: {} })
  const hook = vi.spyOn(api, 'useResourceWithRelationships').mockImplementation(((_kind: string, _ns: string, name: string) => ({ data: { resource: resource(name) }, isLoading: false, isFetching: false, error: null, refetch: vi.fn() })) as any)
  const host = document.createElement('div')
  const root = createRoot(host)
  const open = (name: string) => act(async () => root.render(
    <QueryClientProvider client={client}>
      <ToastProvider><DockProvider>
        <MemoryRouter>
          <WorkloadView kind="horizontalpodautoscalers" group="autoscaling" namespace="shop" name={name} expanded={false} onBack={() => {}} />
        </MemoryRouter>
      </DockProvider></ToastProvider>
    </QueryClientProvider>,
  ))
  // Other parts of the view read owners through the same hook.
  const interval = () => hook.mock.calls.filter((c) => c[4]?.pollPendingOwnership).at(-1)?.[4]?.refetchInterval
  try {
    await open('web')
    expect(interval()).toBe(15_000)
    await act(async () => [...host.querySelectorAll('button')].find((b) => b.textContent?.trim() === 'YAML')!.click())
    expect(interval()).toBeUndefined()
    await open('api')
    expect(interval()).toBe(15_000)
    await open('web')
    expect(interval()).toBe(15_000)
  } finally {
    act(() => root.unmount())
    hook.mockRestore()
    client.clear()
    vi.unstubAllGlobals()
  }
})

it.each([
  ['an overdue refresh', 'True', 'SecretSynced', false, true],
  ['a failed Issues read', 'True', 'SecretSynced', true, false],
  ['a newer sync failure', 'False', 'SecretSyncedError', false, false],
])('shows the correct ExternalSecret badge with cached Issues after %s', (_, status, reason, failed, overdue) => {
  const client = new QueryClient()
  const group = 'external-secrets.io'
  const queryKey = ['issues', 'resource', 'externalsecrets', group, 'shop', 'db']
  client.setQueryData(['resource', 'externalsecrets', 'shop', 'db', group], { resource: {
    apiVersion: 'external-secrets.io/v1', kind: 'ExternalSecret', metadata: { namespace: 'shop', name: 'db' },
    spec: { refreshInterval: '1h' },
    status: { refreshTime: '2026-12-01T08:00:00Z', conditions: [{ type: 'Ready', status, reason }] },
  } })
  client.setQueryData(queryKey, [{
    id: 'late', category: 'secret_refresh_overdue', severity: 'warning', source: 'condition', reason: 'ExternalSecretRefreshOverdue',
    kind: 'ExternalSecret', group, namespace: 'shop', name: 'db', first_seen: '2026-12-01T10:00:00Z',
  }])
  if (failed) client.getQueryCache().find({ queryKey })!.setState({ status: 'error', error: new Error('Unavailable') })
  try {
    const html = renderToString(
      <QueryClientProvider client={client}>
        <ToastProvider><DockProvider>
          <MemoryRouter>
            <WorkloadView kind="externalsecrets" group={group} namespace="shop" name="db" expanded onBack={() => {}} />
          </MemoryRouter>
        </DockProvider></ToastProvider>
      </QueryClientProvider>,
    )
    expect(html.includes('Refresh overdue')).toBe(overdue)
    expect(html).toContain(status === 'True' ? 'Synced' : 'SecretSyncedError')
  } finally {
    client.clear()
  }
})

it.each([
  ['clusterconfigurations', 'Couldn’t load the installation record.', 'Service recovered'],
  ['sveltosclusters', 'Nothing recorded yet.', 'Sveltos keeps no installation list in pull mode.'],
])('retries the active %s read on Refresh after a server error', async (failedKind, before, after) => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  const group = 'config.projectsveltos.io'
  client.setQueryData(['capabilities'], { features: { sveltosInventory: true } })
  client.setQueryData(['resource', 'clustersummaries', 'team', 'summary', group], { resource: {
    kind: 'ClusterSummary', apiVersion: group + '/v1beta1',
    metadata: { namespace: 'team', name: 'summary', ownerReferences: [{ apiVersion: group + '/v1beta1', kind: 'Profile', name: 'base' }] },
    spec: { clusterNamespace: 'fleet', clusterName: 'east', clusterType: 'Sveltos' },
  }, sveltos: { state: 'Delivered' } })
  const host = document.createElement('div')
  const root = createRoot(host)
  let reads = 0
  vi.stubGlobal('fetch', vi.fn(async url => {
    if (String(url).includes('/resources/' + failedKind + '/fleet/') && ++reads === 1) {
      return Response.json({ error: 'down' }, { status: 500 })
    }
    if (String(url).includes('/clusterconfigurations/fleet/sveltos--east')) {
      if (failedKind === 'sveltosclusters') return Response.json({ resource: {} })
      return Response.json({ resource: { status: { profileResources: [
        { profileName: 'base', Features: [{ resources: [{ kind: 'Service', name: 'recovered' }] }] },
      ] } } })
    }
    if (String(url).includes('/sveltosclusters/fleet/east')) return Response.json({ resource: { spec: { pullMode: true } } })
    return Response.json({ error: 'unavailable' }, { status: 503 })
  }))
  try {
    await act(async () => root.render(
      <QueryClientProvider client={client}>
        <ToastProvider><DockProvider>
          <MemoryRouter>
            <WorkloadView kind="clustersummaries" group={group} namespace="team" name="summary" onBack={() => {}} />
          </MemoryRouter>
        </DockProvider></ToastProvider>
      </QueryClientProvider>,
    ))
    await vi.waitFor(() => expect(host.textContent).toContain(before))
    await act(async () => host.querySelector<HTMLButtonElement>('button[aria-label="Refresh"]')!.click())
    await vi.waitFor(() => expect(host.textContent).toContain(after))
    expect(reads).toBe(2)
  } finally {
    act(() => root.unmount())
    client.clear()
    vi.unstubAllGlobals()
  }
})
