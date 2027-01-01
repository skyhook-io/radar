// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { QueryClient, QueryClientProvider, useQuery } from '@tanstack/react-query'
import { renderToStaticMarkup } from 'react-dom/server'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { resetNavigationMap } from '@skyhook-io/k8s-ui/utils/navigation'
import { ApiError, resourceQueryOptions } from './client'
import { getApiBase, setApiBase } from './config'
import {
  createVPAInvalidator,
  isVPADetailQueryMatch,
  isVPAListQueryMatch,
  isVPAOwnerQueryInNamespace,
  useVPARecommendation,
  useWorkloadVPAs,
  type VPARecommendation,
} from './podVPA'
import type { ResourceRef } from '../types'

const VPA_GROUP = 'autoscaling.k8s.io'
const VPA_API_RESOURCE = [{ group: VPA_GROUP, version: 'v1', kind: 'VerticalPodAutoscaler', name: 'verticalpodautoscalers', namespaced: true, isCrd: true, verbs: ['get', 'list', 'watch'] }]
let originalApiBase = '/api'
let root: Root | null = null

const discoveryKey = (base = getApiBase()) => (base === '/api' ? ['api-resources'] : ['api-resources', base])

async function waitUntil(check: () => void) {
  let lastError: unknown
  for (let i = 0; i < 40; i++) {
    await act(async () => {
      await new Promise((r) => setTimeout(r, i === 0 ? 0 : 5))
    })
    try {
      check()
      return
    } catch (err) {
      lastError = err
    }
  }
  throw lastError
}

const ref = (name: string, kind = 'VerticalPodAutoscaler', group = VPA_GROUP) => ({ kind, group, namespace: 'shop', name })

function vpaResource(targetRef: { apiVersion?: string; kind: string; name: string }, cpu = '23m', memory = '262144k') {
  return {
    metadata: { namespace: 'shop' },
    spec: { targetRef, updatePolicy: { updateMode: 'Off' } },
    status: { recommendation: { containerRecommendations: [{ containerName: 'app', target: { cpu, memory } }] } },
  }
}

async function mountProbe(client: QueryClient, workload: ResourceRef, extra?: () => void) {
  if (root) {
    await act(async () => root!.unmount())
    root = null
    document.body.replaceChildren()
  }
  let latest: VPARecommendation | undefined
  const Probe = () => {
    latest = useVPARecommendation(workload)
    extra?.()
    return null
  }
  const host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
  await act(async () => {
    root!.render(<QueryClientProvider client={client}><Probe /></QueryClientProvider>)
  })
  return {
    get value() { return latest },
    rerender: async () => {
      await act(async () => {
        root!.render(<QueryClientProvider client={client}><Probe /></QueryClientProvider>)
      })
    },
  }
}

async function read(
  scalers: ReturnType<typeof ref>[],
  options?: {
    workload?: ResourceRef
    ownerPlural?: string
    targetRef?: { apiVersion?: string; kind: string; name: string }
    ownerError?: boolean
    vpaError?: boolean
  },
) {
  const workload = options?.workload ?? { kind: 'Deployment', group: 'apps', namespace: 'shop', name: 'web' }
  const ownerPlural = options?.ownerPlural ?? 'deployments'
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity, retry: false } } })
  const apiBase = getApiBase()
  client.setQueryData(discoveryKey(apiBase), VPA_API_RESOURCE)
  const ownerKey = resourceQueryOptions(ownerPlural, workload.namespace, workload.name, workload.group, { cacheScope: apiBase }).queryKey
  client.setQueryData(ownerKey, { resource: {}, relationships: { scalers } })
  if (options?.ownerError) {
    client.getQueryCache().find({ queryKey: ownerKey })?.setState({ status: 'error', error: new Error('403') })
  }
  const targetRef = options?.targetRef ?? { apiVersion: 'apps/v1', kind: 'Deployment', name: 'web' }
  for (const name of ['web-vpa', 'other-vpa']) {
    const vpaKey = resourceQueryOptions('verticalpodautoscalers', 'shop', name, VPA_GROUP, { cacheScope: apiBase }).queryKey
    client.setQueryData(vpaKey, { resource: vpaResource(targetRef) })
    if (options?.vpaError) {
      client.getQueryCache().find({ queryKey: vpaKey })?.setState({ status: 'error', error: new Error('404') })
    }
  }
  const probe = await mountProbe(client, workload)
  return probe.value
}

beforeEach(() => {
  Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
  originalApiBase = getApiBase()
})

afterEach(async () => {
  if (root) {
    await act(async () => root!.unmount())
    root = null
  }
  document.body.replaceChildren()
  setApiBase(originalApiBase)
  resetNavigationMap()
  vi.restoreAllMocks()
  Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: false })
})

it('reads the target and update mode of the one VPA on the workload', async () => {
  expect(await read([ref('web-hpa', 'HorizontalPodAutoscaler', 'autoscaling'), ref('web-vpa')])).toEqual({
    vpa: ref('web-vpa'),
    targets: { app: { cpu: '23m', memory: '262144k' } },
    updateMode: 'Off',
  })
})

it('shows none when several VPAs target the workload', async () => {
  expect(await read([ref('web-vpa'), ref('other-vpa')])).toBeUndefined()
})

it('issues no resource requests on a cluster that does not serve VPAs', async () => {
  const fetchSpy = vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
    const url = String(input)
    if (url.endsWith('/api-resources')) return Response.json([])
    return new Response('unexpected', { status: 500 })
  })
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity, retry: false } } })
  const probe = await mountProbe(client, { kind: 'Deployment', group: 'apps', namespace: 'shop', name: 'web' })
  await waitUntil(() => {
    expect(fetchSpy).toHaveBeenCalledTimes(1)
  })
  expect(probe.value).toBeUndefined()
  expect(fetchSpy.mock.calls.map(([url]) => String(url))).toEqual(['/api/api-resources'])
})

