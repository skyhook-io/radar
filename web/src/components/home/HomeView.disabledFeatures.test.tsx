// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { NavCustomizationProvider, type DisabledFeature } from '../../context/NavCustomization'
import { HomeView } from './HomeView'

const dashboardData = {
  cluster: {
    name: 'prod-us',
    platform: 'eks',
    version: 'v1.31.0',
    connected: true,
    upgradeReviewedThrough: '1.33',
  },
  health: { healthy: 5, warning: 0, error: 0, warningEvents: 0 },
  problems: [],
  resourceCounts: {
    pods: { total: 5, running: 5 },
    deployments: { total: 2, available: 2 },
    statefulSets: { total: 0, ready: 0, unready: 0 },
    daemonSets: { total: 0, ready: 0, unready: 0 },
    services: 2,
    ingresses: 0,
    nodes: { total: 2, ready: 2, notReady: 0, cordoned: 0, draining: 0 },
    namespaces: 2,
    jobs: { total: 0, active: 0, succeeded: 0, failed: 0 },
    cronJobs: { total: 0, active: 0, suspended: 0 },
    configMaps: 1,
    secrets: 1,
    pvcs: { total: 0, bound: 0, pending: 0, unbound: 0 },
    gateways: 0,
    routes: 0,
  },
  recentChanges: [],
  trafficSummary: null,
  metrics: null,
  metricsServerAvailable: false,
  audit: {
    danger: 1,
    warning: 2,
    passing: 10,
    totalResources: 5,
    categories: {},
  },
}

const vulnFetchSpy = vi.fn()

vi.mock('../../api/client', () => ({
  ApiError: class extends Error { status = 0 },
  useDashboard: () => ({ data: dashboardData, isLoading: false, error: null, dataUpdatedAt: 1, refetch: vi.fn() }),
  useDashboardCRDs: () => ({ data: { topCRDs: [] } }),
  useDashboardHelm: () => ({ data: { total: 0, releases: [] } }),
  useIssues: () => ({ data: { issues: [], total: 0, total_matched: 0 }, isLoading: false, isFetching: false, error: null, refetch: vi.fn() }),
  useVersionCheck: () => ({ data: undefined }),
  useCloudConnectSelf: () => ({ data: undefined, isLoading: false }),
  useRadarFeature: () => ({ support: 'supported' }),
}))

vi.mock('../../api/apiResources', () => ({
  useAPIResources: () => ({ data: [{ group: 'aquasecurity.github.io', kind: 'VulnerabilityReport', name: 'vulnerabilityreports', namespaced: true }] }),
}))

vi.mock('../../api/vulnerabilities', () => ({
  hasVulnerabilityReports: () => true,
  isKindUnknown: () => false,
  readSettles: () => false,
  useVulnerabilities: (_params: unknown, enabled: boolean) => {
    if (enabled) vulnFetchSpy()
    return {
      data: enabled
        ? {
            summary: { imagesScanned: 2, imagesUnscanned: 0, imagesWithCritical: 1, fixableCriticalHighCves: 3 },
            coverage: { status: 'complete', scope: { namespaces: { count: 1 } }, gaps: [] },
          }
        : undefined,
      error: null,
    }
  },
}))

vi.mock('../../context/ConnectionContext', () => ({
  useConnection: () => ({ connection: { state: 'connected', context: 'prod-us' } }),
}))

vi.mock('../../contexts/CapabilitiesContext', () => ({
  useCapabilitiesContext: () => ({
    deployment: { mode: 'cloud' },
    karpenter: { state: 'available' },
    features: {},
  }),
}))

vi.mock('./CostCard', () => ({
  CostCard: () => <div data-testid="cost-card">CostCard</div>,
}))

vi.mock('./CapacityCard', () => ({
  CapacityCard: () => <div data-testid="capacity-card">CapacityCard</div>,
}))

vi.mock('./ClusterHealthCard', () => ({
  ClusterHealthCard: ({
    onNavigateToUpgradeImpact,
    cluster,
    vulnerabilityTools,
  }: {
    onNavigateToUpgradeImpact?: () => void
    cluster: { upgradeReviewedThrough?: string }
    vulnerabilityTools?: boolean
  }) => (
    <div
      data-testid="cluster-health"
      data-upgrade-link={onNavigateToUpgradeImpact ? 'yes' : 'no'}
      data-upgrade-reviewed={cluster.upgradeReviewedThrough ?? ''}
      data-vuln-tools={vulnerabilityTools ? 'yes' : 'no'}
    />
  ),
}))

