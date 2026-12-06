// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { DockProvider, ToastProvider } from '@skyhook-io/k8s-ui'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { NavCustomizationProvider, type DisabledFeature } from '../../context/NavCustomization'
import { CapabilitiesProvider } from '../../contexts/CapabilitiesContext'
import { WorkloadViewRoute } from './WorkloadView'

const openCostSpy = vi.fn()
const rightsizingSpy = vi.fn()

vi.mock('../cost/WorkloadCostTab', () => ({
  WorkloadCostTab: ({ kind, namespace, name }: { kind: string; namespace: string; name: string }) => {
    openCostSpy(kind, namespace, name)
    return <div data-testid="workload-cost-tab">OpenCost figures</div>
  },
}))

vi.mock('../resource/DatadogWorkloadCharts', () => ({
  WorkloadCostRightsizing: ({ kind, namespace, name }: { kind: string; namespace: string; name: string }) => {
    rightsizingSpy(kind, namespace, name)
    return <div data-testid="workload-rightsizing-panel">Rightsizing panel</div>
  },
  DatadogSetupHint: () => null,
  DatadogWorkloadCharts: () => null,
  useDatadogWorkloadCharts: () => ({ charts: {}, rightsizing: null, checking: false, configured: false }),
}))

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

let host: HTMLDivElement
let root: ReturnType<typeof createRoot>
let client: QueryClient
let wasOnline: boolean

beforeEach(() => {
  openCostSpy.mockClear()
  rightsizingSpy.mockClear()
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['resource', 'deployments', 'shop', 'api', 'apps'], {
    resource: {
      apiVersion: 'apps/v1',
      kind: 'Deployment',
      metadata: { namespace: 'shop', name: 'api', uid: 'dep-1' },
      spec: { replicas: 1, selector: { matchLabels: { app: 'api' } }, template: { spec: { containers: [{ name: 'api', image: 'nginx:1.25' }] } } },
    },
  })
  wasOnline = onlineManager.isOnline()
  onlineManager.setOnline(false)
})

afterEach(async () => {
  await act(async () => root.unmount())
  host.remove()
  client.clear()
  onlineManager.setOnline(wasOnline)
})

async function renderDeploymentAtCostTab(disabledFeatures?: DisabledFeature[]) {
  const router = createMemoryRouter([{ path: '*', element: <WorkloadViewRoute /> }], {
    initialEntries: [{ pathname: '/workload/deployments/shop/api', search: '?tab=cost&apiGroup=apps' }],
  })
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <ToastProvider>
          <DockProvider>
            <NavCustomizationProvider value={{ embedded: true, disabledFeatures }}>
              <RouterProvider router={router} />
            </NavCustomizationProvider>
          </DockProvider>
        </ToastProvider>
      </QueryClientProvider>,
    )
  })
  return router
}