it('drops a VPA whose targetRef moved to another workload', async () => {
  expect(await read([ref('web-vpa')], { targetRef: { apiVersion: 'apps/v1', kind: 'Deployment', name: 'api' } })).toBeUndefined()
})

it('matches groupless built-ins and CNPG Clusters, and rejects cross-group collisions', async () => {
  expect(await read([ref('web-vpa')], {
    workload: { kind: 'Deployment', namespace: 'shop', name: 'web' },
    targetRef: { apiVersion: 'apps/v1', kind: 'Deployment', name: 'web' },
  })).toBeDefined()
  expect(await read([ref('web-vpa')], {
    workload: { kind: 'Cluster', group: 'postgresql.cnpg.io', namespace: 'shop', name: 'db' },
    ownerPlural: 'clusters',
    targetRef: { apiVersion: 'postgresql.cnpg.io/v1', kind: 'Cluster', name: 'db' },
  })).toBeDefined()
  expect(await read([ref('web-vpa')], {
    workload: { kind: 'Cluster', group: 'postgresql.cnpg.io', namespace: 'shop', name: 'db' },
    ownerPlural: 'clusters',
    targetRef: { apiVersion: 'cluster.x-k8s.io/v1beta1', kind: 'Cluster', name: 'db' },
  })).toBeUndefined()
})

it('does not show stale cached data after a failed owner or VPA refetch', async () => {
  expect(await read([ref('web-vpa')], { ownerError: true })).toBeUndefined()
  expect(await read([ref('web-vpa')], { vpaError: true })).toBeUndefined()
})

it('isolates discovery and cluster-pinned resource reads even with a second cacheScope observer', async () => {
  const workload: ResourceRef = { kind: 'Deployment', group: 'apps', namespace: 'shop', name: 'web' }
  const requested: string[] = []
  vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
    const url = String(input)
    requested.push(url)
    if (url === '/c/no-vpa/api/api-resources') return Response.json([])
    if (url === '/c/cluster-a/api/api-resources' || url === '/c/cluster-b/api/api-resources') return Response.json(VPA_API_RESOURCE)
    if (url.startsWith('/c/cluster-a/api/resources/deployments/shop/web')) {
      return Response.json({ resource: {}, relationships: { scalers: [ref('web-vpa')] } })
    }
    if (url.startsWith('/c/cluster-a/api/resources/verticalpodautoscalers/shop/web-vpa')) {
      return Response.json({ resource: vpaResource({ apiVersion: 'apps/v1', kind: 'Deployment', name: 'web' }, '25m') })
    }
    if (url.startsWith('/c/cluster-b/api/resources/deployments/shop/web')) {
      return Response.json({ resource: {}, relationships: { scalers: [ref('web-vpa')] } })
    }
    if (url.startsWith('/c/cluster-b/api/resources/verticalpodautoscalers/shop/web-vpa')) {
      return Response.json({ resource: vpaResource({ apiVersion: 'apps/v1', kind: 'Deployment', name: 'web' }, '400m') })
    }
    return new Response('not found', { status: 404 })
  })
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity, retry: false } } })

  setApiBase('/c/no-vpa/api')
  // Second observer mirrors useGitOpsWriteGuard sharing the same cacheScope key.
  const probe = await mountProbe(client, workload, () => {
    const base = getApiBase()
    useQuery(resourceQueryOptions('deployments', 'shop', 'web', 'apps', { enabled: base !== '/c/no-vpa/api', cacheScope: base }))
  })
  await waitUntil(() => {
    expect(requested).toEqual(['/c/no-vpa/api/api-resources'])
  })
  expect(probe.value).toBeUndefined()

  setApiBase('/c/cluster-a/api')
  await probe.rerender()
  await waitUntil(() => {
    expect(probe.value?.targets.app.cpu).toBe('25m')
  })

  setApiBase('/c/cluster-b/api')
  await probe.rerender()
  await waitUntil(() => {
    expect(probe.value?.targets.app.cpu).toBe('400m')
  })

  const beforeRefetch = requested.length
  const ownerKeyA = resourceQueryOptions('deployments', 'shop', 'web', 'apps', { cacheScope: '/c/cluster-a/api' }).queryKey
  const vpaKeyA = resourceQueryOptions('verticalpodautoscalers', 'shop', 'web-vpa', VPA_GROUP, { cacheScope: '/c/cluster-a/api' }).queryKey
  await act(async () => {
    await client.refetchQueries({ queryKey: ownerKeyA })
    await client.refetchQueries({ queryKey: vpaKeyA })
  })
  const refetchUrls = requested.slice(beforeRefetch)
  expect(refetchUrls.length).toBe(2)
  expect(refetchUrls.every((u) => u.startsWith('/c/cluster-a/api/resources/'))).toBe(true)

  setApiBase('/c/cluster-a/api')
  await probe.rerender()
  expect(probe.value?.targets.app.cpu).toBe('25m')

  setApiBase('/c/no-vpa/api')
  await probe.rerender()
  expect(probe.value).toBeUndefined()
  expect(requested.filter((u) => u.startsWith('/c/no-vpa/api/resources/'))).toEqual([])
})

