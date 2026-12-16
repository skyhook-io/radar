// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { focusManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { getApiBase } from './config'
import {
  createWorkloadSourceInvalidator,
  supportsWorkloadSource,
  toWorkloadSourceState,
  useWorkloadSource,
  useWorkloadSources,
  workloadSourceTargetKey,
  WORKLOAD_SOURCE_INVALIDATION_THROTTLE_MS,
  WORKLOAD_SOURCE_REFETCH_INTERVAL_MS,
  workloadSourceInvalidationScope,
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
    kind = 'deployments',
    namespace = 'shop',
    name = 'web',
    enabled = true,
    uid,
  }: {
    kind?: string
    namespace?: string
    name?: string
    enabled?: boolean
    uid?: string
  }) {
    const query = useWorkloadSource(kind, namespace, name, enabled, uid)
    const state = toWorkloadSourceState(query)
    return (
      <div>
        <span data-status>{state.status}</span>
        {state.status === 'ready' && (
          <>
            <span data-repo>{state.data.images[0]?.source.repository?.value ?? ''}</span>
            <span data-rev>{state.data.images[0]?.source.revision?.value ?? ''}</span>
            <span data-observed>{state.data.observedAt}</span>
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

  it('invalidates on a Pod change event in the workload namespace, keeps showing previous answer during refetch, and surfaces refresh errors alongside cached data', async () => {
    let call = 0
    let releaseSecond: (() => void) | undefined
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
            return new Promise<Response>((resolve) => {
              releaseSecond = () =>
                resolve(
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
            })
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

    await render(<Probe uid="uid-1" />)
    await vi.waitFor(() => expect(element.querySelector('[data-rev]')?.textContent).toBe('aaaaaaa1111111'))
    expect(element.querySelector('[data-observed]')?.textContent).toBe('2026-11-29T00:00:00Z')

    // Query key is stable: ['workload-source', apiBase, kind, namespace, name, uid, ...gatedKey]
    const cachedQueries = client.getQueryCache().findAll({ queryKey: ['workload-source'] })
    expect(cachedQueries).toHaveLength(1)
    expect(cachedQueries[0].queryKey.slice(0, 6)).toEqual([
      'workload-source',
      getApiBase(),
      'deployments',
      'shop',
      'web',
      'uid-1',
    ])

    // Pod change in the workload's namespace invalidates and refetches despite staleTime,
    // while keeping the previous answer visible during the in-flight refetch.
    const invalidator = createWorkloadSourceInvalidator(0)
    await act(async () => {
      invalidator.handleEvent(client, {
        kind: 'Pod',
        group: '',
        namespace: 'shop',
        name: 'web-abc123',
        operation: 'update',
      })
    })
    await vi.waitFor(() => expect(call).toBe(2))
    expect(element.querySelector('[data-status]')?.textContent).toBe('ready')
    expect(element.querySelector('[data-rev]')?.textContent).toBe('aaaaaaa1111111')

    await act(async () => {
      releaseSecond?.()
    })
    await vi.waitFor(() => expect(element.querySelector('[data-rev]')?.textContent).toBe('bbbbbbb2222222'))
    expect(element.querySelector('[data-observed]')?.textContent).toBe('2026-11-29T00:01:00Z')

    // Subsequent refresh fails: keep cached data for the same UID and surface refreshError.
    await act(async () => {
      invalidator.handleEvent(client, {
        kind: 'Pod',
        group: '',
        namespace: 'shop',
        name: 'web-abc123',
        operation: 'update',
      })
    })
    await vi.waitFor(() =>
      expect(element.querySelector('[data-refresh-error]')?.textContent).toContain('registry unavailable'),
    )
    expect(element.querySelector('[data-status]')?.textContent).toBe('ready')
    expect(element.querySelector('[data-rev]')?.textContent).toBe('bbbbbbb2222222')
    expect(element.querySelector('[data-retry]')).not.toBeNull()
    invalidator.reset()
  })

  it.each([401, 403, 404])('drops cached data on same-UID refresh %i instead of showing stale source', async (status) => {
    let call = 0
    vi.stubGlobal(
      'fetch',
      vi.fn((input: RequestInfo | URL) => {
        const url = String(input)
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
                    source: { revision: { value: 'aaaaaaa1111111', from: 'provenance' } },
                    provenance: 'read',
                  },
                ],
              }),
            )
          }
          return Promise.resolve(Response.json({ error: `status ${status}` }, { status }))
        }
        return new Promise<Response>(() => {})
      }),
    )

    client.setQueryData(['capabilities'], { features: { workloadSource: true } })
    client.setQueryData(['version-check', getApiBase()], {})

    await render(<Probe uid="uid-1" />)
    await vi.waitFor(() => expect(element.querySelector('[data-rev]')?.textContent).toBe('aaaaaaa1111111'))

    await act(async () => {
      await client.invalidateQueries({ queryKey: ['workload-source'] })
    })
    await vi.waitFor(() => expect(element.querySelector('[data-status]')?.textContent).toBe('error'))
    expect(element.querySelector('[data-rev]')).toBeNull()
    expect(element.querySelector('[data-error]')?.textContent).toContain(`status ${status}`)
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

    await render(<Probe uid="uid-old" />)
    await vi.waitFor(() => expect(element.querySelector('[data-rev]')?.textContent).toBe('aaaaaaa1111111'))

    // Same name, new UID: must NOT carry over old workload's cached response on error.
    await render(<Probe uid="uid-new" />)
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
    await render(<Probe />)
    await vi.waitFor(() => expect(element.querySelector('[data-rev]')?.textContent).toBe('aaaaaaa1111111'))

    // The full object arrives with its UID: the key changes, but the same workload's answer stays up.
    await render(<Probe uid="uid-1" />)
    await vi.waitFor(() => expect(call).toBe(2))
    expect(element.querySelector('[data-status]')?.textContent).toBe('ready')
    expect(element.querySelector('[data-rev]')?.textContent).toBe('aaaaaaa1111111')
    release?.()
  })

  it('refetches every 2 minutes while mounted and visible, but not while backgrounded or disabled', async () => {
    vi.useFakeTimers()
    const flushReactQuery = async () => {
      await act(async () => {
        await vi.advanceTimersByTimeAsync(1)
      })
    }
    const wasFocused = focusManager.isFocused()
    focusManager.setFocused(true)
    try {
      let call = 0
      vi.stubGlobal(
        'fetch',
        vi.fn((input: RequestInfo | URL) => {
          const url = String(input)
          requested.push(url)
          if (url.endsWith('/workloads/deployments/shop/web/source')) {
            call += 1
            return Promise.resolve(
              Response.json({
                workload: { group: 'apps', kind: 'Deployment', namespace: 'shop', name: 'web' },
                observedAt: `2026-11-29T00:0${call}:00Z`,
                images: [
                  {
                    container: 'web',
                    kind: 'container',
                    image: `ghcr.io/skyhook-io/web:v${call}`,
                    pods: 1,
                    source: { revision: { value: `rev${call}000000`, from: 'provenance' } },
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

      await act(async () => {
        root.render(
          <QueryClientProvider client={client}>
            <Probe uid="uid-1" />
          </QueryClientProvider>,
        )
      })
      await flushReactQuery()
      expect(call).toBe(1)
      expect(element.querySelector('[data-rev]')?.textContent).toBe('rev1000000')

      // Not yet 2 minutes -> no background refetch.
      await act(async () => {
        await vi.advanceTimersByTimeAsync(WORKLOAD_SOURCE_REFETCH_INTERVAL_MS - 1_000)
      })
      await flushReactQuery()
      expect(call).toBe(1)

      // At 2 minutes while visible -> refetches and updates.
      await act(async () => {
        await vi.advanceTimersByTimeAsync(1_000)
      })
      await flushReactQuery()
      expect(call).toBe(2)
      expect(element.querySelector('[data-rev]')?.textContent).toBe('rev2000000')

      // Hidden / backgrounded tab -> refetchIntervalInBackground: false prevents polling.
      focusManager.setFocused(false)
      await act(async () => {
        await vi.advanceTimersByTimeAsync(WORKLOAD_SOURCE_REFETCH_INTERVAL_MS * 2)
      })
      await flushReactQuery()
      expect(call).toBe(2)

      // Visible again, but disabled (e.g. switched off Overview tab) -> no polling.
      await act(async () => {
        root.render(
          <QueryClientProvider client={client}>
            <Probe uid="uid-1" enabled={false} />
          </QueryClientProvider>,
        )
      })
      focusManager.setFocused(true)
      await act(async () => {
        await vi.advanceTimersByTimeAsync(WORKLOAD_SOURCE_REFETCH_INTERVAL_MS * 2)
      })
      await flushReactQuery()
      expect(call).toBe(2)
    } finally {
      focusManager.setFocused(wasFocused)
      vi.useRealTimers()
    }
  })

  it('does not abort a slow in-flight fetch under continuous SSE invalidation events', async () => {
    vi.useFakeTimers()
    const flushReactQuery = async () => {
      await act(async () => {
        await vi.advanceTimersByTimeAsync(1)
      })
    }
    const invalidator = createWorkloadSourceInvalidator(WORKLOAD_SOURCE_INVALIDATION_THROTTLE_MS)
    try {
      let call = 0
      let abortedCount = 0
      let resolveSlowFetch: (() => void) | undefined

      vi.stubGlobal(
        'fetch',
        vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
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
                      source: { revision: { value: 'aaaaaaa1111111', from: 'provenance' } },
                      provenance: 'read',
                    },
                  ],
                }),
              )
            }
            return new Promise<Response>((resolve, reject) => {
              init?.signal?.addEventListener('abort', () => {
                abortedCount += 1
                reject(new DOMException('Aborted', 'AbortError'))
              })
              resolveSlowFetch = () =>
                resolve(
                  Response.json({
                    workload: { group: 'apps', kind: 'Deployment', namespace: 'shop', name: 'web' },
                    observedAt: '2026-11-29T00:00:12Z',
                    images: [
                      {
                        container: 'web',
                        kind: 'container',
                        image: 'ghcr.io/skyhook-io/web:v2',
                        pods: 1,
                        source: { revision: { value: 'ccccccc3333333', from: 'provenance' } },
                        provenance: 'read',
                      },
                    ],
                  }),
                )
            })
          }
          return new Promise<Response>(() => {})
        }),
      )

      client.setQueryData(['capabilities'], { features: { workloadSource: true } })
      client.setQueryData(['version-check', getApiBase()], {})

      await act(async () => {
        root.render(
          <QueryClientProvider client={client}>
            <Probe uid="uid-1" />
          </QueryClientProvider>,
        )
      })
      await flushReactQuery()
      expect(call).toBe(1)
      expect(element.querySelector('[data-rev]')?.textContent).toBe('aaaaaaa1111111')

      // Leading-edge Pod event starts the slow refresh (call 2).
      await act(async () => {
        invalidator.handleEvent(client, {
          kind: 'Pod',
          group: '',
          namespace: 'shop',
          name: 'web-1',
          operation: 'update',
        })
      })
      await flushReactQuery()
      expect(call).toBe(2)

      // Continuous Pod churn every 2s across multiple 5s throttle windows
      // (fires both trailing-edge timers and subsequent leading-edge invalidations).
      for (let i = 0; i < 6; i += 1) {
        await act(async () => {
          await vi.advanceTimersByTimeAsync(2_000)
          invalidator.handleEvent(client, {
            kind: 'Pod',
            group: '',
            namespace: 'shop',
            name: `web-${i + 2}`,
            operation: 'update',
          })
        })
        await flushReactQuery()
      }

      // The slow in-flight fetch was never aborted or restarted.
      expect(abortedCount).toBe(0)
      expect(call).toBe(2)

      // When the slow fetch finally completes, the screen updates with the new revision.
      await act(async () => {
        resolveSlowFetch?.()
      })
      await flushReactQuery()
      expect(element.querySelector('[data-rev]')?.textContent).toBe('ccccccc3333333')
    } finally {
      invalidator.reset()
      vi.useRealTimers()
    }
  })

  it.each([401, 403, 404])(
    'evicts cached source on %i so a later 500 cannot resurrect forbidden/deleted data',
    async (evictStatus) => {
      let step: 200 | 401 | 403 | 404 | 500 = 200
      vi.stubGlobal(
        'fetch',
        vi.fn((input: RequestInfo | URL) => {
          const url = String(input)
          requested.push(url)
          if (url.endsWith('/workloads/deployments/shop/web/source')) {
            if (step === 200) {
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
                      source: { revision: { value: 'aaaaaaa1111111', from: 'provenance' } },
                      provenance: 'read',
                    },
                  ],
                }),
              )
            }
            return Promise.resolve(Response.json({ error: `status ${step}` }, { status: step }))
          }
          return new Promise<Response>(() => {})
        }),
      )

      client.setQueryData(['capabilities'], { features: { workloadSource: true } })
      client.setQueryData(['version-check', getApiBase()], {})

      await render(<Probe uid="uid-1" />)
      await vi.waitFor(() => {
        expect(element.querySelector('[data-status]')?.textContent).toBe('ready')
        expect(element.querySelector('[data-rev]')?.textContent).toBe('aaaaaaa1111111')
      })

      step = evictStatus as 401 | 403 | 404
      await act(async () => {
        await client.invalidateQueries({ queryKey: ['workload-source'] })
      })
      await vi.waitFor(() => {
        expect(element.querySelector('[data-status]')?.textContent).toBe('error')
        expect(element.querySelector('[data-error]')?.textContent).toContain(`status ${evictStatus}`)
        expect(element.querySelector('[data-rev]')).toBeNull()
      })

      step = 500
      await act(async () => {
        await client.invalidateQueries({ queryKey: ['workload-source'] })
      })
      await vi.waitFor(() => {
        expect(element.querySelector('[data-status]')?.textContent).toBe('error')
        expect(element.querySelector('[data-error]')?.textContent).toContain('status 500')
        expect(element.querySelector('[data-rev]')).toBeNull()
      })
    },
  )
})

