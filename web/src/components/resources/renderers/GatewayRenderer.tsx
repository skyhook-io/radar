import { GatewayRenderer as BaseGatewayRenderer } from '@skyhook-io/k8s-ui/components/resources/renderers/GatewayRenderer'
import { isForbiddenError, isNotFoundError } from '../../../api/client'
import { useGatewayRoutes } from '../../../api/gateway'
import { isRadarFeatureUnsupported } from '../../../api/radarFeatures'
import type { ResourceRef } from '../../../types'

interface GatewayRendererProps {
  data: any
  onNavigate?: (ref: ResourceRef) => void
}

/** Reads ranked direct route attachment verdicts for this Gateway via the
 *  dedicated drawer endpoint, falling back cleanly to controller counts on
 *  older Radars that do not advertise gatewayRoutes. */
export function GatewayRenderer({ data, onNavigate }: GatewayRendererProps) {
  const namespace = data.metadata?.namespace ?? ''
  const name = data.metadata?.name ?? ''
  const { data: routesSummary, isError, error, support } = useGatewayRoutes(namespace, name)
  const unsupported = support === 'unsupported' || isRadarFeatureUnsupported(error, 'gatewayRoutes')
  // Never keep displaying cached routes once access is revoked or the Gateway is gone.
  const accessLost = !unsupported && isError && (isForbiddenError(error) || isNotFoundError(error))
  const retainedSummary = unsupported || accessLost ? undefined : routesSummary
  const routesStale = Boolean(!unsupported && !accessLost && isError && retainedSummary)
  return (
    <BaseGatewayRenderer
      data={data}
      onNavigate={onNavigate}
      routesSummary={retainedSummary}
      routesError={!unsupported && isError}
      routesStale={routesStale}
    />
  )
}
