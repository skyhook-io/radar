// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { CapabilitiesProvider } from '../../../contexts/CapabilitiesContext'
import { WorkloadRenderer } from './WorkloadRenderer'
import type { ResourceRef } from '../../../types'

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

function Search() {
  return <output>{useLocation().search}</output>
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

async function render(canPatchInNamespace: boolean, reason?: 'radar_ceiling' | 'user_denied', scaleBlockedBy?: ResourceRef[]) {
  const refusal = reason && {
    reasons: { 'workloadWrites.deployments': reason },
    needs: reason === 'radar_ceiling' ? { 'workloadWrites.deployments': { capabilities: ['operate'], namespace: 'shop' } } : undefined,
  }
  client.setQueryData(['capabilities'], { workloadWrites: writes(false) })
  client.setQueryData(['capabilities', 'shop'], { workloadWrites: writes(canPatchInNamespace), ...refusal })
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <CapabilitiesProvider>
          <MemoryRouter>
            <WorkloadRenderer kind="deployments" data={deployment} scaleBlockedBy={scaleBlockedBy} />
            <Search />
          </MemoryRouter>
        </CapabilitiesProvider>
      </QueryClientProvider>,
    )
  })
}

const scaleButton = () => [...host.querySelectorAll('button')].find(button => button.textContent?.trim() === 'Scale')
const hasScale = () => scaleButton() !== undefined

describe('WorkloadRenderer Scale', () => {
  it('is hidden from a person who cannot patch Deployments in the namespace', async () => {
    await render(false)
    expect(hasScale()).toBe(false)
  })

  it('is offered to a person who can patch Deployments in the namespace', async () => {
    await render(true)
    expect(hasScale()).toBe(true)
    expect(scaleButton()?.disabled).toBe(false)
  })

  it('is hidden when the person\'s own permissions deny the patch', async () => {
    await render(false, 'user_denied')
    expect(hasScale()).toBe(false)
  })

  it('is shown disabled with the reason when the Radar ceiling refuses the patch', async () => {
    await render(false, 'radar_ceiling')
    expect(scaleButton()?.disabled).toBe(true)
    expect(scaleButton()?.getAttribute('aria-label')).toBe("Can't scale: Not enabled for Radar on this cluster: needs operate in shop.")
  })
})

it('links View Pods to the workload and its namespace', async () => {
  await render(false)
  await act(async () => [...host.querySelectorAll('button')].find((b) => b.textContent?.includes('View Pods'))!.click())
  const params = new URLSearchParams(host.querySelector('output')!.textContent!)
  expect(Object.fromEntries(params)).toEqual({ ownerGroup: 'apps', ownerKind: 'Deployment', ownerName: 'api', ownerNamespace: 'shop', namespace: 'shop' })
})

it('keeps reading the HPA, whose stabilization wait can end without a change event', async () => {
  const queryKey = ['resource', 'horizontalpodautoscalers', 'shop', 'api', 'autoscaling']
  await render(true, undefined, [{ kind: 'HorizontalPodAutoscaler', group: 'autoscaling', namespace: 'shop', name: 'api' }])
  const query = client.getQueryCache().find({ queryKey })!
  const interval = query.observers[0].options.refetchInterval as (q: typeof query) => number | undefined
  expect(interval(query)).toBeUndefined()
  await act(async () => { client.setQueryData(queryKey, { resource: {} }) })
  expect(interval(query)).toBe(15_000)
})
