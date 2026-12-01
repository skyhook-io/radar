import { describe, expect, it } from 'vitest'
import { allWorkloadsCodeTracked, localCodeRecordedFrom, retainedCodeRecordedFrom } from './deploysCodeCoverage'

const dated = (iso: string) => ({ read: true, coverage: { incomplete: true, complete_since: iso, reasons: ['observation_started_late'] } })

describe('deploys code coverage', () => {
  it('tracks an app only when every workload is a Deployment, StatefulSet or DaemonSet', () => {
    expect(allWorkloadsCodeTracked([{ kind: 'Deployment', group: 'apps' }, { kind: 'StatefulSet', group: 'apps' }, { kind: 'DaemonSet' }])).toBe(true)
    expect(allWorkloadsCodeTracked([{ kind: 'Deployment', group: 'apps' }, { kind: 'Rollout', group: 'argoproj.io' }])).toBe(false)
    expect(allWorkloadsCodeTracked([])).toBe(false)
  })

  it('dates local history from the latest start, and not at all when any workload is undated or unread', () => {
    expect(localCodeRecordedFrom([dated('2026-11-23T10:00:00Z'), dated('2026-11-23T12:00:00Z')])).toBe(Date.parse('2026-11-23T12:00:00Z'))
    expect(localCodeRecordedFrom([dated('2026-11-23T10:00:00Z'), { read: true }])).toBeNull()
    expect(localCodeRecordedFrom([dated('2026-11-23T10:00:00Z'), { read: false }])).toBeNull()
    expect(localCodeRecordedFrom([])).toBeNull()
  })

  it('dates a complete workload history from creationTimestamp only when runningCodeHistory is advertised', () => {
    const complete = { read: true, creationTimestamp: '2026-11-23T11:00:00Z' }
    // Flag absent (older Radar): no claim.
    expect(localCodeRecordedFrom([dated('2026-11-23T10:00:00Z'), complete], false)).toBeNull()
    // Flag present: absent historyCoverage means complete since creationTimestamp.
    expect(localCodeRecordedFrom([dated('2026-11-23T10:00:00Z'), complete], true)).toBe(Date.parse('2026-11-23T11:00:00Z'))
    expect(localCodeRecordedFrom([dated('2026-11-23T12:00:00Z'), complete], true)).toBe(Date.parse('2026-11-23T12:00:00Z'))
    // Incomplete coverage without complete_since never falls back to creationTimestamp.
    expect(localCodeRecordedFrom([
      { read: true, coverage: { incomplete: true, reasons: ['events_evicted'] }, creationTimestamp: '2026-11-23T11:00:00Z' },
    ], true)).toBeNull()
    // Complete history without a creationTimestamp stays undated.
    expect(localCodeRecordedFrom([{ read: true }], true)).toBeNull()
  })

  it('dates a retained store from the later of the range start and the store start', () => {
    expect(retainedCodeRecordedFrom(100, 200)).toBe(200)
    expect(retainedCodeRecordedFrom(300, 200)).toBe(300)
    expect(retainedCodeRecordedFrom(300)).toBe(300)
  })
})
