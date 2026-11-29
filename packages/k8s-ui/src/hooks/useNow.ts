import { useEffect, useState } from 'react'

// useNow returns the current time, refreshed every intervalMs while active.
// Inactive it returns the time of the last render and runs no timer, so a
// graph with nothing in flight pays nothing.
export function useNow(active: boolean, intervalMs = 1000): number {
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    if (!active) return
    setNow(Date.now())
    const id = setInterval(() => setNow(Date.now()), intervalMs)
    return () => clearInterval(id)
  }, [active, intervalMs])
  return active ? now : Date.now()
}
