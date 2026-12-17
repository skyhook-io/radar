import { Globe, Radio, Lock } from 'lucide-react'
import { clsx } from 'clsx'
import { Section, PropertyList, Property, ConditionsSection, AlertBanner, ResourceLink } from '../../ui/drawer-components'
import { BADGE_INACTIVE } from '../../../utils/badge-colors'
import { Badge } from '../../ui/Badge'
import type { GatewayRouteStatus } from '../../../utils/gateway-references'

interface GatewayRendererProps {
  data: any
  onNavigate?: (ref: { kind: string; namespace: string; name: string }) => void
  /** Routes that name this Gateway, from their own status. Undefined when the
   *  host didn't read them; the listeners then show only their counts. */
  routeStatuses?: GatewayRouteStatus[]
  /** How many of those routes could not be read, so the lists are partial. */
  routeReadFailures?: number
}

const ROUTE_STATE: Record<GatewayRouteStatus['state'], { severity: 'success' | 'error' | 'warning' | 'neutral'; label: string }> = {
  accepted: { severity: 'success', label: 'Accepted' },
  rejected: { severity: 'error', label: 'Rejected' },
  unresolved: { severity: 'warning', label: 'Unresolved refs' },
  unreported: { severity: 'neutral', label: 'No status' },
}

// A listener's first failing condition, cause first.
function listenerProblem(conditions: any[]): any {
  for (const [type, failing] of [['Conflicted', 'True'], ['ResolvedRefs', 'False'], ['Accepted', 'False'], ['Programmed', 'False']]) {
    const c = conditions.find((x: any) => x.type === type)
    if (c?.status === failing) return c
  }
  return undefined
}

function RouteStatusList({ statuses, onNavigate, showTarget }: { statuses: GatewayRouteStatus[]; onNavigate?: GatewayRendererProps['onNavigate']; showTarget?: boolean }) {
  return (
    <div className="mt-2 space-y-1">
      {statuses.map((s, i) => (
        <div key={`${s.route.kind}/${s.route.namespace}/${s.route.name}/${i}`} className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-xs">
          <Badge severity={ROUTE_STATE[s.state].severity} size="sm">{ROUTE_STATE[s.state].label}</Badge>
          <ResourceLink {...s.route} label={`${s.route.kind} ${s.route.namespace}/${s.route.name}`} onNavigate={onNavigate} />
          {showTarget && <span className="text-theme-text-tertiary">{s.listener !== undefined ? `listener ${s.listener}` : `port ${s.port}`}</span>}
          {(s.reason || s.message) && (
            <span className="text-theme-text-tertiary">{[s.reason, s.message].filter(Boolean).join(': ')}</span>
          )}
        </div>
      ))}
    </div>
  )
}

