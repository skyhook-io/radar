import { useState, useRef, useCallback } from 'react'
import { MAX_BUFFER_SIZE } from './useLogBuffer'

const CLOCK_SKEW_MS = 5_000
const NO_CAP = { pods: new Set<string>() as ReadonlySet<string>, limit: 0, overflow: false }

export function useTimeRangeCap(maxLines: number, perContainer = false) {
  const [cap, setCap] = useState(NO_CAP)
  const stateRef = useRef({ active: false, limit: null as number | null, total: 0, cutoffs: new Map<string, number>(), counts: new Map<string, number>(), pods: new Set<string>() })

  // limit: the lines requested per container, or null when reaching it hides nothing.
  const startLive = useCallback((limit: number | null) => {
    stateRef.current = { active: true, limit, total: 0, cutoffs: new Map(), counts: new Map(), pods: new Set() }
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
    if (++state.total > MAX_BUFFER_SIZE) { state.active = false; setCap({ ...NO_CAP, overflow: true }); return }
    if (state.limit === null || state.pods.has(pod)) return
    const next = (state.counts.get(key) ?? 0) + 1
    state.counts.set(key, next)
    if (next >= state.limit) { state.pods.add(pod); setCap({ pods: new Set(state.pods), limit: state.limit, overflow: false }) }
  }, [])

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
      if (++total > MAX_BUFFER_SIZE) { setCap({ ...NO_CAP, overflow: true }); return }
      if (!isTimeRange) continue
      const pod = line.pod ?? ''
      if (pods.has(pod)) continue
      const key = `${pod}\0${line.container}`
      const next = (counts.get(key) ?? 0) + 1
      if (next >= maxLines) pods.add(pod)
      else counts.set(key, next)
    }
    setCap(pods.size > 0 ? { pods, limit: maxLines, overflow: false } : NO_CAP)
  }, [maxLines])

  const notice = (showSourceCap = cap.pods.size > 0) => cap.overflow
    ? `Radar keeps up to ${MAX_BUFFER_SIZE.toLocaleString()} lines. Some of the requested lines may be missing.`
    : !showSourceCap
    ? null
    : cap.limit < maxLines
    ? `Radar keeps up to ${MAX_BUFFER_SIZE.toLocaleString()} lines, so it loaded up to ${cap.limit.toLocaleString()} per container. Older lines may be missing.`
    : `Loaded up to ${maxLines.toLocaleString()} lines${perContainer ? ' per container' : ''}. Older lines may be missing.`

  return { cappedPods: cap.pods, notice, reset, startLive, recordLiveLine, forgetPod, checkSnapshot }
}
