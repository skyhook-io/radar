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

/** A workload's logs and traces in OpenObserve, when local Radar reads this cluster's metrics from it. */
export function useOpenObserveLinks({ kind, apiVersion, namespace, name }: {
  kind: string
  apiVersion: string | undefined
  namespace: string
  name: string
}): OpenObserveWorkloadLinks | undefined {
  const { support } = useRadarFeature('openobserveLinks')
  const eligible = support === 'supported' && hasOpenObserveLinks(kind, apiVersion)
  const { data: status } = usePrometheusStatus(eligible)
  const source = status?.source
  const enabled = eligible && source?.kind === 'openobserve' && source.via === 'local' && !!source.matchedBy
  const { data, isError } = useQuery({
    queryKey: ['openobserve-links', source?.clusterLabel?.value, kind, namespace, name],
    queryFn: ({ signal }) => getOpenObserveLinks({ kind, namespace, name }, signal),
    enabled,
    staleTime: 5 * 60_000,
    retry: false,
  })
  // Links from before a connection change would open the previous OpenObserve.
  return enabled && !isError ? data : undefined
}
