// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  CLOUD_SENTENCE_VISITS,
  MAX_LISTED_IDS,
  RECORD_MAX_AGE_MS,
  ONSET_MARGIN_MS,
  VISIT_GAP_MS,
  advanceVisit,
  cloudSentenceAllowed,
  formatVisitTime,
  hashId,
  lastLookAt,
  noteCloudSentence,
  noteListed,
  pruneVisitRecords,
  readVisit,
  resetVisitMemory,
  sinceRowShowsCloudLine,
  sinceRowTurnedOff,
  startedSince,
  turnSinceRowOff,
  updateVisit,
  visibilityKey,
} from './sinceLastVisit'

const t0 = Date.parse('2026-11-27T18:40:00Z')
const all = { namespaces: [] as string[], complete: true, visibility: '' }
const iso = (ms: number) => new Date(ms).toISOString()
const none = new Set<string>()

describe('visits', () => {
  it('has no anchor on the first visit, so nothing can be new', () => {
    expect(advanceVisit(undefined, t0)).toEqual({ lastActiveAt: t0 })
  })

  it('compares the next visit with the lists this one showed', () => {
    const open = advanceVisit(advanceVisit(undefined, t0), t0 + VISIT_GAP_MS)
    expect(open).toEqual({ lastActiveAt: t0 + VISIT_GAP_MS })
    const looked = noteListed(open, ['a', 'b'], t0 + 1000, all)
    const back = advanceVisit(looked, t0 + 2 * VISIT_GAP_MS + 1)
    expect(back.anchor).toBe(t0 + 1000)
    expect(back.prev).toEqual([hashId('a'), hashId('b')])
    expect(back.prevCover).toEqual({ vis: '', allAt: t0 + 1000 })
    expect(back.cur).toBeUndefined()
    expect(back.curListedAt).toBeUndefined()
  })

  it('keeps the last look when a visit never showed the list', () => {
    const looked = advanceVisit(noteListed({ lastActiveAt: t0 }, ['a'], t0, all), t0 + VISIT_GAP_MS + 1)
    const closed = { ...looked, closedAnchor: t0 }
    const skipped = advanceVisit(closed, t0 + 3 * VISIT_GAP_MS)
    expect(skipped).toEqual({ lastActiveAt: t0 + 3 * VISIT_GAP_MS, anchor: t0, prev: [hashId('a')], prevCover: { vis: '', allAt: t0 }, closedAnchor: t0 })
  })

  it('drops the closed row once a newer look becomes the anchor', () => {
    const r = noteListed({ lastActiveAt: t0, anchor: t0 - 1000, closedAnchor: t0 - 1000 }, ['a'], t0, all)
    expect(advanceVisit(r, t0 + VISIT_GAP_MS + 1).closedAnchor).toBeUndefined()
  })

  it('records when complete lists last covered each namespace', () => {
    let r = noteListed({ lastActiveAt: t0 }, ['a'], t0, { namespaces: ['db'], complete: true, visibility: '' })
    r = noteListed(r, ['b'], t0 + 1, { namespaces: ['web'], complete: false, visibility: '' })
    r = noteListed(r, ['c'], t0 + 2, { namespaces: ['shop', 'db'], complete: true, visibility: '' })
    expect(r.curCover).toEqual({ vis: '', nsAt: { db: t0 + 2, shop: t0 + 2 } })
    expect(r.cur).toHaveLength(3)
    expect(r.curListedAt).toBe(t0 + 2)
  })

  it('dates a look by when its list was fetched, never moving it back', () => {
    // A list kept through failed refreshes is shown again later: still the old look.
    let r = noteListed({ lastActiveAt: t0 }, ['a'], t0, all)
    r = noteListed(r, ['a'], t0, all)
    expect(r.curListedAt).toBe(t0)
    expect(r.curCover?.allAt).toBe(t0)
    r = noteListed(r, ['a'], t0 - 5000, { ...all, namespaces: ['db'] })
    expect(r.curListedAt).toBe(t0)
    expect(r.curCover?.nsAt).toEqual({ db: t0 - 5000 })
  })

  it('stops counting lists as complete past the id cap', () => {
    const ids = Array.from({ length: MAX_LISTED_IDS + 10 }, (_, i) => `issue-${i}`)
    const r = noteListed({ lastActiveAt: t0 }, ids, t0, all)
    expect(r.cur).toHaveLength(MAX_LISTED_IDS)
    expect(r.curCover).toBeUndefined()
  })
})

