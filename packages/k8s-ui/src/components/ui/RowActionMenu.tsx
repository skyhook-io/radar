import { createPortal } from 'react-dom'
import { Fragment, useEffect, useLayoutEffect, useRef, useState, useId, type ComponentType, type KeyboardEvent as ReactKeyboardEvent, type ReactNode } from 'react'
import { Check, Loader2, MoreVertical } from 'lucide-react'
import { clsx } from 'clsx'
import { Tooltip } from './Tooltip'
import { objectActionClass } from './action-button'
import { useAnimatedUnmount } from '../../hooks/useAnimatedUnmount'
import { TRANSITION_MENU, overlayExitMs, overlayTransitionStyle } from '../../utils/animation'

export interface RowActionItem {
  key: string
  label: string
  /** Optional for a checkbox item, which shows a check mark without one. */
  icon?: ComponentType<{ className?: string }>
  onClick: () => void
  disabled?: boolean
  disabledReason?: string
  pending?: boolean
  danger?: boolean
  /** Render a horizontal divider above this item. */
  divider?: boolean
  /** A checked state turns this action into a menu checkbox. Clicking it
   *  leaves the menu open. */
  checked?: boolean
  /** A short muted note after the label, such as "none found". */
  hint?: string
  /** Shown on hover and read as the item's description. */
  tooltip?: string
  /** A line under the label saying what the action does. */
  description?: string
}

interface RowActionMenuProps {
  onOpenChange?: (open: boolean) => void
  renderOpenItems?: (render: (items: RowActionItem[], note?: string) => ReactNode, open: boolean) => ReactNode
  items: RowActionItem[]
  note?: string
  ariaLabel?: string
  /** Compact button variant (default: true) — sized for table-row anchoring. */
  compact?: boolean
  /** 'toolbar' draws the trigger like the object actions beside it. */
  variant?: 'row' | 'toolbar'
  /** Which trigger edge the menu lines up with (default: end). */
  align?: 'start' | 'end'
  /** Render the menu in document.body so a scrolling table can't clip it; it
   *  closes on scroll or resize instead of following the trigger. */
  portal?: boolean
}

