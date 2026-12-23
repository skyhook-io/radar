import type { ReactNode } from 'react'
import { Radio, Lock } from 'lucide-react'
import { clsx } from 'clsx'
import type { ResourceRef } from '../../../types'
import { BADGE_INACTIVE } from '../../../utils/badge-colors'
import { staleConditionsNote } from '../../../utils/condition-generation'
import { gatewayCertificateResourceRef } from '../../../utils/gateway-references'
import { Badge } from '../../ui/Badge'
import { toneTextClass } from '../../ui/status-tone'
import { AlertBanner, LabelSelectorDisplay, ResourceRefBadge, Section } from '../../ui/drawer-components'
import { allowedNamespacesText, currentConditions, failingListeners, isListenerFailing, listenerProblems, problemLine } from '../resource-utils-gateway'

type Navigate = (ref: ResourceRef) => void

/** A linked object, with its namespace beside it when that isn't the page's own. */
export function NamespacedRefBadge({ resourceRef, namespace, onNavigate }: { resourceRef: ResourceRef; namespace: string; onNavigate?: Navigate }) {
  return (
    <span className="inline-flex max-w-full min-w-0 flex-wrap items-center gap-1">
      <ResourceRefBadge resourceRef={resourceRef} onClick={onNavigate} />
      {resourceRef.namespace && resourceRef.namespace !== namespace && <Badge tone="note" size="sm">{resourceRef.namespace}</Badge>}
    </span>
  )
}

/** True, False or Unknown for one condition of a Gateway or a ListenerSet. */
export function ConditionBadge({ condition }: { condition: any }) {
  const status = condition?.status === 'True' || condition?.status === 'False' ? condition.status : 'Unknown'
  return <Badge severity={status === 'True' ? 'success' : status === 'False' ? 'error' : 'neutral'}>{status}</Badge>
}

const MAX_LISTED_FAILURES = 5
const failureLine = (listener: any) => <><span className="font-medium">{listener.name}</span>: {listenerProblems(listener).map(problemLine).join('; ')}</>

/** Names the listeners a controller reports as failing, or renders nothing. */
export function FailingListenersBanner({ data }: { data: any }) {
  const failing = failingListeners(data)
  const total = (data.spec?.listeners || []).length
  if (failing.length === 0) return null
  const refused = currentConditions(data.status?.conditions, data.metadata?.generation).some((c: any) => c.type === 'Accepted' && c.status === 'False' && c.reason === 'ListenersNotValid')
  return (
    <AlertBanner
      variant={failing.length < total && !refused ? 'warning' : 'error'}
      title={`${failing.length} of ${total} listeners failing`}
      message={failing.length === 1 ? failureLine(failing[0]) : undefined}
      items={failing.length > 1 ? failing.slice(0, MAX_LISTED_FAILURES).map(failureLine) : undefined}
    >
      {failing.length > MAX_LISTED_FAILURES && (
        <p className="mt-1 text-xs text-theme-text-secondary">+{failing.length - MAX_LISTED_FAILURES} more, each on its card below.</p>
      )}
      {refused && failing.length < total && (
        <p className="mt-1 text-xs text-theme-text-secondary">Because of this, the controller did not accept the {data.kind || 'object'} as a whole.</p>
      )}
    </AlertBanner>
  )
}

/** Shown in place of a verdict while the only report is about an earlier spec. */
export function StaleReportBanner({ note, children }: { note: string; children?: ReactNode }) {
  return (
    <AlertBanner
      variant="unknown"
      title="Waiting for the Controller"
      message={`The controller hasn't reported on the latest change yet. Its last report is below. ${note}`}
    >
      {children}
    </AlertBanner>
  )
}

/** The listener cards of a Gateway or a ListenerSet. */
export function GatewayListeners({ data, onNavigate }: { data: any; onNavigate?: Navigate }) {
  const listeners = data.spec?.listeners || []
  const statusListeners = data.status?.listeners || []
  const namespace = data.metadata?.namespace || ''
  const failing = failingListeners(data).length
  return (
    <Section title={`Listeners (${listeners.length})${failing > 0 ? ` · ${failing} failing` : ''}`} icon={Radio} defaultExpanded>
      <div className="space-y-3">
        {listeners.map((listener: any) => (
          <ListenerCard
            key={listener.name}
            listener={listener}
            status={statusListeners.find((sl: any) => sl.name === listener.name)}
            namespace={namespace}
            generation={data.metadata?.generation}
            onNavigate={onNavigate}
          />
        ))}
      </div>
    </Section>
  )
}

