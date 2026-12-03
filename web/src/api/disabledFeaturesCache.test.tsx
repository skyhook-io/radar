// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { NavCustomizationProvider, type DisabledFeature } from '../context/NavCustomization'
import {
  useAuditBadges,
  useCapacityOverview,
  useDashboard,
  useOpenCostSummary,
  useOpenCostWorkload,
  useResourceAudit,
} from './client'
import { useVulnerabilities } from './vulnerabilities'
import { useCNPGWorkspace } from './cnpg'
import { buildAuditSeverityMap } from '../utils/auditBadges'
import { CostCard } from '../components/home/CostCard'
import { CapacityCard } from '../components/home/CapacityCard'

vi.mock('../context/clusterConnected', () => ({ useClusterConnected: () => true }))
vi.mock('../context/RadarUpgradeHost', () => ({ useRadarUpgradeHost: () => ({}) }))
vi.mock('../contexts/CapabilitiesContext', () => ({
  useCapabilitiesContext: () => ({
    deployment: { mode: 'cloud' },
    karpenter: { state: 'available' },
    features: { capacity: true, vulnerabilities: true },
  }),
}))

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

let host: HTMLDivElement
let root: ReturnType<typeof createRoot>
let client: QueryClient
let wasOnline: boolean

beforeEach(() => {
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
  client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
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

async function renderWith(element: React.ReactNode, disabledFeatures?: DisabledFeature[]) {
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <NavCustomizationProvider value={{ embedded: true, disabledFeatures }}>
          {element}
        </NavCustomizationProvider>
      </QueryClientProvider>,
    )
  })
}

