import type { ResourceRef } from '../types'

export const GATEWAY_API_GROUP = 'gateway.networking.k8s.io'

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
    group: ref.group ?? GATEWAY_API_GROUP,
    namespace: ref.namespace ?? routeNamespace,
    name: ref.name,
  }
}

/** Traefik also accepts `core` for the core group, which no API server serves under that name. */
const referencedGroup = (group: string | undefined) => (!group || group === 'core' ? '' : group)

/** A listener's certificateRefs entry: a core Secret unless it says otherwise. */
export function gatewayCertificateResourceRef(ref: GatewayObjectReference, namespace: string): ResourceRef {
  return {
    kind: ref.kind ?? 'Secret',
    group: referencedGroup(ref.group),
    namespace: ref.namespace ?? namespace,
    name: ref.name,
  }
}

/** A reference that can only name an object in the referring object's own
 * namespace (policy targets, CA certificates, ReferenceGrant targets), or
 * undefined when it doesn't name one. */
export function gatewayLocalResourceRef(ref: Partial<GatewayObjectReference> | undefined, namespace: string): ResourceRef | undefined {
  if (!ref?.kind || !ref.name) return undefined
  const clusterScoped = ref.kind === 'ClusterTrustBundle' && ref.group === 'certificates.k8s.io'
  return { kind: ref.kind, group: referencedGroup(ref.group), namespace: clusterScoped ? '' : namespace, name: ref.name }
}
