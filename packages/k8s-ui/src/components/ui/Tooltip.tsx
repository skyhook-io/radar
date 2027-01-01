import { Fragment, type FocusEvent, ReactNode, useState, useRef, useEffect, useCallback } from 'react'
import { createPortal } from 'react-dom'
import { clsx } from 'clsx'
import { computeTooltipPosition } from './tooltip-position'
import { isTouchIntent } from '../../utils/touch-intent'
import { TRANSITION_BACKDROP, overlayExitMs, overlayTransitionStyle, prefersReducedMotion } from '../../utils/animation'

const ENABLED_CONTROL = 'button:not(:disabled):not([aria-disabled="true"]), a[href]:not([aria-disabled="true"]), input:not(:disabled):not([aria-disabled="true"]), select:not(:disabled):not([aria-disabled="true"]), textarea:not(:disabled):not([aria-disabled="true"]), [role="button"]:not([aria-disabled="true"])'

// Module-level singleton coordinator: only one Tooltip can be visible
// at a time across the whole app. Without this, two Tooltip instances
// could both render their portal simultaneously — happens when a
// trigger element unmounts/remounts during an in-progress hover (React
// re-render, HMR, rapid cursor movement between adjacent triggers),
// because the old trigger's mouseleave never fires so its visible
// state stays stuck. Observed in multi-cluster visual tests on
// densely-populated source-chip hovers.
//
// Each visible Tooltip registers a `hide` callback. When the next
// Tooltip becomes visible, it calls the previous active tooltip's
// hide(), guaranteeing a single visible portal. Registry clears on
// hide or unmount.
let activeHide: (() => void) | null = null

interface TooltipProps {
  content: ReactNode
  preserveWords?: boolean
  children: ReactNode
  /** Delay before showing tooltip in ms (default: 300) */
  delay?: number
  /** Position of tooltip (default: 'top') */
  position?: 'top' | 'bottom' | 'left' | 'right'
  /** Additional class for the tooltip content */
  className?: string
  /** Whether tooltip is disabled */
  disabled?: boolean
  showWhen?: () => boolean
  /** Keep the wrapper mounted while disabled when child layout measurement requires stable DOM ancestry. */
  preserveWrapperWhenDisabled?: boolean
  /** Additional class for the wrapper span (useful for positioning) */
  wrapperClassName?: string
  /** Inline styles for the wrapper span (useful for absolute positioning) */
  wrapperStyle?: React.CSSProperties
}

