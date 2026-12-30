// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { NavCustomizationProvider, type DisabledFeature } from '../../context/NavCustomization'
import { CostView } from '../cost/CostView'
import { CapacityView } from '../capacity/CapacityView'
import { AuditView } from '../audit/AuditView'
import { TrafficView } from '../traffic/TrafficView'
import { GPUView } from '../gpus/GPUView'

vi.mock('../rightsizing/RightsizingScanView', () => ({
  RightsizingScanView: () => <div data-testid="rightsizing-scan-view">RightsizingScanView</div>,
}))

vi.mock('../../context/ConnectionContext', () => ({
  useConnection: () => ({ connection: { state: 'connected', context: 'prod' } }),
}))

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
})

afterEach(async () => {
  await act(async () => root.unmount())
  container.remove()
  client.clear()
  vi.unstubAllGlobals()
})

async function renderRoute(path: string, disabledFeatures: DisabledFeature[], element: React.ReactElement) {
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={[path]}>
          <NavCustomizationProvider value={{ embedded: true, disabledFeatures }}>
            {element}
          </NavCustomizationProvider>
        </MemoryRouter>
      </QueryClientProvider>,
    )
  })
}

describe('disabled feature routes render Not available without fetching', () => {
  it('renders Not available on /cost without fetching when cost is disabled', async () => {
    await renderRoute('/cost', ['cost'], <CostView namespaces={[]} onBack={vi.fn()} />)
    expect(container.textContent).toContain('Not available')
    expect(container.textContent).toContain("Cost isn't available.")
    expect(container.textContent).not.toContain('for your role')
    expect(fetchSpy).not.toHaveBeenCalled()
  })

  it('keeps /cost/rightsizing available when cost is disabled', async () => {
    await renderRoute('/cost/rightsizing', ['cost'], <CostView namespaces={[]} onBack={vi.fn()} />)
    expect(container.querySelector('[data-testid="rightsizing-scan-view"]')).not.toBeNull()
    expect(container.textContent).not.toContain('Not available')
  })

  it.each(['/capacity', '/capacity/demand', '/capacity/activity', '/capacity/pools/default'])(
    'renders Not available on %s without fetching when capacity is disabled',
    async (path) => {
      await renderRoute(path, ['capacity'], <CapacityView onOpenResource={vi.fn()} />)
      expect(container.textContent).toContain('Not available')
      expect(container.textContent).toContain("Capacity isn't available.")
      expect(container.textContent).not.toContain('for your role')
      expect(fetchSpy).not.toHaveBeenCalled()
    },
  )

  it.each([
    ['/checks', 'Checks'],
    ['/audit', 'Checks'],
    ['/checks/upgrade', 'Upgrade impact'],
    ['/checks/vulnerabilities', 'Vulnerabilities'],
  ])(
    'renders Not available on %s without fetching when checks is disabled',
    async (path, label) => {
      await renderRoute(path, ['checks'], <AuditView namespaces={[]} onNavigateToResource={vi.fn()} />)
      expect(container.textContent).toContain('Not available')
      expect(container.textContent).toContain(`${label} isn't available.`)
      expect(container.textContent).not.toContain('for your role')
      expect(fetchSpy).not.toHaveBeenCalled()
    },
  )

  it('renders Not available on /traffic without fetching when traffic is disabled', async () => {
    await renderRoute('/traffic', ['traffic'], <TrafficView namespaces={[]} />)
    expect(container.textContent).toContain('Not available')
    expect(container.textContent).toContain("Live Traffic isn't available.")
    expect(container.textContent).not.toContain('for your role')
    expect(fetchSpy).not.toHaveBeenCalled()
  })

  it.each(['/gpus', '/gpus/devices', '/gpus/workloads'])(
    'renders Not available on %s without fetching when gpus is disabled',
    async (path) => {
      await renderRoute(
        path,
        ['gpus'],
        <GPUView
          namespaces={[]}
          selectedResource={null}
          onOpenResource={vi.fn()}
          onCloseResource={vi.fn()}
          onClearNamespaces={vi.fn()}
        />,
      )
      expect(container.textContent).toContain('Not available')
      expect(container.textContent).toContain("GPUs isn't available.")
      expect(container.textContent).not.toContain('for your role')
      expect(fetchSpy).not.toHaveBeenCalled()
    },
  )
})