describe('WorkloadView disabledFeatures', () => {
  it('labels tab Cost and renders both rightsizing and OpenCost when cost is enabled', async () => {
    const router = await renderDeploymentAtCostTab(undefined)
    try {
      const selected = host.querySelector('[role="tab"][aria-selected="true"]')
      expect(selected?.textContent?.trim()).toBe('Cost')
      expect(host.querySelector('[data-testid="workload-rightsizing-panel"]')).not.toBeNull()
      expect(host.querySelector('[data-testid="workload-cost-tab"]')).not.toBeNull()
      expect(rightsizingSpy).toHaveBeenCalledWith('Deployment', 'shop', 'api')
      expect(openCostSpy).toHaveBeenCalledWith('Deployment', 'shop', 'api')
    } finally {
      router.dispose()
    }
  })

  it('keeps tab id cost, labels it Rightsizing, and renders only the rightsizing panel when cost is disabled', async () => {
    const router = await renderDeploymentAtCostTab(['cost'])
    try {
      const selected = host.querySelector('[role="tab"][aria-selected="true"]')
      expect(selected?.textContent?.trim()).toBe('Rightsizing')
      expect(router.state.location.search).toContain('tab=cost')
      expect(host.querySelector('[data-testid="workload-rightsizing-panel"]')).not.toBeNull()
      expect(host.querySelector('[data-testid="workload-cost-tab"]')).toBeNull()
      expect(rightsizingSpy).toHaveBeenCalledWith('Deployment', 'shop', 'api')
      expect(openCostSpy).not.toHaveBeenCalled()
    } finally {
      router.dispose()
    }
  })

  it('hides cached resource audit findings immediately when checks becomes disabled in an open session', async () => {
    client.setQueryData(['audit', 'resource', 'deployments', 'apps', 'shop', 'api', ''], [
      {
        checkID: 'run-as-root',
        kind: 'Deployment',
        group: 'apps',
        namespace: 'shop',
        name: 'api',
        severity: 'warning',
        message: 'Container runs as root',
      },
    ])
    const router = createMemoryRouter([{ path: '*', element: <WorkloadViewRoute /> }], {
      initialEntries: [{ pathname: '/workload/deployments/shop/api', search: '?apiGroup=apps' }],
    })
    const renderAt = async (disabledFeatures?: DisabledFeature[]) => {
      await act(async () => {
        root.render(
          <QueryClientProvider client={client}>
            <ToastProvider>
              <DockProvider>
                <NavCustomizationProvider value={{ embedded: true, disabledFeatures }}>
                  <RouterProvider router={router} />
                </NavCustomizationProvider>
              </DockProvider>
            </ToastProvider>
          </QueryClientProvider>,
        )
      })
    }
    try {
      await renderAt(undefined)
      expect(host.textContent).toContain('Container runs as root')

      await renderAt(['checks'])
      expect(host.textContent).not.toContain('Container runs as root')
    } finally {
      router.dispose()
    }
  })

  it('hides the capacity demand link when capacity is disabled', async () => {
    client.setQueryData(['capabilities'], {
      exec: true,
      localTerminal: false,
      logs: true,
      portForward: true,
      secrets: true,
      secretsUpdate: true,
      helmWrite: true,
      nodeWrite: true,
      karpenter: { state: 'available' },
    })
    client.setQueryData(['workload-pods', 'deployments', 'shop', 'api', 0], {
      pods: [
        {
          name: 'api-pending-1',
          namespace: 'shop',
          phase: 'Pending',
          nodeName: '',
          ready: false,
          restartCount: 0,
          containers: [{ name: 'api', ready: false, restartCount: 0, state: 'waiting' }],
        },
      ],
    })
    const router = createMemoryRouter([{ path: '*', element: <WorkloadViewRoute /> }], {
      initialEntries: [{ pathname: '/workload/deployments/shop/api', search: '?apiGroup=apps' }],
    })
    const renderAt = async (disabledFeatures?: DisabledFeature[]) => {
      await act(async () => {
        root.render(
          <QueryClientProvider client={client}>
            <CapabilitiesProvider>
              <ToastProvider>
                <DockProvider>
                  <NavCustomizationProvider value={{ embedded: true, disabledFeatures }}>
                    <RouterProvider router={router} />
                  </NavCustomizationProvider>
                </DockProvider>
              </ToastProvider>
            </CapabilitiesProvider>
          </QueryClientProvider>,
        )
      })
    }
    try {
      await renderAt(undefined)
      expect(host.textContent).toContain('Evaluate pending pods against Karpenter NodePools')

      await renderAt(['capacity'])
      expect(host.textContent).not.toContain('Evaluate pending pods against Karpenter NodePools')
    } finally {
      router.dispose()
    }
  })

  it('hides the Live Traffic action when traffic is disabled', async () => {
    client.setQueryData(['capabilities'], {
      exec: true,
      localTerminal: false,
      logs: true,
      portForward: true,
      secrets: true,
      secretsUpdate: true,
      helmWrite: true,
      nodeWrite: true,
      features: { trafficRecords: true },
    })
    client.setQueryData(['traffic-sources', 'recent'], {
      detected: [{ name: 'hubble', status: 'available' }],
      notDetected: [],
    })
    const router = createMemoryRouter([{ path: '*', element: <WorkloadViewRoute /> }], {
      initialEntries: [{ pathname: '/workload/deployments/shop/api', search: '?apiGroup=apps' }],
    })
    const renderAt = async (disabledFeatures?: DisabledFeature[]) => {
      await act(async () => {
        root.render(
          <QueryClientProvider client={client}>
            <CapabilitiesProvider>
              <ToastProvider>
                <DockProvider>
                  <NavCustomizationProvider value={{ embedded: true, disabledFeatures }}>
                    <RouterProvider router={router} />
                  </NavCustomizationProvider>
                </DockProvider>
              </ToastProvider>
            </CapabilitiesProvider>
          </QueryClientProvider>,
        )
      })
    }
    try {
      await renderAt(undefined)
      expect(host.textContent).toContain('Live traffic')

      await renderAt(['traffic'])
      expect(host.textContent).not.toContain('Live traffic')
    } finally {
      router.dispose()
    }
  })
})
