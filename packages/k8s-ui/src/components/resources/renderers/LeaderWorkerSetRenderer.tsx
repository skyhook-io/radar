import { Boxes, Cpu } from 'lucide-react'
import { clsx } from 'clsx'
import { Section, PropertyList, Property, ConditionsSection, type ConditionTone } from '../../ui/drawer-components'
import type { ResourceRef } from '../../../types'
import {
  getLeaderWorkerSetReady,
  getLeaderWorkerSetReplicas,
  getLeaderWorkerSetSize,
  getLeaderWorkerSetStatus,
  getLeaderWorkerSetUpdated,
} from '../resource-utils-jobset-lws'

interface RendererProps {
  data: any
  onNavigate?: (ref: ResourceRef) => void
}

function makeLwsConditionTone(isRollingOut: boolean) {
  return (condition: any): ConditionTone => {
    const type = String(condition?.type ?? '')
    const status = String(condition?.status ?? '')
    if (type === 'Available') {
      if (status === 'True') return 'ok'
      if (status === 'False') return isRollingOut ? 'warning' : 'fail'
      return 'unknown'
    }
    if (type === 'Progressing' || type === 'UpdateInProgress') {
      return status === 'True' ? 'warning' : 'neutral'
    }
    return status === 'True' ? 'ok' : status === 'False' ? 'fail' : 'unknown'
  }
}

function summarizeContainers(template: any): { name: string; image: string; accelerators: string[] }[] {
  const containers = template?.spec?.containers
  if (!Array.isArray(containers)) return []
  return containers.map((c: any) => {
    const accel: string[] = []
    const seen = new Set<string>()
    for (const bag of [c?.resources?.limits, c?.resources?.requests]) {
      if (!bag || typeof bag !== 'object') continue
      for (const [k, v] of Object.entries(bag)) {
        if (seen.has(k)) continue
        if (
          k.includes('gpu') ||
          k.startsWith('nvidia.com/mig-') ||
          k.includes('neuron') ||
          k.includes('tpu') ||
          k.includes('gaudi') ||
          k.startsWith('amd.com/')
        ) {
          seen.add(k)
          accel.push(`${k}=${String(v)}`)
        }
      }
    }
    return {
      name: c?.name || 'container',
      image: c?.image || '—',
      accelerators: accel,
    }
  })
}

export function LeaderWorkerSetRenderer({ data }: RendererProps) {
  const status = getLeaderWorkerSetStatus(data)
  const ready = getLeaderWorkerSetReady(data)
  const replicas = getLeaderWorkerSetReplicas(data)
  const updated = getLeaderWorkerSetUpdated(data)
  const size = getLeaderWorkerSetSize(data)
  const startupPolicy = data?.spec?.startupPolicy
  const restartPolicy = data?.spec?.leaderWorkerTemplate?.restartPolicy
  const rolloutStrategy = data?.spec?.rolloutStrategy?.type
  const maxUnavailable = data?.spec?.rolloutStrategy?.rollingUpdateConfiguration?.maxUnavailable
  const maxSurge = data?.spec?.rolloutStrategy?.rollingUpdateConfiguration?.maxSurge
  const leaderContainers = summarizeContainers(data?.spec?.leaderWorkerTemplate?.leaderTemplate)
  const workerContainers = summarizeContainers(data?.spec?.leaderWorkerTemplate?.workerTemplate)
  const conditions = Array.isArray(data?.status?.conditions) ? data.status.conditions : []
  const isRollingOut = conditions.some(
    (c: any) => (c?.type === 'Progressing' || c?.type === 'UpdateInProgress') && c?.status === 'True',
  )

  return (
    <>
      <Section title="LeaderWorkerSet" icon={Boxes} defaultExpanded>
        <PropertyList>
          <Property
            label="Status"
            value={
              <span className={clsx('badge-sm', status.color)}>
                {status.text}
              </span>
            }
          />
          <Property label="Ready Groups" value={ready} />
          <Property label="Desired Groups" value={replicas} />
          <Property label="Updated Groups" value={updated} />
          <Property label="Group Size" value={`${size} pod${size === '1' ? '' : 's'} per group`} />
          {startupPolicy && <Property label="Startup Policy" value={startupPolicy} />}
          {restartPolicy && <Property label="Restart Policy" value={restartPolicy} />}
          {rolloutStrategy && (
            <Property
              label="Rollout Strategy"
              value={[
                rolloutStrategy,
                maxUnavailable !== undefined ? `maxUnavailable=${maxUnavailable}` : null,
                maxSurge !== undefined ? `maxSurge=${maxSurge}` : null,
              ]
                .filter(Boolean)
                .join(' · ')}
            />
          )}
        </PropertyList>
      </Section>

      {(leaderContainers.length > 0 || workerContainers.length > 0) && (
        <Section title="Pod Templates" icon={Cpu} defaultExpanded>
          <div className="space-y-3 text-xs">
            {leaderContainers.length > 0 && (
              <div>
                <div className="mb-1 font-medium text-theme-text-secondary">Leader Template</div>
                <div className="space-y-1.5">
                  {leaderContainers.map((c) => (
                    <div key={`leader-${c.name}`} className="rounded border border-theme-border bg-theme-surface/50 px-2.5 py-1.5">
                      <div className="font-medium text-theme-text-primary">{c.name}</div>
                      <div className="font-mono text-[11px] text-theme-text-secondary break-all">{c.image}</div>
                      {c.accelerators.length > 0 && (
                        <div className="mt-0.5 font-mono text-[11px] text-theme-text-tertiary">
                          {c.accelerators.join(', ')}
                        </div>
                      )}
                    </div>
                  ))}
                </div>
              </div>
            )}
            {workerContainers.length > 0 && (
              <div>
                <div className="mb-1 font-medium text-theme-text-secondary">
                  {leaderContainers.length > 0 ? 'Worker Template' : 'Leader & Worker Template'}
                </div>
                <div className="space-y-1.5">
                  {workerContainers.map((c) => (
                    <div key={`worker-${c.name}`} className="rounded border border-theme-border bg-theme-surface/50 px-2.5 py-1.5">
                      <div className="font-medium text-theme-text-primary">{c.name}</div>
                      <div className="font-mono text-[11px] text-theme-text-secondary break-all">{c.image}</div>
                      {c.accelerators.length > 0 && (
                        <div className="mt-0.5 font-mono text-[11px] text-theme-text-tertiary">
                          {c.accelerators.join(', ')}
                        </div>
                      )}
                    </div>
                  ))}
                </div>
              </div>
            )}
          </div>
        </Section>
      )}

      {conditions.length > 0 && (
        <ConditionsSection conditions={conditions} getConditionTone={makeLwsConditionTone(isRollingOut)} />
      )}
    </>
  )
}
