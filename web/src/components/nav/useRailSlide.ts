import { useCallback, useLayoutEffect, useRef } from 'react'
import { DURATION_NORMAL, EASE_UI, prefersReducedMotion } from '@skyhook-io/k8s-ui/utils/animation'
import { pageZoom } from '../../utils/desktop-zoom'

// Collapsing or expanding the sidebar resizes the whole page. Animating its width
// would lay the page out again on every frame, so the page takes its final size at
// once and the content column slides into place over the sidebar.
//
// Sliding the column moves everything in it. Whatever isn't pinned to its left
// edge (the docked panels and corner cards, which are its out-of-flow children,
// and header parts marked data-rail-slide="right" or "center") gets its own
// correction, so it travels straight from where it was to where it ends up: a
// docked panel, which ends up where it started, stays still.
//
// A menu opened meanwhile would measure its button mid-slide and stay misplaced,
// so a key or press puts the page at its final place first, unless it is the
// sidebar being used: the toggle carries on from wherever the page is.
//
// data-rail-sliding on the shell dresses the gap while it lasts; see index.css.
export function useRailSlide(pinned: boolean, column: HTMLElement | null) {
  const before = useRef<Map<Element, number> | null>(null)
  const running = useRef<Animation[]>([])

  /** Call right before changing `pinned`. */
  const capture = useCallback(() => {
    if (!column || prefersReducedMotion()) return
    before.current = new Map([column, ...movedSeparately(column)].map((el) => [el, anchorX(el)]))
  }, [column])

  useLayoutEffect(() => {
    const from = before.current
    before.current = null
    const shell = column?.parentElement
    if (!from || !column || !shell) return

    // Read every final position before moving anything.
    for (const animation of running.current) animation.cancel()
    const moved = [...from].filter(([el]) => el.isConnected).map(([el, x]) => ({ el, by: x - anchorX(el) }))
    const columnBy = moved.find(({ el }) => el === column)?.by ?? 0
    if (columnBy === 0) return

    const animations = moved.flatMap(({ el, by }) => {
      const x = el === column ? by : by - columnBy
      return x === 0
        ? []
        : el.animate([{ transform: `translateX(${x}px)` }, { transform: 'translateX(0)' }], { duration: DURATION_NORMAL, easing: EASE_UI })
    })
    running.current = animations
    shell.dataset.railSliding = ''
    const settle = (event: Event) => {
      const activates = !(event instanceof KeyboardEvent) || event.key === 'Enter' || event.key === ' '
      if (activates && column.previousElementSibling?.contains(event.target as Node)) return
      for (const animation of animations) animation.finish()
    }
    const interactions = ['keydown', 'pointerdown'] as const
    for (const type of interactions) window.addEventListener(type, settle, true)
    void Promise.allSettled(animations.map((animation) => animation.finished)).then(() => {
      for (const type of interactions) window.removeEventListener(type, settle, true)
      if (running.current === animations) delete shell.dataset.railSliding
    })
  }, [pinned, column])

  return capture
}

function movedSeparately(column: HTMLElement): Element[] {
  const outOfFlow = Array.from(column.children).filter((el) => /^(absolute|fixed)$/.test(getComputedStyle(el).position))
  // One that isn't shown yet has no place to slide from.
  return [...outOfFlow, ...column.querySelectorAll('[data-rail-slide]')].filter((el) => el.getBoundingClientRect().width > 0)
}

// In the page's own pixels, which the transforms are in. A header part can change
// width along with the page, so it is followed by the edge that holds it in place.
function anchorX(el: Element): number {
  const { left, right } = el.getBoundingClientRect()
  const anchor = el.getAttribute('data-rail-slide')
  return (anchor === 'right' ? right : anchor === 'center' ? (left + right) / 2 : left) / pageZoom()
}