vi.mock('./TopologyPreview', () => ({ TopologyPreview: () => <div /> }))
vi.mock('./HelmSummary', () => ({ HelmSummary: () => <div /> }))
vi.mock('./ActivitySummary', () => ({ ActivitySummary: () => <div /> }))
vi.mock('./TrafficSummary', () => ({ TrafficSummary: () => <div data-testid="traffic-card">TrafficSummary</div> }))
vi.mock('../diagnose/LocalDiagnoseAction', () => ({
  IssueDiagnoseButton: () => null,
  useIssueDiagnoseShown: () => false,
}))

vi.mock('@skyhook-io/k8s-ui', async () => {
  const actual = await vi.importActual<typeof import('@skyhook-io/k8s-ui')>('@skyhook-io/k8s-ui')
  return {
    ...actual,
    AuditCard: ({ vulnerabilities }: { vulnerabilities?: unknown }) => (
      <div data-testid="audit-card" data-has-vulns={vulnerabilities ? 'yes' : 'no'} />
    ),
  }
})

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

let container: HTMLDivElement
let root: ReturnType<typeof createRoot>
let client: QueryClient

beforeEach(() => {
  vulnFetchSpy.mockClear()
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

async function renderHome(disabledFeatures?: DisabledFeature[]) {
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <NavCustomizationProvider value={{ embedded: true, disabledFeatures }}>
            <HomeView
              namespaces={[]}
              onNavigateToView={vi.fn()}
              onNavigateToResourceKind={vi.fn()}
              onNavigateToResource={vi.fn()}
              onNavigateToUpgradeImpact={vi.fn()}
            />
          </NavCustomizationProvider>
        </MemoryRouter>
      </QueryClientProvider>,
    )
  })
}

describe('HomeView disabledFeatures', () => {
  it('renders Cost, Capacity, Audit, and Traffic cards, vulnerabilities row, and upgrade link by default', async () => {
    await renderHome(undefined)
    expect(container.querySelector('[data-testid="cost-card"]')).not.toBeNull()
    expect(container.querySelector('[data-testid="capacity-card"]')).not.toBeNull()
    expect(container.querySelector('[data-testid="traffic-card"]')).not.toBeNull()
    const audit = container.querySelector('[data-testid="audit-card"]')
    expect(audit).not.toBeNull()
    expect(audit?.getAttribute('data-has-vulns')).toBe('yes')
    const health = container.querySelector('[data-testid="cluster-health"]')
    expect(health?.getAttribute('data-upgrade-link')).toBe('yes')
    expect(health?.getAttribute('data-upgrade-reviewed')).toBe('1.33')
    expect(health?.getAttribute('data-vuln-tools')).toBe('yes')
    expect(vulnFetchSpy).toHaveBeenCalled()
  })

  it('omits CostCard when cost is disabled', async () => {
    await renderHome(['cost'])
    expect(container.querySelector('[data-testid="cost-card"]')).toBeNull()
    expect(container.querySelector('[data-testid="capacity-card"]')).not.toBeNull()
    expect(container.querySelector('[data-testid="audit-card"]')).not.toBeNull()
  })

  it('omits CapacityCard when capacity is disabled', async () => {
    await renderHome(['capacity'])
    expect(container.querySelector('[data-testid="capacity-card"]')).toBeNull()
    expect(container.querySelector('[data-testid="cost-card"]')).not.toBeNull()
    expect(container.querySelector('[data-testid="audit-card"]')).not.toBeNull()
  })

  it('omits AuditCard, vulnerabilities row, and upgrade link when checks is disabled', async () => {
    await renderHome(['checks'])
    expect(container.querySelector('[data-testid="audit-card"]')).toBeNull()
    expect(vulnFetchSpy).not.toHaveBeenCalled()
    const health = container.querySelector('[data-testid="cluster-health"]')
    expect(health?.getAttribute('data-upgrade-link')).toBe('no')
    expect(health?.getAttribute('data-upgrade-reviewed')).toBe('')
    expect(health?.getAttribute('data-vuln-tools')).toBe('no')
    expect(container.querySelector('[data-testid="cost-card"]')).not.toBeNull()
    expect(container.querySelector('[data-testid="capacity-card"]')).not.toBeNull()
    expect(container.querySelector('[data-testid="traffic-card"]')).not.toBeNull()
  })

  it('omits TrafficSummary when traffic is disabled', async () => {
    await renderHome(['traffic'])
    expect(container.querySelector('[data-testid="traffic-card"]')).toBeNull()
    expect(container.querySelector('[data-testid="cost-card"]')).not.toBeNull()
    expect(container.querySelector('[data-testid="capacity-card"]')).not.toBeNull()
    expect(container.querySelector('[data-testid="audit-card"]')).not.toBeNull()
  })
})
