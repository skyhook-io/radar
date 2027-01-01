import type { QueryClient } from '@tanstack/react-query'
import type { VPAInvalidator } from './podVPA'

/**
 * Refreshes what may have been read while the server was still loading some
 * kinds. The objects of a kind's first list are not announced one by one.
 */
export function refreshAfterKindsLoaded(queryClient: QueryClient, vpas: VPAInvalidator | null, apiBase: string) {
  for (const queryKey of [['dashboard'], ['topology'], ['gitops-insights'], ['gitops-tree'], ['gitops-rows-main'], ['gitops-resource-counts'], ['resource-counts'], ['workload-source']]) {
    queryClient.invalidateQueries({ queryKey })
  }
  queryClient.invalidateQueries({ queryKey: ['architecture', apiBase] }, { cancelRefetch: false })
  // VPA lists and the workloads VPAs target refresh without cancelling reads.
  vpas?.invalidate(queryClient, [{ namespace: '', name: '', structural: true }], apiBase)
  queryClient.invalidateQueries({ queryKey: ['resources'], predicate: (q) => q.queryKey[1] !== 'verticalpodautoscalers' })
  // An open page that gave up waiting for its kind.
  queryClient.invalidateQueries({ queryKey: ['resource'], predicate: (q) => q.state.status === 'error' })
}
