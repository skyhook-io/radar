import { useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import type { ExternalResourceLink } from '@skyhook-io/k8s-ui'
import { usePrometheusStatus, useRadarFeature } from '../../api/client'
import { getOpenObserveLinks } from '../../api/openobserveSetup'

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
}): ExternalResourceLink[] | undefined {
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
  return useMemo(() => {
    // Links from before a connection change would open the previous OpenObserve.
    if (!enabled || isError || !data) return undefined
    const links: ExternalResourceLink[] = []
    if (data.logs) links.push({ label: 'OpenObserve logs', href: data.logs, description: 'Logs from the last hour, in OpenObserve' })
    if (data.traces) links.push({ label: 'OpenObserve traces', href: data.traces, description: 'Traces from the last hour, in OpenObserve' })
    return links
  }, [data, enabled, isError])
}
