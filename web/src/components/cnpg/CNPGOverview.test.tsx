import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import { buildCNPGFleet, CNPG_WORKSPACE_KEYS, type CNPGKindCoverage, type CNPGWorkspaceResponse } from '@skyhook-io/k8s-ui'
import { NavCustomizationProvider, type DisabledFeature } from '../../context/NavCustomization'

const sidebar = vi.hoisted(() => ({ data: undefined as CNPGWorkspaceResponse | undefined }))
vi.mock('../../api/cnpg', () => ({ useCNPGWorkspace: () => ({ data: sidebar.data }) }))
vi.mock('../../api/cnpg-storage', () => ({ useCNPGFleetDisk: () => ({}) }))
vi.mock('../../api/cnpg-history', () => ({ useCNPGFleetMetrics: () => ({}) }))
const feature = vi.hoisted(() => ({ value: { support: 'supported', upgrade: null } as { support: string; upgrade: { feature: string; minimumVersion?: string } | null } }))
vi.mock('../../api/client', () => ({ useRadarFeature: () => feature.value }))

vi.mock('../../context/ConnectionContext', () => ({ useConnection: () => ({ connection: { context: 'kind-test' } }) }))
vi.mock('./CNPGOperatorBanner', () => ({ CNPGOperatorBanner: () => null }))

const { CNPGOverview } = await import('./CNPGOverview')
const { useCNPGSidebarWorkspace } = await import('./useCNPGSidebarWorkspace')

const cluster = (namespace: string, name: string) => ({
  apiVersion: 'postgresql.cnpg.io/v1',
  kind: 'Cluster',
  metadata: { namespace, name },
  spec: { instances: 1 },
  status: { phase: 'Cluster in healthy state', readyInstances: 1 },
})

function response(clusters: ReturnType<typeof cluster>[], coverage: CNPGKindCoverage = { state: 'full' }, audit: CNPGWorkspaceResponse['audit'] = []): CNPGWorkspaceResponse {
  return { installed: true, context: 'kind-test', namespaces: null, coverage: { clusters: coverage }, objects: { clusters }, issues: [], audit, backupsOmitted: 0 }
}

function render(resp: CNPGWorkspaceResponse, query = '', opts: { attention?: string[]; onCreate?: () => void; namespaces?: string[]; disabledFeatures?: DisabledFeature[] } = {}) {
  const fleet = buildCNPGFleet(resp)
  for (const row of fleet.rows) row.attention = !!opts.attention?.includes(row.name)
  fleet.attentionCount = fleet.rows.filter((r) => r.attention).length
  return renderToStaticMarkup(
    <NavCustomizationProvider value={{ disabledFeatures: opts.disabledFeatures }}>
      <MemoryRouter>
        <CNPGOverview
          data={resp}
          fleet={fleet}
          namespaces={opts.namespaces ?? []}
          searchParams={new URLSearchParams(query)}
          onSetParams={() => {}}
          onInspect={() => {}}
          inspected={null}
          onClearNamespaces={() => {}}
          onCreate={opts.onCreate}
        />
      </MemoryRouter>
    </NavCustomizationProvider>,
  )
}

