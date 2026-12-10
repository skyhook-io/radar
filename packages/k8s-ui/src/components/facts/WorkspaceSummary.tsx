import { useContext, type ReactNode } from 'react'
import { SummaryDrawerContext } from '../ui/summary-drawer'
import { Section } from '../ui/drawer-components'
import { clsx } from 'clsx'
import type { HealthLevel } from '../resources/resource-utils'
import { SectionHeading } from '../ui/FoldSection'
import { StatusDot, toneTextClass } from '../ui/status-tone'

export function WorkspaceCard({ title, children, className, framed = true }: { title?: ReactNode; children: ReactNode; className?: string; framed?: boolean }) {
  // In a drawer summary every card is a drawer section: never a card inside the drawer.
  if (useContext(SummaryDrawerContext)) {
    if (typeof title === 'string' && !className) return <Section title={title}>{children}</Section>
    return (
      <div className={clsx('border-b-subtle pb-4 last:border-0', className)}>
        {title && <SectionHeading>{title}</SectionHeading>}
        {children}
      </div>
    )
  }
  return (
    <section className={clsx(framed ? 'rounded-xl border border-theme-border bg-theme-surface px-4 py-3 shadow-theme-sm' : 'border-t-subtle pt-3', className)}>
      {title && <SectionHeading>{title}</SectionHeading>}
      {children}
    </section>
  )
}

export function DimensionValue({
  tone,
  children,
  source,
  linkLabel,
  onOpen,
}: {
  tone: HealthLevel
  children: ReactNode
  source?: ReactNode
} & ({ linkLabel: string; onOpen?: () => void } | { linkLabel?: never; onOpen?: never })) {
  // A block row, not an inline-flex one: a shrink-to-fit container resolved a
  // percentage max-width against the text's own width and wrapped short
  // values mid-word ("Unknow / n").
  return (
    <div className="flex items-start gap-2">
      <StatusDot tone={tone} className="mt-[calc((1lh-0.375rem)/2)] shrink-0" />
      <div className="min-w-0 flex-1">
        <div>
          <span className={clsx('[overflow-wrap:anywhere]', toneTextClass(tone))}>{children}</span>
          {onOpen && (
            <button type="button" onClick={onOpen} className="ml-2 whitespace-nowrap text-xs text-accent-text hover:underline">
              {linkLabel} →
            </button>
          )}
        </div>
        {source && <div className="text-[11.5px] text-theme-text-tertiary">{source}</div>}
      </div>
    </div>
  )
}
