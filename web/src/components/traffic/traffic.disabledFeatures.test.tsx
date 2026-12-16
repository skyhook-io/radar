// @vitest-environment jsdom
import { act, useEffect } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { DockProvider, useDock } from '@skyhook-io/k8s-ui'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { NavCustomizationProvider, type DisabledFeature } from '../../context/NavCustomization'
import { CapabilitiesProvider } from '../../contexts/CapabilitiesContext'
import {
  useActiveTrafficSource,
  useTrafficAvailable,
  useTrafficConnectionStatus,
  useTrafficFlows,
  useTrafficRecords,
  useTrafficSources,
} from '../../api/traffic'
import { SeeTrafficLink } from '../vulnerabilities/traffic'
import { BottomDock } from '../dock/BottomDock'
import { TrafficFlowListTab } from '../dock/TrafficFlowListTab'

vi.mock('../../context/RadarUpgradeHost', () => ({ useRadarUpgradeHost: () => ({}) }))
vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

let container: HTMLDivElement
let root: ReturnType<typeof createRoot>
let client: QueryClient
let fetchSpy: ReturnType<typeof vi.fn>

beforeEach(() => {
  fetchSpy = vi.fn(() => new Promise<Response>(() => {}))
  vi.stubGlobal('fetch', fetchSpy)
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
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
  client.setQueryData(['version-check'], { currentVersion: 'v1.0.0', updateAvailable: false })
})

afterEach(async () => {
  await act(async () => root.unmount())
  container.remove()
  client.clear()
  vi.unstubAllGlobals()
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
})

function TrafficHooksProbe() {
  const available = useTrafficAvailable(true)
  useTrafficSources()
  useTrafficFlows()
  useTrafficRecords({ match: { endpoints: [{ namespace: 'shop', name: 'web' }] } })
  useActiveTrafficSource()
  useTrafficConnectionStatus(true)
  return <div data-testid="available">{available ? 'yes' : 'no'}</div>
}

function DockSeed({ openFlowTab }: { openFlowTab: boolean }) {
  const { addTab } = useDock()
  useEffect(() => {
    if (openFlowTab) addTab({ type: 'traffic-flows', title: 'Traffic Flows' })
  }, [openFlowTab, addTab])
  return null
}

async function renderWith(disabledFeatures: DisabledFeature[] | undefined, node: React.ReactElement) {
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <CapabilitiesProvider>
          <MemoryRouter initialEntries={['/checks/vulnerabilities?namespaces=shop']}>
            <NavCustomizationProvider value={{ embedded: true, disabledFeatures }}>
              {node}
            </NavCustomizationProvider>
          </MemoryRouter>
        </CapabilitiesProvider>
      </QueryClientProvider>,
    )
  })
  await act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 0))
  })
}

function trafficFetchUrls(): string[] {
  return fetchSpy.mock.calls.map(([input]) => String(input)).filter((url) => url.includes('/traffic'))
}

describe('traffic disabledFeatures', () => {
  it('disables traffic queries and reports useTrafficAvailable as false without fetching', async () => {
    await renderWith(['traffic'], <TrafficHooksProbe />)
    expect(container.querySelector('[data-testid="available"]')?.textContent).toBe('no')
    expect(trafficFetchUrls()).toEqual([])
  })

  it('reports useTrafficAvailable as false immediately when traffic is disabled even with cached sources', async () => {
    client.setQueryData(['traffic-sources', 'recent'], {
      detected: [{ name: 'hubble', status: 'available' }],
      notDetected: [],
    })
    await renderWith(undefined, <TrafficHooksProbe />)
    expect(container.querySelector('[data-testid="available"]')?.textContent).toBe('yes')

    await renderWith(['traffic'], <TrafficHooksProbe />)
    expect(container.querySelector('[data-testid="available"]')?.textContent).toBe('no')
  })

  it('omits SeeTrafficLink and does not fetch when traffic is disabled', async () => {
    const workload = { kind: 'Deployment', group: 'apps', namespace: 'shop', name: 'web' }
    await renderWith(['traffic'], <SeeTrafficLink workload={workload} />)
    expect(container.querySelector('button')).toBeNull()
    expect(trafficFetchUrls()).toEqual([])

    client.setQueryData(['traffic-sources', 'recent'], {
      detected: [{ name: 'hubble', status: 'available' }],
      notDetected: [],
    })
    await renderWith(undefined, <SeeTrafficLink workload={workload} />)
    expect(container.textContent).toContain('See traffic')

    await renderWith(['traffic'], <SeeTrafficLink workload={workload} />)
    expect(container.querySelector('button')).toBeNull()
  })

  it('does not render TrafficFlowListTab and removes traffic-flows dock tabs when traffic is disabled', async () => {
    await renderWith(['traffic'], <TrafficFlowListTab />)
    expect(container.textContent).toBe('')

    await renderWith(
      ['traffic'],
      <DockProvider>
        <DockSeed openFlowTab={true} />
        <BottomDock viewNamespaces={[]} />
      </DockProvider>,
    )
    expect(container.textContent).not.toContain('Traffic Flows')
    expect(container.querySelector('input[placeholder="Filter flows..."]')).toBeNull()
  })
})
