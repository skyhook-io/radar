// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it, vi } from 'vitest'
import { GitOpsTableView } from './GitOpsTableView'
import { SveltosClusterFilterFacets, SveltosClusterTable, buildSveltosClusterSummaryTiles } from './SveltosClusterTable'
import { SVELTOS_CLUSTER_GROUP, type SveltosRegistrationOverview } from './sveltos-display'
import { getSeverityColorClass } from '../ui/Badge'

const spokeBNotReady: SveltosRegistrationOverview = {
  ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' },
  apiVersion: `${SVELTOS_CLUSTER_GROUP}/v1beta1`,
  labels: { env: 'demo', region: 'us-west-2', tier: '2' },
  registered: true,
  ready: false,
  disconnected: true,
  reason: 'API timed out',
  kubernetesVersion: 'v1.37.1-eks-91f89a9',
  profileCount: 10,
  delivery: {
    scope: 'all',
    bucket: 'failed',
    state: 'failed',
    urgency: 'critical',
    badgeLabel: 'Failed',
    badgeSeverity: 'error',
    breakdown: '8/10 delivered · 1 failed · 1 in progress',
    certainty: 'exact',
    coverageStatus: 'complete',
    counts: { total: 10, failed: 1, progressing: 1, delivered: 8 },
  },
}

const spokeAHealthy: SveltosRegistrationOverview = {
  ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
  apiVersion: `${SVELTOS_CLUSTER_GROUP}/v1beta1`,
  labels: { env: 'demo', region: 'us-east-1', tier: '1' },
  registered: true,
  ready: true,
  disconnected: false,
  connectionStatus: 'Healthy',
  kubernetesVersion: 'v1.37.1-eks-91f89a9',
  profileCount: 12,
  delivery: {
    scope: 'all',
    bucket: 'failed',
    state: 'failed',
    urgency: 'critical',
    badgeLabel: 'Failed',
    badgeSeverity: 'error',
    breakdown: '6/12 delivered · 3 failed · 3 dry run',
    certainty: 'exact',
    coverageStatus: 'complete',
    counts: { total: 12, failed: 3, dryRun: 3, delivered: 6 },
  },
}

it('shows the cluster mode with prepared rows, working state and search filters, and the application switch', async () => {
  const rows: SveltosRegistrationOverview[] = [spokeBNotReady, spokeAHealthy]
  const host = document.createElement('div')
  document.body.append(host)
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const root = createRoot(host)
  const button = (label: string) => [...host.querySelectorAll('button')].find(el => el.textContent === label)!
  const props = { rows: [], counts: {}, onRowClick: () => {} }
  let activeState: string | undefined
  const renderTable = () => root.render(
    <GitOpsTableView {...props} loading clusters={{
      rows,
      coverageStatus: 'complete',
      summaryTiles: buildSveltosClusterSummaryTiles(rows, {
        coverageStatus: 'complete',
        activeState,
        onSelectState: (next) => { activeState = next },
        onClear: () => { activeState = undefined },
      }),
      render: (clusterRows, ref) => (
        <SveltosClusterTable
          rows={clusterRows}
          coverageStatus="complete"
          filter={{ query: '', state: activeState, onChange: (_q, nextState) => { activeState = nextState } }}
          searchInputRef={ref}
          renderCluster={({ ref }) => <a href={`/test/${ref.name}`}>{ref.namespace}/{ref.name}</a>}
        />
      ),
    }} />,
  )
  try {
    await act(async () => root.render(<GitOpsTableView {...props} />))
    expect(host.textContent).not.toContain('Clusters')
    await act(async () => renderTable())
    expect(host.textContent).toContain('Clusters2')
    await act(async () => button('Clusters2').click())
    expect([...host.querySelectorAll('tbody a')].map(link => link.textContent)).toEqual(['fleet/spoke-b', 'fleet/spoke-a'])
    expect(host.textContent).toContain('API timed out')
    expect(host.textContent).toContain('1 failed')
    expect(host.textContent).toContain('1 in progress')
    expect(host.textContent).not.toContain('Search applications')
    expect(host.textContent).toContain('Not ready')
    // Duplicate toolbar state chips are dropped in favour of the header KPI tiles.
    expect(host.querySelector('[aria-label="Filter by cluster state"]')).toBeNull()
    await act(async () => button('1Not connected').click())
    await act(async () => renderTable())
    expect([...host.querySelectorAll('tbody a')].map(link => link.textContent)).toEqual(['fleet/spoke-b'])
    await act(async () => button('1Not connected').click())
    await act(async () => renderTable())
    // Re-render with local query state so search input can filter directly.
    await act(async () => root.render(
      <GitOpsTableView {...props} loading mode="clusters" clusters={{
        rows,
        coverageStatus: 'complete',
        render: (clusterRows, ref) => <SveltosClusterTable rows={clusterRows} coverageStatus="complete" searchInputRef={ref}
          renderCluster={({ ref }) => <a href={`/test/${ref.name}`}>{ref.namespace}/{ref.name}</a>} />,
      }} />,
    ))
    const search = host.querySelector<HTMLInputElement>('input[aria-label="Filter managed clusters"]')!
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(search, 'tier=1')
      search.dispatchEvent(new Event('input', { bubbles: true }))
    })
    expect([...host.querySelectorAll('tbody a')].map(link => link.textContent)).toEqual(['fleet/spoke-a'])
    expect([...host.querySelectorAll('th')].map(heading => heading.textContent)).not.toContain('Labels')
    await act(async () => button('Applications0').click())
    expect(host.textContent).not.toContain('API timed out')
  } finally {
    await act(async () => root.unmount())
    host.remove()
    vi.unstubAllGlobals()
  }
})

