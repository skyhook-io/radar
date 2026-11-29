// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { getApiBase } from './config'
import {
  supportsWorkloadSource,
  toWorkloadSourceState,
  useWorkloadSource,
  workloadSourceFreshness,
  type WorkloadSourceFreshness,
} from './workloadSource'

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
    client = new QueryClient({ defaultOptions: { queries: { retry: false, retryDelay: 0 } } })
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

  function Probe({
    enabled = true,
    freshness,
  }: {
    enabled?: boolean
    freshness?: WorkloadSourceFreshness
  }) {
    const query = useWorkloadSource('deployments', 'shop', 'web', enabled, freshness)
    const state = toWorkloadSourceState(query)
    return (
      <div>
        <span data-status>{state.status}</span>
        {state.status === 'ready' && (
          <>
            <span data-repo>{state.data.images[0]?.source.repository?.value ?? ''}</span>
            <span data-rev>{state.data.images[0]?.source.revision?.value ?? ''}</span>
            {state.refreshError && <span data-refresh-error>{state.refreshError}</span>}
            {state.onRetry && (
              <button type="button" data-retry onClick={state.onRetry}>
                Retry
              </button>
            )}
          </>
        )}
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

  it('refetches when rollout signal changes and surfaces refresh errors alongside cached data', async () => {
    let call = 0
    vi.stubGlobal(
      'fetch',
      vi.fn((input: RequestInfo | URL) => {
        const url = String(input)
        requested.push(url)
        if (url.endsWith('/workloads/deployments/shop/web/source')) {
          call += 1
          if (call === 1) {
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
                      revision: { value: 'aaaaaaa1111111', from: 'provenance' },
                    },
                    provenance: 'read',
                  },
                ],
              }),
            )
          }
          if (call === 2) {
            return Promise.resolve(
              Response.json({
                workload: { group: 'apps', kind: 'Deployment', namespace: 'shop', name: 'web' },
                observedAt: '2026-11-29T00:01:00Z',
                images: [
                  {
                    container: 'web',
                    kind: 'container',
                    image: 'ghcr.io/skyhook-io/web:v2',
                    pods: 1,
                    source: {
                      repository: { value: 'https://github.com/skyhook-io/radar', from: 'provenance' },
                      revision: { value: 'bbbbbbb2222222', from: 'provenance' },
                    },
                    provenance: 'read',
                  },
                ],
              }),
            )
          }
          return Promise.resolve(
            Response.json({ error: 'registry unavailable' }, { status: 503 }),
          )
        }
        return new Promise<Response>(() => {})
      }),
    )

    client.setQueryData(['capabilities'], { features: { workloadSource: true } })
    client.setQueryData(['version-check', getApiBase()], {})

    const rev1 = workloadSourceFreshness({
      metadata: { uid: 'uid-1', generation: 1 },
      status: { observedGeneration: 1, updatedReplicas: 1, readyReplicas: 1 },
    })
    await render(<Probe freshness={rev1} />)
    await vi.waitFor(() => expect(element.querySelector('[data-rev]')?.textContent).toBe('aaaaaaa1111111'))

    // Rollout updates generation/replicas: must refetch despite staleTime.
    const rev2 = workloadSourceFreshness({
      metadata: { uid: 'uid-1', generation: 2 },
      status: { observedGeneration: 2, updatedReplicas: 2, readyReplicas: 2 },
    })
    await render(<Probe freshness={rev2} />)
    await vi.waitFor(() => expect(element.querySelector('[data-rev]')?.textContent).toBe('bbbbbbb2222222'))
    expect(call).toBe(2)

    // Subsequent rollout refresh fails: keep cached data for the same UID and surface refreshError.
    const rev3 = workloadSourceFreshness({
      metadata: { uid: 'uid-1', generation: 3 },
      status: { observedGeneration: 3, updatedReplicas: 1, readyReplicas: 2 },
    })
    await render(<Probe freshness={rev3} />)
    await vi.waitFor(() =>
      expect(element.querySelector('[data-refresh-error]')?.textContent).toContain('registry unavailable'),
    )
    expect(element.querySelector('[data-status]')?.textContent).toBe('ready')
    expect(element.querySelector('[data-rev]')?.textContent).toBe('bbbbbbb2222222')
    expect(element.querySelector('[data-retry]')).not.toBeNull()
  })

  it('drops cached data and refetches when workload UID changes (same-name replacement)', async () => {
    let call = 0
    vi.stubGlobal(
      'fetch',
      vi.fn((input: RequestInfo | URL) => {
        const url = String(input)
        requested.push(url)
        if (url.endsWith('/workloads/deployments/shop/web/source')) {
          call += 1
          if (call === 1) {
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
                      revision: { value: 'aaaaaaa1111111', from: 'provenance' },
                    },
                    provenance: 'read',
                  },
                ],
              }),
            )
          }
          return Promise.resolve(Response.json({ error: 'forbidden' }, { status: 403 }))
        }
        return new Promise<Response>(() => {})
      }),
    )

    client.setQueryData(['capabilities'], { features: { workloadSource: true } })
    client.setQueryData(['version-check', getApiBase()], {})

    await render(
      <Probe
        freshness={workloadSourceFreshness({
          metadata: { uid: 'uid-old', generation: 1 },
          status: { observedGeneration: 1, readyReplicas: 1 },
        })}
      />,
    )
    await vi.waitFor(() => expect(element.querySelector('[data-rev]')?.textContent).toBe('aaaaaaa1111111'))

    // Same name, new UID: must NOT carry over old workload's cached response on error.
    await render(
      <Probe
        freshness={workloadSourceFreshness({
          metadata: { uid: 'uid-new', generation: 1 },
          status: { observedGeneration: 1, readyReplicas: 1 },
        })}
      />,
    )
    await vi.waitFor(() => expect(element.querySelector('[data-status]')?.textContent).toBe('error'))
    expect(element.querySelector('[data-rev]')).toBeNull()
    expect(element.querySelector('[data-error]')?.textContent).toContain('forbidden')
  })

  it('keeps showing the answer while the UID first arrives (no skeleton flash)', async () => {
    let release: (() => void) | undefined
    let call = 0
    vi.stubGlobal(
      'fetch',
      vi.fn((input: RequestInfo | URL) => {
        const url = String(input)
        requested.push(url)
        if (url.endsWith('/workloads/deployments/shop/web/source')) {
          call += 1
          const body = Response.json({
            workload: { group: 'apps', kind: 'Deployment', namespace: 'shop', name: 'web' },
            observedAt: '2026-11-29T00:00:00Z',
            images: [
              {
                container: 'web',
                kind: 'container',
                image: 'ghcr.io/skyhook-io/web:v1',
                pods: 1,
                source: { revision: { value: 'aaaaaaa1111111', from: 'provenance' } },
                provenance: 'read',
              },
            ],
          })
          if (call === 1) return Promise.resolve(body)
          return new Promise<Response>((resolve) => {
            release = () => resolve(body)
          })
        }
        return new Promise<Response>(() => {})
      }),
    )

    client.setQueryData(['capabilities'], { features: { workloadSource: true } })
    client.setQueryData(['version-check', getApiBase()], {})

    // First render from a list row: no UID yet.
    await render(<Probe freshness={workloadSourceFreshness({ metadata: { generation: 1 } })} />)
    await vi.waitFor(() => expect(element.querySelector('[data-rev]')?.textContent).toBe('aaaaaaa1111111'))

    // The full object arrives with its UID: the key changes, but the same workload's answer stays up.
    await render(
      <Probe
        freshness={workloadSourceFreshness({
          metadata: { uid: 'uid-1', generation: 1 },
          status: { observedGeneration: 1, readyReplicas: 1 },
        })}
      />,
    )
    await vi.waitFor(() => expect(call).toBe(2))
    expect(element.querySelector('[data-status]')?.textContent).toBe('ready')
    expect(element.querySelector('[data-rev]')?.textContent).toBe('aaaaaaa1111111')
    release?.()
  })

  it('extracts rollout signals cleanly across workload kinds without changing on unrelated metadata ticks', () => {
    const base = workloadSourceFreshness({
      metadata: { uid: 'u1', resourceVersion: '10', generation: 2 },
      status: { observedGeneration: 2, updatedReplicas: 3, readyReplicas: 3 },
    })
    const sameTick = workloadSourceFreshness({
      metadata: { uid: 'u1', resourceVersion: '11', generation: 2 },
      status: { observedGeneration: 2, updatedReplicas: 3, readyReplicas: 3 },
    })
    const nextRollout = workloadSourceFreshness({
      metadata: { uid: 'u1', resourceVersion: '12', generation: 3 },
      status: { observedGeneration: 2, updatedReplicas: 3, readyReplicas: 3 },
    })
    const podHashChanged = workloadSourceFreshness({
      metadata: { uid: 'u1', generation: 2 },
      spec: { template: { metadata: { labels: { 'pod-template-hash': 'abc123' } } } },
      status: { observedGeneration: 2, updatedReplicas: 3, readyReplicas: 3 },
    })

    expect(base.uid).toBe('u1')
    expect(base.rolloutKey).toBe(sameTick.rolloutKey)
    expect(nextRollout.rolloutKey).not.toBe(base.rolloutKey)
    expect(podHashChanged.rolloutKey).not.toBe(base.rolloutKey)
  })
})
