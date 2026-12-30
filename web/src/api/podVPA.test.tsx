import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { renderToStaticMarkup } from 'react-dom/server'
import { beforeEach, expect, it, vi } from 'vitest'
import { resourceQueryOptions } from './client'
import { useVPARecommendation, type VPARecommendation } from './podVPA'

const VPA_GROUP = 'autoscaling.k8s.io'
let served = true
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