it('keeps the mode available for an empty partial read and labels its count unknown', async () => {
  const host = document.createElement('div')
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const root = createRoot(host)
  try {
    await act(async () => root.render(
      <GitOpsTableView rows={[]} counts={{}} onRowClick={() => {}} clusters={{
        rows: [], coverageStatus: 'partial',
        render: clusterRows => <SveltosClusterTable rows={clusterRows} coverageStatus="partial" renderCluster={() => null} />,
      }} />,
    ))
    const tab = [...host.querySelectorAll('button')].find(el => el.textContent === 'ClustersUnknown')!
    await act(async () => tab.click())
    expect(host.textContent).toContain('Cluster inventory may be incomplete')
    expect(host.textContent).toContain('No managed clusters could be verified')
  } finally {
    await act(async () => root.unmount())
    vi.unstubAllGlobals()
  }
})

it('shows registration truncation total and unevaluated paused profiles without claiming zero', async () => {
  const pausedOnlyCluster: SveltosRegistrationOverview = {
    ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-paused' },
    registered: true,
    ready: true,
    connectionStatus: 'Healthy',
    profileCount: 0,
    unevaluatedProfiles: 2,
    delivery: {
      scope: 'all',
      bucket: 'paused',
      urgency: 'info',
      badgeLabel: 'Paused',
      badgeSeverity: 'info',
      breakdown: "2 paused profiles' targets not evaluated",
      certainty: 'unknown',
      coverageStatus: 'partial',
      counts: { total: 0 },
    },
  }
  const host = document.createElement('div')
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const root = createRoot(host)
  try {
    await act(async () => root.render(
      <SveltosClusterTable
        rows={[pausedOnlyCluster]}
        coverageStatus="partial"
        truncated
        totalRegistrations={42}
        renderCluster={({ ref }) => <span>{ref.namespace}/{ref.name}</span>}
      />,
    ))
    expect(host.textContent).toContain('Showing 1 of 42 managed clusters because the response size limit was reached.')
    expect(host.querySelector('tbody tr td:nth-child(4)')?.textContent).toBe('Unknown')
    const pausedDeliveryCell = host.querySelector('tbody tr td:nth-child(3)')!
    const pausedVerdict = pausedDeliveryCell.querySelector('.badge-sm')!
    expect(pausedVerdict.textContent).toBe('Paused')
    expect(pausedVerdict.className).toContain(getSeverityColorClass('info'))
    expect(pausedDeliveryCell.textContent).toContain("2 paused profiles' targets not evaluated")
  } finally {
    await act(async () => root.unmount())
    vi.unstubAllGlobals()
  }
})

