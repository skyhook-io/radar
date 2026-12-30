import { describe, expect, it } from 'vitest'
import { activityLapsesAt, activityTicks, nodeActivity, nodeChanging, parseSpecDuration } from './node-activity'

const now = Date.parse('2026-11-18T10:05:00Z')

describe('nodeActivity', () => {
  it('reads nothing from a node an older Radar sent', () => {
    expect(nodeActivity({ namespace: 'shop', labels: {} }, now)).toBeUndefined()
    expect(nodeActivity(undefined, now)).toBeUndefined()
  })

  it('reads a GitOps pass in flight with its clock and words', () => {
    expect(nodeActivity({ inFlight: { since: '2026-11-18T10:00:00Z', timeout: '10m', message: "Running 'upgrade' action" } }, now)).toEqual({
      kind: 'working', since: '2026-11-18T10:00:00Z', timeout: '10m', note: "Running 'upgrade' action",
    })
  })

  it('spins for a fresh request, then says the controller has not picked it up', () => {
    const data = { inFlight: { requested: true, requestedAt: '2026-11-18T10:04:00Z' } }
    expect(nodeActivity(data, now)?.kind).toBe('working')
    expect(nodeActivity(data, Date.parse('2026-11-18T10:06:00Z'))).toMatchObject({ kind: 'unanswered', label: 'Not picked up yet', requestedAt: '2026-11-18T10:04:00Z' })
    expect(nodeActivity(data, Date.parse('2026-11-25T10:00:00Z'))?.kind).toBe('unanswered')
    expect(activityLapsesAt(data)).toBe(Date.parse('2026-11-18T10:06:00Z'))
    expect(activityLapsesAt({ inFlight: { since: '2026-11-18T10:00:00Z' } })).toBeUndefined()
  })

  it('reads a request that cannot be dated as not picked up, without an age', () => {
    const data = { inFlight: { requested: true } }
    expect(nodeActivity(data, now)).toMatchObject({ kind: 'unanswered', requestedAt: undefined })
    expect(activityLapsesAt(data)).toBeUndefined()
  })

  it('puts a wait on a person before everything else', () => {
    expect(nodeActivity({
      awaiting: { label: 'Waiting for promotion', detail: 'Step 2 (Pause: until promoted)' },
      rollout: { phase: 'paused', active: true, manual: true, label: 'Waiting for promotion' },
    }, now)).toEqual({ kind: 'awaiting', label: 'Waiting for promotion', note: 'Step 2 (Pause: until promoted)' })
  })

  it('keeps the pause a wait is at, for a Promote bound to it', () => {
    expect(nodeActivity({ awaiting: { label: 'Waiting for promotion', gate: 'uid/abc/1/2026-12-08T10:00:00Z' } }, now))
      .toMatchObject({ kind: 'awaiting', gate: 'uid/abc/1/2026-12-08T10:00:00Z' })
  })

  it('spins only for a rollout that moves', () => {
    expect(nodeActivity({ rollout: { phase: 'progressing', active: true, label: 'Rolling out', detail: '1/3 updated' } }, now))
      .toEqual({ kind: 'working', label: 'Rolling out', note: '1/3 updated' })
    expect(nodeActivity({ rollout: { phase: 'paused', active: true, label: 'Rollout paused' } }, now))
      .toEqual({ kind: 'holding', label: 'Rollout paused', phase: 'paused', note: undefined })
    expect(nodeActivity({ rollout: { phase: 'waiting', active: true, manual: true, label: 'Waiting for Pod restart' } }, now)?.kind).toBe('holding')
    // A rollout that can't proceed says so, even when old Pods keep it healthy.
    expect(nodeActivity({ rollout: { phase: 'stalled', active: false, label: 'New revision cannot start', detail: 'ImagePullBackOff · Pod web-1' } }, now))
      .toEqual({ kind: 'blocked', label: 'New revision cannot start', note: 'ImagePullBackOff · Pod web-1' })
  })
})

describe('parseSpecDuration', () => {
  it('reads Go durations as written in a spec', () => {
    expect(parseSpecDuration('10m')).toBe(600_000)
    expect(parseSpecDuration('5m0s')).toBe(300_000)
    expect(parseSpecDuration('1h30m')).toBe(5_400_000)
    expect(parseSpecDuration('soon')).toBeUndefined()
    expect(parseSpecDuration(undefined)).toBeUndefined()
  })
})

describe('nodeChanging', () => {
  it('is work under way, not a request', () => {
    expect(nodeChanging({ inFlight: { since: '2026-11-18T10:00:00Z' } }, now)).toBe(true)
    expect(nodeChanging({ rollout: { phase: 'applying', active: true, label: 'Applying change' } }, now)).toBe(true)
    expect(nodeChanging({ inFlight: { requested: true, requestedAt: '2026-11-18T10:04:00Z' } }, now)).toBe(false)
    expect(nodeChanging({ inFlight: { requested: true } }, now)).toBe(false)
    expect(nodeChanging({ awaiting: { label: 'Waiting for promotion' } }, now)).toBe(false)
  })
})

describe('activityTicks', () => {
  it('ticks only for an elapsed time or a request, and an unanswered one only with an age', () => {
    expect(activityTicks(nodeActivity({ inFlight: { since: '2026-11-18T10:00:00Z' } }, now))).toBe(true)
    expect(activityTicks(nodeActivity({ inFlight: { requested: true, requestedAt: '2026-11-18T10:04:00Z' } }, now))).toBe(true)
    expect(activityTicks(nodeActivity({ inFlight: { requested: true, requestedAt: '2026-11-18T09:00:00Z' } }, now))).toBe(true)
    expect(activityTicks(nodeActivity({ inFlight: { requested: true } }, now))).toBe(false)
    expect(activityTicks(nodeActivity({ rollout: { phase: 'progressing', active: true, label: 'Rolling out' } }, now))).toBe(false)
    expect(activityTicks(nodeActivity({ awaiting: { label: 'Waiting for promotion' } }, now))).toBe(false)
  })
})
