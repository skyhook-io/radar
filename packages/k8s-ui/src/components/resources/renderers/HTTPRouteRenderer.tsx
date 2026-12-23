import { Globe, ArrowRight, Network, Filter } from 'lucide-react'
import { Section, PropertyList, Property, ConditionsSection, AlertBanner, ResourceRefBadge, useOperationalIssuesShown } from '../../ui/drawer-components'
import { parseSpecDuration } from '../../../utils/node-activity'
import { sessionPersistenceText } from '../resource-utils-gateway'
import { Badge } from '../../ui/Badge'
import type { ResourceRef } from '../../../types'
import { gatewayBackendResourceRef, gatewayParentResourceRef } from '../../../utils/gateway-references'
import { routeHostTarget, routeServedHostnames, type GatewayLookup } from '../../../utils/host-url'
import { HostLinkActions } from '../../ui/HostLinkActions'

interface HTTPRouteRendererProps {
  data: any
  onNavigate?: (ref: ResourceRef) => void
  /** The route's parent Gateways as the host read them (see `routeGateways`).
   * Without them a hostname can only be copied, since its scheme is unknown. */
  parentGateways?: GatewayLookup[]
}

export function HTTPRouteRenderer({ data, onNavigate, parentGateways }: HTTPRouteRendererProps) {
  const spec = data.spec || {}
  const status = data.status || {}
  const parentRefs = spec.parentRefs || []
  const hostnames = spec.hostnames || []
  const rules = spec.rules || []
  const parentStatuses = status.parents || []
  const routeNs = data.metadata?.namespace || ''

  const notAcceptedParents = parentStatuses.filter((p: any) =>
    (p.conditions || []).some((c: any) => c.type === 'Accepted' && c.status === 'False')
  )
  const unresolvedRefsParents = parentStatuses.filter((p: any) =>
    (p.conditions || []).some((c: any) => c.type === 'ResolvedRefs' && c.status === 'False')
  )
  // The Operational Issues section (when the host shows it) already reports these
  // Accepted/ResolvedRefs failures with richer cause + next-step context, so drop
  // the renderer's own banners to avoid showing the same failure twice.
  const operationalIssuesShown = useOperationalIssuesShown()

  // Only worth showing when the route's own hostnames don't already say it.
  const served = hostnames.length === 0 || hostnames.some((h: string) => h.startsWith('*.'))
    ? routeServedHostnames(data, parentGateways)
    : undefined
  const showServed = !!served && (served.anyHost || served.hosts.length > 0 || served.uncertain.length > 0)

  const toParentRef = (ref: any) => gatewayParentResourceRef(ref, routeNs)
  const toBackendRef = (ref: any) => gatewayBackendResourceRef(ref, routeNs)

  return (
    <>
      {notAcceptedParents.length > 0 && !operationalIssuesShown && (
        <AlertBanner
          variant="error"
          title="Route Not Accepted"
          message={notAcceptedParents.map((p: any) => {
            const cond = (p.conditions || []).find((c: any) => c.type === 'Accepted' && c.status === 'False')
            const gwName = p.parentRef?.name || 'unknown'
            return cond?.reason
              ? `Parent "${gwName}": ${cond.reason}${cond.message ? ' — ' + cond.message : ''}`
              : `Parent "${gwName}" has not accepted this route.`
          }).join('; ')}
        />
      )}

      {unresolvedRefsParents.length > 0 && !operationalIssuesShown && (
        <AlertBanner
          variant="warning"
          title="Unresolved References"
          message="Some backend references could not be resolved. Check that the target services exist and are accessible."
        />
      )}

      <Section title="Status" icon={Globe}>
        <PropertyList>
          <Property
            label="Hostnames"
            value={
              hostnames.length > 0 ? (
                <div className="flex flex-col items-start gap-1">
                  {hostnames.map((h: string) => {
                    const target = routeHostTarget(h, data, parentGateways)
                    return (
                      <div key={h} className="flex max-w-full items-center gap-1">
                        <Badge tone="structural" className="min-w-0 break-all">{h}</Badge>
                        {target?.kind === 'url' && <HostLinkActions url={target.url} />}
                        {target?.kind === 'hostname' && <HostLinkActions hostname={target.hostname} />}
                      </div>
                    )
                  })}
                </div>
              ) : (
                // With a Serves row below, "Any" would read as a contradiction of it.
                <span className="text-xs text-theme-text-tertiary">{showServed ? 'Not set' : 'Any'}</span>
              )
            }
          />
          {served && showServed && (
            <Property
              label="Serves"
              value={
                <div className="flex flex-wrap items-center gap-1">
                  {served.hosts.map((h: string) => <Badge key={h} tone="structural" className="min-w-0 break-all">{h}</Badge>)}
                  {served.anyHost && <span className="text-xs text-theme-text-tertiary">any hostname (a listener without one)</span>}
                  {served.except.length > 0 && <span className="text-xs text-theme-text-tertiary">except {served.except.join(', ')} (a more specific listener on the same port)</span>}
                  {served.uncertain.length > 0 && <span className="text-xs text-theme-text-tertiary">maybe {served.uncertain.map((h: string) => h || 'any hostname').join(', ')} (depends on the listener's namespace selector)</span>}
                </div>
              }
            />
          )}
          <Property
            label="Parents"
            value={
              parentRefs.length > 0 ? (
                <div className="flex flex-wrap gap-1">
                  {parentRefs.map((ref: any, i: number) => (
                    <ResourceRefBadge key={`${ref.namespace || ''}-${ref.name}-${i}`} resourceRef={toParentRef(ref)} onClick={onNavigate} />
                  ))}
                </div>
              ) : 'None'
            }
          />
        </PropertyList>
      </Section>

      <Section title={`Rules (${rules.length})`} icon={Network} defaultExpanded contentClassName="">
        <div className="space-y-1.5">
          {rules.map((rule: any, ruleIdx: number) => {
            const matches = rule.matches || []
            const backendRefs = rule.backendRefs || []
            const filters = rule.filters || []
            const { timeouts, retry } = rule
            const totalWeight = backendRefs.reduce((sum: number, b: any) => sum + (b.weight ?? 1), 0)
            const hasWeights = backendRefs.length > 1 && backendRefs.some((b: any) => b.weight !== undefined)
            const multiBackend = backendRefs.length > 1

            return (
              <div key={ruleIdx} className="card-inner">
                <div className="text-xs font-medium text-theme-text-tertiary mb-1.5">
                  Rule {ruleIdx + 1}
                </div>

                {/* Matches → backends inline */}
                <div className="space-y-1">
                  {matches.length === 0 && backendRefs.length === 0 && (
                    <div className="text-xs text-theme-text-secondary italic">Match all</div>
                  )}
                  {matches.length === 0 && backendRefs.length > 0 && !multiBackend && (
                    <div className="text-xs text-theme-text-secondary flex flex-wrap items-center gap-1.5">
                      <span className="italic text-theme-text-tertiary">all</span>
                      <ArrowRight className="w-3 h-3 text-theme-text-tertiary shrink-0" />
                      <ResourceRefBadge resourceRef={toBackendRef(backendRefs[0])} onClick={onNavigate} />
                      {backendRefs[0].port && <span className="text-theme-text-tertiary">:{backendRefs[0].port}</span>}
                    </div>
                  )}
                  {matches.length === 0 && multiBackend && (
                    <>
                      <div className="text-xs text-theme-text-secondary italic">all</div>
                      {backendRefs.map((b: any, bi: number) => {
                        const pct = hasWeights ? Math.round(((b.weight ?? 1) / totalWeight) * 100) : null
                        return (
                          <div key={bi} className="text-xs text-theme-text-secondary flex items-center gap-1.5 pl-1">
                            <ArrowRight className="w-3 h-3 text-theme-text-tertiary shrink-0" />
                            <ResourceRefBadge resourceRef={toBackendRef(b)} onClick={onNavigate} />
                            {b.port && <span className="text-theme-text-tertiary">:{b.port}</span>}
                            {pct !== null && <span className="text-theme-text-tertiary text-[10px]">{pct}%</span>}
                          </div>
                        )
                      })}
                    </>
                  )}
                  {matches.map((match: any, matchIdx: number) => (
                    <div key={matchIdx} className="text-xs text-theme-text-secondary flex flex-wrap items-center gap-1.5">
                      {match.method && (
                        <Badge tone="structural" size="sm">
                          {match.method}
                        </Badge>
                      )}
                      {match.path && (
                        <span>
                          <span className="text-theme-text-tertiary">{match.path.type || 'PathPrefix'}:</span>{' '}
                          <span className="text-theme-text-primary">{match.path.value}</span>
                        </span>
                      )}
                      {match.headers && match.headers.length > 0 && (
                        <span className="text-theme-text-tertiary">
                          headers: [{match.headers.map((h: any) => `${h.name}=${h.value}`).join(', ')}]
                        </span>
                      )}
                      {match.queryParams && match.queryParams.length > 0 && (
                        <span className="text-theme-text-tertiary">
                          query: [{match.queryParams.map((q: any) => `${q.name}=${q.value}`).join(', ')}]
                        </span>
                      )}
                      {/* Single backend inline on first match */}
                      {matchIdx === 0 && backendRefs.length === 1 && (
                        <>
                          <ArrowRight className="w-3 h-3 text-theme-text-tertiary shrink-0" />
                          <ResourceRefBadge resourceRef={toBackendRef(backendRefs[0])} onClick={onNavigate} />
                          {backendRefs[0].port && <span className="text-theme-text-tertiary">:{backendRefs[0].port}</span>}
                        </>
                      )}
                    </div>
                  ))}
                  {/* Multiple backends as aligned column below matches */}
                  {matches.length > 0 && multiBackend && (
                    backendRefs.map((b: any, bi: number) => {
                      const pct = hasWeights ? Math.round(((b.weight ?? 1) / totalWeight) * 100) : null
                      return (
                        <div key={bi} className="text-xs text-theme-text-secondary flex items-center gap-1.5 pl-1">
                          <ArrowRight className="w-3 h-3 text-theme-text-tertiary shrink-0" />
                          <ResourceRefBadge resourceRef={toBackendRef(b)} onClick={onNavigate} />
                          {b.port && <span className="text-theme-text-tertiary">:{b.port}</span>}
                          {pct !== null && <span className="text-theme-text-tertiary text-[10px]">{pct}%</span>}
                        </div>
                      )
                    })
                  )}
                </div>

                {[
                  ['Request timeout', timeouts?.request],
                  ['Backend request timeout', timeouts?.backendRequest],
                ].map(([label, value]) => value && (
                  <div key={label} className="mt-1 text-xs text-theme-text-secondary">
                    {label}: {value}{parseSpecDuration(value) === 0 && ' (disabled or maximum)'}
                  </div>
                ))}
                {retry && (
                  <div className="mt-1 text-xs text-theme-text-secondary">
                    Retries: {[
                      retry.attempts === 0 ? 'disabled' : retry.attempts != null && `up to ${retry.attempts}`,
                      retry.codes?.length > 0 && `HTTP ${retry.codes.join(', ')}`,
                      retry.backoff && `backoff ${retry.backoff}`,
                    ].filter(Boolean).join(' · ') || 'gateway defaults'}
                  </div>
                )}
                {rule.sessionPersistence && (
                  <div className="mt-1 text-xs text-theme-text-secondary break-words">
                    Session persistence: {sessionPersistenceText(rule.sessionPersistence)}
                  </div>
                )}

                {/* Filters inline */}
                {filters.length > 0 && (
                  <div className="mt-1.5">
                    <div className="text-xs text-theme-text-secondary flex flex-wrap items-center gap-1.5">
                      <Filter className="w-3 h-3 text-theme-text-tertiary" />
                      {filters.map((filter: any, filterIdx: number) => (
                        <span key={filterIdx} className="inline-flex items-center gap-1">
                          <Badge tone="accent1" size="sm">
                            {filter.type}
                          </Badge>
                          {filter.type === 'RequestHeaderModifier' && filter.requestHeaderModifier && (
                            <span className="text-theme-text-tertiary">
                              {summarizeHeaderModifier(filter.requestHeaderModifier)}
                            </span>
                          )}
                          {filter.type === 'ResponseHeaderModifier' && filter.responseHeaderModifier && (
                            <span className="text-theme-text-tertiary">
                              {summarizeHeaderModifier(filter.responseHeaderModifier)}
                            </span>
                          )}
                          {filter.type === 'RequestRedirect' && filter.requestRedirect && (
                            <span className="text-theme-text-tertiary">
                              {filter.requestRedirect.scheme && `${filter.requestRedirect.scheme}://`}
                              {filter.requestRedirect.hostname || ''}
                              {filter.requestRedirect.port ? `:${filter.requestRedirect.port}` : ''}
                              {filter.requestRedirect.statusCode ? ` (${filter.requestRedirect.statusCode})` : ''}
                            </span>
                          )}
                          {filter.type === 'URLRewrite' && filter.urlRewrite && (
                            <span className="text-theme-text-tertiary">
                              {filter.urlRewrite.hostname && `host: ${filter.urlRewrite.hostname}`}
                              {filter.urlRewrite.path?.replacePrefixMatch && ` path: ${filter.urlRewrite.path.replacePrefixMatch}`}
                            </span>
                          )}
                          {filter.type === 'RequestMirror' && filter.requestMirror && (
                            <span className="text-theme-text-tertiary">
                              {filter.requestMirror.backendRef && <ResourceRefBadge resourceRef={toBackendRef(filter.requestMirror.backendRef)} onClick={onNavigate} />}
                              {filter.requestMirror.backendRef?.port ? `:${filter.requestMirror.backendRef.port}` : ''}
                            </span>
                          )}
                        </span>
                      ))}
                    </div>
                  </div>
                )}
              </div>
            )
          })}
        </div>
      </Section>

      {/* Parent Status */}
      {parentStatuses.length > 0 && (
        <Section title={`Parent Status (${parentStatuses.length})`} defaultExpanded>
          <div className="space-y-2">
            {parentStatuses.map((parent: any, idx: number) => {
              const ref = parent.parentRef || {}
              const conditions = parent.conditions || []
              const accepted = conditions.find((c: any) => c.type === 'Accepted')
              const resolved = conditions.find((c: any) => c.type === 'ResolvedRefs')

              return (
                <div key={`${ref.namespace || ''}-${ref.name}-${idx}`} className="card-inner">
                  <div className="text-sm font-medium text-theme-text-primary mb-1.5">
                    {ref.namespace ? `${ref.namespace}/` : ''}{ref.name || 'unknown'}
                    {ref.sectionName ? ` (${ref.sectionName})` : ''}
                  </div>
                  <div className="flex flex-wrap gap-2">
                    {accepted && (
                      <Badge severity={accepted.status === 'True' ? 'success' : 'error'}>
                        {accepted.status === 'True' ? 'Accepted' : 'Not Accepted'}
                      </Badge>
                    )}
                    {resolved && (
                      <Badge severity={resolved.status === 'True' ? 'success' : 'warning'}>
                        {resolved.status === 'True' ? 'Refs Resolved' : 'Unresolved Refs'}
                      </Badge>
                    )}
                  </div>
                  <ConditionsSection variant="plain" conditions={conditions} />
                </div>
              )
            })}
          </div>
        </Section>
      )}
    </>
  )
}

function summarizeHeaderModifier(modifier: any): string {
  const parts: string[] = []
  if (modifier.set?.length) parts.push(`set: ${modifier.set.map((h: any) => h.name).join(', ')}`)
  if (modifier.add?.length) parts.push(`add: ${modifier.add.map((h: any) => h.name).join(', ')}`)
  if (modifier.remove?.length) parts.push(`remove: ${modifier.remove.join(', ')}`)
  return parts.join('; ')
}
