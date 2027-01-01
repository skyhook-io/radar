import { forwardRef, useCallback, useLayoutEffect, useRef, useState, type HTMLAttributes } from 'react'
import { createPortal } from 'react-dom'
import { clsx } from 'clsx'
import { useAnimatedUnmount } from '../../hooks/useAnimatedUnmount'
import { TRANSITION_MENU, overlayExitMs, overlayTransitionStyle } from '../../utils/animation'

/** The corner or edge that touches the trigger. */
export type PopoverOrigin = 'top-left' | 'top-right' | 'top' | 'bottom-left' | 'bottom-right'

const ORIGIN_CLASS: Record<PopoverOrigin, string> = {
  'top-left': 'origin-top-left',
  'top-right': 'origin-top-right',
  top: 'origin-top',
  'bottom-left': 'origin-bottom-left',
  'bottom-right': 'origin-bottom-right',
}

export interface PopoverSurfaceProps extends HTMLAttributes<HTMLDivElement> {
  open: boolean
  origin: PopoverOrigin
  /** Render into document.body, where nothing on the page can clip it. */
  portal?: boolean
}

/**
 * The box of a menu or popover: it grows from the corner at its trigger and
 * fades out when `open` goes false. The caller keeps the placement and look
 * (`className`, `style`), the keyboard handling and what closes it.
 *
 * Render it always and pass `open`, not `{open && <PopoverSurface …>}`. It is
 * in the DOM from the same commit as `open`, so an effect keyed on `open` can
 * focus or measure it. While it leaves it can't be clicked or hold focus, and
 * keeps the last content and position it was open with, so the caller is free
 * to clear both on close.
 */
export const PopoverSurface = forwardRef<HTMLDivElement, PopoverSurfaceProps>(function PopoverSurface(
  { open, portal = false, ...props },
  ref,
) {
  const { shouldRender, isOpen } = useAnimatedUnmount(open, overlayExitMs('menu'))
  const held = useRef<typeof props | null>(null)
  useLayoutEffect(() => {
    if (open) held.current = props
    else if (!shouldRender) held.current = null
  })
  // Opening again during the exit starts a new one, so autoFocus and scroll
  // position behave as on any other opening.
  const [opening, setOpening] = useState({ open, count: 0 })
  if (opening.open !== open) setOpening({ open, count: opening.count + (open ? 1 : 0) })

  const box = useRef<HTMLDivElement | null>(null)
  const attach = useCallback((el: HTMLDivElement | null) => {
    box.current = el
    if (typeof ref === 'function') return ref(el) // may return its own cleanup
    if (ref) ref.current = el
  }, [ref])
  // Let go of focus at once, as removing the element would: a caller that puts
  // focus back on its trigger looks for it on the page right after closing.
  useLayoutEffect(() => {
    if (!open && box.current?.contains(document.activeElement)) (document.activeElement as HTMLElement).blur()
  }, [open])

  const shown = open ? props : shouldRender ? held.current : null
  if (!shown) return null
  const { origin, className, style, children, ...rest } = shown
  const surface = (
    <div
      {...rest}
      key={opening.count}
      ref={attach}
      inert={!open}
      className={clsx(
        className,
        ORIGIN_CLASS[origin],
        TRANSITION_MENU,
        isOpen ? 'opacity-100 translate-y-0 scale-100' : `opacity-0 scale-[0.97] ${origin.startsWith('top') ? '-translate-y-1' : 'translate-y-1'}`,
        !open && 'pointer-events-none',
      )}
      style={{ ...style, ...overlayTransitionStyle(isOpen, 'menu') }}
    >
      {children}
    </div>
  )
  return portal ? createPortal(surface, document.body) : surface
})
