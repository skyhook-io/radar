// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { GitOpsSyncWindowSummary } from '../../types/gitops-insights'
import { deriveArgoSyncWindowState, formatSyncWindowNextChange, formatSyncWindowSentenceTiming, formatSyncWindowTimingPhrase, useSyncWindowRefresh } from './useSyncWindowRefresh'

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

function Harness({
  appKey,
  syncWindow,
  recheckAt,
  refetch,
}: {
  appKey: string
  syncWindow?: GitOpsSyncWindowSummary | null
  recheckAt?: string | null
  refetch: (opts?: { cancelRefetch?: boolean }) => Promise<unknown>
}) {
  useSyncWindowRefresh({ appKey, syncWindow, recheckAt, refetch })
  return null
}

describe('useSyncWindowRefresh', () => {
  let container: HTMLDivElement
  let root: Root

  beforeEach(() => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-06-01T12:00:00Z'))
    container = document.createElement('div')
    document.body.appendChild(container)
    root = createRoot(container)
    Object.defineProperty(document, 'visibilityState', { value: 'visible', configurable: true })
  })

  afterEach(async () => {
    await act(async () => { root.unmount() })
    container.remove()
    vi.useRealTimers()
  })

  it('fires at boundary + 1500ms slack with cancelRefetch: false', async () => {
    const refetch = vi.fn().mockResolvedValue({ data: {} })
    await act(async () => {
      root.render(
        <Harness
          appKey="ctx/argocd/billing"
          syncWindow={{ autoBlocked: true, nextChange: '2026-06-01T12:01:00Z' }}
          refetch={refetch}
        />,
      )
    })

    await act(async () => { await vi.advanceTimersByTimeAsync(61_000) })
    expect(refetch).not.toHaveBeenCalled()

    await act(async () => { await vi.advanceTimersByTimeAsync(500) })
    expect(refetch).toHaveBeenCalledTimes(1)
    expect(refetch).toHaveBeenCalledWith({ cancelRefetch: false })
  })

  it('chunks waits longer than 6 hours without firing early and fires at the true boundary', async () => {
    const refetch = vi.fn().mockResolvedValue({ data: {} })
    await act(async () => {
      root.render(
        <Harness
          appKey="ctx/argocd/billing"
          syncWindow={{ autoBlocked: true, nextChange: '2026-06-01T22:00:00Z' }}
          refetch={refetch}
        />,
      )
    })

    // Advance 9 hours (past first 6h chunk, still 1h before boundary).
    await act(async () => { await vi.advanceTimersByTimeAsync(9 * 60 * 60 * 1000) })
    expect(refetch).not.toHaveBeenCalled()

    // Advance past the 10h boundary + 1500ms slack.
    await act(async () => { await vi.advanceTimersByTimeAsync(60 * 60 * 1000 + 1500) })
    expect(refetch).toHaveBeenCalledTimes(1)
  })

  it('recovers across 90s client clock skew using fast retries then capped 60s slow retries', async () => {
    const refetch = vi.fn().mockResolvedValue({ data: {} })
    // Boundary already 90s in the past relative to browser clock.
    await act(async () => {
      root.render(
        <Harness
          appKey="ctx/argocd/billing"
          syncWindow={{ autoBlocked: true, nextChange: '2026-06-01T11:58:30Z' }}
          refetch={refetch}
        />,
      )
    })

    // 3 fast 15s retries.
    await act(async () => { await vi.advanceTimersByTimeAsync(15_000) })
    expect(refetch).toHaveBeenCalledTimes(1)
    await act(async () => { await vi.advanceTimersByTimeAsync(15_000) })
    expect(refetch).toHaveBeenCalledTimes(2)
    await act(async () => { await vi.advanceTimersByTimeAsync(15_000) })
    expect(refetch).toHaveBeenCalledTimes(3)

    // Switches to 60s slow retry rather than abandoning the page.
    await act(async () => { await vi.advanceTimersByTimeAsync(30_000) })
    expect(refetch).toHaveBeenCalledTimes(3)
    await act(async () => { await vi.advanceTimersByTimeAsync(30_000) })
    expect(refetch).toHaveBeenCalledTimes(4)
  })

  it('retries after transient 503 error and stops permanently on terminal 403/404', async () => {
    const refetch = vi.fn()
      .mockResolvedValueOnce({ error: { status: 503 } })
      .mockResolvedValueOnce({ error: { status: 403 } })
    await act(async () => {
      root.render(
        <Harness
          appKey="ctx/argocd/billing"
          syncWindow={{ autoBlocked: true, nextChange: '2026-06-01T12:00:10Z' }}
          refetch={refetch}
        />,
      )
    })

    await act(async () => { await vi.advanceTimersByTimeAsync(11_500) })
    expect(refetch).toHaveBeenCalledTimes(1)
    // 503 should schedule a retry after 15s.
    await act(async () => { await vi.advanceTimersByTimeAsync(15_000) })
    expect(refetch).toHaveBeenCalledTimes(2)
    // 403 is terminal — no further retries even after 5 minutes.
    await act(async () => { await vi.advanceTimersByTimeAsync(5 * 60_000) })
    expect(refetch).toHaveBeenCalledTimes(2)
  })

  it('refetches immediately on visibilitychange or online wake after an overdue boundary', async () => {
    const refetch = vi.fn().mockResolvedValue({ data: {} })
    await act(async () => {
      root.render(
        <Harness
          appKey="ctx/argocd/billing"
          syncWindow={{ autoBlocked: true, nextChange: '2026-06-01T12:10:00Z' }}
          refetch={refetch}
        />,
      )
    })

    // Tab hides, wall clock jumps past deadline (laptop sleep).
    Object.defineProperty(document, 'visibilityState', { value: 'hidden', configurable: true })
    await act(async () => { document.dispatchEvent(new Event('visibilitychange')) })
    vi.setSystemTime(new Date('2026-06-01T12:15:00Z'))

    Object.defineProperty(document, 'visibilityState', { value: 'visible', configurable: true })
    await act(async () => { document.dispatchEvent(new Event('visibilitychange')) })
    expect(refetch).toHaveBeenCalledTimes(1)

    // Network reconnect when overdue also reconciles.
    await act(async () => { window.dispatchEvent(new Event('online')) })
    expect(refetch).toHaveBeenCalledTimes(2)
  })

  it('resets retry budget when switching apps with identical boundary timestamp', async () => {
    const refetch = vi.fn().mockResolvedValue({ error: { status: 404 } })
    const sw: GitOpsSyncWindowSummary = { autoBlocked: true, nextChange: '2026-06-01T12:00:05Z' }
    await act(async () => {
      root.render(<Harness appKey="ctx/argocd/app-a" syncWindow={sw} refetch={refetch} />)
    })
    await act(async () => { await vi.advanceTimersByTimeAsync(6_500) })
    expect(refetch).toHaveBeenCalledTimes(1)

    // App A stopped on 404; switching to App B must start a fresh timer/budget.
    refetch.mockResolvedValue({ data: {} })
    await act(async () => {
      root.render(<Harness appKey="ctx/argocd/app-b" syncWindow={sw} refetch={refetch} />)
    })
    await act(async () => { await vi.advanceTimersByTimeAsync(15_000) })
    expect(refetch).toHaveBeenCalledTimes(2)
  })

  it('refetches from standalone recheckAt when syncWindow is absent (indeterminate policy with future full deny)', async () => {
    const refetch = vi.fn().mockResolvedValue({ data: {} })
    await act(async () => {
      root.render(<Harness appKey="ctx/argocd/app" syncWindow={undefined} recheckAt="2026-06-01T12:00:10Z" refetch={refetch} />)
    })
    await act(async () => { await vi.advanceTimersByTimeAsync(11_499) })
    expect(refetch).not.toHaveBeenCalled()
    await act(async () => { await vi.advanceTimersByTimeAsync(1) })
    expect(refetch).toHaveBeenCalledTimes(1)
  })
})

