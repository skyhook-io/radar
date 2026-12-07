import type { ComponentType, ReactNode } from 'react'
import { clsx } from 'clsx'
import { Section } from '../../ui/drawer-components'

export interface SveltosTileProps {
  label: string
  value: ReactNode
  badge?: ReactNode
  subtitle?: ReactNode
  fullscreen?: boolean
}

export function SveltosTile({ label, value, badge, subtitle, fullscreen }: SveltosTileProps) {
  return (
    <div
      className={clsx(
        'flex min-w-0 flex-col gap-1',
        fullscreen
          ? 'rounded-xl border border-theme-border bg-theme-surface px-4 py-3 shadow-theme-sm'
          : 'card-inner',
      )}
    >
      <div className="flex min-h-5 items-center justify-between gap-2">
        <span className="text-[11px] font-medium uppercase tracking-wide text-theme-text-tertiary">
          {label}
        </span>
        {badge}
      </div>
      <div className="min-w-0 text-sm font-semibold text-theme-text-primary break-words">
        {value}
      </div>
      {subtitle != null && subtitle !== '' && (
        <div className="min-w-0 text-[11px] text-theme-text-tertiary break-words">
          {subtitle}
        </div>
      )}
    </div>
  )
}

export function SveltosTileGrid({
  fullscreen,
  columns = 4,
  children,
}: {
  fullscreen?: boolean
  columns?: 2 | 3 | 4
  children: ReactNode
}) {
  const gridClass = fullscreen
    ? columns === 4
      ? 'grid grid-cols-2 @[760px]/fs-overview:grid-cols-4 gap-3 [&>*:last-child:nth-child(odd)]:col-span-2 @[760px]/fs-overview:[&>*:last-child:nth-child(odd)]:col-span-1'
      : columns === 3
        ? 'grid grid-cols-1 @[560px]/fs-overview:grid-cols-3 gap-3'
        : 'grid grid-cols-2 gap-3 [&>*:last-child:nth-child(odd)]:col-span-2'
    : 'grid grid-cols-2 gap-2 [&>*:last-child:nth-child(odd)]:col-span-2'
  return <div className={gridClass}>{children}</div>
}

export function SveltosCard({
  title,
  icon: Icon,
  fullscreen,
  defaultExpanded = true,
  headerRight,
  children,
}: {
  title: string
  icon?: ComponentType<{ className?: string }>
  fullscreen?: boolean
  defaultExpanded?: boolean
  headerRight?: ReactNode
  children: ReactNode
}) {
  if (!fullscreen) {
    return (
      <Section title={title} icon={Icon} defaultExpanded={defaultExpanded} headerRight={headerRight} contentClassName="">
        {children}
      </Section>
    )
  }
  return (
    <div className="min-w-0 rounded-xl border border-theme-border bg-theme-surface p-4 shadow-theme-sm">
      <div className="mb-3 flex flex-wrap items-center justify-between gap-2 border-b border-theme-border-subtle pb-2.5">
        <div className="flex items-center gap-2 min-w-0">
          {Icon && <Icon className="h-4 w-4 shrink-0 text-theme-text-secondary" />}
          <h3 className="text-sm font-semibold text-theme-text-primary">{title}</h3>
        </div>
        {headerRight}
      </div>
      {children}
    </div>
  )
}

export function SveltosActionButton({
  variant = 'secondary',
  onClick,
  children,
}: {
  variant?: 'primary' | 'secondary'
  onClick: () => void
  children: ReactNode
}) {
  return (
    <button
      type="button"
      onClick={onClick}
      className={
        variant === 'primary'
          ? 'btn-brand inline-flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium'
          : 'inline-flex items-center gap-1.5 rounded-lg border border-theme-border bg-theme-surface px-3 py-1.5 text-xs font-medium text-theme-text-primary hover:bg-theme-hover transition-colors'
      }
    >
      {children}
    </button>
  )
}

export function SveltosDetailLayout({
  fullscreen,
  sidebar,
  extraFooter,
  alerts,
  actions,
  glance,
  glanceInMain = false,
  children,
}: {
  fullscreen?: boolean
  sidebar?: ReactNode
  extraFooter?: ReactNode
  alerts?: ReactNode
  actions?: ReactNode
  glance?: ReactNode
  glanceInMain?: boolean
  children: ReactNode
}) {
  if (fullscreen && sidebar !== undefined) {
    return (
      <div className="flex w-full flex-col gap-4 p-4">
        {alerts}
        {actions}
        {!glanceInMain && glance}
        <div className="@[960px]/fs-overview:flex @[960px]/fs-overview:items-start @[960px]/fs-overview:gap-4">
          <div className="space-y-4 @[960px]/fs-overview:flex-1 @[960px]/fs-overview:min-w-0">
            {glanceInMain && glance}
            {children}
            {extraFooter}
          </div>
          {sidebar}
        </div>
      </div>
    )
  }
  // Cards stay direct children of the drawer's section stack; the lead block keeps its own gaps.
  const lead = alerts || actions || glance ? (
    <div className="flex flex-col gap-3">
      {alerts}
      {actions}
      {glance}
    </div>
  ) : null
  return (
    <>
      {lead}
      {children}
      {extraFooter}
    </>
  )
}
