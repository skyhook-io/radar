import { useLayoutEffect, useEffect, type RefObject } from 'react'
import { prefersReducedMotion } from '../utils/animation'

/** Keeps an open menu or popover horizontally inside the visible area: the
 *  viewport, narrowed by any ancestor that clips horizontally (a content
 *  column beside a nav rail clips what slides under the rail). Anchored menus
 *  open at their trigger's edge with a fixed minimum width, so on a narrow
 *  screen a trigger near the edge pushes the menu out of view. After each
 *  layout, and on resize while open, this shifts the element back with the
 *  `translate` property (which moves it whichever side it's anchored to), and
 *  narrows it only if it can't fit. A shifted menu gives up any `translate`
 *  of its own, such as PopoverSurface's small slide; its scale and fade stay.
 *
 *  Runs after every render while `active`, so a menu whose content changes
 *  width (a filter narrowing a list) is re-measured. */
export function useKeepInViewport(ref: RefObject<HTMLElement | null>, active: boolean, margin = 8): void {
  useLayoutEffect(() => {
    if (active) keepInView(ref.current, margin)
  })
  useEffect(() => {
    if (!active) return
    const onResize = () => keepInView(ref.current, margin)
    window.addEventListener('resize', onResize)
    return () => window.removeEventListener('resize', onResize)
  }, [ref, active, margin])
}

// Width overrides this hook applied, keyed by element, with the inline values
// they replaced, so a later measurement can put back exactly what the caller set
// (React won't re-apply an inline style whose value it thinks is unchanged).
const sizedBy = new WeakMap<HTMLElement, { minWidth: string; maxWidth: string }>()

function keepInView(el: HTMLElement | null, margin: number): void {
  if (!el) return
  // This often runs in the frame a menu starts easing in. Let that start, then
  // leave it alone: a zero duration, unlike `transition: none`, doesn't cut
  // short what is already running. Under reduced motion nothing may start:
  // there every property has a near-zero transition, and a menu just moved from
  // left 0 to its trigger would still measure at 0 and be pushed off its
  // trigger by the margin.
  if (!prefersReducedMotion()) el.getBoundingClientRect()
  const duration = el.style.transitionDuration
  el.style.setProperty('transition-duration', '0s', 'important') // the reduced-motion rule is !important
  place(el, margin)
  el.getBoundingClientRect() // apply the move before transitions return
  el.style.setProperty('transition-duration', duration)
}

/** The element's box without the scale a menu has while it eases in. */
function fullSizeEdges(el: HTMLElement): { left: number; right: number } {
  const { left, right, width } = el.getBoundingClientRect()
  const { scale, transformOrigin } = getComputedStyle(el)
  const factor = parseFloat(scale) || 1 // 'none' when it has no scale
  // How far along the menu its fixed point is, 0 at the left edge and 1 at the right.
  const fixed = (parseFloat(transformOrigin) || 0) / (el.offsetWidth || 1)
  const missing = width / factor - width
  return { left: left - fixed * missing, right: right + (1 - fixed) * missing }
}

function place(el: HTMLElement, margin: number): void {
  el.style.translate = ''
  const saved = sizedBy.get(el)
  if (saved) {
    el.style.minWidth = saved.minWidth
    el.style.maxWidth = saved.maxWidth
    sizedBy.delete(el)
  }
  const [boundLeft, boundRight] = visibleBounds(el, margin)
  const room = boundRight - boundLeft
  // Only a menu that can't fit gets resized; otherwise the caller's own
  // minimum and maximum widths stand.
  // Radar Desktop zooms the page on Windows: bounds are in screen pixels, while
  // an element's own widths and translate are in the page's.
  const zoom = el.currentCSSZoom ?? 1
  if (el.offsetWidth * zoom > room) {
    sizedBy.set(el, { minWidth: el.style.minWidth, maxWidth: el.style.maxWidth })
    el.style.minWidth = '0'
    el.style.maxWidth = `${room / zoom}px`
  }
  const { left, right } = fullSizeEdges(el)
  const shift = keepInViewportShift(left, right, boundLeft, boundRight)
  if (shift !== 0) el.style.translate = `${shift / zoom}px 0`
}

function visibleBounds(el: HTMLElement, margin: number): [number, number] {
  let left = margin
  let right = document.documentElement.clientWidth - margin
  for (let p = el.parentElement; p && p !== document.body; p = p.parentElement) {
    if (getComputedStyle(p).overflowX === 'visible') continue
    const r = p.getBoundingClientRect()
    left = Math.max(left, r.left + margin)
    right = Math.min(right, r.right - margin)
  }
  return [left, Math.max(left, right)]
}

/** Horizontal shift (px) that brings [left, right] inside [boundLeft,
 *  boundRight], preferring the left edge when the element is wider. */
export function keepInViewportShift(left: number, right: number, boundLeft: number, boundRight: number): number {
  let shift = 0
  if (right > boundRight) shift = boundRight - right
  if (left + shift < boundLeft) shift = boundLeft - left
  return shift
}
