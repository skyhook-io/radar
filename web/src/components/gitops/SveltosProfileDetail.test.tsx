// @vitest-environment jsdom
import { MutationCache, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { expect, it, vi } from 'vitest'
import { SVELTOS_PAUSE_ANNOTATION, type SveltosClusterSummary, type SveltosProfile } from '@skyhook-io/k8s-ui/components/gitops/sveltos'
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

it.each(['ClusterProfile is paused', 'Waiting for operator review'])('shows the reported suspension reason %s when targets were not evaluated', reason => {
  const name = 'experimental-flags'
  const client = new QueryClient()
  client.setQueryData(resourceQueryOptions('clusterprofiles', '', name, group).queryKey, {
    resource: {
      apiVersion: group + '/v1beta1', kind: 'ClusterProfile', metadata: { name },
      status: { reconciliationSuspended: true, suspensionReason: reason },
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
  expect(page.querySelector('header')?.textContent).toContain(reason)
  expect(page.body.textContent).toContain('Paused · targets not evaluated')
  expect(page.body.textContent).not.toContain('No matching clusters')
  client.clear()
})

const pausedSummary: NonNullable<SveltosClusterSummary['status']> = { reconciliationSuspended: true, suspensionReason: 'Cluster is paused' }
const failedSummary: NonNullable<SveltosClusterSummary['status']> = { featureSummaries: [{ featureID: 'Resources', status: 'FailedNonRetriable' }] }

it.each([
  { scenario: 'two matching clusters and a Flux manager', matchingClusters: [target, { ...target, name: 'spoke-b' }], countLabel: 'Last recorded targets · 2 clusters', managed: true },
  { scenario: 'zero matching clusters', matchingClusters: [], countLabel: 'Last recorded targets · 0 clusters' },
  { scenario: 'unknown matching clusters', matchingClusters: undefined },
  { scenario: 'the pause suspension', suspension: 'ClusterProfile is paused' },
  { scenario: 'OneTime with a paused cluster', suspension: 'ClusterProfile is paused', syncMode: 'OneTime', summaryStatus: pausedSummary },
  { scenario: 'DryRun with a feature at its retry limit', suspension: 'ClusterProfile is paused', syncMode: 'DryRun', summaryStatus: failedSummary },
  { scenario: 'a paused profile being deleted', suspension: 'ClusterProfile is paused', terminating: true },
  { scenario: 'an unpaused profile being deleted', terminating: true },
  { scenario: 'a rejected pause', writeMismatch: true },
  { scenario: 'a rejected resume', suspension: 'ClusterProfile is paused', writeMismatch: true },
])('reviews $scenario before changing the pause annotation', async ({ matchingClusters, countLabel, suspension, managed, terminating, syncMode, summaryStatus, writeMismatch }) => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const apiVersion = group + '/v1beta1'
  let profile: SveltosProfile = {
    apiVersion, kind: 'ClusterProfile',
    metadata: {
      name: 'platform', uid: 'profile-uid', resourceVersion: '7',
      annotations: { 'example.org/keep': 'yes', ...(suspension ? { [SVELTOS_PAUSE_ANNOTATION]: '' } : {}) },
      deletionTimestamp: terminating ? '2026-12-06T00:00:00Z' : undefined,
    },
    spec: { syncMode },
    status: { matchingClusters, reconciliationSuspended: !!suspension, suspensionReason: suspension },
  }
  const summaries = [
    { owner: 'profile-uid', status: summaryStatus },
    { owner: 'another-profile', status: { ...pausedSummary, ...failedSummary } },
  ].map(({ owner, status }): SveltosClusterSummary => ({
    apiVersion, kind: 'ClusterSummary',
    metadata: { name: owner + '-spoke-a', namespace: 'fleet', ownerReferences: [{ apiVersion, kind: profile.kind, uid: owner }] },
    spec: { clusterName: target.name, clusterNamespace: target.namespace, clusterType: 'Sveltos' },
    status,
  }))
  const expectedPath = `/api/sveltos/clusterprofiles/_/platform/${suspension ? 'resume' : 'pause'}`
  const pausePath = `metadata.annotations["${SVELTOS_PAUSE_ANNOTATION}"]`
  const manager = { group: 'kustomize.toolkit.fluxcd.io', kind: 'Kustomization', namespace: 'flux-system', name: 'platform-addons' }
  let fluxSuspended = true
  let profileReads = 0
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const { pathname } = new URL(String(input), 'http://radar.example')
    if (pathname === '/api/resources/clusterprofiles/_/platform') {
      profileReads++
      return Response.json({ resource: profile, relationships: {} })
    }
    if (pathname === '/api/resources/clustersummaries') return Response.json(summaries)
    if (pathname === '/api/gitops/write-evidence') {
      const object = { group, kind: profile.kind, namespace: '', name: profile.metadata.name }
      return Response.json({
        uid: 'u', resourceVersion: '7',
        paths: managed ? [{ path: pausePath, lastApplied: 'present', ownedBy: [], ownedByGitOps: false }] : [],
        policy: managed ? { tool: 'fluxcd', auto: !fluxSuspended, selfHeal: !fluxSuspended, suspended: fluxSuspended, prune: false } : undefined,
        manager: managed ? { state: 'agree', lead: manager, direct: {
          object, recorders: [manager], claims: [{ manager, source: 'flux-origin-label', check: 'recorded' }],
        } } : { state: 'none', direct: { object } },
      })
    }
    if (pathname === expectedPath && init?.method === 'POST') {
      return Response.json({ resourceVersion: '8', paused: writeMismatch ? !!suspension : !suspension })
    }
    return Response.json({ error: 'Unexpected request' }, { status: 404 })
  })
  vi.stubGlobal('fetch', fetch)
  const onMutationSuccess = vi.fn()
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
    mutationCache: new MutationCache({ onSuccess: onMutationSuccess }),
  })
  const { queryKey } = resourceQueryOptions('clusterprofiles', '', 'platform', group)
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
    if (terminating && !suspension) {
      expect(button(host, action)?.disabled).toBe(true)
      return
    }
    expect(button(host, action)?.disabled).toBe(false)
    await act(async () => button(host, action)!.click())
    const dialog = document.querySelector('[role="dialog"]')!
    expect(dialog).toBeTruthy()
    if (suspension) {
      expect(dialog.textContent).toContain(terminating
        ? 'Resuming lets Sveltos finish deleting this profile and clean up.'
        : 'Sveltos resumes matching clusters and reconciling in the profile’s sync mode.')
      if (syncMode === 'DryRun') expect(dialog.textContent).toContain('DryRun only reports a plan, including any cleanup.')
      else if (syncMode === 'OneTime') expect(dialog.textContent).toContain('OneTime skips updates to existing matching targets and can clean up former targets.')
      else if (!terminating) expect(dialog.textContent).toContain('Sveltos can clean up former targets.')
      const pausedNote = 'Clusters whose summaries report a pause stay paused.'
      const failedNote = 'Features with a non-retryable failure stay failed until their configuration changes.'
      await vi.waitFor(async () => {
        await act(async () => {})
        expect(dialog.textContent?.includes(pausedNote)).toBe(summaryStatus === pausedSummary)
        expect(dialog.textContent?.includes(failedNote)).toBe(summaryStatus === failedSummary)
      })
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
    expect(fetch.mock.calls).toContainEqual([
      '/api/gitops/write-evidence',
      expect.objectContaining({ method: 'POST', body: JSON.stringify({
        kind: 'ClusterProfile', group, namespace: '', name: 'platform', paths: [pausePath],
      }) }),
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
    expect(fetch.mock.calls).toContainEqual([
      expectedPath, expect.objectContaining({ method: 'POST', body: JSON.stringify({ resourceVersion: '7' }) }),
    ])
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(profileReads).toBeGreaterThan(1)
      expect(client.getQueryState(queryKey)?.fetchStatus).toBe('idle')
      const cached = client.getQueryData<{ resource: SveltosProfile }>(queryKey)?.resource
      expect(cached?.metadata.resourceVersion).toBe('8')
      expect(cached?.metadata.annotations).toEqual({
        'example.org/keep': 'yes',
        ...((writeMismatch ? !!suspension : !suspension) ? { [SVELTOS_PAUSE_ANNOTATION]: suspension ? '' : 'true' } : {}),
      })
      expect(cached?.status?.suspensionReason).toBe(suspension)
      if (writeMismatch) {
        expect(dialog.textContent).toContain(suspension ? 'with the pause annotation still set' : 'without the pause annotation')
        expect(button(host, action)).toBeDefined()
        expect(onMutationSuccess).not.toHaveBeenCalled()
      } else {
        expect(onMutationSuccess).toHaveBeenCalledOnce()
        expect(button(host, suspension ? 'Pause' : 'Resume')).toBeDefined()
        expect(host.querySelector('header')?.textContent).toContain(suspension ? 'Resume requested' : 'Pause requested')
      }
    })
    if (terminating) expect(button(host, 'Pause')?.disabled).toBe(true)
    if (syncMode === 'OneTime') {
      profile = { ...profile, metadata: { ...profile.metadata, resourceVersion: '9', annotations: {} }, status: { matchingClusters: [] } }
      await act(async () => { await client.invalidateQueries({ queryKey }) })
      await vi.waitFor(async () => {
        await act(async () => {})
        expect(host.querySelector('header')?.textContent).not.toContain('Resume requested')
        expect(client.getQueryData<{ resource: SveltosProfile }>(queryKey)?.resource.metadata.resourceVersion).toBe('9')
      })
    }
  } finally {
    await act(async () => root.unmount())
    host.remove()
    client.clear()
    vi.unstubAllGlobals()
  }
})
