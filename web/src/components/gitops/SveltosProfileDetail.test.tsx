// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { expect, it, vi } from 'vitest'
import { SVELTOS_PAUSE_ANNOTATION, type SveltosProfile } from '@skyhook-io/k8s-ui/components/gitops/sveltos'
import { resourceQueryOptions } from '../../api/client'
import { GitOpsView } from './GitOpsView'

const group = 'config.projectsveltos.io'
const clusterGroup = 'lib.projectsveltos.io'
const target = { apiVersion: clusterGroup + '/v1beta1', kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }

vi.mock('../ui/CodeViewer', () => ({
  CodeViewer: ({ code }: { code: string }) => <pre>{code}</pre>,
}))

it.each([
  { kind: 'ClusterProfile', plural: 'clusterprofiles', namespace: '' },
  { kind: 'Profile', plural: 'profiles', namespace: 'fleet' },
])('opens $kind with its manager and target drawer link from generic resource reads', async ({ kind, plural, namespace }) => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const resource = {
    apiVersion: group + '/v1beta1', kind, metadata: { name: 'platform', namespace, uid: 'profile-uid' },
    spec: { syncMode: 'OneTime', tier: 100, policyRefs: [{ kind: 'ConfigMap' }] },
    status: { matchingClusters: [target] },
  }
  const summary = {
    apiVersion: group + '/v1beta1', kind: 'ClusterSummary',
    metadata: { name: 'platform-spoke-a', namespace: 'fleet', ownerReferences: [{ apiVersion: resource.apiVersion, kind, uid: resource.metadata.uid }] },
    spec: { clusterName: 'spoke-a', clusterNamespace: 'fleet', clusterType: 'Sveltos', clusterProfileSpec: resource.spec },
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
    }
    return Response.json({ error: 'Unexpected request' }, { status: 404 })
  })
  vi.stubGlobal('fetch', fetch)
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['capabilities'], { features: {} })
  client.setQueryData(['version-check', '/api'], {})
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
    const button = (label: string) => Array.from(host.querySelectorAll('button')).find(el => el.textContent === label)!
    expect(button('Pause')).toBeUndefined()
    expect(button('Resume')).toBeUndefined()
    await act(async () => button('fleet/spoke-a').click())
    expect(onOpenResource).toHaveBeenCalledWith({ kind: 'sveltosclusters', group: clusterGroup, namespace: 'fleet', name: 'spoke-a' })
    await act(async () => button('Spec').click())
    expect(host.querySelector('pre')?.textContent).toContain('syncMode: OneTime')
    expect(host.querySelector('pre')?.textContent).not.toContain('apiVersion')
    await act(async () => button('YAML').click())
    expect(host.querySelector('pre')?.textContent).toContain(`kind: ${kind}`)
    const managerButton = Array.from(host.querySelectorAll('button')).find(el => el.textContent?.includes('Managed by') && el.textContent.includes('flux-system/platform-addons'))
    expect(managerButton).toBeDefined()
    await act(async () => managerButton!.click())
    expect(host.textContent).toContain('Flux manager destination')
    expect(fetch.mock.calls).toHaveLength(2)
  } finally {
    await act(async () => root.unmount())
    host.remove()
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

it.each([
  { scenario: 'two matching clusters and a Flux manager', matchingClusters: [target, { ...target, name: 'spoke-b' }], suffix: ' across 2 clusters', managed: true },
  { scenario: 'zero matching clusters', matchingClusters: [], suffix: ' across 0 clusters' },
  { scenario: 'unknown matching clusters', matchingClusters: undefined, suffix: ' across matching clusters' },
  { scenario: 'a separate suspension', suspension: 'Maximum consecutive failures reached' },
  { scenario: 'the pause suspension', suspension: 'ClusterProfile is paused' },
])('reviews $scenario before changing the pause annotation', async ({ matchingClusters, suffix, suspension, managed }) => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const apiVersion = group + '/v1beta1'
  let profile: SveltosProfile = {
    apiVersion, kind: 'ClusterProfile',
    metadata: { name: 'platform', resourceVersion: '7', annotations: suspension ? { [SVELTOS_PAUSE_ANNOTATION]: '' } : {} },
    status: { matchingClusters, reconciliationSuspended: !!suspension, suspensionReason: suspension },
  }
  const expectedPath = `/api/sveltos/clusterprofiles/_/platform/${suspension ? 'resume' : 'pause'}`
  const pausePath = `metadata.annotations["${SVELTOS_PAUSE_ANNOTATION}"]`
  const manager = { group: 'kustomize.toolkit.fluxcd.io', kind: 'Kustomization', namespace: 'flux-system', name: 'platform-addons' }
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const { pathname } = new URL(String(input), 'http://radar.example')
    if (pathname === '/api/resources/clusterprofiles/_/platform') return Response.json({ resource: profile, relationships: {} })
    if (pathname === '/api/resources/clustersummaries') return Response.json([])
    if (pathname === '/api/gitops/write-evidence') {
      const object = { group, kind: profile.kind, namespace: '', name: profile.metadata.name }
      return Response.json({
        uid: 'u', resourceVersion: '7', paths: [],
        manager: managed ? { state: 'listed', lead: manager, direct: { object, recorders: [manager] } } : { state: 'none', direct: { object } },
      })
    }
    if (pathname === expectedPath && init?.method === 'POST') {
      profile = { ...profile, metadata: {
        ...profile.metadata, resourceVersion: '8', annotations: suspension ? {} : { [SVELTOS_PAUSE_ANNOTATION]: 'true' },
      } }
      return Response.json({ resourceVersion: '8', paused: !suspension })
    }
    return Response.json({ error: 'Unexpected request' }, { status: 404 })
  })
  vi.stubGlobal('fetch', fetch)
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['capabilities'], { features: { sveltosProfilePause: true, gitopsWriteEvidence: true } })
  client.setQueryData(['version-check', '/api'], {})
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
    const action = suspension ? 'Resume' : 'Pause'
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(button(host, action)).toBeDefined()
    })
    await act(async () => button(host, action)!.click())
    const dialog = document.querySelector('[role="dialog"]')!
    expect(dialog).toBeTruthy()
    if (suspension) {
      expect(dialog.textContent).toContain('Sveltos applies the current profile to every matching cluster.')
      if (suspension === 'ClusterProfile is paused') {
        expect(dialog.textContent).not.toContain('Resuming won’t clear')
      } else {
        expect(dialog.textContent).toContain(`Resuming won’t clear the controller’s suspension. Sveltos reports: ${suspension}`)
      }
    } else {
      expect(dialog.textContent).toContain(`Pausing platform stops Sveltos applying changes to this profile${suffix}.`)
      expect(dialog.textContent).toContain('keeps retrying work and correcting drift where enabled')
      expect(dialog.textContent).toContain('Profile edits and newly matching clusters wait until you resume.')
      expect(dialog.textContent).toContain('Clusters that stop matching keep their deployed resources')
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
    expect(fetch.mock.calls).toContainEqual([
      '/api/gitops/write-evidence',
      expect.objectContaining({ method: 'POST', body: JSON.stringify({
        kind: 'ClusterProfile', group, namespace: '', name: 'platform', paths: [pausePath],
      }) }),
    ])
    await act(async () => confirm().click())
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(button(host, suspension ? 'Pause' : 'Resume')).toBeDefined()
    })
    expect(fetch.mock.calls).toContainEqual([
      expectedPath, expect.objectContaining({ method: 'POST', body: JSON.stringify({ resourceVersion: '7' }) }),
    ])
    const header = host.querySelector('header')?.textContent
    expect(header).toContain(suspension ?? 'Pause requested')
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
    vi.unstubAllGlobals()
  }
})
