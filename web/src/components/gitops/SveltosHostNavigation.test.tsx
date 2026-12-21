// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, useEffect } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { SVELTOS_CLUSTER_GROUP, SVELTOS_CONFIG_GROUP } from '@skyhook-io/k8s-ui'
import type {
  SveltosClusterDetail as SveltosClusterDetailData,
  SveltosDetailRouteTarget,
  SveltosProfileDetail as SveltosProfileDetailData,
} from '@skyhook-io/k8s-ui/types/sveltos'
import { NavCustomizationProvider } from '../../context/NavCustomization'
import { defaultGitOpsDetailPath, useGitOpsDetailNav } from './gitops-navigation'
import { SveltosClusterDetail } from './SveltosClusterDetail'
import { SveltosProfileDetail } from './SveltosProfileDetail'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

function createClient() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['capabilities'], { features: { sveltos: true } })
  client.setQueryData(['version-check', '/api'], { currentVersion: 'dev' })
  return client
}

function LocationProbe() {
  const loc = useLocation()
  return <output data-testid="loc">{`${loc.pathname}${loc.search}${loc.hash}`}</output>
}

const spokeRef = {
  group: SVELTOS_CLUSTER_GROUP,
  kind: 'SveltosCluster' as const,
  namespace: 'fleet',
  name: 'prod-eks',
}

const profileDetail: SveltosProfileDetailData = {
  context: 'mgmt-us',
  kind: 'ClusterProfile',
  namespace: '',
  name: 'podinfo',
  uid: 'cp-pod-1',
  generation: 1,
  syncMode: 'Continuous',
  paused: false,
  pauseAnnotationPresent: false,
  pauseState: 'active',
  dependsOn: ['platform-base'],
  source: {  label: '1 Helm chart' },
  delivery: {
    scope: 'all',
    bucket: 'delivered',
    state: 'delivered',
    badgeLabel: 'Delivered',
    badgeSeverity: 'success',
    breakdown: '1/1 delivered',
    certainty: 'exact',
    counts: { total: 1, delivered: 1 },
  },
  stateCounts: {  delivered: 1 },
  specSummary: {},
  targets: {
    items: [{
      ref: spokeRef,
      state: 'delivered',
      summaryRef: { group: SVELTOS_CONFIG_GROUP, kind: 'ClusterSummary', namespace: 'fleet', name: 'podinfo-prod-eks' },
      features: [{ featureID: 'Helm', status: 'Provisioned' }],
    }],
    total: 1,
  },
  cleanup: { items: [], total: 0 },
  removalPreviews: { items: [], total: 0 },
  coverage: {},
  relationships: {
    ownership: {
      children: { complete: true },
      manager: {
        state: 'agree',
        lead: { group: 'argoproj.io', kind: 'Application', namespace: 'argocd', name: 'fleet-profiles' },
        direct: {
          object: { group: SVELTOS_CONFIG_GROUP, kind: 'ClusterProfile', namespace: '', name: 'podinfo' },
          recorders: [{ group: 'argoproj.io', kind: 'Application', namespace: 'argocd', name: 'fleet-profiles' }],
          claims: [{
            manager: { group: 'argoproj.io', kind: 'Application', namespace: 'argocd', name: 'fleet-profiles' },
            source: 'argo-tracking-id',
            check: 'recorded',
          }],
        },
      },
    },
  },
}

const clusterDetail: SveltosClusterDetailData = {
  context: 'mgmt-us',
  registration: {
    ref: { ...spokeRef, uid: 'registration-uid' },
    ready: true,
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
    { profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'podinfo' }, targetDelivery: { ref: { group: 'lib.projectsveltos.io', kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }, state: 'delivered' },    },
  ], total: 1 },
  coverage: {},
}

const clusterAppliedDetail: SveltosClusterDetailData = {
  ...clusterDetail,
  applied: { items: [
    {
      profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'podinfo' },
      appliedState: 'recorded',
      resources: { items: [{ ref: { group: 'apps', kind: 'Deployment', namespace: 'edge', name: 'podinfo' },     deploymentType: 'Remote' }], total: 1 },
    },
    {
      profile: { group: 'config.projectsveltos.io', kind: 'Profile', namespace: 'fleet', name: 'empty-prof' },
      appliedState: 'recorded',
      resources: { items: [], total: 0 },
      charts: { items: [], total: 0 },
    },
  ], total: 2 },
}

