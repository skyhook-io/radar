import { Cpu, Settings } from 'lucide-react'
import { Section, PropertyList, Property, ConditionsSection, AlertBanner, ResourceLink, useOperationalIssuesShown} from '../../ui/drawer-components'
import { objectReferenceToResourceRef } from '../../../utils/navigation'
import type { ResourceRef } from '../../../types'
import { TimeValue } from '../../ui/ScheduleValue'
import {
  getScaledObjectStatus,
  getScaledObjectTarget,
  getScaledObjectReplicas,
  getScaledObjectTriggers,
  getScaledObjectHpaName,
  getScaledObjectPollingInterval,
  getScaledObjectCooldownPeriod,
  getKedaPause,
  kedaConditionTone,
  kedaScalingStopped,
} from '../resource-utils-keda'
import { KedaPauseNotice } from './KedaPauseNotice'

function summarizeScalingPolicies(policies: any[] | undefined, periodSeconds?: number): string {
  if (!policies || policies.length === 0) return '-'
  return policies.map((p: any) => {
    const value = p.value ?? '?'
    const type = p.type === 'Percent' ? '%' : ` pod${value !== 1 ? 's' : ''}`
    const period = p.periodSeconds ?? periodSeconds ?? '?'
    return `max ${value}${type}/${period}s`
  }).join(', ')
}

interface KedaScaledObjectRendererProps {
  data: any
  onNavigate?: (ref: ResourceRef) => void
}

export function KedaScaledObjectRenderer({ data, onNavigate }: KedaScaledObjectRendererProps) {
  const status = data.status || {}
  const conditions = status.conditions || []

  const soStatus = getScaledObjectStatus(data)
  const triggers = getScaledObjectTriggers(data)
  const fallback = data.spec?.fallback

  // Problem detection
  const isFallback = soStatus.text === 'Fallback'
  const isNotReady = soStatus.level === 'unhealthy'
  const operationalIssuesShown = useOperationalIssuesShown()

  const readyCond = conditions.find((c: any) => c.type === 'Ready')
  const fallbackCond = conditions.find((c: any) => c.type === 'Fallback')

  return (
    <>
      {/* Problem alerts */}
      {isFallback && (
        <AlertBanner
          variant="error"
          title="Fallback Active"
          message={fallbackCond?.message || 'KEDA is using fallback replicas because triggers are failing.'}
        />
      )}
      {isNotReady && !isFallback && !operationalIssuesShown && (
        <AlertBanner
          variant="error"
          title="ScaledObject Not Ready"
          message={readyCond?.message || 'The ScaledObject is not in a ready state.'}
        />
      )}
      <KedaPauseNotice data={data} />

      {/* Scaling section */}
      <Section title="Scaling" icon={Cpu}>
        <PropertyList>
          <Property label="Target" value={(() => {
            const target = data.spec?.scaleTargetRef
            if (target?.name) {
              // KEDA documents these defaults for omitted fields; an explicit
              // target API group still belongs to the declared custom resource.
              const ref = objectReferenceToResourceRef({
                ...target,
                apiVersion: target.apiVersion || 'apps/v1',
                kind: target.kind || 'Deployment',
                namespace: data.metadata?.namespace,
              })
              return ref ? <ResourceLink {...ref} label={getScaledObjectTarget(data)} onNavigate={onNavigate} /> : getScaledObjectTarget(data)
            }
            return getScaledObjectTarget(data)
          })()} />
          <Property label="Target API" value={data.spec?.scaleTargetRef?.apiVersion || 'apps/v1'} />
          <Property label="Replica range" value={getScaledObjectReplicas(data)} />
          <Property label="Polling Interval" value={`${getScaledObjectPollingInterval(data)}s`} />
          <Property label="Cooldown Period" value={`${getScaledObjectCooldownPeriod(data)}s`} />
          <Property label="Generated HPA" value={(() => {
            const hpaName = getScaledObjectHpaName(data)
            if (hpaName && hpaName !== '-') {
              // KEDA keeps status.hpaName after deleting the HPA, and its status
              // doesn't say whether the HPA still exists.
              const note = getKedaPause(data).resumeRequested ? ' (may not be recreated yet)'
                : kedaScalingStopped(data) ? ' (usually deleted during a pause)' : ''
              return <><ResourceLink name={hpaName} kind="horizontalpodautoscalers" namespace={data.metadata?.namespace || ''} onNavigate={onNavigate} />{note}</>
            }
            return hpaName
          })()} />
          <Property label="Last Active" value={<TimeValue timestamp={data.status?.lastActiveTime} />} />
        </PropertyList>
        {fallback && (
          <div className="mt-2 pt-2 border-t border-theme-border">
            <div className="text-xs font-medium text-theme-text-secondary uppercase tracking-wider mb-1">Fallback</div>
            <PropertyList>
              <Property label="Failure Threshold" value={String(fallback.failureThreshold ?? '-')} />
              <Property label="Replicas" value={String(fallback.replicas ?? '-')} />
            </PropertyList>
          </div>
        )}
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

      {/* Advanced section */}
      {data.spec?.advanced && (
        <Section title="Advanced" icon={Settings} defaultExpanded={false}>
          <PropertyList>
            {data.spec.advanced.restoreToOriginalReplicaCount != null && (
              <Property
                label="Restore Original Replicas"
                value={data.spec.advanced.restoreToOriginalReplicaCount ? 'Yes' : 'No'}
              />
            )}
            {data.spec.advanced.horizontalPodAutoscalerConfig?.behavior?.scaleUp && (
              <Property
                label="Scale Up"
                value={summarizeScalingPolicies(
                  data.spec.advanced.horizontalPodAutoscalerConfig.behavior.scaleUp.policies,
                  data.spec.advanced.horizontalPodAutoscalerConfig.behavior.scaleUp.stabilizationWindowSeconds
                )}
              />
            )}
            {data.spec.advanced.horizontalPodAutoscalerConfig?.behavior?.scaleDown && (
              <Property
                label="Scale Down"
                value={summarizeScalingPolicies(
                  data.spec.advanced.horizontalPodAutoscalerConfig.behavior.scaleDown.policies,
                  data.spec.advanced.horizontalPodAutoscalerConfig.behavior.scaleDown.stabilizationWindowSeconds
                )}
              />
            )}
            {data.spec.advanced.horizontalPodAutoscalerConfig?.behavior?.scaleUp?.stabilizationWindowSeconds != null && (
              <Property
                label="Scale Up Stabilization"
                value={`${data.spec.advanced.horizontalPodAutoscalerConfig.behavior.scaleUp.stabilizationWindowSeconds}s`}
              />
            )}
            {data.spec.advanced.horizontalPodAutoscalerConfig?.behavior?.scaleDown?.stabilizationWindowSeconds != null && (
              <Property
                label="Scale Down Stabilization"
                value={`${data.spec.advanced.horizontalPodAutoscalerConfig.behavior.scaleDown.stabilizationWindowSeconds}s`}
              />
            )}
          </PropertyList>
        </Section>
      )}

      <ConditionsSection conditions={conditions} getConditionTone={kedaConditionTone(data)} />
    </>
  )
}