describe('formatSyncWindowNextChange', () => {
  it('formats relative duration, local time, and UTC tooltip', () => {
    const now = Date.parse('2026-06-01T15:00:00Z')
    const out = formatSyncWindowNextChange('2026-06-01T17:15:00Z', now)
    expect(out).not.toBeNull()
    expect(out!.short).toMatch(/^in 2h 15m \(.+\)$/)
    expect(out!.tooltip).toContain('2026-06-01T17:15:00Z')
  })

  it('returns null for missing or invalid timestamps', () => {
    expect(formatSyncWindowNextChange(undefined)).toBeNull()
    expect(formatSyncWindowNextChange('not-a-date')).toBeNull()
  })

  it('normalizes 59m30s to in 1h rather than in 60m', () => {
    const now = Date.parse('2026-06-01T15:00:00Z')
    const out = formatSyncWindowNextChange('2026-06-01T15:59:30Z', now)
    expect(out?.short).toMatch(/^in 1h \(.+\)$/)
  })

  it('marks overdue timestamps (>5s past) as rechecking instead of shortly', () => {
    const now = Date.parse('2026-06-01T15:00:10Z')
    const out = formatSyncWindowNextChange('2026-06-01T15:00:00Z', now)
    expect(out?.isOverdue).toBe(true)
    expect(out?.short).toBe('rechecking…')
    expect(out?.relative).toBe('rechecking')
  })
})

