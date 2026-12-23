// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { VirtuosoMockContext } from 'react-virtuoso'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { ResourcesView } from './ResourcesView'

vi.mock('../../context/ConnectionContext', () => ({ useConnection: () => ({ connection: { state: 'connected', context: 'test' } }) }))
vi.mock('../dock', () => ({ useOpenLogs: () => () => {}, useOpenWorkloadLogs: () => () => {} }))
vi.mock('../../context/RadarUpgradeHost', () => ({ useRadarUpgradeHost: () => ({}) }))

const pod = (name: string, replicaSet: string, hash: string) => ({
  apiVersion: 'v1', kind: 'Pod',
  metadata: { name, namespace: 'shop', uid: name, labels: { 'pod-template-hash': hash }, ownerReferences: [{ kind: 'ReplicaSet', name: replicaSet, controller: true }] },
  spec: { containers: [{ name: 'c' }] }, status: { phase: 'Running' },
})
let listed: unknown[]
let owned: () => Response
let host: HTMLDivElement
let root: ReturnType<typeof createRoot>
let client: QueryClient
const paths: string[] = []

beforeEach(() => {
  paths.length = 0
  listed = [pod('api-1-a', 'api-1', '1'), pod('old-api-2-b', 'old-api-2', '2'), pod('web-3-c', 'web-3', '3')]
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener: () => {}, removeEventListener: () => {} }))
  Element.prototype.scrollIntoView = () => {}
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const { pathname } = new URL(String(input), 'http://radar.invalid')
    paths.push(pathname)
    if (pathname === '/api/resource-counts') return Response.json({ counts: { Pod: listed.length } })
    if (pathname === '/api/resources/pods') return Response.json({ items: listed, coverage: { status: 'complete' }, columns: null, cells: null })
    if (pathname === '/api/workloads/Deployment/shop/api/pods') return owned()
    return new Promise<Response>(() => {})
  }))
  host = document.body.appendChild(document.createElement('div'))
  root = createRoot(host)
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const search = '?ownerKind=Deployment&ownerName=api&ownerNamespace=shop&namespaces=shop'
  window.history.replaceState(null, '', `/resources/pods${search}`)
})

afterEach(async () => {
  await act(async () => root.unmount())
  client.clear()
  host.remove()
  window.history.replaceState(null, '', '/')
  vi.unstubAllGlobals()
})

const rows = () => ['api-1-a', 'api-1-new', 'old-api-2-b', 'web-3-c'].filter((name) => host.querySelector('table')?.textContent?.includes(name))
const settle = () => act(async () => { await new Promise((resolve) => setTimeout(resolve, 50)) })
async function open() {
  await act(async () => root.render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[window.location.pathname + window.location.search]}>
        <VirtuosoMockContext.Provider value={{ viewportHeight: 900, itemHeight: 48 }}>
          <ResourcesView namespaces={['shop']} selectedResource={null} onResourceClick={() => {}} />
        </VirtuosoMockContext.Provider>
      </MemoryRouter>
    </QueryClientProvider>,
  ))
  await settle()
}

it("lists the workload's Pods as the server reports them, and refreshes them with the list", async () => {
  owned = () => Response.json({ pods: [{ name: 'api-1-a' }, { name: 'old-api-2-b' }] })
  await open()
  expect(rows()).toEqual(['api-1-a', 'old-api-2-b'])

  listed = [...listed, pod('api-1-new', 'api-1', '1')]
  owned = () => Response.json({ pods: [{ name: 'api-1-a' }, { name: 'api-1-new' }, { name: 'old-api-2-b' }] })
  await act(async () => { await client.invalidateQueries({ queryKey: ['resources', 'pods'] }) })
  await settle()
  expect(rows()).toEqual(['api-1-a', 'api-1-new', 'old-api-2-b'])

  owned = () => Response.json({ error: 'not found' }, { status: 404 })
  await act(async () => { await client.invalidateQueries({ queryKey: ['resources', 'pods'] }) })
  await settle()
  expect(rows()).toEqual(['api-1-a', 'api-1-new'])
})

it.each([403, 404])('matches by owner name when the server answers %i', async (status) => {
  owned = () => Response.json({ error: 'no' }, { status })
  await open()
  expect(paths).toContain('/api/workloads/Deployment/shop/api/pods')
  expect(rows()).toEqual(['api-1-a'])
})
