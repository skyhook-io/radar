import { Globe } from 'lucide-react'
import type { ResourceRef } from '../../../types'
import { Section, PropertyList, Property, ConditionsSection, AlertBanner, ResourceLink } from '../../ui/drawer-components'
import { Badge } from '../../ui/Badge'
import { GatewayListeners } from './GatewayListeners'

interface GatewayRendererProps {
  data: any
  onNavigate?: (ref: ResourceRef) => void
}

export function GatewayRenderer({ data, onNavigate }: GatewayRendererProps) {
  const spec = data.spec || {}
  const status = data.status || {}
  const conditions = status.conditions || []
  const listeners = spec.listeners || []
  const statusListeners = status.listeners || []
  const statusAddresses = status.addresses || []
  const specAddresses = spec.addresses || []

  const acceptedCond = conditions.find((c: any) => c.type === 'Accepted')
  const programmedCond = conditions.find((c: any) => c.type === 'Programmed')
  const isAccepted = acceptedCond?.status === 'True'
  const isNotAccepted = acceptedCond?.status === 'False'
  const isProgrammed = programmedCond?.status === 'True'
  const isNotProgrammed = programmedCond?.status === 'False'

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

      {/* Status section */}
      <Section title="Gateway" icon={Globe}>
        <PropertyList>
          <Property label="Gateway Class" value={
            spec.gatewayClassName ? <ResourceLink name={spec.gatewayClassName} kind="gatewayclasses" onNavigate={onNavigate} /> : undefined
          } />
          <Property
            label="Accepted"
            value={
              <Badge severity={isAccepted ? 'success' : isNotAccepted ? 'error' : 'neutral'}>
                {isAccepted ? 'True' : isNotAccepted ? 'False' : 'Unknown'}
              </Badge>
            }
          />
          <Property
            label="Programmed"
            value={
              <Badge severity={isProgrammed ? 'success' : isNotProgrammed ? 'error' : 'neutral'}>
                {isProgrammed ? 'True' : isNotProgrammed ? 'False' : 'Unknown'}
              </Badge>
            }
          />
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

      <GatewayListeners listeners={listeners} statusListeners={statusListeners} namespace={data.metadata?.namespace || ''} onNavigate={onNavigate} />

      {/* Conditions */}
      <ConditionsSection conditions={conditions} />
    </>
  )
}
