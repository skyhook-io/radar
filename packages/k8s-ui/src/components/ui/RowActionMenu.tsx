import { Fragment, useEffect, useLayoutEffect, useRef, useState, useId, type ComponentType, type ReactNode } from 'react'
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
}

export function RowActionMenu({ items, note, ariaLabel = 'Row actions', compact = true, variant = 'row', align = 'end', onOpenChange, renderOpenItems }: RowActionMenuProps) {
  const descriptionId = useId()
  const [open, setOpen] = useState(false)
  const { shouldRender, isOpen } = useAnimatedUnmount(open, overlayExitMs('menu'))
  // Flip the menu above the trigger when it would otherwise spill past the
  // viewport bottom. The GitOps table's bottom rows sit at the end of a scroll
  // container with the app's fixed overlay buttons below them, so a
  // downward-opening menu there clips its lowest items with no way to scroll
  // them into view. Measured on mount and when its note changes (useLayoutEffect,
  // pre-paint, no flicker). The last placement is kept through the exit
  // transition — resetting at logical close would snap the menu to the other
  // side mid-fade — and re-measured on the next open.
  const [openUp, setOpenUp] = useState(false)
  // The same for the side: a menu that would cross the viewport's edge opens
  // from the trigger's other edge (a narrow drawer near the window's right).
  const [flipSide, setFlipSide] = useState(false)
  // A toolbar menu is capped to the room on the side it opens toward.
  const [fitHeight, setFitHeight] = useState<number | undefined>(undefined)
  const ref = useRef<HTMLDivElement>(null)
  const menuRef = useRef<HTMLDivElement>(null)
  const triggerRef = useRef<HTMLButtonElement>(null)

  useLayoutEffect(() => {
    if (!open || !shouldRender) return
    const measure = () => {
      const trigger = ref.current?.getBoundingClientRect()
      const menuHeight = menuRef.current?.offsetHeight ?? 0
      const menuWidth = menuRef.current?.offsetWidth ?? 0
      if (!trigger) return
      const spaceBelow = window.innerHeight - trigger.bottom
      if (variant === 'toolbar') {
        const natural = menuRef.current?.scrollHeight ?? menuHeight
        const up = natural + 8 > spaceBelow && trigger.top > spaceBelow
        setOpenUp(up)
        setFitHeight(Math.max(120, (up ? trigger.top : spaceBelow) - 12))
      } else {
        setOpenUp(menuHeight + 8 > spaceBelow && trigger.top > menuHeight + 8)
      }
      setFlipSide(align === 'start' ? trigger.left + menuWidth > window.innerWidth - 8 && trigger.right - menuWidth >= 8 : trigger.right - menuWidth < 8 && trigger.left + menuWidth <= window.innerWidth - 8)
    }
    measure()
    if (!renderOpenItems || !menuRef.current || typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver(measure)
    observer.observe(menuRef.current)
    return () => observer.disconnect()
  }, [open, shouldRender, note, renderOpenItems, align, variant])

  // Focus the first item once the menu is mounted, as a menu does, so the
  // keyboard is already in it. Unavailable items with a reason are focusable
  // too, so this is the top item, never one scrolled out of view.
  useEffect(() => {
    if (!open || !shouldRender) return
    menuRef.current?.querySelector<HTMLButtonElement>('[role^=menuitem]:not(:disabled)')?.focus({ preventScroll: true })
  }, [open, shouldRender])

  useEffect(() => {
    if (!open) return
    const onDown = (e: MouseEvent) => {
      if (ref.current && !ref.current.contains(e.target as Node)) {
        setOpen(false)
        onOpenChange?.(false)
      }
    }
    // Capture phase, consumed: Escape that closes the menu must not also run
    // the page's own Escape (close the drawer, leave the full view).
    const onKey = (e: KeyboardEvent) => {
      // Only while focus is on the trigger or in the menu: a user who tabbed
      // away keeps their keys.
      const focusInside = !!ref.current?.contains(document.activeElement)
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
    return () => {
      document.removeEventListener('mousedown', onDown)
      document.removeEventListener('keydown', onKey, true)
    }
  }, [open, onOpenChange])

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
          onOpenChange?.(!open)
          setOpen(!open)
        }}
        className={variant === 'toolbar'
          ? objectActionClass('open', 'px-2')
          : clsx('rounded text-theme-text-tertiary hover:bg-theme-hover hover:text-theme-text-primary', triggerSize)}
      >
        <MoreVertical className={iconSize} />
      </button>
      {shouldRender && (
        <div
          ref={menuRef}
          role="menu"
          inert={!open}
          className={clsx(
            'absolute z-50 min-w-[180px] rounded-lg border border-theme-border bg-theme-surface py-1 shadow-xl',
            described && 'w-72',
            variant === 'toolbar' && 'max-h-[min(70vh,32rem)] overflow-y-auto',
            side === 'start' ? 'left-0' : 'right-0',
            openUp
              ? side === 'start' ? 'bottom-full mb-1 origin-bottom-left' : 'bottom-full mb-1 origin-bottom-right'
              : side === 'start' ? 'top-full mt-1 origin-top-left' : 'top-full mt-1 origin-top-right',
            TRANSITION_MENU,
            isOpen
              ? 'opacity-100 translate-y-0 scale-100'
              : openUp
                ? 'opacity-0 translate-y-1 scale-[0.97]'
                : 'opacity-0 -translate-y-1 scale-[0.97]',
            !open && 'pointer-events-none',
          )}
          style={{ ...overlayTransitionStyle(isOpen, 'menu'), ...(variant === 'toolbar' && fitHeight ? { maxHeight: `min(70vh, 32rem, ${fitHeight}px)` } : {}) }}
          onClick={(e) => e.stopPropagation()}
        >
          {renderOpenItems ? renderOpenItems(renderItems, open) : renderItems(items, note)}
        </div>
      )}
    </div>
  )
}
