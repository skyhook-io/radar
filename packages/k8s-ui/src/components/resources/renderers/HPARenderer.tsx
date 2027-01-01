import type { ReactNode } from 'react'
import { Activity, Cpu } from 'lucide-react'
import { clsx } from 'clsx'
import { Section, PropertyList, Property, ConditionsSection, ResourceLink, LabelSelectorDisplay, type ConditionTone } from '../../ui/drawer-components'
import { Badge } from '../../ui/Badge'
import { objectReferenceToResourceRef, apiVersionToGroup } from '../../../utils/navigation'
import { parseQuantity } from '../../../utils/format'
import type { ResourceRef } from '../../../types'
import { TimeValue } from '../../ui/ScheduleValue'
import { HPADiagnosisSummary } from '../HPADiagnosisSummary'
import type { HPADiagnosis, HPAMetricSizing } from '../../../types'
import { TRANSITION_BAR } from '../../../utils/animation'

interface HPARendererProps {
  data: any
  onNavigate?: (ref: ResourceRef) => void
  hpaDiagnosis?: HPADiagnosis
  /** Optional host-provided section rendered after Conditions — used to inject Prometheus-backed charts. */
  extraSections?: ReactNode
}

function hpaConditionTone(condition: any): ConditionTone | undefined {
  if (condition?.type === 'ScaledToZero') {
    if (condition.status === 'False') return 'ok'
    if (condition.status === 'True') return 'unknown'
    return 'unknown'
  }
  if (condition?.type !== 'ScalingLimited') return undefined
  if (condition.status === 'False') return 'ok'
  if (condition.status !== 'True') return 'unknown'

  const reason = String(condition.reason ?? '').toLowerCase()
  const message = String(condition.message ?? '').toLowerCase()
  if (reason.includes('toomany') || message.includes('maximum')) return 'warning'
  if (reason.includes('toofew') || message.includes('minimum')) return 'ok'
  return 'warning'
}

export function HPARenderer({ data, onNavigate, hpaDiagnosis, extraSections }: HPARendererProps) {
  const status = data.status || {}
  const spec = data.spec || {}
  const metrics = status.currentMetrics || []
  const namespace = data.metadata?.namespace
  const targetRef = spec.scaleTargetRef || {}
  const target = objectReferenceToResourceRef({ ...targetRef, namespace })
  const hasDiagnosisMetrics = !!hpaDiagnosis?.metrics?.length
  const objectMetrics = (spec.metrics || []).filter((metric: any) => metric.type === 'Object' && metric.object)

  return (
    <>
      {hpaDiagnosis && (
        <Section title="Diagnosis" icon={Activity} contentClassName="">
          <HPADiagnosisSummary diagnosis={hpaDiagnosis} variant="detail" />
        </Section>
      )}

      <Section title="Scaling" icon={Cpu}>
        <PropertyList>
          <Property label="Target" value={
            targetRef.name ? (target ? (
              <ResourceLink {...target} label={`${targetRef.kind}/${targetRef.name}`} onNavigate={onNavigate} />
            ) : `${targetRef.kind || 'Unknown kind'}/${targetRef.name}`) : undefined
          } />
          <Property label="Current" value={status.currentReplicas} />
          <Property label="Desired" value={status.desiredReplicas} />
          <Property label="Min" value={spec.minReplicas ?? 1} />
          <Property label="Max" value={spec.maxReplicas} />
          {status.lastScaleTime && <Property label="Last Scale" value={<TimeValue timestamp={status.lastScaleTime} />} />}
        </PropertyList>
      </Section>

      {hpaDiagnosis?.metrics && hpaDiagnosis.metrics.length > 0 && (
        <Section title="Metrics" defaultExpanded contentClassName="">
          <div className="space-y-2">
            {hpaDiagnosis.metrics.map((metric, index) => (
              <div key={`${metric.type}-${metric.name}-${index}`} className="card-inner">
                <div className="flex flex-wrap items-center justify-between gap-2 text-sm">
                  <div>
                    <div className="font-medium text-theme-text-primary break-words">{spec.metrics?.[index]?.type === 'Object' ? spec.metrics[index].object.metric.name : metric.name}</div>
                    <div className="text-xs text-theme-text-tertiary">{metric.type}</div>
                  </div>
                  <div className="flex flex-wrap items-center gap-2 text-xs text-theme-text-secondary">
                    {metric.current && <span>Current {metric.current}</span>}
                    {metric.target && <span>Target {metric.target}</span>}
                    <Badge severity={metric.status === 'ok' ? 'success' : metric.status === 'missing' ? 'warning' : 'neutral'} size="sm">
                      {metric.status.replace(/_/g, ' ')}
                    </Badge>
                  </div>
                </div>
                {metric.sizing && <HPAMetricSizingLine sizing={metric.sizing} />}
                {spec.metrics?.[index]?.type === 'Object' && (
                  <div className="mt-2">
                    <HPAObjectMetricSource object={spec.metrics[index].object} namespace={namespace} onNavigate={onNavigate} />
                  </div>
                )}
              </div>
            ))}
          </div>
        </Section>
      )}

      {!hpaDiagnosis?.metrics?.length && metrics.length > 0 && (
        <Section title="Metrics" defaultExpanded contentClassName="">
          <div className="space-y-3">
            {metrics.map((metric: any, i: number) => {
              const current = metric.resource?.current?.averageUtilization || metric.resource?.current?.averageValue
              const target = spec.metrics?.[i]?.resource?.target?.averageUtilization || spec.metrics?.[i]?.resource?.target?.averageValue
              return (
                <div key={i} className="card-inner">
                  <div className="flex items-center justify-between text-sm">
                    <span className="text-theme-text-primary">{metric.resource?.name || metric.type}</span>
                    <span className="text-theme-text-secondary">{current}{typeof current === 'number' ? '%' : ''} / {target}{typeof target === 'number' ? '%' : ''}</span>
                  </div>
                  {typeof current === 'number' && typeof target === 'number' && (
                    <div className="mt-2 h-2 bg-theme-hover rounded overflow-hidden">
                      <div
                        className={clsx(
                          'h-full',
                          TRANSITION_BAR,
                          current > target ? 'bg-red-500' : current > target * 0.8 ? 'bg-yellow-500' : 'bg-green-500'
                        )}
                        style={{ width: `${Math.min(100, (current / target) * 100)}%` }}
                      />
                    </div>
                  )}
                </div>
              )
            })}
          </div>
        </Section>
      )}

      {!hasDiagnosisMetrics && objectMetrics.length > 0 && (
        <Section title="Object metric sources" defaultExpanded contentClassName="">
          <div className="space-y-3">
            {objectMetrics.map((metric: any, i: number) => (
              <div key={`${metric.object.metric.name}-${i}`} className="card-inner">
                <HPAObjectMetricSource object={metric.object} namespace={namespace} onNavigate={onNavigate} showMetric />
              </div>
            ))}
          </div>
        </Section>
      )}

      <HPABehaviorSection behavior={spec.behavior} />

      <ConditionsSection conditions={status.conditions} getConditionTone={hpaConditionTone} />

      {extraSections}
    </>
  )
}

