import { useEffect } from 'react'
import { useReactFlow, useStore } from '@xyflow/react'

const LINE_DELTA_PX = 20
const PAGE_DELTA_PX = 240
// Require horizontal delta to dominate vertical delta so slightly diagonal
// vertical trackpad zoom gestures don't jitter into horizontal pan.
const HORIZONTAL_DOMINANCE_RATIO = 1.5

function normalizeWheelDelta(delta: number, deltaMode: number): number {
  if (deltaMode === 1) return delta * LINE_DELTA_PX
  if (deltaMode === 2) return delta * PAGE_DELTA_PX
  return delta
}

/**
 * Pure helper exported for unit testing: returns the horizontal pan delta in CSS pixels
 * when a wheel event should pan horizontally, or null when the event should pass through
 * to React Flow's default vertical zoom handler.
 */
export function resolveHorizontalWheelDelta(e: {
  deltaX: number
  deltaY: number
  deltaMode: number
  ctrlKey: boolean
  metaKey: boolean
  shiftKey: boolean
}): number | null {
  if (e.ctrlKey || e.metaKey) return null

  const absX = Math.abs(e.deltaX)
  const absY = Math.abs(e.deltaY)

  // Dedicated mouse side-wheel / thumb-wheel, Magic Mouse horizontal swipe, or macOS Shift+wheel
  if (absX > 0 && absX >= absY * HORIZONTAL_DOMINANCE_RATIO) {
    return normalizeWheelDelta(e.deltaX, e.deltaMode)
  }

  // Non-macOS Shift + vertical wheel fallback
  if (e.shiftKey && absY > 0 && absX === 0) {
    return normalizeWheelDelta(e.deltaY, e.deltaMode)
  }

  return null
}

/**
 * Headless React Flow child component enabling horizontal side-wheel (and Shift+wheel)
 * panning while keeping vertical wheel zoom intact. Also sets `overscroll-behavior-x: none`
 * on the flow container so macOS horizontal swipes never trigger browser Back/Forward.
 */
export function HorizontalWheelPan() {
  const domNode = useStore((s) => s.domNode)
  const { getViewport, setViewport } = useReactFlow()

  useEffect(() => {
    if (!domNode) return

    const prevOverscrollX = domNode.style.overscrollBehaviorX
    domNode.style.overscrollBehaviorX = 'none'

    const onWheel = (e: WheelEvent) => {
      const target = e.target as Element | null
      if (target?.closest('.nowheel')) return

      const dx = resolveHorizontalWheelDelta(e)
      if (dx === null) return

      e.preventDefault()
      e.stopPropagation()

      const vp = getViewport()
      void setViewport({ x: vp.x - dx, y: vp.y, zoom: vp.zoom })
    }

    // Capture phase ensures horizontal thumb-wheel events don't also trigger d3-zoom
    // when a mouse emits a small stray deltaY alongside deltaX.
    domNode.addEventListener('wheel', onWheel, { passive: false, capture: true })
    return () => {
      domNode.removeEventListener('wheel', onWheel, { capture: true })
      domNode.style.overscrollBehaviorX = prevOverscrollX
    }
  }, [domNode, getViewport, setViewport])

  return null
}