afterEach(() => {
  vi.restoreAllMocks()
})

describe('resolveGitOpsDetailRoute host navigation seam', () => {
  it('routes SveltosProfileDetail Sveltos cross-links through resolveGitOpsDetailRoute while keeping Argo CD ManagedByChip owner on Radar built-in routes', async () => {
    vi.spyOn(globalThis, 'fetch').mockImplementation(async input => {
      const url = typeof input === 'string' ? input : input instanceof Request ? input.url : String(input)
      if (url.includes('/api/sveltos/profiles/clusterprofiles/_/podinfo')) {
        return new Response(JSON.stringify(profileDetail), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      if (url.includes('/api/gitops/capabilities')) {
        return new Response(JSON.stringify({ permissions: {} }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      return new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } })
    })

    const onHostNavigate = vi.fn()
    const resolveGitOpsDetailRoute = vi.fn((t: SveltosDetailRouteTarget) => {
      const qs = new URLSearchParams()
      if (t.target) qs.set('target', t.target)
      const suffix = qs.toString() ? `?${qs}` : ''
      return `/hub/gitops/detail/cl_mgmt/${t.kind}/${t.namespace || '_'}/${t.name}${suffix}`
    })

    const host = document.createElement('div')
    document.body.append(host)
    const root = createRoot(host)
    const client = createClient()

    try {
      await act(async () => {
        root.render(
          <QueryClientProvider client={client}>
            <NavCustomizationProvider value={{ embedded: true, resolveGitOpsDetailRoute, onHostNavigate }}>
              <MemoryRouter initialEntries={['/gitops/detail/clusterprofiles/_/podinfo?namespaces=fleet']}>
                <Routes>
                  <Route
                    path="*"
                    element={
                      <>
                        <LocationProbe />
                        <SveltosProfileDetail
                          kind="clusterprofiles"
                          namespace=""
                          name="podinfo"
                          namespaces={['fleet']}
                          onOpenResource={() => {}}
                        />
                      </>
                    }
                  />
                </Routes>
              </MemoryRouter>
            </NavCustomizationProvider>
          </QueryClientProvider>,
        )
      })
      await act(async () => {
        await new Promise(resolve => setTimeout(resolve, 20))
      })

      // 1. Target cluster link (profile -> cluster).
      const clusterLink = host.querySelector<HTMLAnchorElement>('a[href="/hub/gitops/detail/cl_mgmt/SveltosCluster/fleet/prod-eks"]')
      expect(clusterLink).not.toBeNull()
      await act(async () => {
        clusterLink!.click()
      })
      expect(onHostNavigate).toHaveBeenCalledWith('/hub/gitops/detail/cl_mgmt/SveltosCluster/fleet/prod-eks')

      // 2. Dependency link (profile -> dependency profile).
      const depLink = host.querySelector<HTMLAnchorElement>('a[href="/hub/gitops/detail/cl_mgmt/ClusterProfile/_/platform-base"]')
      expect(depLink).not.toBeNull()
      await act(async () => {
        depLink!.click()
      })
      expect(onHostNavigate).toHaveBeenCalledWith('/hub/gitops/detail/cl_mgmt/ClusterProfile/_/platform-base')

      // 3. ManagedByChip owner jump (profile -> owning Argo Application) stays on Radar's built-in route with namespaces preserved.
      const callsBeforeOwner = onHostNavigate.mock.calls.length
      const ownerBtn = [...host.querySelectorAll<HTMLButtonElement>('button')].find(b => b.textContent?.includes('fleet-profiles'))
      expect(ownerBtn).toBeDefined()
      await act(async () => {
        ownerBtn!.click()
      })
      expect(onHostNavigate.mock.calls.length).toBe(callsBeforeOwner)
      expect(resolveGitOpsDetailRoute).not.toHaveBeenCalledWith(expect.objectContaining({ name: 'fleet-profiles' }))
      expect(host.querySelector('[data-testid="loc"]')?.textContent).toBe(
        '/gitops/detail/applications/argocd/fleet-profiles?namespaces=fleet',
      )
    } finally {
      await act(async () => {
        root.unmount()
      })
      host.remove()
    }
  })

  it('keeps the Flux owner route, namespaces, and ai-run context intact when resolveGitOpsDetailRoute is installed', async () => {
    const onHostNavigate = vi.fn()
    const resolveGitOpsDetailRoute = vi.fn((t: SveltosDetailRouteTarget) => `/hub/sveltos/${t.kind}/${t.namespace || '_'}/${t.name}`)

    let navApi: ReturnType<typeof useGitOpsDetailNav> | undefined
    function Harness() {
      const nav = useGitOpsDetailNav()
      useEffect(() => { navApi = nav })
      return <LocationProbe />
    }

    const host = document.createElement('div')
    document.body.append(host)
    const root = createRoot(host)

    try {
      await act(async () => {
        root.render(
          <NavCustomizationProvider value={{ embedded: true, resolveGitOpsDetailRoute, onHostNavigate }}>
            <MemoryRouter initialEntries={['/issues?namespaces=prod&ai-run=run-old']}>
              <Routes>
                <Route path="*" element={<Harness />} />
              </Routes>
            </MemoryRouter>
          </NavCustomizationProvider>,
        )
      })

      // Flux owner jump also keeps built-in route + namespaces + ai-run.
      await act(async () => {
        navApi!.openOwner({ tool: 'fluxcd', kind: 'kustomizations', namespace: 'flux-system', name: 'infra' })
      })
      expect(resolveGitOpsDetailRoute).not.toHaveBeenCalled()
      expect(onHostNavigate).not.toHaveBeenCalled()
      expect(host.querySelector('[data-testid="loc"]')?.textContent).toBe(
        '/gitops/detail/kustomizations/flux-system/infra?namespaces=prod&ai-run=run-old',
      )

    } finally {
      await act(async () => {
        root.unmount()
      })
      host.remove()
    }
  })

  it('routes every SveltosClusterDetail profile cross-link (Profiles tab, Applied tab, Empty Applied line) through resolveGitOpsDetailRoute + onHostNavigate', async () => {
    vi.spyOn(globalThis, 'fetch').mockImplementation(async input => {
      const url = typeof input === 'string' ? input : input instanceof Request ? input.url : String(input)
      if (url.includes('/api/sveltos/clusters/sveltos/fleet/prod-eks') && url.includes('include=applied')) {
        return new Response(JSON.stringify(clusterAppliedDetail), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      if (url.includes('/api/sveltos/clusters/sveltos/fleet/prod-eks')) {
        return new Response(JSON.stringify(clusterDetail), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      return new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } })
    })

    const onHostNavigate = vi.fn()
    const resolveGitOpsDetailRoute = vi.fn((t: SveltosDetailRouteTarget) => {
      const qs = new URLSearchParams()
      if (t.target) qs.set('target', t.target)
      const suffix = qs.toString() ? `?${qs}` : ''
      return `/hub/gitops/detail/cl_mgmt/${t.kind}/${t.namespace || '_'}/${t.name}${suffix}`
    })

    const host = document.createElement('div')
    document.body.append(host)
    const root = createRoot(host)
    const client = createClient()

    try {
      await act(async () => {
        root.render(
          <QueryClientProvider client={client}>
            <NavCustomizationProvider value={{ embedded: true, resolveGitOpsDetailRoute, onHostNavigate }}>
              <MemoryRouter initialEntries={['/gitops/detail/sveltosclusters/fleet/prod-eks']}>
                <SveltosClusterDetail target={spokeRef} onOpenResource={() => {}} />
              </MemoryRouter>
            </NavCustomizationProvider>
          </QueryClientProvider>,
        )
      })
      await act(async () => {
        await new Promise(resolve => setTimeout(resolve, 20))
      })

      // 1. Profiles tab link (cluster -> profile pinned with ?target=).
      const profileLink = host.querySelector<HTMLAnchorElement>(
        'a[href="/hub/gitops/detail/cl_mgmt/ClusterProfile/_/podinfo?target=sveltos%2Ffleet%2Fprod-eks"]',
      )
      expect(profileLink).not.toBeNull()
      await act(async () => {
        profileLink!.click()
      })
      expect(onHostNavigate).toHaveBeenCalledWith(
        '/hub/gitops/detail/cl_mgmt/ClusterProfile/_/podinfo?target=sveltos%2Ffleet%2Fprod-eks',
      )

      // 2. Applied tab links (populated group + empty applied profile line).
      const appliedTab = [...host.querySelectorAll<HTMLButtonElement>('button[role="tab"]')].find(b => b.textContent?.includes('Applied'))!
      await act(async () => {
        appliedTab.click()
      })
      await act(async () => {
        await new Promise(resolve => setTimeout(resolve, 20))
      })

      const appliedProfileLink = host.querySelector<HTMLAnchorElement>(
        'a[href="/hub/gitops/detail/cl_mgmt/ClusterProfile/_/podinfo?target=sveltos%2Ffleet%2Fprod-eks"]',
      )
      expect(appliedProfileLink).not.toBeNull()
      const emptyProfileLink = host.querySelector<HTMLAnchorElement>(
        'a[href="/hub/gitops/detail/cl_mgmt/Profile/fleet/empty-prof?target=sveltos%2Ffleet%2Fprod-eks"]',
      )
      expect(emptyProfileLink).not.toBeNull()
      await act(async () => {
        emptyProfileLink!.click()
      })
      expect(onHostNavigate).toHaveBeenCalledWith(
        '/hub/gitops/detail/cl_mgmt/Profile/fleet/empty-prof?target=sveltos%2Ffleet%2Fprod-eks',
      )
    } finally {
      await act(async () => {
        root.unmount()
      })
      host.remove()
    }
  })

  it('defaults to Radar built-in routes when resolveGitOpsDetailRoute is omitted', async () => {
    expect(defaultGitOpsDetailPath({
      kind: 'ClusterProfile',
      group: SVELTOS_CONFIG_GROUP,
      name: 'podinfo',
      target: 'sveltos/fleet/prod-eks',
    })).toBe('/gitops/detail/clusterprofiles/_/podinfo?apiGroup=config.projectsveltos.io&target=sveltos%2Ffleet%2Fprod-eks')

    expect(defaultGitOpsDetailPath({
      kind: 'SveltosCluster',
      group: SVELTOS_CLUSTER_GROUP,
      namespace: 'fleet',
      name: 'prod-eks',
    })).toBe('/gitops/detail/sveltosclusters/fleet/prod-eks?apiGroup=lib.projectsveltos.io')

    vi.spyOn(globalThis, 'fetch').mockImplementation(async input => {
      const url = typeof input === 'string' ? input : input instanceof Request ? input.url : String(input)
      if (url.includes('/api/sveltos/profiles/clusterprofiles/_/podinfo')) {
        return new Response(JSON.stringify(profileDetail), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      return new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } })
    })

    const host = document.createElement('div')
    document.body.append(host)
    const root = createRoot(host)
    const client = createClient()

    try {
      await act(async () => {
        root.render(
          <QueryClientProvider client={client}>
            <MemoryRouter initialEntries={['/gitops/detail/clusterprofiles/_/podinfo']}>
              <Routes>
                <Route
                  path="*"
                  element={
                    <>
                      <LocationProbe />
                      <SveltosProfileDetail
                        kind="clusterprofiles"
                        namespace=""
                        name="podinfo"
                        namespaces={[]}
                        onOpenResource={() => {}}
                      />
                    </>
                  }
                />
              </Routes>
            </MemoryRouter>
          </QueryClientProvider>,
        )
      })
      await act(async () => {
        await new Promise(resolve => setTimeout(resolve, 20))
      })

      const clusterLink = host.querySelector<HTMLAnchorElement>(
        'a[href="/gitops/detail/sveltosclusters/fleet/prod-eks?apiGroup=lib.projectsveltos.io"]',
      )
      expect(clusterLink).not.toBeNull()
      await act(async () => {
        clusterLink!.click()
      })
      expect(host.querySelector('[data-testid="loc"]')?.textContent).toBe(
        '/gitops/detail/sveltosclusters/fleet/prod-eks?apiGroup=lib.projectsveltos.io',
      )
    } finally {
      await act(async () => {
        root.unmount()
      })
      host.remove()
    }
  })
})
