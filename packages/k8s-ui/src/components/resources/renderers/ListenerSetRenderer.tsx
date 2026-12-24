import { Globe } from 'lucide-react'
import type { ResourceRef } from '../../../types'
import { staleConditionsNote } from '../../../utils/condition-generation'
import { AlertBanner, ConditionsSection, Property, PropertyList, Section } from '../../ui/drawer-components'
import { currentConditions, failingListeners, getListenerSetStatus, listenerSetGatewayRef } from '../resource-utils-gateway'
import { ConditionBadge, FailingListenersBanner, GatewayListeners, NamespacedRefBadge, StaleReportBanner } from './GatewayListeners'

interface ListenerSetRendererProps {
  data: any
  onNavigate?: (ref: ResourceRef) => void
}

/** Reasons for `Programmed=False` that only point at the listeners. */
const LISTENER_REASONS = ['ListenersNotValid', 'PortUnavailable', 'Invalid', 'Pending']

export function ListenerSetRenderer({ data, onNavigate }: ListenerSetRendererProps) {
  const namespace = data.metadata?.namespace || ''
  const conditions = data.status?.conditions || []
  const generation = data.metadata?.generation
  const find = (from: any[], type: string) => from.find((c: any) => c.type === type)
  const current = currentConditions(conditions, generation)
  const accepted = find(current, 'Accepted')
  const programmed = find(current, 'Programmed')
  const status = getListenerSetStatus(data)
  const wholeSetFailed = programmed?.status === 'False' && !!programmed.reason && !LISTENER_REASONS.includes(programmed.reason)
  const listenersFailed = failingListeners(data).length > 0 && status.level !== 'unknown' &&
    (accepted?.status === 'False' ? accepted.reason === 'ListenersNotValid' : !wholeSetFailed)
  const gateway = listenerSetGatewayRef(data)
  const stale = staleConditionsNote(conditions, generation)
  const reported = (condition: any, fallback: string) => (
    <>{condition.reason && <span className="font-medium">{condition.reason}: </span>}{condition.message || fallback}</>
  )

  return (
    <>
      {listenersFailed ? (
        <FailingListenersBanner data={data} />
      ) : status.level === 'unhealthy' ? (
        <AlertBanner variant="error" title="ListenerSet Not Accepted" message={reported(accepted, 'The controller has not accepted this ListenerSet.')}>
          {accepted.reason === 'NotAllowed' && (
            <p className="mt-1 text-xs text-theme-text-secondary">
              Unless the message says the GatewayClass doesn't support ListenerSets, check <code>spec.allowedListeners</code> on the Gateway (not <code>allowedRoutes</code>). Without it, no ListenerSet is allowed. {gateway?.namespace === namespace
                ? <>Setting <code>namespaces.from</code> to Same or All allows this one.</>
                : <>This one is in another namespace than the Gateway, so <code>namespaces.from</code> must be All, or Selector with a selector that matches the labels of namespace {namespace}.</>}
            </p>
          )}
        </AlertBanner>
      ) : status.level === 'unknown' && stale && !accepted ? (
        <StaleReportBanner note={stale} />
      ) : status.level === 'unknown' ? (
        <AlertBanner
          variant="unknown"
          title="Waiting for a Controller"
          message="No controller has reported whether it accepts this ListenerSet. Open the Gateway: if it is missing, waiting too or not working, start there and check its GatewayClass. Otherwise its controller may not support ListenerSets."
        />
      ) : programmed?.status === 'False' ? (
        <AlertBanner variant="warning" title="ListenerSet Not Programmed" message={reported(programmed, 'The controller has not applied these listeners yet.')} />
      ) : null}

      <Section title="ListenerSet" icon={Globe}>
        <PropertyList>
          <Property label="Gateway" value={gateway ? <NamespacedRefBadge resourceRef={gateway} namespace={namespace} onNavigate={onNavigate} /> : 'Not set'} />
          <Property label="Accepted" value={<ConditionBadge condition={find(conditions, 'Accepted')} />} />
          <Property label="Programmed" value={<ConditionBadge condition={find(conditions, 'Programmed')} />} />
          {stale && <p className="text-xs text-theme-text-tertiary">{stale}</p>}
        </PropertyList>
      </Section>

      <GatewayListeners data={data} onNavigate={onNavigate} />

      <ConditionsSection conditions={conditions} />
    </>
  )
}
