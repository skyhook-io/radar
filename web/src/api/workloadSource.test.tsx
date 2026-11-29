// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { getApiBase } from './config'
import { supportsWorkloadSource, toWorkloadSourceState, useWorkloadSource } from './workloadSource'

const host = vi.hoisted(() => ({ radarVersion: 'v1.20.0' as string | undefined }))
vi.mock('../context/RadarUpgradeHost', () => ({ useRadarUpgradeHost: () => host }))

const CHI_404 = () =>
  new Response('404 page not found\n', {
    status: 404,
    headers: { 'Content-Type': 'text/plain; charset=utf-8' },
  })

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

describe('supportsWorkloadSource', () => {
  it('supports backend workloadSourceTargets kinds including CronJob and excludes unrelated kinds/groups', () => {
    expect(supportsWorkloadSource('deployments', 'apps')).toBe(true)
    expect(supportsWorkloadSource('statefulsets', 'apps')).toBe(true)
    expect(supportsWorkloadSource('daemonsets', 'apps')).toBe(true)
    expect(supportsWorkloadSource('replicasets', 'apps')).toBe(true)
    expect(supportsWorkloadSource('jobs', 'batch')).toBe(true)
    expect(supportsWorkloadSource('cronjobs', 'batch')).toBe(true)
    expect(supportsWorkloadSource('rollouts', 'argoproj.io')).toBe(true)
    expect(supportsWorkloadSource('workflows', 'argoproj.io')).toBe(true)

    expect(supportsWorkloadSource('pods', '')).toBe(false)
    expect(supportsWorkloadSource('jobs', 'example.io')).toBe(false)
    expect(supportsWorkloadSource('cronjobs', 'example.io')).toBe(false)
    expect(supportsWorkloadSource('rollouts', 'other.io')).toBe(false)
  })
})

describe('useWorkloadSource capability gating', () => {
  const requested: string[] = []
  let element: HTMLDivElement
  let root: ReturnType<typeof createRoot>
  let client: QueryClient

  beforeEach(() => {
    requested.length = 0
    host.radarVersion = 'v1.20.0'
    element = document.createElement('div')
    root = createRoot(element)
    client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  })

  afterEach(async () => {
    await act(async () => root.unmount())
    client.clear()
    vi.unstubAllGlobals()
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  })

  async function render(node: React.ReactNode) {
    await act(async () => {
      root.render(<QueryClientProvider client={client}>{node}</QueryClientProvider>)
    })
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 0))
    })
  }

  function Probe({ enabled = true }: { enabled?: boolean }) {
    const query = useWorkloadSource('deployments', 'shop', 'web', enabled)
    const state = toWorkloadSourceState(query)
    return (
      <div>
        <span data-status>{state.status}</span>
        {state.status === 'ready' && <span data-repo>{state.data.images[0]?.source.repository?.value ?? ''}</span>}
        {state.status === 'error' && <span data-error>{state.message}</span>}
        {state.status === 'unsupported' && <span data-upgrade>{state.upgrade?.feature ?? ''}</span>}
      </div>
    )
  }

  it('fetches /workloads/{kind}/{ns}/{name}/source when workloadSource capability is supported', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn((input: RequestInfo | URL) => {
        const url = String(input)
        requested.push(url)
        if (url.endsWith('/workloads/deployments/shop/web/source')) {
          return Promise.resolve(
            Response.json({
              workload: { group: 'apps', kind: 'Deployment', namespace: 'shop', name: 'web' },
              observedAt: '2026-11-29T00:00:00Z',
              images: [
                {
                  container: 'web',
                  kind: 'container',
                  image: 'ghcr.io/skyhook-io/web:v1',
                  pods: 1,
                  source: {
                    repository: { value: 'https://github.com/skyhook-io/radar', from: 'provenance' },
                  },
                  provenance: 'read',
                },
              ],
            }),
          )
        }
        return new Promise<Response>(() => {})
      }),
    )

    client.setQueryData(['capabilities'], { features: { workloadSource: true } })
    client.setQueryData(['version-check', getApiBase()], {})

    await render(<Probe />)
    await vi.waitFor(() => expect(element.querySelector('[data-status]')?.textContent).toBe('ready'))
    expect(element.querySelector('[data-repo]')?.textContent).toBe('https://github.com/skyhook-io/radar')
    expect(requested).toContain(`${getApiBase()}/workloads/deployments/shop/web/source`)
  })

  it('reports unsupported without hitting the endpoint when capabilities omit workloadSource', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn((input: RequestInfo | URL) => {
        requested.push(String(input))
        return new Promise<Response>(() => {})
      }),
    )

    client.setQueryData(['capabilities'], { features: { workloadHistory: true } })
    client.setQueryData(['version-check', getApiBase()], { currentVersion: 'v1.20.0' })

    await render(<Probe />)
    await vi.waitFor(() => expect(element.querySelector('[data-status]')?.textContent).toBe('unsupported'))
    expect(element.querySelector('[data-upgrade]')?.textContent).toBe('Workload source')
    expect(requested.some((url) => url.includes('/source'))).toBe(false)
  })

  it('treats chi unknown-route 404 during capabilities probe as unsupported', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn((input: RequestInfo | URL) => {
        const url = String(input)
        requested.push(url)
        if (url.endsWith('/workloads/deployments/shop/web/source')) {
          return Promise.resolve(CHI_404())
        }
        return new Promise<Response>(() => {})
      }),
    )

    await render(<Probe />)
    await vi.waitFor(() => expect(element.querySelector('[data-status]')?.textContent).toBe('unsupported'))
  })

  it('surfaces real API errors as error state', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn((input: RequestInfo | URL) => {
        const url = String(input)
        requested.push(url)
        if (url.endsWith('/workloads/deployments/shop/web/source')) {
          return Promise.resolve(
            Response.json({ error: 'no access to pods in namespace shop' }, { status: 403 }),
          )
        }
        return new Promise<Response>(() => {})
      }),
    )

    client.setQueryData(['capabilities'], { features: { workloadSource: true } })
    client.setQueryData(['version-check', getApiBase()], {})

    await render(<Probe />)
    await vi.waitFor(() => expect(element.querySelector('[data-status]')?.textContent).toBe('error'))
    expect(element.querySelector('[data-error]')?.textContent).toContain('no access to pods in namespace shop')
  })
})
