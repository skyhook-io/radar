import { Activity, Cpu, Layers } from 'lucide-react'
import type { ResourceRef } from '../../../types'
import { healthToSeverity } from '../../../utils/badge-colors'
import { Badge } from '../../ui/Badge'
import {
  AlertBanner,
  ConditionsSection,
  type ConditionTone,
  Property,
  PropertyList,
  ResourceLink,
  Section,
} from '../../ui/drawer-components'
import {
  formatKaiQuantity,
  getKaiPodGroupMinMember,
  getKaiPodGroupQueue,
  getKaiPodGroupStatus,
  getKaiQueueAllocated,
  getKaiQueueParent,
  getKaiQueuePriority,
  getKaiQueueStatus,
} from '../resource-utils-kai'

export interface KaiQueueRendererProps {
  data: any
  onNavigate?: (ref: ResourceRef) => void
}

function formatQuotaNumber(value: any, unit: string): string {
  if (typeof value !== 'number') return '—'
  if (value === -1) return 'Unlimited'
  return `${value}${unit}`
}

function kaiQueueConditionTone(condition: any): ConditionTone {
  if (condition.type === 'Orphan') {
    if (condition.status === 'True') return 'fail'
    if (condition.status === 'False') return 'ok'
    return 'unknown'
  }
  if (condition.type === 'OverQuota') {
    if (condition.status === 'False') return 'ok'
    return 'unknown'
  }
  if (condition.status === 'True') return 'ok'
  if (condition.status === 'False') return 'warning'
  return 'unknown'
}

