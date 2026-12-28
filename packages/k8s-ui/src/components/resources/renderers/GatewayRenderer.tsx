import { Globe } from 'lucide-react'
import type { GatewayRoutesSummary, ResourceRef } from '../../../types'
import { staleConditionsNote } from '../../../utils/condition-generation'
import { Section, PropertyList, Property, ConditionsSection, AlertBanner, LabelSelectorDisplay, ResourceLink } from '../../ui/drawer-components'
import { failingListeners, gatewayListenerSetsText } from '../resource-utils-gateway'
import { ConditionBadge, FailingListenersBanner, GatewayListeners, RouteStatusList, routeTargetsMissingListener } from './GatewayListeners'

interface GatewayRendererProps {
  data: any
  onNavigate?: (ref: ResourceRef) => void
  /** Direct route attachment verdicts from GET /api/gateways/{ns}/{name}/routes.
   *  Undefined when the host didn't fetch them (e.g. older Radar); the drawer
   *  then keeps the controller's attachedRoutes counts only. */
  routesSummary?: GatewayRoutesSummary
  /** Set when the route verdicts request failed. */
  routesError?: boolean
  /** Set when showing cached verdicts after a transient refresh error. */
  routesStale?: boolean
}

export function GatewayRenderer({ data, onNavigate, routesSummary, routesError, routesStale }: GatewayRendererProps) {
  const spec = data.spec || {}
  const status = data.status || {}
  const conditions = status.conditions || []
  const listeners = spec.listeners || []
  const statusAddresses = status.addresses || []
  const specAddresses = spec.addresses || []
  const listenerSetNamespaces = spec.allowedListeners?.namespaces

  const acceptedCond = conditions.find((c: any) => c.type === 'Accepted')
  const programmedCond = conditions.find((c: any) => c.type === 'Programmed')
  // The failing-listeners banner names the cause that this reason only points at.
  const listenersFailing = failingListeners(data).length > 0
  const hasOwnCause = (condition: any) => condition?.status === 'False' && !(listenersFailing && condition.reason === 'ListenersNotValid')
  const isNotAccepted = hasOwnCause(acceptedCond)
  const isNotProgrammed = hasOwnCause(programmedCond)
  const stale = staleConditionsNote([acceptedCond, programmedCond].filter(Boolean), data.metadata?.generation)

  const allRoutes = routesSummary?.routes ?? []
  const unmatchedRoutes = allRoutes.filter(r => routeTargetsMissingListener(r, listeners))
  const aggregateRoutes = allRoutes.filter(r => r.listener === undefined && !routeTargetsMissingListener(r, listeners))

  // Merge spec and status addresses for display
  const allAddresses = statusAddresses.length > 0 ? statusAddresses : specAddresses

  return (
    <>
      {/* Problem detection alerts */}
      {isNotAccepted && (
        <AlertBanner
          variant="error"
          title="Gateway Not Accepted"
          message={<>{acceptedCond.reason && <span className="font-medium">{acceptedCond.reason}: </span>}{acceptedCond.message || 'The gateway has not been accepted by the controller.'}</>}
        />
      )}

      {isNotProgrammed && (
        <AlertBanner
          variant="warning"
          title="Gateway Not Programmed"
          message={<>{programmedCond.reason && <span className="font-medium">{programmedCond.reason}: </span>}{programmedCond.message || 'The gateway configuration has not been programmed into the data plane.'}</>}
        />
      )}

      <FailingListenersBanner data={data} />

      {/* Status section */}
      <Section title="Gateway" icon={Globe}>
        <PropertyList>
          <Property label="Gateway Class" value={
            spec.gatewayClassName ? <ResourceLink name={spec.gatewayClassName} kind="gatewayclasses" onNavigate={onNavigate} /> : undefined
          } />
          <Property label="Accepted" value={<ConditionBadge condition={acceptedCond} />} />
          <Property label="Programmed" value={<ConditionBadge condition={programmedCond} />} />
          {stale && <p className="text-xs text-theme-text-tertiary">{stale}</p>}
          <Property label="ListenerSets" value={<>
            {gatewayListenerSetsText(data)}
            {listenerSetNamespaces?.from === 'Selector' && listenerSetNamespaces.selector && (
              <div className="mt-1 text-xs text-theme-text-secondary">Namespaces must match: <LabelSelectorDisplay selector={listenerSetNamespaces.selector} emptyText="(all)" inline /></div>
            )}
          </>} />
        </PropertyList>
      </Section>

      {/* Addresses section */}
      {allAddresses.length > 0 && (
        <Section title="Addresses" defaultExpanded>
          <div className="space-y-2">
            {allAddresses.map((addr: any, i: number) => (
              <div key={`${addr.type}-${addr.value}-${i}`} className="flex items-center gap-2 text-sm">
                <span className="text-theme-text-tertiary w-28 shrink-0">{addr.type || 'Unknown'}</span>
                <span className="text-theme-text-primary break-all">{addr.value}</span>
              </div>
            ))}
          </div>
        </Section>
      )}

      <GatewayListeners data={data} onNavigate={onNavigate} routesSummary={routesSummary} routesError={routesError} routesStale={routesStale} />

      {aggregateRoutes.length > 0 && (
        <Section title="Routes without a specific listener" defaultExpanded>
          <p className="text-xs text-theme-text-tertiary">These routes target the Gateway or a port without naming a listener, so their status is reported at Gateway or port scope.</p>
          <RouteStatusList statuses={aggregateRoutes} onNavigate={onNavigate} showTarget />
        </Section>
      )}

      {unmatchedRoutes.length > 0 && (
        <Section title="Routes naming a missing listener" defaultExpanded>
          <p className="text-xs text-theme-text-tertiary">These routes ask for a listener name or port this Gateway does not declare.</p>
          <RouteStatusList statuses={unmatchedRoutes} onNavigate={onNavigate} showTarget />
        </Section>
      )}

      {/* Conditions */}
      <ConditionsSection conditions={conditions} />
    </>
  )
}
