import { QueryClient } from '@tanstack/react-query'
import { expect, it } from 'vitest'
import { refreshAfterKindsLoaded } from './loadedKinds'
import { createVPAInvalidator } from './podVPA'

it('refreshes what could have been read before a kind loaded, and no healthy page', async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const vpa = 'autoscaling.k8s.io'
  const keys = {
    gitopsRows: ['gitops-rows-main', ['shop'], 3],
    gitopsCounts: ['gitops-resource-counts'],
    workloadSource: ['workload-source', '/api', 'deployments', 'shop', 'web'],
    applicationList: ['resources', 'applications', 'argoproj.io', ['shop']],
    vpaList: ['resources', 'verticalpodautoscalers', vpa, ['shop']],
    vpaTarget: ['resource', 'deployments', 'shop', 'web', 'apps'],
    otherPage: ['resource', 'services', 'shop', 'web', ''],
  }
  for (const key of Object.values(keys)) client.setQueryData(key, {})
  const failed = ['resource', 'verticalpodautoscalers', 'shop', 'web', vpa]
  await client.prefetchQuery({ queryKey: failed, queryFn: () => Promise.reject(new Error('still loading')) })

  refreshAfterKindsLoaded(client, createVPAInvalidator(), '/api')

  const stale = Object.entries(keys).filter(([, key]) => client.getQueryState(key)?.isInvalidated).map(([name]) => name)
  expect(stale).toEqual(['gitopsRows', 'gitopsCounts', 'workloadSource', 'applicationList', 'vpaList', 'vpaTarget'])
  expect(client.getQueryState(failed)?.isInvalidated).toBe(true)
})
