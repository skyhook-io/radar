import type { ResourceRef } from '../../../types'
import { Cpu } from 'lucide-react'
import { Section, PropertyList, Property, ConditionsSection, AlertBanner, ResourceLink, useOperationalIssuesShown } from '../../ui/drawer-components'
import {
  getScaledJobStatus,
  getScaledJobTarget,
  getScaledJobStrategy,
  getScaledJobTriggers,
  kedaConditionTone,
} from '../resource-utils-keda'
import { KedaPauseNotice } from './KedaPauseNotice'

interface KedaScaledJobRendererProps {
  data: any
  onNavigate?: (ref: ResourceRef) => void
}

export function KedaScaledJobRenderer({ data, onNavigate }: KedaScaledJobRendererProps) {
  const status = data.status || {}
  const spec = data.spec || {}
  const ttl = spec.jobTargetRef?.ttlSecondsAfterFinished
  const conditions = status.conditions || []

  const jobStatus = getScaledJobStatus(data)
  const isNotReady = jobStatus.level === 'unhealthy'
  const operationalIssuesShown = useOperationalIssuesShown()
  const readyCond = conditions.find((c: any) => c.type === 'Ready')
  const triggers = getScaledJobTriggers(data)

  return (
    <>
      {/* Problem alert */}
      {isNotReady && !operationalIssuesShown && (
        <AlertBanner
          variant="error"
          title="ScaledJob Not Ready"
          message={readyCond?.message || 'The ScaledJob is not in a ready state.'}
        />
      )}

      <KedaPauseNotice data={data} />

      {/* Job Target section */}
      <Section title="Job Scaling" icon={Cpu}>
        <PropertyList>
          <Property label="Job Target" value={getScaledJobTarget(data)} />
          <Property label="Strategy" value={getScaledJobStrategy(data)} />
          {spec.pollingInterval !== undefined && (
            <Property label="Polling Interval" value={`${spec.pollingInterval}s`} />
          )}
          {spec.successfulJobsHistoryLimit !== undefined && (
            <Property label="Success History" value={String(spec.successfulJobsHistoryLimit)} />
          )}
          {spec.failedJobsHistoryLimit !== undefined && (
            <Property label="Failure History" value={String(spec.failedJobsHistoryLimit)} />
          )}
          {ttl != null && <Property label="TTL After Finish" value={`${ttl}s`} />}
          {spec.minReplicaCount !== undefined && (
            <Property label="Min Replicas" value={String(spec.minReplicaCount)} />
          )}
          {spec.maxReplicaCount !== undefined && (
            <Property label="Max Replicas" value={String(spec.maxReplicaCount)} />
          )}
        </PropertyList>
      </Section>

      {/* Triggers section */}
      {triggers.length > 0 && (
        <Section title={`Triggers (${triggers.length})`} defaultExpanded>
          <div className="space-y-2">
            {triggers.map((trigger, i) => (
              <div key={i} className="card-inner">
                <div className="flex flex-wrap items-center gap-2 text-sm">
                  <span className="text-theme-text-primary font-medium">{trigger.type}</span>
                  {trigger.name && (
                    <span className="text-theme-text-tertiary">({trigger.name})</span>
                  )}
                  {trigger.metricType && <span className="text-theme-text-secondary">{trigger.metricType}</span>}
                  {trigger.authenticationRef?.name && (
                    <ResourceLink
                      name={trigger.authenticationRef.name}
                      kind={trigger.authenticationRef.kind || 'TriggerAuthentication'}
                      group="keda.sh"
                      namespace={trigger.authenticationRef.kind === 'ClusterTriggerAuthentication' ? '' : data.metadata?.namespace}
                      label={`auth: ${trigger.authenticationRef.name}`}
                      className="badge-sm bg-theme-hover break-all"
                      onNavigate={onNavigate}
                    />
                  )}
                </div>
                {trigger.metadata && Object.keys(trigger.metadata).length > 0 && (
                  <div className="mt-1 flex flex-wrap gap-1">
                    {Object.entries(trigger.metadata).map(([k, v]) => (
                      <span key={k} className="badge-sm bg-theme-hover text-theme-text-secondary">
                        {k}: {v}
                      </span>
                    ))}
                  </div>
                )}
              </div>
            ))}
          </div>
        </Section>
      )}

      <ConditionsSection conditions={conditions} getConditionTone={kedaConditionTone(data)} />
    </>
  )
}
