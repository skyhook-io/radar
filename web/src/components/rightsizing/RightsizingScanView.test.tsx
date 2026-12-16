// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { NavCustomizationProvider, type NavCustomization } from '../../context/NavCustomization'
import { RIGHTSIZING_SCAN_DESCRIPTION, RightsizingScanView } from './RightsizingScanView'

vi.mock('../../api/client', () => ({
  useAutoPromConnect: vi.fn(),
  useClusterInfo: () => ({ data: { context: 'prod' } }),
  usePrometheusStatus: () => ({
    data: { connected: false, discovering: false },
    isLoading: false,
    refetch: vi.fn(),
  }),
  useRightsizingScan: () => ({
    data: undefined,
    error: null,
    isLoading: false,
    isPending: false,
    isStarting: false,
    isStopping: false,
    statusError: false,
    showingPrevious: false,
    progress: undefined,
    mutateAsync: vi.fn(),
    reset: vi.fn(),
    stop: vi.fn(),
    retryStatus: vi.fn(),
  }),
}))

vi.mock('../../hooks/usePreviousIntegrationSettings', () => ({
  usePreviousIntegrationSettings: () => ({}),
  previousSettingsNote: () => undefined,
}))

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

let container: HTMLDivElement
let root: ReturnType<typeof createRoot>
let client: QueryClient

beforeEach(() => {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
})

afterEach(async () => {
  await act(async () => root.unmount())
  container.remove()
  client.clear()
})

async function renderView(nav: NavCustomization) {
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/cost/rightsizing']}>
          <NavCustomizationProvider value={nav}>
            <RightsizingScanView namespaces={[]} />
          </NavCustomizationProvider>
        </MemoryRouter>
      </QueryClientProvider>,
    )
  })
}

describe('RightsizingScanView cost-disabled copy', () => {
  it('keeps Cost Insights header and Cost Overview copy when cost is enabled', async () => {
    await renderView({ embedded: true, disabledFeatures: [] })
    expect(container.querySelector('h1')?.textContent).toBe('Cost Insights')
    expect(container.textContent).toContain('Understand current allocation and find CPU and memory requests worth tuning.')
    expect(container.textContent).toContain('Cost Overview remains available without it.')
    expect(container.querySelector('nav[aria-label="Cost views"]')).not.toBeNull()
  })

  it('uses neutral Rightsizing header and omits Cost Overview copy when cost is disabled', async () => {
    await renderView({ embedded: true, disabledFeatures: ['cost'] })
    expect(container.querySelector('h1')?.textContent).toBe('Rightsizing')
    expect(container.textContent).toContain(RIGHTSIZING_SCAN_DESCRIPTION)
    expect(container.textContent).toContain('7 days of Kubernetes workload history')
    expect(container.textContent).toContain('Configure metrics for this cluster in the host application or Radar deployment.')
    expect(container.textContent).not.toContain('Cost Insights')
    expect(container.textContent).not.toContain('Understand current allocation')
    expect(container.textContent).not.toContain('Cost Overview')
    expect(container.querySelector('nav[aria-label="Cost views"]')).toBeNull()
    expect(container.textContent).toContain('Methodology')
  })
})
