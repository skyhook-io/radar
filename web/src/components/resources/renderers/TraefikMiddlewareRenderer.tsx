import { useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import { TraefikMiddlewareRenderer as BaseTraefikMiddlewareRenderer, type TraefikMiddlewareUsers } from '@skyhook-io/k8s-ui/components/resources/renderers/TraefikMiddlewareRenderer'
import type { ResourceRef, TraefikRoutesResponse } from '@skyhook-io/k8s-ui'
import { isRadarFeatureUnsupported } from '../../../api/radarFeatures'
import { useTraefikMiddlewareUsers } from '../../../api/traefik'
import { resourceQueryOptions } from '../../../api/client'

// undefined on an older Radar or while loading (IngressRoutes still syncing
// included); null when the request failed or Radar couldn't read
// IngressRoutes at all, so an unread answer never reads as "no route".
export function middlewareUsers(query: { data?: TraefikRoutesResponse; isError: boolean; error?: unknown; support: string }): TraefikMiddlewareUsers | null | undefined {
  if (query.support === 'unsupported' || isRadarFeatureUnsupported(query.error, 'traefikRoutes')) return undefined
  if (query.isError) return null
  if (!query.data) return undefined
  const state = query.data.coverage?.ingressroutes?.state
  if (state === 'syncing') return undefined
  if (state !== 'full' && state !== 'partial') return null
  return {
    routes: query.data.routes.map((r) => ({ group: r.ref.group, namespace: r.ref.namespace, name: r.ref.name })),
    truncated: query.data.truncated,
    partial: state === 'partial',
  }
}

const GATEWAY_GROUP = 'gateway.networking.k8s.io'

/** Host wrapper: adds which IngressRoutes use the Middleware, and the Gateway
 * API routes its Related Resources name as consumers (ExtensionRef filters). */
export function TraefikMiddlewareRenderer({ data, onNavigate }: { data: any; onNavigate?: (ref: ResourceRef) => void }) {
  const namespace = data?.metadata?.namespace ?? ''
  const name = data?.metadata?.name ?? ''
  const { data: users, isError, error, support } = useTraefikMiddlewareUsers(namespace, name)
  const self = useQuery(resourceQueryOptions<any>('middlewares', namespace, name, data?.apiVersion?.split('/')[0]))
  const usedBy = useMemo(() => middlewareUsers({ data: users, isError, error, support }), [users, isError, error, support])
  // Pending or failed reads stay null, so a count never claims to be complete.
  const gatewayRoutes = useMemo(() => self.isSuccess
    ? ((self.data?.relationships?.consumers ?? []) as ResourceRef[]).filter(r => r.group === GATEWAY_GROUP)
    : null, [self.isSuccess, self.data])
  return <BaseTraefikMiddlewareRenderer data={data} onNavigate={onNavigate} usedBy={usedBy} gatewayRoutes={gatewayRoutes} />
}
