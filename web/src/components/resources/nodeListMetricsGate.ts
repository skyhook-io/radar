import type { TopNodes } from '../../api/client'
import type { ResourceCountsResponse } from '../../hooks/useResourceCounts'

/**
 * Whether the Nodes list loads its metrics, given the Pod count across every
 * namespace, and why not when it won't. Neither set means still loading.
 */
export function nodeListMetricsGate(
  counts: ResourceCountsResponse | undefined,
  countsFailed: boolean,
  limit: number,
): { enabled: boolean; unavailable?: string } {
  const uncounted = 'Radar could not count the Pods on this cluster, so it does not load this for the Nodes list.'
  if (!counts) return { enabled: false, unavailable: countsFailed ? uncounted : undefined }
  const pods = counts.counts.Pod
  if (pods !== undefined && !counts.unavailable?.includes('Pod')) {
    if (pods <= limit) return { enabled: true }
    return { enabled: false, unavailable: `Not loaded in this list on clusters with more than ${limit.toLocaleString()} Pods. Open a node to see its requests.` }
  }
  const reason = counts.reasons?.Pod
  if (reason === 'kind_sync_pending') return { enabled: false }
  // These can still finish loading, with any number of Pods.
  if (reason === 'kind_sync_timed_out' || reason === 'kind_sync_failed') return { enabled: false, unavailable: uncounted }
  // With Pods denied or not collected there are none to sum: the answer is
  // node usage, plus the reason the Pod figures are missing.
  if (reason || counts.forbidden?.includes('Pod')) return { enabled: true }
  return { enabled: false, unavailable: uncounted }
}

/**
 * The rows the Nodes list may show. An older Radar counts every Pod it holds
 * without saying so: more than a selected namespace, and 0 when it has none.
 */
export function nodeListRows(
  answer: TopNodes | undefined,
  counts: ResourceCountsResponse | undefined,
  namespaceSelected: boolean,
): TopNodes['nodes'] | undefined {
  if (!answer || answer.sumCoverage || (counts?.counts.Pod !== undefined && !namespaceSelected)) return answer?.nodes
  return answer.nodes.map((node) => ({ ...node, podCount: undefined }))
}
