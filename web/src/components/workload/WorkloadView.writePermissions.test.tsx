// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { createMemoryRouter, MemoryRouter, RouterProvider } from 'react-router-dom'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { DockProvider, RESOURCE_ACTION_IDS, ToastProvider } from '@skyhook-io/k8s-ui'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { CapabilitiesProvider } from '../../contexts/CapabilitiesContext'
import { resourceActionAccessKey } from '../../api/resourceActions'
import { WorkloadView, WorkloadViewRoute } from './WorkloadView'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

let host: HTMLDivElement
let root: ReturnType<typeof createRoot>
let client: QueryClient
let wasOnline: boolean

const writes = (allowed: boolean) => ({
  deployments: allowed,
  daemonSets: allowed,
  statefulSets: allowed,
  rollouts: allowed,
  workflows: allowed,
  createWorkflows: allowed,
  cronJobs: allowed,
  createJobs: allowed,
})

beforeEach(() => {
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

async function renderDeployment(canPatch: boolean, reason?: 'radar_ceiling' | 'user_denied') {
  const refusal = reason && {
    reasons: { 'workloadWrites.deployments': reason },
    needs: reason === 'radar_ceiling' ? { 'workloadWrites.deployments': { capabilities: ['operate'], namespace: 'shop' } } : undefined,
  }
  client.setQueryData(['capabilities'], { workloadWrites: writes(false), features: { workloadImages: true } })
  client.setQueryData(['capabilities', 'shop'], { workloadWrites: writes(canPatch), features: { workloadImages: true }, ...refusal })
  const router = createMemoryRouter([{ path: '*', element: <WorkloadViewRoute /> }], {
    initialEntries: [{ pathname: '/workload/deployments/shop/api', search: '?apiGroup=apps' }],
  })
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <CapabilitiesProvider>
          <ToastProvider>
            <DockProvider>
              <RouterProvider router={router} />
            </DockProvider>
          </ToastProvider>
        </CapabilitiesProvider>
      </QueryClientProvider>,
    )
  })
  return router
}

const buttonLabels = () => [...host.querySelectorAll('button')].map(button => button.textContent?.trim())