export function RowActionMenu({ items, note, ariaLabel = 'Row actions', compact = true, variant = 'row', align = 'end', onOpenChange, renderOpenItems, portal = false }: RowActionMenuProps) {
  const descriptionId = useId()
  const [open, setOpen] = useState(false)
  const { shouldRender, isOpen } = useAnimatedUnmount(open, overlayExitMs('menu'))
  // Flip the menu above the trigger when it would otherwise spill past the
  // viewport bottom. The GitOps table's bottom rows sit at the end of a scroll
  // container with the app's fixed overlay buttons below them, so a
  // downward-opening menu there clips its lowest items with no way to scroll
  // them into view. When neither side holds the whole menu it opens toward the
  // roomier one. Measured on mount, on resize and when its note
  // changes (useLayoutEffect, pre-paint, no flicker). The last placement is kept through the exit
  // transition — resetting at logical close would snap the menu to the other
  // side mid-fade — and re-measured on the next open.
  const [openUp, setOpenUp] = useState(false)
  // The same for the side: a menu that would cross the viewport's edge opens
  // from the trigger's other edge (a narrow drawer near the window's right).
  const [flipSide, setFlipSide] = useState(false)
  // The menu is capped to the room on the side it opens toward and scrolls inside.
  const [fitHeight, setFitHeight] = useState<number | undefined>(undefined)
  const ref = useRef<HTMLDivElement>(null)
  const menuRef = useRef<HTMLDivElement>(null)
  const triggerRef = useRef<HTMLButtonElement>(null)
  const [anchor, setAnchor] = useState<DOMRect | null>(null)

  useLayoutEffect(() => {
    if (!open || !shouldRender) return
    const measure = () => {
      const trigger = ref.current?.getBoundingClientRect()
      const menu = menuRef.current
      if (!trigger || !menu) return
      const menuWidth = menu.offsetWidth
      // The uncapped height, borders included.
      const fullHeight = menu.scrollHeight + menu.offsetHeight - menu.clientHeight
      const spaceBelow = window.innerHeight - trigger.bottom
      const up = fullHeight + 8 > spaceBelow && trigger.top > spaceBelow
      setOpenUp(up)
      setFitHeight((up ? trigger.top : spaceBelow) - 8)
      setFlipSide(align === 'start' ? trigger.left + menuWidth > window.innerWidth - 8 && trigger.right - menuWidth >= 8 : trigger.right - menuWidth < 8 && trigger.left + menuWidth <= window.innerWidth - 8)
    }
    measure()
    // A portaled menu closes on resize instead.
    if (!portal) window.addEventListener('resize', measure)
    const observer = typeof ResizeObserver === 'undefined' ? null : new ResizeObserver(measure)
    if (menuRef.current) observer?.observe(menuRef.current)
    return () => {
      window.removeEventListener('resize', measure)
      observer?.disconnect()
    }
  }, [open, shouldRender, note, align, portal])

  // Focus the first item once the menu is mounted, as a menu does, so the
  // keyboard is already in it. Unavailable items with a reason are focusable
  // too, so this is the top item, never one scrolled out of view. A portaled
  // menu with no focusable item takes focus itself: it sits at the end of the
  // document, where Tab from the trigger would never reach it.
  useEffect(() => {
    if (!open || !shouldRender) return
    // Reopened during its exit, the menu is the same element, still scrolled.
    if (menuRef.current) menuRef.current.scrollTop = 0
    const first = menuRef.current?.querySelector<HTMLButtonElement>('[role^=menuitem]:not(:disabled)')
    if (first) first.focus({ preventScroll: true })
    else if (portal) menuRef.current?.focus({ preventScroll: true })
  }, [open, shouldRender, portal])

  // A portaled menu that closes with focus inside it hands focus back to the
  // trigger, so the page's focus order carries on from the row.
  const returnFocus = () => {
    if (portal && menuRef.current?.contains(document.activeElement)) triggerRef.current?.focus({ preventScroll: true })
  }

  useEffect(() => {
    if (!open) return
    const close = () => {
      setOpen(false)
      onOpenChange?.(false)
    }
    const dismiss = () => {
      returnFocus()
      close()
    }
    const onDown = (e: MouseEvent) => {
      const target = e.target as Node
      if (ref.current && !ref.current.contains(target) && !menuRef.current?.contains(target)) close()
    }
    // Capture phase, consumed: Escape that closes the menu must not also run
    // the page's own Escape (close the drawer, leave the full view).
    const onKey = (e: KeyboardEvent) => {
      // Only while focus is on the trigger or in the menu: a user who tabbed
      // away keeps their keys.
      const focusInside = !!ref.current?.contains(document.activeElement) || !!menuRef.current?.contains(document.activeElement)
      if (focusInside && (e.key === 'ArrowDown' || e.key === 'ArrowUp' || e.key === 'Home' || e.key === 'End')) {
        const items = [...(menuRef.current?.querySelectorAll<HTMLButtonElement>('[role^=menuitem]:not(:disabled)') ?? [])]
        if (items.length === 0) return
        e.preventDefault()
        const at = items.indexOf(document.activeElement as HTMLButtonElement)
        const next = e.key === 'Home' ? 0 : e.key === 'End' ? items.length - 1 : e.key === 'ArrowDown' ? (at + 1) % items.length : (at <= 0 ? items.length : at) - 1
        items[next].focus()
        return
      }
      if (e.key !== 'Escape') return
      e.preventDefault()
      e.stopPropagation()
      setOpen(false)
      onOpenChange?.(false)
      triggerRef.current?.focus()
    }
    document.addEventListener('mousedown', onDown)
    document.addEventListener('keydown', onKey, true)
    const onScroll = (e: Event) => {
      if (e.target instanceof Node && menuRef.current?.contains(e.target)) return
      dismiss()
    }
    if (portal) {
      window.addEventListener('scroll', onScroll, true)
      window.addEventListener('resize', dismiss)
    }
    return () => {
      document.removeEventListener('mousedown', onDown)
      document.removeEventListener('keydown', onKey, true)
      window.removeEventListener('scroll', onScroll, true)
      window.removeEventListener('resize', dismiss)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps -- returnFocus reads only refs and portal
  }, [open, onOpenChange, portal])

  const triggerSize = compact ? 'p-1' : 'p-1.5'
  const iconSize = variant === 'toolbar' ? 'h-3.5 w-3.5' : compact ? 'h-4 w-4' : 'h-5 w-5'
  const described = items.some((item) => item.description)
  const side = flipSide ? (align === 'start' ? 'end' : 'start') : align

  // A trigger that opens an empty menu is a dead end - render nothing and let
  // the cell collapse instead.
  if (items.length === 0) return null

  const renderItems = (menuItems: RowActionItem[], menuNote?: string) => (
    <>
      {menuNote && <p className="max-w-56 px-3 py-1.5 text-left text-xs whitespace-normal text-theme-text-secondary">{menuNote}</p>}
      {menuItems.map((item, index) => {
        const Icon = item.icon
        const reasonId = item.disabled && item.disabledReason ? `${descriptionId}-${index}` : undefined
        // A described item already shows its disabled reason in place of the description.
        const tooltip = reasonId ? (item.description ? undefined : item.disabledReason) : item.tooltip
        const tooltipId = !reasonId && item.tooltip ? `${descriptionId}-${index}-tip` : undefined
        const content = (
          <button
            type="button"
            role={item.checked === undefined ? 'menuitem' : 'menuitemcheckbox'}
            aria-checked={item.checked}
            disabled={item.pending || (item.disabled && !reasonId)}
            aria-disabled={item.disabled || item.pending}
            aria-describedby={reasonId ?? tooltipId}
            onClick={(e) => {
              e.stopPropagation()
              if (item.disabled || item.pending) return
              // Focus goes back to the trigger first, so a dialog the action
              // opens returns focus there when it closes.
              if (item.checked === undefined) triggerRef.current?.focus({ preventScroll: true })
              item.onClick()
              // A checkbox item is a setting: the menu stays open so the
              // user sees it change and can set another.
              if (item.checked !== undefined) return
              setOpen(false)
              onOpenChange?.(false)
            }}
            className={clsx(
              'flex w-full gap-2 px-3 py-1.5 text-left text-xs transition-colors',
              item.description ? 'items-start' : 'items-center',
              item.disabled || item.pending
                ? 'cursor-not-allowed text-theme-text-tertiary'
                : item.danger
                ? 'text-red-500 hover:bg-theme-hover hover:text-red-400'
                : 'text-theme-text-secondary hover:bg-theme-hover hover:text-theme-text-primary',
            )}
          >
            {item.pending ? (
              <Loader2 className="h-3.5 w-3.5 shrink-0 animate-spin" />
            ) : Icon ? (
              <Icon className="h-3.5 w-3.5 shrink-0" />
            ) : item.checked !== undefined ? (
              <Check className={clsx('h-3.5 w-3.5 shrink-0', !item.checked && 'invisible')} aria-hidden />
            ) : (
              <span className="h-3.5 w-3.5 shrink-0" aria-hidden />
            )}
            {/* With a hint, neither part may shrink: the menu is as wide as its
                widest item, and a truncatable label would collapse to nothing. */}
            {item.description ? (
              <span className="min-w-0 flex-1">
                <span className={clsx('block', !(item.disabled || item.pending) && !item.danger && 'font-medium text-theme-text-primary')}>{item.label}</span>
                <span className="block text-[11px] text-theme-text-tertiary">{item.disabled && item.disabledReason ? item.disabledReason : item.description}</span>
              </span>
            ) : (
              <span className={item.hint ? 'shrink-0 whitespace-nowrap' : 'truncate'}>{item.label}</span>
            )}
            {item.hint && <span className="ml-auto shrink-0 whitespace-nowrap pl-3 text-theme-text-tertiary">{item.hint}</span>}
          </button>
        )
        return (
          <Fragment key={item.key}>
            {reasonId && <span id={reasonId} className="sr-only">{item.disabledReason}</span>}
            {tooltipId && <span id={tooltipId} className="sr-only">{item.tooltip}</span>}
            {item.divider && <div className="my-1 h-px bg-theme-border" />}
            {tooltip ? (
              // wrapperClassName=w-full so the disabled item fills the menu
              // like enabled items — the Tooltip wrapper is inline-flex and
              // would otherwise shrink-wrap, and the menu inherits text-right
              // from the table's actions cell, shoving the item to the edge.
              <Tooltip preserveWords content={tooltip} position="left" wrapperClassName="w-full">
                {content}
              </Tooltip>
            ) : (
              content
            )}
          </Fragment>
        )
      })}
    </>
  )

  const portalPlacement = portal && anchor
    ? {
        ...(side === 'start' ? { left: anchor.left } : { right: window.innerWidth - anchor.right }),
        ...(openUp ? { bottom: window.innerHeight - anchor.top + 4 } : { top: anchor.bottom + 4 }),
      }
    : undefined
  const wrap = (menu: ReactNode) => (portal ? createPortal(menu, document.body) : menu)
  // Tab past either end of a portaled menu returns to the trigger instead of
  // running on from the end of the body.
  const onPortalKeyDown = (e: ReactKeyboardEvent<HTMLDivElement>) => {
    if (e.key !== 'Tab' || !menuRef.current) return
    const focusable = Array.from(menuRef.current.querySelectorAll<HTMLButtonElement>('button:not(:disabled)'))
    const active = document.activeElement
    const leaving = focusable.length === 0 || (e.shiftKey ? active === focusable[0] || active === menuRef.current : active === focusable.at(-1))
    if (!leaving) return
    e.preventDefault()
    returnFocus()
    setOpen(false)
    onOpenChange?.(false)
  }

  return (
    <div ref={ref} className="relative inline-block">
      <button
        ref={triggerRef}
        type="button"
        aria-label={ariaLabel}
        aria-haspopup="menu"
        aria-expanded={open}
        onClick={(e) => {
          e.stopPropagation()
          if (!open && portal) setAnchor(ref.current?.getBoundingClientRect() ?? null)
          onOpenChange?.(!open)
          setOpen(!open)
        }}
        className={variant === 'toolbar'
          ? objectActionClass('open', 'px-2')
          : clsx('rounded text-theme-text-tertiary hover:bg-theme-hover hover:text-theme-text-primary', triggerSize)}
      >
        <MoreVertical className={iconSize} />
      </button>
      {shouldRender && (!portal || anchor) && wrap(
        <div
          ref={menuRef}
          role="menu"
          inert={!open}
          tabIndex={portal ? -1 : undefined}
          className={clsx(
            'z-50 min-w-[180px] overflow-y-auto rounded-lg border border-theme-border bg-theme-raised py-1 shadow-xl',
            portal ? 'fixed overscroll-contain outline-none' : 'absolute',
            described && 'w-72',
            !portal && (side === 'start' ? 'left-0' : 'right-0'),
            !portal && (openUp ? 'bottom-full mb-1' : 'top-full mt-1'),
            openUp
              ? side === 'start' ? 'origin-bottom-left' : 'origin-bottom-right'
              : side === 'start' ? 'origin-top-left' : 'origin-top-right',
            TRANSITION_MENU,
            isOpen
              ? 'opacity-100 translate-y-0 scale-100'
              : openUp
                ? 'opacity-0 translate-y-1 scale-[0.97]'
                : 'opacity-0 -translate-y-1 scale-[0.97]',
            !open && 'pointer-events-none',
          )}
          style={{ ...portalPlacement, ...overlayTransitionStyle(isOpen, 'menu'), maxHeight: variant === 'toolbar' ? `min(70vh, 32rem${fitHeight ? `, ${fitHeight}px` : ''})` : fitHeight }}
          onClick={(e) => e.stopPropagation()}
          onKeyDown={portal ? onPortalKeyDown : undefined}
        >
          {renderOpenItems ? renderOpenItems(renderItems, open) : renderItems(items, note)}
        </div>,
      )}
    </div>
  )
}
