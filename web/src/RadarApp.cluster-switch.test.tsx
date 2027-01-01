// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient } from '@tanstack/react-query'
import { expect, it, vi } from 'vitest'
import { RadarApp } from './RadarApp'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

it("restores the new cluster's filters beside the kept search when it has a namespace pick", async () => {
  localStorage.setItem('radar-filters:/api|ctx-b:pods/', 'filters=namespace%3Ashop')
  window.history.replaceState(null, '', '/resources/pods?search=web')
  Element.prototype.scrollIntoView = () => {}
  vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }))
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
  const streams: EventTarget[] = []
  vi.stubGlobal('EventSource', class extends EventTarget {
    readyState = 1
    constructor() { super(); streams.push(this) }
    close() {}
  })
  let context = 'ctx-a'
  let state = 'connected'
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = String(input instanceof Request ? input.url : input)
    if (url.includes('/connection')) return Response.json({ state, context, connectionId: context })
    if (url.includes('/cluster/namespace-scope')) return Response.json({ mode: 'cluster-wide', authoritative: true, context, accessibleNamespaces: ['team-a', 'shop'], actives: context === 'ctx-b' ? ['team-a'] : [] })
    if (url.includes('/api-resources')) return Response.json([{ group: '', version: 'v1', kind: 'Pod', name: 'pods', namespaced: true, isCrd: false, verbs: ['get', 'list'] }])
    if (url.includes('/resources/pods')) return Response.json({ items: [], coverage: { status: 'complete', gaps: [] }, kind: 'pods', group: '', columns: null, cells: null })
    if (/\/contexts(\?|$)/.test(url)) return Response.json(['ctx-a', 'ctx-b'].map((name) => ({ name, isCurrent: name === context })))
    if (url.includes('/cluster-info')) return Response.json({ context, cluster: context, platform: 'kind' })
    if (url.includes('/auth/me')) return Response.json({ authEnabled: false })
    return Response.json({ error: 'not mocked' }, { status: 404 })
  }))
  const emit = (event: string, data: unknown) => act(async () => { streams.at(-1)!.dispatchEvent(new MessageEvent(event, { data: JSON.stringify(data) })) })
  const until = (check: () => void) => vi.waitFor(async () => {
    await act(async () => { await new Promise((r) => setTimeout(r, 20)) })
    check()
  }, { timeout: 5000, interval: 10 })
  const host = document.body.appendChild(document.createElement('div'))
  const root = createRoot(host)
  const list = () => host.querySelector('input[placeholder^="Search..."]')

  await act(async () => root.render(<RadarApp queryClient={new QueryClient({ defaultOptions: { queries: { retry: false } } })} />))
  await emit('connection_state', { state, context, connectionId: context })
  await until(() => expect(list()).not.toBeNull())

  context = 'ctx-b'
  state = 'connecting'
  await emit('connection_state', { state, context })
  expect(list()).toBeNull()
  await emit('context_changed', { context, switchId: 's1' })
  await until(() => expect(window.location.search).toContain('namespaces=team-a'))
  expect(list()).toBeNull()
  state = 'connected'
  await emit('connection_state', { state, context, connectionId: context })
  await emit('topology_status', { requiresNamespaceFilter: false })
  await until(() => expect(list()).not.toBeNull())
  await until(() => expect(decodeURIComponent(window.location.search)).toContain('filters=namespace:shop'))
  expect(window.location.search).toContain('search=web')

  act(() => root.unmount())
  host.remove()
  vi.unstubAllGlobals()
  localStorage.clear()
}, 20_000)
