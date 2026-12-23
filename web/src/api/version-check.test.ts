// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryObserver } from '@tanstack/react-query'
import { markDailyUpdateCheckAttempt, triggerDailyUpdateCheck, utcDay, versionCheckQueryOptions, type VersionInfo } from './client'

function memoryStorage() {
  const values = new Map<string, string>()
  return {
    getItem: (key: string) => values.get(key) ?? null,
    setItem: (key: string, value: string) => values.set(key, value),
  }
}

describe('version check polling', () => {
  const interval = (data?: Partial<VersionInfo>) =>
    versionCheckQueryOptions('/api').refetchInterval({ state: { data: data as VersionInfo | undefined } })

  it('checks again hourly on desktop while a release has no file yet or the check failed', () => {
    const hour = 60 * 60 * 1000
    expect(interval()).toBe(false)
    expect(interval({ installMethod: 'desktop', latestVersion: '1.2.3', pendingVersion: '1.3.0' })).toBe(hour)
    expect(interval({ installMethod: 'desktop', error: 'GitHub API returned 500' })).toBe(hour)
    expect(interval({ installMethod: 'desktop', latestVersion: '1.3.0', updateAvailable: true })).toBe(false)
    expect(interval({ installMethod: 'homebrew', error: 'GitHub API returned 500' })).toBe(false)
  })

  it('finds the files of a pending release after a failed check in between', async () => {
    vi.useFakeTimers()
    const answers: Partial<VersionInfo>[] = [
      { installMethod: 'desktop', latestVersion: '1.2.3', pendingVersion: '1.3.0' },
      { installMethod: 'desktop', error: 'GitHub API returned 500' },
      { installMethod: 'desktop', latestVersion: '1.3.0', updateAvailable: true },
    ]
    const queryFn = vi.fn(async () => answers[Math.min(queryFn.mock.calls.length, answers.length) - 1] as VersionInfo)
    const client = new QueryClient()
    const observer = new QueryObserver(client, { ...versionCheckQueryOptions('/api'), queryFn })
    const stop = observer.subscribe(() => {})
    try {
      await vi.advanceTimersByTimeAsync(2 * 60 * 60 * 1000 + 1000)
      expect(observer.getCurrentResult().data?.updateAvailable).toBe(true)
      await vi.advanceTimersByTimeAsync(3 * 60 * 60 * 1000)
      expect(queryFn).toHaveBeenCalledTimes(3)
    } finally {
      stop()
      client.clear()
      vi.useRealTimers()
    }
  })
})

describe('the last offer across failed checks', () => {
  it('is dropped by a check that offers nothing, until a new offer', () => {
    const client = new QueryClient()
    const key = ['version-check', '/api']
    const stop = new QueryObserver(client, { ...versionCheckQueryOptions('/api'), enabled: false }).subscribe(() => {})
    // The manual check writes its result the same way.
    const after = (info: Partial<VersionInfo>) => {
      client.setQueryData(key, info)
      return client.getQueryData<VersionInfo>(key)?.lastOffered
    }
    const failed = { updateAvailable: false, error: 'GitHub API returned 500' }
    expect(after(failed)).toBeUndefined()
    after({ updateAvailable: true, latestVersion: '1.3.0' })
    expect(after(failed)).toBe(true)
    expect(after(failed)).toBe(true)
    after({ updateAvailable: false, latestVersion: '1.2.3' })
    expect(after(failed)).toBe(false)
    expect(after(failed)).toBe(false)
    after({ updateAvailable: true, latestVersion: '1.3.1' })
    expect(after(failed)).toBe(true)
    stop()
    client.clear()
  })
})

describe('daily update checks', () => {
  it('uses UTC days', () => {
    expect(utcDay(new Date('2026-08-29T23:59:59-07:00'))).toBe('2026-08-30')
  })

  it('attempts once per API base and UTC day', () => {
    const storage = memoryStorage()
    expect(markDailyUpdateCheckAttempt(storage, '/api', new Date('2026-08-29T10:00:00Z'))).toBe(true)
    expect(markDailyUpdateCheckAttempt(storage, '/api', new Date('2026-08-29T20:00:00Z'))).toBe(false)
    expect(markDailyUpdateCheckAttempt(storage, '/api', new Date('2026-08-30T10:00:00Z'))).toBe(true)
    expect(markDailyUpdateCheckAttempt(storage, '/c/cluster-a/api', new Date('2026-08-30T10:00:00Z'))).toBe(true)
  })

  it('skips the attempt when storage is unavailable', () => {
    const storage = {
      getItem: () => null,
      setItem: () => { throw new Error('blocked') },
    }
    expect(markDailyUpdateCheckAttempt(storage, '/api', new Date('2026-08-29T10:00:00Z'))).toBe(false)
  })
})

describe('triggerDailyUpdateCheck', () => {
  beforeEach(() => {
    const values = new Map<string, string>()
    vi.stubGlobal('localStorage', {
      getItem: (key: string) => values.get(key) ?? null,
      setItem: (key: string, value: string) => values.set(key, value),
    })
  })

  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it.each(['local', 'cloud', undefined] as const)('does not report in %s mode', async (mode) => {
    const fetch = vi.fn<typeof globalThis.fetch>(async () => new Response(null, { status: 204 }))
    vi.stubGlobal('fetch', fetch)
    await triggerDailyUpdateCheck(mode)
    expect(fetch).not.toHaveBeenCalled()
  })

  it('sends one bodyless in-cluster attempt per day', async () => {
    const fetch = vi.fn<typeof globalThis.fetch>(async () => new Response(null, { status: 204 }))
    vi.stubGlobal('fetch', fetch)

    await triggerDailyUpdateCheck('in-cluster')
    await triggerDailyUpdateCheck('in-cluster')

    expect(fetch).toHaveBeenCalledOnce()
    expect(fetch).toHaveBeenCalledWith('/api/version-check/browser', expect.objectContaining({
      method: 'POST',
      credentials: 'same-origin',
      keepalive: true,
    }))
    expect(fetch.mock.calls[0][1]).not.toHaveProperty('body')
  })

  it('does not retry a failed daily attempt', async () => {
    const fetch = vi.fn<typeof globalThis.fetch>(async () => { throw new Error('offline') })
    vi.stubGlobal('fetch', fetch)

    await expect(triggerDailyUpdateCheck('in-cluster')).rejects.toThrow('offline')
    await triggerDailyUpdateCheck('in-cluster')
    expect(fetch).toHaveBeenCalledOnce()
  })
})