describe('createWorkloadSourceInvalidator', () => {
  let client: QueryClient

  beforeEach(() => {
    vi.useFakeTimers()
    client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  })

  afterEach(() => {
    client.clear()
    vi.useRealTimers()
  })

  function seedSourceQuery(kind: string, namespace: string, name: string, uid = 'uid-1') {
    client.setQueryData(
      ['workload-source', getApiBase(), kind, namespace, name, uid, 'supported'],
      {
        workload: { group: 'apps', kind: 'Deployment', namespace, name },
        observedAt: '2026-11-29T00:00:00Z',
        images: [],
      },
    )
  }

  it('throttles bursts to at most once per 5s per workload (leading + trailing)', () => {
    seedSourceQuery('deployments', 'shop', 'web')
    seedSourceQuery('deployments', 'shop', 'api')
    const invalidateSpy = vi.spyOn(client, 'invalidateQueries')
    const invalidator = createWorkloadSourceInvalidator()

    // First Pod event invalidates both workloads in the namespace immediately.
    invalidator.handleEvent(client, {
      kind: 'Pod',
      group: '',
      namespace: 'shop',
      name: 'web-1',
      operation: 'update',
    })
    expect(invalidateSpy).toHaveBeenCalledTimes(2)

    // Further Pod events within the 5s window are coalesced, not immediately invalidated.
    vi.advanceTimersByTime(1_000)
    invalidator.handleEvent(client, {
      kind: 'Pod',
      group: '',
      namespace: 'shop',
      name: 'web-1',
      operation: 'update',
    })
    vi.advanceTimersByTime(2_000)
    invalidator.handleEvent(client, {
      kind: 'Pod',
      group: '',
      namespace: 'shop',
      name: 'web-2',
      operation: 'add',
    })
    expect(invalidateSpy).toHaveBeenCalledTimes(2)

    // Still inside 5s window at 4999ms.
    vi.advanceTimersByTime(1_999)
    expect(invalidateSpy).toHaveBeenCalledTimes(2)

    // At 5000ms the trailing invalidation fires once per workload.
    vi.advanceTimersByTime(1)
    expect(invalidateSpy).toHaveBeenCalledTimes(4)

    // No further events -> no more invalidations.
    vi.advanceTimersByTime(WORKLOAD_SOURCE_INVALIDATION_THROTTLE_MS * 2)
    expect(invalidateSpy).toHaveBeenCalledTimes(4)

    // Independent per-workload throttling: updating only shop/web doesn't block shop/api.
    invalidator.handleEvent(client, {
      kind: 'Deployment',
      group: 'apps',
      namespace: 'shop',
      name: 'web',
      operation: 'update',
    })
    expect(invalidateSpy).toHaveBeenCalledTimes(5)
    vi.advanceTimersByTime(1_000)
    invalidator.handleEvent(client, {
      kind: 'Deployment',
      group: 'apps',
      namespace: 'shop',
      name: 'api',
      operation: 'update',
    })
    expect(invalidateSpy).toHaveBeenCalledTimes(6)

    invalidator.reset()
  })

  it('does not invalidate workloads in unrelated namespaces or for unrelated workloads/resources', () => {
    seedSourceQuery('deployments', 'shop', 'web')
    seedSourceQuery('deployments', 'billing', 'ledger')
    const invalidateSpy = vi.spyOn(client, 'invalidateQueries')
    const invalidator = createWorkloadSourceInvalidator()

    // Pod in an unrelated namespace does not invalidate shop/web or billing/ledger.
    invalidator.handleEvent(client, {
      kind: 'Pod',
      group: '',
      namespace: 'payments',
      name: 'worker-1',
      operation: 'update',
    })
    expect(invalidateSpy).not.toHaveBeenCalled()

    // Pod in shop invalidates only shop/web, not billing/ledger.
    invalidator.handleEvent(client, {
      kind: 'Pod',
      group: '',
      namespace: 'shop',
      name: 'web-1',
      operation: 'update',
    })
    expect(invalidateSpy).toHaveBeenCalledTimes(1)
    expect(invalidateSpy).toHaveBeenCalledWith(
      {
        queryKey: ['workload-source', getApiBase(), 'deployments', 'shop', 'web'],
      },
      { cancelRefetch: false },
    )

    // A different Deployment in billing does not invalidate billing/ledger.
    invalidator.handleEvent(client, {
      kind: 'Deployment',
      group: 'apps',
      namespace: 'billing',
      name: 'invoicer',
      operation: 'update',
    })
    expect(invalidateSpy).toHaveBeenCalledTimes(1)

    // Unrelated kinds and wrong API groups do not invalidate anything.
    for (const event of [
      { kind: 'ConfigMap', group: '', namespace: 'shop', name: 'cfg', operation: 'update' as const },
      { kind: 'PodMetrics', group: 'metrics.k8s.io', namespace: 'shop', name: 'web-1', operation: 'update' as const },
      { kind: 'Application', group: 'app.k8s.io', namespace: 'argocd', name: 'web', operation: 'update' as const },
      { kind: 'Kustomization', group: 'kustomize.config.k8s.io', namespace: 'flux-system', name: 'web', operation: 'update' as const },
      { kind: 'HelmChart', group: 'helm.cattle.io', namespace: 'kube-system', name: 'traefik', operation: 'update' as const },
      { kind: 'Bucket', group: 's3.aws.upbound.io', namespace: 'shop', name: 'assets', operation: 'update' as const },
      { kind: 'ArtifactGenerator', group: 'source.toolkit.fluxcd.io', namespace: 'flux-system', name: 'gen', operation: 'update' as const },
    ]) {
      invalidator.handleEvent(client, event)
    }
    expect(invalidateSpy).toHaveBeenCalledTimes(1)

    invalidator.reset()
  })

  it('invalidates workloads when GitOps managers or Flux sources change (even across namespaces)', () => {
    seedSourceQuery('deployments', 'shop', 'web')
    const invalidateSpy = vi.spyOn(client, 'invalidateQueries')
    const invalidator = createWorkloadSourceInvalidator()

    const gitopsEvents = [
      { kind: 'Application', group: 'argoproj.io', namespace: 'argocd', name: 'shop-app', operation: 'update' as const },
      { kind: 'Kustomization', group: 'kustomize.toolkit.fluxcd.io', namespace: 'flux-system', name: 'shop', operation: 'update' as const },
      { kind: 'HelmRelease', group: 'helm.toolkit.fluxcd.io', namespace: 'flux-system', name: 'shop', operation: 'update' as const },
      { kind: 'GitRepository', group: 'source.toolkit.fluxcd.io', namespace: 'flux-system', name: 'fleet', operation: 'update' as const },
      { kind: 'OCIRepository', group: 'source.toolkit.fluxcd.io', namespace: 'flux-system', name: 'manifests', operation: 'update' as const },
      { kind: 'Bucket', group: 'source.toolkit.fluxcd.io', namespace: 'flux-system', name: 'manifests-s3', operation: 'update' as const },
      { kind: 'HelmRepository', group: 'source.toolkit.fluxcd.io', namespace: 'flux-system', name: 'charts', operation: 'update' as const },
      { kind: 'HelmChart', group: 'source.toolkit.fluxcd.io', namespace: 'flux-system', name: 'shop-chart', operation: 'update' as const },
      { kind: 'ExternalArtifact', group: 'source.toolkit.fluxcd.io', namespace: 'flux-system', name: 'ext-art', operation: 'update' as const },
      { kind: 'ArtifactGenerator', group: 'source.extensions.fluxcd.io', namespace: 'flux-system', name: 'gen', operation: 'update' as const },
    ]

    for (const [idx, event] of gitopsEvents.entries()) {
      expect(workloadSourceInvalidationScope(event)).toEqual({ scope: 'all' })
      invalidator.handleEvent(client, event)
      expect(invalidateSpy).toHaveBeenCalledTimes(idx + 1)
      vi.advanceTimersByTime(WORKLOAD_SOURCE_INVALIDATION_THROTTLE_MS)
    }

    invalidator.reset()
  })

  it('cancels pending trailing invalidations on reset (context switch / unmount)', () => {
    seedSourceQuery('deployments', 'shop', 'web')
    const invalidateSpy = vi.spyOn(client, 'invalidateQueries')
    const invalidator = createWorkloadSourceInvalidator()

    invalidator.handleEvent(client, {
      kind: 'Pod',
      group: '',
      namespace: 'shop',
      name: 'web-1',
      operation: 'update',
    })
    vi.advanceTimersByTime(1_000)
    invalidator.handleEvent(client, {
      kind: 'Pod',
      group: '',
      namespace: 'shop',
      name: 'web-2',
      operation: 'update',
    })
    expect(invalidateSpy).toHaveBeenCalledTimes(1)

    invalidator.reset()
    vi.advanceTimersByTime(WORKLOAD_SOURCE_INVALIDATION_THROTTLE_MS * 2)
    expect(invalidateSpy).toHaveBeenCalledTimes(1)
  })
})

