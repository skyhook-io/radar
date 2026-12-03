import { useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { clsx } from 'clsx'
import { ChevronDown, X } from 'lucide-react'
import { MultiSelectPicker } from '@skyhook-io/k8s-ui/components/ui/MultiSelectPicker'
import { useAnimatedUnmount } from '../../hooks/useAnimatedUnmount'
import { TRANSITION_MENU, overlayExitMs, overlayTransitionStyle } from '@skyhook-io/k8s-ui/utils/animation'
import type { VulnerabilityRiskFactor, VulnerabilitySeverity } from '../../api/vulnerabilities'
import { RISK_FACTORS, RISK_ORDER, SEVERITIES } from './parts'

/** Severities as the filter offers them, unrated last. */
export const SEVERITY_FILTERS: { key: VulnerabilitySeverity; label: string }[] = [...SEVERITIES.map(({ key, label }) => ({ key, label })), { key: 'unknown', label: 'Unrated' }]

/** "Severity" with none selected, the severity's name for one, "Severity: 2" for more. */
export function severityFilterLabel(selected: VulnerabilitySeverity[]): string {
  const chosen = SEVERITY_FILTERS.filter((s) => selected.includes(s.key))
  if (chosen.length === 0) return 'Severity'
  if (chosen.length === 1) return chosen[0].label
  return `Severity: ${chosen.length}`
}

/** "More filters", or "More filters · 2" when two of its filters are on. */
export function moreFiltersLabel(on: number): string {
  return on > 0 ? `More filters · ${on}` : 'More filters'
}

const ENABLED = 'input:not([disabled]), button:not([disabled])'
const FOCUSABLE = 'button:not([disabled]), input:not([disabled]), a[href], [tabindex]:not([tabindex="-1"])'

// A checkbox first: a disabled Clear all can't take focus.
const firstControl = (panel: HTMLElement | null) => panel?.querySelector<HTMLElement>('input:not([disabled])') ?? panel?.querySelector<HTMLElement>(ENABLED) ?? null

/**
 * A chip that opens a panel of filters below it, in the popover the
 * timeline's Kinds filter uses. The panel takes focus when it opens and
 * gives it back to the chip on Escape, Done, or tabbing past either end,
 * since it is drawn at the end of the page rather than after the chip.
 * A change made in the panel can take away the control that had focus:
 * Clear all disables itself, and a filter offered only while on drops out
 * once off. Focus then goes to the panel's first checkbox, or, when the
 * chip itself goes, to the control before it, rather than to the page.
 */
function FilterDropdown({ label, active, panelLabel, width = 272, children }: {
  label: string
  active: boolean
  panelLabel: string
  width?: number
  children: (close: () => void) => ReactNode
}) {
  const [open, setOpen] = useState(false)
  const { shouldRender, isOpen } = useAnimatedUnmount(open, overlayExitMs('menu'))
  const rootRef = useRef<HTMLDivElement | null>(null)
  const buttonRef = useRef<HTMLButtonElement | null>(null)
  const panelRef = useRef<HTMLDivElement | null>(null)
  const [anchor, setAnchor] = useState<{ left: number; top: number } | null>(null)
  const panelId = useId()
  const triggerId = `${panelId}-trigger`

  // By id, not the ref: the panel's Done button gets this during render.
  const close = () => {
    setOpen(false)
    document.getElementById(triggerId)?.focus()
  }

  useLayoutEffect(() => {
    if (!open) return
    const place = () => {
      const r = rootRef.current?.getBoundingClientRect()
      if (r) setAnchor({ left: Math.max(8, Math.min(r.left, window.innerWidth - width - 8)), top: r.bottom + 4 })
    }
    place()
    window.addEventListener('scroll', place, true)
    window.addEventListener('resize', place)
    return () => {
      window.removeEventListener('scroll', place, true)
      window.removeEventListener('resize', place)
    }
  }, [open, width])

  const placed = anchor !== null
  // On a reopen after the exit finished, the panel mounts a render after
  // open turns true, so this waits for shouldRender too.
  useEffect(() => {
    if (!open || !placed || !shouldRender) return
    firstControl(panelRef.current)?.focus()
  }, [open, placed, shouldRender])

  const focusInPanel = useRef(false)
  useLayoutEffect(() => {
    if (!open) focusInPanel.current = false
    const panel = panelRef.current
    if (!open || !panel || !focusInPanel.current) return
    const active = document.activeElement
    const lost = !active || active === document.body || (panel.contains(active) && active.matches(':disabled'))
    if (lost) (firstControl(panel) ?? buttonRef.current)?.focus()
  })

  useLayoutEffect(() => {
    const root = rootRef.current
    return () => {
      if (!root || !(focusInPanel.current || root.contains(document.activeElement))) return
      const row = Array.from(root.parentElement?.querySelectorAll<HTMLElement>(FOCUSABLE) ?? []).filter((el) => !root.contains(el))
      const before = row.filter((el) => root.compareDocumentPosition(el) & Node.DOCUMENT_POSITION_PRECEDING)
      ;(before.at(-1) ?? row[0])?.focus()
    }
  }, [])

  useEffect(() => {
    if (!open) return
    const onDown = (e: PointerEvent) => {
      const t = e.target as Node
      if (rootRef.current?.contains(t) || panelRef.current?.contains(t)) return
      setOpen(false)
    }
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.stopPropagation()
        setOpen(false)
        buttonRef.current?.focus()
      }
    }
    window.addEventListener('pointerdown', onDown)
    window.addEventListener('keydown', onKey)
    return () => {
      window.removeEventListener('pointerdown', onDown)
      window.removeEventListener('keydown', onKey)
    }
  }, [open])

  const onPanelKey = (e: React.KeyboardEvent) => {
    if (e.key !== 'Tab') return
    const focusable = Array.from(panelRef.current?.querySelectorAll<HTMLElement>(ENABLED) ?? [])
    const edge = e.shiftKey ? focusable[0] : focusable[focusable.length - 1]
    if (document.activeElement === edge) {
      e.preventDefault()
      close()
    }
  }

  return (
    <div ref={rootRef} className="relative shrink-0">
      <button
        ref={buttonRef}
        id={triggerId}
        type="button"
        aria-haspopup="dialog"
        aria-expanded={open}
        aria-controls={shouldRender ? panelId : undefined}
        onClick={() => setOpen((o) => !o)}
        // The look of the chips beside it (FilterPill), with a chevron.
        className={clsx(
          'inline-flex items-center gap-1.5 whitespace-nowrap rounded-md border px-2.5 py-1 text-xs font-medium transition-colors',
          'focus-visible:ring-2 focus-visible:ring-theme-text-primary/20 focus-visible:outline-none',
          active || open
            ? 'bg-theme-text-primary/10 border-theme-text-primary/25 text-theme-text-primary'
            : 'border-theme-border-light text-theme-text-secondary hover:border-theme-border hover:text-theme-text-primary hover:bg-theme-hover/50',
        )}
      >
        <span>{label}</span>
        <ChevronDown className="h-3.5 w-3.5 text-theme-text-tertiary" aria-hidden />
      </button>

      {shouldRender && anchor && createPortal(
        <div
          ref={panelRef}
          id={panelId}
          role="dialog"
          aria-label={panelLabel}
          inert={!open}
          onKeyDown={onPanelKey}
          onFocus={() => { focusInPanel.current = true }}
          // Null when focus goes to nothing, as when its control is removed.
          onBlur={(e) => { if (e.relatedTarget && !e.currentTarget.contains(e.relatedTarget)) focusInPanel.current = false }}
          style={{ position: 'fixed', left: anchor.left, top: anchor.top, width, ...overlayTransitionStyle(isOpen, 'menu') }}
          className={clsx(
            'z-50 origin-top-left rounded-md border border-theme-border bg-theme-surface shadow-theme-lg',
            TRANSITION_MENU,
            isOpen ? 'opacity-100 translate-y-0 scale-100' : 'opacity-0 -translate-y-1 scale-[0.97]',
            !open && 'pointer-events-none',
          )}
        >
          {children(close)}
        </div>,
        document.body,
      )}
    </div>
  )
}

