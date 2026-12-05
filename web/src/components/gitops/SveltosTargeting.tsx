import { useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Badge, SVELTOS_CLUSTER_GROUP, SVELTOS_CONFIG_GROUP, SveltosTargetBadge, sveltosTargetReason } from '@skyhook-io/k8s-ui'
import { isSveltosPaused } from '@skyhook-io/k8s-ui/components/gitops/sveltos'
import type { explainSveltosTargeting, SveltosSet } from '@skyhook-io/k8s-ui/components/gitops/sveltos-why'
import {
  fetchResourceList, isForbiddenError, isKindSyncFailed, isNotFoundError, isStillLoadingError, isUnretryableReadError, useResources,
} from '../../api/client'
import { getApiBase } from '../../api/config'
import { createListRefetchInterval } from '../../api/resourceLists'

export function useSveltosProfileList<T>(kind: string, namespaces: string[], enabled: boolean) {
  const refetchInterval = useMemo(() => createListRefetchInterval(120_000), [])
  return useQuery({
    queryKey: ['resources', kind, 'sveltos-targeting', namespaces, getApiBase()],
    queryFn: ({ signal }) => fetchResourceList<T>(kind, { group: SVELTOS_CONFIG_GROUP, namespaces, summary: true, signal }),
    enabled,
    retry: (count, error) => isStillLoadingError(error) ||
      (!isKindSyncFailed(error) && !isNotFoundError(error) && !isForbiddenError(error) && !isUnretryableReadError(error) && count < 2),
    retryDelay: (count, error) => isStillLoadingError(error) ? 2000 : Math.min(1000 * 2 ** count, 30_000),
    refetchInterval,
  })
}

export function useSveltosSets(namespace: string | undefined, enabled: boolean) {
  const query = useResources<SveltosSet>(namespace === undefined ? 'clustersets' : 'sets', namespace, SVELTOS_CLUSTER_GROUP, {
    enabled, cacheScope: getApiBase(),
  })
  return {
    sets: query.isError ? undefined : query.data,
    setCoverage: query.isError ? undefined : query.coverage,
    isLoading: query.isLoading,
  }
}

type Explanation = ReturnType<typeof explainSveltosTargeting>

export function SveltosTargetingEvidence({ explanation }: { explanation: Explanation }) {
  const { verdict, checks, recorded, disagreement, delivery, profilePaused, clusterPaused, disconnected } = explanation
  const deliveryReason = delivery && sveltosTargetReason(delivery)
  return (
    <div className="space-y-2 text-xs text-theme-text-secondary">
      <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
        <span>Radar’s evaluation <Badge severity="neutral">{verdict === 'match' ? 'Matches' : verdict === 'no-match' ? 'Doesn’t match' : 'Can’t tell'}</Badge></span>
        <span>Sveltos’ status <Badge severity="neutral">
          {recorded === 'match' ? 'Target recorded' : recorded === 'not-evaluated' ? 'Targets not evaluated' : 'No target recorded'}
        </Badge></span>
      </div>
      {disagreement && <p>
        {profilePaused ? 'The recorded status differs. A paused profile keeps its last recorded targets.'
          : verdict === 'match' ? 'Sveltos hasn’t recorded this match yet. It may need to re-evaluate the profile.'
          : 'Sveltos’ last recorded evaluation differs. It can also add targets for dependent profiles.'}
      </p>}
      <ul className="space-y-1">
        {checks.map(({ result, text }, index) => (
          <li key={index} className="flex items-baseline gap-2">
            <Badge severity="neutral" size="sm">{result === 'match' ? 'Yes' : result === 'no-match' ? 'No' : 'Unknown'}</Badge>
            <span className="break-words">{text}</span>
          </li>
        ))}
      </ul>
      {recorded === 'match' && (
        <div className="flex flex-wrap items-baseline gap-2">
          <span>Delivery</span>
          {delivery ? <SveltosTargetBadge state={delivery.state} /> : <Badge severity="neutral">Unknown</Badge>}
          {deliveryReason && <span className="min-w-0 break-words">{deliveryReason}</span>}
        </div>
      )}
      {profilePaused && <p>Profile reconciliation is paused.</p>}
      {!profilePaused && delivery?.summary && isSveltosPaused(delivery.summary) && <p>ClusterSummary reconciliation is paused.</p>}
      {recorded === 'match' && clusterPaused && <p>Cluster reconciliation is paused.</p>}
      {recorded === 'match' && disconnected && <p>Sveltos reports the cluster as not connected.</p>}
    </div>
  )
}
