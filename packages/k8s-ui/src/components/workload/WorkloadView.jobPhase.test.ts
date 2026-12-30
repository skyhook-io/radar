import { describe, expect, it } from 'vitest'
import { jobConditionMessage, jobPhase } from './WorkloadView'

describe('jobPhase', () => {
  const queued = { apiVersion: 'batch/v1', kind: 'Job', metadata: { labels: { 'kueue.x-k8s.io/queue-name': 'team-a' } }, spec: { suspend: true } }

  it('agrees with the Job status label for a Kueue-queued Job', () => {
    expect(jobPhase(queued)).toBe('Held by Kueue')
    expect(jobPhase({ ...queued, metadata: {} })).toBe('Suspended')
  })

  it('keeps terminal conditions ahead of suspension', () => {
    expect(jobPhase({ ...queued, status: { conditions: [{ type: 'Failed', status: 'True' }] } })).toBe('Failed')
  })

  it('surfaces SchedulingBlocked after suspension and ahead of Running/Pending', () => {
    const blocked = {
      apiVersion: 'batch/v1',
      kind: 'Job',
      spec: { suspend: false },
      status: {
        conditions: [
          { type: 'SchedulingBlocked', status: 'True', reason: 'SchedulingDependencyNotFound', message: 'Workload train not found' },
        ],
      },
    }
    expect(jobPhase(blocked)).toBe('Scheduling blocked')
    expect(jobConditionMessage(blocked)).toBe('Workload train not found')
    expect(jobPhase({ ...blocked, spec: { suspend: true } })).toBe('Suspended')
    const failedAfterBlocked = {
      ...blocked,
      status: {
        conditions: [
          ...blocked.status.conditions,
          { type: 'Failed', status: 'True', reason: 'DeadlineExceeded', message: 'Job was active longer than specified deadline' },
        ],
      },
    }
    expect(jobPhase(failedAfterBlocked)).toBe('Failed')
    expect(jobConditionMessage(failedAfterBlocked)).toBe('Job was active longer than specified deadline')
    expect(jobPhase({ ...blocked, status: { active: 1, conditions: [...blocked.status.conditions, { type: 'FailureTarget', status: 'True' }] } })).toBe('Running')
    expect(jobPhase({ ...blocked, status: { active: 1, conditions: [...blocked.status.conditions, { type: 'SuccessCriteriaMet', status: 'True' }] } })).toBe('Running')
    expect(jobPhase({ ...blocked, metadata: { deletionTimestamp: '2026-12-16T10:00:00Z' }, status: { active: 1, conditions: blocked.status.conditions } })).toBe('Running')
  })
})
