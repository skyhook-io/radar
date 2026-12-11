// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it, vi } from 'vitest'
import { GitOpsTableView } from './GitOpsTableView'
import { SveltosClusterTable } from './SveltosClusterTable'
import { SVELTOS_CLUSTER_GROUP, type SveltosRegistrationOverview } from './sveltos-display'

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
  counts: { total: 10, failed: 1, blocked: 1, delivered: 8, attention: 1 },
  deliveryLabel: '1 failed · 1 blocked · 8 delivered',
  hasDeliveryProblem: true,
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
  counts: { total: 12, failed: 2, conflict: 1, dryRun: 3, delivered: 6, attention: 3 },
  deliveryLabel: '2 failed · 1 in conflict · 3 dry run · 6 delivered',
  hasDeliveryProblem: true,
}

it('shows the cluster mode with prepared rows, working state and search filters, and the application switch', async () => {
  const rows: SveltosRegistrationOverview[] = [spokeBNotReady, spokeAHealthy]
  const host = document.createElement('div')
  document.body.append(host)
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const root = createRoot(host)
  const button = (label: string) => [...host.querySelectorAll('button')].find(el => el.textContent === label)!
  const props = { rows: [], counts: {}, onRowClick: () => {} }
  try {
    await act(async () => root.render(<GitOpsTableView {...props} />))
    expect(host.textContent).not.toContain('Clusters')
    await act(async () => root.render(
      <GitOpsTableView {...props} loading clusters={{
        rows, coverageStatus: 'complete',
        render: (clusterRows, ref) => <SveltosClusterTable rows={clusterRows} coverageStatus="complete" searchInputRef={ref}
          renderCluster={({ ref }) => <a href={`/test/${ref.name}`}>{ref.namespace}/{ref.name}</a>} />,
      }} />,
    ))
    expect(host.textContent).toContain('Clusters2')
    await act(async () => button('Clusters2').click())
    expect([...host.querySelectorAll('tbody a')].map(link => link.textContent)).toEqual(['fleet/spoke-b', 'fleet/spoke-a'])
    expect(host.textContent).toContain('API timed out')
    expect(host.textContent).toContain('1 failed · 1 blocked')
    expect(host.textContent).not.toContain('Search applications')
    expect(host.textContent).toContain('Not ready')
    await act(async () => button('1 not connected').click())
    expect([...host.querySelectorAll('tbody a')].map(link => link.textContent)).toEqual(['fleet/spoke-b'])
    await act(async () => button('1 not connected').click())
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
    counts: { total: 0 },
    deliveryLabel: "2 paused profiles' targets not evaluated",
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
    expect(host.querySelector('tbody tr td:nth-child(5)')?.textContent).toBe('Unknown')
    expect(host.querySelector('tbody tr td:nth-child(6)')?.textContent).toBe("2 paused profiles' targets not evaluated")
  } finally {
    await act(async () => root.unmount())
    vi.unstubAllGlobals()
  }
})