it('renders semantic-toned delivery segments, profile lower-bound tooltips, sortable headers, and cluster header KPI tiles', async () => {
  const mgmtClean: SveltosRegistrationOverview = {
    ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'mgmt', name: 'mgmt' },
    registered: true,
    ready: true,
    disconnected: false,
    connectionStatus: 'Healthy',
    kubernetesVersion: 'v1.35.9-eks-91f89a9',
    profileCount: 0,
    unevaluatedProfiles: 1,
    delivery: {
      scope: 'all',
      bucket: 'paused',
      urgency: 'info',
      badgeLabel: 'Paused',
      badgeSeverity: 'info',
      breakdown: "1 paused profile's targets not evaluated",
      certainty: 'unknown',
      coverageStatus: 'partial',
      counts: { total: 0 },
    },
  }
  const spokeAWithUnevaluated: SveltosRegistrationOverview = {
    ...spokeAHealthy,
    unevaluatedProfiles: 1,
  }
  const rows: SveltosRegistrationOverview[] = [spokeBNotReady, spokeAWithUnevaluated, mgmtClean]
  const host = document.createElement('div')
  document.body.append(host)
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const root = createRoot(host)
  const clusterNames = () => [...host.querySelectorAll('tbody a')].map(el => el.textContent)
  const sortButton = (label: string) => [...host.querySelectorAll<HTMLButtonElement>('thead th button')].find(el => el.textContent === label)!
  let activeState: string | undefined
  const renderWithTiles = async () => {
    await act(async () => root.render(
      <GitOpsTableView
        rows={[]}
        counts={{}}
        mode="clusters"
        onRowClick={() => {}}
        clusters={{
          rows,
          coverageStatus: 'complete',
          summaryTiles: buildSveltosClusterSummaryTiles(rows, {
            coverageStatus: 'complete',
            activeState,
            onSelectState: (next) => { activeState = next },
            onClear: () => { activeState = undefined },
          }),
          sidebarFilters: (
            <SveltosClusterFilterFacets
              rows={rows}
              coverageStatus="complete"
              activeState={activeState}
              onSelectState={(next) => { activeState = next }}
            />
          ),
          activeFilterCount: activeState ? 1 : 0,
          onClearFilters: () => { activeState = undefined },
          render: (clusterRows, ref) => (
            <SveltosClusterTable
              rows={clusterRows}
              coverageStatus="complete"
              filter={{
                query: '',
                state: activeState,
                onChange: (_q, nextState) => { activeState = nextState },
              }}
              searchInputRef={ref}
              renderCluster={({ ref }) => <a href={`/test/${ref.name}`}>{ref.namespace}/{ref.name}</a>}
            />
          ),
        }}
      />,
    ))
  }

  try {
    await renderWithTiles()

    // Header KPI tiles render for Clusters scope with accurate counts.
    const buttons = [...host.querySelectorAll('button')]
    const tile = (text: string) => buttons.find(el => el.textContent === text)
    expect(tile('3Clusters')).toBeDefined()
    expect(tile('2Connected')).toBeDefined()
    expect(tile('1Not connected')).toBeDefined()
    expect(tile('2With delivery problems')).toBeDefined()

    // Clicking a KPI tile filters the cluster list and activates the matching sidebar facet; clicking Clusters clears it.
    await act(async () => tile('1Not connected')!.click())
    await renderWithTiles()
    expect(clusterNames()).toEqual(['fleet/spoke-b'])
    const aside = host.querySelector('aside')!
    const sidebarButton = (text: string) => [...aside.querySelectorAll('button')].find(el => el.textContent === text)
    expect(aside.textContent).toContain('Connection')
    expect(aside.textContent).toContain('Delivery')
    expect(sidebarButton('Connected2')).toBeDefined()
    expect(sidebarButton('Not connected1')?.getAttribute('aria-pressed')).toBe('true')
    expect(sidebarButton('Unknown')).toBeDefined()
    expect(sidebarButton('With delivery problems2')).toBeDefined()
    await act(async () => [...host.querySelectorAll('button')].find(el => el.textContent === '3Clusters')!.click())
    await renderWithTiles()
    expect(clusterNames()).toEqual(['fleet/spoke-b', 'fleet/spoke-a', 'mgmt/mgmt'])
    // Clicking a sidebar facet drives the same state as the KPI tiles and Clear resets it.
    await act(async () => sidebarButton('With delivery problems2')!.click())
    await renderWithTiles()
    expect(clusterNames()).toEqual(['fleet/spoke-b', 'fleet/spoke-a'])
    expect([...host.querySelectorAll('button')].find(el => el.textContent === '2With delivery problems')?.getAttribute('aria-pressed')).toBe('true')
    await act(async () => sidebarButton('Clear')!.click())
    await renderWithTiles()
    expect(clusterNames()).toEqual(['fleet/spoke-b', 'fleet/spoke-a', 'mgmt/mgmt'])

    // Delivery cell renders Go's verdict badge alongside semantic-toned segments as a wrapping row.
    const spokeARow = [...host.querySelectorAll('tbody tr')].find(tr => tr.textContent?.includes('fleet/spoke-a'))!
    const spokeADelivery = spokeARow.querySelector('td:nth-child(3)')!
    const spokeAVerdict = spokeADelivery.querySelector('.badge-sm')!
    expect(spokeAVerdict.textContent).toBe('Failed')
    expect(spokeAVerdict.className).toContain(getSeverityColorClass('error'))
    const segmentContainer = spokeADelivery.querySelector('.flex-wrap.items-baseline')!
    expect(segmentContainer.className).toContain('flex-wrap')
    const segmentItems = [...segmentContainer.children]
    expect(segmentItems.map(el => el.textContent)).toEqual(['·3 failed', '·3 dry run', '·6 delivered'])
    expect(segmentItems.every(el => el.className.includes('whitespace-nowrap'))).toBe(true)
    const failedSpan = [...spokeADelivery.querySelectorAll('span[data-severity]')].find(s => s.textContent === '3 failed')!
    const deliveredSpan = [...spokeADelivery.querySelectorAll('span[data-severity]')].find(s => s.textContent === '6 delivered')!
    expect(failedSpan.getAttribute('data-severity')).toBe('error')
    expect(deliveredSpan.getAttribute('data-severity')).toBe('success')

    const spokeBRow = [...host.querySelectorAll('tbody tr')].find(tr => tr.textContent?.includes('fleet/spoke-b'))!
    const progressingSpan = [...spokeBRow.querySelectorAll('td:nth-child(3) span')].find(s => s.textContent === '1 in progress')!
    expect(progressingSpan.getAttribute('data-severity')).toBe('info')

    // Profiles cell wraps ≥N and Unknown in a Tooltip trigger (cursor-help) with explanation on hover.
    vi.useFakeTimers()
    const profilesTrigger = spokeARow.querySelector('td:nth-child(4) .cursor-help')!
    expect(profilesTrigger.textContent).toBe('≥12')
    await act(async () => {
      profilesTrigger.dispatchEvent(new MouseEvent('mouseover', { bubbles: true }))
      vi.advanceTimersByTime(350)
    })
    expect(document.body.querySelector('[role="tooltip"]')?.textContent).toContain("1 paused profile's targets were not evaluated")
    vi.useRealTimers()

    // Search input uses shared Input (autoCorrect="off") with a leading search icon.
    const searchInput = host.querySelector<HTMLInputElement>('input[aria-label="Filter managed clusters"]')!
    expect(searchInput.getAttribute('autocorrect')).toBe('off')
    expect(searchInput.parentElement?.querySelector('svg')).not.toBeNull()

    // Sortable headers work across Cluster, Profiles, Delivery problems, Kubernetes, Connection (3-state cycle).
    await act(async () => sortButton('Cluster').click())
    expect(clusterNames()).toEqual(['fleet/spoke-a', 'fleet/spoke-b', 'mgmt/mgmt'])
    await act(async () => sortButton('Cluster').click())
    expect(clusterNames()).toEqual(['mgmt/mgmt', 'fleet/spoke-b', 'fleet/spoke-a'])
    await act(async () => sortButton('Cluster').click())
    expect(clusterNames()).toEqual(['fleet/spoke-b', 'fleet/spoke-a', 'mgmt/mgmt'])

    await act(async () => sortButton('Delivery').click())
    expect(clusterNames()).toEqual(['fleet/spoke-a', 'fleet/spoke-b', 'mgmt/mgmt'])

    await act(async () => sortButton('Profiles').click())
    expect(clusterNames()).toEqual(['fleet/spoke-a', 'fleet/spoke-b', 'mgmt/mgmt'])

    await act(async () => sortButton('Kubernetes').click())
    expect(clusterNames()).toEqual(['fleet/spoke-b', 'fleet/spoke-a', 'mgmt/mgmt'])

    await act(async () => sortButton('Connection').click())
    expect(clusterNames()).toEqual(['fleet/spoke-b', 'fleet/spoke-a', 'mgmt/mgmt'])
  } finally {
    vi.useRealTimers()
    await act(async () => root.unmount())
    host.remove()
    vi.unstubAllGlobals()
  }
})

