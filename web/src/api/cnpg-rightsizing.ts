import { useQuery } from '@tanstack/react-query'
import { fetchJSON, isForbiddenError, useRadarFeature, type PrometheusRightsizing } from './client'
import { getApiBase } from './config'

export function useCNPGClusterRightsizing(namespace: string, name: string, enabled: boolean) {
  const { guard, gatedKey } = useRadarFeature('cnpgRightsizing')
  return useQuery<PrometheusRightsizing>({
    queryKey: ['cnpg', 'rightsizing', namespace, name, getApiBase(), ...gatedKey],
    queryFn: ({ signal }) => guard(() =>
      fetchJSON<PrometheusRightsizing>(`/cnpg/clusters/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}/rightsizing`, signal)),
    enabled,
    retry: (count, error) => !isForbiddenError(error) && count < 1,
    staleTime: 5 * 60 * 1000,
    refetchInterval: 10 * 60 * 1000,
  })
}
