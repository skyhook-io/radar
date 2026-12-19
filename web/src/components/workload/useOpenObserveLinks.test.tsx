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
    const server = { source: initial, base: 'https://oo.example', linksStatus: 200 }
    const asked: string[] = []
    vi.stubGlobal('fetch', vi.fn<typeof fetch>(async (input) => {
      const url = String(input)
      asked.push(url)
      const links = url.includes('/openobserve/links')
      const body = url.includes('/capabilities') ? { features }
        : url.includes('/prometheus/status') ? { available: true, connected: true, source: server.source }
        : links ? { logs: `${server.base}/web/logs?x=1` }
        : {}
      return new Response(JSON.stringify(body), { status: links ? server.linksStatus : 200, headers: { 'Content-Type': 'application/json' } })
    }))
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const container = document.createElement('div')
    const root = createRoot(container)
    function Probe() {
      const links = useOpenObserveLinks({ kind: 'deployments', apiVersion: 'apps/v1', namespace: 'shop', name: 'cart' })
      return <>{links?.map((l) => `${l.label} ${l.href}`).join()}</>
    }
    const settle = async () => { for (let i = 0; i < 10; i++) await act(async () => { await new Promise((r) => setTimeout(r, 5)) }) }
    await act(async () => root.render(<QueryClientProvider client={client}><Probe /></QueryClientProvider>))
    await settle()
    return {
      server,
      text: () => container.textContent,
      askedLinks: () => asked.some((u) => u.includes('/openobserve/links')),
      settingsSaved: async () => { await act(async () => invalidateIntegrationQueries(client, ['metrics'])); await settle() },
      unmount: () => act(() => root.unmount()),
    }
  }

  it('returns only the links OpenObserve has', async () => {
    const view = await mount({ openobserveLinks: true }, local)
    expect(view.text()).toBe('OpenObserve logs https://oo.example/web/logs?x=1')
    view.unmount()
  })

  it('follows a connection change', async () => {
    const view = await mount({ openobserveLinks: true }, local)
    view.server.base = 'https://other.example'
    await view.settingsSaved()
    expect(view.text()).toBe('OpenObserve logs https://other.example/web/logs?x=1')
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

  it.each([
    ['an older Radar', {}, local],
    ['Prometheus as the source', { openobserveLinks: true }, { kind: 'prometheus' }],
    ['OpenObserve through Radar Hub', { openobserveLinks: true }, { ...local, via: 'hub' }],
    ['a cluster that is not matched', { openobserveLinks: true }, { ...local, matchedBy: undefined }],
  ])('asks for nothing with %s', async (_, features, source) => {
    const view = await mount(features, source)
    expect([view.text(), view.askedLinks()]).toEqual(['', false])
    view.unmount()
  })
})