const countMeta = (n: number | undefined) => <span className="shrink-0 text-xs tabular-nums text-theme-text-tertiary">({n ?? 0})</span>

/**
 * The severity filter: one chip that opens a checklist of the five
 * severities, each with its finding count in scope. A row is kept when it
 * has a finding at any selected severity.
 */
export function SeverityFilter({ counts, selected, onChange }: {
  counts: Record<VulnerabilitySeverity, number>
  selected: VulnerabilitySeverity[]
  onChange: (next: VulnerabilitySeverity[]) => void
}) {
  const [search, setSearch] = useState('')
  const byLabel = useMemo(() => new Map(SEVERITY_FILTERS.map((s) => [s.label, s.key])), [])
  const selectedLabels = useMemo(() => new Set(SEVERITY_FILTERS.filter((s) => selected.includes(s.key)).map((s) => s.label)), [selected])
  const commit = (labels: Iterable<string>) => {
    const chosen = new Set([...labels].map((l) => byLabel.get(l)))
    onChange(SEVERITY_FILTERS.filter((s) => chosen.has(s.key)).map((s) => s.key))
  }
  return (
    <FilterDropdown label={severityFilterLabel(selected)} active={selected.length > 0} panelLabel="Severity" width={232}>
      {(close) => (
        <MultiSelectPicker
          items={SEVERITY_FILTERS.map((s) => s.label)}
          selected={selectedLabels}
          onSelectionChange={commit}
          onClearAll={() => onChange([])}
          onDone={close}
          search={search}
          onSearchChange={setSearch}
          searchPlaceholder="Filter severities"
          summaryEmptyLabel="Any severity"
          noItemsLabel="No severities."
          clearAllDisabled={selected.length === 0}
          clearAllAriaLabel="Clear severities"
          searchThreshold={SEVERITY_FILTERS.length}
          renderItemMeta={(label) => {
            const key = byLabel.get(label)
            return key ? countMeta(counts[key]) : null
          }}
        />
      )}
    </FilterDropdown>
  )
}