it('shows unknown or lower-bound delivery problems KPI when ClusterSummaries or profile coverage is incomplete', () => {
  const cleanRow: SveltosRegistrationOverview = {
    ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-clean' },
    registered: true,
    ready: true,
    connectionStatus: 'Healthy',
    delivery: {
      scope: 'all',
      bucket: 'delivered',
      urgency: 'ok',
      badgeLabel: 'Delivered',
      badgeSeverity: 'success',
      certainty: 'exact',
      coverageStatus: 'complete',
      counts: { total: 1, delivered: 1 },
    },
  }
  const warningRow: SveltosRegistrationOverview = {
    ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-warn' },
    registered: true,
    ready: true,
    connectionStatus: 'Healthy',
    delivery: {
      scope: 'all',
      bucket: 'warning',
      state: 'wouldConflict',
      urgency: 'warning',
      badgeLabel: 'Would conflict',
      badgeSeverity: 'warning',
      certainty: 'exact',
      coverageStatus: 'complete',
      counts: { total: 1, wouldConflict: 1 },
    },
  }
  expect(buildSveltosClusterSummaryTiles([cleanRow, warningRow], { coverageStatus: 'complete' })
    .find(t => t.key === 'deliveryProblems')?.value).toBe(1)
  const unknownTiles = buildSveltosClusterSummaryTiles([cleanRow], {
    coverageStatus: 'complete',
    deliveryIncomplete: true,
  })
  const unknownProblems = unknownTiles.find(t => t.key === 'deliveryProblems')!
  expect(unknownProblems.value).toBe('—')
  expect(unknownProblems.tone).toBe('neutral')
  expect(unknownProblems.tooltip).toContain('ClusterSummaries')

  const lowerBoundTiles = buildSveltosClusterSummaryTiles([cleanRow, spokeAHealthy], {
    coverageStatus: 'complete',
    deliveryIncomplete: true,
  })
  const lowerBoundProblems = lowerBoundTiles.find(t => t.key === 'deliveryProblems')!
  expect(lowerBoundProblems.value).toBe('≥1')
  expect(lowerBoundProblems.tone).toBe('warning')
  expect(lowerBoundProblems.tooltip).toContain('Lower bound')

  const partialRowTiles = buildSveltosClusterSummaryTiles([{ ...cleanRow, profilesPartial: true }], {
    coverageStatus: 'complete',
  })
  expect(partialRowTiles.find(t => t.key === 'deliveryProblems')!.value).toBe('—')
})

