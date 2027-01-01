import { useLayoutEffect, useRef, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { clsx } from 'clsx'
import { useAnimatedUnmount } from '../../hooks/useAnimatedUnmount'
import { TRANSITION_BACKDROP, TRANSITION_PANEL, overlayExitMs, overlayTransitionStyle } from '../../utils/animation'

interface SearchOverlayProps {
  open: boolean
  onClose: () => void
  ariaLabel: string
  /** The pane it covers and dims; the viewport when absent. */
  container?: HTMLElement | null
  children: ReactNode
}

/**
 * A search box over a graph, near the top of its pane. Render it always and
 * pass `open`. The caller handles the keys. It is in the DOM from the same
 * commit as `open`, so the caller can focus its input, and it keeps its last
 * results while it fades, since closing usually clears the query.
 */
export function SearchOverlay({ open, onClose, ariaLabel, container, children }: SearchOverlayProps) {
  const { shouldRender, isOpen } = useAnimatedUnmount(open, overlayExitMs('dialog'))
  const held = useRef<ReactNode>(null)
  useLayoutEffect(() => {
    if (open) held.current = children
    else if (!shouldRender) held.current = null
  })
  if (!open && !shouldRender) return null
  return createPortal(
    <div
      className={clsx(container ? 'absolute' : 'fixed', 'inset-0 z-50 flex items-start justify-center pt-[10vh]', !open && 'pointer-events-none')}
      inert={!open}
    >
      <div
        className={clsx('absolute inset-0 bg-theme-base/60 backdrop-blur-sm', TRANSITION_BACKDROP, isOpen ? 'opacity-100' : 'opacity-0')}
        style={overlayTransitionStyle(isOpen, 'dialog')}
        onClick={onClose}
      />
      <div
        role="dialog"
        aria-label={ariaLabel}
        className={clsx(
          'relative w-full max-w-lg mx-4 bg-theme-raised border border-theme-border rounded-xl shadow-theme-lg overflow-hidden',
          TRANSITION_PANEL,
          isOpen ? 'opacity-100 scale-100' : 'opacity-0 scale-95',
        )}
        style={overlayTransitionStyle(isOpen, 'dialog')}
      >
        {open ? children : held.current}
      </div>
    </div>,
    container ?? document.body,
  )
}