function ListenerCard({ listener, status, namespace, generation, onNavigate }: { listener: any; status: any; namespace: string; generation?: number; onNavigate?: Navigate }) {
  const conditions = currentConditions(status?.conditions, generation)
  const condition = (type: string) => conditions.find((c: any) => c.type === type)
  const accepted = condition('Accepted')
  const stale = staleConditionsNote(status?.conditions || [], generation)
  const failing = isListenerFailing({ conditions })
  // An old cause is shown only while no current one is known: it may be fixed.
  const currentProblems = listenerProblems({ conditions })
  const onlyOld = currentProblems.length === 0
  const problems = onlyOld ? listenerProblems(status) : currentProblems
  const isTLS = listener.protocol === 'HTTPS' || listener.protocol === 'TLS'
  const mark = failing ? { symbol: '\u2717', label: 'Failing', color: 'status-red' }
    : accepted?.status === 'True' ? { symbol: '\u2713', label: 'Accepted', color: 'status-green' }
      : stale ? { symbol: '?', label: 'No report on the latest change yet', color: BADGE_INACTIVE }
        : accepted ? { symbol: '?', label: 'Not accepted yet', color: BADGE_INACTIVE }
          : null

  return (
    <div className="card-inner-lg">
      <div className="flex items-center justify-between mb-2">
        <div className="flex items-center gap-2">
          {isTLS && <Lock className="w-3.5 h-3.5 text-theme-text-tertiary" />}
          <span className="text-sm font-medium text-theme-text-primary">{listener.name}</span>
          <Badge protocol={listener.protocol} size="sm">
            {listener.protocol}:{listener.port}
          </Badge>
        </div>
        <div className="flex items-center gap-1">
          {condition('Conflicted')?.status === 'True' && (
            <Badge severity="error" size="sm">
              Conflicted
            </Badge>
          )}
          {condition('ResolvedRefs')?.status === 'False' && (
            <Badge severity="warning" size="sm">
              Unresolved Refs
            </Badge>
          )}
          {mark && (
            <span role="img" aria-label={mark.label} title={mark.label} className={clsx('w-4 h-4 rounded-full flex items-center justify-center text-xs shrink-0', mark.color)}>
              {mark.symbol}
            </span>
          )}
        </div>
      </div>

      {problems.length > 0 && (
        <div className={clsx('mb-2 space-y-1 text-xs break-words', toneTextClass(failing ? 'unhealthy' : onlyOld ? 'neutral' : 'degraded'))}>
          {problems.map(problem => <p key={problem.type}>{problemLine(problem)}</p>)}
          {onlyOld && <p className="text-theme-text-tertiary">{stale}</p>}
        </div>
      )}

      <div className="space-y-1 text-xs text-theme-text-secondary">
        {listener.hostname && (
          <div>
            <span className="text-theme-text-tertiary">Hostname: </span>
            <span>{listener.hostname}</span>
          </div>
        )}

        {isTLS && listener.tls && (
          <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
            <span>
              <span className="text-theme-text-tertiary">TLS Mode: </span>
              <span>{listener.tls.mode || 'Terminate'}</span>
            </span>
            {listener.tls.certificateRefs?.length > 0 && (
              <span className="inline-flex min-w-0 max-w-full flex-wrap items-center gap-1">
                <span className="text-theme-text-tertiary">Certs:</span>
                {listener.tls.certificateRefs.map((ref: any, i: number) => (
                  <NamespacedRefBadge key={i} resourceRef={gatewayCertificateResourceRef(ref, namespace)} namespace={namespace} onNavigate={onNavigate} />
                ))}
              </span>
            )}
          </div>
        )}

        {listener.allowedRoutes && (
          <div>
            <span className="text-theme-text-tertiary">Allowed Routes: </span>
            <span>{allowedNamespacesText(listener.allowedRoutes.namespaces?.from || 'Same')}</span>
            {listener.allowedRoutes.namespaces?.from === 'Selector' && listener.allowedRoutes.namespaces.selector && <> <LabelSelectorDisplay selector={listener.allowedRoutes.namespaces.selector} emptyText="(all)" inline /></>}
            {listener.allowedRoutes.kinds?.length > 0 && <span>, only {listener.allowedRoutes.kinds.map((k: any) => k.kind).join(', ')}</span>}
          </div>
        )}

        {status && (
          <div>
            <span className="text-theme-text-tertiary">Attached Routes: </span>
            <span className="text-theme-text-primary font-medium">{status.attachedRoutes ?? 0}</span>
          </div>
        )}
      </div>
    </div>
  )
}
