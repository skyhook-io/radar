import { isInvalidStateError, isWebKitGTK } from '@skyhook-io/k8s-ui/utils/view-transition'

export interface ArchZoomOrigin {
  /** Focal center X (px) relative to `.arch-k8s-transition-pane`. */
  x: number
  /** Focal center Y (px) relative to `.arch-k8s-transition-pane`. */
  y: number
}

export type ArchZoomDirection = 'zoom-in' | 'zoom-out'

const ZOOM_CSS_VARS = ['--arch-zoom-x', '--arch-zoom-y'] as const

function escapeAttrValue(value: string): string {
  if (typeof CSS !== 'undefined' && typeof CSS.escape === 'function') {
    return CSS.escape(value)
  }
  return value.replace(/["\\]/g, '\\$&')
}

/**
 * Computes the focal center (px) of a React Flow node (`targetId` or `box:<targetId>`)
 * relative to `.arch-k8s-transition-pane`, clamped inside the pane's bounds.
 * Falls back to the pane center when no target node is mounted.
 */
export function computeCanvasZoomOrigin(
  canvasPane: HTMLElement | null,
  targetId?: string | null,
): ArchZoomOrigin | undefined {
  if (!canvasPane) return undefined
  const paneRect = canvasPane.getBoundingClientRect()
  const paneW = paneRect.width
  const paneH = paneRect.height
  if (paneW <= 0 || paneH <= 0) return undefined

  if (targetId) {
    const escaped = escapeAttrValue(targetId)
    let targetEl = canvasPane.querySelector(`[data-id="${escaped}"]`) as HTMLElement | null
    if (!targetEl && !targetId.startsWith('box:')) {
      const escapedBox = escapeAttrValue(`box:${targetId}`)
      targetEl = canvasPane.querySelector(`[data-id="${escapedBox}"]`) as HTMLElement | null
    }
    if (targetEl) {
      const elRect = targetEl.getBoundingClientRect()
      if (elRect.width > 0 && elRect.height > 0) {
        const rawX = elRect.left + elRect.width / 2 - paneRect.left
        const rawY = elRect.top + elRect.height / 2 - paneRect.top
        return {
          x: Math.round(Math.min(paneW, Math.max(0, rawX))),
          y: Math.round(Math.min(paneH, Math.max(0, rawY))),
        }
      }
    }
  }

  return {
    x: Math.round(paneW / 2),
    y: Math.round(paneH / 2),
  }
}

let activeTransitionSeq = 0
let cleanupTimerId: ReturnType<typeof setTimeout> | null = null

function clearZoomTransitionAttrs(expectedSeq: number): void {
  if (expectedSeq !== activeTransitionSeq) return
  if (cleanupTimerId !== null) {
    clearTimeout(cleanupTimerId)
    cleanupTimerId = null
  }
  const root = document.documentElement
  delete root.dataset.archTransition
  for (const prop of ZOOM_CSS_VARS) {
    root.style.removeProperty(prop)
  }
}

/**
 * Runs a focal-point View Transition zoom (`zoom-in` or `zoom-out`) scoped strictly
 * to `.arch-k8s-transition-pane` via `html[data-arch-transition]`. Supports async
 * `update` callbacks so the browser can wait for the destination graph's first
 * laid-out frame before capturing `new`.
 */
export function runArchZoomTransition(
  direction: ArchZoomDirection,
  origin: ArchZoomOrigin | undefined,
  update: () => void | Promise<void>,
): void {
  const doc = document as Document & {
    startViewTransition?: (cb: () => void | Promise<void>) => {
      finished: Promise<void>
      ready: Promise<void>
      updateCallbackDone: Promise<void>
      skipTransition: () => void
    }
  }

  if (typeof doc.startViewTransition !== 'function' || isWebKitGTK(navigator.userAgent)) {
    void update()
    return
  }

  const seq = ++activeTransitionSeq
  if (cleanupTimerId !== null) {
    clearTimeout(cleanupTimerId)
    cleanupTimerId = null
  }

  const root = document.documentElement
  root.style.setProperty('--arch-zoom-x', origin ? `${origin.x}px` : '50%')
  root.style.setProperty('--arch-zoom-y', origin ? `${origin.y}px` : '50%')
  root.dataset.archTransition = direction

  // Safety cleanup in case a browser transition never settles `finished`.
  cleanupTimerId = setTimeout(() => clearZoomTransitionAttrs(seq), 1000)

  let transition: ReturnType<NonNullable<typeof doc.startViewTransition>>
  try {
    transition = doc.startViewTransition(update)
  } catch (err) {
    clearZoomTransitionAttrs(seq)
    if (isInvalidStateError(err)) {
      void update()
      return
    }
    throw err
  }

  transition.finished
    .catch((err: unknown) => {
      if (isInvalidStateError(err)) return
      throw err
    })
    .finally(() => {
      clearZoomTransitionAttrs(seq)
    })
}