function HPAObjectMetricSource({ object, namespace, onNavigate, showMetric = false }: {
  object: any
  namespace?: string
  onNavigate?: (ref: ResourceRef) => void
  showMetric?: boolean
}) {
  const described = object.describedObject || {}
  const namespaceMetric = described.kind === 'Namespace' && apiVersionToGroup(described.apiVersion) === ''
  const name = namespaceMetric ? namespace : described.name
  const source = objectReferenceToResourceRef({ ...described, name, namespace })
  return (
    <PropertyList>
      {showMetric && <Property label="Metric" value={object.metric.name} />}
      <Property label="Object" value={source ? (
        <ResourceLink {...source} label={`${described.kind}/${name}`} onNavigate={onNavigate} />
      ) : described.name ? `${described.kind || 'Unknown kind'}/${described.name}` : undefined} />
      {source?.group && <Property label="API Group" value={source.group} />}
      {object.metric.selector && <Property label="Selector" value={<LabelSelectorDisplay selector={object.metric.selector} />} />}
      {namespaceMetric && <Property label="Scope" value="This HPA's namespace" />}
    </PropertyList>
  )
}

function HPAMetricSizingLine({ sizing }: { sizing: HPAMetricSizing }) {
  const amount = (value?: string, partial?: boolean) => value || (partial ? 'not set on every container' : 'none')
  const from = sizing.source === 'pod' ? 'newest pod' : 'pod template'
  return (
    <div className="mt-1.5 flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-theme-text-secondary">
      <span>
        {sizing.container ? `Container ${sizing.container} in the ${from}` : `${from[0].toUpperCase()}${from.slice(1)}`}: request {amount(sizing.request, sizing.requestPartial)} · limit {amount(sizing.limit, sizing.limitPartial)}
      </span>
      {sizing.targetAmount && (
        <span className="text-theme-text-tertiary">
          Target {sizing.targetAmount} per {sizing.container ? 'container' : 'pod'}
          {sizing.requestMultiple !== undefined && <> ≈ {sizing.requestMultiple}× the request</>}
        </span>
      )}
      {sizing.targetAtOrAboveLimit && <Badge severity="warning" size="sm">target at or above the limit</Badge>}
    </div>
  )
}

