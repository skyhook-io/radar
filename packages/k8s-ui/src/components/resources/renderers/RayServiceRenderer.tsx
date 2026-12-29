import type { ReactNode } from 'react'
import { Activity, GitBranch, Info } from 'lucide-react'
import type { ResourceRef } from '../../../types'
import { Badge, type BadgeSeverity } from '../../ui/Badge'
import { Tooltip } from '../../ui/Tooltip'
import { AlertBanner, ConditionsSection, type ConditionTone, Property, PropertyList, ResourceLink, Section } from '../../ui/drawer-components'
import { isRayObservationStale, isRayServiceConditionStale } from '../resource-utils-ray'

export interface RayServiceRendererProps {
  data: any
  onNavigate?: (ref: ResourceRef) => void
  runtimeEvidence?: Partial<Record<'active' | 'pending', ReactNode>>
}

const visibleEntries = 20

export function serveStateSeverity(state?: string): BadgeSeverity {
  if (state === 'RUNNING' || state === 'HEALTHY') return 'success'
  if (state === 'DEPLOY_FAILED' || state === 'UNHEALTHY') return 'error'
  if (['DEPLOYING', 'UPDATING', 'UPSCALING', 'DOWNSCALING', 'DELETING'].includes(state ?? '')) return 'warning'
  return 'neutral'
}

function orderedStatuses(statuses: Record<string, any> = {}) {
  const rank = (status?: string) => {
    const severity = serveStateSeverity(status)
    return severity === 'error' ? 0 : severity === 'neutral' ? 1 : severity === 'warning' ? 2 : 3
  }
  const entryRank = (entry: any) => Math.min(rank(entry.status), ...Object.values(entry.serveDeploymentStatuses ?? {}).map((deployment: any) => rank(deployment.status)))
  return Object.entries(statuses).sort(([a, av], [b, bv]) => entryRank(av) - entryRank(bv) || a.localeCompare(b))
}

export function rayServiceConditionTone(condition: any): ConditionTone {
  if (!['True', 'False'].includes(condition.status)) return 'unknown'
  if (condition.type === 'Ready') return condition.status === 'True' ? 'ok' : 'warning'
  if (['UpgradeInProgress', 'RollbackInProgress', 'Suspending'].includes(condition.type)) return condition.status === 'True' ? 'warning' : 'unknown'
  return 'unknown'
}

function NativeState({ name, data }: { name: string; data: any }) {
  return <>
    <div className="grid grid-cols-[minmax(0,1fr)_auto] items-start gap-3">
      <span className="break-words text-sm font-medium text-theme-text-primary">{name}</span>
      <Badge severity={serveStateSeverity(data.status)} size="sm">{data.status || 'Not reported'}</Badge>
    </div>
    {data.message && <p className="mt-1 whitespace-pre-wrap break-words text-sm text-theme-text-secondary">{data.message}</p>}
  </>
}

function ServeApplications({ slot }: { slot: any }) {
  const apps = orderedStatuses(slot.applicationStatuses)
  return <div className="mt-3 space-y-3">
    {apps.length === 0 ? <p className="text-sm text-theme-text-secondary">Application status is not reported for this revision. During a NewCluster upgrade, the active application map can be cleared while its endpoint still serves requests.</p>
      : apps.slice(0, visibleEntries).map(([name, app]) => {
        const deployments = orderedStatuses(app.serveDeploymentStatuses)
        return <div className="card-inner min-w-0" key={name}>
          <NativeState name={name} data={app} />
          <div className="mt-3 space-y-2 border-t border-theme-border pt-2">
            <p className="text-xs text-theme-text-tertiary">Serve deployments{deployments.length > 0 ? ` (${deployments.length})` : ''}</p>
            {deployments.slice(0, visibleEntries).map(([deployment, state]) => <div className="min-w-0" key={deployment}><NativeState name={deployment} data={state} /></div>)}
            {deployments.length === 0 && <p className="text-sm text-theme-text-secondary">Deployment status is not reported.</p>}
            {deployments.length > visibleEntries && <p className="text-xs text-theme-text-tertiary">Showing {visibleEntries} of {deployments.length} deployments, failures first. See YAML for the full list.</p>}
          </div>
        </div>
      })}
    {apps.length > visibleEntries && <p className="text-xs text-theme-text-tertiary">Showing {visibleEntries} of {apps.length} applications, failures first. See YAML for the full list.</p>}
  </div>
}

