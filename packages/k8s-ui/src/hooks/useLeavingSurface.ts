import { useCallback, useLayoutEffect, useRef, useState, type FocusEvent, type RefObject } from 'react'

/**
 * Root props for a surface that stays mounted to slide away after it closes
 * (see useAnimatedUnmount). On its way out it can't be clicked or tabbed into,
 * and focus that was inside goes back to where it came from as it closes, not
 * once it has gone.
 */
export function useLeavingSurface(ref: RefObject<HTMLElement | null>, isLeaving: boolean) {
  const openerRef = useRef<HTMLElement | null>(null)
  const lastFocusedRef = useRef<EventTarget | null>(null)
  const onFocus = useCallback((e: FocusEvent<HTMLElement>) => {
    const surface = e.currentTarget
    const from = e.relatedTarget
    // React bubbles focus from dialogs opened here too, though the DOM has them
    // elsewhere. Coming back from one is not coming from outside.
    const cameFromHere = from !== null && from === lastFocusedRef.current
    lastFocusedRef.current = e.target
    if (!surface.contains(e.target) || cameFromHere) return
    if (from instanceof HTMLElement && !surface.contains(from)) openerRef.current = from
  }, [])

  useLayoutEffect(() => {
    if (!isLeaving) return
    const opener = openerRef.current
    openerRef.current = null
    // The last place focused here may be a dialog that is closing along with it.
    const active = document.activeElement
    const wasInside = ref.current?.contains(active) || (active !== null && active === lastFocusedRef.current)
    if (wasInside && opener?.isConnected) opener.focus({ preventScroll: true })
  }, [isLeaving, ref])

  return { inert: isLeaving, onFocus }
}

/**
 * Key for that surface's content. Reopened before it has left, it starts over,
 * as it does once it has gone: an edit or a confirmation made for one thing
 * must not carry over to the next.
 */
export function useOpeningKey(isLeaving: boolean) {
  const [opening, setOpening] = useState({ isLeaving, count: 0 })
  if (opening.isLeaving !== isLeaving) setOpening({ isLeaving, count: opening.count + (isLeaving ? 0 : 1) })
  return opening.count
}
