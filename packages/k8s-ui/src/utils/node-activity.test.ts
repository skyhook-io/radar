import { describe, expect, it } from 'vitest'
import { activityLapsesAt, nodeActivity, parseSpecDuration } from './node-activity'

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

  it('lets a requested reconcile go when it lapses', () => {
    const data = { inFlight: { requested: true, until: '2026-11-18T10:06:00Z' } }
    expect(nodeActivity(data, now)?.kind).toBe('working')
    expect(nodeActivity(data, Date.parse('2026-11-18T10:06:01Z'))).toBeUndefined()
    expect(activityLapsesAt(data)).toBe(Date.parse('2026-11-18T10:06:00Z'))
    expect(activityLapsesAt({ inFlight: { since: '2026-11-18T10:00:00Z' } })).toBeUndefined()
  })

  it('puts a wait on a person before everything else', () => {
    expect(nodeActivity({
      awaiting: { label: 'Waiting for promotion', detail: 'Step 2 (Pause: until promoted)' },
      rollout: { phase: 'paused', active: true, manual: true, label: 'Waiting for promotion' },
    }, now)).toEqual({ kind: 'awaiting', label: 'Waiting for promotion', note: 'Step 2 (Pause: until promoted)' })
  })

  it('spins only for a rollout that moves', () => {
    expect(nodeActivity({ rollout: { phase: 'progressing', active: true, label: 'Rolling out', detail: '1/3 updated' } }, now))
      .toEqual({ kind: 'working', label: 'Rolling out', note: '1/3 updated' })
    expect(nodeActivity({ rollout: { phase: 'paused', active: true, label: 'Rollout paused' } }, now))
      .toEqual({ kind: 'holding', label: 'Rollout paused', phase: 'paused', note: undefined })
    expect(nodeActivity({ rollout: { phase: 'waiting', active: true, manual: true, label: 'Waiting for Pod restart' } }, now)?.kind).toBe('holding')
    // A stalled rollout is a failure the node's own status already shows.
    expect(nodeActivity({ rollout: { phase: 'stalled', active: false, label: 'Rollout stalled' } }, now)).toBeUndefined()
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
