// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { invalidateIntegrationQueries } from '../settings/integrationQueries'
import { hasOpenObserveLinks, useOpenObserveLinks } from './useOpenObserveLinks'

afterEach(() => vi.unstubAllGlobals())

describe('hasOpenObserveLinks', () => {
  it.each([
    ['pods', 'v1', true],
    ['deployments', 'apps/v1', true],
    ['cronjobs', 'batch/v1', true],
    ['jobs', 'batch.volcano.sh/v1alpha1', false],
    ['services', 'v1', false],
    ['deployments', undefined, false],
  ])('%s %s -> %s', (kind, apiVersion, want) => {
    expect(hasOpenObserveLinks(kind, apiVersion)).toBe(want)
  })
})

describe('useOpenObserveLinks', () => {
  const local = { kind: 'openobserve', via: 'local', matchedBy: 'id', clusterLabel: { name: 'k8s_cluster_uid', value: 'uid' } }

  async function mount(features: object, initial: object | undefined) {
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    const server = { source: initial, discovering: false, base: 'https://oo.example', linksStatus: 200 }
    const asked: string[] = []
    const loading: boolean[] = []
    vi.stubGlobal('fetch', vi.fn<typeof fetch>(async (input) => {
      const url = String(input)
      asked.push(url)
      const links = url.includes('/openobserve/links')
      const body = url.includes('/capabilities') ? { features }
        : url.includes('/prometheus/status') ? { available: true, connected: true, discovering: server.discovering, source: server.source }
        : links ? { logs: `${server.base}/web/logs?x=1` }
        : {}
      return new Response(JSON.stringify(body), { status: links ? server.linksStatus : 200, headers: { 'Content-Type': 'application/json' } })
    }))
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const container = document.createElement('div')
    const root = createRoot(container)
    function Probe() {
      const { links, isLoading } = useOpenObserveLinks({ kind: 'deployments', namespace: 'shop', name: 'cart' })
      loading.push(isLoading)
      return <>{links && JSON.stringify(links)}</>
    }
    const settle = async () => { for (let i = 0; i < 10; i++) await act(async () => { await new Promise((r) => setTimeout(r, 5)) }) }
    await act(async () => root.render(<QueryClientProvider client={client}><Probe /></QueryClientProvider>))
    await settle()
    return {
      server,
      text: () => container.textContent,
      loading,
      askedLinks: () => asked.some((u) => u.includes('/openobserve/links')),
      settingsSaved: async () => { await act(async () => invalidateIntegrationQueries(client, ['metrics'])); await settle() },
      unmount: () => act(() => root.unmount()),
    }
  }

  it('returns the links OpenObserve has', async () => {
    const view = await mount({ openobserveLinks: true }, local)
    expect(view.text()).toBe('{"logs":"https://oo.example/web/logs?x=1"}')
    // No gap between the steps: the host would drop a requested Logs tab in it.
    expect(view.loading.lastIndexOf(true)).toBe(view.loading.indexOf(false) - 1)
    view.unmount()
  })

  it('follows a connection change', async () => {
    const view = await mount({ openobserveLinks: true }, local)
    view.server.base = 'https://other.example'
    await view.settingsSaved()
    expect(view.text()).toBe('{"logs":"https://other.example/web/logs?x=1"}')
    view.server.linksStatus = 503
    await view.settingsSaved()
    expect(view.text()).toBe('')
    view.server.linksStatus = 200
    await view.settingsSaved()
    expect(view.text()).not.toBe('')
    view.server.source = { kind: 'prometheus' }
    await view.settingsSaved()
    expect(view.text()).toBe('')
    view.unmount()
  })

  it('is still loading while Radar looks for its metrics source', async () => {
    const view = await mount({ openobserveLinks: true }, undefined)
    expect(view.loading.at(-1)).toBe(false)
    view.server.discovering = true
    await view.settingsSaved()
    expect(view.loading.at(-1)).toBe(true)
    view.server.source = { kind: 'openobserve', via: 'local', pending: true }
    view.server.discovering = false
    await view.settingsSaved()
    expect(view.loading.at(-1)).toBe(true)
    view.server.source = local
    await view.settingsSaved()
    expect([view.text(), view.loading.at(-1)]).toEqual(['{"logs":"https://oo.example/web/logs?x=1"}', false])
    view.unmount()
  })

  it.each([
    ['an older Radar', {}, local],
    ['Prometheus as the source', { openobserveLinks: true }, { kind: 'prometheus' }],
    ['OpenObserve through Radar Hub', { openobserveLinks: true }, { ...local, via: 'hub' }],
    ['a cluster that is not matched', { openobserveLinks: true }, { ...local, matchedBy: undefined }],
  ])('asks for nothing with %s', async (_, features, source) => {
    const view = await mount(features, source)
    expect([view.text(), view.askedLinks(), view.loading.at(-1)]).toEqual(['', false, false])
    view.unmount()
  })
})
