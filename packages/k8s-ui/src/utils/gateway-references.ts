import type { ResourceRef } from '../types'
import { routeParentVerdicts, type RouteParentState } from '../components/resources/resource-utils'

/** Gateway references name namespaced objects. Unlike ObjectReference, their
 * namespace defaults to the referring Route and their group/kind have defaults.
 */
interface GatewayObjectReference {
  name: string
  group?: string
  kind?: string
  namespace?: string
}

export function gatewayBackendResourceRef(ref: GatewayObjectReference, routeNamespace: string): ResourceRef {
  return {
    kind: ref.kind ?? 'Service',
    group: ref.group ?? '',
    namespace: ref.namespace ?? routeNamespace,
    name: ref.name,
  }
}

export function gatewayParentResourceRef(ref: GatewayObjectReference, routeNamespace: string): ResourceRef {
  return {
    kind: ref.kind ?? 'Gateway',
    group: ref.group ?? 'gateway.networking.k8s.io',
    namespace: ref.namespace ?? routeNamespace,
    name: ref.name,
  }
}

const GATEWAY_API_GROUP = 'gateway.networking.k8s.io'

/** One route's attachment to a Gateway, as the route's own status reports it.
 * `listener` and `port` come from the parentRef; with neither, the route asks
 * for every listener that admits it. */
export interface GatewayRouteStatus {
  route: ResourceRef
  listener?: string
  port?: number
  state: RouteParentState
  reason?: string
  message?: string
}

/** How each route attaches to gateway, one entry per parentRef that names it.
 * A Gateway records only a count per listener; which routes were accepted or
 * rejected, and why, lives in each route's status.parents. */
export function gatewayRouteStatuses(gateway: any, routes: any[]): GatewayRouteStatus[] {
  const gwNamespace = gateway?.metadata?.namespace ?? ''
  const gwName = gateway?.metadata?.name
  const out: GatewayRouteStatus[] = []
  for (const route of routes) {
    const routeNamespace = route?.metadata?.namespace ?? ''
    for (const v of routeParentVerdicts(route)) {
      if (!v.ref?.name) continue
      const r = gatewayParentResourceRef(v.ref, routeNamespace)
      if (r.kind !== 'Gateway' || r.group !== GATEWAY_API_GROUP || r.namespace !== gwNamespace || r.name !== gwName) continue
      out.push({
        route: { kind: route.kind, group: GATEWAY_API_GROUP, namespace: routeNamespace, name: route.metadata?.name },
        listener: v.ref.sectionName || undefined,
        port: v.ref.port != null ? Number(v.ref.port) : undefined,
        state: v.state,
        reason: v.reason,
        message: v.message,
      })
    }
  }
  return out
}