it('makes the unknown fleet delivery problems KPI keyboard focusable with an accessible explanation', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  vi.useFakeTimers()
  const cleanRow: SveltosRegistrationOverview = {
    ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-clean' },
    registered: true,
    ready: true,
    connectionStatus: 'Healthy',
  }
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  try {
    await act(async () => {
      root.render(
        <GitOpsTableView
          rows={[]}
          counts={{}}
          mode="clusters"
          onRowClick={() => {}}
          clusters={{
            rows: [cleanRow],
            coverageStatus: 'complete',
            summaryTiles: buildSveltosClusterSummaryTiles([cleanRow], {
              coverageStatus: 'complete',
              deliveryIncomplete: true,
            }),
            render: (clusterRows, ref) => (
              <SveltosClusterTable
                rows={clusterRows}
                coverageStatus="complete"
                deliveryIncomplete
                searchInputRef={ref}
                renderCluster={({ ref: clusterRef }) => <span>{clusterRef.namespace}/{clusterRef.name}</span>}
              />
            ),
          }}
        />,
      )
    })
    const unknownTile = host.querySelector<HTMLElement>('[role="note"][tabindex="0"]')
    expect(unknownTile).not.toBeNull()
    expect(unknownTile!.textContent).toContain('With delivery problems')
    expect(unknownTile!.textContent).toContain('—')
    expect(unknownTile!.getAttribute('aria-label')).toContain('With delivery problems')
    expect(unknownTile!.getAttribute('aria-label')).toContain('ClusterSummaries')

    await act(async () => {
      unknownTile!.focus()
      vi.advanceTimersByTime(400)
    })
    expect(document.body.textContent).toContain("Delivery problems are unknown because Radar couldn't read all ClusterSummaries.")
  } finally {
    vi.useRealTimers()
    await act(async () => root.unmount())
    host.remove()
    vi.unstubAllGlobals()
  }
})