function CheckRow({ label, count, description, checked, onChange }: { label: string; count?: number; description?: string; checked: boolean; onChange: () => void }) {
  return (
    <li className="hover:bg-theme-hover">
      <label className="flex cursor-pointer items-start gap-2 px-3 py-1.5 text-sm text-theme-text-primary">
        <input type="checkbox" checked={checked} onChange={onChange} className="mt-1 shrink-0 accent-current" />
        <span className="flex min-w-0 flex-col">
          <span className="flex items-baseline gap-2">
            <span className="truncate">{label}</span>
            {count !== undefined && countMeta(count)}
          </span>
          {description && <span className="text-xs text-theme-text-tertiary">{description}</span>}
        </span>
      </label>
    </li>
  )
}

/**
 * The filters most views need less often, behind one chip: Fix available,
 * OS end of life, and the risk factors checklist. Each is passed only when
 * the view and the answer can apply it; with none to offer there is no chip.
 * The chip counts the filters it holds that are on, the risk factors as one;
 * the serious three alone don't count, since the Serious risk chip shows them.
 */
export function MoreFilters({ fixable, endOfLife, risk, onClearAll }: {
  fixable?: { on: boolean; onToggle: () => void }
  endOfLife?: { on: boolean; count: number; onToggle: () => void }
  risk?: { counts: Record<VulnerabilityRiskFactor, number>; selected: VulnerabilityRiskFactor[]; seriousOnly: boolean; onChange: (next: VulnerabilityRiskFactor[]) => void }
  /** Turns every filter here off in one change. */
  onClearAll: () => void
}) {
  if (!fixable && !endOfLife && !risk) return null
  const on = (fixable?.on ? 1 : 0) + (endOfLife?.on ? 1 : 0) + (risk && risk.selected.length > 0 && !risk.seriousOnly ? 1 : 0)
  const anyChecked = !!fixable?.on || !!endOfLife?.on || (risk?.selected.length ?? 0) > 0
  const toggleRisk = (f: VulnerabilityRiskFactor) => {
    if (!risk) return
    const next = new Set(risk.selected)
    if (next.has(f)) next.delete(f)
    else next.add(f)
    risk.onChange(RISK_ORDER.filter((x) => next.has(x)))
  }
  return (
    <FilterDropdown label={moreFiltersLabel(on)} active={on > 0} panelLabel="More filters" width={296}>
      {(close) => (
        <>
          {(fixable || endOfLife) && (
            <ul className="py-1">
              {fixable && <CheckRow label="Fix available" description="Only findings the scanner lists a fixed release for." checked={fixable.on} onChange={fixable.onToggle} />}
              {endOfLife && <CheckRow label="OS end of life" count={endOfLife.count} description="Only images whose OS release Trivy reports as end of life. Images not scanned yet stay listed: their OS is unknown." checked={endOfLife.on} onChange={endOfLife.onToggle} />}
            </ul>
          )}
          {risk && (
            <div className={clsx((fixable || endOfLife) && 'border-t border-theme-border')}>
              <p className="px-3 pb-0.5 pt-2 text-[11px] font-semibold uppercase tracking-wider text-theme-text-tertiary">Risk factors</p>
              <ul className="max-h-80 overflow-y-auto pb-1">
                {RISK_ORDER.map((f) => (
                  <CheckRow key={f} label={RISK_FACTORS[f].label} count={risk.counts[f]} checked={risk.selected.includes(f)} onChange={() => toggleRisk(f)} />
                ))}
              </ul>
            </div>
          )}
          <div className="flex items-center justify-between border-t border-theme-border px-2 py-1.5 text-xs text-theme-text-secondary">
            <button
              type="button"
              onClick={anyChecked ? onClearAll : undefined}
              disabled={!anyChecked}
              aria-label="Clear more filters"
              className="flex items-center gap-1 rounded px-1.5 py-0.5 hover:bg-theme-hover disabled:opacity-50 disabled:hover:bg-transparent"
            >
              <X className="h-3 w-3" aria-hidden />
              Clear all
            </button>
            <button type="button" onClick={close} className="rounded bg-theme-elevated px-2 py-0.5 text-[11px] text-theme-text-primary hover:bg-theme-hover">
              Done
            </button>
          </div>
        </>
      )}
    </FilterDropdown>
  )
}
