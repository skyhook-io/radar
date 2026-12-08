// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { DockProvider, ToastProvider } from '@skyhook-io/k8s-ui'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { CapabilitiesProvider } from '../../contexts/CapabilitiesContext'
import { WorkloadViewRoute } from './WorkloadView'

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

async function renderDeployment(canPatch: boolean) {
  client.setQueryData(['capabilities'], { workloadWrites: writes(false), features: { workloadImages: true } })
  client.setQueryData(['capabilities', 'shop'], { workloadWrites: writes(canPatch), features: { workloadImages: true } })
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
})
