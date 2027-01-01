import { Section, AlertBanner, ResourceLink } from '../../ui/drawer-components'
import { Badge } from '../../ui/Badge'
import type { ResourceRef } from '../../../types'
import type { LogRoute, LogShipping } from '../../../types/core'
import { LOGGING_GROUP } from '../resource-utils-logging'

const KIND_LABELS: Record<string, string> = { clusterflows: 'ClusterFlows', flows: 'Flows', clusteroutputs: 'ClusterOutputs', outputs: 'Outputs', loggings: 'Loggings' }
const PLURALS: Record<string, string> = { ClusterFlow: 'clusterflows', Flow: 'flows', ClusterOutput: 'clusteroutputs', Output: 'outputs', Logging: 'loggings' }

const routeLabel = (route: LogRoute) => route.fallback ? `default flow of ${route.kind} ${route.name}` : `${route.kind} ${route.name}`

export interface PodLogShippingProps {
  data: LogShipping | null
  loading: boolean
  error: Error | null
  onNavigate?: (ref: ResourceRef) => void
}

// Why a selecting route delivers nothing, from what the server reported.
function nowhereReason(route: LogRoute): string {
  if (route.active === false) return `the ${route.kind} is inactive`
  if (route.destinations.length === 0) return `the ${route.fallback ? 'default flow' : route.kind} names no destination`
  return 'no destination it names exists and is active'
}

