// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { NavCustomizationProvider, type NavCustomization } from '../../context/NavCustomization'
import { RIGHTSIZING_SCAN_DESCRIPTION, RightsizingScanView } from './RightsizingScanView'

const state = vi.hoisted(() => ({ scan: undefined as unknown, vpaOf: undefined as unknown, useWorkloadVPAs: vi.fn() }))

vi.mock('../../api/podVPA', () => ({ useWorkloadVPAs: state.useWorkloadVPAs.mockImplementation(() => state.vpaOf) }))

vi.mock('../../api/client', () => ({
  useAutoPromConnect: vi.fn(),
  useClusterInfo: () => ({ data: { context: 'prod' } }),
  usePrometheusStatus: () => ({
    data: { connected: Boolean(state.scan), discovering: false },
    isLoading: false,
    refetch: vi.fn(),
  }),
  useRightsizingScan: () => ({
    data: state.scan,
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
  state.scan = state.vpaOf = undefined
})

async function renderView(nav: NavCustomization, namespaces: string[] = []) {
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/cost/rightsizing']}>
          <NavCustomizationProvider value={nav}>
            <RightsizingScanView namespaces={namespaces} />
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

describe('RightsizingScanView VPA targets', () => {
  const row = {
    container: 'app', resource: 'cpu', currentRequest: '20m', recommendedRequest: '50m', fit: 'under_requested',
    action: 'increase_request', confidence: 'high', sampleCount: 1000, expectedSamples: 2016, recentSampleCount: 12, contextComplete: true,
  }
  const workload = (name: string) => ({ kind: 'Deployment', namespace: 'shop', name, podCount: 1, rows: [row] })
  beforeEach(() => {
    state.scan = {
      scanId: 'rs_test', scanStatus: 'finished', deadlineAt: '2026-09-19T10:03:00Z', state: 'complete',
      scannedAt: '2026-09-19T06:52:54Z', window: '7d', source: 'radar',
      coverage: { workloadsDiscovered: 2, workloadsEvaluated: 2, workloadsWithData: 2, batches: 1, attemptedBatches: 1, completedBatches: 1 },
      workloads: [workload('web'), workload('worker')],
    }
  })

  it('looks each row up by its workload and links the VPA from the open row', async () => {
    const vpa = { kind: 'VerticalPodAutoscaler', group: 'autoscaling.k8s.io', namespace: 'shop', name: 'web-vpa' }
    state.vpaOf = (w: { kind: string; namespace: string; name: string }) =>
      w.kind === 'Deployment' && w.namespace === 'shop' && w.name === 'web' ? { vpa, targets: { app: { cpu: '35m' } }, updateMode: 'Off' } : 'several'
    await renderView({ embedded: true })
    const [web, worker] = [...container.querySelectorAll('button[aria-expanded]')].filter(b => b.textContent?.includes('app'))
    expect(web.textContent).toContain('CPU 35m')
    expect(worker.textContent).toContain('Several VPAs')
    await act(async () => (web as HTMLButtonElement).click())
    const link = [...container.querySelectorAll('a')].find(a => a.textContent === 'web-vpa')
    expect(link?.getAttribute('href')).toContain('verticalpodautoscalers')
  })

  it("reads VPAs in the scan's namespaces, and only when it has rows", async () => {
    await renderView({ embedded: true }, ['shop'])
    expect(state.useWorkloadVPAs).toHaveBeenLastCalledWith(['shop'], true)
    state.scan = { ...(state.scan as object), state: 'unavailable', workloads: null }
    await renderView({ embedded: true }, ['shop'])
    expect(state.useWorkloadVPAs).toHaveBeenLastCalledWith(['shop'], false)
  })

  it('has no VPA column when there is no VPA to show', async () => {
    await renderView({ embedded: true })
    expect(container.textContent).toContain('worker')
    expect(container.textContent).not.toContain('VPA')
  })
})
