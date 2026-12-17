import type { ResourceRef } from '../types'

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
 * `listener` is the parentRef's sectionName; undefined means the route asks
 * for every listener that admits it. */
export interface GatewayRouteStatus {
  route: ResourceRef
  listener?: string
  state: 'accepted' | 'rejected' | 'unresolved' | 'unreported'
  reason?: string
  message?: string
}

/** How each route attaches to gateway, one entry per parentRef that names it.
 * A Gateway records only a count per listener; which routes were accepted or
 * rejected, and why, lives in each route's status.parents. A parentRef with no
 * status entry is one the controller hasn't reported on. */
export function gatewayRouteStatuses(gateway: any, routes: any[]): GatewayRouteStatus[] {
  const gwNamespace = gateway?.metadata?.namespace ?? ''
  const gwName = gateway?.metadata?.name
  const out: GatewayRouteStatus[] = []
  for (const route of routes) {
    const routeNamespace = route?.metadata?.namespace ?? ''
    const namesGateway = (ref: any) => {
      if (!ref?.name) return false
      const r = gatewayParentResourceRef(ref, routeNamespace)
      return r.kind === 'Gateway' && r.group === GATEWAY_API_GROUP && r.namespace === gwNamespace && r.name === gwName
    }
    const sameParent = (a: any, b: any) =>
      (a.namespace ?? routeNamespace) === (b.namespace ?? routeNamespace) && a.name === b.name &&
      (a.sectionName ?? '') === (b.sectionName ?? '') && (a.port ?? '') === (b.port ?? '')
    const statusParents: any[] = (route?.status?.parents ?? []).filter((p: any) => namesGateway(p?.parentRef))
    const specRefs: any[] = route?.spec?.parentRefs ?? []
    const refs = specRefs.length > 0 ? specRefs.filter(namesGateway) : statusParents.map(p => p.parentRef)
    for (const ref of refs) {
      const conditions: any[] = statusParents.find(p => sameParent(p.parentRef, ref))?.conditions ?? []
      const accepted = conditions.find(c => c.type === 'Accepted')
      const resolved = conditions.find(c => c.type === 'ResolvedRefs')
      const failing = accepted?.status === 'False' ? accepted : resolved?.status === 'False' ? resolved : undefined
      out.push({
        route: { kind: route.kind, group: GATEWAY_API_GROUP, namespace: routeNamespace, name: route.metadata?.name },
        listener: ref.sectionName,
        state: !accepted ? 'unreported' : failing === accepted ? 'rejected' : failing ? 'unresolved' : accepted.status === 'True' ? 'accepted' : 'unreported',
        reason: failing?.reason,
        message: failing?.message,
      })
    }
  }
  return out
}
