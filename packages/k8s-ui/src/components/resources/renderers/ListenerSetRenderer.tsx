import type { ReactNode } from 'react'
import { Globe } from 'lucide-react'
import type { ResourceRef } from '../../../types'
import { staleConditionsNote } from '../../../utils/condition-generation'
import { Badge } from '../../ui/Badge'
import { AlertBanner, ConditionsSection, Property, PropertyList, Section } from '../../ui/drawer-components'
import { failingListeners, getListenerSetStatus, listenerProblems, listenerSetGatewayRef, problemLine } from '../resource-utils-gateway'
import { GatewayListeners, NamespacedRefBadge } from './GatewayListeners'

interface ListenerSetRendererProps {
  data: any
  onNavigate?: (ref: ResourceRef) => void
}

const MAX_LISTED_FAILURES = 5

function ConditionBadge({ condition }: { condition: any }) {
  const status = condition?.status === 'True' || condition?.status === 'False' ? condition.status : 'Unknown'
  return <Badge severity={status === 'True' ? 'success' : status === 'False' ? 'error' : 'neutral'}>{status}</Badge>
}

const failureLine = (listener: any) => <><span className="font-medium">{listener.name}</span>: {listenerProblems(listener).map(problemLine).join('; ')}</>

export function ListenerSetRenderer({ data, onNavigate }: ListenerSetRendererProps) {
  const namespace = data.metadata?.namespace || ''
  const listeners = data.spec?.listeners || []
  const conditions = data.status?.conditions || []
  const accepted = conditions.find((c: any) => c.type === 'Accepted')
  const programmed = conditions.find((c: any) => c.type === 'Programmed')
  const status = getListenerSetStatus(data)
  const failing = failingListeners(data)
  const gateway = listenerSetGatewayRef(data)
  const stale = staleConditionsNote([accepted, programmed].filter(Boolean), data.metadata?.generation)
  const reported = (condition: any, fallback: string): ReactNode => (
    <>
      {condition.reason && <span className="font-medium">{condition.reason}: </span>}{condition.message || fallback}
      {stale && <span className="block mt-1">{stale}</span>}
    </>
  )

  return (
    <>
      {status.level === 'unhealthy' ? (
        <AlertBanner variant="error" title="ListenerSet Not Accepted" message={reported(accepted, 'The controller has not accepted this ListenerSet.')}>
          {accepted.reason === 'NotAllowed' && (
            <p className="mt-1 text-xs text-theme-text-secondary">
              Check the Gateway's <code>spec.allowedListeners</code>: by default a Gateway accepts no ListenerSets.
            </p>
          )}
        </AlertBanner>
      ) : status.level === 'unknown' ? (
        <AlertBanner
          variant="unknown"
          title="Waiting for a Controller"
          message="No controller has reported whether it accepts this ListenerSet. The Gateway it names may not exist, or its controller may not support ListenerSets."
        />
      ) : failing.length > 0 ? (
        <AlertBanner
          variant="warning"
          title={`${failing.length} of ${listeners.length} listeners failing`}
          message={failing.length === 1 ? failureLine(failing[0]) : undefined}
          items={failing.length > 1 ? failing.slice(0, MAX_LISTED_FAILURES).map(failureLine) : undefined}
        >
          {failing.length > MAX_LISTED_FAILURES && (
            <p className="mt-1 text-xs text-theme-text-secondary">+{failing.length - MAX_LISTED_FAILURES} more, each on its card below.</p>
          )}
        </AlertBanner>
      ) : programmed?.status === 'False' ? (
        <AlertBanner variant="warning" title="ListenerSet Not Programmed" message={reported(programmed, 'The controller has not applied these listeners yet.')} />
      ) : null}

      <Section title="ListenerSet" icon={Globe}>
        <PropertyList>
          <Property label="Gateway" value={gateway ? <NamespacedRefBadge resourceRef={gateway} namespace={namespace} onNavigate={onNavigate} /> : 'Not set'} />
          <Property label="Accepted" value={<ConditionBadge condition={accepted} />} />
          <Property label="Programmed" value={<ConditionBadge condition={programmed} />} />
          {stale && <p className="text-xs text-theme-text-tertiary">{stale}</p>}
        </PropertyList>
      </Section>

      <GatewayListeners listeners={listeners} statusListeners={data.status?.listeners || []} namespace={namespace} onNavigate={onNavigate} />

      <ConditionsSection conditions={conditions} />
    </>
  )
}