export function Tooltip({
  content,
  preserveWords = false,
  children,
  delay = 300,
  position = 'top',
  className,
  disabled = false,
  showWhen,
  preserveWrapperWhenDisabled = false,
  wrapperClassName,
  wrapperStyle,
}: TooltipProps) {
  // 'leaving' is hidden as far as anything but the eye is concerned: it only
  // keeps the box mounted while it fades.
  const [phase, setPhase] = useState<'hidden' | 'visible' | 'leaving'>('hidden')
  const isVisible = phase === 'visible'
  // null until measured. Portal renders with visibility:hidden until coords
  // resolve so the user never sees a frame painted at default (0,0).
  const [coords, setCoords] = useState<{ top: number; left: number } | null>(
    null
  )
  const triggerRef = useRef<HTMLSpanElement>(null)
  const tooltipRef = useRef<HTMLSpanElement>(null)
  const timeoutRef = useRef<number | null>(null)
  const hideTimeoutRef = useRef<number | null>(null)
  const rafRef = useRef<number | null>(null)

  const updatePosition = useCallback(() => {
    if (!triggerRef.current) return

    const triggerRect = triggerRef.current.getBoundingClientRect()
    const tooltipRect = tooltipRef.current?.getBoundingClientRect()

    const next = computeTooltipPosition({
      triggerRect: {
        top: triggerRect.top,
        left: triggerRect.left,
        width: triggerRect.width,
        height: triggerRect.height,
      },
      tooltipSize: {
        width: tooltipRect?.width ?? 0,
        height: tooltipRect?.height ?? 0,
      },
      position,
      viewport: {
        width: window.innerWidth,
        height: window.innerHeight,
      },
    })

    if (next) {
      setCoords(next)
    }
  }, [position])

  // One identity for the component's lifetime: the singleton registry compares
  // against it to tell whether this tooltip is the visible one.
  const hide = useCallback(() => {
    if (timeoutRef.current) {
      clearTimeout(timeoutRef.current)
      timeoutRef.current = null
    }
    if (hideTimeoutRef.current) {
      clearTimeout(hideTimeoutRef.current)
      hideTimeoutRef.current = null
    }
    if (activeHide === hide) {
      activeHide = null
    }
    setPhase('hidden')
    setCoords(null)
  }, [])

  const cancelHide = () => {
    if (hideTimeoutRef.current) {
      clearTimeout(hideTimeoutRef.current)
      hideTimeoutRef.current = null
    }
  }

  const showTooltip = () => {
    if (disabled || !content || (showWhen && !showWhen())) return
    cancelHide()
    // Hover and focus can both ask before the first delay is up.
    if (timeoutRef.current) clearTimeout(timeoutRef.current)
    const show = () => {
      // Singleton: hide whoever was visible before us, register self
      // as the new active tooltip. Guards against stuck duplicates.
      if (activeHide && activeHide !== hide) {
        activeHide()
      }
      activeHide = hide
      setPhase('visible')
    }
    // Back while it was still fading: carry on, without the delay.
    if (phase === 'leaving') show()
    else timeoutRef.current = window.setTimeout(show, delay)
  }

  // For a pointer or focus that simply moved on. A click, Escape or navigation
  // hides at once: what it opens, often a menu in the same place, must not
  // appear under a fading tooltip.
  const fadeTooltip = () => {
    const wasVisible = activeHide === hide
    if (!wasVisible || prefersReducedMotion()) {
      hide()
      return
    }
    cancelHide()
    if (timeoutRef.current) {
      clearTimeout(timeoutRef.current)
      timeoutRef.current = null
    }
    // Still the active one while it fades, so the next tooltip replaces it.
    setPhase('leaving')
    hideTimeoutRef.current = window.setTimeout(hide, overlayExitMs('menu'))
  }

  const scheduleHideTooltip = () => {
    if (timeoutRef.current) {
      clearTimeout(timeoutRef.current)
      timeoutRef.current = null
    }
    if (hideTimeoutRef.current) return
    hideTimeoutRef.current = window.setTimeout(fadeTooltip, 80)
  }

  useEffect(() => {
    if (isVisible) {
      // Second rAF re-centers using the measured tooltip size; without
      // it the first frame centers against size 0 and visibly jumps.
      const id1 = requestAnimationFrame(() => {
        updatePosition()
        const id2 = requestAnimationFrame(updatePosition)
        rafRef.current = id2
      })
      rafRef.current = id1
      return () => {
        if (rafRef.current !== null) cancelAnimationFrame(rafRef.current)
      }
    }
  }, [isVisible, updatePosition])

  useEffect(() => {
    return () => {
      if (timeoutRef.current) {
        clearTimeout(timeoutRef.current)
      }
      if (hideTimeoutRef.current) {
        clearTimeout(hideTimeoutRef.current)
      }
      if (rafRef.current !== null) {
        cancelAnimationFrame(rafRef.current)
      }
      // Clear from singleton registry on unmount — otherwise a Tooltip
      // that unmounts while visible (e.g. row removed during hover)
      // would leave a stale entry in activeHide pointing at a torn-down
      // setState, blocking the next Tooltip from registering.
      if (activeHide === hide) {
        activeHide = null
      }
    }
  }, [])

  // When disabled flips true, proactively cancel any pending show timer and
  // clear visible state. Without this, a tooltip that was visible (or armed)
  // when disabled became true would pop back on as soon as disabled flips
  // false — even though the cursor is elsewhere and no fresh mouseenter has
  // fired. Also covers the case where the trigger becomes unreachable via
  // pointer-events-none and never fires mouseleave.
  useEffect(() => {
    if (disabled) {
      hide()
    }
  }, [disabled, hide])

  // Mouseleave doesn't fire when the trigger stays mounted across a
  // navigation and the cursor is still over it; popstate + Escape give
  // a deterministic dismissal path for those cases. A press anywhere else
  // does the same for a tooltip that keyboard focus opened.
  useEffect(() => {
    if (phase === 'hidden') return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') hide()
    }
    const onPress = (e: PointerEvent) => {
      if (!tooltipRef.current?.contains(e.target as Node)) hide()
    }
    window.addEventListener('popstate', hide)
    window.addEventListener('keydown', onKey)
    document.addEventListener('pointerdown', onPress, true)
    return () => {
      window.removeEventListener('popstate', hide)
      window.removeEventListener('keydown', onKey)
      document.removeEventListener('pointerdown', onPress, true)
    }
  }, [phase, hide])

  const tapActivatesControl = () => isTouchIntent() && !!triggerRef.current?.querySelector(ENABLED_CONTROL)

  if ((disabled && !preserveWrapperWhenDisabled) || !content) {
    return <>{children}</>
  }

  return (
    <>
      <span
        ref={triggerRef}
        className={clsx('inline-flex max-w-full', wrapperClassName)}
        style={wrapperStyle}
        // A tap fires mouseenter and focus too. On an enabled control the
        // tap has its own action (often opening a menu), and the tooltip
        // would pop over it; on disabled or plain content the tap is the
        // only way a touch user can read the explanation, so it still shows.
        onMouseEnter={() => { if (!tapActivatesControl()) showTooltip() }}
        onMouseLeave={scheduleHideTooltip}
        onFocus={() => { if (!tapActivatesControl()) showTooltip() }}
        onBlur={fadeTooltip}
        // pointerdown fires before click, so the tooltip is gone before
        // the trigger's action runs. Required when the child handles
        // navigation/state changes that don't unmount the trigger.
        onPointerDown={hide}
      >
        {children}
      </span>
      {phase !== 'hidden' && !disabled &&
        createPortal(
          <span
            ref={tooltipRef}
            className={clsx(
              'fixed z-[9999] px-2 py-1 text-xs text-theme-text-primary bg-theme-base rounded shadow-lg border border-theme-border',
              // Cap width + allow wrapping. Long tooltips (multi-sentence
              // disabled-reason explanations) used to render with
              // whitespace-nowrap, producing 700+ px wide single-line
              // tooltips that the viewport collision logic then pushed
              // away from their trigger to fit on screen — visually
              // detached from the element they were describing. With
              // max-w-xs (320px) + whitespace-normal, short tooltips
              // still fit on one line (content shorter than max-width)
              // and long ones wrap naturally near the trigger.
              'max-w-xs whitespace-normal break-words',
              TRANSITION_BACKDROP,
              isVisible && coords ? 'opacity-100' : 'opacity-0',
              !isVisible && 'pointer-events-none',
              className
            )}
            style={{
              top: coords?.top ?? 0,
              left: coords?.left ?? 0,
              // Hide until first measurement so we never paint at (0,0).
              visibility: coords ? 'visible' : 'hidden',
              ...overlayTransitionStyle(isVisible, 'menu'),
            }}
            role={isVisible ? 'tooltip' : undefined}
            aria-hidden={isVisible && coords ? undefined : true}
            onMouseEnter={cancelHide}
            onMouseLeave={scheduleHideTooltip}
          >
            {preserveWords && typeof content === 'string'
              ? content.split(' ').map((word, index, words) => <Fragment key={index}><span className="inline-block max-w-full [overflow-wrap:anywhere]">{word}</span>{index < words.length - 1 && ' '}</Fragment>)
              : content}
          </span>,
          document.body
        )}
    </>
  )
}

/** onFocus for a trigger inside a clickable row: the click's own focus must not reopen the tooltip it just closed. */
export function openTooltipOnKeyboardFocusOnly(event: FocusEvent<HTMLElement>) {
  if (!event.currentTarget.matches(':focus-visible')) event.stopPropagation()
}

/** Simple wrapper that adds tooltip to any element - use for quick migrations from title="" */
export function WithTooltip({
  tip,
  children,
  delay = 300,
}: {
  tip: string | undefined | null
  children: ReactNode
  delay?: number
}) {
  if (!tip) return <>{children}</>
  return (
    <Tooltip content={tip} delay={delay}>
      {children}
    </Tooltip>
  )
}
