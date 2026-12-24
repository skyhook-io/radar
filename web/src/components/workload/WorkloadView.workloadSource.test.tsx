// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { DockProvider, ToastProvider } from '@skyhook-io/k8s-ui'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import * as workloadSourceApi from '../../api/workloadSource'
import { WorkloadView } from './WorkloadView'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const DEPLOYMENT = {
  apiVersion: 'apps/v1',
  kind: 'Deployment',
  metadata: { namespace: 'shop', name: 'web', uid: 'uid-web-1' },
  spec: {
    replicas: 1,
    template: { spec: { containers: [{ name: 'web', image: 'ghcr.io/skyhook-io/web:v1' }] } },
  },
  status: { readyReplicas: 1, replicas: 1 },
}

describe('WorkloadView workloadSource query gating', () => {
  let host: HTMLDivElement
  let root: ReturnType<typeof createRoot>
  let client: QueryClient
  let wasOnline: boolean
  let hookSpy: ReturnType<typeof vi.spyOn>

  beforeEach(() => {
    host = document.createElement('div')
    document.body.appendChild(host)
    root = createRoot(host)
    client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    client.setQueryData(['resource', 'deployments', 'shop', 'web', 'apps'], {
      resource: DEPLOYMENT,
    })
    wasOnline = onlineManager.isOnline()
    onlineManager.setOnline(false)
    hookSpy = vi.spyOn(workloadSourceApi, 'useWorkloadSource')
  })

  afterEach(() => {
    act(() => root.unmount())
    host.remove()
    hookSpy.mockRestore()
    client.clear()
    onlineManager.setOnline(wasOnline)
  })

  function lastEnabledArg(): boolean | undefined {
    const call = hookSpy.mock.calls.at(-1)
    return call?.[3] as boolean | undefined
  }

  async function renderView(
    props: Partial<React.ComponentProps<typeof WorkloadView>>,
    initialEntry = '/resources/deployments',
  ) {
    await act(async () => {
      root.render(
        <QueryClientProvider client={client}>
          <ToastProvider>
            <DockProvider>
              <MemoryRouter key={initialEntry} initialEntries={[initialEntry]}>
                <WorkloadView
                  kind="deployments"
                  group="apps"
                  namespace="shop"
                  name="web"
                  onBack={() => {}}
                  {...props}
                />
              </MemoryRouter>
            </DockProvider>
          </ToastProvider>
        </QueryClientProvider>,
      )
    })
  }

  it('enables workload source on drawer overview, disables on drawer YAML, and toggles with the YAML button', async () => {
    // Drawer opened to overview (even if the background page URL carries ?tab=deploys).
    await renderView({ expanded: false, initialTab: 'detail' }, '/applications?tab=deploys')
    expect(lastEnabledArg()).toBe(true)

    // Clicking the YAML toggle hides the overview and disables the query.
    const yamlButton = [...host.querySelectorAll('button')].find((b) => b.textContent?.trim() === 'YAML')
    expect(yamlButton).toBeDefined()
    await act(async () => {
      yamlButton!.click()
    })
    expect(lastEnabledArg()).toBe(false)

    // Clicking YAML again returns to overview and re-enables the query.
    await act(async () => {
      yamlButton!.click()
    })
    expect(lastEnabledArg()).toBe(true)
  })

  it('keeps the running source and omits the ambiguity notice when the header names Sveltos', async () => {
    const key = ['resource', 'deployments', 'shop', 'web', 'apps']
    const workload = { kind: 'Deployment', group: 'apps', namespace: 'shop', name: 'web' }
    hookSpy.mockImplementation(() => ({
      data: {
        workload,
        observedAt: '2026-12-05T21:00:00Z',
        images: [],
        deploymentUnknown: { reason: 'manager_ambiguous' },
      },
    }))
    await renderView({ expanded: true }, '/workload/deployments/shop/web')
    expect(host.textContent).toContain("Radar couldn't identify a single GitOps manager.")
    const manager = { kind: 'ClusterProfile', group: 'config.projectsveltos.io', name: 'podinfo' }
    await act(async () => {
      client.setQueryData(key, {
        resource: DEPLOYMENT,
        relationships: { ownership: { manager: {
          state: 'claimed', lead: manager, direct: {
            object: workload, claims: [{ manager, source: 'sveltos-profile', check: 'local' }],
          },
        } } },
      })
    })
    await renderView({ expanded: true }, '/workload/deployments/shop/web?tab=overview')
    expect(host.textContent).toContain('podinfo')
    expect(host.textContent).toContain('No active pods to inspect for running code.')
    expect(host.textContent).not.toContain("Radar couldn't identify a single GitOps manager.")
  })

  it('does not enable workload source when the drawer opens directly to YAML', async () => {
    await renderView({ expanded: false, initialTab: 'yaml' })
    expect(hookSpy).toHaveBeenCalled()
    for (const call of hookSpy.mock.calls) {
      expect(call[3]).toBe(false)
    }
  })

  it('enables workload source in expanded mode only on the overview tab', async () => {
    await renderView({ expanded: true }, '/workload/deployments/shop/web')
    expect(lastEnabledArg()).toBe(true)

    await renderView({ expanded: true }, '/workload/deployments/shop/web?tab=yaml')
    expect(lastEnabledArg()).toBe(false)

    await renderView({ expanded: true }, '/workload/deployments/shop/web?tab=timeline')
    expect(lastEnabledArg()).toBe(false)
  })
})
