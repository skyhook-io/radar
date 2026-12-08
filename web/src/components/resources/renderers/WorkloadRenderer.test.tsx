// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { CapabilitiesProvider } from '../../../contexts/CapabilitiesContext'
import { WorkloadRenderer } from './WorkloadRenderer'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

let host: HTMLDivElement
let root: ReturnType<typeof createRoot>
let client: QueryClient
let wasOnline: boolean

const deployment = {
  apiVersion: 'apps/v1',
  kind: 'Deployment',
  metadata: { namespace: 'shop', name: 'api', uid: 'dep-1' },
  spec: { replicas: 2 },
  status: { replicas: 2, readyReplicas: 2, availableReplicas: 2, updatedReplicas: 2 },
}

const writes = (deployments: boolean) => ({ deployments, daemonSets: false, statefulSets: false, rollouts: false })

beforeEach(() => {
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  wasOnline = onlineManager.isOnline()
  onlineManager.setOnline(false)
})

afterEach(async () => {
  await act(async () => root.unmount())
  host.remove()
  client.clear()
  onlineManager.setOnline(wasOnline)
})

async function render(canPatchInNamespace: boolean) {
  client.setQueryData(['capabilities'], { workloadWrites: writes(false) })
  client.setQueryData(['capabilities', 'shop'], { workloadWrites: writes(canPatchInNamespace) })
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <CapabilitiesProvider>
          <MemoryRouter>
            <WorkloadRenderer kind="deployments" data={deployment} />
          </MemoryRouter>
        </CapabilitiesProvider>
      </QueryClientProvider>,
    )
  })
}

const hasScale = () => [...host.querySelectorAll('button')].some(button => button.textContent?.trim() === 'Scale')

describe('WorkloadRenderer Scale', () => {
  it('is hidden from a person who cannot patch Deployments in the namespace', async () => {
    await render(false)
    expect(hasScale()).toBe(false)
  })

  it('is offered to a person who can patch Deployments in the namespace', async () => {
    await render(true)
    expect(hasScale()).toBe(true)
  })
})