describe('startedSince', () => {
  const last = { listed: none, cover: { allAt: t0 }, visibility: '' }
  const issue = { id: 'x', namespace: 'db', first_seen: iso(t0 + ONSET_MARGIN_MS + 60_000) }

  it('counts an issue missing from the last complete list whose known onset is after it', () => {
    expect(startedSince(issue, last)).toBe(true)
  })

  it('never counts an issue whose onset is unknown', () => {
    expect(startedSince({ id: 'x', namespace: 'db', onset_unknown: true }, last)).toBe(false)
    expect(startedSince({ ...issue, onset_unknown: true }, last)).toBe(false)
    expect(startedSince({ id: 'x', namespace: 'db' }, last)).toBe(false)
    expect(startedSince({ ...issue, first_seen: 'not a time' }, last)).toBe(false)
  })

  it('never counts a grouped issue when any signal has an unknown onset', () => {
    expect(startedSince({ ...issue, onset_coverage: { known: 2, unknown: 1 } }, last)).toBe(false)
    expect(startedSince({ ...issue, onset_coverage: { known: 3, unknown: 0 } }, last)).toBe(true)
  })

  it('leaves out issues that started before or just after the last look', () => {
    expect(startedSince({ ...issue, first_seen: iso(t0 - 60_000) }, last)).toBe(false)
    expect(startedSince({ ...issue, first_seen: iso(t0 + ONSET_MARGIN_MS) }, last)).toBe(false)
  })

  it('leaves out an issue that was on the last list, even with a recent first_seen', () => {
    // An Event's first timestamp restarts while the problem goes on.
    expect(startedSince(issue, { ...last, listed: new Set([hashId('x')]) })).toBe(false)
  })

  it('leaves out an issue the last lists could not have shown', () => {
    expect(startedSince(issue, { ...last, cover: undefined })).toBe(false)
    expect(startedSince(issue, { ...last, cover: { nsAt: { web: t0 } } })).toBe(false)
    expect(startedSince(issue, { ...last, cover: { nsAt: { db: t0 } } })).toBe(true)
    // Cluster-scoped issues need a list of every namespace.
    expect(startedSince({ ...issue, namespace: undefined }, { ...last, cover: { nsAt: { db: t0 } } })).toBe(false)
    expect(startedSince({ ...issue, namespace: undefined }, last)).toBe(true)
  })

  it('judges each issue against the latest look that covered it', () => {
    // db looked at 13:00, web at 14:00; a db issue from 13:30 is new.
    const hour = 3600_000
    const cover = { nsAt: { db: t0, web: t0 + hour } }
    const at = iso(t0 + hour / 2)
    expect(startedSince({ id: 'db-1', namespace: 'db', first_seen: at }, { listed: none, cover, visibility: '' })).toBe(true)
    expect(startedSince({ id: 'web-1', namespace: 'web', first_seen: at }, { listed: none, cover, visibility: '' })).toBe(false)
    expect(lastLookAt({ namespace: 'db' }, { allAt: t0 + hour, nsAt: { db: t0 } }, '')).toBe(t0 + hour)
  })
})

describe('visibility', () => {
  const limited = visibilityKey({ state: 'limited', impact: 'Secrets are hidden.' })
  const issue = { id: 'x', namespace: 'db', first_seen: iso(t0 + ONSET_MARGIN_MS + 60_000) }

  it('compares visits with the same Helm exclusion and resets when it changes', () => {
    const visibility = visibilityKey(undefined, 'radar')
    const r = noteListed({ lastActiveAt: t0 }, [], t0, { ...all, visibility })
    expect(startedSince(issue, { listed: none, cover: r.curCover, visibility })).toBe(true)
    for (const scope of [undefined, 'other']) {
      expect(startedSince(issue, { listed: none, cover: r.curCover, visibility: visibilityKey(undefined, scope) })).toBe(false)
    }
  })

  it('compares only lists read with the same permissions', () => {
    const r = noteListed({ lastActiveAt: t0 }, [], t0, { ...all, visibility: limited })
    expect(startedSince(issue, { listed: none, cover: r.curCover, visibility: limited })).toBe(true)
    // Permissions widened since: an issue that was hidden then isn't new now.
    expect(startedSince(issue, { listed: none, cover: r.curCover, visibility: '' })).toBe(false)
  })

  it('starts the coverage again when permissions change within a visit', () => {
    let r = noteListed({ lastActiveAt: t0 }, [], t0, { ...all, visibility: limited })
    r = noteListed(r, [], t0 + 1, { namespaces: ['db'], complete: true, visibility: '' })
    expect(r.curCover).toEqual({ vis: '', nsAt: { db: t0 + 1 } })
    r = noteListed(r, [], t0 + 2, { ...all, complete: false, visibility: limited })
    expect(r.curCover).toBeUndefined()
  })
})

describe('formatVisitTime', () => {
  it('names the day for the last week and the date before that', () => {
    const at = new Date(2026, 10, 27, 18, 40).getTime()
    expect(formatVisitTime(at, at + 3600_000, 'en-GB')).toBe('today 18:40')
    expect(formatVisitTime(at, at + 2 * 24 * 3600_000, 'en-GB')).toBe('Fri 18:40')
    expect(formatVisitTime(at, at + 9 * 24 * 3600_000, 'en-GB')).toBe('27 Nov, 18:40')
  })
})