it('hides Workload health column when no row supplies it and renders, links, and sorts it when supplied', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  const onOpenCluster = vi.fn()
  const onOpenWorkloadHealth = vi.fn((_row: SveltosRegistrationOverview, e: React.MouseEvent<HTMLAnchorElement>) => e.preventDefault())
  try {
    // Standalone rows without workloadHealth: column stays hidden.
    await act(async () => {
      root.render(
        <SveltosClusterTable
          rows={[spokeBNotReady, spokeAHealthy]}
          coverageStatus="complete"
          renderCluster={({ ref }) => <span>{ref.namespace}/{ref.name}</span>}
        />,
      )
    })
    expect([...host.querySelectorAll('thead th')].map(th => th.textContent)).not.toContain('Workload health')

    // Host-enriched rows: column renders badges, details, href link, em-dash for rows without it, and sorts worst-first.
    const healthyCluster: SveltosRegistrationOverview = {
      ...spokeAHealthy,
      workloadHealth: {
        level: 'healthy',
        label: 'Healthy',
        detail: '4/4 workloads ready',
      },
    }
    const unhealthyCluster: SveltosRegistrationOverview = {
      ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-c' },
      registered: true,
      ready: true,
      connectionStatus: 'Healthy',
      workloadHealth: {
        level: 'unhealthy',
        label: 'Unhealthy',
        detail: 'deploy/podinfo CrashLoopBackOff',
        title: 'Deployment podinfo/podinfo has CrashLoopBackOff',
        href: '/c/spoke-c/resources/deployments/podinfo/podinfo',
      },
    }
    const degradedCluster: SveltosRegistrationOverview = {
      ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-d' },
      registered: true,
      ready: true,
      connectionStatus: 'Healthy',
      workloadHealth: {
        level: 'degraded',
        label: 'Degraded',
        detail: '1 pod pending',
      },
    }

    await act(async () => {
      root.render(
        <SveltosClusterTable
          rows={[healthyCluster, spokeBNotReady, degradedCluster, unhealthyCluster]}
          coverageStatus="complete"
          onOpenCluster={onOpenCluster}
          onOpenWorkloadHealth={onOpenWorkloadHealth}
          renderCluster={({ ref }) => <span data-cluster>{ref.namespace}/{ref.name}</span>}
        />,
      )
    })

    const headers = [...host.querySelectorAll('thead th')].map(th => th.textContent)
    expect(headers).toContain('Workload health')

    // Default unsorted order preserves input order.
    const names = () => [...host.querySelectorAll('tbody [data-cluster]')].map(el => el.textContent)
    expect(names()).toEqual(['fleet/spoke-a', 'fleet/spoke-b', 'fleet/spoke-d', 'fleet/spoke-c'])

    // Missing workloadHealth cell renders em-dash.
    const spokeBRow = [...host.querySelectorAll('tbody tr')].find(tr => tr.textContent?.includes('fleet/spoke-b'))!
    expect(spokeBRow.querySelector('td:nth-child(4)')?.textContent).toBe('—')

    // Link inside workloadHealth stops row click propagation and fires onOpenWorkloadHealth.
    const link = host.querySelector<HTMLAnchorElement>('a[href="/c/spoke-c/resources/deployments/podinfo/podinfo"]')
    expect(link).not.toBeNull()
    expect(link!.textContent).toBe('deploy/podinfo CrashLoopBackOff')
    expect(link!.getAttribute('title')).toBe('Deployment podinfo/podinfo has CrashLoopBackOff')
    await act(async () => {
      link!.click()
    })
    expect(onOpenWorkloadHealth).toHaveBeenCalledTimes(1)
    expect(onOpenCluster).not.toHaveBeenCalled()

    // Clicking Workload health header sorts worst-first: unhealthy -> degraded -> healthy -> unset.
    const sortBtn = [...host.querySelectorAll<HTMLButtonElement>('thead th button')].find(b => b.textContent === 'Workload health')!
    await act(async () => {
      sortBtn.click()
    })
    expect(names()).toEqual(['fleet/spoke-c', 'fleet/spoke-d', 'fleet/spoke-a', 'fleet/spoke-b'])
  } finally {
    await act(async () => root.unmount())
    host.remove()
    vi.unstubAllGlobals()
  }
})

