import { describe, expect, it } from 'vitest'
import { issueReasonLabel } from './issue-reason-labels'

describe('issueReasonLabel', () => {
  it('humanizes GitOps insight, detector, Argo CD, and Flux reasons', () => {
    expect(issueReasonLabel('AutoSyncBlockedEmpty')).toBe('Auto-sync blocked')
    expect(issueReasonLabel('OperationFailed')).toBe('Operation failed')
    expect(issueReasonLabel('HealthDegraded')).toBe('Health degraded')
    expect(issueReasonLabel('HealthMissing')).toBe('Managed resources missing')
    expect(issueReasonLabel('OutOfSyncManual')).toBe('Out of sync (manual)')
    expect(issueReasonLabel('GitOpsControllerStalled')).toBe('GitOps controller stalled')
    expect(issueReasonLabel('GitOpsComparisonsStale')).toBe('GitOps comparisons stale')
    expect(issueReasonLabel('ComparisonStale')).toBe('Comparison stale')
    expect(issueReasonLabel('ReconciliationFailed')).toBe('Reconciliation failed')
    expect(issueReasonLabel('DeletionError')).toBe('Deletion error')
    expect(issueReasonLabel('UnknownError')).toBe('Unknown error')
    expect(issueReasonLabel('SharedResourceWarning')).toBe('Shared resource')
  })

  it('leaves standard Kubernetes reasons and unknown strings untouched', () => {
    expect(issueReasonLabel('CrashLoopBackOff')).toBe('CrashLoopBackOff')
    expect(issueReasonLabel('ImagePullBackOff')).toBe('ImagePullBackOff')
    expect(issueReasonLabel('OOMKilled')).toBe('OOMKilled')
  })

  it('ignores Object.prototype keys', () => {
    expect(issueReasonLabel('constructor')).toBe('constructor')
    expect(issueReasonLabel('toString')).toBe('toString')
    expect(issueReasonLabel('__proto__')).toBe('__proto__')
  })
})