describe('useWorkloadSources', () => {
  let element: HTMLDivElement
  let root: ReturnType<typeof createRoot>
  let client: QueryClient
  const targets = [
    { kind: 'Deployment', group: 'apps', namespace: 'staging', name: 'api' },
    { kind: 'Deployment', group: 'apps', namespace: 'prod', name: 'api' },
  ]

  beforeEach(() => {
    host.radarVersion = 'v1.20.0'
    element = document.createElement('div')
    root = createRoot(element)
    client = new QueryClient({ defaultOptions: { queries: { retry: false, retryDelay: 0 } } })
    client.setQueryData(['capabilities'], { features: { workloadSource: true } })
    client.setQueryData(['version-check', getApiBase()], {})
  })

  afterEach(async () => {
    await act(async () => root.unmount())
    client.clear()
    vi.unstubAllGlobals()
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  })

  function Probe() {
    const reads = useWorkloadSources(targets)
    return (
      <div data-reads>
        {JSON.stringify(
          reads
            ? targets.map((t) => {
                const r = reads.get(workloadSourceTargetKey(t))
                if (!r) return null
                if (r.status === 'unreadable') return `unreadable:${r.denied}`
                if (r.status === 'ready') return r.stale ? 'ready:stale' : 'ready'
                return r.status
              })
            : null,
        )}
      </div>
    )
  }

  it('reads each workload, reports a refusal as denied, and keeps out of the per-Pod invalidation keys', async () => {
    vi.stubGlobal('fetch', vi.fn((input: RequestInfo | URL) => {
      const url = String(input)
      if (url.endsWith('/workloads/deployments/staging/api/source')) {
        return Promise.resolve(Response.json({ workload: targets[0], observedAt: '2026-11-29T00:00:00Z', images: [] }))
      }
      if (url.endsWith('/workloads/deployments/prod/api/source')) {
        return Promise.resolve(Response.json({ error: 'no access to pods in namespace prod' }, { status: 403 }))
      }
      return new Promise<Response>(() => {})
    }))
    await act(async () => {
      root.render(<QueryClientProvider client={client}><Probe /></QueryClientProvider>)
    })
    await vi.waitFor(() => expect(element.querySelector('[data-reads]')?.textContent).toBe('["ready","unreadable:true"]'))
    expect(client.getQueryCache().findAll({ queryKey: ['workload-source'] })).toHaveLength(0)
    expect(client.getQueryCache().findAll({ queryKey: ['app-workload-source'] })).toHaveLength(2)
  })

  it.each([
    [401, false],
    [403, true],
    [404, false],
  ])('drops cached source data on refresh %i', async (status, expectedDenied) => {
    let phase: 'initial' | 'refresh' = 'initial'
    vi.stubGlobal('fetch', vi.fn((input: RequestInfo | URL) => {
      const url = String(input)
      if (url.endsWith('/workloads/deployments/staging/api/source')) {
        if (phase === 'refresh') {
          return Promise.resolve(Response.json({ error: `status ${status}` }, { status }))
        }
        return Promise.resolve(Response.json({ workload: targets[0], observedAt: '2026-11-29T00:00:00Z', images: [] }))
      }
      if (url.endsWith('/workloads/deployments/prod/api/source')) {
        return Promise.resolve(Response.json({ workload: targets[1], observedAt: '2026-11-29T00:00:00Z', images: [] }))
      }
      return new Promise<Response>(() => {})
    }))

    await act(async () => {
      root.render(<QueryClientProvider client={client}><Probe /></QueryClientProvider>)
    })
    await vi.waitFor(() => expect(element.querySelector('[data-reads]')?.textContent).toBe('["ready","ready"]'))

    phase = 'refresh'
    await act(async () => {
      await client.invalidateQueries({ queryKey: ['app-workload-source'] })
    })
    await vi.waitFor(() =>
      expect(element.querySelector('[data-reads]')?.textContent).toBe(`["unreadable:${expectedDenied}","ready"]`),
    )
  })

  it('keeps cached source data as stale on transient 5xx and network errors', async () => {
    let phase: 'initial' | 'refresh' = 'initial'
    vi.stubGlobal('fetch', vi.fn((input: RequestInfo | URL) => {
      const url = String(input)
      if (url.endsWith('/workloads/deployments/staging/api/source')) {
        if (phase === 'refresh') {
          return Promise.resolve(Response.json({ error: 'upstream unavailable' }, { status: 503 }))
        }
        return Promise.resolve(Response.json({ workload: targets[0], observedAt: '2026-11-29T00:00:00Z', images: [] }))
      }
      if (url.endsWith('/workloads/deployments/prod/api/source')) {
        if (phase === 'refresh') {
          return Promise.reject(new TypeError('Failed to fetch'))
        }
        return Promise.resolve(Response.json({ workload: targets[1], observedAt: '2026-11-29T00:00:00Z', images: [] }))
      }
      return new Promise<Response>(() => {})
    }))

    await act(async () => {
      root.render(<QueryClientProvider client={client}><Probe /></QueryClientProvider>)
    })
    await vi.waitFor(() => expect(element.querySelector('[data-reads]')?.textContent).toBe('["ready","ready"]'))

    phase = 'refresh'
    await act(async () => {
      await client.invalidateQueries({ queryKey: ['app-workload-source'] })
    })
    await vi.waitFor(() =>
      expect(element.querySelector('[data-reads]')?.textContent).toBe('["ready:stale","ready:stale"]'),
    )
  })

  it('evicts cached source on 403 so a later 500 cannot resurrect forbidden data (200 -> 403 -> 500)', async () => {
    let stagingStatus: 200 | 403 | 500 = 200
    vi.stubGlobal('fetch', vi.fn((input: RequestInfo | URL) => {
      const url = String(input)
      if (url.endsWith('/workloads/deployments/staging/api/source')) {
        if (stagingStatus === 200) {
          return Promise.resolve(Response.json({ workload: targets[0], observedAt: '2026-11-29T00:00:00Z', images: [] }))
        }
        return Promise.resolve(Response.json({ error: `status ${stagingStatus}` }, { status: stagingStatus }))
      }
      if (url.endsWith('/workloads/deployments/prod/api/source')) {
        return Promise.resolve(Response.json({ workload: targets[1], observedAt: '2026-11-29T00:00:00Z', images: [] }))
      }
      return new Promise<Response>(() => {})
    }))

    await act(async () => {
      root.render(<QueryClientProvider client={client}><Probe /></QueryClientProvider>)
    })
    await vi.waitFor(() => expect(element.querySelector('[data-reads]')?.textContent).toBe('["ready","ready"]'))

    stagingStatus = 403
    await act(async () => {
      await client.invalidateQueries({ queryKey: ['app-workload-source'] })
    })
    await vi.waitFor(() =>
      expect(element.querySelector('[data-reads]')?.textContent).toBe('["unreadable:true","ready"]'),
    )

    stagingStatus = 500
    await act(async () => {
      await client.invalidateQueries({ queryKey: ['app-workload-source'] })
    })
    await vi.waitFor(() =>
      expect(element.querySelector('[data-reads]')?.textContent).toBe('["unreadable:false","ready"]'),
    )
  })

  it('does not fetch while workloadSource support is unknown, and fetches once capabilities report supported', async () => {
    client.removeQueries({ queryKey: ['capabilities'] })
    const fetched: string[] = []
    vi.stubGlobal('fetch', vi.fn((input: RequestInfo | URL) => {
      const url = String(input)
      fetched.push(url)
      if (url.endsWith('/workloads/deployments/staging/api/source')) {
        return Promise.resolve(Response.json({ workload: targets[0], observedAt: '2026-11-29T00:00:00Z', images: [] }))
      }
      if (url.endsWith('/workloads/deployments/prod/api/source')) {
        return Promise.resolve(Response.json({ workload: targets[1], observedAt: '2026-11-29T00:00:00Z', images: [] }))
      }
      return new Promise<Response>(() => {})
    }))

    await act(async () => {
      root.render(<QueryClientProvider client={client}><Probe /></QueryClientProvider>)
    })
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 0))
    })
    expect(fetched.filter((u) => u.includes('/source'))).toEqual([])
    expect(element.querySelector('[data-reads]')?.textContent).toBe('null')

    await act(async () => {
      client.setQueryData(['capabilities'], { features: { workloadSource: true } })
    })
    await vi.waitFor(() =>
      expect(element.querySelector('[data-reads]')?.textContent).toBe('["ready","ready"]'),
    )
    expect(fetched.filter((u) => u.includes('/source'))).toHaveLength(2)
  })
})