describe('disabled features stop rendering already-cached data in an open session', () => {
  it('hides cached audit badges (topology severity map) and resource audit findings when checks becomes disabled', async () => {
    client.setQueryData(['audit', [], 'badges'], {
      findings: [
        {
          checkID: 'dangling-ref',
          kind: 'Deployment',
          group: 'apps',
          namespace: 'shop',
          name: 'api',
          severity: 'danger',
          message: 'References missing ConfigMap',
        },
      ],
      checks: { 'dangling-ref': { id: 'dangling-ref', badgeWorthy: true } },
    })
    client.setQueryData(['audit', 'resource', 'deployments', 'apps', 'shop', 'api', ''], [
      {
        checkID: 'run-as-root',
        kind: 'Deployment',
        group: 'apps',
        namespace: 'shop',
        name: 'api',
        severity: 'warning',
        message: 'Container runs as root',
      },
    ])

    function Probe() {
      const badges = useAuditBadges([])
      const resAudit = useResourceAudit('deployments', 'shop', 'api', 'apps')
      const sevMap = buildAuditSeverityMap(badges.data?.findings, badges.data?.checks)
      return (
        <div
          data-testid="probe"
          data-badges={sevMap.size}
          data-res-audit={resAudit.data?.length ?? 0}
        />
      )
    }

    await renderWith(<Probe />, undefined)
    expect(host.querySelector('[data-testid="probe"]')?.getAttribute('data-badges')).toBe('1')
    expect(host.querySelector('[data-testid="probe"]')?.getAttribute('data-res-audit')).toBe('1')

    await renderWith(<Probe />, ['checks'])
    expect(host.querySelector('[data-testid="probe"]')?.getAttribute('data-badges')).toBe('0')
    expect(host.querySelector('[data-testid="probe"]')?.getAttribute('data-res-audit')).toBe('0')
  })

  it('strips cached dashboard audit and upgradeReviewedThrough and CNPG audit when checks becomes disabled', async () => {
    client.setQueryData(['dashboard', []], {
      cluster: { name: 'prod', version: 'v1.31.0', connected: true, upgradeReviewedThrough: '1.33' },
      audit: { danger: 2, warning: 1, passing: 5, totalResources: 3, categories: {} },
      health: { healthy: 3, warning: 0, error: 0, warningEvents: 0 },
    })
    client.setQueryData(['cnpg', 'workspace', ''], {
      installed: true,
      context: 'prod',
      namespaces: null,
      coverage: { clusters: { state: 'full' } },
      objects: { clusters: [] },
      issues: [],
      audit: [{ checkId: 'cnpgSingleInstance', severity: 'warning', kind: 'Cluster', namespace: 'pg', name: 'main', message: 'Single instance' }],
      backupsOmitted: 0,
    })

    function Probe() {
      const dash = useDashboard([])
      const cnpg = useCNPGWorkspace([])
      return (
        <div
          data-testid="probe"
          data-has-audit={dash.data?.audit ? 'yes' : 'no'}
          data-upgrade={dash.data?.cluster?.upgradeReviewedThrough ?? ''}
          data-cnpg-audit={cnpg.data?.audit?.length ?? 0}
        />
      )
    }

    await renderWith(<Probe />, undefined)
    const el = () => host.querySelector('[data-testid="probe"]')!
    expect(el().getAttribute('data-has-audit')).toBe('yes')
    expect(el().getAttribute('data-upgrade')).toBe('1.33')
    expect(el().getAttribute('data-cnpg-audit')).toBe('1')

    await renderWith(<Probe />, ['checks'])
    expect(el().getAttribute('data-has-audit')).toBe('no')
    expect(el().getAttribute('data-upgrade')).toBe('')
    expect(el().getAttribute('data-cnpg-audit')).toBe('0')
  })

  it('hides cached vulnerabilities data when checks becomes disabled', async () => {
    client.setQueryData(['vulnerabilities', '/vulnerabilities?view=summary'], {
      view: 'summary',
      summary: { imagesScanned: 2, imagesUnscanned: 0, imagesWithCritical: 1, fixableCriticalHighCves: 4 },
    })

    function Probe() {
      const vulns = useVulnerabilities({ view: 'summary', namespaces: [] })
      return <div data-testid="probe" data-crit={vulns.data?.summary?.imagesWithCritical ?? -1} />
    }

    await renderWith(<Probe />, undefined)
    expect(host.querySelector('[data-testid="probe"]')?.getAttribute('data-crit')).toBe('1')

    await renderWith(<Probe />, ['checks'])
    expect(host.querySelector('[data-testid="probe"]')?.getAttribute('data-crit')).toBe('-1')
  })

  it('stops rendering cached CostCard and cost hooks when cost becomes disabled', async () => {
    client.setQueryData(['opencost-summary', []], {
      available: true,
      source: 'opencost',
      currency: 'USD',
      totalHourlyCost: 1.5,
      namespaces: [{ name: 'shop', hourlyCost: 1.5 }],
    })
    client.setQueryData(['opencost-workload', 'Deployment', 'shop', 'api'], {
      available: true,
      currency: 'USD',
      namespace: 'shop',
      kind: 'Deployment',
      name: 'api',
      current: { name: 'api', kind: 'Deployment', hourlyCost: 0.5 },
    })

    function Probe() {
      const summary = useOpenCostSummary(true, [])
      const workload = useOpenCostWorkload('Deployment', 'shop', 'api')
      return (
        <div>
          <div data-testid="probe" data-summary={summary.data?.available ? 'yes' : 'no'} data-wl={workload.data?.available ? 'yes' : 'no'} />
          <CostCard namespaces={[]} />
        </div>
      )
    }

    await renderWith(<Probe />, undefined)
    expect(host.querySelector('[data-testid="probe"]')?.getAttribute('data-summary')).toBe('yes')
    expect(host.querySelector('[data-testid="probe"]')?.getAttribute('data-wl')).toBe('yes')
    expect(host.textContent).toContain('Cost Insights')

    await renderWith(<Probe />, ['cost'])
    expect(host.querySelector('[data-testid="probe"]')?.getAttribute('data-summary')).toBe('no')
    expect(host.querySelector('[data-testid="probe"]')?.getAttribute('data-wl')).toBe('no')
    expect(host.textContent).not.toContain('Cost Insights')
  })

  it('stops rendering cached CapacityCard and capacity hooks when capacity becomes disabled', async () => {
    client.setQueryData(['capacity', 'overview'], {
      state: 'available',
      summary: { poolCount: 2, claimCount: 3, nodeCount: 4, pendingPodCount: 0, actions: [] },
      groups: [],
      coverage: { pods: { state: 'full' } },
    })

    function Probe() {
      const cap = useCapacityOverview()
      return (
        <div>
          <div data-testid="probe" data-state={cap.data?.state ?? ''} />
          <CapacityCard onNavigate={() => {}} />
        </div>
      )
    }

    await renderWith(<Probe />, undefined)
    expect(host.querySelector('[data-testid="probe"]')?.getAttribute('data-state')).toBe('available')
    expect(host.textContent).toContain('Open Capacity')

    await renderWith(<Probe />, ['capacity'])
    expect(host.querySelector('[data-testid="probe"]')?.getAttribute('data-state')).toBe('')
    expect(host.textContent).not.toContain('Open Capacity')
  })
})