function RouteLine({ flow, unreadKinds, onNavigate }: { flow: LogRoute; unreadKinds: Set<string>; onNavigate?: (ref: ResourceRef) => void }) {
  return (
    <div className="space-y-0.5">
      <div className="flex flex-wrap items-center gap-1.5">
        <ResourceLink name={flow.name} kind={PLURALS[flow.kind] ?? 'flows'} namespace={flow.namespace} group={flow.group} label={routeLabel(flow)} onNavigate={onNavigate} />
        {flow.selected && <Badge severity="success" size="sm">selected</Badge>}
        {flow.uncertain && <Badge severity="warning" size="sm">may be selected</Badge>}
        {flow.ignored && <Badge severity="neutral" size="sm">ignored by the operator</Badge>}
        {flow.destinations.map((o) => (
          <span key={`${o.kind}/${o.name}`} className="inline-flex items-center gap-1 text-theme-text-secondary">
            → <ResourceLink name={o.name} kind={PLURALS[o.kind] ?? 'outputs'} namespace={o.namespace ?? ''} group={flow.group} label={o.type ? `${o.name} (${o.type})` : o.name} onNavigate={o.found && o.namespace ? onNavigate : null} />
            {!o.found && <Badge severity="neutral" size="sm">{o.unresolved ? 'differs by Logging' : unreadKinds.has(PLURALS[o.kind]) ? 'not read' : 'not found'}</Badge>}
            {o.found && o.active === false && <Badge severity="error" size="sm">inactive</Badge>}
            {o.found && o.active === undefined && <Badge severity="neutral" size="sm">state not reported</Badge>}
          </span>
        ))}
      </div>
      {flow.selected && flow.hasFilters && <div className="text-xs text-theme-text-tertiary">This {flow.fallback ? 'default flow' : flow.kind} filters records; some lines may be dropped.</div>}
      {flow.renderUnverified && <div className="text-xs text-theme-text-tertiary">Radar couldn't check every Flow its Logging may process. If one is invalid, the operator renders none of the Logging's configuration, so Radar can't tell whether this route works.</div>}
      {flow.renderBlocked && !flow.invalid && <div className="text-xs text-theme-text-tertiary">Its Logging has an invalid route and skipInvalidResources is off, so the operator can't render the Logging's configuration; Radar can't tell whether the configuration still running includes this route.</div>}
    </div>
  )
}

/** Which routes forward this pod's logs, or why none does. */
export function PodLogShippingSection({ data, loading, error, onNavigate }: PodLogShippingProps) {
  if (data && data.providers.length === 0) return null
  // A failed refresh keeps the last answer in data: it no longer describes the pod.
  if (!data || error) {
    return (
      <Section title="Log shipping" defaultExpanded={true}>
        {error
          ? <AlertBanner variant="warning" title="Could not read log shipping" message={error.message} className="mb-0" />
          : <div className="text-sm text-theme-text-tertiary">{loading ? 'Reading log routes…' : 'No answer yet.'}</div>}
      </Section>
    )
  }
  const counted = data.routes.filter((f) => !f.ignored)
  const delivering = counted.filter((f) => f.selected && f.delivers === true)
  const maybe = counted.filter((f) => f.uncertain || (f.selected && f.delivers === undefined))
  const nowhere = counted.filter((f) => f.selected && f.delivers === false)
  const excluded = counted.filter((f) => f.excluded)
  const closest = counted.filter((f) => !f.selected && !f.uncertain && !f.excluded)
    .sort((a, b) => a.unmet.length - b.unmet.length || a.name.localeCompare(b.name))[0]
  const unread = data.readErrors.map((e) => KIND_LABELS[e.resource] ?? e.resource)
  const unreadKinds = new Set(data.readErrors.map((e) => e.resource))
  const line = (f: LogRoute) => <RouteLine key={`${f.kind}/${f.namespace}/${f.name}`} flow={f} unreadKinds={unreadKinds} onNavigate={onNavigate} />
  return (
    <Section title="Log shipping" defaultExpanded={true}>
      <div className="space-y-2 text-sm">
        {data.excludeAnnotation && <AlertBanner variant="info" title={`This pod sets ${data.excludeAnnotation}`} message="Fluent Bit drops the logs of a pod with this annotation while its K8S-Logging.Exclude is on, the Logging operator's default. Radar doesn't read the collector's setting." className="mb-0" />}
        {unread.length > 0 && <AlertBanner variant="info" title={`Radar could not read ${unread.join(', ')}`} message={`Whether this pod's logs are shipped can't be told from what Radar read.${data.readErrors.some((e) => e.group === LOGGING_GROUP) ? ' In-cluster, the chart collects Logging operator kinds with rbac.crdGroups.loggingOperator, and their outputs only when it grants Secrets.' : ''}`} className="mb-0" />}
        {delivering.length > 0 && (
          <div className="space-y-1">
            <div className="text-theme-text-secondary">Routed to an active output by</div>
            {delivering.map(line)}
          </div>
        )}
        {maybe.length > 0 && (
          <div className="space-y-1">
            <div className="text-theme-text-secondary">May be shipped by</div>
            {maybe.map(line)}
          </div>
        )}
        {nowhere.map((f) => (
          <div key={`n-${f.kind}/${f.namespace}/${f.name}`} className="space-y-0.5">
            <div className="text-theme-text-primary">Selected, but its logs go nowhere: {nowhereReason(f)}.</div>
            {line(f)}
          </div>
        ))}
        {data.routes.filter((f) => f.invalid).map((f) => <div key={`i-${f.namespace}/${f.name}`} className="text-theme-text-secondary">{routeLabel(f)} is invalid: {f.invalid}.{f.renderBlocked && ' Until it is fixed, the operator renders none of its Logging\'s configuration.'}</div>)}
        {delivering.length + maybe.length + nowhere.length === 0 && unread.length === 0 && (
          <div className="space-y-1">
            <div className="text-theme-text-primary">No Logging operator Flow selects this pod.</div>
            {excluded.map((f) => <div key={`x-${f.namespace}/${f.name}`} className="text-theme-text-secondary">Excluded by {f.name}</div>)}
            {closest && (
              <div className="text-theme-text-secondary">
                Closest match: {closest.name}{closest.unmet.length > 0 && <> needs {closest.unmet.join(' and ')}</>}
              </div>
            )}
          </div>
        )}
      </div>
    </Section>
  )
}
