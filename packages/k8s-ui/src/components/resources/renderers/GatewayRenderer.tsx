import { Globe } from 'lucide-react'
import type { ResourceRef } from '../../../types'
import { staleConditionsNote } from '../../../utils/condition-generation'
import { Section, PropertyList, Property, ConditionsSection, AlertBanner, LabelSelectorDisplay, ResourceLink } from '../../ui/drawer-components'
import { failingListeners, gatewayListenerSetsText } from '../resource-utils-gateway'
import { ConditionBadge, FailingListenersBanner, GatewayListeners } from './GatewayListeners'

interface GatewayRendererProps {
  data: any
  onNavigate?: (ref: ResourceRef) => void
}

export function GatewayRenderer({ data, onNavigate }: GatewayRendererProps) {
  const spec = data.spec || {}
  const status = data.status || {}
  const conditions = status.conditions || []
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

      <GatewayListeners data={data} onNavigate={onNavigate} />

      {/* Conditions */}
      <ConditionsSection conditions={conditions} />
    </>
  )
}
