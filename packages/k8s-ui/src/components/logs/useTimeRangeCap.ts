import { useState, useRef, useCallback } from 'react'
import { MAX_BUFFER_SIZE } from './useLogBuffer'

const CLOCK_SKEW_MS = 5_000
const NO_CAP = { pods: new Set<string>() as ReadonlySet<string>, overflow: false }

export function useTimeRangeCap(maxLines: number, perContainer = false) {
  const [cap, setCap] = useState(NO_CAP)
  const stateRef = useRef({ active: false, sourceCap: false, total: 0, cutoffs: new Map<string, number>(), counts: new Map<string, number>(), pods: new Set<string>() })

  const startLive = useCallback((isTimeRange: boolean) => {
    stateRef.current = { active: true, sourceCap: isTimeRange, total: 0, cutoffs: new Map(), counts: new Map(), pods: new Set() }
    setCap(NO_CAP)
  }, [])

  const reset = useCallback(() => {
    stateRef.current.active = false
    setCap(NO_CAP)
  }, [])

  const recordLiveLine = useCallback((pod: string, container: string, timestamp: string) => {
    const state = stateRef.current
    if (!state.active) return
    const key = `${pod}\0${container}`
    let cutoff = state.cutoffs.get(key)
    if (cutoff === undefined) state.cutoffs.set(key, cutoff = Date.now() + CLOCK_SKEW_MS)
    const ts = Date.parse(timestamp)
    if (Number.isNaN(ts) || ts > cutoff) return
    if (++state.total > MAX_BUFFER_SIZE) { state.active = false; setCap({ pods: NO_CAP.pods, overflow: true }); return }
    if (!state.sourceCap || state.pods.has(pod)) return
    const next = (state.counts.get(key) ?? 0) + 1
    state.counts.set(key, next)
    if (next >= maxLines) { state.pods.add(pod); setCap({ pods: new Set(state.pods), overflow: false }) }
  }, [maxLines])

  // A replacement Pod can reuse the name, and its log is replayed from the start.
  const forgetPod = useCallback((pod: string) => {
    for (const map of [stateRef.current.cutoffs, stateRef.current.counts]) {
      for (const key of [...map.keys()]) if (key.startsWith(`${pod}\0`)) map.delete(key)
    }
  }, [])

  const checkSnapshot = useCallback((isTimeRange: boolean, lines: Iterable<{ pod?: string; container: string }>) => {
    stateRef.current.active = false
    const counts = new Map<string, number>()
    const pods = new Set<string>()
    let total = 0
    for (const line of lines) {
      if (++total > MAX_BUFFER_SIZE) { setCap({ pods: NO_CAP.pods, overflow: true }); return }
      if (!isTimeRange) continue
      const pod = line.pod ?? ''
      if (pods.has(pod)) continue
      const key = `${pod}\0${line.container}`
      const next = (counts.get(key) ?? 0) + 1
      if (next >= maxLines) pods.add(pod)
      else counts.set(key, next)
    }
    setCap(pods.size > 0 ? { pods, overflow: false } : NO_CAP)
  }, [maxLines])

  const notice = (showSourceCap = cap.pods.size > 0) => cap.overflow
    ? `Radar keeps the newest ${MAX_BUFFER_SIZE.toLocaleString()} lines. Some of the requested lines may be missing.`
    : showSourceCap
    ? `Loaded the newest ${maxLines.toLocaleString()} lines${perContainer ? ' per container' : ''} of this range. Older lines may be missing.`
    : null

  return { cappedPods: cap.pods, notice, reset, startLive, recordLiveLine, forgetPod, checkSnapshot }
}
