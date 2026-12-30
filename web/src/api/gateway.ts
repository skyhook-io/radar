import { useQuery } from '@tanstack/react-query'
import type { GatewayRoutesSummary } from '@skyhook-io/k8s-ui'
import { fetchJSON, useRadarFeature } from './client'
import { getApiBase } from './config'
import { shouldRetryRadarQuery } from './radarFeatures'

const GATEWAY_ROUTES_POLL_MS = 15_000
const GATEWAY_ROUTES_SYNCING_POLL_MS = 3_000

/** Direct route attachment verdicts for one Gateway from GET /api/gateways/{ns}/{name}/routes.
 *  Gated via FeatureCapabilities.gatewayRoutes so older Radars skip the call cleanly. */
export function useGatewayRoutes(namespace: string, name: string) {
  const { support, guard, gatedKey } = useRadarFeature('gatewayRoutes')
  const query = useQuery<GatewayRoutesSummary>({
    queryKey: ['gateway-routes', getApiBase(), namespace, name, ...gatedKey],
    queryFn: ({ signal }) => guard(() =>
      fetchJSON<GatewayRoutesSummary>(`/gateways/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}/routes`, signal),
    ),
    enabled: !!namespace && !!name && support !== 'unsupported',
    staleTime: 10_000,
    refetchInterval: (q) => ((q.state.data?.coverage?.unsyncedKinds?.length ?? 0) > 0
      ? GATEWAY_ROUTES_SYNCING_POLL_MS
      : GATEWAY_ROUTES_POLL_MS),
    refetchIntervalInBackground: false,
    retry: shouldRetryRadarQuery,
  })
  return { ...query, support }
}