describe('formatSyncWindowTimingPhrase', () => {
  it('uses explicit transition labels without nested parentheses', () => {
    const now = Date.parse('2026-06-01T15:00:00Z')
    const future = formatSyncWindowNextChange('2026-06-01T17:15:00Z', now)
    expect(formatSyncWindowTimingPhrase({ manualBlocked: true, nextState: 'allow' }, future)).toMatch(/^until .+ \(in 2h 15m\)$/)
    expect(formatSyncWindowTimingPhrase({ manualBlocked: true, nextState: 'manual_only' }, future)).toMatch(/^manual opens .+ \(in 2h 15m\)$/)
    expect(formatSyncWindowTimingPhrase({ manualBlocked: false, nextState: 'deny' }, future)).toMatch(/^manual closes .+ \(in 2h 15m\)$/)
    expect(formatSyncWindowTimingPhrase({ manualBlocked: true }, future)).toMatch(/^changes .+ \(in 2h 15m\)$/)

    const overdue = formatSyncWindowNextChange('2026-06-01T14:59:00Z', now)
    expect(formatSyncWindowTimingPhrase({ manualBlocked: true, nextState: 'allow' }, overdue)).toBe('rechecking…')
  })
})

describe('formatSyncWindowSentenceTiming & deriveArgoSyncWindowState', () => {
  it('produces grammatical dialog prose suffixes for every nextState', () => {
    const now = Date.parse('2026-06-01T15:00:00Z')
    const future = formatSyncWindowNextChange('2026-06-01T17:15:00Z', now)
    expect(formatSyncWindowSentenceTiming({ manualBlocked: true, nextState: 'allow' }, future)).toMatch(/^ until .+ \(in 2h 15m\)$/)
    expect(formatSyncWindowSentenceTiming({ manualBlocked: true, nextState: 'manual_only' }, future)).toMatch(/^ \(manual sync opens at .+, in 2h 15m\)$/)
    expect(formatSyncWindowSentenceTiming({ manualBlocked: false, nextState: 'deny' }, future)).toMatch(/^ \(manual sync closes at .+, in 2h 15m\)$/)
    expect(formatSyncWindowSentenceTiming({ manualBlocked: true }, future)).toMatch(/^ \(next change at .+, in 2h 15m\)$/)
  })

  it('distinguishes closed, loading, error, older-Radar unknown, and evaluated ready states', () => {
    expect(deriveArgoSyncWindowState({ isPending: true }, false)).toBeUndefined()
    expect(deriveArgoSyncWindowState({ isPending: true }, true)).toBe('loading')
    expect(deriveArgoSyncWindowState({ isError: true, data: { summary: { tool: 'argocd', kind: 'Application', syncWindowStatus: 'evaluated' } } }, true)).toBe('unknown')
    // Older Radar omits syncWindowStatus on an Argo Application -> must treat as unknown, never ready!
    expect(deriveArgoSyncWindowState({ data: { summary: { tool: 'argocd', kind: 'Application' } } }, true)).toBe('unknown')
    expect(deriveArgoSyncWindowState({ data: { summary: { tool: 'argocd', kind: 'Application', syncWindowStatus: 'unknown' } } }, true)).toBe('unknown')
    expect(deriveArgoSyncWindowState({ data: { summary: { tool: 'argocd', kind: 'Application', syncWindowStatus: 'evaluated' } } }, true)).toBe('ready')
  })
})
