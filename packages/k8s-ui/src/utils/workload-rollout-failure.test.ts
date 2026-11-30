import { describe, expect, it } from 'vitest'
import { getWorkloadRolloutActivity } from './workload-rollout'
import type { WorkloadPodInfo } from '../types/core'

const pausedForPromotion = {
  apiVersion: 'argoproj.io/v1alpha1', kind: 'Rollout',
  spec: { replicas: 2, strategy: { canary: { steps: [{ setWeight: 50 }, { pause: {} }] } } },
  status: { phase: 'Paused', currentStepIndex: 1, updatedReplicas: 1, readyReplicas: 2, availableReplicas: 2, pauseConditions: [{ reason: 'CanaryPauseStep' }] },
}

describe('new revision failure on the workload page', () => {
  it('ignores an evicted Pod that was already replaced, as the server does', () => {
    const evicted = { name: 'web-abc-old', phase: 'Failed', reason: 'Evicted', healthLevel: 'unhealthy', updatedRevision: true } as unknown as WorkloadPodInfo
    expect(getWorkloadRolloutActivity(pausedForPromotion, 'Rollout', [evicted]).label).toBe('Waiting for promotion')
  })

  it('ignores a crash-looping Pod being deleted after its replacement came up', () => {
    const deleting = { name: 'web-abc-old', phase: 'Running', reason: 'CrashLoopBackOff', healthLevel: 'unhealthy', updatedRevision: true, terminating: true } as unknown as WorkloadPodInfo
    expect(getWorkloadRolloutActivity(pausedForPromotion, 'Rollout', [deleting]).label).toBe('Waiting for promotion')
  })

  it('still names a new Pod that cannot run', () => {
    const crashing = { name: 'web-abc-1', phase: 'Running', reason: 'CrashLoopBackOff', healthLevel: 'unhealthy', updatedRevision: true } as unknown as WorkloadPodInfo
    expect(getWorkloadRolloutActivity(pausedForPromotion, 'Rollout', [crashing]).label).toBe('New revision cannot start')
  })

  it('names a new Pod the scheduler has not placed past its startup grace', () => {
    const unschedulable = { name: 'web-abc-1', phase: 'Pending', reason: 'Pending', healthLevel: 'degraded', updatedRevision: true, cannotSchedule: true } as unknown as WorkloadPodInfo
    const activity = getWorkloadRolloutActivity(pausedForPromotion, 'Rollout', [unschedulable])
    expect(activity.label).toBe('New revision cannot start')
    expect(activity.detail).toBe('Unschedulable · Pod web-abc-1')
  })
})
