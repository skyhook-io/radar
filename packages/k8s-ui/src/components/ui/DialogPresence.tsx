import { Fragment, useContext, useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { useAnimatedUnmount } from '../../hooks/useAnimatedUnmount'
import { overlayExitMs } from '../../utils/animation'
import { DialogHostOpenContext } from './DialogPortal'

/**
 * Lets a dialog that is rendered only while it is needed fade out when it goes:
 *
 *   <DialogPresence>{target && <RestartDialog target={target} onClose={…} />}</DialogPresence>
 *
 * For dialogs that start fresh on every opening, or that need their subject to
 * render at all. A dialog that is always mounted takes `open` instead. The
 * dialog has to be a DialogPortal underneath: that is what closes with its
 * host. Opening again during the fade mounts a new one.
 */
export function DialogPresence({ children }: { children: ReactNode }) {
  const open = Boolean(children)
  const hostOpen = useContext(DialogHostOpenContext)
  const held = useRef<ReactNode>(null)
  useLayoutEffect(() => {
    if (open) held.current = children
  })
  const [opening, setOpening] = useState({ open, count: 0 })
  if (opening.open !== open) setOpening({ open, count: opening.count + (open ? 1 : 0) })
  const { shouldRender } = useAnimatedUnmount(open, overlayExitMs('dialog'))
  useLayoutEffect(() => {
    if (!open && !shouldRender) held.current = null
  }, [open, shouldRender])
  if (!open && !shouldRender) return null
  return (
    <DialogHostOpenContext.Provider value={open && hostOpen}>
      <Fragment key={opening.count}>{open ? children : held.current}</Fragment>
    </DialogHostOpenContext.Provider>
  )
}
