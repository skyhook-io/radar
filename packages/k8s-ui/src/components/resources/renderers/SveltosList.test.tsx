// @vitest-environment jsdom
import { act, type ReactNode } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'
import { SveltosRenderer } from './SveltosRenderers'
import { DryRunOverview } from './SveltosDryRun'
import { Installed } from './SveltosInstalled'

let root: ReturnType<typeof createRoot>
const container = document.createElement('div')

async function mount(view: ReactNode) {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  document.body.append(container)
  root = createRoot(container)
  await act(async () => root.render(view))
}

afterEach(async () => {
  await act(async () => root.unmount())
  container.remove()
  vi.unstubAllGlobals()
})

async function click(text: string) {
  const button = [...container.querySelectorAll('button')].find(b => b.textContent === text)
  expect(button, text).toBeDefined()
  await act(async () => button!.click())
}

async function search(text: string) {
  const input = container.querySelector('input')!
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(input, text)
    input.dispatchEvent(new Event('input', { bubbles: true }))
  })
}

const metadata = { name: 'sveltos--east', namespace: 'fleet' }
const target = { kind: 'SveltosCluster', namespace: 'fleet', name: 'east', group: 'lib.projectsveltos.io' }
const profile = { kind: 'Profile', name: 'gateway', namespace: 'fleet', group: 'config.projectsveltos.io' }
const summary = { ...profile, kind: 'ClusterSummary', name: 'gateway-east' }

it('keeps a group open when its actions change and a cluster joins', async () => {
  const overview = (action: string, size: number) => {
    const rows = Array.from({ length: size }, (_, i) => ({
      target: { ...target, name: 'edge-' + i }, state: 'Dry run', preview: { plan: action, report: 'plan-' + i },
    }))
    const plans = { [action]: { counts: { [action]: 1 }, objects: [
      { source: 'resourceReports', action, kind: 'Secret', name: 'db' },
    ] } }
    return <DryRunOverview rows={rows} plans={plans} />
  }
  await mount(overview('Create', 38))
  await click('38 clusters · 1 create')
  expect(container.textContent).toContain('Secret db')
  await act(async () => root.render(overview('Delete', 39)))
  expect(container.textContent).toContain('39 clusters · 1 delete')
  expect(container.textContent).toContain('Secret db')
  await search('edge-38')
  expect(container.textContent).toContain('fleet/edge-38')
  expect(container.textContent).not.toContain('fleet/edge-11')
})

it('lists deletes ahead of a page of conflicts', async () => {
  const plans: Record<string, { counts: Record<string, number> }> = {}
  const rows = Array.from({ length: 28 }, (_, i) => {
    const key = i < 26 ? 'Conflict' + i : 'pair'
    plans[key] = { counts: { [i < 26 ? 'Conflict' : 'Delete']: 12 } }
    return { target: { ...target, name: 'edge-' + i }, state: 'Dry run', preview: { plan: key } }
  })
  await mount(<DryRunOverview rows={rows} plans={plans} />)
  expect(container.textContent).toContain('2 clusters report deletes')
  expect(container.querySelector('[aria-expanded]')?.textContent).toBe('2 clusters · 12 deletes')
  expect(container.textContent).toContain('1–25 of 27')
})

it('pages through the clusters of one group', async () => {
  const rows = Array.from({ length: 40 }, (_, i) => ({
    target: { ...target, name: 'edge-' + i }, state: 'Dry run', preview: { plan: 'a', report: 'report-' + i },
  }))
  const view = () => <DryRunOverview rows={rows} plans={{ a: { counts: { Create: 1 } } }} />
  await mount(view())
  await click('40 clusters · 1 create')
  const next = [...container.querySelectorAll('button')].find(b => b.textContent === 'Next')!
  await act(async () => { next.focus(); next.click() })
  await act(async () => root.render(view()))
  expect(container.textContent).toContain('26–40 of 40')
  expect(container.textContent).toContain('fleet/edge-39')
})

it('keeps a split member from opening a closed group and shows the failure reason', async () => {
  const overview = (split: boolean) => {
    const rows = Array.from({ length: 4 }, (_, i) => ({
      target: { ...target, name: 'edge-' + i }, state: 'Dry run',
      reason: i === 3 ? 'Missing ConfigMap' : undefined,
      preview: i === 3 ? { state: 'Failed', report: 'failure' } : { plan: i === 2 && split ? 'b' : i ? 'a' : 'b' },
    }))
    return <DryRunOverview rows={rows} plans={{ a: { counts: { Create: 1 } }, b: { counts: { Update: 1 } } }} />
  }
  await mount(overview(false))
  await click('2 clusters · 1 create')
  await act(async () => root.render(overview(true)))
  expect(container.querySelectorAll('[aria-expanded="true"]')).toHaveLength(1)
  await click('SveltosCluster fleet/edge-3 · Preview failed')
  expect(container.textContent).toContain('Missing ConfigMap')
})