describe('WorkloadView workload write actions', () => {
  it.each([undefined, true])('offers Flux Operator actions only on a Radar that serves them (flag=%s)', async fluxOperatorActions => {
    const group = 'fluxcd.controlplane.io'
    client.setQueryData(['capabilities'], { features: { gitopsActionCapabilities: true, fluxOperatorActions } })
    client.setQueryData(['resource', 'resourcesets', 'flux-system', 'apps', group], { resource: {
      kind: 'ResourceSet', apiVersion: group + '/v1', metadata: { name: 'apps', namespace: 'flux-system', uid: 'rs-1' }, spec: {},
    } })
    await act(async () => root.render(
      <QueryClientProvider client={client}>
        <CapabilitiesProvider><ToastProvider><DockProvider>
          <MemoryRouter>
            <WorkloadView kind="resourcesets" group={group} namespace="flux-system" name="apps" expanded onBack={() => {}} />
          </MemoryRouter>
        </DockProvider></ToastProvider></CapabilitiesProvider>
      </QueryClientProvider>,
    ))
    const served = fluxOperatorActions === true
    expect(buttonLabels().includes('Reconcile')).toBe(served)
    expect(buttonLabels().includes('Suspend')).toBe(served)
    expect(client.getQueryCache().findAll({ queryKey: ['gitops-action-capabilities'], type: 'active' })
      .filter(query => !query.isDisabled())).toHaveLength(served ? 1 : 0)
  })

  it.each([false, true])('shows the ClusterProfile action in both views (expanded=%s)', async expanded => {
    const group = 'config.projectsveltos.io'
    const action = RESOURCE_ACTION_IDS.sveltosClusterProfilePause
    client.setQueryData(['capabilities'], {
      features: { resourceActions: true },
      reviewedActions: { contractVersion: 1, actions: [action] },
    })
    client.setQueryData(['resource', 'clusterprofiles', '', 'fleet', group], { resource: {
      kind: 'ClusterProfile', apiVersion: group + '/v1beta1', metadata: { name: 'fleet', uid: 'cp-1' }, spec: {},
    } })
    client.setQueryData(resourceActionAccessKey(action, '', 'fleet', 'cp-1'), { access: 'allowed' })
    await act(async () => root.render(
      <QueryClientProvider client={client}>
        <CapabilitiesProvider><ToastProvider><DockProvider>
          <MemoryRouter>
            <WorkloadView kind="clusterprofiles" group={group} namespace="" name="fleet" expanded={expanded} onBack={() => {}} />
          </MemoryRouter>
        </DockProvider></ToastProvider></CapabilitiesProvider>
      </QueryClientProvider>,
    ))
    expect(buttonLabels().filter(label => label === 'Pause…')).toHaveLength(1)
  })

  it.each([false, true])('only checks Job access on the full page and refreshes it there (suspended=%s)', async suspended => {
    const label = suspended ? 'Resume' : 'Suspend'
    const action = 'batch/Job/' + label.toLowerCase()
    const key = resourceActionAccessKey(action, 'shop', 'worker', 'job-1')
    client.setQueryData(['capabilities'], {
      features: { resourceActions: true },
      reviewedActions: { contractVersion: 1, actions: [action] },
    })
    client.setQueryData(['resource', 'jobs', 'shop', 'worker', 'batch'], { resource: {
      kind: 'Job', apiVersion: 'batch/v1', metadata: { namespace: 'shop', name: 'worker', uid: 'job-1' },
      spec: { suspend: suspended, template: { spec: { containers: [{ name: 'worker', image: 'busybox' }] } } },
    } })
    client.setQueryData(['kueue-admission', 'batch', 'jobs', 'shop', 'worker', 'job-1'], { uid: 'job-1', workloads: [] })
    const mount = (expanded: boolean) => act(async () => root.render(
      <QueryClientProvider client={client}>
        <CapabilitiesProvider><ToastProvider><DockProvider>
          <MemoryRouter initialEntries={['/workload/jobs/shop/worker?apiGroup=batch']}>
            <WorkloadView kind="jobs" group="batch" namespace="shop" name="worker" expanded={expanded} onBack={() => {}} />
          </MemoryRouter>
        </DockProvider></ToastProvider></CapabilitiesProvider>
      </QueryClientProvider>,
    ))
    await mount(false)
    expect(client.getQueryState(key)).toBeUndefined()
    expect(buttonLabels()).not.toContain(label)
    client.setQueryData(key, { access: 'allowed' })
    await mount(true)
    expect(buttonLabels()).toContain(label)
    await act(async () => host.querySelector<HTMLButtonElement>('[aria-label="Refresh"]')!.click())
    expect(client.getQueryState(key)?.isInvalidated).toBe(true)
  })

  it('hides Restart, Rollback and Set image from a person who cannot patch the Deployment', async () => {
    const router = await renderDeployment(false)
    try {
      const labels = buttonLabels()
      expect(labels).not.toContain('Restart')
      expect(labels).not.toContain('Rollback')
      expect(labels).not.toContain('Set image')
    } finally {
      router.dispose()
    }
  })

  it('offers Restart, Rollback and Set image to a person who can patch the Deployment', async () => {
    const router = await renderDeployment(true)
    try {
      const labels = buttonLabels()
      expect(labels).toContain('Restart')
      expect(labels).toContain('Rollback')
      expect(labels).toContain('Set image')
    } finally {
      router.dispose()
    }
  })

  it('hides Restart, Rollback and Set image when the person\'s own permissions deny the patch', async () => {
    const router = await renderDeployment(false, 'user_denied')
    try {
      const labels = buttonLabels()
      expect(labels).not.toContain('Restart')
      expect(labels).not.toContain('Rollback')
      expect(labels).not.toContain('Set image')
    } finally {
      router.dispose()
    }
  })

  it('shows Restart, Rollback and Set image disabled with the reason when the Radar ceiling refuses the patch', async () => {
    const router = await renderDeployment(false, 'radar_ceiling')
    try {
      for (const label of ['Restart', 'Rollback', 'Set image']) {
        const button = [...host.querySelectorAll('button')].find(candidate => candidate.textContent?.trim() === label)
        expect(button?.disabled, label).toBe(true)
        expect(button?.getAttribute('aria-label'), label).toContain('Not enabled for Radar on this cluster: needs operate in shop.')
      }
    } finally {
      router.dispose()
    }
  })
})
