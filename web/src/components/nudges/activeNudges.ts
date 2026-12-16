import { useEffect, useSyncExternalStore } from 'react'

// Nudges (the star callout, the update notice, the usage-stats card, the
// Product Hunt card, What's New and the poll) each mark
// themselves visible here. Low-priority nudges read it and stay away while
// anything else is showing, so a person never gets two asks at once.
// Counted per id: one nudge can be mounted in two places (the update notice
// floats in the corner and sits in Settings), and one instance hiding must not
// clear the other.
const active = new Map<string, number>()
// Nudges seen since this page loaded, visible or not now. A low-priority nudge
// stays away for the rest of a load in which another one appeared.
const seenThisLoad = new Set<string>()
const listeners = new Set<() => void>()
let version = 0

function emit() {
  version++
  listeners.forEach((l) => l())
}

function subscribe(listener: () => void) {
  listeners.add(listener)
  return () => {
    listeners.delete(listener)
  }
}

/** Marks one instance of a nudge visible. Pair every call with releaseNudge. */
export function retainNudge(id: string) {
  seenThisLoad.add(id)
  const count = active.get(id) ?? 0
  active.set(id, count + 1)
  if (count === 0) emit()
}

/** Marks one instance of a nudge hidden again. */
export function releaseNudge(id: string) {
  const count = active.get(id) ?? 0
  if (count <= 1) {
    if (active.delete(id)) emit()
  } else active.set(id, count - 1)
}

/** Marks a nudge visible while `visible` is true, and clears it on unmount. */
export function useNudgeVisible(id: string, visible: boolean) {
  useEffect(() => {
    if (!visible) return
    retainNudge(id)
    return () => releaseNudge(id)
  }, [id, visible])
}

/** True when any nudge other than `self` is showing. */
export function otherNudgeVisible(self?: string): boolean {
  for (const id of active.keys()) if (id !== self) return true
  return false
}

export function useOtherNudgeVisible(self?: string): boolean {
  useSyncExternalStore(subscribe, () => version)
  return otherNudgeVisible(self)
}

/** True when a nudge other than `self` has shown since this page loaded. */
export function otherNudgeSeenThisLoad(self?: string): boolean {
  for (const id of seenThisLoad) if (id !== self) return true
  return false
}

/** Test-only reset. */
export function resetNudgesForTest() {
  active.clear()
  seenThisLoad.clear()
  emit()
}