it('refreshes workload scalers through 0 -> 1 -> 2 -> 1 -> 0 without blocking on deleted VPA retries', async () => {
  let scalers: ResourceRef[] = []
  let stallDeletedVPA = false
  let resolveStalledVPA: ((r: Response) => void) | undefined
  vi.spyOn(globalThis, 'fetch').mockImplementation((input) => {
    const url = String(input)
    if (url.endsWith('/api-resources')) return Promise.resolve(Response.json(VPA_API_RESOURCE))
    if (url.includes('/resources/deployments/shop/web')) {
      return Promise.resolve(Response.json({ resource: {}, relationships: { scalers } }))
    }
    if (url.includes('/resources/verticalpodautoscalers/shop/web-vpa')) {
      if (stallDeletedVPA) {
        return new Promise<Response>((resolve) => { resolveStalledVPA = resolve })
      }
      return Promise.resolve(Response.json({ resource: vpaResource({ apiVersion: 'apps/v1', kind: 'Deployment', name: 'web' }) }))
    }
    return Promise.resolve(new Response('not found', { status: 404 }))
  })
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity, retry: false } } })
  const invalidator = createVPAInvalidator()
  const workload: ResourceRef = { kind: 'Deployment', group: 'apps', namespace: 'shop', name: 'web' }
  const probe = await mountProbe(client, workload)
  await waitUntil(() => {
    expect(client.getQueryState(resourceQueryOptions('deployments', 'shop', 'web', 'apps', { cacheScope: getApiBase() }).queryKey)?.status).toBe('success')
  })
  expect(probe.value).toBeUndefined()

  scalers = [ref('web-vpa')]
  await act(async () => {
    invalidator.invalidate(client, [{ namespace: 'shop', name: 'web-vpa', structural: true }], getApiBase())
  })
  await waitUntil(() => {
    expect(probe.value?.vpa.name).toBe('web-vpa')
  })

  scalers = [ref('web-vpa'), ref('other-vpa')]
  await act(async () => {
    invalidator.invalidate(client, [{ namespace: 'shop', name: 'other-vpa', structural: true }], getApiBase())
  })
  await waitUntil(() => {
    expect(probe.value).toBeUndefined()
  })

  scalers = [ref('web-vpa')]
  await act(async () => {
    invalidator.invalidate(client, [{ namespace: 'shop', name: 'other-vpa', structural: true }], getApiBase())
  })
  await waitUntil(() => {
    expect(probe.value?.vpa.name).toBe('web-vpa')
  })

  // 1 -> 0 deletion: owner refreshes immediately even while the deleted VPA's detail read is stalled.
  scalers = []
  stallDeletedVPA = true
  await act(async () => {
    invalidator.invalidate(client, [{ namespace: 'shop', name: 'web-vpa', structural: true }], getApiBase())
  })
  await waitUntil(() => {
    expect(probe.value).toBeUndefined()
  })
  resolveStalledVPA?.(new Response('not found', { status: 404 }))
})

it('schedules a trailing refetch when VPA add arrives during an initial owner or list fetch without cancelling imperative reads or 404 rechecks', async () => {
  let ownerCalls = 0
  let listCalls = 0
  let recreatedCalls = 0
  let resolveFirstOwner!: (response: Response) => void
  let resolveFirstList!: (response: Response) => void
  let resolveRecreatedRecheck!: (response: Response) => void
  let resolveImperative!: (response: Response) => void

  vi.spyOn(globalThis, 'fetch').mockImplementation((input) => {
    const url = String(input)
    if (url.endsWith('/api-resources')) return Promise.resolve(Response.json(VPA_API_RESOURCE))
    if (url.includes('/resources/deployments/shop/web')) {
      ownerCalls++
      if (ownerCalls === 1) return new Promise<Response>((resolve) => { resolveFirstOwner = resolve })
      return Promise.resolve(Response.json({ resource: {}, relationships: { scalers: [ref('web-vpa')] } }))
    }
    if (url.includes('/resources/deployments/shop/imperative')) {
      return new Promise<Response>((resolve) => { resolveImperative = resolve })
    }
    if (url.includes('/resources/deployments/shop/recreated')) {
      recreatedCalls++
      if (recreatedCalls === 1) return Promise.resolve(new Response(JSON.stringify({ error: 'not found' }), { status: 404, headers: { 'Content-Type': 'application/json' } }))
      if (recreatedCalls === 2) return new Promise<Response>((resolve) => { resolveRecreatedRecheck = resolve })
      return Promise.resolve(Response.json({ resource: { metadata: { name: 'recreated' } } }))
    }
    if (url.includes('/resources/verticalpodautoscalers/shop/web-vpa')) {
      return Promise.resolve(Response.json({ resource: vpaResource({ apiVersion: 'apps/v1', kind: 'Deployment', name: 'web' }) }))
    }
    return Promise.resolve(new Response('not found', { status: 404 }))
  })

  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity, retry: false } } })
  const invalidator = createVPAInvalidator()
  const workload: ResourceRef = { kind: 'Deployment', group: 'apps', namespace: 'shop', name: 'web' }
  const recreatedKey = resourceQueryOptions('deployments', 'shop', 'recreated', 'apps').queryKey
  const listKey = ['resources', 'verticalpodautoscalers', VPA_GROUP, ['shop']] as const

  let latestList: string[] = []
  let recreatedStatus = 'pending'
  const probe = await mountProbe(client, workload, () => {
    const listQuery = useQuery<string[]>({
      queryKey: listKey,
      queryFn: () => {
        listCalls++
        if (listCalls === 1) return new Promise<string[]>((resolve) => { resolveFirstList = (r) => r.json().then(resolve) })
        return Promise.resolve(['web-vpa'])
      },
    })
    latestList = listQuery.data ?? []
    const recreated = useQuery({ ...resourceQueryOptions('deployments', 'shop', 'recreated', 'apps'), retry: false })
    recreatedStatus = recreated.status
  })

  // Wait for the missing Deployment query to land in 404, and for initial owner/list fetches to be in flight.
  await waitUntil(() => {
    expect(ownerCalls).toBe(1)
    expect(listCalls).toBe(1)
    expect(recreatedStatus).toBe('error')
  })

  // Start the 404 Deployment recheck AND an imperative fetchQuery (like WorkloadView / OwnedResources).
  const recheckPromise = client.refetchQueries({ queryKey: recreatedKey, exact: true })
  const imperativePromise = client.fetchQuery(resourceQueryOptions('deployments', 'shop', 'imperative', 'apps'))

  await waitUntil(() => {
    expect(recreatedCalls).toBe(2)
    expect(resolveRecreatedRecheck).toBeTypeOf('function')
    expect(resolveImperative).toBeTypeOf('function')
  })
  expect(probe.value).toBeUndefined()

  // VPA add arrives while initial owner read, initial VPA list read, 404 recheck, and imperative fetchQuery are all in flight.
  await act(async () => {
    invalidator.invalidate(client, [{ namespace: 'shop', name: 'web-vpa', structural: true }], getApiBase())
  })

  // Settle all in-flight pre-event reads: imperative & 404 recheck must succeed (never cancelled),
  // and owner + VPA list must automatically run their trailing refetch.
  await act(async () => {
    resolveFirstOwner(Response.json({ resource: {}, relationships: { scalers: [] } }))
    resolveFirstList(Response.json([]))
    resolveRecreatedRecheck(Response.json({ resource: { metadata: { name: 'recreated' } } }))
    resolveImperative(Response.json({ resource: { metadata: { name: 'imperative' } } }))
    await recheckPromise
  })

  const imperativeResult = await imperativePromise
  expect((imperativeResult.resource as { metadata?: { name?: string } }).metadata?.name).toBe('imperative')

  await waitUntil(() => {
    expect(probe.value?.vpa.name).toBe('web-vpa')
    expect(latestList).toEqual(['web-vpa'])
    expect(recreatedStatus).toBe('success')
  })
  expect(ownerCalls).toBe(2)
  expect(listCalls).toBe(2)
})