describe('CNPGOverview is the list of clusters', () => {
  const two = response([cluster('pg', 'pg-bad'), cluster('pg', 'pg-good')])

  it('lists every cluster unless asked for less, healthy ones included', () => {
    const html = render(two, '', { attention: ['pg-bad'] })
    expect(html).toContain('pg-bad')
    expect(html).toContain('pg-good')
    expect(html).toMatch(/aria-selected="true"[^>]*>All clusters/)
  })

  it('narrows to the clusters that need attention when asked', () => {
    const html = render(two, 'filter=attention', { attention: ['pg-bad'] })
    expect(html).toContain('pg-bad')
    expect(html).not.toContain('pg-good')
  })

  it('counts a partly read list as a floor', () => {
    const html = render(response([cluster('a', 'pg-a')], { state: 'partial', allowedNamespaces: ['a'] }))
    expect(html).toContain('≥1 PostgreSQL cluster')
  })

  it('says what was not read instead of claiming there are no clusters', () => {
    const html = render(response([], { state: 'uncached', uncachedNamespaces: ['c'] }))
    expect(html).toContain('No visible PostgreSQL clusters')
    expect(html).toContain('Radar does not cache PostgreSQL clusters in c')
    expect(html).not.toContain('No PostgreSQL clusters in kind-test')
  })

  it('limits an empty read to the selected scope and keeps partial coverage distinct', () => {
    const html = render(response([]), '', { namespaces: ['db', 'prod'] })
    expect(html).toContain('No PostgreSQL clusters in the selected namespaces')
    expect(html).toContain('None in db, prod in kind-test')
    expect(html).not.toContain('No PostgreSQL clusters in kind-test')
    expect(render(response([]))).toContain('No PostgreSQL clusters in kind-test')
    expect(render(response([], { state: 'partial' }), '', { namespaces: ['db'] })).toContain('No visible PostgreSQL clusters')
  })

  it('says once, for the whole list, why no volume usage is measured', () => {
    const resp = response([cluster('pg', 'pg-a'), cluster('pg', 'pg-b')])
    const fleet = buildCNPGFleet(resp)
    for (const row of fleet.rows) row.disk = { text: 'not measured', tone: 'unknown', source: 'no claims owned by this cluster' }
    const html = renderToStaticMarkup(
      <MemoryRouter>
        <CNPGOverview data={resp} fleet={fleet} namespaces={[]} searchParams={new URLSearchParams()} onSetParams={() => {}} onInspect={() => {}} inspected={null} onClearNamespaces={() => {}} />
      </MemoryRouter>,
    )
    expect(html).toContain('not measured for any cluster here (no claims owned by them)')
  })

  it('offers Create when the host can create', () => {
    expect(render(two, '', { onCreate: () => {} })).toContain('Create')
    expect(render(two)).not.toMatch(/>Create</)
  })

  it('names missing operator readiness and separately shows observed zero ready instance Pods', () => {
    const analytics = cluster('db', 'analytics')
    delete (analytics.status as Partial<typeof analytics.status>).readyInstances
    const resp = response([analytics])
    resp.coverage.pods = { state: 'full' }
    resp.objects.pods = []
    const html = render(resp)
    expect(html).toContain('Not reported by the operator')
    expect(html).toContain('0 of 1 instance Pods ready')
    expect(html).not.toContain('–/1')
  })

  it('does not turn unread Pod readiness into an observed zero', () => {
    const analytics = cluster('db', 'analytics')
    delete (analytics.status as Partial<typeof analytics.status>).readyInstances
    const resp = response([analytics])
    resp.coverage.pods = { state: 'denied' }
    const html = render(resp)
    expect(html).toContain('Not reported by the operator')
    expect(html).not.toContain('instance Pods ready')
    expect(html).not.toContain('–/1')
  })

  it('keeps reported operator readiness as a ratio', () => {
    expect(render(response([cluster('db', 'payments')]))).toContain('1/1')
  })
})

it('qualifies heading, attention filter and category counts on both fleet routes', () => {
  const resp = response([cluster('prod', 'orders')], { state: 'partial', allowedNamespaces: ['prod'] })
  const fleet = buildCNPGFleet(resp)
  fleet.attentionCount = 1; fleet.categoryCounts.availability = 1
  const html = renderToStaticMarkup(<MemoryRouter><CNPGOverview data={resp} fleet={fleet} namespaces={[]} searchParams={new URLSearchParams()} onSetParams={() => {}} onInspect={() => {}} inspected={null} onClearNamespaces={() => {}} /></MemoryRouter>)
  expect(html).toContain('≥1 need attention')
  expect(html).toMatch(/Needs attention<span[^>]*>≥1</)
  expect(html).toMatch(/Availability<span[^>]*>≥1</)
  expect(render(resp)).toMatch(/Needs attention<span[^>]*>Unknown</)
  expect(render(resp)).toContain('Needs attention: unknown')
  expect(render(resp)).not.toContain('Unknown need attention')
})

it('does not claim an empty partial attention filter proves no clusters need attention', () => {
  const html = render(response([cluster('prod', 'orders')], { state: 'partial', allowedNamespaces: ['prod'] }), 'filter=attention')
  expect(html).toContain('No attention findings in the readable data; other data was not read.')
  expect(html).not.toContain('No clusters need attention.')
})

it('uses an unknown sidebar count and tooltip for zero over partial coverage', () => {
  sidebar.data = { installed: true, context: 'kind-test', namespaces: null, coverage: Object.fromEntries(CNPG_WORKSPACE_KEYS.map((k) => [k, { state: 'full' }])), objects: {}, issues: [], audit: [], backupsOmitted: 0 }
  const result = { value: undefined as ReturnType<typeof useCNPGSidebarWorkspace> }
  function Probe() {
    result.value = useCNPGSidebarWorkspace({ apiResources: [{ group: 'postgresql.cnpg.io' }] as any, namespaces: [] })
    return null
  }
  sidebar.data.coverage.clusters = { state: 'partial' }
  renderToStaticMarkup(<MemoryRouter><Probe /></MemoryRouter>)
  for (const d of result.value!.CloudNativePG.destinations.filter((d) => d.id !== 'operator')) {
    expect(d.count).toBeNull()
    expect(d.countLowerBound).toBe(true)
    expect(d.countTitle).toMatch(/^Unknown: some CloudNativePG data could not be read\./)
    expect(d.countTitle).not.toContain('At least 0')
  }
  sidebar.data.coverage.clusters = { state: 'full' }
  renderToStaticMarkup(<MemoryRouter><Probe /></MemoryRouter>)
  expect(result.value!.CloudNativePG.destinations.find((d) => d.id === 'protection')!.count).toBe(0)
  sidebar.data = undefined
})

