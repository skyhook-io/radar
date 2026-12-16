// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ToastProvider, type AppRow, type AppWorkload } from '@skyhook-io/k8s-ui'
import { NavCustomizationProvider, type DisabledFeature } from '../../context/NavCustomization'
import { ApplicationsView } from './ApplicationsView'

const idle = { data: undefined, isLoading: false, isFetching: false, isPending: false, isSuccess: false, isError: false, error: null }

function deployment(name: string): AppWorkload {
  return { kind: 'Deployment', group: 'apps', namespace: 'shop', name, health: 'healthy', ready: 1, desired: 1, restarts: 0 }
}

const multiWorkloadApp: AppRow = {
  key: 'shop/checkout',
  name: 'checkout',
  namespace: 'shop',
  health: 'healthy',
  workloads: [deployment('api'), deployment('worker')],
}

vi.mock('../../api/client', () => ({
  useApplications: () => ({ ...idle, data: { applications: [multiWorkloadApp] }, isSuccess: true, dataUpdatedAt: 0, refetch: () => {} }),
  useApplicationHistory: () => ({ ...idle, isSuccess: true }),
  useGitOpsTree: () => idle,
  useHelmRelease: () => idle,
  useIssues: () => idle,
  useRadarFeature: () => ({ support: 'supported' }),
  useWorkloadHistory: () => idle,
  useTopology: () => idle,
}))

vi.mock('../../api/workloadSource', () => ({
  supportsWorkloadSource: () => false,
  useWorkloadSources: () => null,
  WORKLOAD_SOURCES_MAX: 24,
  workloadSourceTargetKey: (t: { kind: string; group?: string; namespace: string; name: string }) =>
    `${(t.group ?? '').toLowerCase()}/${t.kind.toLowerCase()}/${t.namespace}/${t.name}`,
}))

vi.mock('../../context/ConnectionContext', () => ({
  useConnection: () => ({ connection: { state: 'connected', context: 'test' } }),
}))

vi.mock('../../context/TimelineSource', () => ({
  useTimelineSource: () => ({ capabilities: { mode: 'local' }, useEvents: () => ({ data: [], isLoading: false, isError: false }) }),
}))

vi.mock('../cost/ApplicationCostTab', () => ({
  ApplicationCostTab: () => <div data-testid="application-cost-tab">ApplicationCostTab</div>,
}))

vi.mock('../workload/WorkloadView', () => ({
  WorkloadView: () => <div data-testid="workload-view" />,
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

async function renderAppDetail(disabledFeatures?: DisabledFeature[], extraParams = '') {
  const search = `?app=shop%2Fcheckout${extraParams ? `&${extraParams}` : ''}`
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <ToastProvider>
          <MemoryRouter initialEntries={[`/applications${search}`]}>
            <NavCustomizationProvider value={{ embedded: true, disabledFeatures }}>
              <ApplicationsView namespaces={['shop']} onOpenResource={vi.fn()} />
            </NavCustomizationProvider>
          </MemoryRouter>
        </ToastProvider>
      </QueryClientProvider>,
    )
  })
  await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)) })
}

describe('ApplicationsView disabledFeatures', () => {
  it('shows Cost tab and renders ApplicationCostTab for multi-workload app when cost is enabled', async () => {
    await renderAppDetail(undefined, 'view=cost')
    const tabLabels = [...container.querySelectorAll('[role="tab"]')].map((el) => el.textContent?.trim())
    expect(tabLabels).toContain('Cost')
    expect(container.querySelector('[data-testid="application-cost-tab"]')).not.toBeNull()
  })

  it('omits Cost tab and does not render ApplicationCostTab when cost is disabled', async () => {
    await renderAppDetail(['cost'], 'view=cost')
    const tabLabels = [...container.querySelectorAll('[role="tab"]')].map((el) => el.textContent?.trim())
    expect(tabLabels).not.toContain('Cost')
    expect(container.querySelector('[data-testid="application-cost-tab"]')).toBeNull()
  })
})