export function GatewayRenderer({ data, onNavigate, routeStatuses, routeReadFailures }: GatewayRendererProps) {
  const spec = data.spec || {}
  const status = data.status || {}
  const conditions = status.conditions || []
  const listeners = spec.listeners || []
  const statusListeners = status.listeners || []
  // A port-only parentRef attaches to every listener on that port.
  const routesOn = (listener: any) => routeStatuses?.filter(r => r.listener !== undefined ? r.listener === listener.name : r.port !== undefined && r.port === Number(listener.port)) ?? []
  const anyListenerRoutes = routeStatuses?.filter(r => r.listener === undefined && r.port === undefined) ?? []
  const unmatchedRoutes = routeStatuses?.filter(r => r.listener !== undefined ? !listeners.some((l: any) => l.name === r.listener) : r.port !== undefined && !listeners.some((l: any) => Number(l.port) === r.port)) ?? []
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

  // Helper to find status for a listener by name
  function getListenerStatus(name: string) {
    return statusListeners.find((sl: any) => sl.name === name)
  }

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

      {/* Listeners section */}
      <Section title={`Listeners (${listeners.length})`} icon={Radio} defaultExpanded>
        {(routeReadFailures ?? 0) > 0 && (
          <AlertBanner variant="warning" className="mb-2" title={`${routeReadFailures} route${routeReadFailures === 1 ? '' : 's'} naming this Gateway could not be read`} message="The route lists below are incomplete." />
        )}
        <div className="space-y-3">
          {listeners.map((listener: any) => {
            const listenerStatus = getListenerStatus(listener.name)
            const listenerConditions = listenerStatus?.conditions || []
            const listenerAccepted = listenerConditions.find((c: any) => c.type === 'Accepted')
            const listenerConflicted = listenerConditions.find((c: any) => c.type === 'Conflicted')
            const listenerResolvedRefs = listenerConditions.find((c: any) => c.type === 'ResolvedRefs')
            const isListenerAccepted = listenerAccepted?.status === 'True'
            const isListenerNotAccepted = listenerAccepted?.status === 'False'
            const isConflicted = listenerConflicted?.status === 'True'
            const hasUnresolvedRefs = listenerResolvedRefs?.status === 'False'
            const isHTTPS = listener.protocol === 'HTTPS' || listener.protocol === 'TLS'
            const problem = listenerProblem(listenerConditions)
            const listenerRoutes = routesOn(listener)

            return (
              <div key={listener.name} className="card-inner-lg">
                <div className="flex items-center justify-between mb-2">
                  <div className="flex items-center gap-2">
                    {isHTTPS && <Lock className="w-3.5 h-3.5 text-green-400" />}
                    <span className="text-sm font-medium text-theme-text-primary">{listener.name}</span>
                    <Badge protocol={listener.protocol} size="sm">
                      {listener.protocol}:{listener.port}
                    </Badge>
                  </div>
                  <div className="flex items-center gap-1">
                    {isConflicted && (
                      <Badge severity="error" size="sm">
                        Conflicted
                      </Badge>
                    )}
                    {hasUnresolvedRefs && (
                      <Badge severity="warning" size="sm">
                        Unresolved Refs
                      </Badge>
                    )}
                    {listenerAccepted && (
                      <span className={clsx(
                        'w-4 h-4 rounded-full flex items-center justify-center text-xs shrink-0',
                        isListenerAccepted
                          ? 'status-green'
                          : isListenerNotAccepted
                            ? 'status-red'
                            : BADGE_INACTIVE
                      )}>
                        {isListenerAccepted ? '\u2713' : isListenerNotAccepted ? '\u2717' : '?'}
                      </span>
                    )}
                  </div>
                </div>

                <div className="space-y-1 text-xs text-theme-text-secondary">
                  {listener.hostname && (
                    <div>
                      <span className="text-theme-text-tertiary">Hostname: </span>
                      <span>{listener.hostname}</span>
                    </div>
                  )}

                  {isHTTPS && listener.tls && (
                    <div>
                      <span className="text-theme-text-tertiary">TLS Mode: </span>
                      <span>{listener.tls.mode || 'Terminate'}</span>
                      {listener.tls.certificateRefs?.length > 0 && (
                        <span className="ml-2">
                          <span className="text-theme-text-tertiary">Certs: </span>
                          {listener.tls.certificateRefs.map((ref: any, ci: number) => (
                            <span key={ci}>
                              {ci > 0 && ', '}
                              <ResourceLink name={ref.name} kind="secrets" namespace={ref.namespace || data.metadata?.namespace || ''} onNavigate={onNavigate} />
                            </span>
                          ))}
                        </span>
                      )}
                    </div>
                  )}

                  {listener.allowedRoutes && (
                    <div>
                      <span className="text-theme-text-tertiary">Allowed Routes: </span>
                      <span>{listener.allowedRoutes.namespaces?.from || 'Same'}</span>
                    </div>
                  )}

                  {listenerStatus && (
                    <div>
                      <span className="text-theme-text-tertiary">Attached Routes: </span>
                      <span className="text-theme-text-primary font-medium">{listenerStatus.attachedRoutes ?? 0}</span>
                    </div>
                  )}
                </div>
                {problem && (problem.reason || problem.message) && (
                  <AlertBanner variant="warning" className="mt-2" title={`${problem.type}${problem.reason ? ` ${problem.reason}` : ''}`} message={problem.message} />
                )}
                {listenerRoutes.length > 0 && <RouteStatusList statuses={listenerRoutes} onNavigate={onNavigate} />}
              </div>
            )
          })}
        </div>
      </Section>

      {anyListenerRoutes.length > 0 && (
        <Section title="Routes on any listener" defaultExpanded>
          <p className="text-xs text-theme-text-tertiary">These routes name the Gateway without a listener or port, so they attach to every listener that admits them.</p>
          <RouteStatusList statuses={anyListenerRoutes} onNavigate={onNavigate} />
        </Section>
      )}

      {unmatchedRoutes.length > 0 && (
        <Section title="Routes naming a missing listener" defaultExpanded>
          <p className="text-xs text-theme-text-tertiary">These routes ask for a listener name or port this Gateway doesn't declare.</p>
          <RouteStatusList statuses={unmatchedRoutes} onNavigate={onNavigate} showTarget />
        </Section>
      )}

      {/* Conditions */}
      <ConditionsSection conditions={conditions} />
    </>
  )
}
