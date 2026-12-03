import { describe, expect, it } from 'vitest'
import { formatRelativeAgeTime } from './format'
import { formatBoundaryTime, workloadHistoryBoundary, workloadHistoryNotes } from './workload-history-notes'

describe('workloadHistoryNotes', () => {
  it('says nothing when the history is complete and nothing is withheld', () => {
    expect(workloadHistoryNotes(undefined, undefined)).toEqual([])
    expect(workloadHistoryNotes({ incomplete: false, reasons: [] }, [])).toEqual([])
  })

  it('dates the start of complete history when the viewer may see the time', () => {
    const since = '2026-11-03T05:00:00Z'
    const [note] = workloadHistoryNotes({ incomplete: true, complete_since: since, reasons: ['observation_started_late'] })
    expect(note).toBe(`Changes before ${formatRelativeAgeTime(since)} may be missing: recording started later.`)
  })

  it('names both reasons, and no time when the server withheld it', () => {
    expect(workloadHistoryNotes({ incomplete: true, reasons: ['observation_started_late', 'events_evicted'] })).toEqual([
      'Earlier changes may be missing: recording started later and older history was deleted.',
    ])
    expect(workloadHistoryNotes({ incomplete: true, reasons: ['something_new'] })).toEqual(['Earlier changes may be missing.'])
  })

  it('names the Kueue kinds a viewer may not list', () => {
    expect(
      workloadHistoryNotes(null, [
        {
          code: 'user_forbidden',
          kinds: { count: 2, names: [{ kind: 'Workload', group: 'kueue.x-k8s.io' }, { kind: 'ProvisioningRequest', group: 'autoscaling.x-k8s.io' }] },
          namespaces: { count: 1, names: ['ml'] },
        },
      ]),
    ).toEqual(["Changes to Kueue Workloads and ProvisioningRequests aren't shown: you don't have access to list them in this namespace."])
  })

  it('separates what Radar does not collect from what is still loading', () => {
    expect(
      workloadHistoryNotes(null, [
        { code: 'radar_forbidden', kinds: { count: 1, names: [{ kind: 'Workload', group: 'kueue.x-k8s.io' }] } },
        { code: 'kind_sync_pending', kinds: { count: 1, names: [{ kind: 'ProvisioningRequest', group: 'autoscaling.x-k8s.io' }] } },
        { code: 'some_future_code' },
      ]),
    ).toEqual([
      "Changes to Kueue Workloads aren't shown: Radar's Kubernetes identity may not list them.",
      "Changes to ProvisioningRequests aren't shown: still loading.",
      "Some related changes aren't shown: the read failed.",
    ])
  })
})


describe('history gap remedies', () => {
  it('preserves known Radar access and collection reasons separately', () => {
    expect(workloadHistoryNotes(null, [
      { code: 'radar_credentials_rejected', action: 'radar_config' },
      { code: 'radar_namespace_not_collected', action: 'radar_config' },
      { code: 'cluster_disconnected', action: 'radar_config' },
    ])).toEqual([
      "Some related changes aren't shown: Kubernetes rejected Radar's credentials.",
      "Some related changes aren't shown: Radar doesn't collect them here.",
      "Some related changes aren't shown: Radar lost its connection.",
    ])
  })

  it.each([
    ['user_access', "you don't have access to list them in this namespace"],
    ['radar_config', "Radar's connection or collection settings need attention"],
    ['retry', 'retry the read'],
    ['wait', 'wait and retry the read'],
    ['check_target', 'check the requested target and retry'],
    ['change_request', 'change the read request'],
  ])('uses the supplied %s action for an unknown code', (action, clause) => {
    expect(workloadHistoryNotes(null, [{ code: 'new_server_code', action }])).toEqual([
      `Some related changes aren't shown: ${clause}.`,
    ])
  })
})

describe('workloadHistoryBoundary', () => {
  const since = '2026-11-03T05:00:00Z'
  const at = Date.parse(since)

  it('dates where recording started, with the storage hint in the tooltip', () => {
    const b = workloadHistoryBoundary({ incomplete: true, complete_since: since, reasons: ['observation_started_late'] }, at + 3600_000)
    expect(b?.atMs).toBe(at)
    expect(b?.label).toBe(`Recording started at ${formatBoundaryTime(at, at + 3600_000)} · earlier changes may be missing`)
    expect(b?.tooltip).toContain('configure SQLite or Postgres timeline storage')
  })

  it('says older history was deleted when that is the only reason', () => {
    const b = workloadHistoryBoundary({ incomplete: true, complete_since: since, reasons: ['events_evicted'] })
    expect(b?.label).toMatch(/^History before .+ was deleted · earlier changes may be missing$/)
    expect(b?.tooltip).not.toContain('SQLite')
  })

  it('is null without a time or when history is complete', () => {
    expect(workloadHistoryBoundary({ incomplete: true, reasons: ['observation_started_late'] })).toBeNull()
    expect(workloadHistoryBoundary({ incomplete: false, reasons: [] })).toBeNull()
    expect(workloadHistoryBoundary(undefined)).toBeNull()
  })

  it('leaves the dated note out of the top notes once the list draws it, and keeps an undated one', () => {
    expect(workloadHistoryNotes({ incomplete: true, complete_since: since, reasons: ['observation_started_late'] }, null, { boundaryInList: true })).toEqual([])
    expect(workloadHistoryNotes({ incomplete: true, reasons: ['observation_started_late'] }, null, { boundaryInList: true })).toEqual([
      'Earlier changes may be missing: recording started later.',
    ])
  })
})

describe('formatBoundaryTime', () => {
  it('names the date when the boundary is on another day, and only the time today', () => {
    const at = new Date(2026, 10, 29, 20, 6).getTime()
    const time = new Date(at).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
    const day = new Date(at).toLocaleDateString([], { month: 'short', day: 'numeric' })
    expect(formatBoundaryTime(at, new Date(2026, 10, 29, 23, 0).getTime())).toBe(time)
    expect(formatBoundaryTime(at, new Date(2026, 11, 1, 9, 0).getTime())).toBe(`${day}, ${time}`)
  })

  it('dates a boundary from an earlier day in the divider label', () => {
    const since = new Date(2026, 10, 29, 20, 6).toISOString()
    const b = workloadHistoryBoundary({ incomplete: true, complete_since: since, reasons: ['observation_started_late'] }, new Date(2026, 11, 1, 9, 0).getTime())
    const day = new Date(since).toLocaleDateString([], { month: 'short', day: 'numeric' })
    expect(b?.label).toContain(`Recording started at ${day}, `)
  })
})