export function KaiQueueRenderer({ data, onNavigate }: KaiQueueRendererProps) {
  const spec = data.spec ?? {}
  const status = data.status ?? {}
  const conditions = Array.isArray(status.conditions) ? status.conditions : []
  const badge = getKaiQueueStatus(data)
  const parentQueue = getKaiQueueParent(data)
  const priority = getKaiQueuePriority(data)
  const allocated = getKaiQueueAllocated(data)
  const resources = spec.resources ?? {}
  const orphan = conditions.find((c: any) => c?.type === 'Orphan' && c?.status === 'True')
  const overQuota = conditions.find((c: any) => c?.type === 'OverQuota' && c?.status === 'True')

  const resourceRows = [
    { key: 'gpu', label: 'GPU', unit: '', spec: resources.gpu },
    { key: 'cpu', label: 'CPU', unit: 'm', spec: resources.cpu },
    { key: 'memory', label: 'Memory', unit: 'MB', spec: resources.memory },
  ].filter((r) => r.spec && typeof r.spec === 'object')

  return (
    <>
      {orphan && (
        <AlertBanner
          variant="error"
          title="Orphaned queue"
          message={orphan.message || `Parent queue ${parentQueue} does not exist.`}
        />
      )}

      {!orphan && overQuota && (
        <AlertBanner
          variant="info"
          title="Over deserved quota (borrowing)"
          message={
            overQuota.message ||
            'Allocated resources exceed deserved quota by borrowing idle capacity; workloads may be reclaimed when higher-priority queues request capacity.'
          }
        />
      )}

      <Section title="Queue" icon={Layers}>
        <PropertyList>
          <Property
            label="Status"
            value={
              <Badge severity={healthToSeverity(badge.level)} size="sm">
                {badge.text}
              </Badge>
            }
          />
          <Property
            label="Parent Queue"
            value={
              parentQueue !== '-' ? (
                <ResourceLink
                  name={parentQueue}
                  kind="queues"
                  group="scheduling.run.ai"
                  onNavigate={onNavigate}
                />
              ) : (
                'Root queue'
              )
            }
          />
          <Property label="Priority" value={priority} />
          <Property label="Allocated" value={allocated} />
          {Array.isArray(status.childQueues) && status.childQueues.length > 0 && (
            <Property
              label="Child Queues"
              value={
                <div className="flex flex-wrap gap-1.5">
                  {status.childQueues.map((child: string) => (
                    <ResourceLink
                      key={child}
                      name={child}
                      kind="queues"
                      group="scheduling.run.ai"
                      onNavigate={onNavigate}
                    />
                  ))}
                </div>
              }
            />
          )}
        </PropertyList>
      </Section>

      {resourceRows.length > 0 && (
        <Section title="Quota & Limits" icon={Cpu}>
          <div className="overflow-x-auto">
            <table className="w-full text-xs">
              <thead>
                <tr className="border-b border-theme-border text-left text-theme-text-tertiary">
                  <th className="py-1.5 pr-3 font-medium">Resource</th>
                  <th className="py-1.5 pr-3 text-right font-medium">Deserved Quota</th>
                  <th className="py-1.5 pr-3 text-right font-medium">Limit</th>
                  <th className="py-1.5 text-right font-medium">Over-Quota Weight</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-theme-border/60">
                {resourceRows.map((row) => (
                  <tr key={row.key}>
                    <td className="py-1.5 pr-3 font-medium text-theme-text-primary">{row.label}</td>
                    <td className="py-1.5 pr-3 text-right font-mono tabular-nums text-theme-text-secondary">
                      {formatQuotaNumber(row.spec.quota, row.unit)}
                    </td>
                    <td className="py-1.5 pr-3 text-right font-mono tabular-nums text-theme-text-secondary">
                      {formatQuotaNumber(row.spec.limit, row.unit)}
                    </td>
                    <td className="py-1.5 text-right font-mono tabular-nums text-theme-text-secondary">
                      {typeof row.spec.overQuotaWeight === 'number' ? String(row.spec.overQuotaWeight) : '—'}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </Section>
      )}

      {conditions.length > 0 && (
        <ConditionsSection conditions={conditions} getConditionTone={kaiQueueConditionTone} />
      )}
    </>
  )
}

export interface KaiPodGroupRendererProps {
  data: any
  onNavigate?: (ref: ResourceRef) => void
}

function kaiPodGroupConditionTone(condition: any): ConditionTone {
  if (condition.type === 'Unschedulable' || condition.type === 'UnschedulableOnNodePool') {
    if (condition.status === 'True') return 'warning'
    if (condition.status === 'False') return 'ok'
    return 'unknown'
  }
  if (condition.status === 'True') return 'ok'
  if (condition.status === 'False') return 'warning'
  return 'unknown'
}

export function KaiPodGroupRenderer({ data, onNavigate }: KaiPodGroupRendererProps) {
  const spec = data.spec ?? {}
  const status = data.status ?? {}
  const conditions = Array.isArray(status.conditions) ? status.conditions : []
  const schedulingConditions = Array.isArray(status.schedulingConditions) ? status.schedulingConditions : []
  const badge = getKaiPodGroupStatus(data)
  const queueName = getKaiPodGroupQueue(data)
  const minMember = getKaiPodGroupMinMember(data)
  const phase = status.phase
  const hasPodCounts =
    status.running !== undefined ||
    status.pending !== undefined ||
    status.succeeded !== undefined ||
    status.failed !== undefined
  const rawAllocGPU = status.resourcesStatus?.allocated?.['nvidia.com/gpu']
  const rawReqGPU = status.resourcesStatus?.requested?.['nvidia.com/gpu']
  const allocatedGPU = rawAllocGPU !== undefined ? formatKaiQuantity(rawAllocGPU) : undefined
  const requestedGPU = rawReqGPU !== undefined ? formatKaiQuantity(rawReqGPU) : undefined

  const activeUnschedulable =
    conditions.find((c: any) => c?.type === 'Unschedulable' && c?.status === 'True') ||
    conditions.find((c: any) => c?.type === 'Scheduled' && c?.status === 'False') ||
    schedulingConditions.find((c: any) => (c?.type === 'UnschedulableOnNodePool' || c?.type === 'Unschedulable') && c?.status === 'True')

  return (
    <>
      {activeUnschedulable && (
        <AlertBanner
          variant="warning"
          title={activeUnschedulable.reason || activeUnschedulable.type}
          message={
            activeUnschedulable.message ||
            `PodGroup is reported ${activeUnschedulable.type} in queue ${queueName}.`
          }
        />
      )}

      <Section title="PodGroup" icon={Activity}>
        <PropertyList>
          <Property
            label="Status"
            value={
              <Badge severity={healthToSeverity(badge.level)} size="sm">
                {badge.text}
              </Badge>
            }
          />
          <Property
            label="Queue"
            value={
              queueName !== '-' ? (
                <ResourceLink
                  name={queueName}
                  kind="queues"
                  group="scheduling.run.ai"
                  onNavigate={onNavigate}
                />
              ) : (
                '—'
              )
            }
          />
          <Property label="Min Members" value={minMember} />
          {spec.priorityClassName && (
            <Property label="Priority Class" value={spec.priorityClassName} />
          )}
          {phase && <Property label="Phase" value={phase} />}
          {(allocatedGPU !== undefined || requestedGPU !== undefined) && (
            <Property
              label="GPU Resources"
              value={[
                allocatedGPU !== undefined ? `${allocatedGPU} allocated` : null,
                requestedGPU !== undefined ? `${requestedGPU} requested` : null,
              ]
                .filter(Boolean)
                .join(' · ')}
            />
          )}
          {hasPodCounts && (
            <Property
              label="Pods"
              value={`${status.running ?? 0} running · ${status.pending ?? 0} pending${(status.succeeded ?? 0) > 0 ? ` · ${status.succeeded} succeeded` : ''}${(status.failed ?? 0) > 0 ? ` · ${status.failed} failed` : ''}`}
            />
          )}
        </PropertyList>
      </Section>

      {schedulingConditions.length > 0 && (
        <ConditionsSection
          conditions={schedulingConditions}
          getConditionTone={kaiPodGroupConditionTone}
        />
      )}

      {conditions.length > 0 && (
        <ConditionsSection conditions={conditions} getConditionTone={kaiPodGroupConditionTone} />
      )}
    </>
  )
}
