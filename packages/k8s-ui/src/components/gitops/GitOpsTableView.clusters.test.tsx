// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it, vi } from 'vitest'
import { GitOpsTableView } from './GitOpsTableView'
import { SveltosClusterTable } from './SveltosClusterTable'
import { buildSveltosClusterRows } from './sveltos-clusters'
import { indexSveltosSummaries, type SveltosCluster, type SveltosClusterSummary, type SveltosProfile } from './sveltos'
import fixture from './fixtures/sveltos-v1.18-eks.json'

it('shows the cluster mode with prepared rows, working state and search filters, and the application switch', async () => {
  const profiles = [...fixture.profiles, ...fixture.namespacedProfiles] as SveltosProfile[]
  const summaries = indexSveltosSummaries(fixture.summaries as unknown as SveltosClusterSummary[])
  const clusters = fixture.clusters as SveltosCluster[]
  const notReady = { ...clusters[1], status: { ready: false, failureMessage: 'API timed out' } }
  const rows = buildSveltosClusterRows([clusters[0], notReady], profiles, summaries, {})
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
        render: (rows, ref) => <SveltosClusterTable rows={rows} coverageStatus="complete" searchInputRef={ref}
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
        render: rows => <SveltosClusterTable rows={rows} coverageStatus="partial" renderCluster={() => null} />,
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