// Once spec.behavior is set, the API server fills in whatever it leaves out, so
// a stored default can't be told from the same value written by hand. The
// scale-down window is the exception: it stays the controller's own setting,
// which Radar can't read; 5m is its default.
const DEFAULT_POLICIES = { scaleUp: ['100% per 15s', '4 pods per 15s'], scaleDown: ['100% per 15s'] }
const DEFAULT_WINDOW = { scaleUp: 0, scaleDown: 300 }

const UNSET_BEHAVIOR = {
  scaleUp: 'At each check, up to double the replicas, or up to 4 if that is more',
  scaleDown: 'No rate limit',
} as const

const seconds = (s: number) => (s >= 60 && s % 60 === 0 ? `${s / 60}m` : `${s}s`)

function formatPolicy(p: { type: string; value: number; periodSeconds: number }): string {
  const amount = p.type === 'Percent' ? `${p.value}%` : `${p.value} pod${p.value === 1 ? '' : 's'}`
  return `${amount} per ${seconds(p.periodSeconds)}`
}

// Tolerance is a ratio the API server writes as a quantity: 0.05 comes back as "50m".
function formatTolerance(tolerance: string | number): string {
  const ratio = parseQuantity(tolerance)
  return ratio === null ? String(tolerance) : `${Number((ratio * 100).toFixed(2))}%`
}

function Defaulted({ by = 'Kubernetes' }: { by?: string }) {
  return <span className="text-theme-text-tertiary"> ({by} default)</span>
}

function HPABehaviorSection({ behavior }: { behavior?: any }) {
  const row = (direction: 'scaleUp' | 'scaleDown') => {
    const set = behavior?.[direction] ?? {}
    const policies: string[] = (set.policies ?? []).map(formatPolicy)
    const rule = !behavior ? UNSET_BEHAVIOR[direction]
      : policies.length > 1 ? `${policies.join(' or ')}, whichever allows ${set.selectPolicy === 'Min' ? 'less' : 'more'}`
      : policies[0]
    const defaultRule = !behavior || (set.selectPolicy !== 'Min' && [...policies].sort().join() === DEFAULT_POLICIES[direction].join())
    const window = set.stabilizationWindowSeconds ?? DEFAULT_WINDOW[direction]
    const windowDefault = direction === 'scaleUp' ? window === 0 && 'Kubernetes' : set.stabilizationWindowSeconds === undefined && 'controller'
    const value = set.selectPolicy === 'Disabled' ? 'Disabled' : (
      <span>
        {rule}{defaultRule && <Defaulted />}
        {/* Without spec.behavior one window covers both directions; it is shown on scale-down. */}
        {(behavior || direction === 'scaleDown') && <>
          {' · '}stabilization window {window > 0 ? seconds(window) : 'none'}
          {windowDefault && <Defaulted by={windowDefault} />}
        </>}
        {/* Unset tolerance means the controller's own setting, which Radar can't read. */}
        {set.tolerance !== undefined && <> · tolerance {formatTolerance(set.tolerance)}</>}
      </span>
    )
    return <Property label={direction === 'scaleUp' ? 'Scale up' : 'Scale down'} value={value} />
  }
  const waits = (direction: 'scaleUp' | 'scaleDown') =>
    behavior?.[direction]?.selectPolicy !== 'Disabled' && (behavior?.[direction]?.stabilizationWindowSeconds ?? DEFAULT_WINDOW[direction]) > 0
  const controllerWindow = waits('scaleDown') && behavior?.scaleDown?.stabilizationWindowSeconds === undefined
  const notes = [
    !behavior && 'Each check follows the highest recommendation from its window, up or down: after a spike, replicas can keep rising, and drop only once the spike is older than the window.',
    behavior && waits('scaleDown') && 'Scaling down follows the highest recommendation within its window.',
    behavior && waits('scaleUp') && 'Scaling up follows the lowest recommendation within its window.',
    controllerWindow && 'This HPA sets no scale-down window, so the cluster\'s HPA controller decides it: 5m unless changed there.',
  ].filter(Boolean)
  return (
    <Section title="Behavior" defaultExpanded={true}>
      <PropertyList>
        {row('scaleUp')}
        {row('scaleDown')}
      </PropertyList>
      {notes.length > 0 && <div className="mt-1 text-xs text-theme-text-tertiary">{notes.join(' ')}</div>}
    </Section>
  )
}