it('suppresses pending trailing refetches after reset', async () => {
  let ownerCalls = 0
  let resolveFirstOwner!: (response: Response) => void
  vi.spyOn(globalThis, 'fetch').mockImplementation((input) => {
    const url = String(input)
    if (url.endsWith('/api-resources')) return Promise.resolve(Response.json(VPA_API_RESOURCE))
    if (url.includes('/resources/deployments/shop/web')) {
      ownerCalls++
      if (ownerCalls === 1) return new Promise<Response>((resolve) => { resolveFirstOwner = resolve })
      return Promise.resolve(Response.json({ resource: {}, relationships: { scalers: [ref('web-vpa')] } }))
    }
    return Promise.resolve(new Response('not found', { status: 404 }))
  })
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity, retry: false } } })
  const invalidator = createVPAInvalidator()
  await mountProbe(client, { kind: 'Deployment', group: 'apps', namespace: 'shop', name: 'web' })
  await waitUntil(() => {
    expect(ownerCalls).toBe(1)
  })
  await act(async () => {
    invalidator.invalidate(client, [{ namespace: 'shop', name: 'web-vpa', structural: true }], getApiBase())
    invalidator.reset()
    resolveFirstOwner(Response.json({ resource: {}, relationships: { scalers: [] } }))
    await new Promise((r) => setTimeout(r, 10))
  })
  expect(ownerCalls).toBe(1)
})

