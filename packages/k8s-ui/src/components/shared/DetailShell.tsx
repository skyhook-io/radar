import { useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { clsx } from 'clsx'
import { usePhoneLayout } from '../../hooks/usePhoneLayout'

// Shared tabbed detail chrome. Hosts provide all data-aware pieces; this owns
// only the header, tab strip, optional controls, overlay, and content frame.
export interface DetailShellTab<TId extends string = string> {
  id: TId
  label: string
  icon?: ReactNode
  /** Trailing adornment after the label, e.g. an event count badge. */
  badge?: ReactNode
  /** Omit the tab from the strip without disturbing the others' identity. */
  hidden?: boolean
  /** On a phone, show `compactIdentity` alone in the header while this tab is active. */
  phoneCompactHeader?: boolean
}

export interface DetailShellProps<TId extends string = string> {
  /**
   * A thin breadcrumb line above the identity header (the parent path —
   * ends at the current entity's parent, since the identity title already
   * names the entity). Hosted surfaces use this instead of `nav`.
   */
  breadcrumb?: ReactNode
  /** Inline leading control on the identity row — a back button in standalone Radar. */
  nav?: ReactNode
  identity: ReactNode
  /** Replaces the identity on a phone while a `phoneCompactHeader` tab is active (e.g. the name). The breadcrumb and nav stay. */
  compactIdentity?: ReactNode
  headerActions?: ReactNode
  /** A line under the identity row, above the tabs — e.g. a status summary that holds on every tab. */
  subheader?: ReactNode
  scopeControls?: ReactNode
  tabs: DetailShellTab<TId>[]
  activeTab: TId
  onTabChange: (id: TId) => void
  tabStripEnd?: ReactNode
  /** Give trailing controls their own row when they would squeeze the tabs. */
  wrapTabStripEnd?: boolean
  overlay?: ReactNode
  /** Hide breadcrumb/identity/header actions when a host page already owns that chrome. */
  compactHeader?: boolean
  /**
   * Let the header actions wrap below the identity, as one group, when both
   * do not fit — for an identity that packs a lot onto its title line.
   */
  wrapHeader?: boolean
  children: ReactNode
}

export function DetailShell<TId extends string = string>({
  breadcrumb,
  nav,
  identity,
  compactIdentity,
  headerActions,
  subheader,
  scopeControls,
  tabs,
  activeTab,
  onTabChange,
  tabStripEnd,
  wrapTabStripEnd = false,
  overlay,
  compactHeader = false,
  wrapHeader = false,
  children,
}: DetailShellProps<TId>) {
  const isPhone = usePhoneLayout()
  const wrapTabControls = wrapTabStripEnd && !isPhone
  const visibleTabs = tabs.filter((t) => !t.hidden)
  const { stripRef, compact } = useCompactTabs(visibleTabs.map((t) => `${t.id}:${t.label}:${!!t.badge}`).join('|'), wrapTabControls)

  useLayoutEffect(() => {
    const strip = stripRef.current
    const active = strip?.querySelector<HTMLElement>('[aria-selected="true"]')
    if (strip && active) {
      const left = active.offsetLeft - strip.offsetLeft
      if (left < strip.scrollLeft) strip.scrollLeft = left
      else if (left + active.offsetWidth > strip.scrollLeft + strip.clientWidth) strip.scrollLeft = left + active.offsetWidth - strip.clientWidth
    }
  }, [activeTab, compact])

  // A tab that wants the screen (Logs) swaps the header for the host's compact
  // identity on a phone, so its content gets the rest of the height.
  const phoneCompact = isPhone && compactIdentity != null && !!visibleTabs.find((t) => t.id === activeTab)?.phoneCompactHeader

  return (
    <div className="@container/detail-shell flex flex-col h-full w-full bg-theme-base">
      {/* Header */}
      <div className="shrink-0 border-b border-theme-border bg-theme-base">
        {!compactHeader && (
          <>
            {breadcrumb && <div className="px-6 pt-2.5 phone:px-4">{breadcrumb}</div>}
            {/* Narrow detail panes wrap: the identity takes the row beside the back
                button and the actions drop below it. */}
            <div className={clsx('px-6 flex items-start gap-4 @max-[540px]/detail-shell:px-4 @max-[540px]/detail-shell:flex-wrap @max-[540px]/detail-shell:gap-x-3 @max-[540px]/detail-shell:gap-y-2', wrapHeader && 'flex-wrap gap-y-2', breadcrumb ? 'pb-3 pt-1.5' : 'py-3')}>
              {nav}
              {/* Wrapping on, the identity's basis is its one-line width, so the
                  actions move below whenever the whole title line would not fit
                  beside them — never squeezing the name to keep them up. */}
              <div className={clsx('min-w-0 @max-[540px]/detail-shell:basis-[calc(100%-3rem)]', wrapHeader ? 'flex-auto' : 'flex-1')}>{phoneCompact ? compactIdentity : identity}</div>
              {!phoneCompact && headerActions && (
                <div className={clsx(
                  'ml-auto items-center gap-4 @max-[540px]/detail-shell:flex @max-[540px]/detail-shell:flex-wrap',
                  wrapHeader ? 'flex shrink-0 @max-[540px]/detail-shell:shrink' : 'contents',
                )}>{headerActions}</div>
              )}
            </div>
            {subheader && !phoneCompact && <div className="-mt-1 px-6 pb-3 phone:px-4">{subheader}</div>}
          </>
        )}

        {/* Tabs (left) + scope controls / actions (right) */}
        <div className={clsx('flex items-center @max-[540px]/detail-shell:flex-wrap', wrapTabControls && 'flex-wrap', compactHeader ? 'px-0' : 'border-t border-theme-border px-6 @max-[540px]/detail-shell:px-4')}>
          <div ref={stripRef} className={clsx('flex min-w-0 overflow-x-auto @max-[540px]/detail-shell:basis-full', wrapTabControls ? 'max-w-full flex-[1_0_max-content]' : 'flex-auto', compact ? 'gap-0' : 'gap-1')} role="tablist">
            {visibleTabs.map((t) => (
              <DetailShellTabButton key={t.id} active={activeTab === t.id} compact={compact} onClick={() => onTabChange(t.id)}>
                {!compact && t.icon}
                {t.label}
                {t.badge}
              </DetailShellTabButton>
            ))}
          </div>
          {(scopeControls || tabStripEnd) && (
            <div className={clsx('ml-auto flex min-w-0 flex-wrap items-center justify-end gap-2 pl-2 @max-[540px]/detail-shell:py-2', wrapTabControls && 'max-w-full flex-[0_0_max-content]')}>
              {scopeControls}
              {tabStripEnd}
            </div>
          )}
        </div>
      </div>

      {overlay}

      {/* Tab content */}
      <div className="flex-1 overflow-hidden relative">{children}</div>
    </div>
  )
}

/**
 * Drops the tab icons and tightens spacing only while the full strip does not
 * fit, so a page with many tabs stays on one line at laptop widths and others
 * keep their look. The width the strip needs with icons is measured while it
 * shows them, so toggling cannot oscillate.
 */
function useCompactTabs(tabsKey: string, wrapControls: boolean) {
  const stripRef = useRef<HTMLDivElement>(null)
  const needed = useRef(0)
  const [compact, setCompact] = useState(false)
  useLayoutEffect(() => {
    needed.current = 0
    setCompact(false)
  }, [tabsKey])
  useLayoutEffect(() => {
    const el = stripRef.current
    if (!el || typeof ResizeObserver === 'undefined') return
    const row = wrapControls ? el.parentElement : null
    const controls = row && el.nextElementSibling
    const childWidth = () => [...el.children].reduce((sum, child) => sum + child.getBoundingClientRect().width, 0)
    let previousWidth = childWidth()
    let followActive = true
    const onScroll = () => {
      const active = el.querySelector<HTMLElement>('[aria-selected="true"]')
      if (!active) return
      const left = active.offsetLeft - el.offsetLeft
      followActive = left >= el.scrollLeft && left + active.offsetWidth <= el.scrollLeft + el.clientWidth
    }
    const measure = () => {
      const width = childWidth()
      if (compact) needed.current += width - previousWidth
      previousWidth = width
      if (!compact) {
        needed.current = row
          ? width + (parseFloat(getComputedStyle(el).columnGap) || 0) * Math.max(0, el.children.length - 1)
          : el.scrollWidth
      }
      let available = el.clientWidth
      if (row) {
        // Measure as if the controls were beside the tabs, even after wrapping.
        // Otherwise moving the controls down can undo compaction on resize.
        const style = getComputedStyle(row)
        const padding = (parseFloat(style.paddingLeft) || 0) + (parseFloat(style.paddingRight) || 0)
        available = row.clientWidth - padding - (controls?.getBoundingClientRect().width ?? 0)
      }
      const next = needed.current > available + 1
      setCompact((prev) => (prev === next ? prev : next))
      const active = el.querySelector<HTMLElement>('[aria-selected="true"]')
      if (active && followActive) {
        const left = active.offsetLeft - el.offsetLeft
        if (left < el.scrollLeft) el.scrollLeft = left
        else if (left + active.offsetWidth > el.scrollLeft + el.clientWidth) el.scrollLeft = left + active.offsetWidth - el.clientWidth
      }
    }
    measure()
    const ro = new ResizeObserver(measure)
    ro.observe(el)
    if (row) ro.observe(row)
    if (controls) ro.observe(controls)
    for (const child of el.children) ro.observe(child)
    el.addEventListener('scroll', onScroll)
    return () => { ro.disconnect(); el.removeEventListener('scroll', onScroll) }
  }, [compact, tabsKey, wrapControls])
  return { stripRef, compact }
}

function DetailShellTabButton({ active, compact, onClick, children }: { active: boolean; compact: boolean; onClick: () => void; children: ReactNode }) {
  return (
    <button
      type="button"
      role="tab"
      aria-selected={active}
      onClick={onClick}
      className={clsx(
        'flex shrink-0 items-center gap-1.5 whitespace-nowrap py-2 text-sm font-medium border-b-2 transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-accent',
        compact ? 'px-2' : 'px-3',
        active
          ? 'text-theme-text-primary border-skyhook-500'
          : 'text-theme-text-secondary border-transparent hover:text-theme-text-primary hover:border-theme-border-light',
      )}
    >
      {children}
    </button>
  )
}
