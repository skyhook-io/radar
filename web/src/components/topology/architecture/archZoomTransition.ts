import { isInvalidStateError, isWebKitGTK } from '@skyhook-io/k8s-ui/utils/view-transition'

export interface ArchZoomRect {
  /** Focal center X (px) relative to `.arch-k8s-transition-pane`. */
  x: number
  /** Focal center Y (px) relative to `.arch-k8s-transition-pane`. */
  y: number
  /** Top inset (px) from `.arch-k8s-transition-pane`. */
  top: number
  /** Right inset (px) from `.arch-k8s-transition-pane`. */
  right: number
  /** Bottom inset (px) from `.arch-k8s-transition-pane`. */
  bottom: number
  /** Left inset (px) from `.arch-k8s-transition-pane`. */
  left: number
  /** Card width (px). */
  width: number
  /** Card height (px). */
  height: number
}

export type ArchZoomDirection = 'zoom-in' | 'zoom-out'

const ZOOM_CSS_VARS = [
  '--arch-zoom-x',
  '--arch-zoom-y',
  '--arch-card-top',
  '--arch-card-right',
  '--arch-card-bottom',
  '--arch-card-left',
  '--arch-card-width',
  '--arch-card-height',
  '--arch-cover-scale',
  '--arch-inner-top',
  '--arch-inner-right',
  '--arch-inner-bottom',
  '--arch-inner-left',
] as const

// Initial scale of the emerging K8s graph inside the growing card portal.
const PORTAL_INNER_START_SCALE = 0.65

function escapeAttrValue(value: string): string {
  if (typeof CSS !== 'undefined' && typeof CSS.escape === 'function') {
    return CSS.escape(value)
  }
  return value.replace(/["\\]/g, '\\$&')
}

/**
 * Computes the clicked card's full bounding rect and focal center relative to
 * `.arch-k8s-transition-pane`, clamped inside the pane's bounds.
 * When no target card is mounted (e.g. isolated full-pane domain toolbar CTA),
 * falls back to a centered 36% × 36% portal rect so the dive still feels focused.
 */
export function computeCanvasZoomRect(
  canvasPane: HTMLElement | null,
  targetId?: string | null,
): ArchZoomRect | undefined {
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
        const left = Math.round(Math.max(0, Math.min(paneW, elRect.left - paneRect.left)))
        const top = Math.round(Math.max(0, Math.min(paneH, elRect.top - paneRect.top)))
        const rightEdge = Math.round(Math.max(left, Math.min(paneW, elRect.right - paneRect.left)))
        const bottomEdge = Math.round(Math.max(top, Math.min(paneH, elRect.bottom - paneRect.top)))
        const width = Math.max(1, rightEdge - left)
        const height = Math.max(1, bottomEdge - top)
        const right = Math.max(0, Math.round(paneW - rightEdge))
        const bottom = Math.max(0, Math.round(paneH - bottomEdge))
        return {
          x: Math.round(left + width / 2),
          y: Math.round(top + height / 2),
          top,
          right,
          bottom,
          left,
          width,
          height,
        }
      }
    }
  }

  const width = Math.max(1, Math.round(paneW * 0.36))
  const height = Math.max(1, Math.round(paneH * 0.36))
  const left = Math.round((paneW - width) / 2)
  const top = Math.round((paneH - height) / 2)
  const right = Math.max(0, Math.round(paneW - left - width))
  const bottom = Math.max(0, Math.round(paneH - top - height))
  return {
    x: Math.round(paneW / 2),
    y: Math.round(paneH / 2),
    top,
    right,
    bottom,
    left,
    width,
    height,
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
 * Runs a card-portal View Transition dive (`zoom-in` or `zoom-out`) scoped strictly
 * to `.arch-k8s-transition-pane` and `.arch-zoom-portal-layer` via
 * `html[data-arch-transition]`. Supports async `update` callbacks so the browser can
 * wait for the destination graph's first laid-out frame before snapping `new`.
 */
export function runArchZoomTransition(
  direction: ArchZoomDirection,
  rect: ArchZoomRect | undefined,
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
  root.style.setProperty('--arch-zoom-x', rect ? `${rect.x}px` : '50%')
  root.style.setProperty('--arch-zoom-y', rect ? `${rect.y}px` : '50%')
  root.style.setProperty('--arch-card-top', rect ? `${rect.top}px` : '32%')
  root.style.setProperty('--arch-card-right', rect ? `${rect.right}px` : '32%')
  root.style.setProperty('--arch-card-bottom', rect ? `${rect.bottom}px` : '32%')
  root.style.setProperty('--arch-card-left', rect ? `${rect.left}px` : '32%')
  root.style.setProperty('--arch-card-width', rect ? `${rect.width}px` : '36%')
  root.style.setProperty('--arch-card-height', rect ? `${rect.height}px` : '36%')

  if (rect) {
    const paneW = rect.left + rect.width + rect.right
    const paneH = rect.top + rect.height + rect.bottom
    const halfW = Math.max(rect.width / 2, 1)
    const halfH = Math.max(rect.height / 2, 1)
    // Scale needed for the clicked card's borders to sweep past all 4 canvas edges.
    const coverScale = Math.min(
      14,
      Math.max(
        3.2,
        Math.max(
          Math.max(rect.x, paneW - rect.x) / halfW,
          Math.max(rect.y, paneH - rect.y) / halfH,
        ) * 1.15,
      ),
    )
    root.style.setProperty('--arch-cover-scale', coverScale.toFixed(2))

    // Scale-compensated clip-path insets so the K8s graph at scale(0.65) aligns
    // pixel-for-pixel with the clicked card's exact border at t=0%.
    const compHalfW = halfW / PORTAL_INNER_START_SCALE
    const compHalfH = halfH / PORTAL_INNER_START_SCALE
    const innerLeft = Math.round(rect.x - compHalfW)
    const innerTop = Math.round(rect.y - compHalfH)
    const innerRight = Math.round(paneW - (rect.x + compHalfW))
    const innerBottom = Math.round(paneH - (rect.y + compHalfH))
    root.style.setProperty('--arch-inner-top', `${innerTop}px`)
    root.style.setProperty('--arch-inner-right', `${innerRight}px`)
    root.style.setProperty('--arch-inner-bottom', `${innerBottom}px`)
    root.style.setProperty('--arch-inner-left', `${innerLeft}px`)
  } else {
    root.style.setProperty('--arch-cover-scale', '4.2')
    root.style.setProperty('--arch-inner-top', '22%')
    root.style.setProperty('--arch-inner-right', '22%')
    root.style.setProperty('--arch-inner-bottom', '22%')
    root.style.setProperty('--arch-inner-left', '22%')
  }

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