it('limits VPA owner, detail, and list invalidation by kind, namespace, group, and cluster, and honors reset', async () => {
  const ok = (queryKey: readonly unknown[]) => ({ queryKey, state: { error: null } })
  expect(isVPAOwnerQueryInNamespace(ok(['resource', 'deployments', 'shop', 'web', 'apps', '/c/a/api']), 'shop', '/c/a/api')).toBe(true)
  expect(isVPAOwnerQueryInNamespace(ok(['resource', 'deployments', 'shop', 'web', undefined]), 'shop', '/c/a/api')).toBe(true)
  expect(isVPAOwnerQueryInNamespace(ok(['resource', 'deployments', 'shop', 'web', 'example.com', '/c/a/api']), 'shop', '/c/a/api')).toBe(false)
  expect(isVPAOwnerQueryInNamespace(ok(['resource', 'rollouts', 'shop', 'web', 'argoproj.io', '/c/a/api']), 'shop', '/c/a/api')).toBe(true)
  expect(isVPAOwnerQueryInNamespace(ok(['resource', 'rollouts', 'shop', 'web', 'example.com', '/c/a/api']), 'shop', '/c/a/api')).toBe(false)
  expect(isVPAOwnerQueryInNamespace(ok(['resource', 'rollouts', 'shop', 'web', undefined, '/c/a/api']), 'shop', '/c/a/api')).toBe(false)
  expect(isVPAOwnerQueryInNamespace(ok(['resource', 'clusters', 'shop', 'db', 'postgresql.cnpg.io', '/c/a/api']), 'shop', '/c/a/api')).toBe(true)
  expect(isVPAOwnerQueryInNamespace(ok(['resource', 'clusters', 'shop', 'db', 'cluster.x-k8s.io', '/c/a/api']), 'shop', '/c/a/api')).toBe(false)
  expect(isVPAOwnerQueryInNamespace(ok(['resource', 'clusters', 'shop', 'db', undefined, '/c/a/api']), 'shop', '/c/a/api')).toBe(false)
  expect(isVPAOwnerQueryInNamespace(ok(['resource', 'pods', 'shop', 'web-0', undefined, '/c/a/api']), 'shop', '/c/a/api')).toBe(false)
  expect(isVPAOwnerQueryInNamespace(ok(['resource', 'verticalpodautoscalers', 'shop', 'web-vpa', VPA_GROUP, '/c/a/api']), 'shop', '/c/a/api')).toBe(false)
  expect(isVPAOwnerQueryInNamespace(ok(['resource', 'deployments', 'other', 'web', 'apps', '/c/a/api']), 'shop', '/c/a/api')).toBe(false)
  expect(isVPAOwnerQueryInNamespace(ok(['resource', 'deployments', 'shop', 'web', 'apps', '/c/b/api']), 'shop', '/c/a/api')).toBe(false)
  expect(isVPAOwnerQueryInNamespace(ok(['resource', 'deployments', 'shop', 'web', undefined, 'availability']), 'shop', '/c/a/api')).toBe(false)
  expect(isVPAOwnerQueryInNamespace({ queryKey: ['resource', 'deployments', 'shop', 'web', 'apps'], state: { error: new ApiError('not found', 404) } }, 'shop', '/c/a/api')).toBe(false)

  const named = new Set(['shop/web-vpa'])
  expect(isVPADetailQueryMatch(ok(['resource', 'verticalpodautoscalers', 'shop', 'web-vpa', VPA_GROUP, '/c/a/api']), named, '/c/a/api')).toBe(true)
  expect(isVPADetailQueryMatch({ queryKey: ['resource', 'verticalpodautoscalers', 'shop', 'web-vpa', VPA_GROUP, '/c/a/api'], state: { error: new ApiError('not found', 404) } }, named, '/c/a/api')).toBe(true)
  expect(isVPADetailQueryMatch(ok(['resource', 'verticalpodautoscalers', 'shop', 'other-vpa', VPA_GROUP, '/c/a/api']), named, '/c/a/api')).toBe(false)
  expect(isVPADetailQueryMatch(ok(['resource', 'verticalpodautoscalers', 'other', 'web-vpa', VPA_GROUP, '/c/a/api']), named, '/c/a/api')).toBe(false)
  expect(isVPADetailQueryMatch(ok(['resource', 'verticalpodautoscalers', 'shop', 'web-vpa', VPA_GROUP, '/c/b/api']), named, '/c/a/api')).toBe(false)
  expect(isVPADetailQueryMatch(ok(['resource', 'verticalpodautoscalers', 'shop', 'web-vpa', 'example.com', '/c/a/api']), named, '/c/a/api')).toBe(false)
  expect(isVPADetailQueryMatch(ok(['resource', 'verticalpodautoscalers', 'shop', 'web-vpa', VPA_GROUP, 'availability']), named, '/c/a/api')).toBe(false)
  // Foreign-group event only matches its own explicit group.
  expect(isVPADetailQueryMatch(ok(['resource', 'verticalpodautoscalers', 'shop', 'web-vpa', 'example.com', '/c/a/api']), named, '/c/a/api', 'example.com')).toBe(true)
  expect(isVPADetailQueryMatch(ok(['resource', 'verticalpodautoscalers', 'shop', 'web-vpa', VPA_GROUP, '/c/a/api']), named, '/c/a/api', 'example.com')).toBe(false)

  const namespaces = new Set(['shop'])
  expect(isVPAListQueryMatch({ queryKey: ['resources', 'verticalpodautoscalers', VPA_GROUP, undefined] }, namespaces, '/c/a/api')).toBe(true)
  expect(isVPAListQueryMatch({ queryKey: ['resources', 'verticalpodautoscalers', VPA_GROUP, []] }, namespaces, '/c/a/api')).toBe(true)
  expect(isVPAListQueryMatch({ queryKey: ['resources', 'verticalpodautoscalers', VPA_GROUP, ['other', 'shop']] }, namespaces, '/c/a/api')).toBe(true)
  expect(isVPAListQueryMatch({ queryKey: ['resources', 'verticalpodautoscalers', VPA_GROUP, ['other']] }, namespaces, '/c/a/api')).toBe(false)
  expect(isVPAListQueryMatch({ queryKey: ['resources', 'verticalpodautoscalers', VPA_GROUP, 'shop'] }, namespaces, '/c/a/api')).toBe(true)
  expect(isVPAListQueryMatch({ queryKey: ['resources', 'verticalpodautoscalers', VPA_GROUP, 'other,shop', 'summary'] }, namespaces, '/c/a/api')).toBe(true)
  expect(isVPAListQueryMatch({ queryKey: ['resources', 'verticalpodautoscalers', VPA_GROUP, 'other'] }, namespaces, '/c/a/api')).toBe(false)
  expect(isVPAListQueryMatch({ queryKey: ['resources', 'verticalpodautoscalers', VPA_GROUP, 'shop', '/c/b/api'] }, namespaces, '/c/a/api')).toBe(false)
  expect(isVPAListQueryMatch({ queryKey: ['resources', 'verticalpodautoscalers', 'example.com', ['shop']] }, namespaces, '/c/a/api')).toBe(false)

  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity, retry: false } } })
  const invalidator = createVPAInvalidator()
  const realDetailA = ['resource', 'verticalpodautoscalers', 'shop', 'web-vpa', VPA_GROUP, '/c/a/api']
  const foreignDetailA = ['resource', 'verticalpodautoscalers', 'shop', 'web-vpa', 'example.com', '/c/a/api']
  const realOwnerA = ['resource', 'deployments', 'shop', 'web', 'apps', '/c/a/api']
  const realListA = ['resources', 'verticalpodautoscalers', VPA_GROUP, ['shop'], '/c/a/api']
  const foreignListA = ['resources', 'verticalpodautoscalers', 'example.com', ['shop'], '/c/a/api']
  const realListB = ['resources', 'verticalpodautoscalers', VPA_GROUP, ['shop'], '/c/b/api']
  for (const key of [realDetailA, foreignDetailA, realOwnerA, realListA, foreignListA, realListB]) {
    client.setQueryData(key, {})
  }
  // Foreign-group VPA event must not invalidate autoscaling.k8s.io details, lists, or workload owners.
  invalidator.invalidate(client, [{ group: 'example.com', namespace: 'shop', name: 'web-vpa', structural: true }], '/c/a/api')
  expect(client.getQueryState(foreignDetailA)?.isInvalidated).toBe(true)
  expect(client.getQueryState(foreignListA)?.isInvalidated).toBe(true)
  expect(client.getQueryState(realDetailA)?.isInvalidated).toBe(false)
  expect(client.getQueryState(realListA)?.isInvalidated).toBe(false)
  expect(client.getQueryState(realOwnerA)?.isInvalidated).toBe(false)
  expect(client.getQueryState(realListB)?.isInvalidated).toBe(false)

  // Real VPA list update scoped to cluster A leaves cluster B untouched.
  invalidator.invalidateLists(client, new Map([[VPA_GROUP, namespaces]]), '/c/a/api')
  expect(client.getQueryState(realListA)?.isInvalidated).toBe(true)
  expect(client.getQueryState(realListB)?.isInvalidated).toBe(false)
})

