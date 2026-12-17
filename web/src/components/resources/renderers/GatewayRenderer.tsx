import { useQueries, useQuery } from '@tanstack/react-query'
import { GatewayRenderer as BaseGatewayRenderer } from '@skyhook-io/k8s-ui/components/resources/renderers/GatewayRenderer'
import { gatewayRouteStatuses } from '@skyhook-io/k8s-ui/utils/gateway-references'
import { kindToPluralWithGroup } from '../../../utils/navigation'
import { resourceQueryOptions } from '../../../api/client'
import type { ResourceRef } from '../../../types'

const GATEWAY_GROUP = 'gateway.networking.k8s.io'
const ROUTE_KINDS = new Set(['HTTPRoute', 'GRPCRoute', 'TCPRoute', 'TLSRoute', 'UDPRoute'])

interface GatewayRendererProps {
  data: any
  onNavigate?: (ref: ResourceRef) => void
}

/** Reads the routes that name this Gateway (its Related Resources) so each
 * listener shows which were accepted or rejected and why. Shares the drawer's
 * and the routes' own queries. */
export function GatewayRenderer({ data, onNavigate }: GatewayRendererProps) {
  const self = useQuery(resourceQueryOptions<any>('gateways', data.metadata?.namespace ?? '', data.metadata?.name ?? '', GATEWAY_GROUP))
  const refs = (self.data?.relationships?.backends ?? []).filter((r: ResourceRef) => ROUTE_KINDS.has(r.kind) && r.group === GATEWAY_GROUP)
  const routes = useQueries({
    queries: refs.map((r: ResourceRef) => resourceQueryOptions<any>(kindToPluralWithGroup(r.kind, GATEWAY_GROUP), r.namespace, r.name, GATEWAY_GROUP)),
    combine: results => results.every(r => !r.isPending)
      ? { resources: results.flatMap(r => r.data?.resource ? [r.data.resource] : []), failed: results.filter(r => r.isError).length }
      : undefined,
  })
  const routeStatuses = self.data && routes ? gatewayRouteStatuses(data, routes.resources) : undefined
  return <BaseGatewayRenderer data={data} onNavigate={onNavigate} routeStatuses={routeStatuses} routeReadFailures={routes?.failed} />
}
