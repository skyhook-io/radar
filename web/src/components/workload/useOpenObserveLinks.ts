import { useQuery } from '@tanstack/react-query'
import { usePrometheusStatus, useRadarFeature } from '../../api/client'
import { getOpenObserveLinks, type OpenObserveWorkloadLinks } from '../../api/openobserveSetup'

const KIND_GROUPS: Record<string, string> = {
  pods: '',
  deployments: 'apps',
  replicasets: 'apps',
  statefulsets: 'apps',
  daemonsets: 'apps',
  jobs: 'batch',
  cronjobs: 'batch',
}

export function hasOpenObserveLinks(kind: string, apiVersion: string | undefined): boolean {
  if (!(kind in KIND_GROUPS) || !apiVersion) return false
  return (apiVersion.includes('/') ? apiVersion.split('/')[0] : '') === KIND_GROUPS[kind]
}

/**
 * A workload's logs and traces in OpenObserve, when local Radar reads this cluster's metrics from it.
 * `kind` is the lowercase plural of a built-in kind; callers that may hold another group's set `enabled`.
 * `isLoading` is true until it is known whether there are any.
 */
export function useOpenObserveLinks({ kind, namespace, name, enabled: wanted = true }: {
  kind: string
  namespace: string
  name: string
  enabled?: boolean
}): { links: OpenObserveWorkloadLinks | undefined; isLoading: boolean } {
  const { support, capabilitiesFailed } = useRadarFeature('openobserveLinks')
  const applies = wanted && kind in KIND_GROUPS
  const eligible = support === 'supported' && applies
  const { data: status, isLoading: statusLoading } = usePrometheusStatus(eligible)
  const source = status?.source
  const enabled = eligible && source?.kind === 'openobserve' && source.via === 'local' && !!source.matchedBy
  const { data, isError, isLoading: linksLoading } = useQuery({
    queryKey: ['openobserve-links', source?.clusterLabel?.value, kind, namespace, name],
    queryFn: ({ signal }) => getOpenObserveLinks({ kind, namespace, name }, signal),
    enabled,
    staleTime: 5 * 60_000,
    retry: false,
  })
  // Links from before a connection change would open the previous OpenObserve.
  // Radar is still finding its metrics source, as for a few seconds after it starts.
  const sourceUnsettled = eligible && !!(status?.discovering || source?.pending)
  return {
    links: enabled && !isError ? data : undefined,
    isLoading: (applies && support === 'unknown' && !capabilitiesFailed) || statusLoading || sourceUnsettled || linksLoading,
  }
}