it('refreshes only the originating cluster discovery when a VPA event arrives after or during initial discovery lacking VPA', async () => {
  let discoveryCalls = 0
  let resolveFirstDiscovery!: (response: Response) => void
  vi.spyOn(globalThis, 'fetch').mockImplementation((input) => {
    const url = String(input)
    if (url === '/api/api-resources') {
      discoveryCalls++
      if (discoveryCalls === 1) return new Promise<Response>((resolve) => { resolveFirstDiscovery = resolve })
      return Promise.resolve(Response.json(VPA_API_RESOURCE))
    }
    if (url.includes('/resources/deployments/shop/web')) {
      return Promise.resolve(Response.json({ resource: {}, relationships: { scalers: [ref('web-vpa')] } }))
    }
    if (url.includes('/resources/verticalpodautoscalers/shop/web-vpa')) {
      return Promise.resolve(Response.json({ resource: vpaResource({ apiVersion: 'apps/v1', kind: 'Deployment', name: 'web' }) }))
    }
    return Promise.resolve(new Response('not found', { status: 404 }))
  })
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity, retry: false } } })
  const otherClusterDiscovery = ['api-resources', '/c/cluster-b/api']
  client.setQueryData(otherClusterDiscovery, [])
  const invalidator = createVPAInvalidator()
  const probe = await mountProbe(client, { kind: 'Deployment', group: 'apps', namespace: 'shop', name: 'web' })
  await waitUntil(() => {
    expect(discoveryCalls).toBe(1)
    expect(resolveFirstDiscovery).toBeTypeOf('function')
  })

  // VPA add arrives while default-base (/api) initial discovery is still in flight.
  await act(async () => {
    invalidator.invalidate(client, [{ namespace: 'shop', name: 'web-vpa', structural: true }], '/api')
    resolveFirstDiscovery(Response.json([]))
  })
  await waitUntil(() => {
    expect(probe.value?.vpa.name).toBe('web-vpa')
  })
  expect(discoveryCalls).toBe(2)
  // Exact-key discovery refresh for '/api' must not invalidate another cluster's discovery entry.
  expect(client.getQueryState(otherClusterDiscovery)?.isInvalidated).toBe(false)
})

it('keeps a query stale if unmounted mid-trailing-refetch so remounting within staleTime refetches post-event data', async () => {
  let ownerCalls = 0
  let resolveFirst!: (response: Response) => void
  let resolveSecond!: (response: Response) => void
  vi.spyOn(globalThis, 'fetch').mockImplementation((input, init) => {
    const url = String(input)
    if (url.endsWith('/api-resources')) return Promise.resolve(Response.json(VPA_API_RESOURCE))
    if (url.includes('/resources/deployments/shop/web')) {
      ownerCalls++
      if (ownerCalls === 1) return new Promise<Response>((resolve) => { resolveFirst = resolve })
      if (ownerCalls === 2) {
        return new Promise<Response>((resolve, reject) => {
          resolveSecond = resolve
          init?.signal?.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')))
        })
      }
      return Promise.resolve(Response.json({ resource: {}, relationships: { scalers: [ref('web-vpa')] } }))
    }
    if (url.includes('/resources/verticalpodautoscalers/shop/web-vpa')) {
      return Promise.resolve(Response.json({ resource: vpaResource({ apiVersion: 'apps/v1', kind: 'Deployment', name: 'web' }) }))
    }
    return Promise.resolve(new Response('not found', { status: 404 }))
  })

  const client = new QueryClient({ defaultOptions: { queries: { staleTime: 60_000, retry: false } } })
  const invalidator = createVPAInvalidator()
  const workload: ResourceRef = { kind: 'Deployment', group: 'apps', namespace: 'shop', name: 'web' }
  const ownerKey = resourceQueryOptions('deployments', 'shop', 'web', 'apps', { cacheScope: getApiBase() }).queryKey

  await mountProbe(client, workload)
  await waitUntil(() => {
    expect(ownerCalls).toBe(1)
  })

  // VPA add arrives during initial fetch; initial fetch settles with pre-event data and starts trailing fetch #2.
  await act(async () => {
    invalidator.invalidate(client, [{ namespace: 'shop', name: 'web-vpa', structural: true }], getApiBase())
    resolveFirst(Response.json({ resource: {}, relationships: { scalers: [] } }))
  })
  await waitUntil(() => {
    expect(ownerCalls).toBe(2)
    expect(resolveSecond).toBeTypeOf('function')
  })

  // Unmount mid-trailing-refetch (aborts fetch #2): cached pre-event data must stay marked invalidated.
  await act(async () => root!.unmount())
  root = null
  document.body.replaceChildren()
  await waitUntil(() => {
    expect(client.getQueryState(ownerKey)?.fetchStatus).toBe('idle')
  })
  expect(client.getQueryState(ownerKey)?.isInvalidated).toBe(true)

  // Remounting within staleTime fetches fresh post-event data (#3) instead of serving stale pre-event data.
  const remounted = await mountProbe(client, workload)
  await waitUntil(() => {
    expect(remounted.value?.vpa.name).toBe('web-vpa')
  })
  expect(ownerCalls).toBe(3)
})

