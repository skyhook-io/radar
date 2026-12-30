// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { renderToStaticMarkup } from 'react-dom/server'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { resourceQueryOptions } from './client'
import { useVPARecommendation, useWorkloadVPAs, type VPARecommendation } from './podVPA'

const VPA_GROUP = 'autoscaling.k8s.io'
let served = true
vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
vi.mock('./apiResources', () => ({
  useAPIResources: () => ({ data: served ? [{ group: 'autoscaling.k8s.io', kind: 'VerticalPodAutoscaler' }] : [] }),
}))

const ref = (name: string, kind = 'VerticalPodAutoscaler', group = VPA_GROUP) => ({ kind, group, namespace: 'shop', name })

function read(scalers: ReturnType<typeof ref>[]) {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } })
  client.setQueryData(resourceQueryOptions('deployments', 'shop', 'web', 'apps').queryKey, { resource: {}, relationships: { scalers } })
  for (const name of ['web-vpa', 'other-vpa']) {
    client.setQueryData(resourceQueryOptions('verticalpodautoscalers', 'shop', name, VPA_GROUP).queryKey, {
      resource: {
        spec: { updatePolicy: { updateMode: 'Off' } },
        status: { recommendation: { containerRecommendations: [{ containerName: 'app', target: { cpu: '23m', memory: '262144k' } }] } },
      },
    })
  }
  let result: VPARecommendation | undefined
  const Probe = () => {
    result = useVPARecommendation({ kind: 'Deployment', group: 'apps', namespace: 'shop', name: 'web' })
    return null
  }
  renderToStaticMarkup(<QueryClientProvider client={client}><Probe /></QueryClientProvider>)
  return result
}

beforeEach(() => { served = true })

it('reads the target and update mode of the one VPA on the workload', () => {
  expect(read([ref('web-hpa', 'HorizontalPodAutoscaler', 'autoscaling'), ref('web-vpa')])).toEqual({
    vpa: ref('web-vpa'),
    targets: { app: { cpu: '23m', memory: '262144k' } },
    updateMode: 'Off',
  })
})

it('shows none when several VPAs target the workload', () => {
  expect(read([ref('web-vpa'), ref('other-vpa')])).toBeUndefined()
})

it('reads nothing on a cluster that does not serve VPAs', () => {
  served = false
  expect(read([ref('web-vpa')])).toBeUndefined()
})

describe('useWorkloadVPAs', () => {
  const vpa = (namespace: string, name: string, target: object) => ({
    metadata: { namespace, name },
    spec: { targetRef: { kind: 'Deployment', name: 'web', ...target }, updatePolicy: { updateMode: 'Off' } },
    status: { recommendation: { containerRecommendations: [{ containerName: 'app', target: { cpu: '23m' } }] } },
  })
  const all = { status: 'complete', scope: { type: 'all_namespaces' }, gaps: [] }
  const lookup = (items: object[], coverage: object = all) => {
    const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } })
    client.setQueryData(['resources', 'verticalpodautoscalers', VPA_GROUP, undefined], { items, coverage })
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
    expect(lookup(items, { status: 'complete', scope, narrowedBy: ['namespace_collection'], gaps: [] })!(web('blog'))).toBe('unknown')
  })

  it('does not claim there is no VPA on a Radar that reports no coverage', () => {
    const find = lookup([vpa('shop', 'a', {})], { status: 'unknown' })!
    expect(find(web('blog'))).toBe('unknown')
    expect(find(web('shop'))).toMatchObject({ vpa: { name: 'a' } })
  })

  it('has no lookup without VPAs, or on a cluster that does not serve them', () => {
    expect(lookup([])).toBeUndefined()
    served = false
    expect(lookup([vpa('shop', 'a', {})])).toBeUndefined()
  })

  it.each([
    ['the scope of the scan', true, true, ['/resources/verticalpodautoscalers?namespaces=blog%2Cshop&group=autoscaling.k8s.io']],
    ['nothing before a scan', true, false, []],
    ['nothing on a cluster without VPAs', false, true, []],
  ])('reads %s', async (_, isServed, enabled, expected) => {
    served = isServed
    const fetched = vi.fn<typeof fetch>(async () => new Response(JSON.stringify({ items: [vpa('shop', 'a', {})], coverage: all })))
    vi.stubGlobal('fetch', fetched)
    const root = createRoot(document.createElement('div'))
    let find: ReturnType<typeof useWorkloadVPAs>
    const Probe = () => { find = useWorkloadVPAs(['shop', 'blog'], enabled); return null }
    await act(async () => root.render(<QueryClientProvider client={new QueryClient()}><Probe /></QueryClientProvider>))
    if (expected.length) await vi.waitFor(() => expect(find).toBeDefined())
    expect(fetched.mock.calls.map(([url]) => String(url).replace(/^.*\/api/, '').replace(/&maxItems=\d+/, ''))).toEqual(expected)
    await act(async () => root.unmount())
    vi.stubGlobal('fetch', undefined)
  })

  it('keeps the last list when a later read fails', () => {
    const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity, retryOnMount: false } } })
    const key = ['resources', 'verticalpodautoscalers', VPA_GROUP, undefined]
    client.setQueryData(key, { items: [vpa('shop', 'a', {})], coverage: all })
    client.getQueryCache().find({ queryKey: key })!.setState({ status: 'error', error: new Error('unreachable') })
    let result: ReturnType<typeof useWorkloadVPAs>
    const Probe = () => { result = useWorkloadVPAs([], true); return null }
    renderToStaticMarkup(<QueryClientProvider client={client}><Probe /></QueryClientProvider>)
    expect(result!(web('shop'))).toMatchObject({ vpa: { name: 'a' } })
  })
})
