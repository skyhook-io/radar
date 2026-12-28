// @vitest-environment jsdom
import { act, type ComponentProps } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import type { ResourcesView as Table } from '@skyhook-io/k8s-ui'
import { ResourcesView } from './ResourcesView'

vi.mock('../../context/ConnectionContext', () => ({ useConnection: () => ({ connection: { state: 'connected', context: 'test' } }) }))
vi.mock('../dock', () => ({ useOpenLogs: () => () => {}, useOpenWorkloadLogs: () => () => {} }))
vi.mock('../../context/RadarUpgradeHost', () => ({ useRadarUpgradeHost: () => ({}) }))
let table: ComponentProps<typeof Table>
vi.mock('@skyhook-io/k8s-ui', async (original) => {
  const actual = await original<typeof import('@skyhook-io/k8s-ui')>()
  return { ...actual, ResourcesView: (props: typeof table) => { table = props; return <actual.ResourcesView {...props} /> } }
})
vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

const complete = { status: 'complete', scope: { type: 'all_namespaces' }, gaps: [] }

const answer = { nodes: [{ name: 'n1', cpu: 1, memory: 1, podCount: 9, cpuRequest: 2, memoryRequest: 2, cpuAllocatable: 4, memoryAllocatable: 4 }], certainty: 'exact', podCoverage: complete }

let requested: URL[]
let failure: number | undefined
let root: ReturnType<typeof createRoot>
let client: QueryClient

beforeEach(() => {
  requested = []
  failure = undefined
  vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener: () => {}, removeEventListener: () => {} }))
  Element.prototype.scrollIntoView = vi.fn()
  root = createRoot(document.createElement('div'))
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
})

afterEach(async () => {
  await act(async () => root.unmount())
  client.clear()
  vi.unstubAllGlobals()
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
})

async function settle() {
  for (let i = 0; i < 6; i++) await act(async () => { await new Promise((resolve) => setTimeout(resolve, 10)) })
}

async function openNodes(features: Record<string, boolean>, pods: number, namespaces: string[], kind = 'nodes') {
  const json = (body: unknown) => Promise.resolve(new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } }))
  vi.stubGlobal('fetch', vi.fn((input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://radar.invalid')
    requested.push(url)
    if (url.pathname.endsWith('/api-resources')) return json([
      { name: 'nodes', kind: 'Node', group: '', version: 'v1', namespaced: false, verbs: ['get', 'list'], isCrd: false },
      { name: 'pods', kind: 'Pod', group: '', version: 'v1', namespaced: true, verbs: ['get', 'list'], isCrd: false },
    ])
    if (url.pathname.endsWith('/capabilities')) return json({ workloadWrites: {}, features })
    if (url.pathname.endsWith('/resource-counts')) return json({ counts: { Pod: pods, Node: 1 }, coverage: { Pod: complete, Node: complete } })
    if (url.pathname.endsWith('/metrics/top/nodes') && failure) return Promise.resolve(new Response(`{"error":"refused with ${failure}"}`, { status: failure }))
    if (url.pathname.endsWith('/metrics/top/nodes')) return json(features.topNodesCoverage && url.searchParams.get('coverage') ? answer : answer.nodes)
    if (url.pathname.includes('/metrics/')) return json([])
    if (url.pathname.includes('/resources/')) return json({ items: [], coverage: complete })
    return json({})
  }))
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={[`/resources/${kind}`]}>
          <ResourcesView namespaces={namespaces} selectedResource={null} onResourceClick={() => {}} />
        </MemoryRouter>
      </QueryClientProvider>,
    )
  })
  await settle()
  return {
    topNodes: requested.filter((url) => url.pathname.endsWith('/metrics/top/nodes')).map((url) => url.search),
    counts: requested.filter((url) => url.pathname.endsWith('/resource-counts')).map((url) => url.searchParams.get('namespaces')),
  }
}

it('leaves the Pod limit to a Radar that has one, without counting every namespace first', async () => {
  expect(await openNodes({ topNodesCoverage: true }, 60_000, ['team-a'])).toEqual({ topNodes: ['?coverage=1'], counts: ['team-a'] })
})

it('asks an older Radar only without a namespace filter and under the limit, and reads its bare array', async () => {
  expect(await openNodes({}, 50_000, [])).toEqual({ topNodes: ['?coverage=1'], counts: [null] })
  expect(table).toMatchObject({ topNodeMetrics: answer.nodes, nodePodSumCoverage: undefined })
})

it('does not ask an older Radar with a namespace selected', async () => {
  expect(await openNodes({}, 9, ['team-a'])).toEqual({ topNodes: [], counts: ['team-a'] })
})

it('does not ask an older Radar above the limit', async () => {
  expect((await openNodes({}, 50_001, [])).topNodes).toEqual([])
})

it('does not make the Pods list pay for sums it does not show', async () => {
  expect((await openNodes({ topNodesCoverage: true }, 9, [], 'pods')).topNodes).toEqual([''])
})

it('says when figures are old, and drops them when a refresh is refused, until one succeeds', async () => {
  const refresh = async (status?: number) => {
    failure = status
    await act(async () => { await client.refetchQueries({ queryKey: ['top-node-metrics'] }) })
    await settle()
  }
  const loaded = { topNodeMetrics: answer.nodes, nodePodSumCoverage: { certainty: 'exact' }, nodeMetricsFailure: undefined }
  const gone = { topNodeMetrics: [], nodePodSumCoverage: undefined, nodeMetricsFailure: expect.stringContaining('refused with 403') }
  await openNodes({ topNodesCoverage: true }, 9, [])
  expect(table).toMatchObject(loaded)
  await refresh(500)
  expect(table).toMatchObject({ ...loaded, nodeMetricsFailure: expect.stringMatching(/^Last refresh failed\. Figures last loaded at .*\d\d.*\.$/) })
  await refresh(403)
  expect(table).toMatchObject(gone)
  await refresh(500)
  expect(table).toMatchObject(gone)
  await refresh()
  expect(table).toMatchObject(loaded)
})

it('drops the figures when the Radar loses the feature while the page is open', async () => {
  await openNodes({ topNodesCoverage: true }, 9, ['team-a'])
  expect(table).toMatchObject({ topNodeMetrics: answer.nodes, nodePodSumCoverage: { certainty: 'exact' } })
  await openNodes({}, 9, ['team-a'])
  await act(async () => { await client.invalidateQueries({ queryKey: ['capabilities'] }) })
  await settle()
  expect(table).toMatchObject({ topNodeMetrics: undefined, nodePodSumCoverage: undefined, nodeMetricsFailure: undefined })
})

it('tells the table about limits only when the Radar advertises them', async () => {
  await openNodes({ topNodesCoverage: true }, 9, [])
  expect(table.nodeLimits).toBe(false)
  await openNodes({ topNodesCoverage: true, nodeLimits: true }, 9, [])
  await act(async () => { await client.invalidateQueries({ queryKey: ['capabilities'] }) })
  await settle()
  expect(table.nodeLimits).toBe(true)
})
