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
const dashboardQuery = vi.hoisted(() => ({ state: { data: true, error: null as Error | null, isRefetchError: false } }))

vi.mock('../../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/client')>()),
  useDashboard: () => ({ data: dashboardQuery.state.data ? dashboardData : undefined, isLoading: false, error: dashboardQuery.state.error, isRefetchError: dashboardQuery.state.isRefetchError, dataUpdatedAt: 1, refetch: vi.fn() }),
  useDashboardHelm: () => ({ data: { total: 0, releases: [] } }),
  useIssues: () => ({ data: { issues: [], total: 0, total_matched: 0 }, isLoading: false, isFetching: false, error: null, refetch: vi.fn() }),
  useVersionCheck: () => ({ data: undefined }),
  useCloudConnectSelf: () => ({ data: undefined, isLoading: false }),
  useRadarFeature: () => ({ support: 'supported' }),
  usePrometheusStatus: () => ({ data: undefined }),
  useApplications: () => ({ data: undefined }),
}))

vi.mock('../../hooks/useResourceCounts', () => ({ useResourceCounts: () => ({ counts: {}, loading: false }) }))

vi.mock('../../api/apiResources', () => ({
  useAPIResources: () => ({ data: [{ group: 'aquasecurity.github.io', version: 'v1alpha1', kind: 'VulnerabilityReport', name: 'vulnerabilityreports', namespaced: true, isCrd: true, verbs: ['list', 'get'] }] }),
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

vi.mock('./HomeTop', async (importOriginal) => ({
  ...(await importOriginal<typeof import('./HomeTop')>()),
  HomeTop: ({
    data,
    capacityEnabled,
    onNavigateToUpgradeImpact,
    vulnerabilityTools,
  }: {
    data: { cluster: { upgradeReviewedThrough?: string } }
    capacityEnabled?: boolean
    onNavigateToUpgradeImpact?: () => void
    vulnerabilityTools?: boolean
  }) => (
    <div
      data-testid="home-top"
      data-capacity={capacityEnabled ? 'yes' : 'no'}
      data-upgrade-link={onNavigateToUpgradeImpact ? 'yes' : 'no'}
      data-upgrade-reviewed={data.cluster.upgradeReviewedThrough ?? ''}
      data-vuln-tools={vulnerabilityTools ? 'yes' : 'no'}
    />
  ),
}))

vi.mock('./homeStatusCards', async (importOriginal) => {
  const stub = (id: string) => () => <div data-testid={id} />
  return {
    ...(await importOriginal<typeof import('./homeStatusCards')>()),
    ChangesCard: stub('changes-card'),
    HelmCard: stub('helm-card'),
    GitOpsCard: stub('gitops-card'),
    RolloutsCard: stub('rollouts-card'),
    ChecksCard: stub('checks-card'),
    VulnerabilitiesCard: ({ row }: { row?: unknown }) => <div data-testid="vulnerabilities-card" data-has-vulns={row ? 'yes' : 'no'} />,
    CertificatesCard: stub('certificates-card'),
    CostCard: stub('cost-card'),
    RightsizingCard: stub('rightsizing-card'),
    AlsoInRadarCard: ({ features }: { features: { title: string }[] }) => <div data-testid="also-card" data-features={features.map((f) => f.title).join(',')} />,
    PostgresCard: stub('postgres-card'),
    BackupsCard: stub('backups-card'),
    AgentsCard: stub('agents-card'),
  }
})

vi.mock('../diagnose/LocalDiagnoseAction', () => ({
  IssueDiagnoseButton: () => null,
  useIssueDiagnoseShown: () => false,
}))

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })

let container: HTMLDivElement
let root: ReturnType<typeof createRoot>
let client: QueryClient

beforeEach(() => {
  dashboardQuery.state = { data: true, error: null, isRefetchError: false }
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

const q = (id: string) => container.querySelector(`[data-testid="${id}"]`)
// The Explore Traffic card is HomeSections' own; it is the only card titled Live Traffic.
const trafficCard = () => [...container.querySelectorAll('h3, button, span')].some((el) => el.textContent === 'Live Traffic')

describe('HomeView disabledFeatures', () => {
  it('shows cost, capacity, checks, traffic, the vulnerabilities row and the upgrade link by default', async () => {
    await renderHome(undefined)
    expect(q('cost-card')).not.toBeNull()
    expect(q('checks-card')).not.toBeNull()
    expect(q('vulnerabilities-card')?.getAttribute('data-has-vulns')).toBe('yes')
    expect(trafficCard()).toBe(true)
    const top = q('home-top')
    expect(top?.getAttribute('data-capacity')).toBe('yes')
    expect(top?.getAttribute('data-upgrade-link')).toBe('yes')
    expect(top?.getAttribute('data-upgrade-reviewed')).toBe('1.33')
    expect(top?.getAttribute('data-vuln-tools')).toBe('yes')
    expect(q('also-card')?.getAttribute('data-features')).toContain('Upgrade impact')
    expect(vulnFetchSpy).toHaveBeenCalled()
  })

  it('omits the Cost card when cost is disabled', async () => {
    await renderHome(['cost'])
    expect(q('cost-card')).toBeNull()
    expect(q('home-top')?.getAttribute('data-capacity')).toBe('yes')
    expect(q('checks-card')).not.toBeNull()
  })

  it('leaves Capacity out of the top when capacity is disabled', async () => {
    await renderHome(['capacity'])
    expect(q('home-top')?.getAttribute('data-capacity')).toBe('no')
    expect(q('cost-card')).not.toBeNull()
    expect(q('checks-card')).not.toBeNull()
  })

  it('omits checks, vulnerabilities and every upgrade pointer when checks is disabled', async () => {
    await renderHome(['checks'])
    expect(q('checks-card')).toBeNull()
    expect(q('vulnerabilities-card')).toBeNull()
    expect(vulnFetchSpy).not.toHaveBeenCalled()
    const top = q('home-top')
    expect(top?.getAttribute('data-upgrade-link')).toBe('no')
    expect(top?.getAttribute('data-upgrade-reviewed')).toBe('')
    expect(top?.getAttribute('data-vuln-tools')).toBe('no')
    expect(q('also-card')?.getAttribute('data-features') ?? '').not.toContain('Upgrade impact')
    expect(q('also-card')?.getAttribute('data-features') ?? '').not.toContain('Vulnerabilities')
    expect(q('cost-card')).not.toBeNull()
    expect(trafficCard()).toBe(true)
  })

  it('omits the Traffic card when traffic is disabled', async () => {
    await renderHome(['traffic'])
    expect(trafficCard()).toBe(false)
    expect(q('cost-card')).not.toBeNull()
    expect(q('checks-card')).not.toBeNull()
  })
})

describe('HomeView when a dashboard read fails', () => {
  it('keeps the last figures when a refresh fails', async () => {
    dashboardQuery.state = { data: true, error: new Error('boom'), isRefetchError: true }
    await renderHome()
    expect(q('home-top')).not.toBeNull()
    expect(container.textContent).not.toContain('Failed to load dashboard data')
  })

  it('offers a retry when the first load failed', async () => {
    dashboardQuery.state = { data: false, error: new Error('boom'), isRefetchError: false }
    await renderHome()
    expect(container.textContent).toContain('Failed to load dashboard data: boom')
    expect([...container.querySelectorAll('button')].some((b) => b.textContent === 'Retry')).toBe(true)
  })
})
