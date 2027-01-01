import { useEffect, useState, type ReactNode } from 'react'

/**
 * Holds a lazily loaded overlay closed until its closed state has painted once,
 * so its entrance transition plays. Put it inside the Suspense boundary: the
 * wait is then counted from when the chunk has loaded, not from the click.
 */
export function LazyEntrance({ isOpen, skip = false, children }: { isOpen: boolean; skip?: boolean; children: (isOpen: boolean) => ReactNode }) {
  const [painted, setPainted] = useState(skip)
  useEffect(() => {
    let frame = requestAnimationFrame(() => {
      frame = requestAnimationFrame(() => setPainted(true))
    })
    return () => cancelAnimationFrame(frame)
  }, [])
  return <>{children(isOpen && painted)}</>
}
