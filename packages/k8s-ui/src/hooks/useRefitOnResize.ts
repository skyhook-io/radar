import { useCallback, useEffect, useRef, useState } from 'react'

// A graph framed for one size stays framed for it: after the window or a
// panel resizes, its nodes can sit wholly outside the canvas. This re-frames
// on every size change until the user pans or zooms, after which the view is
// theirs; `release` hands it back (when the content itself changes).
export function useRefitOnResize(fit: () => void) {
  const [element, setElement] = useState<HTMLElement | null>(null)
  const userMoved = useRef(false)
  const fitRef = useRef(fit)
  fitRef.current = fit

  useEffect(() => {
    if (!element || typeof ResizeObserver === 'undefined') return
    let last = ''
    const observer = new ResizeObserver(([entry]) => {
      const { width, height } = entry.contentRect
      const size = `${Math.round(width)}x${Math.round(height)}`
      if (size === last || width === 0 || height === 0) return
      last = size
      if (!userMoved.current) fitRef.current()
    })
    observer.observe(element)
    return () => observer.disconnect()
  }, [element])

  // React Flow passes no event for a programmatic move (fitView, the zoom
  // buttons), so only a pan, drag or wheel gesture counts as the user's.
  const onUserMove = useCallback((event: unknown) => {
    if (event) userMoved.current = true
  }, [])
  const release = useCallback(() => {
    userMoved.current = false
  }, [])

  return { ref: setElement, onUserMove, release }
}