export function RayServiceRenderer({ data, onNavigate, runtimeEvidence }: RayServiceRendererProps) {
  const status = data.status ?? {}
  const conditions = status.conditions ?? []
  const generation = data.metadata?.generation
  const hasObservedGeneration = status.observedGeneration != null
  const suspended = data.spec?.suspend === true && conditions.some((condition: any) => condition.type === 'Suspended' && condition.status === 'True')
  const behind = isRayObservationStale(generation, status.observedGeneration)
  const ready = conditions.find((condition: any) => condition.type === 'Ready')
  const readyStale = isRayServiceConditionStale(data, ready)
  const readyLabel = ready?.status === 'True' ? 'Ready' : ready?.status === 'False' ? 'Not ready' : ready ? 'Unknown' : 'Not reported'
  const slots = (['active', 'pending'] as const).filter(slot => status[`${slot}ServiceStatus`]?.rayClusterName)
  const hasReportedStatus = conditions.length > 0 || status.numServeEndpoints != null || slots.length > 0 || Boolean(status.serviceStatus)
  return <>
    {behind && !suspended && <AlertBanner variant="info" title="Observed generation differs" message={`Specification generation ${generation}; controller reports observed generation ${status.observedGeneration}. KubeRay can retain this value during suspension or terminal failure; conditions below preserve its reported state.`} />}
    {behind && suspended && <p className="mb-3 text-sm text-theme-text-secondary">Reconciliation is paused while suspended; the controller may retain an earlier observed generation.</p>}
    <Section title="Serving and Rollout" icon={Activity} defaultExpanded>
      <PropertyList>
        <Property
          label={
            <span className="inline-flex items-center gap-1">
              <span>Proxy Readiness</span>
              <Tooltip content="Ready means Serve proxy endpoints are reported. Individual applications may still be deploying or failing." delay={150}>
                <span tabIndex={0} role="img" className="inline-flex cursor-help rounded text-theme-text-tertiary hover:text-theme-text-secondary focus:outline-none focus:ring-1 focus:ring-accent" aria-label="Ready means Serve proxy endpoints are reported. Individual applications may still be deploying or failing.">
                  <Info className="h-3 w-3" aria-hidden="true" />
                </span>
              </Tooltip>
            </span>
          }
          value={<Badge severity={readyStale ? 'neutral' : ready?.status === 'True' ? 'success' : ready?.status === 'False' ? 'warning' : 'neutral'}>{readyLabel}{readyStale ? ' (stale)' : ''}</Badge>}
        />
        {ready?.reason && <Property label="Readiness Reason" value={ready.reason} />}
        {status.numServeEndpoints != null && (
          <Property
            label={
              <span className="inline-flex items-center gap-1">
                <span>Reported Serve Endpoints</span>
                <Tooltip content="Counts span active and pending revisions." delay={150}>
                  <span tabIndex={0} role="img" className="inline-flex cursor-help rounded text-theme-text-tertiary hover:text-theme-text-secondary focus:outline-none focus:ring-1 focus:ring-accent" aria-label="Counts span active and pending revisions.">
                    <Info className="h-3 w-3" aria-hidden="true" />
                  </span>
                </Tooltip>
              </span>
            }
            value={status.numServeEndpoints}
          />
        )}
        <Property
          label={
            <span className="inline-flex items-center gap-1">
              <span>Suspension Requested</span>
              <Tooltip content="Suspension is complete only when the controller reports Suspended." delay={150}>
                <span tabIndex={0} role="img" className="inline-flex cursor-help rounded text-theme-text-tertiary hover:text-theme-text-secondary focus:outline-none focus:ring-1 focus:ring-accent" aria-label="Suspension is complete only when the controller reports Suspended.">
                  <Info className="h-3 w-3" aria-hidden="true" />
                </span>
              </Tooltip>
            </span>
          }
          value={data.spec?.suspend === true ? 'Yes' : 'No'}
        />
        <Property label="Declared Upgrade Strategy" value={data.spec?.upgradeStrategy?.type || 'Not specified'} />
        {conditions.filter((condition: any) => ['UpgradeInProgress', 'RollbackInProgress', 'Suspending', 'Suspended'].includes(condition.type) && condition.status === 'True').map((condition: any) => <Property key={condition.type} label={condition.type} value={<Badge severity={isRayServiceConditionStale(data, condition) ? 'neutral' : condition.type === 'Suspended' ? 'info' : 'warning'}>{condition.reason || 'True'}{isRayServiceConditionStale(data, condition) ? ' (stale)' : ''}</Badge>} />)}
      </PropertyList>
      {!behind && !hasObservedGeneration && hasReportedStatus && (
        <div className="mt-2">
          <Tooltip content="Controller did not report observedGeneration, so status cannot be verified against the current spec." delay={150}>
            <span tabIndex={0} className="inline-flex cursor-help rounded focus:outline-none focus:ring-1 focus:ring-accent">
              <Badge severity="neutral" size="sm">Status freshness unknown</Badge>
            </span>
          </Tooltip>
        </div>
      )}
      {ready?.message && <p className="mt-2 whitespace-pre-wrap break-words text-sm text-theme-text-secondary">{ready.message}</p>}
    </Section>
    {slots.length === 0 && <Section title="Runtime Revisions" icon={GitBranch} defaultExpanded><p className="text-sm text-theme-text-secondary">No named runtime revision is reported.</p></Section>}
    {slots.map(role => {
      const slot = status[`${role}ServiceStatus`]
      return <Section key={role} title={`${role === 'active' ? 'Active' : 'Pending'} Revision`} icon={GitBranch} defaultExpanded>
        <div className="min-w-0 break-all [&_button]:text-left"><ResourceLink kind="rayclusters" group="ray.io" namespace={data.metadata?.namespace} name={slot.rayClusterName} onNavigate={onNavigate} /></div>
        {runtimeEvidence?.[role] ?? <p className="mt-2 text-sm text-theme-text-secondary">Open the RayCluster for its directly observed runtime status.</p>}
        {(slot.targetCapacity != null || slot.trafficRoutedPercent != null) && <div className="mt-3">
          <PropertyList>
            {slot.targetCapacity != null && (
              <Property
                label={
                  <span className="inline-flex items-center gap-1">
                    <span>Serve Target Capacity</span>
                    <Tooltip content="Scales Serve replica targets." delay={150}>
                      <span tabIndex={0} role="img" className="inline-flex cursor-help rounded text-theme-text-tertiary hover:text-theme-text-secondary focus:outline-none focus:ring-1 focus:ring-accent" aria-label="Scales Serve replica targets.">
                        <Info className="h-3 w-3" aria-hidden="true" />
                      </span>
                    </Tooltip>
                  </span>
                }
                value={`${slot.targetCapacity}%`}
              />
            )}
            {slot.trafficRoutedPercent != null && (
              <Property
                label={
                  <span className="inline-flex items-center gap-1">
                    <span>Configured Traffic Share</span>
                    <Tooltip content="Configured route weight across revisions, not measured requests." delay={150}>
                      <span tabIndex={0} role="img" className="inline-flex cursor-help rounded text-theme-text-tertiary hover:text-theme-text-secondary focus:outline-none focus:ring-1 focus:ring-accent" aria-label="Configured route weight across revisions, not measured requests.">
                        <Info className="h-3 w-3" aria-hidden="true" />
                      </span>
                    </Tooltip>
                  </span>
                }
                value={`${slot.trafficRoutedPercent}%`}
              />
            )}
          </PropertyList>
        </div>}
        <ServeApplications slot={slot} />
      </Section>
    })}
    <ConditionsSection conditions={conditions} getConditionTone={condition => isRayServiceConditionStale(data, condition) ? 'unknown' : rayServiceConditionTone(condition)} defaultExpanded />
  </>
}