it('pages 300 results and keeps total failures visible through filters and search', async () => {
  const rows = Array.from({ length: 300 }, (_, i) => ({
    target: { ...target, name: 'east-' + i }, state: i < 2 ? 'Failed' : 'Delivered',
  }))
  await mount(<SveltosRenderer data={{ metadata, kind: 'ClusterProfile' }} facts={{ state: 'Active', results: { rows } }} />)
  expect(container.textContent?.match(/fleet\/east-/g)).toHaveLength(25)
  expect(container.textContent).not.toContain('east-299')
  const next = [...container.querySelectorAll('button')].find(b => b.textContent === 'Next')!
  expect(container.querySelector('[role="status"]')!.compareDocumentPosition(next) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  await click('Next')
  expect(document.activeElement?.textContent).toContain('east-25')
  expect(container.textContent).toContain('26–50 of 300')
  await click('Previous')
  expect(container.textContent).toContain('1–25 of 300')
  await click('Next')
  await search('EAST-299')
  expect(container.textContent).toContain('1–1 of 1')
  expect(container.textContent).toContain('fleet/east-299')
  await click('Failed(2)')
  expect(container.textContent).toContain('No results')
  await search('')
  expect(container.textContent?.match(/fleet\/east-/g)).toHaveLength(2)
  await click('Delivered(298)')
  expect(container.textContent).toContain('Failed(2)')
  expect(container.textContent).toContain('1–25 of 298')
  expect(container.textContent).not.toContain('fleet/east-0')
  await search('east-')
  await click('Next')
  const range = container.querySelector('[role="status"]')!
  expect(range.textContent).toBe('26–50 of 298 · Delivered · “east-”')
  expect(document.activeElement?.getAttribute('aria-labelledby')).toBe(range.id)
})

it('leaves three profiles alone and opens the reported dependency and its delivery', async () => {
  const navigate = vi.fn()
  const rows = ['web', 'api', 'db'].map(name => ({ target: { ...profile, name }, state: 'Blocked', clusterSummary: { ...summary, name: name + '-east' },
    reason: 'Profile gateway is a dependency and it is not fully deployed yet', blockers: [{ profile, clusterSummary: summary }] }))
  await mount(<SveltosRenderer data={{ metadata, kind: 'SveltosCluster' }} onNavigate={navigate}
    facts={{ state: 'Connected', results: { rows } }} />)
  expect(container.querySelector('input')).toBeNull()
  expect(container.textContent).toContain('3 blocked')
  await click('Profile gateway')
  expect(navigate).toHaveBeenCalledWith(profile)
  expect(container.textContent).toContain('Waiting for')
  expect(container.textContent).not.toContain('is a dependency')
  await click('ClusterSummary')
  expect(navigate).toHaveBeenLastCalledWith({ ...summary, name: 'web-east' })
  await click('Dependency delivery for gateway')
  expect(navigate).toHaveBeenLastCalledWith(summary)
})

it('finds objects by kind, name and namespace across inventory pages', async () => {
  const objects = Array.from({ length: 300 }, (_, i) => ({ kind: i === 299 ? 'Deployment' : 'Service', namespace: 'shop-' + i, name: 'web-' + i }))
  const inventory = [...objects, { kind: 'Namespace', name: 'platform-baseline' }]
  await mount(<Installed expanded entry={{ kind: 'Profile', name: 'web', objects: inventory, charts: [{ namespace: 'test', releaseName: 'tools' }, { releaseName: 'tools' }] }} />)
  expect(container.querySelectorAll('li')).toHaveLength(25)
  for (const text of ['deployment', 'shop-299', 'web-299', 'shop-299/web-299']) {
    await search(text)
    expect(container.querySelectorAll('li')).toHaveLength(1)
    expect(container.textContent).toContain('shop-299/web-299')
  }
  await search('Namespace platform-baseline')
  expect(container.querySelectorAll('li')).toHaveLength(1)
  await search('Helm tools')
  expect(container.textContent).toContain('Helm · tools')
  await search('test/tools')
  expect(container.textContent).toContain('Helm · test/tools')
})

it('navigates to both scopes and the registered cluster outside disclosure buttons', async () => {
  const navigate = vi.fn()
  const status = { clusterProfileResources: [{ clusterProfileName: 'base', Features: [{ resources: [{ kind: 'Service', name: 'api' }] }] }],
    profileResources: [{ profileName: 'gateway', Features: [{ charts: [{ releaseName: 'web' }] }] }] }
  const labels = { 'projectsveltos.io/cluster-name': 'east', 'projectsveltos.io/cluster-type': 'Sveltos' }
  await mount(<SveltosRenderer data={{ metadata: { ...metadata, labels }, kind: 'ClusterConfiguration', status }} onNavigate={navigate} />)
  await click('fleet/east')
  await click('Profile gateway')
  await click('ClusterProfile base')
  expect(navigate.mock.calls).toEqual([[target], [profile], [{ ...profile, kind: 'ClusterProfile', name: 'base', namespace: '' }]])
  expect(container.querySelector('button button')).toBeNull()
})

it('keeps a named conflict actionable and an unresolved conflict as text', async () => {
  const navigate = vi.fn()
  const rows = [
    { target, state: 'Would conflict', blockers: [{ object: 'Helm release apps/web', profile, clusterSummary: summary }] },
    { target: { ...target, name: 'other' }, state: 'In conflict', reason: 'Currently managed by another ClusterProfile' },
  ]
  await mount(<SveltosRenderer data={{ kind: 'ClusterProfile', metadata }} facts={{ state: 'Active', results: { rows } }} onNavigate={navigate} />)
  await click('Profile gateway')
  expect(navigate).toHaveBeenCalledWith(profile)
  expect(container.textContent).toContain('Helm release apps/web is already managed by')
  expect(container.textContent).toContain('Currently managed by another ClusterProfile')
  expect([...container.querySelectorAll('button')].filter(b => b.textContent === 'Owner delivery for gateway')).toHaveLength(1)
})

it('searches and pages a long list of explicit clusters', async () => {
  const clusterRefs = Array.from({ length: 300 }, (_, i) => ({ namespace: 'fleet', name: 'edge-' + i }))
  await mount(<SveltosRenderer data={{ kind: 'ClusterProfile', metadata, spec: { clusterRefs } }} facts={{ state: 'Active', results: { rows: [] } }} />)
  expect(container.querySelectorAll('li')).toHaveLength(25)
  await search('fleet/edge-299')
  expect(container.querySelectorAll('li')).toHaveLength(1)
})

it('searches the clusters of a set by name and state', async () => {
  const clusters = Array.from({ length: 60 }, (_, i) => ({
    cluster: { ...target, name: 'edge-' + i }, state: i < 2 ? 'Selected' : 'Not selected', reason: i < 2 ? 'Named by the set' : 'Over the limit',
  }))
  await mount(<SveltosRenderer data={{ kind: 'ClusterSet', metadata: { name: 'edge' }, spec: { maxReplicas: 2 } }}
    facts={{ state: 'Active', selection: { clusters, omittedClusters: 40 } }} />)
  expect(container.textContent).toContain('1–25 of 60')
  expect(container.textContent).toContain('40 more not listed or searched')
  await search('edge-59')
  expect(container.textContent).toContain('1–1 of 1')
  await search('not selected')
  expect(container.textContent).toContain('1–25 of 58')
})

it('keeps zero-count filters visible, clamps a shrinking page and clears hidden controls', async () => {
  const view = (n: number, failed = false) => {
    const rows = Array.from({ length: n }, (_, i) => ({
      target: { ...target, name: 'east-' + i }, state: failed && !i ? 'Failed' : 'Delivered',
    }))
    return <SveltosRenderer data={{ metadata, kind: 'ClusterProfile' }} facts={{ state: 'Active', results: { rows } }} />
  }
  await mount(view(80, true))
  await click('Failed(1)')
  await act(async () => root.render(view(80)))
  expect(container.textContent).toContain('Failed(0)')
  expect(container.textContent).toContain('No results')
  await click('Clear filters')
  await click('Next')
  await click('Next')
  await act(async () => root.render(view(30)))
  expect(container.textContent).toContain('26–30 of 30')
  await act(async () => root.render(view(80, true)))
  expect(container.textContent).toContain('26–50 of 80')
  await search('east-77')
  await act(async () => root.render(view(10)))
  expect(container.querySelector('input')).toBeNull()
  await act(async () => root.render(view(11)))
  expect(container.textContent).toContain('1–11 of 11')
})

it('sorts recorded profiles by name and searches their visible kind', async () => {
  const profileResources = Array.from({ length: 12 }, (_, i) => ({
    profileName: 'gateway-' + (11 - i), Features: [{ resources: [{ kind: 'Service', name: 'api' }] }],
  }))
  await mount(<SveltosRenderer data={{ metadata, kind: 'ClusterConfiguration', status: { profileResources } }} />)
  expect(container.textContent!.indexOf('Profile gateway-2')).toBeLessThan(container.textContent!.indexOf('Profile gateway-10'))
  await search('Profile gateway-8')
  expect(container.textContent).toContain('1–1 of 1')
})

it('shows a linked dependent once and keeps the cleanup rule and missing summary explanation', async () => {
  const rows = [
    { target, state: 'Cleaning up', reason: 'gateway-east still depends on this profile and has not been removed yet. Sveltos is set to remove installed resources.', blockers: [{ profile, clusterSummary: summary }] },
    { target: { ...target, name: 'west' }, state: 'Blocked', reason: 'Profile gateway is a dependency. The ClusterSummary instance for this profile/cluster was not found', blockers: [{ profile }] },
  ]
  await mount(<SveltosRenderer data={{ metadata, kind: 'ClusterProfile' }} facts={{ state: 'Active', results: { rows } }} />)
  expect(container.textContent).not.toContain('. Sveltos')
  expect(container.textContent).toContain('Still needed by')
  expect(container.textContent).toContain('Dependent delivery for gateway')
  expect(container.textContent).toContain('Sveltos is set to remove installed resources.')
  expect(container.textContent).toContain('was not found')
})
