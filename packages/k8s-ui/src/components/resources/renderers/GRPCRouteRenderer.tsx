import { Globe, ArrowRight, Network, Filter } from 'lucide-react'
import { Section, PropertyList, Property, ConditionsSection, AlertBanner, ResourceRefBadge, useOperationalIssuesShown } from '../../ui/drawer-components'
import { sessionPersistenceText } from '../resource-utils-gateway'
import { Badge } from '../../ui/Badge'
import type { ResourceRef } from '../../../types'
import { gatewayBackendResourceRef, gatewayParentResourceRef } from '../../../utils/gateway-references'
import { concreteHostname } from '../../../utils/host-url'
import { HostLinkActions } from '../../ui/HostLinkActions'

interface GRPCRouteRendererProps {
  data: any
  onNavigate?: (ref: ResourceRef) => void
}

export function GRPCRouteRenderer({ data, onNavigate }: GRPCRouteRendererProps) {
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

  const firstParentConditions = parentStatuses.length > 0
    ? parentStatuses[0].conditions
    : undefined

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
                    const copyable = concreteHostname(h)
                    return (
                      <div key={h} className="flex max-w-full items-center gap-1">
                        <Badge tone="structural" className="min-w-0 break-all">{h}</Badge>
                        {copyable && <HostLinkActions hostname={copyable} />}
                      </div>
                    )
                  })}
                </div>
              ) : (
                <span className="text-xs text-theme-text-tertiary">Any</span>
              )
            }
          />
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

      <Section title={`Rules (${rules.length})`} icon={Network} defaultExpanded>
        <div className="space-y-1.5">
          {rules.map((rule: any, ruleIdx: number) => {
            const matches = rule.matches || []
            const backendRefs = rule.backendRefs || []
            const filters = rule.filters || []
            const totalWeight = backendRefs.reduce((sum: number, b: any) => sum + (b.weight ?? 1), 0)
            const hasWeights = backendRefs.length > 1 && backendRefs.some((b: any) => b.weight !== undefined)
            const multiBackend = backendRefs.length > 1

            return (
              <div key={ruleIdx} className="card-inner">
                <div className="text-xs font-medium text-theme-text-tertiary mb-1.5">
                  Rule {ruleIdx + 1}
                </div>

                {/* gRPC matches → backends */}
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
                        <>
                          {match.method.type && match.method.type !== 'Exact' && (
                            <Badge tone="accent1" size="sm">{match.method.type}</Badge>
                          )}
                          {match.method.service && (
                            <span>
                              <span className="text-theme-text-primary font-medium">{match.method.service}</span>
                              {match.method.method && <span className="text-theme-text-tertiary">/{match.method.method}</span>}
                            </span>
                          )}
                          {!match.method.service && match.method.method && (
                            <span><span className="text-theme-text-tertiary">*/</span><span className="text-theme-text-primary">{match.method.method}</span></span>
                          )}
                        </>
                      )}
                      {match.headers && match.headers.length > 0 && (
                        <span className="text-theme-text-tertiary">
                          headers: [{match.headers.map((h: any) => `${h.name}=${h.value}`).join(', ')}]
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

                {rule.sessionPersistence && (
                  <div className="mt-1 text-xs text-theme-text-secondary break-words">
                    Session persistence: {sessionPersistenceText(rule.sessionPersistence)}
                  </div>
                )}

                {/* Filters */}
                {filters.length > 0 && (
                  <div className="mt-1.5">
                    <div className="text-xs text-theme-text-secondary flex flex-wrap items-center gap-1.5">
                      <Filter className="w-3 h-3 text-theme-text-tertiary" />
                      {filters.map((filter: any, filterIdx: number) => (
                        <Badge key={filterIdx} tone="accent1" size="sm">
                          {filter.type}
                        </Badge>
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
                  {accepted?.message && accepted.status === 'False' && (
                    <div className="text-xs text-theme-text-tertiary mt-1">{accepted.message}</div>
                  )}
                </div>
              )
            })}
          </div>
        </Section>
      )}

      <ConditionsSection conditions={firstParentConditions} />
    </>
  )
}