describe('cloud line', () => {
  it('shows only with the row and with Cloud enabled', () => {
    expect(sinceRowShowsCloudLine({ rowVisible: true, cloudEnabled: true })).toBe(true)
    expect(sinceRowShowsCloudLine({ rowVisible: true, cloudEnabled: false })).toBe(false)
    expect(sinceRowShowsCloudLine({ rowVisible: false, cloudEnabled: true })).toBe(false)
  })
})

describe('storage', () => {
  afterEach(() => {
    vi.restoreAllMocks()
    window.localStorage.clear()
    resetVisitMemory()
  })

  it('persists the record and the opt-out', () => {
    updateVisit('k', (r) => advanceVisit(r, t0))
    expect(JSON.parse(window.localStorage.getItem('radar:since-last-visit:k')!)).toEqual({ lastActiveAt: t0 })
    resetVisitMemory()
    expect(readVisit('k')).toEqual({ lastActiveAt: t0 })
    turnSinceRowOff('ana')
    resetVisitMemory()
    expect(sinceRowTurnedOff('ana')).toBe(true)
    // Another person in the same browser still sees the row.
    expect(sinceRowTurnedOff('ben')).toBe(false)
  })

  it('keeps working in memory when storage is blocked, and forgets on reload', () => {
    vi.spyOn(window, 'localStorage', 'get').mockImplementation(() => {
      throw new DOMException('denied', 'SecurityError')
    })
    updateVisit('k', (r) => noteListed(advanceVisit(r, t0), ['a'], t0, all))
    updateVisit('k', (r) => advanceVisit(r, t0 + VISIT_GAP_MS + 1))
    expect(readVisit('k')?.anchor).toBe(t0)
    updateVisit('k', (r) => (r ? { ...r, closedAnchor: r.anchor } : undefined))
    expect(readVisit('k')?.closedAnchor).toBe(t0)
    turnSinceRowOff('')
    expect(sinceRowTurnedOff('')).toBe(true)

    resetVisitMemory()
    expect(readVisit('k')).toBeUndefined()
    expect(sinceRowTurnedOff('')).toBe(false)
  })

  it('keeps an accepted change for the page when a write fails', () => {
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new DOMException('full', 'QuotaExceededError')
    })
    turnSinceRowOff('')
    expect(sinceRowTurnedOff('')).toBe(true)
  })

  it('drops the stored record when a write fails, so a reload compares nothing', () => {
    updateVisit('k', (r) => noteListed(advanceVisit(r, t0), ['a'], t0, all))
    updateVisit('k', (r) => advanceVisit(r, t0 + VISIT_GAP_MS + 1))
    expect(readVisit('k')?.anchor).toBe(t0)
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new DOMException('full', 'QuotaExceededError')
    })
    updateVisit('k', (r) => noteListed(r!, ['b'], t0 + VISIT_GAP_MS + 2, all))
    expect(readVisit('k')?.cur).toEqual([hashId('b')])
    resetVisitMemory()
    expect(readVisit('k')).toBeUndefined()
  })

  it('ignores a record it cannot read', () => {
    window.localStorage.setItem('radar:since-last-visit:k', '{"lastActiveAt":"soon"}')
    expect(readVisit('k')).toBeUndefined()
    window.localStorage.setItem('radar:since-last-visit:k', 'not json')
    expect(readVisit('k')).toBeUndefined()
  })
})

describe('housekeeping', () => {
  it('drops records not active for a month, and keeps the rest', () => {
    updateVisit('old', () => ({ lastActiveAt: t0 - RECORD_MAX_AGE_MS - 1 }))
    updateVisit('recent', () => ({ lastActiveAt: t0 - 1000 }))
    turnSinceRowOff('alice')
    noteCloudSentence('alice', t0)
    pruneVisitRecords(t0)
    expect(readVisit('old')).toBeUndefined()
    expect(readVisit('recent')?.lastActiveAt).toBe(t0 - 1000)
    expect(sinceRowTurnedOff('alice')).toBe(true)
    expect(cloudSentenceAllowed('alice', t0)).toBe(true)
  })

  it('shows the Radar Cloud sentence on the first few visits only', () => {
    const anchors = Array.from({ length: CLOUD_SENTENCE_VISITS }, (_, i) => t0 + i)
    for (const a of anchors) {
      expect(cloudSentenceAllowed('bob', a)).toBe(true)
      noteCloudSentence('bob', a)
    }
    // A visit it already showed on keeps it, for as long as that visit lasts.
    expect(cloudSentenceAllowed('bob', anchors[0])).toBe(true)
    expect(cloudSentenceAllowed('bob', t0 + 100)).toBe(false)
    // Per person.
    expect(cloudSentenceAllowed('carol', t0 + 100)).toBe(true)
  })
})
