import { useCallback, useSyncExternalStore } from 'react'

// One clock per cadence, shared by every card that shows a running time: a
// graph with hundreds of cards in flight runs one timer, not hundreds.
const clocks = new Map<number, { now: number; listeners: Set<() => void>; timer?: ReturnType<typeof setInterval> }>()

function clock(intervalMs: number) {
  let c = clocks.get(intervalMs)
  if (!c) {
    c = { now: Date.now(), listeners: new Set() }
    clocks.set(intervalMs, c)
  }
  return c
}

function subscribe(intervalMs: number, listener: () => void): () => void {
  const c = clock(intervalMs)
  c.listeners.add(listener)
  if (!c.timer) {
    c.now = Date.now()
    c.timer = setInterval(() => {
      c.now = Date.now()
      for (const l of c.listeners) l()
    }, intervalMs)
  }
  return () => {
    c.listeners.delete(listener)
    if (c.listeners.size === 0 && c.timer) {
      clearInterval(c.timer)
      c.timer = undefined
    }
  }
}

const noop = () => () => {}

// useNow returns the current time, refreshed every intervalMs while active.
// Inactive it subscribes to nothing and returns the time of the render.
export function useNow(active: boolean, intervalMs = 1000): number {
  const subscribeToClock = useCallback((listener: () => void) => subscribe(intervalMs, listener), [intervalMs])
  const now = useSyncExternalStore(
    active ? subscribeToClock : noop,
    // A stopped clock holds the time it stopped at.
    () => (active && clock(intervalMs).timer ? clock(intervalMs).now : 0),
    () => 0,
  )
  return active && now > 0 ? now : Date.now()
}
