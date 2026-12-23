// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { ResourcesView } from './ResourcesView'

vi.mock('../../context/ConnectionContext', () => ({ useConnection: () => ({ connection: { state: 'connected', context: 'test' } }) }))
vi.mock('../dock', () => ({ useOpenLogs: () => () => {}, useOpenWorkloadLogs: () => () => {} }))
vi.mock('../../context/RadarUpgradeHost', () => ({ useRadarUpgradeHost: () => ({}) }))
vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

const complete = { status: 'complete', scope: { type: 'all_namespaces' }, gaps: [] }

let requested: URL[]
let root: ReturnType<typeof createRoot>
let client: QueryClient

beforeEach(() => {
  requested = []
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
  for (let i = 0; i < 6; i++) await act(async () => { await new Promise((resolve) => setTimeout(resolve, 10)) })
  return {
    topNodes: requested.filter((url) => url.pathname.endsWith('/metrics/top/nodes')).map((url) => url.search),
    counts: requested.filter((url) => url.pathname.endsWith('/resource-counts')).map((url) => url.searchParams.get('namespaces')),
  }
}

it('leaves the Pod limit to a Radar that has one, without counting every namespace first', async () => {
  expect(await openNodes({ topNodesCoverage: true }, 60_000, ['team-a'])).toEqual({ topNodes: ['?coverage=1'], counts: ['team-a'] })
})

it('asks an older Radar only without a namespace filter and under the limit', async () => {
  expect(await openNodes({}, 50_000, [])).toEqual({ topNodes: ['?coverage=1'], counts: [null] })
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
