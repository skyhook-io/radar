import { useCallback, useEffect, useRef, useState, type ReactNode } from 'react'
import { clsx } from 'clsx'
import { useDockInsetTransition, useDockReservedHeight } from '@skyhook-io/k8s-ui'
import { CSS_EASE, DURATION_NORMAL, TRANSITION_DRAWER, sidePanelInsetTransition } from '../../utils/animation'
import { DialogHostOpenContext } from '@skyhook-io/k8s-ui/components/ui/DialogPortal'
import { useLeavingSurface, useOpeningKey } from '@skyhook-io/k8s-ui/hooks/useLeavingSurface'

const MIN_WIDTH = 500
const MAX_WIDTH_PERCENT = 0.8
const DEFAULT_WIDTH = 1000
const HEADER_HEIGHT = 49

// TRANSITION_DRAWER's clock, plus the insets that make room for a docked side
// panel. The width follows the pointer while its edge is dragged.
function drawerTransition(isResizing: boolean) {
  return [
    ...['translate', 'opacity', ...(isResizing ? [] : ['width'])].map((property) => `${property} ${DURATION_NORMAL}ms ${CSS_EASE}`),
    sidePanelInsetTransition('right'),
    sidePanelInsetTransition('max-width'),
  ].join(', ')
}

interface HelmDrawerFrameProps {
  onClose: () => void
  /** Controls slide-in/out animation (driven by useAnimatedUnmount) */
  isOpen: boolean
  /** Closed and sliding out (from useAnimatedUnmount): takes no more input, and gives focus back */
  isLeaving: boolean
  /** Right inset in px so the drawer sits beside a docked side panel (AI), not under it. */
  rightInset: number
  children: ReactNode
}

/** The Helm drawer's position, width and Esc handling, kept across a change of content. */
export function HelmDrawerFrame({ onClose, isOpen, isLeaving, rightInset, children }: HelmDrawerFrameProps) {
  const frameRef = useRef<HTMLDivElement>(null)
  const leavingSurface = useLeavingSurface(frameRef, isLeaving)
  const openingKey = useOpeningKey(isLeaving)
  const [drawerWidth, setDrawerWidth] = useState(DEFAULT_WIDTH)
  const [viewportWidth, setViewportWidth] = useState(() => (typeof window === 'undefined' ? DEFAULT_WIDTH : window.innerWidth))
  const [isResizing, setIsResizing] = useState(false)
  const resizeStartX = useRef(0)
  const resizeStartWidth = useRef(DEFAULT_WIDTH)
  const dockInset = useDockReservedHeight()
  const dockInsetTransition = useDockInsetTransition('bottom')

  useEffect(() => {
    // Closing edits the URL, which on the way out belongs to the next page.
    if (isLeaving) return
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') onClose()
    }
    document.addEventListener('keydown', handleKeyDown)
    return () => document.removeEventListener('keydown', handleKeyDown)
  }, [isLeaving, onClose])

  useEffect(() => {
    const handleWindowResize = () => setViewportWidth(window.innerWidth)
    handleWindowResize()
    window.addEventListener('resize', handleWindowResize)
    return () => window.removeEventListener('resize', handleWindowResize)
  }, [])

  const minDrawerWidth = Math.min(MIN_WIDTH, viewportWidth)
  const maxDrawerWidth = viewportWidth < MIN_WIDTH ? viewportWidth : Math.max(MIN_WIDTH, viewportWidth * MAX_WIDTH_PERCENT)
  const renderedDrawerWidth = Math.max(minDrawerWidth, Math.min(drawerWidth, maxDrawerWidth))

  const handleResizeStart = useCallback((e: React.MouseEvent) => {
    e.preventDefault()
    setIsResizing(true)
    resizeStartX.current = e.clientX
    resizeStartWidth.current = renderedDrawerWidth
  }, [renderedDrawerWidth])

  useEffect(() => {
    if (!isResizing) return

    document.body.style.cursor = 'ew-resize'
    document.body.style.userSelect = 'none'

    const handleMouseMove = (e: MouseEvent) => {
      const deltaX = resizeStartX.current - e.clientX
      const newWidth = resizeStartWidth.current + deltaX
      const viewport = window.innerWidth
      const minWidth = Math.min(MIN_WIDTH, viewport)
      const maxWidth = viewport < MIN_WIDTH ? viewport : Math.max(MIN_WIDTH, viewport * MAX_WIDTH_PERCENT)
      setDrawerWidth(Math.max(minWidth, Math.min(newWidth, maxWidth)))
    }
    const handleMouseUp = () => setIsResizing(false)
    document.addEventListener('mousemove', handleMouseMove)
    document.addEventListener('mouseup', handleMouseUp)
    return () => {
      document.body.style.cursor = ''
      document.body.style.userSelect = ''
      document.removeEventListener('mousemove', handleMouseMove)
      document.removeEventListener('mouseup', handleMouseUp)
    }
  }, [isResizing])

  return (
    <div
      ref={frameRef}
      {...leavingSurface}
      className={clsx(
        'fixed right-0 bg-theme-sheet border-l border-theme-border flex flex-col shadow-drawer z-40',
        TRANSITION_DRAWER,
        isOpen ? 'translate-x-0 opacity-100' : 'translate-x-full opacity-0'
      )}
      style={{ transition: `${drawerTransition(isResizing)}, ${dockInsetTransition}`, width: renderedDrawerWidth, maxWidth: `calc(100vw / var(--radar-zoom, 1) - ${rightInset}px)`, top: `calc(${HEADER_HEIGHT}px + var(--radar-titlebar-h, 0px))`, right: rightInset, bottom: dockInset }}
    >
      {/* Resize handle */}
      <div
        onMouseDown={handleResizeStart}
        className={clsx(
          'absolute left-0 top-0 bottom-0 w-2 cursor-ew-resize z-10 hover:bg-blue-500/50 transition-colors',
          'hidden sm:block',
          isResizing && 'bg-blue-500/50'
        )}
      />
      <DialogHostOpenContext.Provider key={openingKey} value={!isLeaving}>{children}</DialogHostOpenContext.Provider>
    </div>
  )
}
