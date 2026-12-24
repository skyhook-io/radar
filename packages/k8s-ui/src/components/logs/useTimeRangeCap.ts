import { useState, useRef, useCallback } from 'react'

export const LIVE_REPLAY_WINDOW_MS = 5_000

export function useTimeRangeCap(maxLines: number, perContainer = false) {
  const [capped, setCapped] = useState(false)
  const stateRef = useRef({ limit: 0, replayUntil: 0, counts: new Map<string, number>() })

  const startLive = useCallback((isTimeRange: boolean) => {
    stateRef.current = { limit: isTimeRange ? maxLines : 0, replayUntil: isTimeRange ? Infinity : 0, counts: new Map() }
    setCapped(false)
  }, [maxLines])

  const reset = useCallback(() => startLive(false), [startLive])

  const markConnected = useCallback(() => {
    if (stateRef.current.limit > 0) stateRef.current.replayUntil = Date.now() + LIVE_REPLAY_WINDOW_MS
  }, [])

  const recordLiveLine = useCallback((pod: string, container: string) => {
    const state = stateRef.current
    if (state.limit === 0 || Date.now() > state.replayUntil) return
    const key = `${pod}\0${container}`
    const next = (state.counts.get(key) ?? 0) + 1
    state.counts.set(key, next)
    if (next >= state.limit) { state.limit = 0; setCapped(true) }
  }, [])

  const checkSnapshot = useCallback((isTimeRange: boolean, lines: Iterable<{ pod?: string; container: string }>) => {
    stateRef.current = { limit: 0, replayUntil: 0, counts: new Map() }
    if (!isTimeRange) { setCapped(false); return }
    const counts = new Map<string, number>()
    for (const line of lines) {
      const key = `${line.pod ?? ''}\0${line.container}`
      const next = (counts.get(key) ?? 0) + 1
      if (next >= maxLines) { setCapped(true); return }
      counts.set(key, next)
    }
    setCapped(false)
  }, [maxLines])

  const notice = capped
    ? `Showing the newest ${maxLines.toLocaleString()} lines${perContainer ? ' per container' : ''} of this range. Older lines may be missing.`
    : null

  return { notice, reset, startLive, markConnected, recordLiveLine, checkSnapshot }
}
