// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { DockProvider, SVELTOS_CLUSTER_GROUP, SVELTOS_CONFIG_GROUP, ToastProvider } from '@skyhook-io/k8s-ui'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import * as sveltosApi from '../../api/sveltos'
import { NavCustomizationProvider } from '../../context/NavCustomization'
import { WorkloadView } from './WorkloadView'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const CLUSTER_PROFILE = {
  apiVersion: `${SVELTOS_CONFIG_GROUP}/v1beta1`,
  kind: 'ClusterProfile',
  metadata: { name: 'podinfo', uid: 'uid-cp-1' },
  spec: { syncMode: 'Continuous' },
}

const CLUSTER_REPORT = {
  apiVersion: `${SVELTOS_CONFIG_GROUP}/v1beta1`,
  kind: 'ClusterReport',
  metadata: { namespace: 'fleet', name: 'guardrails-next--sveltos--prod-eks', uid: 'uid-cr-1' },
}

describe('WorkloadView thin Sveltos drawers and host-aware GitOps navigation', () => {
  let host: HTMLDivElement
  let root: ReturnType<typeof createRoot>
  let client: QueryClient
  let wasOnline: boolean
  let detailSpy: ReturnType<typeof vi.spyOn>

  beforeEach(() => {
    host = document.createElement('div')
    document.body.appendChild(host)
    root = createRoot(host)
    client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    client.setQueryData(['resource', 'clusterprofiles', '', 'podinfo', SVELTOS_CONFIG_GROUP], {
      resource: CLUSTER_PROFILE,
      sveltos: {
        profile: {
          matchingCount: 2,
          syncMode: 'Continuous',
          paused: false,
          pauseAnnotationPresent: false,
          pauseState: 'active',
          specSummary: {},
          detailTarget: { group: SVELTOS_CONFIG_GROUP, kind: 'ClusterProfile', name: 'podinfo' },
          detailLabel: 'Open in GitOps',
        },
      },
    })
    client.setQueryData(['resource', 'clusterreports', 'fleet', 'guardrails-next--sveltos--prod-eks', SVELTOS_CONFIG_GROUP], {
      resource: CLUSTER_REPORT,
      sveltos: {
        report: {
          ownerProfile: { group: SVELTOS_CONFIG_GROUP, kind: 'ClusterProfile', name: 'guardrails-next' },
          target: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'prod-eks' },
          plan: {
            state: 'reported',
            detail: 'full',
            previewState: 'wouldConflict',
            summary: '1 conflict · 1 update',
            entriesTotal: 2,
            entries: [
              { source: 'resources', category: 'resource', action: 'Conflict', ref: { group: '', kind: 'ServiceAccount', namespace: 'ops', name: 'guardrails' }, note: 'Already owned' },
              { source: 'resources', category: 'resource', action: 'Update', ref: { group: '', kind: 'ConfigMap', namespace: 'ops', name: 'cfg' }, diff: '--- a\n+++ b\n' },
            ],
          },
          detailTarget: {
            group: SVELTOS_CONFIG_GROUP,
            kind: 'ClusterProfile',
            name: 'guardrails-next',
            target: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'prod-eks' },
          },
          detailLabel: 'Open plan on this cluster',
        },
      },
    })
    wasOnline = onlineManager.isOnline()
    onlineManager.setOnline(false)
    detailSpy = vi.spyOn(sveltosApi, 'useSveltosProfileDetail')
  })

  afterEach(() => {
    act(() => root.unmount())
    host.remove()
    detailSpy.mockRestore()
    client.clear()
    onlineManager.setOnline(wasOnline)
  })

  it('renders Go-provided profile facts without firing a secondary profile detail fetch and navigates in standalone Radar', async () => {
    let navigatedTo = ''
    function CaptureRoute() {
      const loc = useLocation()
      navigatedTo = `${loc.pathname}${loc.search}`
      return <div data-testid="captured">{navigatedTo}</div>
    }

    await act(async () => {
      root.render(
        <QueryClientProvider client={client}>
          <ToastProvider>
            <DockProvider>
              <MemoryRouter initialEntries={['/resources/clusterprofiles?namespaces=fleet']}>
                <Routes>
                  <Route path="/gitops/*" element={<CaptureRoute />} />
                  <Route
                    path="*"
                    element={
                      <WorkloadView
                        kind="clusterprofiles"
                        group={SVELTOS_CONFIG_GROUP}
                        namespace=""
                        name="podinfo"
                        expanded={false}
                        onBack={() => {}}
                      />
                    }
                  />
                </Routes>
              </MemoryRouter>
            </DockProvider>
          </ToastProvider>
        </QueryClientProvider>,
      )
    })

    expect(detailSpy).not.toHaveBeenCalled()
    expect(host.textContent).toContain('Matching clusters')
    const btn = [...host.querySelectorAll('button')].find(el => el.textContent?.includes('Open in GitOps'))!
    expect(btn).toBeDefined()
    await act(async () => btn.click())
    expect(navigatedTo).toBe('/gitops/detail/clusterprofiles/_/podinfo?apiGroup=config.projectsveltos.io&namespaces=fleet')
  })

  it('resolves structured report drawer navigation via host resolveGitOpsDetailRoute + onHostNavigate while keeping the report drawer usable inline', async () => {
    const onHostNavigate = vi.fn()
    const resolveGitOpsDetailRoute = vi.fn(({ kind, namespace, name, target }) => {
      const plural = kind === 'Profile' ? 'profiles' : 'clusterprofiles'
      const qs = new URLSearchParams({ apiGroup: SVELTOS_CONFIG_GROUP })
      if (target) qs.set('target', target)
      return `/gitops/detail/cl_mgmt_us/${plural}/${namespace || '_'}/${name}?${qs}`
    })

    await act(async () => {
      root.render(
        <QueryClientProvider client={client}>
          <NavCustomizationProvider value={{ embedded: true, resolveGitOpsDetailRoute, onHostNavigate }}>
            <ToastProvider>
              <DockProvider>
                <MemoryRouter initialEntries={['/resources/clusterreports']}>
                  <WorkloadView
                    kind="clusterreports"
                    group={SVELTOS_CONFIG_GROUP}
                    namespace="fleet"
                    name="guardrails-next--sveltos--prod-eks"
                    expanded={false}
                    onBack={() => {}}
                  />
                </MemoryRouter>
              </DockProvider>
            </ToastProvider>
          </NavCustomizationProvider>
        </QueryClientProvider>,
      )
    })

    // Report drawer stays a complete inline plan view (entries + summary) without requiring profile-page access.
    expect(host.textContent).toContain('Reported changes')
    expect(host.textContent).toContain('ops/guardrails')
    expect(host.textContent).toContain('ops/cfg')

    const btn = [...host.querySelectorAll('button')].find(el => el.textContent?.includes('Open plan on this cluster'))!
    expect(btn).toBeDefined()
    await act(async () => btn.click())

    expect(resolveGitOpsDetailRoute).toHaveBeenCalledWith({
      kind: 'ClusterProfile',
      group: SVELTOS_CONFIG_GROUP,
      namespace: undefined,
      name: 'guardrails-next',
      target: 'fleet/prod-eks',
    })
    expect(onHostNavigate).toHaveBeenCalledWith(
      '/gitops/detail/cl_mgmt_us/clusterprofiles/_/guardrails-next?apiGroup=config.projectsveltos.io&target=fleet%2Fprod-eks',
    )
  })

  it('routes Sveltos resource drawers without sveltos facts through resolveGitOpsDetailRoute + onHostNavigate via fallback target', async () => {
    client.setQueryData(['resource', 'clusterprofiles', '', 'podinfo', SVELTOS_CONFIG_GROUP], {
      resource: CLUSTER_PROFILE,
    })

    const onHostNavigate = vi.fn()
    const resolveGitOpsDetailRoute = vi.fn(({ kind, name }) => `/gitops/detail/cl_mgmt_us/${kind}/_/${name}`)

    await act(async () => {
      root.render(
        <QueryClientProvider client={client}>
          <NavCustomizationProvider value={{ embedded: true, resolveGitOpsDetailRoute, onHostNavigate }}>
            <ToastProvider>
              <DockProvider>
                <MemoryRouter initialEntries={['/resources/clusterprofiles']}>
                  <WorkloadView
                    kind="clusterprofiles"
                    group={SVELTOS_CONFIG_GROUP}
                    namespace=""
                    name="podinfo"
                    expanded={false}
                    onBack={() => {}}
                  />
                </MemoryRouter>
              </DockProvider>
            </ToastProvider>
          </NavCustomizationProvider>
        </QueryClientProvider>,
      )
    })

    const btn = [...host.querySelectorAll('button')].find(el => el.textContent?.includes('Open in GitOps'))!
    expect(btn).toBeDefined()
    await act(async () => btn.click())

    expect(resolveGitOpsDetailRoute).toHaveBeenCalledWith({
      kind: 'ClusterProfile',
      group: SVELTOS_CONFIG_GROUP,
      namespace: undefined,
      name: 'podinfo',
      target: undefined,
    })
    expect(onHostNavigate).toHaveBeenCalledWith('/gitops/detail/cl_mgmt_us/ClusterProfile/_/podinfo')
  })

  it('keeps Argo CD ManagedBy owner clicks on Radar built-in routes with namespaces when resolveGitOpsDetailRoute is installed', async () => {
    client.setQueryData(['resource', 'deployments', 'prod', 'payments', 'apps'], {
      resource: {
        apiVersion: 'apps/v1',
        kind: 'Deployment',
        metadata: { name: 'payments', namespace: 'prod', uid: 'dep-1' },
        spec: { replicas: 1 },
        status: { readyReplicas: 1 },
      },
      relationships: {
        ownership: {
          children: { complete: true },
          manager: {
            state: 'agree',
            lead: { group: 'argoproj.io', kind: 'Application', namespace: 'argocd', name: 'payments-app' },
            direct: {
              object: { group: 'apps', kind: 'Deployment', namespace: 'prod', name: 'payments' },
              recorders: [{ group: 'argoproj.io', kind: 'Application', namespace: 'argocd', name: 'payments-app' }],
              claims: [{
                manager: { group: 'argoproj.io', kind: 'Application', namespace: 'argocd', name: 'payments-app' },
                source: 'argo-tracking-id',
                check: 'recorded',
              }],
            },
          },
        },
      },
    })

    const onHostNavigate = vi.fn()
    const resolveGitOpsDetailRoute = vi.fn(({ kind, name }) => `/gitops/detail/cl_mgmt_us/${kind}/_/${name}`)
    let navigatedTo = ''
    function CaptureRoute() {
      const loc = useLocation()
      navigatedTo = `${loc.pathname}${loc.search}`
      return <div data-testid="captured">{navigatedTo}</div>
    }

    await act(async () => {
      root.render(
        <QueryClientProvider client={client}>
          <NavCustomizationProvider value={{ embedded: true, resolveGitOpsDetailRoute, onHostNavigate }}>
            <ToastProvider>
              <DockProvider>
                <MemoryRouter initialEntries={['/resources/deployments?namespaces=prod']}>
                  <Routes>
                    <Route path="/gitops/*" element={<CaptureRoute />} />
                    <Route
                      path="*"
                      element={
                        <WorkloadView
                          kind="deployments"
                          group="apps"
                          namespace="prod"
                          name="payments"
                          expanded={false}
                          onBack={() => {}}
                        />
                      }
                    />
                  </Routes>
                </MemoryRouter>
              </DockProvider>
            </ToastProvider>
          </NavCustomizationProvider>
        </QueryClientProvider>,
      )
    })

    const ownerBtn = [...host.querySelectorAll<HTMLButtonElement>('button')].find(el => el.textContent?.includes('payments-app'))
    expect(ownerBtn).toBeDefined()
    await act(async () => ownerBtn!.click())

    expect(resolveGitOpsDetailRoute).not.toHaveBeenCalled()
    expect(onHostNavigate).not.toHaveBeenCalled()
    expect(navigatedTo).toBe('/gitops/detail/applications/argocd/payments-app?namespaces=prod')
  })
})
