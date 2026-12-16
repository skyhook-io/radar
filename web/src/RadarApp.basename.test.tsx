// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import type { Topology, TopologyNode } from './types'

const node: TopologyNode = {
  id: 'service/default/web',
  kind: 'Service',
  name: 'web',
  status: 'healthy',
  data: { namespace: 'default', apiVersion: 'v1' },
} as TopologyNode

const topology: Topology = { nodes: [node], edges: [] } as unknown as Topology

vi.mock('@skyhook-io/k8s-ui', async importOriginal => ({
  ...(await importOriginal<typeof import('@skyhook-io/k8s-ui')>()),
  TopologyGraph: ({ onNodeClick }: { onNodeClick: (n: TopologyNode) => void }) => (
    <button type="button" data-testid="topology-node" onClick={() => onNodeClick(node)}>web</button>
  ),
}))

vi.mock('./components/resources/ResourceDetailDrawer', () => ({
  ResourceDetailDrawer: ({ resource, isOpen }: { resource: { name: string } | null; isOpen: boolean }) =>
    isOpen && resource ? <div data-testid="peek-drawer">{resource.name}</div> : null,
}))

vi.mock('./components/applications/ApplicationsView', () => ({
  ApplicationsView: ({ onOpenResource }: { onOpenResource: (r: { kind: string; namespace: string; name: string }) => void }) => (
    <button
      type="button"
      data-testid="app-resource"
      onClick={() => onOpenResource({ kind: 'services', namespace: 'default', name: 'web' })}
    >
      web
    </button>
  ),
}))

const eventSource = {
  topology,
  topologyStatus: { requiresNamespaceFilter: false },
  events: [],
  connected: true,
  connecting: false,
  reconnect: () => {},
  applyContextChange: () => {},
}

vi.mock('./hooks/useEventSource', () => ({
  useEventSource: () => eventSource,
}))

const { RadarApp } = await import('./RadarApp')
const { setBasename } = await import('./api/config')

let container: HTMLDivElement
let root: Root

beforeEach(() => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  vi.stubGlobal('matchMedia', (query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener: () => {},
    removeEventListener: () => {},
    addListener: () => {},
    removeListener: () => {},
    dispatchEvent: () => false,
  }))
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
  vi.stubGlobal('fetch', vi.fn(async (url: string) => {
    const { pathname } = new URL(url, window.location.origin)
    if (pathname === '/api/connection') {
      return Response.json({ state: 'connected', context: 'test', clusterName: 'test' })
    }
    if (pathname === '/api/auth/me') return Response.json({ authEnabled: false })
    return new Response('{}', { status: 404, headers: { 'Content-Type': 'application/json' } })
  }))
  container = document.body.appendChild(document.createElement('div'))
  root = createRoot(container)
})

afterEach(() => {
  act(() => root.unmount())
  container.remove()
  setBasename('')
  window.history.replaceState(null, '', '/')
  vi.unstubAllGlobals()
})

const settle = () => act(async () => {
  await new Promise(resolve => setTimeout(resolve, 0))
})

async function waitFor<T>(read: () => T | null | undefined, what: string): Promise<T> {
  for (let i = 0; i < 100; i++) {
    const value = read()
    if (value) return value
    await settle()
  }
  throw new Error(`timed out waiting for ${what}`)
}

it.each([
  ['under a host basename', '/c/abc'],
  ['at the root', ''],
])('opens a topology node peek %s', async (_label, basename) => {
  window.history.replaceState(null, '', `${basename}/topology`)
  act(() => root.render(<RadarApp basename={basename} />))

  const nodeButton = await waitFor(
    () => container.querySelector<HTMLButtonElement>('[data-testid="topology-node"]'),
    'the topology graph',
  )
  act(() => nodeButton.click())

  const drawer = await waitFor(
    () => container.querySelector('[data-testid="peek-drawer"]'),
    'the peek drawer',
  )
  expect(drawer.textContent).toBe('web')
  expect(window.location.pathname).toBe(`${basename}/topology`)
})

it.each([
  ['under a host basename', '/c/abc'],
  ['at the root', ''],
])('opens a peek from an application workload %s without leaving the page', async (_label, basename) => {
  window.history.replaceState(null, '', `${basename}/applications?app=web&workload=deployment%2Fdefault%2Fweb`)
  act(() => root.render(<RadarApp basename={basename} />))

  const openButton = await waitFor(
    () => container.querySelector<HTMLButtonElement>('[data-testid="app-resource"]'),
    'the applications view',
  )
  act(() => openButton.click())

  const drawer = await waitFor(
    () => container.querySelector('[data-testid="peek-drawer"]'),
    'the peek drawer',
  )
  expect(drawer.textContent).toBe('web')
  expect(window.location.pathname).toBe(`${basename}/applications`)
  const params = new URLSearchParams(window.location.search)
  expect(params.get('app')).toBe('web')
  expect(params.has('workload')).toBe(false)
})

it('does not revive a dismissed Applications peek on Back then Forward under a basename', async () => {
  const basename = '/c/abc'
  window.history.replaceState(null, '', `${basename}/applications`)
  window.history.pushState(null, '', `${basename}/applications?app=web`)
  act(() => root.render(<RadarApp basename={basename} />))

  const openButton = await waitFor(
    () => container.querySelector<HTMLButtonElement>('[data-testid="app-resource"]'),
    'the applications view',
  )
  act(() => openButton.click())
  await waitFor(() => container.querySelector('[data-testid="peek-drawer"]'), 'the peek drawer')

  // Browser Back off the app detail drops ?app and orphans the peek.
  window.history.replaceState(null, '', `${basename}/applications`)
  act(() => { window.dispatchEvent(new PopStateEvent('popstate')) })
  await settle()
  await settle()

  // Browser Forward back to ?app=web must not bring the old peek drawer back.
  window.history.replaceState(null, '', `${basename}/applications?app=web`)
  act(() => { window.dispatchEvent(new PopStateEvent('popstate')) })
  await settle()
  await settle()
  expect(container.querySelector('[data-testid="peek-drawer"]')).toBeNull()
})