it('reuses WorkloadView relationships without issuing a duplicate workload GET', async () => {
  let scalers: ResourceRef[] = []
  let ownerCalls = 0
  vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
    const url = String(input)
    if (url.endsWith('/api-resources')) return Response.json(VPA_API_RESOURCE)
    if (url.includes('/resources/deployments/shop/web')) {
      ownerCalls++
      return Response.json({ resource: {}, relationships: { scalers } })
    }
    if (url.includes('/resources/verticalpodautoscalers/shop/web-vpa')) {
      return Response.json({ resource: vpaResource({ apiVersion: 'apps/v1', kind: 'Deployment', name: 'web' }) })
    }
    return new Response('not found', { status: 404 })
  })
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity, retry: false } } })
  const invalidator = createVPAInvalidator()
  const workload: ResourceRef = { kind: 'Deployment', group: 'apps', namespace: 'shop', name: 'web' }

  let latest: VPARecommendation | undefined
  const ViewWithRightsizing = () => {
    const viewQuery = useQuery(resourceQueryOptions<unknown>('deployments', 'shop', 'web', 'apps'))
    const knownRelationships = viewQuery.isError || (viewQuery.isLoading && !viewQuery.data)
      ? null
      : (viewQuery.data?.relationships ?? {})
    latest = useVPARecommendation(workload, knownRelationships)
    return null
  }
  const host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
  await act(async () => {
    root!.render(<QueryClientProvider client={client}><ViewWithRightsizing /></QueryClientProvider>)
  })
  await waitUntil(() => {
    expect(ownerCalls).toBe(1)
  })
  expect(latest).toBeUndefined()

  scalers = [ref('web-vpa')]
  await act(async () => {
    invalidator.invalidate(client, [{ namespace: 'shop', name: 'web-vpa', structural: true }], getApiBase())
  })
  await waitUntil(() => {
    expect(latest?.vpa.name).toBe('web-vpa')
  })
  // One GET for initial load + one GET for VPA invalidation (never doubled by a separate scoped owner query).
  expect(ownerCalls).toBe(2)
})

it('issues no VPA GET when knownRelationships is passed but workload is undefined or VPA is not served', async () => {
  const fetchSpy = vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
    const url = String(input)
    if (url.endsWith('/api-resources')) return Response.json([])
    return new Response('unexpected', { status: 500 })
  })
  const known = { scalers: [ref('web-vpa')] }

  // Case 1: cluster serves VPAs, but caller disabled lookup (workload === undefined).
  const client1 = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity, retry: false } } })
  client1.setQueryData(discoveryKey(), VPA_API_RESOURCE)
  let latest1: VPARecommendation | undefined
  const Probe1 = () => {
    latest1 = useVPARecommendation(undefined, known)
    return null
  }
  const host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
  await act(async () => {
    root!.render(<QueryClientProvider client={client1}><Probe1 /></QueryClientProvider>)
  })
  await act(async () => {
    await new Promise((r) => setTimeout(r, 10))
  })
  expect(latest1).toBeUndefined()
  expect(fetchSpy).not.toHaveBeenCalled()

  // Case 2: workload is set, but cluster discovery lacks VerticalPodAutoscaler.
  const client2 = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity, retry: false } } })
  let latest2: VPARecommendation | undefined
  const Probe2 = () => {
    latest2 = useVPARecommendation({ kind: 'Deployment', group: 'apps', namespace: 'shop', name: 'web' }, known)
    return null
  }
  await act(async () => {
    root!.render(<QueryClientProvider client={client2}><Probe2 /></QueryClientProvider>)
  })
  await waitUntil(() => {
    expect(fetchSpy).toHaveBeenCalledTimes(1)
  })
  expect(latest2).toBeUndefined()
  expect(fetchSpy.mock.calls.map(([url]) => String(url))).toEqual(['/api/api-resources'])
})

