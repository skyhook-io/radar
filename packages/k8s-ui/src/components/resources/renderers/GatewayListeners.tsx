import { useState, type ReactNode } from 'react'
import { Radio, Lock } from 'lucide-react'
import { clsx } from 'clsx'
import type { GatewayRouteState, GatewayRoutesSummary, GatewayRouteVerdict, ResourceRef } from '../../../types'
import { BADGE_INACTIVE } from '../../../utils/badge-colors'
import { gatewayCertificateResourceRef } from '../../../utils/gateway-references'
import { Badge } from '../../ui/Badge'
import { toneTextClass } from '../../ui/status-tone'
import { AlertBanner, LabelSelectorDisplay, ResourceLink, ResourceRefBadge, Section } from '../../ui/drawer-components'
import { allowedNamespacesText, currentConditions, failingListeners, isListenerFailing, listenerProblems, oldReportNote, problemLine } from '../resource-utils-gateway'

type Navigate = (ref: ResourceRef) => void

const ROUTE_STATE: Record<GatewayRouteState, { severity: 'success' | 'error' | 'warning' | 'neutral'; label: string }> = {
  accepted: { severity: 'success', label: 'Accepted' },
  rejected: { severity: 'error', label: 'Rejected' },
  unresolved: { severity: 'warning', label: 'Unresolved refs' },
  unknown: { severity: 'warning', label: 'Unknown' },
  pending: { severity: 'warning', label: 'Pending' },
  unreported: { severity: 'neutral', label: 'No status' },
}

const ROUTE_STATE_ORDER: Record<GatewayRouteState, number> = {
  rejected: 0,
  unresolved: 1,
  unknown: 2,
  pending: 3,
  unreported: 4,
  accepted: 5,
}

const MAX_INLINE_ROUTES = 8

/** Whether a route verdict targets this declared listener (requiring both
 * sectionName and port to match when supplied). Aggregate port-only verdicts
 * (without a listener name) stay out of individual listener cards. */
export function routeMatchesListener(route: GatewayRouteVerdict, listener: any): boolean {
  if (!route.listener || route.listener !== listener?.name) return false
  if (route.port !== undefined && route.port !== Number(listener?.port)) return false
  return true
}

/** Whether a route verdict asks for a listener name or port that no declared
 * listener on the Gateway satisfies. */
export function routeTargetsMissingListener(route: GatewayRouteVerdict, listeners: any[]): boolean {
  if (route.listener !== undefined) {
    return !listeners.some((l: any) => l?.name === route.listener && (route.port === undefined || Number(l?.port) === route.port))
  }
  if (route.port !== undefined) {
    return !listeners.some((l: any) => Number(l?.port) === route.port)
  }
  return false
}

function formatRouteTarget(route: GatewayRouteVerdict): string | undefined {
  const parts: string[] = []
  if (route.listener !== undefined) parts.push(`listener ${route.listener}`)
  if (route.port !== undefined) parts.push(`port ${route.port}`)
  return parts.length > 0 ? parts.join(' · ') : undefined
}

export function RouteStatusList({
  statuses,
  onNavigate,
  showTarget,
}: {
  statuses: GatewayRouteVerdict[]
  onNavigate?: Navigate
  showTarget?: boolean
}) {
  const [expanded, setExpanded] = useState(false)
  const ordered = [...statuses].sort((a, b) => (ROUTE_STATE_ORDER[a.state] ?? 9) - (ROUTE_STATE_ORDER[b.state] ?? 9))
  const hiddenCount = !expanded && ordered.length > MAX_INLINE_ROUTES
    ? ordered.length - MAX_INLINE_ROUTES
    : 0
  const visible = hiddenCount > 0 ? ordered.slice(0, MAX_INLINE_ROUTES) : ordered

  return (
    <div className="mt-2 space-y-1">
      {visible.map((s, i) => {
        const target = showTarget ? formatRouteTarget(s) : undefined
        const detail = [s.reason, s.message].filter(Boolean).join(': ')
        return (
          <div key={`${s.route.kind}/${s.route.namespace}/${s.route.name}/${s.listener ?? ''}/${s.port ?? ''}/${i}`} className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-xs">
            <Badge severity={ROUTE_STATE[s.state].severity} size="sm">{ROUTE_STATE[s.state].label}</Badge>
            <ResourceLink {...s.route} label={`${s.route.kind} ${s.route.namespace}/${s.route.name}`} onNavigate={onNavigate} />
            {target && <span className="text-theme-text-tertiary">{target}</span>}
            {detail && <span className="text-theme-text-tertiary break-words">{detail}</span>}
          </div>
        )
      })}
      {hiddenCount > 0 && (
        <button
          type="button"
          onClick={() => setExpanded(true)}
          className="text-xs text-skyhook-500 hover:text-skyhook-400 font-medium"
        >
          Show {hiddenCount} more {hiddenCount === 1 ? 'route' : 'routes'}
        </button>
      )}
      {expanded && ordered.length > MAX_INLINE_ROUTES && (
        <button
          type="button"
          onClick={() => setExpanded(false)}
          className="text-xs text-theme-text-tertiary hover:text-theme-text-secondary"
        >
          Show fewer
        </button>
      )}
    </div>
  )
}

