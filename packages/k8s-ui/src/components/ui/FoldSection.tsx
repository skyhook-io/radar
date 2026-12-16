import { useContext, useEffect, useState, type ReactNode } from 'react'
import { SummaryDrawerContext } from './summary-drawer'
import { clsx } from 'clsx'
import { toneTextClass } from './status-tone'
import { Collapse, CollapseChevron, useDisclosure } from './Collapse'

/** A folded section's one-line summary, and whether it opens on its own. */
export interface FoldSummary {
  text: string
  /** Something in the section needs a look: it opens itself. */
  attention: boolean
}

export function SectionHeading({ children, hint }: { children: ReactNode; hint?: ReactNode }) {
  // In a drawer summary a heading takes the drawer's section title style.
  if (useContext(SummaryDrawerContext)) {
    return (
      <div className="mb-2 mt-5 flex items-baseline gap-2 first:mt-0">
        <h3 className="text-sm font-medium text-theme-text-secondary">{children}</h3>
        {hint && <span className="text-xs text-theme-text-tertiary">{hint}</span>}
      </div>
    )
  }
  return (
    <div className="mb-2 mt-5 flex items-baseline gap-2 first:mt-0">
      <h3 className="text-[11px] font-semibold uppercase tracking-wide text-theme-text-tertiary">{children}</h3>
      {hint && <span className="text-[11px] text-theme-text-tertiary">{hint}</span>}
    </div>
  )
}

/**
 * A section folded to one summary line. It opens itself when `attention`
 * turns true (data arriving after the first render included), and stays as
 * the reader left it otherwise.
 */
export function FoldSection({
  title,
  hint,
  summary,
  attention,
  children,
}: {
  title: ReactNode
  hint?: ReactNode
  summary: ReactNode
  attention: boolean
  children: ReactNode
}) {
  const [open, setOpen] = useState(attention)
  useEffect(() => {
    if (attention) setOpen(true)
  }, [attention])
  const d = useDisclosure(open)
  const inDrawer = useContext(SummaryDrawerContext)
  if (inDrawer) {
    return (
      <div>
        <button type="button" {...d.buttonProps} onClick={() => setOpen((v) => !v)} className="mb-2 flex w-full items-center gap-2 text-left transition-colors hover:text-theme-text-primary">
          <CollapseChevron open={open} className="h-4 w-4 shrink-0" />
          <span className="text-sm font-medium text-theme-text-secondary">{title}</span>
          {!open && <span className={clsx('min-w-0 truncate text-xs', attention ? toneTextClass('degraded') : 'text-theme-text-tertiary')}>{summary}</span>}
        </button>
        <Collapse open={open} id={d.panelId}>
          <div className="pl-6">{children}</div>
        </Collapse>
      </div>
    )
  }
  return (
    <div className="mt-5 first:mt-0">
      <h3>
      <button
        type="button"
        {...d.buttonProps}
        onClick={() => setOpen((v) => !v)}
        className="flex w-full items-start gap-2 rounded text-left focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
      >
        <CollapseChevron open={open} className="mt-1 h-3 w-3 shrink-0 text-theme-text-tertiary" />
        {/* Wrapped parts line up under the title, not under the chevron. */}
        <span className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-0.5">
          <span className="text-[11px] font-semibold uppercase tracking-wide text-theme-text-tertiary">{title}</span>
          {hint && <span className="text-[11px] text-theme-text-tertiary">{hint}</span>}
          {!open && <span className={clsx('min-w-0 text-sm', attention ? toneTextClass('degraded') : 'text-theme-text-secondary')}>{summary}</span>}
        </span>
      </button>
      </h3>
      <Collapse open={open} id={d.panelId}>
        <div className="pt-2">{children}</div>
      </Collapse>
    </div>
  )
}

/**
 * A list row's Details fold: a compact header right under the row's last line,
 * so it reads as part of that row and costs one line while closed. Use
 * FoldSection for a page section instead.
 */
export function RowDetails({ open, onToggle, children }: { open: boolean; onToggle: () => void; children: ReactNode }) {
  const d = useDisclosure(open)
  return (
    <div className="leading-4">
      <button type="button" {...d.buttonProps} onClick={onToggle} className="inline-flex items-center gap-1 rounded text-[11px] font-semibold uppercase tracking-wide text-theme-text-tertiary hover:text-theme-text-secondary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent">
        <CollapseChevron open={open} className="h-3 w-3" />
        Details
      </button>
      <Collapse open={open} id={d.panelId}>
        <div className="space-y-1.5 pb-0.5 pl-4 pt-1">{children}</div>
      </Collapse>
    </div>
  )
}
