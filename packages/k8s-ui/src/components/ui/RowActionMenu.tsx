import { createPortal } from 'react-dom'
import { Fragment, useEffect, useLayoutEffect, useRef, useState, useId, type ComponentType, type KeyboardEvent as ReactKeyboardEvent, type ReactNode } from 'react'
import { Check, Loader2, MoreVertical } from 'lucide-react'
import { clsx } from 'clsx'
import { Tooltip } from './Tooltip'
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
}

interface RowActionMenuProps {
  onOpenChange?: (open: boolean) => void
  renderOpenItems?: (render: (items: RowActionItem[], note?: string) => ReactNode, open: boolean) => ReactNode
  items: RowActionItem[]
  note?: string
  ariaLabel?: string
  /** Compact button variant (default: true) — sized for table-row anchoring. */
  compact?: boolean
  /** Render the menu in document.body so a scrolling table can't clip it; it
   *  closes on scroll or resize instead of following the trigger. */
  portal?: boolean
}

export function RowActionMenu({ items, note, ariaLabel = 'Row actions', compact = true, onOpenChange, renderOpenItems, portal = false }: RowActionMenuProps) {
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
  const ref = useRef<HTMLDivElement>(null)
  const menuRef = useRef<HTMLDivElement>(null)
  const [anchor, setAnchor] = useState<DOMRect | null>(null)

  useLayoutEffect(() => {
    if (!open || !shouldRender) return
    const measure = () => {
      const trigger = ref.current?.getBoundingClientRect()
      const menuHeight = menuRef.current?.offsetHeight ?? 0
      if (!trigger) return
      const spaceBelow = window.innerHeight - trigger.bottom
      setOpenUp(menuHeight + 8 > spaceBelow && trigger.top > menuHeight + 8)
    }
    measure()
    if (!renderOpenItems || !menuRef.current || typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver(measure)
    observer.observe(menuRef.current)
    return () => observer.disconnect()
  }, [open, shouldRender, note, renderOpenItems])

  // A portaled menu sits at the end of the document, so Tab from the trigger
  // would skip it: move focus in on open, and back to the trigger when the menu
  // closes with focus inside it.
  const returnFocus = () => {
    if (portal && menuRef.current?.contains(document.activeElement)) ref.current?.querySelector('button')?.focus({ preventScroll: true })
  }
  useEffect(() => {
    if (portal && open && shouldRender) menuRef.current?.focus({ preventScroll: true })
  }, [portal, open, shouldRender])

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
      if (e.key !== 'Escape') return
      e.preventDefault()
      e.stopPropagation()
      dismiss()
    }
    document.addEventListener('mousedown', onDown)
    document.addEventListener('keydown', onKey, true)
    if (portal) {
      window.addEventListener('scroll', dismiss, true)
      window.addEventListener('resize', dismiss)
    }
    return () => {
      document.removeEventListener('mousedown', onDown)
      document.removeEventListener('keydown', onKey, true)
      window.removeEventListener('scroll', dismiss, true)
      window.removeEventListener('resize', dismiss)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps -- returnFocus reads only refs and portal
  }, [open, onOpenChange, portal])

  const triggerSize = compact ? 'p-1' : 'p-1.5'
  const iconSize = compact ? 'h-4 w-4' : 'h-5 w-5'

  // A trigger that opens an empty menu is a dead end - render nothing and let
  // the cell collapse instead.
  if (items.length === 0) return null

  const renderItems = (menuItems: RowActionItem[], menuNote?: string) => (
    <>
      {menuNote && <p className="max-w-56 px-3 py-1.5 text-left text-xs whitespace-normal text-theme-text-secondary">{menuNote}</p>}
      {menuItems.map((item, index) => {
        const Icon = item.icon
        const reasonId = item.disabled && item.disabledReason ? `${descriptionId}-${index}` : undefined
        const tooltip = reasonId ? item.disabledReason : item.tooltip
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
              // Before onClick, so a dialog it opens records the trigger as
              // its opener rather than a menu item that is about to go inert.
              if (item.checked === undefined) returnFocus()
              item.onClick()
              // A checkbox item is a setting: the menu stays open so the
              // user sees it change and can set another.
              if (item.checked !== undefined) return
              setOpen(false)
              onOpenChange?.(false)
            }}
            className={clsx(
              'flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs transition-colors',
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
            <span className={item.hint ? 'shrink-0 whitespace-nowrap' : 'truncate'}>{item.label}</span>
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
    ? openUp
      ? { right: window.innerWidth - anchor.right, bottom: window.innerHeight - anchor.top + 4 }
      : { right: window.innerWidth - anchor.right, top: anchor.bottom + 4 }
    : undefined
  const wrap = (menu: ReactNode) => (portal ? createPortal(menu, document.body) : menu)
  // Tab past either end of a portaled menu returns to the trigger, so the
  // page's focus order carries on from the row instead of the end of the body.
  const onPortalKeyDown = (e: ReactKeyboardEvent<HTMLDivElement>) => {
    if (e.key !== 'Tab' || !menuRef.current) return
    const items = Array.from(menuRef.current.querySelectorAll<HTMLButtonElement>('button:not(:disabled)'))
    const active = document.activeElement
    const leaving = items.length === 0 || (e.shiftKey ? active === items[0] || active === menuRef.current : active === items.at(-1))
    if (!leaving) return
    e.preventDefault()
    returnFocus()
    setOpen(false)
    onOpenChange?.(false)
  }

  return (
    <div ref={ref} className="relative inline-block">
      <button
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
        className={clsx(
          'rounded text-theme-text-tertiary hover:bg-theme-hover hover:text-theme-text-primary',
          triggerSize,
        )}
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
            'z-50 min-w-[180px] outline-none rounded-lg border border-theme-border bg-theme-surface py-1 shadow-xl',
            portal ? 'fixed' : 'absolute right-0',
            openUp ? 'origin-bottom-right' : 'origin-top-right',
            !portal && (openUp ? 'bottom-full mb-1' : 'top-full mt-1'),
            TRANSITION_MENU,
            isOpen
              ? 'opacity-100 translate-y-0 scale-100'
              : openUp
                ? 'opacity-0 translate-y-1 scale-[0.97]'
                : 'opacity-0 -translate-y-1 scale-[0.97]',
            !open && 'pointer-events-none',
          )}
          style={{ ...portalPlacement, ...overlayTransitionStyle(isOpen, 'menu') }}
          onClick={(e) => e.stopPropagation()}
          onKeyDown={portal ? onPortalKeyDown : undefined}
        >
          {renderOpenItems ? renderOpenItems(renderItems, open) : renderItems(items, note)}
        </div>,
      )}
    </div>
  )
}