describe('CNPGOverview posture summary', () => {
  const withSpec = (name: string, spec: { instances: number } & Record<string, unknown>) => ({ ...cluster('pg', name), spec })
  const finding = (name: string, checkId: string) => ({ checkId, severity: 'warning', kind: 'Cluster', namespace: 'pg', name, message: checkId })
  const count = (html: string, label: string) => html.match(new RegExp(`${label}</span><span[^>]*>([^<]+)<`))?.[1]
  const bareAndIntree = () => response(
    [withSpec('bare', { instances: 1 }), withSpec('intree', { instances: 3, backup: { barmanObjectStore: { destinationPath: 's3://b' } } })],
    { state: 'full' },
    [finding('bare', 'cnpgNoBackupDestination'), finding('bare', 'cnpgSingleInstance'), finding('intree', 'cnpgInTreeBackupDeprecated')],
  )

  it("counts the Checks' findings above the table, in neutral text", () => {
    const html = render(bareAndIntree())
    expect(count(html, 'No backup destination')).toBe('1')
    expect(count(html, 'Single instance')).toBe('1')
    expect(count(html, 'In-tree backup')).toBe('1')
    expect(count(html, 'No WAL archiving')).toBe('0')
    expect(html).toMatch(/<div role="group"[^>]*aria-label="Backup and availability configuration"/)
    expect(html).toMatch(/Single instance<\/span><span class="font-mono">1</)
    expect(html).not.toContain('With a destination')
  })

  it('does not count a single-instance spec that Checks reports nothing for', () => {
    const html = render(response([withSpec('a', { instances: 1 }), withSpec('b', { instances: 1 })], { state: 'full' }, [finding('a', 'cnpgSingleInstance')]))
    expect(count(html, 'Single instance')).toBe('1')
  })

  it('narrows the table to one posture value, with a chip to clear it', () => {
    const html = render(bareAndIntree(), 'protect=none')
    expect(html).toContain('bare')
    expect(html).not.toContain('>intree<')
    expect(html).toContain('Posture: No backup destination')
    expect(html).toMatch(/aria-pressed="true"[^>]*><span>No backup destination/)
  })

  it('shows counts as lower bounds when Clusters were partly read', () => {
    const html = render(response([withSpec('a', { instances: 1 }), withSpec('b', { instances: 1 })], { state: 'partial', allowedNamespaces: ['pg'] } as CNPGKindCoverage, [finding('a', 'cnpgSingleInstance'), finding('b', 'cnpgSingleInstance')]))
    expect(count(html, 'Single instance')).toBe('≥2')
    expect(count(html, 'No WAL archiving')).toBe('–')
    expect(html).toContain('aria-label="No WAL archiving: unknown"')
  })

  it('ignores an unknown protect value', () => {
    const html = render(bareAndIntree(), 'protect=bogus')
    expect(html).toContain('bare')
    expect(html).toContain('intree')
    expect(html).not.toContain('Posture:')
  })

  it('says the filters, not attention, emptied the table when posture narrows it to nothing', () => {
    const html = render(response([withSpec('a', { instances: 3 })]), 'filter=attention&protect=intree', { attention: ['a'] })
    expect(html).toContain('No clusters match these filters')
    expect(html).not.toContain('No clusters need attention')
  })

  it('replaces the counts with an upgrade note on a Radar that predates them, never a zero', () => {
    feature.value = { support: 'unsupported', upgrade: { feature: 'CloudNativePG backup and availability counts', minimumVersion: 'v1.21.0' } }
    try {
      const html = render(bareAndIntree())
      expect(html).toContain('CloudNativePG backup and availability counts')
      expect(html).toContain('need Radar v1.21 or newer')
      expect(html).not.toContain('Backup and availability configuration')
      expect(render(bareAndIntree(), 'protect=none')).toContain('>intree<')
      const loading = (feature.value = { support: 'unknown', upgrade: null }, render(bareAndIntree()))
      expect(loading).not.toContain('Backup and availability configuration')
      expect(loading).not.toContain('need Radar')
    } finally {
      feature.value = { support: 'supported', upgrade: null }
    }
  })

  it('hides posture counts and ignores protect filter when checks is disabled', () => {
    const html = render(bareAndIntree(), 'protect=none', { disabledFeatures: ['checks'] })
    expect(html).not.toContain('Backup and availability configuration')
    expect(html).not.toContain('Posture:')
    expect(html).toContain('bare')
    expect(html).toContain('>intree<')
  })
})