describe('useWorkloadVPAs', () => {
  const vpa = (namespace: string, name: string, target: object) => ({
    metadata: { namespace, name },
    spec: { targetRef: { kind: 'Deployment', name: 'web', ...target }, updatePolicy: { updateMode: 'Off' } },
    status: { recommendation: { containerRecommendations: [{ containerName: 'app', target: { cpu: '23m' } }] } },
  })
  const all = { status: 'complete', scope: { type: 'all_namespaces' }, gaps: [] }
  const listKey = () => ['resources', 'verticalpodautoscalers', VPA_GROUP, undefined, getApiBase()]
  const lookup = (items: object[], coverage: object = all, apiResources: object[] = VPA_API_RESOURCE) => {
    const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } })
    client.setQueryData(discoveryKey(), apiResources)
    client.setQueryData(listKey(), { items, coverage })
    let result: ReturnType<typeof useWorkloadVPAs>
    const Probe = () => { result = useWorkloadVPAs([], true); return null }
    renderToStaticMarkup(<QueryClientProvider client={client}><Probe /></QueryClientProvider>)
    return result
  }
  const web = (namespace: string, kind = 'Deployment') => ({ kind, namespace, name: 'web' })

  it('finds the VPA by namespace, kind and name, with or without an apiVersion', () => {
    const find = lookup([vpa('shop', 'a', { apiVersion: 'apps/v1' }), vpa('blog', 'b', {}), vpa('shop', 'c', { apiVersion: 'argoproj.io/v1alpha1', kind: 'Rollout' })])!
    expect(find(web('shop'))).toEqual({ vpa: ref('a'), targets: { app: { cpu: '23m' } }, updateMode: 'Off' })
    expect(find(web('blog'))).toMatchObject({ vpa: { name: 'b' } })
    expect(find(web('shop', 'StatefulSet'))).toBeUndefined()
    expect(find(web('other'))).toBeUndefined()
  })

  it('does not match a custom kind that shares a built-in name', () => {
    expect(lookup([vpa('shop', 'a', { apiVersion: 'apps.example.com/v1' })])!(web('shop'))).toBeUndefined()
  })

  it('picks none of several VPAs on one workload', () => {
    expect(lookup([vpa('shop', 'a', {}), vpa('shop', 'b', {})])!(web('shop'))).toBe('several')
  })

  it.each([
    ['partial', { status: 'partial', scope: { type: 'all_namespaces' }, read: { type: 'namespaces', namespaces: { count: 1, names: ['shop'] } }, gaps: [{ code: 'user_forbidden' }] }],
    ['narrowed by collection', { status: 'complete', scope: { type: 'namespaces', namespaces: { count: 1, names: ['shop'] } }, narrowedBy: ['namespace_collection'], gaps: [] }],
  ])('tells an unread namespace from one without a VPA when the read is %s', (_, coverage) => {
    const find = lookup([vpa('shop', 'a', {})], coverage)!
    expect(find(web('blog'))).toBe('unknown')
    expect(find(web('shop', 'DaemonSet'))).toBeUndefined()
  })

  it('takes a complete read of more namespaces than it names as covering all of them', () => {
    const scope = { type: 'namespaces', namespaces: { count: 65 } }
    const items = [vpa('shop', 'a', {})]
    expect(lookup(items, { status: 'complete', scope, gaps: [] })!(web('blog'))).toBeUndefined()
    expect(lookup(items, { status: 'complete', scope, narrowedBy: ['user_access'], gaps: [] })!(web('blog'))).toBeUndefined()
    expect(lookup(items, { status: 'complete', scope, narrowedBy: ['namespace_collection'], gaps: [] })!(web('blog'))).toBe('unknown')
  })

  it('does not claim there is no VPA on a Radar that reports no coverage', () => {
    const find = lookup([vpa('shop', 'a', {})], { status: 'unknown' })!
    expect(find(web('blog'))).toBe('unknown')
    expect(find(web('shop'))).toMatchObject({ vpa: { name: 'a' } })
  })

  it('has no lookup without VPAs, or on a cluster that does not serve them', () => {
    expect(lookup([])).toBeUndefined()
    expect(lookup([vpa('shop', 'a', {})], all, [])).toBeUndefined()
  })

  it.each([
    ['the scope of the scan', true, true, ['/resources/verticalpodautoscalers?namespaces=blog%2Cshop&group=autoscaling.k8s.io']],
    ['nothing before a scan', true, false, []],
    ['nothing on a cluster without VPAs', false, true, []],
  ])('reads %s', async (_, isServed, enabled, expected) => {
    const fetched = vi.spyOn(globalThis, 'fetch').mockImplementation(async () => Response.json({ items: [vpa('shop', 'a', {})], coverage: all }))
    const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } })
    client.setQueryData(discoveryKey(), isServed ? VPA_API_RESOURCE : [])
    root = createRoot(document.createElement('div'))
    let find: ReturnType<typeof useWorkloadVPAs>
    const Probe = () => { find = useWorkloadVPAs(['shop', 'blog'], enabled); return null }
    await act(async () => root!.render(<QueryClientProvider client={client}><Probe /></QueryClientProvider>))
    if (expected.length) await waitUntil(() => expect(find).toBeDefined())
    expect(fetched.mock.calls.map(([url]) => String(url).replace(/^.*\/api/, '').replace(/&maxItems=\d+/, ''))).toEqual(expected)
  })

  it("refetches a cluster's list from that cluster after the host moved on", async () => {
    const first = getApiBase()
    const fetched = vi.spyOn(globalThis, 'fetch').mockImplementation(async () => Response.json({ items: [vpa('shop', 'a', {})], coverage: all }))
    const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } })
    client.setQueryData(discoveryKey(), VPA_API_RESOURCE)
    root = createRoot(document.createElement('div'))
    const Probe = () => { useWorkloadVPAs([], true); return null }
    await act(async () => root!.render(<QueryClientProvider client={client}><Probe /></QueryClientProvider>))
    await waitUntil(() => expect(client.getQueryData(listKey())).toBeDefined())
    const key = listKey()
    fetched.mockClear()
    try {
      setApiBase('/c/other/api')
      await act(async () => { await client.refetchQueries({ queryKey: key, exact: true }) })
      expect(fetched.mock.calls.map(([url]) => String(url).split('/resources/')[0])).toEqual([first])
    } finally {
      setApiBase(first)
    }
  })

  it('keeps the last list when a later read fails', () => {
    const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity, retryOnMount: false } } })
    client.setQueryData(discoveryKey(), VPA_API_RESOURCE)
    const key = listKey()
    client.setQueryData(key, { items: [vpa('shop', 'a', {})], coverage: all })
    client.getQueryCache().find({ queryKey: key })!.setState({ status: 'error', error: new Error('unreachable') })
    let result: ReturnType<typeof useWorkloadVPAs>
    const Probe = () => { result = useWorkloadVPAs([], true); return null }
    renderToStaticMarkup(<QueryClientProvider client={client}><Probe /></QueryClientProvider>)
    expect(result!(web('shop'))).toMatchObject({ vpa: { name: 'a' } })
  })
})