it('always shows Go delivery verdict badge and tone beside count breakdown (e.g. Drifted alongside 1 delivered)', async () => {
  const driftedCluster: SveltosRegistrationOverview = {
    ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-drifted' },
    registered: true,
    ready: true,
    connectionStatus: 'Healthy',
    profileCount: 1,
    delivery: {
      scope: 'all',
      bucket: 'warning',
      state: 'delivered',
      urgency: 'warning',
      badgeLabel: 'Drifted',
      badgeSeverity: 'warning',
      breakdown: '1/1 delivered',
      certainty: 'exact',
      coverageStatus: 'complete',
      counts: { total: 1, delivered: 1 },
      driftTargets: 1,
      warnings: ['drift_active'],
    },
  }
  const tiles = buildSveltosClusterSummaryTiles([driftedCluster], { coverageStatus: 'complete' })
  expect(tiles.find(t => t.key === 'deliveryProblems')?.value).toBe(1)

  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  try {
    await act(async () => {
      root.render(
        <SveltosClusterTable
          rows={[driftedCluster]}
          coverageStatus="complete"
          renderCluster={({ ref }) => <span>{ref.namespace}/{ref.name}</span>}
        />,
      )
    })
    const deliveryCell = host.querySelector('tbody tr td:nth-child(3)')!
    const verdict = deliveryCell.querySelector('.badge-sm')!
    expect(verdict.textContent).toBe('Drifted')
    expect(verdict.className).toContain(getSeverityColorClass('warning'))
    const deliveredSeg = deliveryCell.querySelector('span[data-severity="success"]')!
    expect(deliveredSeg.textContent).toBe('1 delivered')
  } finally {
    await act(async () => root.unmount())
    host.remove()
    vi.unstubAllGlobals()
  }
})