function routesCoverageNotes(summary: GatewayRoutesSummary): string[] {
  const notes: string[] = []
  if (summary.truncated) {
    notes.push(`Showing the top ${summary.routes.length} of ${summary.total} direct route attachment verdicts (failures first).`)
  }
  const cov = summary.coverage
  if (cov?.restricted) {
    notes.push('Limited to namespaces and route kinds visible in your scope.')
  }
  if (cov?.permissionCheckFailed) {
    notes.push('Some route permission checks could not be completed.')
  }
  if (cov?.unsyncedKinds && cov.unsyncedKinds.length > 0) {
    notes.push(`Still syncing: ${cov.unsyncedKinds.join(', ')}.`)
  }
  if (cov?.unavailableKinds && cov.unavailableKinds.length > 0) {
    notes.push(`Could not read: ${cov.unavailableKinds.join(', ')}.`)
  }
  return notes
}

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
      message={`No controller has reported on the latest change yet. What was last reported is below. ${note}`}
    >
      {children}
    </AlertBanner>
  )
}

/** The listener cards of a Gateway or a ListenerSet. */
export function GatewayListeners({
  data,
  onNavigate,
  routesSummary,
  routesError,
  routesStale,
}: {
  data: any
  onNavigate?: Navigate
  routesSummary?: GatewayRoutesSummary
  routesError?: boolean
  routesStale?: boolean
}) {
  const listeners = data.spec?.listeners || []
  const statusListeners = data.status?.listeners || []
  const namespace = data.metadata?.namespace || ''
  const failing = failingListeners(data).length
  const coverageNotes = routesSummary ? routesCoverageNotes(routesSummary) : []

  return (
    <Section title={`Listeners (${listeners.length})${failing > 0 ? ` · ${failing} failing` : ''}`} icon={Radio} defaultExpanded>
      {routesError && !routesStale && (
        <AlertBanner
          variant="warning"
          className="mb-2"
          title="Could not load route statuses"
          message="Listener counts below come from the Gateway; individual route statuses could not be read."
        />
      )}
      {routesStale && (
        <AlertBanner
          variant="warning"
          className="mb-2"
          title="Route statuses may be stale"
          message="The latest refresh failed; showing the last loaded route statuses."
        />
      )}
      {!routesError && coverageNotes.length > 0 && (
        <AlertBanner
          variant="warning"
          className="mb-2"
          title="Route status list is partial"
          message={coverageNotes.join(' ')}
        />
      )}
      <div className="space-y-3">
        {listeners.map((listener: any) => (
          <ListenerCard
            key={listener.name}
            listener={listener}
            status={statusListeners.find((sl: any) => sl.name === listener.name)}
            namespace={namespace}
            generation={data.metadata?.generation}
            routes={routesSummary?.routes.filter(r => routeMatchesListener(r, listener))}
            hasRoutesSummary={routesSummary !== undefined}
            onNavigate={onNavigate}
          />
        ))}
      </div>
    </Section>
  )
}

function ListenerCard({
  listener,
  status,
  namespace,
  generation,
  routes,
  hasRoutesSummary,
  onNavigate,
}: {
  listener: any
  status: any
  namespace: string
  generation?: number
  routes?: GatewayRouteVerdict[]
  hasRoutesSummary: boolean
  onNavigate?: Navigate
}) {
  const conditions = currentConditions(status?.conditions, generation)
  const condition = (type: string) => conditions.find((c: any) => c.type === type)
  const accepted = condition('Accepted')
  const oldNote = oldReportNote(status?.conditions, generation)
  const failing = isListenerFailing({ conditions })
  const problems = listenerProblems(oldNote ? status : { conditions })
  const isTLS = listener.protocol === 'HTTPS' || listener.protocol === 'TLS'
  const mark = failing ? { symbol: '\u2717', label: 'Failing', color: 'status-red' }
    : accepted?.status === 'True' ? { symbol: '\u2713', label: 'Accepted', color: 'status-green' }
      : oldNote ? { symbol: '?', label: 'No report on the latest change yet', color: BADGE_INACTIVE }
        : status?.conditions?.some((c: any) => c.type === 'Accepted') ? { symbol: '?', label: 'Not accepted yet', color: BADGE_INACTIVE }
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
        <div className={clsx('mb-2 space-y-1 text-xs break-words', toneTextClass(failing ? 'unhealthy' : oldNote ? 'neutral' : 'degraded'))}>
          {problems.map(problem => <p key={problem.type}>{problemLine(problem)}</p>)}
          {oldNote && <p className="text-theme-text-tertiary">{oldNote}</p>}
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
            <span className="text-theme-text-tertiary">{hasRoutesSummary ? 'Attached Routes (controller): ' : 'Attached Routes: '}</span>
            <span className="text-theme-text-primary font-medium">{status.attachedRoutes ?? 0}</span>
          </div>
        )}
      </div>

      {routes && routes.length > 0 && <RouteStatusList statuses={routes} onNavigate={onNavigate} />}
    </div>
  )
}
