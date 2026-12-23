import { describe, expect, it } from 'vitest'
import { describeJobSuccessRules, describePodFailureRules, formatJobBackoffLimit, formatJobIndexes } from './job-policy'

describe('formatJobBackoffLimit', () => {
  it.each([
    [{}, '6'],
    [{ backoffLimit: 0 }, '0'],
    [{ backoffLimit: 2147483647 }, '2147483647'],
    [{ backoffLimitPerIndex: 1 }, '1 per index'],
    [{ backoffLimitPerIndex: 0, backoffLimit: 2147483647 }, '0 per index'],
    [{ backoffLimitPerIndex: 1, backoffLimit: 10 }, '1 per index, 10 in total'],
    [{ backoffLimitPerIndex: 1, backoffLimit: 10, template: { spec: { restartPolicy: 'OnFailure' } } }, '1 per index (container restarts not counted), 10 in total'],
  ])('%j reads %s', (spec, want) => {
    expect(formatJobBackoffLimit(spec)).toBe(want)
  })
})

describe('formatJobIndexes', () => {
  it('counts ranges and tells an empty list from an unrecorded one', () => {
    expect(formatJobIndexes('1,3-5,7', 10)).toBe('1, 3-5, 7 (5 of 10)')
    expect(formatJobIndexes('', 10)).toBe('None')
    expect(formatJobIndexes(undefined, 10)).toBeUndefined()
    expect(formatJobIndexes('1,3-5,7')).toBe('1, 3-5, 7')
  })

  it('shortens a long list but counts all of it', () => {
    const every2nd = Array.from({ length: 500 }, (_, i) => i * 2).join(',')
    expect(formatJobIndexes(every2nd, 1000)).toMatch(/36, 38, … \(500 of 1000\)$/)
    expect(formatJobIndexes(every2nd)).toMatch(/36, 38, … \(500 in total\)$/)
  })
})

describe('describePodFailureRules', () => {
  it('describes each rule in order', () => {
    expect(describePodFailureRules({ podFailurePolicy: { rules: [
      { action: 'FailJob', name: 'bad-config', onExitCodes: { containerName: 'main', operator: 'In', values: [1, 2, 42] } },
      { action: 'FailIndex', onExitCodes: { containerName: 'sidecar', operator: 'NotIn', values: [5] } },
      { action: 'Ignore', onPodConditions: [{ type: 'DisruptionTarget', status: 'True' }] },
      { action: 'Count', onPodConditions: [{ type: 'ConfigIssue', status: '' }, { type: 'Ready', status: 'False' }] },
    ] } })).toEqual([
      'bad-config: Exit code 1, 2 or 42 in main → fail the whole Job',
      'Any non-zero exit code in sidecar except 5 → fail this index, no retry',
      'Pod disrupted, such as drained or preempted → retry, not counted',
      'Pod condition ConfigIssue is True or Pod condition Ready is False → count toward the limit',
    ])
    expect(describePodFailureRules({})).toEqual([])
  })
})

describe('describeJobSuccessRules', () => {
  it('distinguishes all, some and any indexes', () => {
    expect(describeJobSuccessRules({ successPolicy: { rules: [
      { succeededIndexes: '0' },
      { succeededIndexes: '7', succeededCount: 1 },
      { succeededIndexes: '0-2,5' },
      { succeededIndexes: '0-4', succeededCount: 3 },
      { succeededCount: 1 },
      { succeededIndexes: '2', succeededCount: 0 },
      {},
    ] } })).toEqual([
      'Index 0 succeeds',
      'Index 7 succeeds',
      'All of indexes 0-2, 5 succeed',
      'At least 3 of indexes 0-4 succeed',
      'Any 1 index succeeds',
      'Any index succeeds',
      'Empty rule, Kubernetes rejects it',
    ])
  })
})
